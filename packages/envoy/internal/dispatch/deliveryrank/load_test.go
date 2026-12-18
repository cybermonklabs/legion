package deliveryrank

import (
	"context"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestLoad(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility, last_seq) values
		  ('CORE', 'Core', 'alice', 'public', 50), ('PUB', 'Public', 'alice', 'public', 60),
		  ('PRIV', 'Private', 'alice', 'private', 70);
		insert into issues (key, project_key, number, title, created_by, rank, priority, status, closed_at, last_seq) values
		  ('CORE-1', 'CORE', 1, 'prerequisite', '{"kind":"user","id":"alice"}', 'a', 3, 'todo', null, 11),
		  ('CORE-2', 'CORE', 2, 'middle', '{"kind":"user","id":"alice"}', 'b', 2, 'todo', null, 12),
		  ('CORE-3', 'CORE', 3, 'highest unfinished lender', '{"kind":"user","id":"alice"}', 'c', 1, 'todo', null, 13),
		  ('CORE-4', 'CORE', 4, 'done lender', '{"kind":"user","id":"alice"}', 'd', 0, 'done', now(), 14),
		  ('CORE-5', 'CORE', 5, 'beyond the done lender', '{"kind":"user","id":"alice"}', 'e', 0, 'todo', null, 15),
		  ('CORE-6', 'CORE', 6, 'public borrower', '{"kind":"user","id":"alice"}', 'f', 3, 'todo', null, 16),
		  ('CORE-7', 'CORE', 7, 'private borrower', '{"kind":"user","id":"alice"}', 'g', 3, 'todo', null, 17),
		  ('PUB-1', 'PUB', 1, 'public lender', '{"kind":"user","id":"alice"}', 'a', null, 'todo', null, 31),
		  ('PUB-2', 'PUB', 2, 'public priority source', '{"kind":"user","id":"alice"}', 'b', 1, 'todo', null, 32),
		  ('CORE-8', 'CORE', 8, 'inherits private priority', '{"kind":"user","id":"alice"}', 'h', null, 'todo', null, 18),
		  ('PRIV-1', 'PRIV', 1, 'private lender', '{"kind":"user","id":"alice"}', 'a', 0, 'todo', null, 41);
		update issues set parent_key = 'PUB-2' where key = 'PUB-1';
		update issues set parent_key = 'PRIV-1' where key = 'CORE-8';
		insert into issue_links (issue_key, kind, target_key) values
		  ('CORE-2', 'blocked_by', 'CORE-1'), ('CORE-3', 'blocked_by', 'CORE-2'),
		  ('CORE-4', 'blocked_by', 'CORE-3'), ('CORE-5', 'blocked_by', 'CORE-4'),
		  ('PUB-1', 'blocked_by', 'CORE-6'), ('PRIV-1', 'blocked_by', 'CORE-7');
	`)
	for _, tc := range []struct {
		name, key string
		visible   func(string, bool) bool
		band      Band
		readSet   ReadSet
		hidden    bool
	}{
		{"two unfinished links, stops at done", "CORE-1", nil, P1,
			ReadSet{map[string]int64{"CORE-1": 11, "CORE-2": 12, "CORE-3": 13}, map[string]int64{"CORE": 50}}, false},
		{"public lender and its priority source", "CORE-6", nil, P1,
			ReadSet{map[string]int64{"CORE-6": 16, "PUB-1": 31, "PUB-2": 32}, map[string]int64{"CORE": 50, "PUB": 60}}, false},
		{"hidden private lender still raises band", "CORE-7", func(project string, private bool) bool { return project == "CORE" || !private }, P0,
			ReadSet{map[string]int64{"CORE-7": 17}, map[string]int64{"CORE": 50}}, true},
		{"covered private lender is visible", "CORE-7", func(project string, private bool) bool { return project == "PRIV" && private }, P0,
			ReadSet{map[string]int64{"CORE-7": 17, "PRIV-1": 41}, map[string]int64{"CORE": 50, "PRIV": 70}}, false},
		{"hidden priority source still raises band", "CORE-8", nil, P0,
			ReadSet{map[string]int64{"CORE-8": 18}, map[string]int64{"CORE": 50}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starting := []string{tc.key}
			loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, tc.visible)
			if err != nil || loaded.Unread != nil {
				t.Fatalf("Load: unread = %+v, error = %v", loaded.Unread, err)
			}
			answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
			if answer.Setting != PriorityFirst || len(answer.Bands) != 1 || answer.Bands[0].Band != tc.band {
				t.Fatalf("got setting %q and bands %v, want priority_first and %q", answer.Setting, answer.Bands, tc.band)
			}
			if !maps.Equal(answer.ReadSet.Issues, tc.readSet.Issues) || !maps.Equal(answer.ReadSet.Projects, tc.readSet.Projects) || answer.HiddenInputs != tc.hidden {
				t.Fatalf("read set = %+v, hidden = %v, want %+v, hidden = %v", answer.ReadSet, answer.HiddenInputs, tc.readSet, tc.hidden)
			}
		})
	}
	t.Run("wrong project and absent key", func(t *testing.T) {
		returned, starting := []string{"PUB-1", "CORE-1"}, []string{"CORE-999"}
		loaded, err := Load(t.Context(), snapshot(t, db), "CORE", returned, starting, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		answer := BuildAnswer("CORE", returned, starting, nil, nil, loaded)
		assertUnread(t, answer, RankInputMissing)
		if want := "one or more requested issues were not found in the requested project"; answer.Unread.Reason != want {
			t.Fatalf("unread reason = %q, want %q", answer.Unread.Reason, want)
		}
	})
	t.Run("waiter has no order against holder with an incomparable lender", func(t *testing.T) {
		seed(t, db, `insert into project_rank_orders (project_key, rank_order) values ('PRIV', 'board_rank_alone')
			on conflict (project_key) do update set rank_order = excluded.rank_order`)
		defer seed(t, db, `delete from project_rank_orders where project_key = 'PRIV'`)
		starting, holding := []string{"CORE-3"}, []string{"CORE-7"}
		loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, holding, nil)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("Load: unread = %+v, error = %v", loaded.Unread, err)
		}
		waiter, holder := loaded.candidates["CORE-3"].Effective, loaded.candidates["CORE-7"].Effective
		if Above(waiter, holder) || Above(holder, waiter) {
			t.Fatalf("the waiter and holder must be incomparable: waiter %+v, holder %+v", waiter, holder)
		}
		answer := BuildAnswer("CORE", nil, starting, holding, starting, loaded)
		if answer.First != "CORE-3" || len(answer.Holders) != 1 || answer.Holders[0].Issue != "CORE-7" || answer.Holders[0].BelowFirst ||
			!answer.HiddenInputs || !maps.Equal(answer.ReadSet.Issues, map[string]int64{"CORE-3": 13, "CORE-7": 17}) ||
			!maps.Equal(answer.ReadSet.Projects, map[string]int64{"CORE": 50}) {
			t.Fatalf("want the waiter first and one incomparable holder not below it, with its private lender hidden: %+v", answer)
		}
	})
	t.Run("closure counts unique issues and refuses above limit", func(t *testing.T) {
		seed(t, db, `insert into issue_links (issue_key, kind, target_key) values ('CORE-3', 'blocked_by', 'CORE-1')`)
		holding := []string{"CORE-1"}
		tx := snapshot(t, db)
		atLimit, err := load(t.Context(), tx, "CORE", nil, nil, holding, nil, 2)
		if err != nil || atLimit.Unread != nil {
			t.Fatalf("two closure issues through three links: unread = %+v, error = %v", atLimit.Unread, err)
		}
		pastLimit, err := load(t.Context(), tx, "CORE", nil, nil, holding, nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		assertUnread(t, BuildAnswer("CORE", nil, nil, holding, nil, pastLimit), RankBound)
	})
	t.Run("setting comes from the snapshot", func(t *testing.T) {
		tx := snapshot(t, db)
		starting := []string{"CORE-7"}
		read := func(tx pgx.Tx, setting Setting, band Band) {
			t.Helper()
			loaded, err := Load(t.Context(), tx, "CORE", nil, starting, nil, nil)
			if err != nil || loaded.Unread != nil {
				t.Fatalf("Load: unread = %+v, error = %v", loaded.Unread, err)
			}
			answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
			if loaded.Setting != setting || len(answer.Bands) != 1 || answer.Bands[0].Band != band {
				t.Fatalf("got setting %q and bands %v, want %q and %q", loaded.Setting, answer.Bands, setting, band)
			}
		}
		read(tx, PriorityFirst, P0)
		seed(t, db, `insert into project_rank_orders (project_key, rank_order) values ('CORE', 'board_rank_alone')
			on conflict (project_key) do update set rank_order = excluded.rank_order`)
		read(tx, PriorityFirst, P0)
		read(snapshot(t, db), BoardRankAlone, All)
	})
}

func TestLoadLongDependencyPathsAndCycles(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Chain ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int + 2) n
	`, refs.IssueDepthCap)
	seed(t, db, `
		insert into issue_links (issue_key, kind, target_key)
		select 'CORE-' || (n + 1), 'blocked_by', 'CORE-' || n
		from generate_series(1, $1::int + 1) n
	`, refs.IssueDepthCap)
	for _, tc := range []struct {
		name, key string
		issues    int
		extraLink string
	}{
		{"32 links", "CORE-2", refs.IssueDepthCap + 1, ""},
		{"33 links", "CORE-1", refs.IssueDepthCap + 2, ""},
		{"33 links with a shortcut", "CORE-1", refs.IssueDepthCap + 2,
			`insert into issue_links (issue_key, kind, target_key) values ('CORE-3', 'blocked_by', 'CORE-1')`},
		{"cycle", "CORE-1", 0,
			`insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.extraLink != "" {
				seed(t, db, tc.extraLink)
			}
			starting := []string{tc.key}
			loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
			if tc.issues == 0 {
				assertUnread(t, answer, RankBound)
				if strings.Contains(answer.Unread.Reason, "CORE-") {
					t.Fatalf("the cycle refusal names an input: %q", answer.Unread.Reason)
				}
			} else if answer.Unread != nil || len(answer.ReadSet.Issues) != tc.issues {
				t.Fatalf("unread = %+v, issue count = %d, want a decision with %d issues", answer.Unread, len(answer.ReadSet.Issues), tc.issues)
			}
		})
	}
}

func TestLoadDependencyChainBeyondClosureLimit(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Chain ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n
	`, maxClosure+2)
	seed(t, db, `
		insert into issue_links (issue_key, kind, target_key)
		select 'CORE-' || (n + 1), 'blocked_by', 'CORE-' || n
		from generate_series(1, $1::int) n
	`, maxClosure+1)

	starting := []string{"CORE-1"}
	loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
	assertUnread(t, answer, RankBound)
	if got := answer.Unread.Reason; got != "the dependency closure exceeds the delivery rank issue limit" {
		t.Fatalf("closure refusal reason = %q, want the issue limit reason", got)
	}
}

