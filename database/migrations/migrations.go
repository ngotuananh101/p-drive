package migrations

import "go.laravel.com/db"

var All = []db.Migration{
	{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable},
	{Name: "0001_01_01_000001_create_cache_table", Run: createCacheTable},
	{Name: "0001_01_01_000002_create_jobs_table", Run: createJobsTable},
	{Name: "0001_01_01_000003_enforce_single_owner", Run: enforceSingleOwner},
	{Name: "0001_01_01_000004_create_passwordless_tables", Run: createPasswordlessTables},
	{Name: "0001_01_01_000005_create_email_login_tables", Run: createEmailLoginTables},
	{Name: "0001_01_01_000006_create_cloud_connections_table", Run: createCloudConnectionsTable},
	{Name: "0001_01_01_000007_create_cloud_credentials_table", Run: createCloudCredentialsTable},
	{Name: "0001_01_01_000008_create_cloud_items_table", Run: createCloudItemsTable},
	{Name: "0001_01_01_000009_create_cloud_sync_states_table", Run: createCloudSyncStatesTable},
	{Name: "0001_01_01_000010_create_cloud_trash_entries_table", Run: createCloudTrashEntriesTable},
	{Name: "0001_01_01_000011_create_cloud_folder_operations", Run: createCloudFolderOperations},
	{Name: "0001_01_01_000012_create_cloud_upload_reservations", Run: createCloudUploadReservations},
	{Name: "0001_01_01_000013_create_cloud_chunk_intakes", Run: createCloudChunkIntakes},
}
