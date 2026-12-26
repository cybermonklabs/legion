// Package privacyanswer reads whether the database requires recipient checks.
package privacyanswer

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Required reports whether the database requires recipient checks, including a project's latest closing preparation.
func Required(ctx context.Context, q store.Queryer) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (select 1 from public.projects where visibility = 'private')
				or exists (select 1 from public.people where member_kind = 'restricted')
				or exists (
					select 1 from (
						select distinct on (project_key) state
						from public.project_privacy_preparations
						order by project_key, revision desc
					) latest where state in ('preparing', 'committed')
				)
		`).Scan(&required)
	})
	if err != nil {
		return false, fmt.Errorf("read whether the privacy answer must be restricted: %w", err)
	}
	return required, nil
}
