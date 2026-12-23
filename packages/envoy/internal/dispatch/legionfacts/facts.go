package legionfacts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Row struct {
	Project string
	Issue   string
	metrics.ClosedFacts
	WaitingReason string
	Repo          string
	PlanTuples    int64
	RunTuples     int64
	UpdatedAt     time.Time
}

type Filing struct {
	Project string
	metrics.IssueFiling
}

func computeKeys(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *metrics.Kept) ([]Row, []Filing, error) {
	return computeKeysWith(ctx, metrics.ReadIssues, pool, project, keys, filed, now, kept)
}

type issuesRead func(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *metrics.Kept) (*metrics.Population, error)

func computeKeysWith(ctx context.Context, read issuesRead, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *metrics.Kept) ([]Row, []Filing, error) {
	if len(keys) == 0 && len(filed) == 0 {
		return nil, nil, nil
	}
	population, err := read(ctx, pool, project, keys, filed, now, kept)
	if err != nil {
		return nil, nil, err
	}
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	rows, err := rowsOf(ctx, pool, population, project, wanted, now)
	if err != nil {
		return nil, nil, err
	}
	return rows, filingsOf(population, project), nil
}

func ComputeProject(ctx context.Context, pool *store.Pool, project string, now time.Time) ([]Row, []Filing, error) {
	population, err := metrics.ReadProject(ctx, pool, project, now)
	if err != nil {
		return nil, nil, err
	}
	rows, err := rowsOf(ctx, pool, population, project, nil, now)
	if err != nil {
		return nil, nil, err
	}
	return rows, filingsOf(population, project), nil
}

func rowsOf(ctx context.Context, q store.Queryer, population *metrics.Population, project string, wanted map[string]bool, now time.Time) ([]Row, error) {
	line := legion.NewWaitingLine(legion.WaitingLineInput{
		Admission: population.Admission,
		Issue:     func(key string) (legion.LineIssue, bool) { return lineIssue(population, key) },
		Tree:      population.TreeNode,
	})
	facts := metrics.ProjectFactsClosed(population, wanted)
	keys := slices.Sorted(maps.Keys(facts))
	repos, err := ReadRepos(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(keys))
	for _, key := range keys {
		issue := population.Issues[key]
		rows = append(rows, Row{
			Project:       project,
			Issue:         key,
			ClosedFacts:   facts[key],
			WaitingReason: reasonOf(line, issue),
			Repo:          repos[key],
			PlanTuples:    issue.PlanTuples,
			RunTuples:     issue.RunTuples,
			UpdatedAt:     now,
		})
	}
	return rows, nil
}

func filingsOf(population *metrics.Population, project string) []Filing {
	filings := []Filing{}
	for _, filed := range metrics.ProjectFilings(population) {
		filings = append(filings, Filing{Project: project, IssueFiling: filed})
	}
	return filings
}

const DefaultRepo = ":default"

var reposStatement = `
	with recursive subjects as (select unnest($1::text[]) as key), ` + refs.IssueRepoTerms + `
	select i.key, coalesce(repo.owned, '` + DefaultRepo + `'), ` + refs.IssueRepoTooDeep + `
	from issues i ` + refs.IssueRepoJoin + `
	where i.key = any($1::text[])`

func ReadRepos(ctx context.Context, q store.Queryer, keys []string) (map[string]string, error) {
	repos := map[string]string{}
	if len(keys) == 0 {
		return repos, nil
	}
	rows, err := q.Query(ctx, reposStatement, keys)
	if err != nil {
		return nil, fmt.Errorf("resolve the repositories of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, repo string
		var tooDeep bool
		if err := rows.Scan(&key, &repo, &tooDeep); err != nil {
			return nil, fmt.Errorf("resolve the repositories of %d issues: %w", len(keys), err)
		}
		if !tooDeep {
			repos[key] = repo
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("resolve the repositories of %d issues: %w", len(keys), err)
	}
	return repos, nil
}

func lineIssue(population *metrics.Population, key string) (legion.LineIssue, bool) {
	issue := population.Issues[key]
	if issue == nil || !carriedByTheNewestRead(issue) {
		return legion.LineIssue{}, false
	}
	phase, _ := newestPhase(issue)
	return legion.LineIssue{Phase: phase, Slot: newestSlot(issue)}, true
}

func carriedByTheNewestRead(issue *metrics.Issue) bool {
	for _, marks := range issue.Observed {
		if len(marks) > 0 && marks[len(marks)-1].Value != "null" {
			return true
		}
	}
	return false
}

func reasonOf(line *legion.WaitingLine, issue *metrics.Issue) string {
	if issue == nil {
		return ""
	}
	phase, phaseSince := newestPhase(issue)
	waiting := legion.CardWaiting(legion.WaitingInput{
		Phase:        phase,
		Column:       line.Column(issue.Key),
		WaitingPlace: line.Place(issue.Key),
		BlockedBy:    line.BlockedBy(issue.Key),
		PhaseSince:   phaseSince,
		WaitingOn:    newestWait(issue),
	})
	if waiting == nil {
		return ""
	}
	return waiting.Reason
}

func newestPhase(issue *metrics.Issue) (string, *time.Time) {
	marks := issue.Observed[legion.FieldPhase]
	if len(marks) == 0 {
		return "", nil
	}
	newest := marks[len(marks)-1]
	since := newest.At.UTC()
	return legion.JSONString([]byte(newest.Value)), &since
}

func newestSlot(issue *metrics.Issue) *int {
	marks := issue.Observed[legion.FieldSlot]
	if len(marks) == 0 {
		return nil
	}
	slot, _ := legion.ParseSlot([]byte(marks[len(marks)-1].Value))
	return slot
}

func newestWait(issue *metrics.Issue) *legion.Wait {
	marks := issue.Observed[legion.FieldWaitingOn]
	if len(marks) == 0 {
		return nil
	}
	wait, _ := legion.ParseWait([]byte(marks[len(marks)-1].Value))
	return wait
}