func TestLoadCandidateLimit(t *testing.T) {
	t.Run("combined count is checked before the database read", func(t *testing.T) {
		loaded, err := Load(t.Context(), nil, "CORE", make([]string, MaxCandidates), nil, []string{"CORE-1"}, nil)
		if !errors.Is(err, ErrTooManyCandidates) || loaded.Unread != nil {
			t.Fatalf("Load: unread = %+v, error = %v, want caller error", loaded.Unread, err)
		}
	})
}

func assertUnread(t *testing.T, answer Answer, code string) {
	t.Helper()
	if answer.Unread == nil || answer.Unread.Code != code || answer.Unread.Reason == "" ||
		answer.Setting != "" || answer.Bands != nil || answer.First != "" || answer.Holders != nil || answer.ReadSet.Issues != nil || answer.ReadSet.Projects != nil || answer.HiddenInputs {
		t.Fatalf("answer = %+v, unread = %+v, want only unread %q", answer, answer.Unread, code)
	}
}

// seed writes a fixture of the rank tests in a transaction of its own with the statement_timeout
// off (storetest.WithoutStatementTimeout): TestLoadDependencyChainBeyondClosureLimit's chain is a
// write of a size no production statement makes, and the role's 30 s default cut it on a loaded CI
// runner (CI run 50331606868, job 155269719972), while the code under test keeps the default.
func seed(t *testing.T, db *store.Store, statement string, args ...any) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(t.Context(), db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), statement, args...)
		return err
	}); err != nil {
		t.Fatalf("seed rank fixture: %v", err)
	}
}

