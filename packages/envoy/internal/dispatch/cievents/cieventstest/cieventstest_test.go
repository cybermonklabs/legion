package cieventstest_test

import (
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A head the Writer writes whole reads back from the record whole, with each run as given, and a
// run written alone, its suite never written, leaves the head holding a gap of that suite: the
// Writer's rows are the handlers' own, which the reader reads. Mutant: Head writes no suite (the
// first head reads not whole; fails).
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
