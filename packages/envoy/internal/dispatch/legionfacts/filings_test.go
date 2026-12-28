package legionfacts

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheConsumerStoresEachLegionFilingAsMetricsClassesItAndMovesItsRootWithItsTree(t *testing.T) {
	run := newConsumer(t, 3)
	project := run.fixture.Project
	run.pass(t)
	whole := run.filings(t)
	compareFilings(t, run, project, "the whole read", whole)
	if len(whole) == 0 {
		t.Fatal("the rig's history holds no Legion filing, so this check has nothing to compare")
	}
	if len(whole) != 3*len(run.fixture.Roots) {
		t.Errorf("the whole read stored %d filings, want the 3 the architect of each of the %d trees made", len(whole), len(run.fixture.Roots))
	}
	for tree, root := range run.fixture.Roots {
		for _, key := range run.fixture.Keys[tree*6+1 : tree*6+4] {
			got, has := whole[key]
			switch {
			case !has:
				t.Errorf("%s was filed by %s's architect and the whole read stored no filing of it", key, root)
			case got.Filer != "architect" || got.FilerIssue != root || got.Class != metrics.ClassInTreeAtDesign || got.Root != root:
				t.Errorf("%s is stored as %s, want class %s by the architect of %s under %s", key, showFiling(got), metrics.ClassInTreeAtDesign, root, root)
			}
		}
	}

	treeStart := run.fixture.To.Add(-60 * time.Hour)
	at := func(hours float64) time.Time { return treeStart.Add(time.Duration(hours * float64(time.Hour))) }
	root, implemented, reviewed := run.fixture.Keys[0], run.fixture.Keys[1], run.fixture.Keys[2]
	otherRoot, otherImplemented := run.fixture.Keys[6], run.fixture.Keys[7]
	run.exec(t, "add a project of its own for a filing across projects",
		`insert into projects (key, name, default_assignee, next_number) values ('OTHER', 'OTHER', 'alice', 2)`)
	controller := `{"kind":"session","id":"s-controller","origin":{"session_title":"Legion controller · ` + project + `"}}`
	byController := run.fileIssue(t, project, 901, "", controller, at(9))
	later := run.fileIssue(t, project, 902, root, legiontest.SessionActor("implementer", implemented), at(10))
	outside := run.fileIssue(t, project, 903, "", legiontest.SessionActor("reviewer", reviewed), at(27))
	across := run.fileIssue(t, "OTHER", 1, "", legiontest.SessionActor("implementer", otherImplemented), at(12))
	run.pass(t)
	added := run.filings(t)
	compareFilings(t, run, project, "the pass that read the new filings", added)
	for _, want := range []struct {
		key, class, filer, phase, root string
	}{
		{byController, metrics.ClassByTheController, "controller", "", byController},
		{later, metrics.ClassInTreeLater, "implementer", "implementing", root},
		{outside, metrics.ClassOutOfTree, "reviewer", "reviewing", outside},
		{across, metrics.ClassOutOfTree, "implementer", "implementing", across},
	} {
		got, has := added[want.key]
		switch {
		case !has:
			t.Errorf("%s was filed by a Legion session of %s and has no stored filing", want.key, project)
		case got.Class != want.class || got.Filer != want.filer || got.FilerPhase != want.phase || got.Root != want.root:
			t.Errorf("%s is stored as %s, want class %s by %s in %q under %s",
				want.key, showFiling(got), want.class, want.filer, want.phase, want.root)
		}
	}

	run.exec(t, "move the filed issue under another root", `update issues set parent_key = $1 where key = $2`, otherRoot, outside)
	run.writeEventAs(t, outside, `{"kind":"user","id":"alice"}`, "issue.updated", `{"changed":["parent"]}`, run.at.Add(-time.Hour))
	run.pass(t)
	moved := run.filings(t)
	compareFilings(t, run, project, "the pass after the move", moved)
	if got := moved[outside]; got.Root != otherRoot || got.Class != metrics.ClassOutOfTree {
		t.Errorf("%s moved under %s and is stored as %s, want root %s and the class out_of_tree",
			outside, otherRoot, showFiling(got), otherRoot)
	}
	for key, was := range added {
		if key != outside && !sameFiling(moved[key], was) {
			t.Errorf("%s moved from %s to %s, and nothing moved it", key, showFiling(was), showFiling(moved[key]))
		}
	}
	t.Logf("%s: %d filings after the whole read, %d after the events feed's four (%s %s, %s %s, %s %s, %s %s), and %s's root went %s to %s after its parent link moved",
		project, len(whole), len(added), byController, added[byController].Class, later, added[later].Class,
		outside, added[outside].Class, across, added[across].Class, outside, added[outside].Root, moved[outside].Root)
}

