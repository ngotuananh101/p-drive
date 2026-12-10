package uploads

import (
	"context"
	"fmt"
	"time"

	"go.laravel.com/db"
)

// PostgresStore is the production Store. All reservation writes happen in the
// same transaction that locks the owning cloud_connections row.
type PostgresStore struct{}

// NewPostgresStore returns the production reservation store.
func NewPostgresStore() Store {
	return PostgresStore{}
}

const reservationColumns = `id,user_id,connection_id,provider,transport,parent_id,parent_ref,name,destination_ref,size_bytes,content_type,nonce,idempotency_key,part_size,part_count,provider_upload_id,initiation_attempted_at,status,completion_attempted_at,expires_at,completed_at,item_id,failure_code,created_at,updated_at`

type connectionRow struct {
	ID        int64
	UserID    int64
	Provider  string
	Status    string
	Settings  string
	ExpiresAt *time.Time
}

type reservationRow struct {
	ID                    int64
	UserID                int64
	ConnectionID          int64
	Provider              string
	Transport             string
	ParentID              *int64
	ParentRef             string
	Name                  string
	DestinationRef        string
	SizeBytes             int64
	ContentType           string
	Nonce                 string
	IdempotencyKey        string
	PartSize              int64
	PartCount             int
	ProviderUploadID      string
	InitiationAttemptedAt *time.Time `db:"initiation_attempted_at"`
	Status                string
	CompletionAttempted   *time.Time `db:"completion_attempted_at"`
	ExpiresAt             time.Time
	CompletedAt           *time.Time
	ItemID                *int64
	FailureCode           string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

func (row reservationRow) reservation() Reservation {
	return Reservation{
		ID:                    row.ID,
		UserID:                row.UserID,
		ConnectionID:          row.ConnectionID,
		Provider:              row.Provider,
		Transport:             TransportKind(row.Transport),
		ParentID:              row.ParentID,
		ParentRef:             row.ParentRef,
		Name:                  row.Name,
		DestinationRef:        row.DestinationRef,
		SizeBytes:             row.SizeBytes,
		ContentType:           row.ContentType,
		Nonce:                 row.Nonce,
		IdempotencyKey:        row.IdempotencyKey,
		PartSize:              row.PartSize,
		PartCount:             row.PartCount,
		ProviderUploadID:      row.ProviderUploadID,
		InitiationAttemptedAt: row.InitiationAttemptedAt,
		Status:                Status(row.Status),
		CompletionAttempted:   row.CompletionAttempted,
		ExpiresAt:             row.ExpiresAt,
		CompletedAt:           row.CompletedAt,
		ItemID:                row.ItemID,
		FailureCode:           row.FailureCode,
		CreatedAt:             row.CreatedAt,
		UpdatedAt:             row.UpdatedAt,
	}
}

type postgresLocked struct {
	connection Connection
}

func (PostgresStore) WithConnectionLock(ctx context.Context, userID, connectionID int64, fn func(context.Context, Locked) error) error {
	return db.Transaction(ctx, func(ctx context.Context) error {
		row, err := db.SelectOne[connectionRow](ctx, `select c.id,c.user_id,c.provider,c.status,c.settings::text as settings,k.expires_at
   from cloud_connections c left join cloud_credentials k on k.connection_id=c.id
   where c.id=? and c.user_id=? for update of c`, connectionID, userID)
		if db.IsNotFound(err) {
			return ErrConnectionNotFound
		}
		if err != nil {
			return err
		}
		locked := postgresLocked{connection: Connection{
			ID:                  row.ID,
			UserID:              row.UserID,
			Provider:            row.Provider,
			Status:              row.Status,
			Settings:            row.Settings,
			CredentialExpiresAt: row.ExpiresAt,
		}}

		return fn(ctx, locked)
	})
}

func (l postgresLocked) Connection() Connection { return l.connection }

func (l postgresLocked) HasActiveFolderOperations(ctx context.Context) (bool, error) {
	return db.SelectOne[bool](ctx, `select exists(select 1 from cloud_folder_operations where connection_id=? and state in ('queued','running'))`, l.connection.ID)
}

func (l postgresLocked) ExpirePendingDestination(ctx context.Context, parentID *int64, name string, at time.Time) (int64, error) {
	cutoff := at.Add(-CompletionGrace)
	result, err := db.Exec(ctx, `update cloud_upload_reservations set status='expired',updated_at=?
 where connection_id=? and coalesce(parent_id,0::bigint)=coalesce(?::bigint,0::bigint)
   and name=? and status='pending' and expires_at <= ?
   and (completion_attempted_at is null or expires_at <= ?)`, at, l.connection.ID, optionalParent(parentID), name, at, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func (l postgresLocked) FindByIdempotencyKey(ctx context.Context, key string) (Reservation, bool, error) {
	row, err := db.SelectOne[reservationRow](ctx, `select `+reservationColumns+` from cloud_upload_reservations
 where user_id=? and connection_id=? and idempotency_key=? for update`, l.connection.UserID, l.connection.ID, key)
	if db.IsNotFound(err) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, err
	}
	return row.reservation(), true, nil
}

func (l postgresLocked) FindPendingDestination(ctx context.Context, parentID *int64, name string, at time.Time) (Reservation, bool, error) {
	cutoff := at.Add(-CompletionGrace)
	row, err := db.SelectOne[reservationRow](ctx, `select `+reservationColumns+` from cloud_upload_reservations
 where connection_id=? and coalesce(parent_id,0::bigint)=coalesce(?::bigint,0::bigint)
   and name=? and status='pending'
   and (expires_at > ? or (completion_attempted_at is not null and expires_at > ?))
 order by id limit 1 for update`, l.connection.ID, optionalParent(parentID), name, at, cutoff)
	if db.IsNotFound(err) {
		return Reservation{}, false, nil
	}
	if err != nil {
		return Reservation{}, false, err
	}
	return row.reservation(), true, nil
}

func (l postgresLocked) ParentSnapshot(ctx context.Context, parentID int64) (Parent, error) {
	row, err := db.SelectOne[Parent](ctx, `select id,provider_ref,name from cloud_items
 where connection_id=? and id=? and kind='folder'`, l.connection.ID, parentID)
	if db.IsNotFound(err) {
		return Parent{}, ErrParentNotFound
	}
	if err != nil {
		return Parent{}, err
	}
	return row, nil
}

func (l postgresLocked) CreateReservation(ctx context.Context, reservation Reservation) (Reservation, error) {
	row, err := db.SelectOne[reservationRow](ctx, `insert into cloud_upload_reservations
 (user_id,connection_id,provider,transport,parent_id,parent_ref,name,destination_ref,size_bytes,content_type,nonce,idempotency_key,part_size,part_count,provider_upload_id,initiation_attempted_at,status,completion_attempted_at,expires_at,completed_at,item_id,failure_code,created_at,updated_at)
 values (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 returning `+reservationColumns,
		reservation.UserID, reservation.ConnectionID, reservation.Provider, string(reservation.Transport),
		optionalParent(reservation.ParentID), reservation.ParentRef, reservation.Name, reservation.DestinationRef,
		reservation.SizeBytes, reservation.ContentType, reservation.Nonce, reservation.IdempotencyKey,
		reservation.PartSize, reservation.PartCount, reservation.ProviderUploadID, reservation.InitiationAttemptedAt,
		string(reservation.Status), reservation.CompletionAttempted, reservation.ExpiresAt, reservation.CompletedAt, reservation.ItemID,
		reservation.FailureCode, reservation.CreatedAt, reservation.UpdatedAt)
	if db.IsUniqueViolation(err) {
		return Reservation{}, fmt.Errorf("%w: destination, idempotency key, or nonce already exists", ErrUniqueConflict)
	}
	if err != nil {
		return Reservation{}, err
	}
	return row.reservation(), nil
}

func (l postgresLocked) FindReservation(ctx context.Context, id int64) (Reservation, error) {
	row, err := db.SelectOne[reservationRow](ctx, `select `+reservationColumns+` from cloud_upload_reservations
 where id=? and connection_id=? for update`, id, l.connection.ID)
	if db.IsNotFound(err) {
		return Reservation{}, ErrReservationNotFound
	}
	if err != nil {
		return Reservation{}, err
	}
	return row.reservation(), nil
}

func (l postgresLocked) MarkInitiationAttempted(ctx context.Context, id int64, at time.Time) (bool, error) {
	// One durable initiation claim. The marker is never cleared or retried
	// automatically; an ambiguous provider initiation stays unknown.
	result, err := db.Exec(ctx, `update cloud_upload_reservations
 set initiation_attempted_at=?,updated_at=?
 where id=? and connection_id=? and status='pending' and initiation_attempted_at is null
   and expires_at > ?`, at, at, id, l.connection.ID, at)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected == 1, err
}

func (l postgresLocked) MarkMultipartSession(ctx context.Context, id int64, sessionID string, initiatedAt, at time.Time) (bool, error) {
	// Only the winning initiation claimant may attach the provider session ID.
	result, err := db.Exec(ctx, `update cloud_upload_reservations set provider_upload_id=?,updated_at=?
 where id=? and connection_id=? and status='pending' and provider_upload_id='' and initiation_attempted_at=?`, sessionID, at, id, l.connection.ID, initiatedAt)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected == 1, err
}

func (l postgresLocked) MarkCompletionAttempted(ctx context.Context, id int64, at time.Time) (bool, error) {
	// One durable claim: only the caller that sets completion_attempted_at may
	// authorize a provider completion. A second caller must reconcile by Stat.
	result, err := db.Exec(ctx, `update cloud_upload_reservations
 set completion_attempted_at=?,updated_at=?
 where id=? and connection_id=? and status='pending' and completion_attempted_at is null
   and expires_at > ?`, at, at, id, l.connection.ID, at)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected == 1, err
}

func (l postgresLocked) MarkCompleted(ctx context.Context, id int64, itemID int64, at time.Time) (bool, error) {
	result, err := db.Exec(ctx, `update cloud_upload_reservations
 set status='completed',completed_at=?,item_id=?,updated_at=?
 where id=? and connection_id=? and status='pending' and completion_attempted_at is not null`, at, itemID, at, id, l.connection.ID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected == 1, err
}

func (l postgresLocked) MarkAborted(ctx context.Context, id int64, reason string, at time.Time) (bool, error) {
	result, err := db.Exec(ctx, `update cloud_upload_reservations
 set status='aborted',failure_code=?,updated_at=?
 where id=? and connection_id=? and status='pending'`, reason, at, id, l.connection.ID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected == 1, err
}

func (l postgresLocked) MarkExpired(ctx context.Context, id int64, at time.Time) (bool, error) {
	result, err := db.Exec(ctx, `update cloud_upload_reservations
 set status='expired',updated_at=?
 where id=? and connection_id=? and status='pending'`, at, id, l.connection.ID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()

	return affected == 1, err
}

func (l postgresLocked) HasLivePending(ctx context.Context, at time.Time) (bool, error) {
	return db.SelectOne[bool](ctx, pendingReservationExistsQuery, l.connection.ID, at, at.Add(-CompletionGrace))
}

func (l postgresLocked) ExpireStale(ctx context.Context, at time.Time) (int64, error) {
	cutoff := at.Add(-CompletionGrace)
	result, err := db.Exec(ctx, `update cloud_upload_reservations set status='expired',updated_at=?
 where connection_id=? and status='pending' and expires_at <= ?
   and (completion_attempted_at is null or expires_at <= ?)`, at, l.connection.ID, at, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// PendingReservationExists reports whether a live reservation blocks a folder
// mutation or disconnect. Call it inside the same transaction that already
// holds the cloud_connections row lock used by folder mutations; opening a
// second transaction here would race with a concurrent Reserve.
func PendingReservationExists(ctx context.Context, connectionID int64, at time.Time) (bool, error) {
	return db.SelectOne[bool](ctx, pendingReservationExistsQuery, connectionID, at, at.Add(-CompletionGrace))
}

const pendingReservationExistsQuery = `select exists(select 1 from cloud_upload_reservations
 where connection_id=? and status='pending'
   and (expires_at > ? or (completion_attempted_at is not null and expires_at > ?)))`
