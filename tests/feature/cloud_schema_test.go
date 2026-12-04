package feature_test

import (
	"context"
	"net/url"
	"os"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/laraveltest"

	"app/database/factories"
	"app/tests"
)

func TestCloudSchemaConnectionIdentity(t *testing.T) {
	client := newCloudSchemaClient(t)
	ctx := client.Context()
	owner := client.Create(factories.User)
	const insert = `insert into cloud_connections (user_id, provider, identity_key, display_name) values (?, ?, ?, ?)`

	id := cloudSchemaID(t, ctx, insert+" returning id", owner.ID, "google", "account-a", "Personal")
	cloudSchemaExec(t, ctx, insert, owner.ID, "s3", "account-a", "Personal")
	cloudSchemaExec(t, ctx, insert, owner.ID, "google", "account-b", "Personal")
	cloudSchemaRejects(t, ctx, db.UniqueViolation, insert, owner.ID, "google", "account-a", "Renamed")
	cloudSchemaRejects(t, ctx, db.CheckViolation, insert, owner.ID, "google", "", "Personal")
	cloudSchemaRejects(t, ctx, db.CheckViolation, insert, owner.ID, "unsupported", "account-a", "Personal")

	client.AssertDatabaseHas("cloud_connections", db.Values{"id": id, "status": "active"})
	emptySettings, err := db.SelectOne[bool](ctx, "select settings = '{}'::jsonb from cloud_connections where id = ?", id)
	if err != nil || !emptySettings {
		t.Fatalf("expected empty settings by default; got %v (error: %v)", emptySettings, err)
	}
}

func TestCloudSchemaItemIdentityAndParent(t *testing.T) {
	client := newCloudSchemaClient(t)
	ctx := client.Context()
	owner := client.Create(factories.User)
	first, second := cloudSchemaConnections(t, ctx, owner.ID)

	const insert = `insert into cloud_items (connection_id, parent_id, kind, name, provider_ref) values (?, ?, ?, ?, ?)`
	parent := cloudSchemaID(t, ctx, insert+" returning id", first, nil, "folder", "Docs", "shared-ref")
	file := cloudSchemaID(t, ctx, insert+" returning id", first, parent, "file", "Report.pdf", "shared-ref")
	cloudSchemaExec(t, ctx, insert, first, parent, "file", "Report.pdf", "other-ref")
	otherParent := cloudSchemaID(t, ctx, insert+" returning id", second, nil, "folder", "Docs", "shared-ref")
	cloudSchemaExec(t, ctx, insert, second, otherParent, "file", "Report.pdf", "shared-ref")

	cloudSchemaRejects(t, ctx, db.UniqueViolation, insert, first, nil, "file", "Different name", "shared-ref")
	cloudSchemaRejects(t, ctx, db.ForeignKeyViolation, insert, second, parent, "file", "Report.pdf", "new-ref")
	cloudSchemaRejects(t, ctx, db.ForeignKeyViolation, "update cloud_items set parent_id = ? where id = ?", otherParent, file)

	indexed, err := db.SelectOne[bool](ctx, "select indexed_at is not null from cloud_items where id = ?", file)
	if err != nil || !indexed {
		t.Fatalf("expected indexed_at by default; got %v (error: %v)", indexed, err)
	}
}

func TestCloudSchemaDisconnectCascades(t *testing.T) {
	client := newCloudSchemaClient(t)
	ctx := client.Context()
	owner := client.Create(factories.User)
	first, second := cloudSchemaConnections(t, ctx, owner.ID)

	const credentials = "insert into cloud_credentials (connection_id, encrypted_payload) values (?, ?)"
	const syncState = "insert into cloud_sync_states (connection_id) values (?)"
	const folder = "insert into cloud_items (connection_id, kind, name, provider_ref) values (?, 'folder', 'Docs', 'folder-ref') returning id"
	const file = "insert into cloud_items (connection_id, parent_id, kind, name, provider_ref) values (?, ?, 'file', 'Report.pdf', 'file-ref') returning id"
	const trash = "insert into cloud_trash_entries (connection_id, item_id, original_parent_id, original_name, trash_ref) values (?, ?, ?, 'Report.pdf', 'trash-ref')"

	cloudSchemaRejects(t, ctx, db.CheckViolation, credentials, first, []byte{})
	for _, connectionID := range []int64{first, second} {
		cloudSchemaExec(t, ctx, credentials, connectionID, []byte{1, 2, 3})
		cloudSchemaExec(t, ctx, syncState, connectionID)
		parent := cloudSchemaID(t, ctx, folder, connectionID)
		item := cloudSchemaID(t, ctx, file, connectionID, parent)
		cloudSchemaExec(t, ctx, trash, connectionID, item, parent)
	}
	cloudSchemaRejects(t, ctx, db.UniqueViolation, credentials, first, []byte{4})
	cloudSchemaRejects(t, ctx, db.UniqueViolation, syncState, first)

	cloudSchemaExec(t, ctx, "delete from cloud_connections where id = ?", first)
	client.AssertDatabaseMissing("cloud_connections", db.Values{"id": first})
	client.AssertDatabaseHas("cloud_connections", db.Values{"id": second})
	client.AssertDatabaseHas("users", db.Values{"id": owner.ID})
	for _, table := range []string{"cloud_credentials", "cloud_items", "cloud_sync_states", "cloud_trash_entries"} {
		client.AssertDatabaseMissing(table, db.Values{"connection_id": first})
		client.AssertDatabaseHas(table, db.Values{"connection_id": second})
	}
}

