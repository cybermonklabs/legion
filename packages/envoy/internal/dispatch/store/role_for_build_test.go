package store

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheReleaseWaitsForEachTransactionThatKeepsItsRole: a transaction keeps the role that it began with, so one that
// was open when the function was replaced must end before the next files close a table to that role.
func TestTheReleaseWaitsForEachTransactionThatKeepsItsRole(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	earlier, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	release, releasePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	wait, err := migrationFiles.ReadFile("migrations/20261225163011_role_for_build_wait.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	waited := startRowSecurityStatement(t, ctx, release, string(wait))
	testwait.UntilBeforeAnswer(t, "the release to wait for the earlier transaction", "the release", waited, func() (bool, bool) {
		var asleep bool
		if err := database.Pool.QueryRow(ctx, `select coalesce(bool_or(wait_event = 'PgSleep'), false)
			from pg_stat_activity where pid = $1`, releasePID).Scan(&asleep); err != nil {
			t.Fatal(err)
		}
		return asleep, asleep
	})
	beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if err := earlier.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the release to go on beside a transaction that began later", waited); err != nil {
		t.Fatal(err)
	}
}
