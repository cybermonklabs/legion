//go:build !testhooks

package processes

import "github.com/jackc/pgx/v5/pgxpool"

// registrationHooks is empty: the production build has no test hooks, so a registration never
// notifies on its delete (deregistration_testhooks.go).
type registrationHooks struct{}

func (*registrationHooks) deletesOn(pool *pgxpool.Pool) execer { return pool }
