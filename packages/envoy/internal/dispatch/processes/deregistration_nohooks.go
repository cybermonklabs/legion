//go:build !testhooks

package processes

import "context"

// registrationHooks is empty: the production build has no test hooks, so a registration never
// notifies on its delete (deregistration_testhooks.go).
type registrationHooks struct{}

func (r *Registration) deleteRow(ctx context.Context) error {
	return deregister(ctx, r.pool, r.ID)
}
