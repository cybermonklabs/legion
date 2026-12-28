package cieventstest_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A head the Writer writes whole reads back from the record whole, with each run as given, and a
// run written alone, its suite never written, leaves the head holding a gap of that suite: the
// Writer's rows are the handlers' own, which the reader reads, on the lane New activated long
// before them, each delivery carrying its suite's created_at. Mutants: Head writes no suite (the
// first head reads not whole; fails); New records no activation (the head reads lane_not_active;
// fails); neither a run's delivery nor its suite's carries created_at (the head reads
// before_activation; fails).
func TestAHeadTheWriterWritesWholeReadsBackWhole(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	w := cieventstest.New(t, pool)
	const repo, sha, lone = "acme/widgets", "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	w.Head(
		cieventstest.Run{Repo: repo, SHA: sha, Name: "unit", ID: 901, SuiteID: 77, Conclusion: "success", Title: "ok"},
		cieventstest.Run{Repo: repo, SHA: sha, Name: "lint", ID: 902, SuiteID: 77, Conclusion: "failure"},
		cieventstest.Run{Repo: repo, SHA: sha, Name: "CodeQL", ID: 903, SuiteID: 88, AppID: 57789, Conclusion: "success"},
	)
	head, err := cievents.Read(t.Context(), pool, repo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if !head.Known || !head.Whole() || len(head.Runs) != 3 {
		t.Fatalf("the head written whole reads known %t, whole %t, %d runs, gaps %+v; want known, whole, 3 runs", head.Known, head.Whole(), len(head.Runs), head.Missing)
	}
	byName := map[string]cievidence.CheckRun{}
	for _, run := range head.Runs {
		byName[run.Name] = run
	}
	if run := byName["unit"]; run.ID != 901 || run.AppID != cieventstest.GitHubActionsApp || run.Conclusion != cievidence.ConclusionSuccess ||
		run.CheckSuiteID != 77 || run.Output.Title != "ok" || run.StartedAt.IsZero() || run.CompletedAt.IsZero() {
		t.Errorf("unit reads %+v; want run 901 of GitHub Actions in suite 77, a success titled ok with its times", run)
	}
	if run := byName["CodeQL"]; run.AppID != 57789 {
		t.Errorf("CodeQL reads App %d, want 57789", run.AppID)
	}
	w.Runs(cieventstest.Run{Repo: repo, SHA: lone, Name: "unit", ID: 904, SuiteID: 99, Conclusion: "success"})
	alone, err := cievents.Read(t.Context(), pool, repo, lone)
	if err != nil {
		t.Fatal(err)
	}
	if !alone.Known || alone.Whole() {
		t.Errorf("a run written without its suite reads known %t, whole %t; want known and not whole", alone.Known, alone.Whole())
	}
}

// New records the lane's activation once, and only in a database that holds no control of the
// lane: two Writers of one database write one activation, and a lane a test suspended stays
// suspended, its heads reading the lane's gap. Mutant: New's insert without its where clause (the
// suspended lane's database gets a third control row; fails).
func TestNewActivatesOnlyALaneNoControlNames(t *testing.T) {
	t.Parallel()
	controls := func(t *testing.T, pool *store.Pool) []string {
		t.Helper()
		var ops []string
		if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(op order by generation), '{}') from ci_lane_controls`).Scan(&ops); err != nil {
			t.Fatal(err)
		}
		return ops
	}
	fresh := storetest.Open(t).Pool
	cieventstest.New(t, fresh)
	cieventstest.New(t, fresh)
	if got := controls(t, fresh); !slices.Equal(got, []string{"activate"}) {
		t.Errorf("two Writers of a fresh database leave controls %v, want one activation", got)
	}

	suspended := storetest.Open(t).Pool
	if _, err := suspended.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (2, 'activate', 'a2', 'd2', '2000-01-01T00:00:00Z', 0, 1, 'lane-control:2:a2', '{}'),
			(3, 'suspend', 's3', 'd3', '2000-01-02T00:00:00Z', 0, 2, 'lane-control:3:s3', '{}')`); err != nil {
		t.Fatal(err)
	}
	const repo, sha = "acme/widgets", "3333333333333333333333333333333333333333"
	cieventstest.New(t, suspended).Head(cieventstest.Run{Repo: repo, SHA: sha, Name: "unit", ID: 905, SuiteID: 78, Conclusion: "success"})
	if got := controls(t, suspended); !slices.Equal(got, []string{"activate", "suspend"}) {
		t.Errorf("a Writer of a database whose lane a test suspended leaves controls %v, want the test's activation and suspension", got)
	}
	head, err := cievents.Read(t.Context(), suspended, repo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if head.Whole() || !slices.Contains(head.Missing, cievents.Gap{Reason: cievents.GapLaneSuspended}) {
		t.Errorf("a head of the suspended lane reads whole %t, gaps %+v; want the lane's gap %s", head.Whole(), head.Missing, cievents.GapLaneSuspended)
	}
}
