package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadRequiredChecks replaces the HeadChecks and MergeChecks of each observation of repo by what
// the CI record holds in q's snapshot of the checks its Rules require, at its head and at GitHub's
// test merge commit. The head's set stays nil where the record does not hold the head. A test merge
// commit the record does not hold has an empty set, so the head's checks count. Either set is nil
// where the record cannot decide a required check, and the test merge commit's without a conflict
// result that answers it. q is a store.Pool or a transaction ReadHeads accepts.
func ReadRequiredChecks(ctx context.Context, q store.Queryer, repo string, observations []*mergewindow.GitHubReadiness) error {
	type place struct {
		o    *mergewindow.GitHubReadiness
		head bool
	}
	var refs []cievents.HeadRef
	var places []place
	for _, o := range observations {
		if o == nil {
			continue
		}
		o.HeadChecks, o.MergeChecks = nil, nil
		if o.Rules == nil {
			continue
		}
		refs, places = append(refs, cievents.HeadRef{Repo: repo, SHA: o.Head}), append(places, place{o, true})
		if o.MergeCommit != "" && o.Conflict == mergewindow.MergeableYes && !o.NonCandidate {
			refs, places = append(refs, cievents.HeadRef{Repo: repo, SHA: o.MergeCommit}), append(places, place{o, false})
		}
	}
	records, err := cievents.ReadHeads(ctx, q, refs)
	if err != nil {
		return fmt.Errorf("read the required checks of %s: %w", repo, err)
	}
	for i, at := range places {
		set := requiredChecks(records[i], refs[i].SHA, at.o.Rules.Required)
		switch {
		case !at.head:
			at.o.MergeChecks = set
		case records[i].Known:
			at.o.HeadChecks = set
		}
	}
	return nil
}

func requiredChecks(record cievents.Head, sha string, required []string) *mergewindow.GitHubReadinessChecks {
	set := &mergewindow.GitHubReadinessChecks{Commit: sha, Contexts: []mergewindow.GitHubCheckEvidence{}}
	if !record.Known {
		return set
	}
	for _, name := range required {
		if !mergewindow.IsMergeOutputCheck(name) && slices.ContainsFunc(record.Touching(name), func(gap cievents.Gap) bool {
			return gap.Reason != cievents.GapSuiteRunning
		}) {
			return nil
		}
		newest := map[int64]cievidence.CheckRun{}
		for _, run := range record.Runs {
			if run.Name == name && run.ID > newest[run.AppID].ID {
				newest[run.AppID] = run
			}
		}
		runs := make([]mergewindow.GitHubCheckEvidence, 0, len(newest))
		for app, run := range newest {
			check := mergewindow.GitHubCheckEvidence{Name: name, App: app, Run: run.ID,
				State: strings.ToUpper(string(run.Status)), Conclusion: strings.ToUpper(string(run.Conclusion)), At: run.CompletedAt}
			switch completed := run.Status == cievidence.RunCompleted; {
			case !completed:
				check.Conclusion, check.At = "", run.StartedAt
			case beforeNewestAttempt(record, run):
				check.State, check.Conclusion, check.At = strings.ToUpper(string(cievidence.RunInProgress)), "", run.StartedAt
			}
			runs = append(runs, check)
		}
		slices.SortFunc(runs, func(a, b mergewindow.GitHubCheckEvidence) int { return cmp.Compare(a.App, b.App) })
		set.Contexts = append(set.Contexts, runs...)
		for _, status := range record.Statuses {
			if status.Context == name {
				set.Contexts = append(set.Contexts, mergewindow.GitHubCheckEvidence{Name: name,
					State: strings.ToUpper(string(status.State)), At: status.CreatedAt})
			}
		}
	}
	return set
}

func beforeNewestAttempt(record cievents.Head, run cievidence.CheckRun) bool {
	newest := record.UnheldAttempts[run.CheckSuiteID]
	for _, suite := range record.Suites {
		if suite.ID == run.CheckSuiteID && !suite.Current {
			newest = suite.NewestAttempt
		}
	}
	return max(1, record.Placed[run.ID]) < newest
}

func recordHeadChecks(ctx context.Context, tx pgx.Tx, repo string, number int, sha string, record cievents.Head) error {
	if err := storeHeadChecksForOlderServer(ctx, tx, repo, number, sha, record); err != nil {
		return err
	}
	return oweWindowTaskReadiness(ctx, tx, repo, number, "")
}

func storeHeadChecksForOlderServer(ctx context.Context, tx pgx.Tx, repo string, number int, sha string, record cievents.Head) error {
	var required []string
	err := tx.QueryRow(ctx, `select array(select jsonb_array_elements_text(github_readiness->'rules'->'required'))
		from pull_request_window_facts where repo = $1 and number = $2 and github_readiness->>'head' = $3
			and jsonb_typeof(github_readiness->'rules'->'required') = 'array' for update`, repo, number, sha).Scan(&required)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var set *mergewindow.GitHubReadinessChecks
	if record.Known {
		set = requiredChecks(record, sha, required)
	}
	_, err = tx.Exec(ctx, `update pull_request_window_facts
		set github_readiness = jsonb_set(github_readiness, '{head_checks}', coalesce($3::jsonb, 'null'::jsonb))
		where repo = $1 and number = $2 and github_readiness->'head_checks' is distinct from coalesce($3::jsonb, 'null'::jsonb)`, repo, number, set)
	return err
}
