package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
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

// copied is what the copy holds of an issue whose source holds f.
func (f owedFlags) copied() owedFlags {
	for _, flag := range []*string{&f.Basis, &f.Parent} {
		if *flag != "" {
			*flag = "1"
		}
	}
	return f
}

// owedFlagsSource is what the source owes each of its issues, by key. Each issue has an approved
// Verification. OPEN-1 and PRV-1 are the parents of the four issues after them in their projects,
// and PRV-1, whose project is private, is also the parent of OPEN-6.
var owedFlagsSource = map[string]owedFlags{
	"OPEN-1": {},
	"OPEN-2": {},
	"OPEN-3": {Row: true},
	"OPEN-4": {Row: true, Basis: "7000000001", Parent: "7000000002"},
	"OPEN-5": {Row: true, Parent: "7000000003"},
	"OPEN-6": {},
	"PRV-1":  {},
	"PRV-2":  {},
	"PRV-3":  {Row: true},
	"PRV-4":  {Row: true, Basis: "7000000004"},
	"PRV-5":  {Row: true, Parent: "7000000005"},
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

func readOwedFlags(c scrubRulesCopy) map[string]owedFlags {
	c.Helper()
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
	return held
}

func readOwedText(c scrubRulesCopy, query string, args ...any) string {
	c.Helper()
	var out string
	if err := c.database.Pool.QueryRow(c.Context(), query, args...).Scan(&out); err != nil {
		c.Fatalf("%s: %v", query, err)
	}
	return out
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

// TestTheCopyOwesOnlyTheSettlesItsSourceOwes copies owedFlagsSource at multiple 1, with a private
// project and with none, and at multiple 3. Each issue, and each replica of it, then owes the settles
// its source owes and no other, by a number that no transaction is given, and one with no row in
// check_state_serials has none. Each trigger fires as it did before the copy, and no write of the
// copy moved a project's gated_steps between empty and not empty.
//
// A copy at multiple 1 stops at its scrub's last write and runs again. A flag cleared between the
// two stays cleared, and no row of check_state_serials is written twice. The copy at multiple 3
// stops after the first table of its first replica, and the server's own settler clears the flags of
// the ended copy.
func TestTheCopyOwesOnlyTheSettlesItsSourceOwes(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name     string
		multiple int
		private  bool
	}{
		{"multiple 1", 1, true},
		{"multiple 1 and no private project", 1, false},
		{"multiple 3", 3, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			c := openOwedFlagsCopy(t)
			if !run.private {
				c.exec(`update projects set visibility = (select visibility from projects where key = 'OPEN') where key = 'PRV'`)
			}
			modes := owedTriggerModes(c)
			opts := copyOptions{CopyID: "owed-flags", Multiple: run.multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
			const rows = `select string_agg(concat_ws(' ', issue_key, ctid, xmin, basis_owed, parent_verification_owed), e'\n' order by issue_key) from check_state_serials`
			cleared, stopped := "", ""
			if run.multiple == 1 {
				c.stopAt("people", opts)
				if held := readOwedText(c, `select count(*)::text from projects where key = 'PRV'`); (held == "0") != run.private {
					t.Fatalf("the stopped copy holds %s projects PRV, so it did not stop where its keys are replaced", held)
				}
				cleared = "OPEN-4"
				c.exec(`update check_state_serials set basis_owed = null where issue_key = $1`, cleared)
				stopped = readOwedText(c, rows)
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
			key := "PRV"
			if run.private {
				if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == key {
					t.Fatalf("the copy names the private projects %v, want the one under its new key", rec.PrivateProjects)
				}
				key = rec.PrivateProjects[0]
			}
			after := owedTriggerModes(c)
			for _, trigger := range slices.Sorted(maps.Keys(modes)) {
				if after[trigger] != modes[trigger] {
					t.Errorf("the copy leaves the trigger %s in mode %q, want %q as before it", trigger, after[trigger], modes[trigger])
				}
			}
			if run.multiple == 1 {
				if ended := readOwedText(c, rows); ended != stopped {
					t.Errorf("the resumed scrub writes rows of check_state_serials again:\n%s\nwant\n%s", ended, stopped)
				}
			}
			want := map[string]owedFlags{}
			for source, flags := range owedFlagsSource {
				flags = flags.copied()
				if source == cleared {
					flags.Basis = ""
				}
				span := 6
				if number, ok := strings.CutPrefix(source, "PRV-"); ok {
					source, span = key+"-"+number, 5
				}
				for r := range run.multiple {
					want[replicaKey(t, source, span, r)] = flags
				}
			}
			requireOwedFlags(c, want)
			requireNoGateCrossed(c, key)
			if run.multiple > 1 && !t.Failed() {
				requireTheSettlerClearsWhatItRead(c, replicaKey(t, "OPEN-4", 6, 2), replicaKey(t, "OPEN-2", 6, 2))
			}
		})
	}
}

func requireOwedFlags(c scrubRulesCopy, wanted map[string]owedFlags) {
	c.Helper()
	held := readOwedFlags(c)
	if len(held) != len(wanted) {
		c.Errorf("the copy holds %d issues, want %d", len(held), len(wanted))
	}
	for _, key := range slices.Sorted(maps.Keys(wanted)) {
		got, want := held[key], wanted[key]
		switch {
		case want.Parent == "" && got.Parent != "":
			c.Errorf("%s: the rename of its parent's key owes it a settle for its parent's approval (parent_verification_owed), which its source does not owe", key)
		case want.Basis == "" && got.Basis != "":
			c.Errorf("%s: the copy of its approval owes it a settle of its Verification (basis_owed), which its source does not owe", key)
		case want.Basis != "" && got.Basis == "", want.Parent != "" && got.Parent == "":
			c.Errorf("%s: the copy lost a settle its source owes: it holds %+v, want %+v", key, got, want)
		case got.Row != want.Row:
			c.Errorf("%s: the copy holds a row of check_state_serials: %t, want %t as its source", key, got.Row, want.Row)
		case got != want:
			c.Errorf("%s: the copy owes its settles by the numbers %+v, want %+v, which no transaction is given", key, got, want)
		}
	}
}

func requireNoGateCrossed(c scrubRulesCopy, private string) {
	c.Helper()
	if gates := readOwedText(c, `select string_agg(array_to_string(gated_steps, ','), ' ' order by k.o)
		from unnest(array['OPEN', $1, 'BARE']) with ordinality k (key, o) join projects p on p.key = k.key`, private); gates != "spec spec " {
		c.Errorf("the copy's projects gate %q, want %q as their sources", gates, "spec spec ")
	}
	if _, err := c.database.Pool.Exec(c.Context(), `update projects set gated_steps = '{}' where key = 'OPEN'`); err == nil || !strings.Contains(err.Error(), "gated_steps crossed") {
		c.Errorf("a write that empties a project's gated_steps ended with %v, so the copy's own would not have been refused", err)
	}
}

// requireTheSettlerClearsWhatItRead runs the server's settler over the copy and holds it twice at
// issue, which owes both settles, once it has read what the issue owes. While it is held the first
// time, a person asks for changes to the issue's Verification and moves the issue to another parent,
// so the server owes both settles anew. The round that read the copy's flags leaves those two, as
// the second hold shows, and the next round clears them.
func requireTheSettlerClearsWhatItRead(c scrubRulesCopy, issue, parent string) {
	c.Helper()
	t, ctx := c.T, testwait.Context(c.T)
	gate := storetest.NewStatementGate()
	_, background := newCopyTestServerWith(t, storetest.TracedStore(t, c.database, gate), func(*dispatchapi.DepsInput) {})
	handler := newCopyTestServer(t, c.database)
	callers, err := c.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := callers.For("check states")
	if err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	holdTheNextRound := func() {
		read := false
		gate.Arm(func(statement pgx.TraceQueryStartData) bool {
			if len(statement.Args) == 0 || statement.Args[0] != any(issue) {
				return false
			}
			if strings.Contains(statement.SQL, "parent_verification_owed::text") {
				read = true
				return false
			}
			return read
		}, func(ctx context.Context, _ *pgx.Conn) {
			select {
			case reached <- struct{}{}:
			case <-ctx.Done():
				return
			}
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}
	holdTheNextRound()
	running, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		background.RunCheckStates(running, leases, nil)
	}()
	defer func() {
		stop()
		testwait.ReceiveInCleanup(t, "the settler to stop", stopped)
	}()
	testwait.Receive(t, "the settler to read what "+issue+" owes", reached)

	verification := readOwedText(c, `select id::text from artifacts where issue_key = $1 and slug = 'verification-md'`, issue)
	copyTestPost(t, handler, "/api/v1/artifacts/"+verification+"/reviews", `{"state":"changes_requested","reason":"The crane stands still."}`)
	copyTestSend(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, `{"parent":"`+parent+`"}`)
	later := readOwedFlags(c)[issue]
	if later.Basis == "" || later.Basis == "1" || later.Parent == "" || later.Parent == "1" {
		t.Fatalf("%s: a review and a new parent owe the settles %+v, want both by the numbers of their transactions", issue, later)
	}
	holdTheNextRound()
	release <- struct{}{}
	testwait.Receive(t, "the settler's next round to read what "+issue+" owes", reached)
	if published := readOwedText(c, `select (verification_serial is not null)::text from check_state_serials where issue_key = $1`, issue); published != "true" {
		t.Errorf("%s: the settler's first round published nothing, so it shows nothing of what it clears", issue)
	}
	if left := readOwedFlags(c)[issue]; left != later {
		t.Errorf("%s: the round that read the copy's flags leaves %+v, want %+v, which the server wrote after its read", issue, left, later)
	}
	release <- struct{}{}
	testwait.Eventually(t, "the settler to clear every flag of the copy", func() bool {
		return readOwedText(c, `select count(*)::text from check_state_serials where basis_owed is not null or parent_verification_owed is not null`) == "0"
	})
}