func snapshot(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

// walkFixture is the walk's projects and issues: REV-1 waits under its parent REV-3, and REV-5
// waits on REV-2, lending its P0 to it.
const walkFixture = `insert into projects (key, name, default_assignee) values ('REV', 'Revision', 'alice'), ('OTH', 'Other', 'alice');
	insert into project_rank_orders (project_key, rank_order) values ('REV', 'priority_first');
	insert into issues (key, project_key, number, title, created_by, rank, priority, status) values
	  ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'b', null, 'todo'),
	  ('REV-2', 'REV', 2, 'other candidate', '{"kind":"user","id":"alice"}', 'c', 2, 'todo'),
	  ('REV-3', 'REV', 3, 'parent', '{"kind":"user","id":"alice"}', 'd', 1, 'todo'),
	  ('REV-4', 'REV', 4, 'another parent', '{"kind":"user","id":"alice"}', 'e', 3, 'todo'),
	  ('REV-5', 'REV', 5, 'dependent lender', '{"kind":"user","id":"alice"}', 'f', 0, 'todo'),
	  ('OTH-1', 'OTH', 1, 'dependent elsewhere', '{"kind":"user","id":"alice"}', 'a', 0, 'todo');
	update issues set parent_key = 'REV-3' where key = 'REV-1';
	insert into issue_links (issue_key, kind, target_key) values ('REV-5', 'blocked_by', 'REV-2')`

// walkRankColumns walks every column of the tables the load reads: the issues, the projects and
// the rank setting (TestEveryRankInputAdvancesItsRevision). It changes each column on a fixture
// and loads the decision's inputs before and after. A change that moves what the load orders by
// must advance the revision of the issue or the project it changed. A blocked_by link added and
// removed, from each of its two issues, must advance its dependent's. The walk must see rank,
// priority, status and parent_key move the inputs, so a walk that changes nothing fails.
func walkRankColumns(t *testing.T, db *store.Store) {
	seed(t, db, walkFixture)
	ctx := t.Context()
	// Each table's row the walk changes, and the revision key that row's change must advance.
	where := map[string]string{"issues": "key = 'REV-1'", "projects": "key = 'REV'", "project_rank_orders": "project_key = 'REV'"}
	owner := map[string]string{"issues": "issue REV-1", "projects": "project REV", "project_rank_orders": "project REV"}
	type change struct{ set, where, owner string }
	// A change the load must see, or one its constraints accept: a value the fixture reads, and
	// columns its constraints tie together changed together.
	claim := change{set: `claimed_by = '{"kind":"user","id":"bob"}', claimed_at = now()`}
	tasks := change{set: "tasks_done = 1, tasks_total = 2, tasks_version = 1"}
	changes := map[string]change{
		"issues.parent_key": {set: "parent_key = 'REV-4'"}, "issues.priority": {set: "priority = 0"}, "issues.rank": {set: "rank = 'a0'"},
		// A blocker's status moves the inputs: a finished blocker takes no priority from its dependents.
		"issues.status": {set: "status = 'done'", where: "key = 'REV-2'", owner: "issue REV-2"},
		"issues.number": {set: "number = 1000"}, "issues.created_by": {set: `created_by = '{"kind":"user","id":"bob"}'`},
		"issues.search":     {set: "search = to_tsvector('simple', 'walk')"},
		"issues.claimed_by": claim, "issues.claimed_at": claim,
		"issues.tasks_done": tasks, "issues.tasks_total": tasks, "issues.tasks_version": tasks,
		"projects.visibility": {set: "visibility = 'private'"}, "projects.gated_steps": {set: "gated_steps = array['spec']"},
		"projects.slack_channels":        {set: "slack_channels = array['C0ABCDEF1']"},
		"project_rank_orders.rank_order": {set: "rank_order = 'board_rank_alone'"},
	}
	// A column the walk cannot change on its own, with the reason.
	unchangeable := map[string]string{
		"issues.key":                      "the issue's identity; a new key is another issue",
		"issues.project_key":              "moving an issue between projects is not a write Dispatch makes",
		"projects.key":                    "the project's identity",
		"project_rank_orders.project_key": "the setting's identity",
	}
	read := func(tx pgx.Tx) (Loaded, map[string]int64) {
		t.Helper()
		return readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
	}
	only := func(key string) []string { return []string{key} }
	moved := map[string]bool{}
	for _, column := range rankTableColumns(t, db) {
		name := column.table + "." + column.name
		if _, skip := unchangeable[name]; skip || column.generated {
			continue
		}
		chosen, found := changes[name]
		if !found {
			var value string
			value, found = changeOf(column)
			chosen = change{set: pgx.Identifier{column.name}.Sanitize() + " = " + value}
		}
		if !found {
			t.Errorf("the walk has no change for %s of type %s: give it one, or a reason it cannot change", name, column.kind)
			continue
		}
		if chosen.where == "" {
			chosen.where, chosen.owner = where[column.table], owner[column.table]
		}
		func() {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			before, beforeRevisions := read(tx)
			if _, err := tx.Exec(ctx, "update "+column.table+" set "+chosen.set+" where "+chosen.where); err != nil {
				t.Errorf("change %s: %v", name, err)
				return
			}
			after, afterRevisions := read(tx)
			if reflect.DeepEqual(before, after) {
				// A change that moves no input must not make a current decision stale.
				if advanced := advancedKeys(beforeRevisions, afterRevisions); len(advanced) != 0 {
					t.Errorf("a change of %s moved none of the load's inputs and advanced the revisions of %v", name, advanced)
				}
				return
			}
			moved[name] = true
			if advanced := advancedKeys(beforeRevisions, afterRevisions); !slices.Equal(advanced, only(chosen.owner)) {
				t.Errorf("a change of %s moved the load's inputs and advanced the revisions of %v; want the revision of %s alone",
					name, advanced, chosen.owner)
			}
		}()
	}
	for _, name := range []string{"issues.rank", "issues.priority", "issues.status", "issues.parent_key"} {
		if !moved[name] {
			t.Errorf("the walk did not see %s move the load's inputs", name)
		}
	}
	// The subject lends its P1 to REV-4, at P3; OTH-1 lends its P0 to the subject, at P1.
	for _, link := range []struct{ dependent, blocker string }{{"REV-1", "REV-4"}, {"OTH-1", "REV-1"}} {
		name := link.dependent + " blocked_by " + link.blocker
		func() {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			before, beforeRevisions := read(tx)
			if _, err := tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, link.dependent, link.blocker); err != nil {
				t.Fatalf("add %s: %v", name, err)
			}
			added, addedRevisions := read(tx)
			dependent := "issue " + link.dependent
			if advanced := advancedKeys(beforeRevisions, addedRevisions); reflect.DeepEqual(before, added) || !slices.Equal(advanced, only(dependent)) {
				t.Errorf("adding %s: inputs moved %t, the revisions of %v advanced; want both, the revision of the dependent %s alone",
					name, !reflect.DeepEqual(before, added), advanced, dependent)
			}
			if _, err := tx.Exec(ctx, `delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = $2`, link.dependent, link.blocker); err != nil {
				t.Fatalf("remove %s: %v", name, err)
			}
			removed, removedRevisions := read(tx)
			if advanced := advancedKeys(addedRevisions, removedRevisions); reflect.DeepEqual(added, removed) || !slices.Equal(advanced, only(dependent)) {
				t.Errorf("removing %s: inputs moved %t, the revisions of %v advanced; want both, the revision of the dependent %s alone",
					name, !reflect.DeepEqual(added, removed), advanced, dependent)
			}
		}()
	}
}

