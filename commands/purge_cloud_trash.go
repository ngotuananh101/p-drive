package commands

import (
	"context"
	"flag"
	"strconv"
	"strings"
	"time"

	"app/services"
	"app/services/cloudstorage"
	"go.laravel.com/console"
	"go.laravel.com/db"
)

type PurgeCloudTrash struct {
	connection int64
	confirmed  bool
}

func (*PurgeCloudTrash) Name() string { return "cloud:purge-trash" }
func (*PurgeCloudTrash) Description() string {
	return "Permanently remove expired S3 Trash objects from one connection"
}
func (cmd *PurgeCloudTrash) Flags(f *flag.FlagSet) {
	f.Int64Var(&cmd.connection, "connection", 0, "S3 connection ID (required)")
	f.BoolVar(&cmd.confirmed, "confirm", false, "Confirm permanent deletion of expired versions in this connection's Trash")
}
func (cmd *PurgeCloudTrash) Run(ctx context.Context, out *console.Console) error {
	if cmd.connection <= 0 || !cmd.confirmed {
		out.Error("Pass a connection ID and --confirm to delete expired Trash objects.")
		return console.Exit(2)
	}
	ids, err := db.Select[int64](ctx, `select t.id from cloud_trash_entries t join cloud_connections c on c.id=t.connection_id
  where c.id=? and c.provider='s3' and t.state='trashed' and t.purge_after <= now() order by t.purge_after,t.id limit 100`, cmd.connection)
	if err != nil {
		return err
	}
	removed, failed := 0, 0
	for _, id := range ids {
		itemCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		n, err := db.TransactionValue(itemCtx, func(ctx context.Context) (int, error) {
			row, err := db.SelectOne[struct {
				Settings         string
				EncryptedPayload []byte
				ExpiresAt        *time.Time
			}](ctx, `select c.settings::text as settings,k.encrypted_payload,k.expires_at
    from cloud_connections c join cloud_credentials k on k.connection_id=c.id where c.id=? and c.provider='s3' and c.status='active' for update of c`, cmd.connection)
			if err != nil {
				return 0, err
			}
			if row.ExpiresAt != nil && !row.ExpiresAt.After(time.Now()) {
				return 0, cloudstorage.ErrReconnect
			}
			ref, err := db.SelectOne[string](ctx, "select trash_ref from cloud_trash_entries where id=? and connection_id=? and state='trashed' and purge_after<=now()", id, cmd.connection)
			if db.IsNotFound(err) {
				return 0, nil
			}
			if err != nil {
				return 0, err
			}
			folder := strings.HasSuffix(ref, "/")
			suffix, ok := strings.CutPrefix(strings.TrimSuffix(ref, "/"), ".pdrive-trash/")
			if !ok || len(suffix) != 32 || strings.Trim(suffix, "0123456789abcdef") != "" {
				return 0, cloudstorage.ErrInvalidRef
			}
			client, err := cloudstorage.ResolveS3(services.From(ctx).CloudCredentials, cmd.connection, row.Settings, row.EncryptedPayload)
			if err != nil {
				return 0, err
			}
			if folder {
				err = client.DeleteTreePermanently(ctx, cloudstorage.Ref(ref), nil)
			} else {
				err = client.DeletePermanently(ctx, cloudstorage.Ref(ref))
			}
			if err != nil {
				return 0, err
			}
			if _, err := db.Exec(ctx, "delete from cloud_trash_entries where id=? and connection_id=?", id, cmd.connection); err != nil {
				return 0, err
			}
			return 1, nil
		})
		cancel()
		if err != nil {
			failed++
			out.Error("Could not verify removal of Trash entry " + strconv.FormatInt(id, 10) + ".")
			continue
		}
		removed += n
	}
	out.Line("Removed " + strconv.Itoa(removed) + " expired Trash entries.")
	if failed > 0 {
		return console.Exit(1)
	}
	return nil
}
