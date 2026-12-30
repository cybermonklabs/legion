package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// owedFlags is what check_state_serials holds of one issue: whether it has a row, and the number of
// the transaction that owes the issue each of its two settles, empty where none is owed.
type owedFlags struct {
	Row           bool
	Basis, Parent string
}

// owedFlagsSource is what the source owes each of its issues, by key. Each issue has an approved
// Verification. OPEN-1 and PRV-1 are the parents of the four issues after them in their projects,
// and PRV-1, whose project is private, is also the parent of OPEN-6.
var owedFlagsSource = map[string]owedFlags{
	"OPEN-1": {},
	"OPEN-2": {},
	"OPEN-3": {Row: true},
	"OPEN-4": {Row: true, Basis: "7000000001"},
	"OPEN-5": {Row: true, Parent: "7000000002"},
	"OPEN-6": {},
	"PRV-1":  {},
	"PRV-2":  {},
	"PRV-3":  {Row: true},
	"PRV-4":  {Row: true, Basis: "7000000003"},
	"PRV-5":  {Row: true, Parent: "7000000004"},
}

// openOwedFlagsCopy answers a database with owedFlagsSource. A write that moves a project's
// gated_steps between empty and not empty fails there, and the two triggers that owe a settle fire
// in every session, so a copy that puts back the usual mode in place of theirs is seen.
func openOwedFlagsCopy(t *testing.T) scrubRulesCopy {
	t.Helper()
	return scrubRulesCopy{t, storetest.OpenFilled(t, storetest.Filled{Key: "loadtest-owed-flags-source", Fill: func(ctx context.Context, database *store.Store) error {
		t.Run("write the source", func(t *testing.T) {
			handler := newCopyTestServer(t, database)
			for _, project := range []string{"OPEN", "PRV", "BARE"} {
				copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+project+`","name":"Owed flags"}`)
			}
			for _, key := range slices.Sorted(maps.Keys(owedFlagsSource)) {
				project, number, _ := strings.Cut(key, "-")
				copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+project+`","title":"Crane inspection `+number+`","force":true}`)
				copyTestPost(t, handler, "/api/v1/issues/"+key+"/artifacts", `{"name":"verification.md","content":"The crane lifts its load.\n"}`)
			}
		})
		if t.Failed() {
			return errors.New("the server wrote no source")
		}
		for _, statement := range []string{
			`insert into people (email, refresh_token, confirmed_at) values ('alice', 'sealed', now())
				on conflict (email) do update set refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at`,
			`update projects set visibility = 'private' where key = 'PRV'`,
			`update projects set gated_steps = '{spec}' where key in ('OPEN', 'PRV')`,
			`create function loadtest_gate_crossed() returns trigger language plpgsql as $$
				begin raise exception 'gated_steps crossed between empty and not empty'; end $$`,
			`create trigger loadtest_gate_crossed after update of gated_steps on projects for each row
				when ((cardinality(old.gated_steps) > 0) <> (cardinality(new.gated_steps) > 0)) execute function loadtest_gate_crossed()`,
			`alter table projects enable always trigger loadtest_gate_crossed`,
			`alter table issues enable always trigger check_states_owe_reparented_approval`,
			`alter table artifact_reviews enable always trigger check_states_owe_verification_approval`,
			`insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq)
				select id, 1, 'approved', 'person', '{"kind":"user","id":"alice"}', 1 from artifacts where slug = 'verification-md'`,
			`update issues set parent_key = project_key || '-1' where number between 2 and 5`,
			`update issues set parent_key = 'PRV-1' where key = 'OPEN-6'`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		var raised string
		if err := database.Pool.QueryRow(ctx, `select count(basis_owed) || ' and ' || count(parent_verification_owed) from check_state_serials`).Scan(&raised); err != nil {
			return err
		}
		if raised != "11 and 9" {
			return fmt.Errorf("the source's 11 approvals and 9 parents owe %s settles, so a trigger this copy pauses does not fire", raised)
		}
		if _, err := database.Pool.Exec(ctx, `delete from check_state_serials`); err != nil {
			return err
		}
		for key, flags := range owedFlagsSource {
			if !flags.Row {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `insert into check_state_serials (issue_key, serial, basis_owed, parent_verification_owed)
				values ($1, 2, nullif($2::text, '')::xid8, nullif($3::text, '')::xid8)`, key, flags.Basis, flags.Parent); err != nil {
				return err
			}
		}
		return nil
	}})}
}