// walkStatuses moves REV-2, which the load reads and which blocks REV-5, which it also reads,
// through the statuses Dispatch writes, one after another (TestEveryRankInputAdvancesItsRevision).
// The load reads of a status only whether it is done (closureQuery, the prerequisites, the
// lenders): a move between two unfinished statuses moves no input and advances no revision, and a
// move into or out of done moves the inputs, since a finished blocker takes no priority from its
// dependents, and advances REV-2's revision alone.
func walkStatuses(t *testing.T, db *store.Store) {
	seed(t, db, walkFixture)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, step := range []struct {
		status string
		moves  bool
	}{{"in_progress", false}, {"needs_review", false}, {"done", true}, {"todo", true}} {
		before, beforeRevisions := readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
		if _, err := tx.Exec(ctx, `update issues set status = $1 where key = 'REV-2'`, step.status); err != nil {
			t.Fatalf("set REV-2 %s: %v", step.status, err)
		}
		after, afterRevisions := readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
		moved, advanced := !reflect.DeepEqual(before, after), advancedKeys(beforeRevisions, afterRevisions)
		if step.moves && (!moved || !slices.Equal(advanced, []string{"issue REV-2"})) {
			t.Errorf("REV-2 to %s: inputs moved %t, the revisions of %v advanced; want both, the revision of issue REV-2 alone",
				step.status, moved, advanced)
		}
		if !step.moves && (moved || len(advanced) != 0) {
			t.Errorf("REV-2 to %s: inputs moved %t, the revisions of %v advanced; want neither", step.status, moved, advanced)
		}
	}
}