func TestCloudSchemaTrashPreservesSnapshots(t *testing.T) {
	client := newCloudSchemaClient(t)
	ctx := client.Context()
	owner := client.Create(factories.User)
	connection, _ := cloudSchemaConnections(t, ctx, owner.ID)

	parent := cloudSchemaID(t, ctx, `insert into cloud_items (connection_id, kind, name, provider_ref)
		values (?, 'folder', 'Docs', 'folder-ref') returning id`, connection)
	item := cloudSchemaID(t, ctx, `insert into cloud_items (connection_id, parent_id, kind, name, provider_ref)
		values (?, ?, 'file', 'Report.pdf', 'file-ref') returning id`, connection, parent)
	entry := cloudSchemaID(t, ctx, `insert into cloud_trash_entries (connection_id, item_id, original_parent_id, original_name, trash_ref)
		values (?, ?, ?, 'Report.pdf', 'trash-ref') returning id`, connection, item, parent)

	cloudSchemaExec(t, ctx, "delete from cloud_items where connection_id = ?", connection)
	client.AssertDatabaseHas("cloud_trash_entries", db.Values{
		"id": entry, "item_id": item, "original_parent_id": parent,
		"original_name": "Report.pdf", "state": "moving", "trashed_at": nil, "purge_after": nil,
	})

	cloudSchemaRejects(t, ctx, db.CheckViolation,
		"update cloud_trash_entries set state = 'trashed' where id = ?", entry)
	cloudSchemaRejects(t, ctx, db.CheckViolation,
		"update cloud_trash_entries set state = 'trashed', trashed_at = now(), purge_after = now() + interval '6 days' where id = ?", entry)
	cloudSchemaExec(t, ctx,
		"update cloud_trash_entries set state = 'trashed', trashed_at = now(), purge_after = now() + interval '7 days' where id = ?", entry)
}

func newCloudSchemaClient(t *testing.T) *laraveltest.Client {
	t.Helper()
	dsn := os.Getenv("PDRIVE_CLOUD_SCHEMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PDRIVE_CLOUD_SCHEMA_TEST_DATABASE_URL to a disposable PostgreSQL instance to run cloud schema tests")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || len(u.Path) <= 1 {
		t.Fatal("PDRIVE_CLOUD_SCHEMA_TEST_DATABASE_URL must name a database on a disposable PostgreSQL instance")
	}

	// Do not let tests.New select the application's configured database.
	t.Setenv("PDRIVE_USE_CONFIGURED_TEST_DB", "0")
	return tests.New(t, laraveltest.Env(map[string]string{"DATABASE_URL": dsn, "DB_CONNECTION": ""}))
}

func cloudSchemaConnections(t *testing.T, ctx context.Context, userID int64) (int64, int64) {
	t.Helper()
	const insert = `insert into cloud_connections (user_id, provider, identity_key, display_name)
		values (?, 'google', ?, ?) returning id`
	return cloudSchemaID(t, ctx, insert, userID, "account-a", "First"),
		cloudSchemaID(t, ctx, insert, userID, "account-b", "Second")
}

func cloudSchemaID(t *testing.T, ctx context.Context, query string, args ...any) int64 {
	t.Helper()
	id, err := db.SelectOne[int64](ctx, query, args...)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func cloudSchemaExec(t *testing.T, ctx context.Context, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func cloudSchemaRejects(t *testing.T, ctx context.Context, want db.Failure, query string, args ...any) {
	t.Helper()
	_, err := db.Exec(ctx, query, args...)
	if err == nil || db.FailureOf(err) != want {
		t.Fatalf("expected %v for %s, got %v", want, query, err)
	}
}