func compareFilings(t *testing.T, run *consumer, project, when string, stored map[string]Filing) {
	t.Helper()
	population, err := metrics.ReadProject(t.Context(), run.database.Pool, project, run.at)
	if err != nil {
		t.Fatalf("%s: read the history of %s: %v", when, project, err)
	}
	want := map[string]Filing{}
	for _, filed := range metrics.ProjectFilings(population) {
		want[filed.Key] = Filing{Project: project, IssueFiling: metrics.IssueFiling{
			FiledIssue: filed.FiledIssue, Root: population.TreeRoot(filed.Key),
		}}
	}
	if got, wanted := slices.Sorted(maps.Keys(stored)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, wanted) {
		t.Errorf("%s: the stored filings are %v, want the %v metric 4 classes", when, got, wanted)
	}
	classes := map[string]int{}
	for key, filing := range want {
		classes[filing.Class]++
		if got := stored[key]; !sameFiling(got, filing) {
			t.Errorf("%s: %s is stored as %s, want %s", when, key, showFiling(got), showFiling(filing))
		}
	}
	t.Logf("%s: %d stored filings of %s compared with metric 4's filings of the history, by class %v", when, len(want), project, classes)
}

func sameFiling(got, want Filing) bool {
	return got.Project == want.Project && got.Key == want.Key && got.At.Equal(want.At) &&
		got.Filer == want.Filer && got.FilerIssue == want.FilerIssue &&
		got.FilerPhase == want.FilerPhase && got.Class == want.Class && got.Root == want.Root
}

func (c *consumer) filings(t *testing.T) map[string]Filing {
	t.Helper()
	return c.filingsOf(t, c.fixture.Project)
}

func (c *consumer) filingsOf(t *testing.T, project string) map[string]Filing {
	t.Helper()
	read, err := readFilings(t.Context(), c.database.Pool, project, `where project_key = $1`, project)
	if err != nil {
		t.Fatalf("read the stored filings of %s: %v", project, err)
	}
	stored := make(map[string]Filing, len(read))
	for _, filing := range read {
		stored[filing.Key] = filing
	}
	return stored
}

func (c *consumer) fileIssue(t *testing.T, project string, number int, parent, actor string, at time.Time) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	var parentKey *string
	if parent != "" {
		parentKey = &parent
	}
	c.exec(t, "write the filed issue "+key, `
		insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		values ($1, $2, $3, 'A filed issue', 'triage', $4, $5, $6::jsonb, $7)
	`, key, project, number, fmt.Sprintf("%08d", number), parentKey, actor, at)
	c.writeEventAs(t, key, actor, "issue.created", fmt.Sprintf(`{"status":"triage","parent":%q}`, parent), at)
	return key
}

