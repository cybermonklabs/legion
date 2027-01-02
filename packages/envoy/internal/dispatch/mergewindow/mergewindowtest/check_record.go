package mergewindowtest

import (
	"hash/crc32"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	heldRunIDs     = int64(1) << 52
	heldStatusURL  = "https://example.invalid/mergewindowtest"
	unrelatedCheck = "mergewindowtest-unrelated"
)

type heldCheck struct {
	SHA               string
	ID                int64
	Name              string
	App               int64
	State, Conclusion string
}

// HoldChecks makes the CI record of repo hold the checks each of observations names: its HeadChecks
// at Head and its MergeChecks at MergeCommit, in place of those an earlier call wrote there. A nil
// HeadChecks leaves the head with none, and one without a check leaves it with a run of a check that
// nothing requires, so the record knows the head. The record keys a run by its id alone, so the low
// 16 bits of a run number get an id of their commit, also where an earlier call gave that number.
func HoldChecks(t testing.TB, pool *store.Pool, repo string, observations ...*mergewindow.GitHubReadiness) {
	t.Helper()
	wanted := map[string]map[heldCheck]mergewindow.GitHubCheckEvidence{}
	hold := func(sha string, checks []mergewindow.GitHubCheckEvidence) {
		if sha == "" {
			return
		}
		if wanted[sha] == nil {
			wanted[sha] = map[heldCheck]mergewindow.GitHubCheckEvidence{}
		}
		for _, check := range checks {
			held := heldCheck{SHA: sha, Name: check.Name, App: check.App, State: check.State, Conclusion: check.Conclusion}
			if check.Run != 0 {
				held.ID = heldRunID(sha, check.Run)
			}
			wanted[sha][held] = check
		}
	}
	for _, o := range observations {
		if o == nil {
			continue
		}
		var head, merge []mergewindow.GitHubCheckEvidence
		if o.HeadChecks != nil {
			if head = o.HeadChecks.Contexts; len(head) == 0 {
				head = []mergewindow.GitHubCheckEvidence{{Name: unrelatedCheck, Run: 1<<16 - 1, App: cieventstest.GitHubActionsApp, State: "COMPLETED", Conclusion: "SUCCESS"}}
			}
		}
		if o.MergeChecks != nil {
			merge = o.MergeChecks.Contexts
		}
		hold(o.Head, head)
		hold(o.MergeCommit, merge)
	}
	stored := heldChecks(t, pool, repo, wanted)
	var changed []string
	var completed, running []cieventstest.Run
	var statuses []cieventstest.Status
	for sha, checks := range wanted {
		if maps.EqualFunc(stored[sha], checks, func(bool, mergewindow.GitHubCheckEvidence) bool { return true }) {
			continue
		}
		changed = append(changed, sha)
		for held, check := range checks {
			if held.ID == 0 {
				statuses = append(statuses, cieventstest.Status{Repo: repo, SHA: sha, Context: held.Name, State: strings.ToLower(held.State),
					CreatedAt: check.At, TargetURL: heldStatusURL})
				continue
			}
			run := cieventstest.Run{Repo: repo, SHA: sha, Name: held.Name, ID: held.ID, SuiteID: held.ID, AppID: held.App,
				Status: strings.ToLower(held.State), Conclusion: strings.ToLower(held.Conclusion)}
			if held.State == "COMPLETED" {
				run.CompletedAt = check.At
				completed = append(completed, run)
			} else {
				run.StartedAt = check.At
				running = append(running, run)
			}
		}
	}
	if len(changed) == 0 {
		return
	}
	for statement, own := range map[string]any{
		`delete from ci_check_runs where lower(repo) = lower($1) and head_sha = any($2) and check_run_id >= $3`:     heldRunIDs,
		`delete from ci_check_suites where lower(repo) = lower($1) and head_sha = any($2) and check_suite_id >= $3`: heldRunIDs,
		`delete from ci_workflow_runs where lower(repo) = lower($1) and head_sha = any($2) and run_id >= $3`:        heldRunIDs,
		`delete from ci_commit_statuses where lower(repo) = lower($1) and head_sha = any($2) and target_url = $3`:   heldStatusURL,
	} {
		if _, err := pool.Exec(t.Context(), statement, repo, changed, own); err != nil {
			t.Fatalf("mergewindowtest: clear the checks of %v: %v", changed, err)
		}
	}
	writer := cieventstest.New(t, pool)
	writer.Head(completed...)
	writer.Runs(running...)
	writer.Statuses(statuses...)
}

func heldRunID(sha string, run int64) int64 {
	return heldRunIDs + int64(crc32.ChecksumIEEE([]byte(sha)))<<16 + run&(1<<16-1)
}

func heldChecks(t testing.TB, pool *store.Pool, repo string, wanted map[string]map[heldCheck]mergewindow.GitHubCheckEvidence) map[string]map[heldCheck]bool {
	t.Helper()
	shas := make([]string, 0, len(wanted))
	for sha := range wanted {
		shas = append(shas, sha)
	}
	rows, err := pool.Query(t.Context(), `select head_sha, check_run_id, name, app_id, upper(status), upper(conclusion)
			from ci_check_runs where lower(repo) = lower($1) and head_sha = any($2) and check_run_id >= $3
		union all select head_sha, 0, context, 0, upper(state), ''
			from ci_commit_statuses where lower(repo) = lower($1) and head_sha = any($2) and target_url = $4`, repo, shas, heldRunIDs, heldStatusURL)
	if err != nil {
		t.Fatalf("mergewindowtest: read the checks the record holds: %v", err)
	}
	defer rows.Close()
	stored := map[string]map[heldCheck]bool{}
	for rows.Next() {
		var held heldCheck
		if err := rows.Scan(&held.SHA, &held.ID, &held.Name, &held.App, &held.State, &held.Conclusion); err != nil {
			t.Fatalf("mergewindowtest: read the checks the record holds: %v", err)
		}
		if stored[held.SHA] == nil {
			stored[held.SHA] = map[heldCheck]bool{}
		}
		stored[held.SHA][held] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("mergewindowtest: read the checks the record holds: %v", err)
	}
	return stored
}
