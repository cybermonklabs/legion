package creationhold

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recordStatement is Record's one conditional upsert of a daemon's row: $1 the project, $2 the
// declared number or null, $3 now, and $4 the instant a renewal is due from. It writes a new row,
// a changed number (and its declared_at), or a renewal of renewed_at once the stored one is older
// than $4, and nothing else, so a daemon's every request leaves no write behind but its row lock.
// stored takes the row lock first, so the old number it returns is the one the update replaced,
// whatever another process wrote while this one waited; only a row two processes insert at once
// can return no old row for an update.
const recordStatement = `
	with stored as materialized (
		select contract from legion_daemon_declarations where project = $1::text for update
	)
	insert into legion_daemon_declarations as d (project, contract, declared_at, renewed_at)
	select $1::text, $2::integer, $3::timestamptz, $3::timestamptz from (values (true)) as one left join stored on true
	on conflict (project) do update
	set contract = excluded.contract,
		declared_at = case when d.contract is distinct from excluded.contract then excluded.declared_at else d.declared_at end,
		renewed_at = excluded.renewed_at
	where d.contract is distinct from excluded.contract or d.renewed_at < $4::timestamptz
	returning exists (select from stored), (select contract from stored)`

// Record records contract, nil for a request that carried no header, as the latest declaration of
// project's daemon, at now, through q: a pool or a request's transaction. A new row or a changed
// number writes one dispatch-daemon-declaration/v1 line to log, with revision; a renewal writes
// none. It reads the stored row and keeps no cache of its own, so a reset of the table or a
// request to another process records the daemon again.
func Record(ctx context.Context, q store.Queryer, log *slog.Logger, revision, project string, contract *int, now time.Time) error {
	var stored bool
	var old *int
	switch err := q.QueryRow(ctx, recordStatement, project, contract, now, now.Add(-leasePeriod()/5)).Scan(&stored, &old); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("record the declaration of %s's Legion daemon: %w", project, err)
	}
	if stored && sameContract(old, contract) {
		return nil
	}
	writeDeclaration(log, revision, project, old, contract, now)
	return nil
}

func sameContract(a, b *int) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