func owedTriggerModes(c scrubRulesCopy) map[string]string {
	c.Helper()
	rows, err := c.database.Pool.Query(c.Context(), `select c.relname || '.' || t.tgname, t.tgenabled::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not c.relispartition and not t.tgisinternal`)
	if err != nil {
		c.Fatal(err)
	}
	modes := map[string]string{}
	var trigger, mode string
	if _, err := pgx.ForEachRow(rows, []any{&trigger, &mode}, func() error {
		modes[trigger] = mode
		return nil
	}); err != nil {
		c.Fatal(err)
	}
	return modes
}

// TestTheCopyOwesOnlyTheSettlesItsSourceOwes copies owedFlagsSource at multiple 1, stopped once the
// private project's key is replaced, and at multiple 3, stopped after the first table of its first
// replica, and lets each copy end. Then each issue, and each replica of it, owes the settles its
// source owes and no other, an issue with no row in check_state_serials has none, each trigger fires
// as it did before the copy, and no write of the copy moved a project's gated_steps between empty
// and not empty. On the copy of multiple 3 the server's own settler then clears the flags.
func TestTheCopyOwesOnlyTheSettlesItsSourceOwes(t *testing.T) {
	t.Parallel()
	for _, multiple := range []int{1, 3} {
		t.Run(fmt.Sprintf("multiple %d", multiple), func(t *testing.T) {
			t.Parallel()
			c := openOwedFlagsCopy(t)
			modes := owedTriggerModes(c)
			opts := copyOptions{CopyID: "owed-flags", Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
			if multiple == 1 {
				c.stopAt("people", opts)
				var held bool
				if err := c.database.Pool.QueryRow(t.Context(), `select exists (select from projects where key = 'PRV')`).Scan(&held); err != nil || held {
					t.Fatalf("the copy stopped before it replaced the private key: %t, %v", held, err)
				}
			} else {
				opts.StopAfterSteps = 1
				if err := c.run(opts); !errors.Is(err, errCopyStopped) {
					t.Fatalf("the copy to stop in its multiply ended with %v", err)
				}
				if mode := owedTriggerModes(c)["artifact_reviews.check_states_owe_verification_approval"]; mode != "D" {
					t.Errorf("the stopped multiply has check_states_owe_verification_approval in mode %s, want it paused for the replicas' reviews", mode)
				}
				opts.StopAfterSteps = 0
			}
			rec, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, c.database), opts)
			if err != nil {
				t.Fatalf("the resumed copy: %v", err)
			}
			if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == "PRV" {
				t.Fatalf("the copy names the private projects %v, want the one under its new key", rec.PrivateProjects)
			}
			after := owedTriggerModes(c)
			for _, trigger := range slices.Sorted(maps.Keys(modes)) {
				if after[trigger] != modes[trigger] {
					t.Errorf("the copy leaves the trigger %s in mode %q, want %q as before it", trigger, after[trigger], modes[trigger])
				}
			}
			requireOwedFlagsOfTheSource(c, rec.PrivateProjects[0], multiple)
			requireNoGateCrossed(c, rec.PrivateProjects[0])
			if multiple > 1 && !t.Failed() {
				requireTheSettlerClearsWhatItRead(c, replicaKey(t, "OPEN-4", 6, 2))
			}
		})
	}
}

func requireOwedFlagsOfTheSource(c scrubRulesCopy, private string, multiple int) {
	c.Helper()
	want := map[string]owedFlags{}
	for source, flags := range owedFlagsSource {
		span := 6
		if number, ok := strings.CutPrefix(source, "PRV-"); ok {
			source, span = private+"-"+number, 5
		}
		for r := range multiple {
			want[replicaKey(c, source, span, r)] = flags
		}
	}
	rows, err := c.database.Pool.Query(c.Context(), `select i.key, s.issue_key is not null, coalesce(s.basis_owed::text, ''), coalesce(s.parent_verification_owed::text, '')
		from issues i left join check_state_serials s on s.issue_key = i.key`)
	if err != nil {
		c.Fatal(err)
	}
	held := map[string]owedFlags{}
	var key string
	var flags owedFlags
	if _, err := pgx.ForEachRow(rows, []any{&key, &flags.Row, &flags.Basis, &flags.Parent}, func() error {
		held[key] = flags
		return nil
	}); err != nil {
		c.Fatal(err)
	}
	if len(held) != len(want) {
		c.Errorf("the copy holds %d issues, want %d", len(held), len(want))
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		got, want := held[key], want[key]
		switch {
		case want.Parent == "" && got.Parent != "":
			c.Errorf("%s: the rename of its parent's key owes it a settle for its parent's approval (parent_verification_owed), which its source does not owe", key)
		case want.Basis == "" && got.Basis != "":
			c.Errorf("%s: the copy of its approval owes it a settle of its Verification (basis_owed), which its source does not owe", key)
		case want.Basis != "" && got.Basis == "", want.Parent != "" && got.Parent == "":
			c.Errorf("%s: the copy lost a settle its source owes: it holds %+v, its source %+v", key, got, want)
		case got.Row != want.Row:
			c.Errorf("%s: the copy holds a row of check_state_serials: %t, want %t as its source", key, got.Row, want.Row)
		case got != want:
			c.Errorf("%s: the copy holds the flags %+v, want its source's numbers %+v", key, got, want)
		}
	}
}

