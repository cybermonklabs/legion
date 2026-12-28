package privacyanswer

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequiredSQL is the boolean SQL condition answering whether the database requires recipient checks,
// including a project's latest closing preparation.
const RequiredSQL = `public.dispatch_privacy_active()
	or exists (select 1 from public.people where member_kind is distinct from 'full')`

// restrictedSQL is the boolean SQL condition answering whether a project is private or a person limited.
const restrictedSQL = `exists (select 1 from public.projects where visibility = 'private')
	or exists (select 1 from public.people where member_kind = 'restricted')`

// Required reports whether the database requires recipient checks, including a project's latest closing preparation.
func Required(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+RequiredSQL).Scan(&required)
	})
	if err != nil {
		return false, fmt.Errorf("read whether the privacy answer must be restricted: %w", err)
	}
	return required, nil
}

// restrictionStands reports whether a restriction is committed already, so that the transaction which made it has
// waited out every open answer. A snapshot from before the caller's lock can hold a restriction that has ended
// since, so only a read committed transaction reads one. A project in preparation has waited for nothing.
func restrictionStands(ctx context.Context, tx pgx.Tx) (bool, error) {
	var stands bool
	err := store.AsOwnerIn(ctx, tx, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select current_setting('transaction_isolation') = 'read committed' and (`+
			restrictedSQL+`)`).Scan(&stands)
	})
	if err != nil {
		return false, fmt.Errorf("read whether a restriction stands already: %w", err)
	}
	return stands, nil
}