// readRankInputs is the load's inputs for starting in project, with the read set and the
// revisions the answer carries cleared, and the revision of every issue and every project.
func readRankInputs(t *testing.T, tx pgx.Tx, project string, starting []string) (Loaded, map[string]int64) {
	t.Helper()
	ctx := t.Context()
	loaded, err := Load(ctx, tx, project, nil, starting, nil, nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	revisions := map[string]int64{}
	rows, err := tx.Query(ctx, `select 'issue ' || issue_key, revision from delivery_rank_issue_revisions
		union all select 'project ' || project_key, revision from delivery_rank_project_revisions`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		var revision int64
		if err := rows.Scan(&key, &revision); err != nil {
			t.Fatal(err)
		}
		revisions[key] = revision
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	loaded.readSet, loaded.revisions = ReadSet{}, ReadSet{}
	return loaded, revisions
}

// advancedKeys is every key, "issue <key>" or "project <key>", whose revision is greater in after
// than in before, sorted: a change must advance the revision of the issue or project it changed
// (of its dependent for a link change) and of no other, and a change that moves no input none.
func advancedKeys(before, after map[string]int64) []string {
	var advanced []string
	for key, revision := range after {
		if revision > before[key] {
			advanced = append(advanced, key)
		}
	}
	slices.Sort(advanced)
	return advanced
}

type rankTableColumn struct {
	table, name, kind string
	generated         bool
}

// rankTableColumns is every column information_schema names for the tables the load reads.
func rankTableColumns(t *testing.T, db *store.Store) []rankTableColumn {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select table_name, column_name, udt_name, is_generated = 'ALWAYS'
		from information_schema.columns
		where table_schema = current_schema() and table_name in ('issues', 'projects', 'project_rank_orders')
		order by table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rankTableColumn, error) {
		var column rankTableColumn
		err := row.Scan(&column.table, &column.name, &column.kind, &column.generated)
		return column, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("information_schema named no column of the rank tables")
	}
	return columns
}

// changeOf is a change of a column by its type alone.
func changeOf(column rankTableColumn) (string, bool) {
	name := pgx.Identifier{column.name}.Sanitize()
	switch column.kind {
	case "text", "varchar", "bpchar":
		return "coalesce(" + name + ", '') || 'z'", true
	case "int2", "int4", "int8", "numeric":
		return "coalesce(" + name + ", 0) + 1", true
	case "bool":
		return "not coalesce(" + name + ", false)", true
	case "timestamptz", "timestamp":
		return "coalesce(" + name + ", now()) + interval '1 day'", true
	case "date":
		return "coalesce(" + name + ", current_date) + 1", true
	case "_text":
		return "array_append(coalesce(" + name + ", '{}'::text[]), 'walk')", true
	case "uuid":
		return "gen_random_uuid()", true
	}
	return "", false
}

// A subject with no priority of its own takes it from its grandparent through a parent with none.
// The decision carries the revisions of all three, and each change on the chain advances one.
func TestAGrandparentsPriorityIsARankInput(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('REV', 'Revision', 'alice')`)
	seed(t, db, `insert into issues (key, project_key, number, title, created_by, rank, priority)
		values ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', null),
		       ('REV-2', 'REV', 2, 'parent', '{"kind":"user","id":"alice"}', 'b', null),
		       ('REV-3', 'REV', 3, 'grandparent', '{"kind":"user","id":"alice"}', 'c', 2)`)
	seed(t, db, `update issues set parent_key = 'REV-2' where key = 'REV-1';
		update issues set parent_key = 'REV-3' where key = 'REV-2'`)
	read := func() Loaded {
		t.Helper()
		loaded, err := Load(t.Context(), snapshot(t, db), "REV", nil, []string{"REV-1"}, nil, nil)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
		}
		return loaded
	}
	priority := func(loaded Loaded) int {
		t.Helper()
		if p := loaded.candidates["REV-1"].Base.Priority; p != nil {
			return int(*p)
		}
		t.Fatalf("the subject has no resolved priority: %+v", loaded.candidates["REV-1"])
		return 0
	}
	before := read()
	for _, key := range []string{"REV-1", "REV-2", "REV-3"} {
		if _, ok := before.revisions.Issues[key]; !ok {
			t.Fatalf("the decision carries no revision of %s: %+v", key, before.revisions)
		}
	}
	if got := priority(before); got != 2 {
		t.Fatalf("the subject's priority = P%d, want P2 from its grandparent", got)
	}
	seed(t, db, `update issues set priority = 0 where key = 'REV-3'`)
	grandparent := read()
	if grandparent.revisions.Issues["REV-3"] <= before.revisions.Issues["REV-3"] || priority(grandparent) != 0 {
		t.Fatalf("after the grandparent's P0: revisions %+v (were %+v), priority P%d", grandparent.revisions, before.revisions, priority(grandparent))
	}
	seed(t, db, `update issues set priority = 1 where key = 'REV-2'`)
	parent := read()
	if parent.revisions.Issues["REV-2"] <= grandparent.revisions.Issues["REV-2"] || priority(parent) != 1 {
		t.Fatalf("after the parent's own P1: revisions %+v (were %+v), priority P%d", parent.revisions, grandparent.revisions, priority(parent))
	}
	seed(t, db, `update issues set title = 'subject renamed' where key = 'REV-1'`)
	if renamed := read(); !maps.Equal(renamed.revisions.Issues, parent.revisions.Issues) {
		t.Fatalf("a title change moved the revisions: %+v, were %+v", renamed.revisions, parent.revisions)
	}
}

// A visible, unfinished issue of another project that waits on the subject is read as its
// dependent. The decision keys its revision by issue, and each project's by project.
func TestADecisionKeysRevisionsByIssueAndProject(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('INF', 'Infra', 'alice'), ('OTH', 'Other', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, priority) values
		  ('INF-1', 'INF', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', 2),
		  ('OTH-1', 'OTH', 1, 'dependent', '{"kind":"user","id":"alice"}', 'a', 0);
		insert into issue_links (issue_key, kind, target_key) values ('OTH-1', 'blocked_by', 'INF-1')`)
	read := func() ReadSet {
		t.Helper()
		loaded, err := Load(t.Context(), snapshot(t, db), "INF", nil, []string{"INF-1"}, nil, nil)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
		}
		return loaded.revisions
	}
	before := read()
	if _, ok := before.Issues["OTH-1"]; !ok {
		t.Fatalf("the decision carries no revision of the dependent OTH-1: %+v", before)
	}
	for _, project := range []string{"INF", "OTH"} {
		if _, ok := before.Projects[project]; !ok {
			t.Fatalf("the decision carries no revision of project %s: %+v", project, before)
		}
	}
	seed(t, db, `insert into project_rank_orders (project_key, rank_order) values ('OTH', 'board_rank_alone')`)
	if after := read(); after.Projects["OTH"] <= before.Projects["OTH"] || after.Projects["INF"] != before.Projects["INF"] {
		t.Fatalf("OTH's setting change: project revisions %+v, were %+v; want OTH's alone advanced", after.Projects, before.Projects)
	}
}