func requireNoGateCrossed(c scrubRulesCopy, private string) {
	c.Helper()
	var gates string
	if err := c.database.Pool.QueryRow(c.Context(), `select string_agg(array_to_string(gated_steps, ',', '-'), ' ' order by k.o)
		from unnest(array['OPEN', $1, 'BARE']) with ordinality k (key, o) join projects p on p.key = k.key`, private).Scan(&gates); err != nil {
		c.Fatal(err)
	}
	if gates != "spec spec " {
		c.Errorf("the copy's projects gate %q, want %q as their sources", gates, "spec spec ")
	}
	if _, err := c.database.Pool.Exec(c.Context(), `update projects set gated_steps = '{}' where key = 'OPEN'`); err == nil || !strings.Contains(err.Error(), "gated_steps crossed") {
		c.Errorf("a write that empties a project's gated_steps ended with %v, so the copy's own would not have been refused", err)
	}
}

// requireTheSettlerClearsWhatItRead runs the server's settler over the copy while a transaction
// holds the row of issue, which owes a settle. The settler reads the issue's flags, then waits for
// that row to publish, and the transaction owes the issue both settles anew before it lets go. So the
// settler's first pass clears the flags of every other issue and leaves these two, and its next pass,
// which the test wakes, clears them.
func requireTheSettlerClearsWhatItRead(c scrubRulesCopy, issue string) {
	c.Helper()
	t, pool := c.T, c.database.Pool
	ctx := testwait.Context(t)
	_, background := newCopyTestServerWith(t, c.database, func(*dispatchapi.DepsInput) {})
	callers, err := pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatal(err)
	}
	later, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = later.Rollback(context.WithoutCancel(ctx)) }()
	var holder int
	if err := later.QueryRow(ctx, `select pg_backend_pid() from issues where key = $1 for no key update`, issue).Scan(&holder); err != nil {
		t.Fatalf("hold the row of %s: %v", issue, err)
	}

	running, stop := context.WithCancel(ctx)
	wake, stopped := make(chan struct{}, 1), make(chan struct{})
	go func() {
		defer close(stopped)
		background.RunCheckStates(running, leases, wake)
	}()
	defer func() {
		stop()
		testwait.ReceiveInCleanup(t, "the settler to stop", stopped)
	}()
	holds := func(query string, args ...any) func() bool {
		return func() bool {
			t.Helper()
			var held bool
			if err := pool.QueryRow(ctx, query, args...).Scan(&held); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
			return held
		}
	}
	testwait.Eventually(t, "the settler to read "+issue+"'s flags and wait for its row", holds(
		`select exists (select from pg_stat_activity where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))`, holder))
	var written string
	if err := later.QueryRow(ctx, `update check_state_serials set basis_owed = pg_current_xact_id(), parent_verification_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, issue).Scan(&written); err != nil {
		t.Fatalf("owe %s its settles anew: %v", issue, err)
	}
	if err := later.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the settler's first pass to publish "+issue+" and clear every other issue's flags", holds(
		`select bool_and(case when issue_key = $1 then verification_serial is not null else basis_owed is null and parent_verification_owed is null end)
			from check_state_serials`, issue))
	var left owedFlags
	if err := pool.QueryRow(ctx, `select true, coalesce(basis_owed::text, ''), coalesce(parent_verification_owed::text, '')
		from check_state_serials where issue_key = $1`, issue).Scan(&left.Row, &left.Basis, &left.Parent); err != nil {
		t.Fatal(err)
	}
	if want := (owedFlags{Row: true, Basis: written, Parent: written}); left != want {
		t.Errorf("%s: the settler leaves the flags %+v, want %+v, which were written after it read the issue's", issue, left, want)
	}
	wake <- struct{}{}
	testwait.Eventually(t, "the settler's next pass to clear the flags of "+issue, holds(
		`select basis_owed is null and parent_verification_owed is null from check_state_serials where issue_key = $1`, issue))
}
