package store

import (
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnEarlierStepWorksAsTheOwnerOnlyWhileEverybodySeesEverything: an earlier build does not know what this release
// hides, so it gets the owner's rights only while there is nothing to hide, and a step that nobody knows never does.
func TestAnEarlierStepWorksAsTheOwnerOnlyWhileEverybodySeesEverything(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "STEP"})
	plant(t, database, "people", map[string]any{"email": "carol@example.com", "member_kind": "full"})
	const prepare = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values `
	for _, state := range []struct{ name, change, earlier string }{
		{"nothing is private", `select`, "none"},
		{"a project is private", `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'STEP'`, RequestRole},
		{"a project is being prepared", prepare + `('STEP', 1, 'preparing', 'carol@example.com', now())`, RequestRole},
		{"a preparation was cancelled", prepare + `('STEP', 1, 'preparing', 'carol@example.com', now()), ('STEP', 2, 'cancelled', 'carol@example.com', now())`, "none"},
		{"a person is limited", `update people set member_kind = 'restricted'`, RequestRole},
	} {
		t.Run(state.name, func(t *testing.T) {
			tx, _ := beginRowSecurityTransaction(t, t.Context(), database, pgx.TxOptions{})
			if _, err := tx.Exec(t.Context(), state.change); err != nil {
				t.Fatal(err)
			}
			for step, want := range map[string]string{"1": state.earlier, buildStep: RequestRole, "3": RequestRole, "0": RequestRole, "null": RequestRole} {
				var role string
				if err := tx.QueryRow(t.Context(), `select dispatch_role_for_build(`+step+`)`).Scan(&role); err != nil || role != want {
					t.Errorf("step %s works as %q (%v), want %q", step, role, err, want)
				}
			}
		})
	}
}

// TestTheReleaseWaitsForEachTransactionThatKeepsItsRole: a transaction keeps the role that it began with, so one that
// was open when the function was replaced must end before the next files close a table to that role.
func TestTheReleaseWaitsForEachTransactionThatKeepsItsRole(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	earlier, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	release, releasePID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	waited := startRowSecurityStatement(t, ctx, release, heldMigration(t, "migrations/20261225163011_role_for_build_wait.up.sql"))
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

// TestTheReleaseSaysHowManyTransactionsItWentPast: the wait ends after its bound, and an operator reads in the server's
// log what it went past, without a word of the queries. A wait that nothing held up says nothing.
//
//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault) to read what the runner logs.
func TestTheReleaseSaysHowManyTransactionsItWentPast(t *testing.T) {
	const bound, words = "interval '30 seconds'", "words of a private item"
	wait := heldMigration(t, "migrations/20261225163011_role_for_build_wait.up.sql")
	if strings.Count(wait, bound) != 1 {
		t.Fatalf("the wait names its bound, %s, %d times, want once", bound, strings.Count(wait, bound))
	}
	set := fstest.MapFS{"migrations/0001_wait.up.sql": {Data: []byte(strings.Replace(wait, bound, "interval '300 milliseconds'", 1))}}
	for _, open := range []int{0, 2} {
		t.Run(strconv.Itoa(open)+" open", func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openEmptyTestStore(t)
			for range open {
				earlier, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := earlier.Exec(ctx, `select '`+words+`'`); err != nil {
					t.Fatal(err)
				}
			}
			logs := captureLogs(t)
			if err := database.migrate(ctx, set); err != nil {
				t.Fatal(err)
			}
			logged := logs.String()
			if open == 0 {
				if strings.Contains(logged, "level=WARN") {
					t.Errorf("a wait that nothing held up logs %s", logged)
				}
				return
			}
			for _, want := range []string{"level=WARN", "migration=0001_wait.up.sql", "past 2 open transaction(s)"} {
				if !strings.Contains(logged, want) {
					t.Errorf("the log lacks %q: %s", want, logged)
				}
			}
			if strings.Contains(logged, words) {
				t.Errorf("the log holds the words of an open query: %s", logged)
			}
		})
	}
}