// The answer keeps the sequences the base answered in its read set; the revisions sit beside them.
func TestTheAnswerKeepsItsSequencesBesideTheRevisions(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee, last_seq) values ('REV', 'Revision', 'alice', 40);
		insert into issues (key, project_key, number, title, created_by, rank, priority, last_seq) values
		  ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', 2, 7)`)
	seed(t, db, `update issues set priority = 1 where key = 'REV-1'`)
	loaded, err := Load(t.Context(), snapshot(t, db), "REV", nil, []string{"REV-1"}, nil, nil)
	if err != nil || loaded.Unread != nil {
		t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
	}
	answer := BuildAnswer("REV", nil, []string{"REV-1"}, nil, []string{"REV-1"}, loaded)
	if answer.ReadSet.Issues["REV-1"] != 7 || answer.ReadSet.Projects["REV"] != 40 {
		t.Fatalf("read set = %+v, want the sequences 7 and 40", answer.ReadSet)
	}
	if answer.Revisions == nil || answer.Revisions.Issues["REV-1"] != 1 || answer.Revisions.Projects["REV"] != 0 {
		t.Fatalf("revisions = %+v, want REV-1 at 1 and REV at 0", answer.Revisions)
	}
}

// An issue or a project whose rank inputs never changed has no row in the revision tables, and
// the decision carries it at revision 0, present beside its sequence: the subject, its parent on
// the priority chain and its project, none with a row.
func TestAnInputWithNoRevisionRowReadsRevisionZero(t *testing.T) {
	db := storetest.Open(t)
	// Rows written by inserts alone: no update of a rank input runs, so no trigger advances a
	// revision. The parent is written on the subject's insert.
	seed(t, db, `insert into projects (key, name, default_assignee) values ('NOR', 'No rows', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, priority) values
		  ('NOR-1', 'NOR', 1, 'parent', '{"kind":"user","id":"alice"}', 'a', 1);
		insert into issues (key, project_key, number, title, created_by, rank, priority, parent_key) values
		  ('NOR-2', 'NOR', 2, 'subject', '{"kind":"user","id":"alice"}', 'b', null, 'NOR-1')`)
	var rows int
	if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from delivery_rank_issue_revisions)
		+ (select count(*) from delivery_rank_project_revisions)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("revision rows before the read = %d, %v; want none, the case under test", rows, err)
	}
	loaded, err := Load(t.Context(), snapshot(t, db), "NOR", nil, []string{"NOR-2"}, nil, nil)
	if err != nil || loaded.Unread != nil {
		t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
	}
	answer := BuildAnswer("NOR", nil, []string{"NOR-2"}, nil, []string{"NOR-2"}, loaded)
	if answer.Revisions == nil {
		t.Fatal("the answer carries no revisions")
	}
	for _, issue := range []string{"NOR-1", "NOR-2"} {
		if revision, present := answer.Revisions.Issues[issue]; !present || revision != 0 {
			t.Errorf("revision of %s = %d, present %t; want 0, present", issue, revision, present)
		}
	}
	if revision, present := answer.Revisions.Projects["NOR"]; !present || revision != 0 {
		t.Errorf("revision of NOR = %d, present %t; want 0, present", revision, present)
	}
}
