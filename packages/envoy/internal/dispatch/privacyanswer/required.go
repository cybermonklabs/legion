// Package privacyanswer reads whether the database requires recipient checks, and orders restrictive
// database writes with the hub's stored privacy answer.
package privacyanswer

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RequiredSQL is the boolean SQL condition answering whether the database requires recipient checks,
// including a project's latest closing preparation.
const RequiredSQL = `public.dispatch_privacy_active()
	or exists (select 1 from public.people where member_kind is distinct from 'full')`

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