func (c *consumer) writeEventAs(t *testing.T, issue, actor, kind, payload string, at time.Time) {
	t.Helper()
	c.exec(t, "write an event of "+issue, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
		        $2, $3::jsonb, $4::jsonb, false, $5)
	`, issue, kind, actor, payload, at)
}

func showFiling(filing Filing) string {
	return fmt.Sprintf("%s filed %s by %s of %q in %q, class %s, root %q",
		filing.Key, filing.At.UTC().Format(time.RFC3339), filing.Filer, filing.FilerIssue,
		filing.FilerPhase, filing.Class, filing.Root)
}

// TestFilingReadersRequireTheFilingProjectAndEveryNamedIssueProject sends the session feed under a recorder of its own,
// so the index check at the end of the process, which judges what the server sends for a request, does not judge it:
// only the facts pass sends that feed, as the tables' owner. A route that starts to send it has to take it out of here.
func TestFilingReadersRequireTheFilingProjectAndEveryNamedIssueProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	request := storetest.Request(t, database)
	owner := storetest.RequestAsOwner(t, database)
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, visibility)
		select key, key, 'alice', 'private' from unnest(array['FILING', 'FILED', 'FILER', 'ROOT']) key`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by) values
		('FILING-1', 'FILING', 1, 'Local filing', '00000001', '{"kind":"user","id":"alice"}'),
		('FILED-1', 'FILED', 1, 'Filed issue', '00000001', '{"kind":"user","id":"alice"}'),
		('FILER-2', 'FILER', 2, 'Filer issue', '00000002', '{"kind":"user","id":"alice"}'),
		('ROOT-1', 'ROOT', 1, 'Filed root', '00000001', '{"kind":"user","id":"alice"}')`)
	cross := Filing{Project: "FILING", IssueFiling: metrics.IssueFiling{
		FiledIssue: metrics.FiledIssue{
			Key: "FILED-1", At: at, Filer: "implementer", FilerIssue: "FILER-2",
			FilerPhase: "implementing", Class: metrics.ClassOutOfTree,
		},
		Root: "ROOT-1",
	}}
	local := Filing{Project: "FILING", IssueFiling: metrics.IssueFiling{
		FiledIssue: metrics.FiledIssue{
			Key: "FILING-1", At: at, Filer: "controller", Class: metrics.ClassByTheController,
		},
		Root: "FILING-1",
	}}
	if err := WriteFilings(ctx, database.Pool, FilingsWrite{
		Project: "FILING", Filings: []Filing{cross, local}, Build: "older-build",
	}); err != nil {
		t.Fatal(err)
	}
	exec(`insert into issue_facts_computed (project_key, computed_at, computed_rows, computed_build)
		values ('FILING', $1, 0, 'reader-build')`, at)
	exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ('FILED-1', 1, 'issue.created', '{"kind":"session","id":"filing-reader-session"}',
			'{}', false, $1)`, at)
	for _, row := range []struct {
		name    string
		pool    *store.Pool
		sees    []string
		filings []Filing
		filed   []sessionFiling
		local   int
		cross   int
		isOwner bool
	}{
		{
			name: "owner with no projects", pool: owner.Pool, isOwner: true,
			filings: []Filing{cross, local}, local: 1, cross: 1,
			filed: []sessionFiling{{issue: "FILED-1", session: "filing-reader-session", project: "FILING", role: "implementer", filer: "FILER-2"}},
		},
		{
			name: "all required projects", pool: request.Pool, sees: []string{"FILING", "FILED", "FILER", "ROOT"},
			filings: []Filing{cross, local}, local: 1, cross: 1,
			filed: []sessionFiling{{issue: "FILED-1", session: "filing-reader-session", project: "FILING", role: "implementer", filer: "FILER-2"}},
		},
		{
			name: "without filing project", pool: request.Pool, sees: []string{"FILED", "FILER", "ROOT"},
			filed: []sessionFiling{{issue: "FILED-1", session: "filing-reader-session"}},
		},
		{
			name: "without filed issue project", pool: request.Pool, sees: []string{"FILING", "FILER", "ROOT"},
			filings: []Filing{local}, local: 1,
		},
		{
			name: "without filer issue project", pool: request.Pool, sees: []string{"FILING", "FILED", "ROOT"},
			filings: []Filing{local}, local: 1,
			filed: []sessionFiling{{issue: "FILED-1", session: "filing-reader-session"}},
		},
		{
			name: "without root project", pool: request.Pool, sees: []string{"FILING", "FILED", "FILER"},
			filings: []Filing{local}, local: 1,
			filed: []sessionFiling{{issue: "FILED-1", session: "filing-reader-session"}},
		},
		{
			name: "filing project alone", pool: request.Pool, sees: []string{"FILING"},
			filings: []Filing{local}, local: 1,
		},
		{
			name: "filed issue project alone", pool: request.Pool, sees: []string{"FILED"},
			filed: []sessionFiling{{issue: "FILED-1", session: "filing-reader-session"}},
		},
		{name: "filer issue project alone", pool: request.Pool, sees: []string{"FILER"}},
		{name: "root project alone", pool: request.Pool, sees: []string{"ROOT"}},
		{name: "no projects", pool: request.Pool},
	} {
		t.Run(row.name, func(t *testing.T) {
			viewer := store.WithViewer(ctx, store.Viewer{Person: "reader", Sees: row.sees})
			tx, err := row.pool.BeginTx(viewer, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var role string
			var owns bool
			if err := tx.QueryRow(ctx, `select current_user::text,
				(select relowner = (select oid from pg_roles where rolname = current_user)
					from pg_class where oid = 'issue_filings'::regclass)`).Scan(&role, &owns); err != nil {
				t.Fatal(err)
			}
			if owns != row.isOwner || !row.isOwner && role != "dispatch_app" {
				t.Fatalf("filing readers run as %q, table owner=%t, want owner=%t", role, owns, row.isOwner)
			}
			got, err := ReadFilingsIn(ctx, tx, "FILING", at, at.Add(24*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(got, row.filings, sameFiling) {
				t.Fatalf("filing window = %+v, want %+v", got, row.filings)
			}
			outside, err := ReadFilingsIn(ctx, tx, "FILING", at.Add(time.Microsecond), at.Add(24*time.Hour))
			if err != nil || len(outside) != 0 {
				t.Fatalf("window after the filings = %+v (%v), want no filings", outside, err)
			}
			for _, keys := range [][]string{{"FILED-1", "FILING-1"}, {"FILER-2", "FILING-1"}} {
				scoped, err := filingsToCompute(ctx, tx, "FILING", keys, nil)
				if err != nil {
					t.Fatal(err)
				}
				want := make([]string, 0, len(row.filings))
				for _, filing := range row.filings {
					want = append(want, filing.Key)
				}
				if !slices.Equal(scoped, want) {
					t.Fatalf("filings scoped by %v = %v, want %v", keys, scoped, want)
				}
			}
			other, err := otherBuildsFilings(ctx, tx, "reader-build")
			if err != nil {
				t.Fatal(err)
			}
			wantOther := map[string][]string{}
			for _, filing := range row.filings {
				wantOther["FILING"] = append(wantOther["FILING"], filing.Key)
			}
			if !reflect.DeepEqual(other, wantOther) {
				t.Fatalf("other-build filings = %v, want %v", other, wantOther)
			}
			feed, _ := storetest.WithOwnRequestStatements(ctx)
			touched, filed, err := sessionIssues(feed, tx, []string{"filing-reader-session"}, nil, nil)
			if err != nil || len(touched) != 0 || !reflect.DeepEqual(filed, row.filed) {
				t.Fatalf("session filing feed = %+v, %+v (%v), want no touches and %+v", touched, filed, err, row.filed)
			}
			requireFilingParts(t, at, got, row.local, row.cross)
		})
	}
}

func requireFilingParts(t *testing.T, day time.Time, filings []Filing, local, cross int) {
	t.Helper()
	filed := make([]metrics.IssueFiling, len(filings))
	for index, filing := range filings {
		filed[index] = filing.IssueFiling
	}
	parts := metrics.SplittingDay(day, nil, filed)
	if len(parts) != 21 {
		t.Fatalf("splitting aggregate returned %d parts, want 21", len(parts))
	}
	for _, part := range parts {
		want := 0
		switch part.Series {
		case "filed:by_the_controller", "filed:by_the_controller:roots":
			want = local
		case "filed:out_of_tree", "filed:out_of_tree:children":
			want = cross
		}
		if part.N != want || part.Sum == nil || *part.Sum != float64(want) {
			t.Errorf("splitting part %s = %+v, want n=%d and sum=%d", part.Series, part, want, want)
		}
	}
}
