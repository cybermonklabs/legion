// Package legionfacts computes one issue's stored Legion facts and writes them to issue_facts
// (dispatch://INFRA-2915), with the issues Legion sessions filed, which it writes to
// issue_filings (dispatch://INFRA-2916). The facts are computed once and stored as rows, so a
// reader of them reads rows and computes nothing but the close of each open part at its own
// clock (Row.At): the board reads a project's open rows and the closed rows it shows, and joins
// the two (ReadOpen, ReadShownClosed, Join), and a reader of the Legion measures reads the issues
// closed in a window (ReadClosedIn) and the filings made in one (ReadFilingsIn).
//
// The computation holds no loop and no lease: facts.go answers the rows and the filings of a key
// set (computeKeys) or of a whole project (ComputeProject), and store.go writes them (WriteProject,
// WriteFilings). Run is the loop that decides when to call either, under one lease and woken by
// the feeds a row is computed from (consumer.go).
//
// The numbers are the metrics package's: each computation reads a population and calls
// metrics.ProjectFactsClosed, which is the one computation of the per-issue facts as a row holds
// them, each issue's facts closed at the newest input they read with how fast each grows after
// it, and the filings are metrics.ProjectFilings over the same population. Nothing here states a
// rule of its own, so a stored row can never disagree with the number a page computes. Neither
// read calls GitHub: a pass makes no GitHub call, and metrics documents that a merge time
// Dispatch does not hold leaves that issue with none.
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

// Row is one issue's stored Legion facts, the row issue_facts holds: the facts the computation
// closed at the newest input they read (metrics.ClosedFacts, embedded, so each fact has the one
// name the computation gives it and a new fact is stored and grown with no list of its own to
// edit), beside what no computation of the facts answers: the project and the issue, why the
// issue waits, its repository, how many tuples its plans and its runs hold and when the row was
// written. The migration that creates the table states what each column means (20261117100000),
// and the one that adds plan_tuples and run_tuples states what those columns mean
// (20261128041128). A fact's column is its name in snake case but for PhaseHours, which is
// hours_by_phase, Tree, which is root_key, and the two hours after the first review,
// implementing_after_first_review and testing_after_first_review.
// Root is no column: a read sets it from root_key (scanRow), as the computation answers it.
//
// PhaseHours holds the board's column ids, a column with no hours left out, so an issue whose
// work took no measured time holds an empty map and still has a row: a row means Legion worked
// the issue. WaitingReason is "" where the issue waits on nothing, which the column holds as
// null, and Repo is "" where no repository resolves, which the column holds as null too.
// WorkFirstAt and WorkLastAt are nil until the issue has measured work. Bars holds every one of
// the seven bars and a bar for each role an issue's plan defines whose step the issue's timeline
// holds (barsOf in legion/metrics), and IdleByRole every one of the six roles. UpdatedAt is when
// the row was written, never when it was read. PlanTuples is the count of the tuples of the
// issue's plan nodes that the computation read (metrics.Issue.PlanTuples), and RunTuples the count
// of the tuples of its runs that it read (metrics.Issue.RunTuples), which no reader of the facts
// reads: the consumer compares each with the count now to find a plan or run write it never heard
// of (workflowMoved).
//
// The facts are closed at AsOf, the newest input the issue's facts read: every part of the issue
// still running at it - its current phase, its current segment, its current wait - began at or
// before AsOf, and Growth is how fast each fact grows after it (metrics.Growth, empty for a
// closed issue). A row as stored holds the facts as of AsOf, which no clock moves; a reader gives
// them at its own clock with At, which is the one computation a read makes.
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

// Filing is one issue a Legion session filed, the row issue_filings holds (migration
// 20261117100007): the project whose session filed it, and the filing as metric 4 classes it
// (metrics.IssueFiling, embedded): the filed issue (Key), when (At), the role (Filer) and the
// issue that filed it and the phase that issue was in, the class, and the filed issue's tree root
// as it stands now (Root). FilerIssue and FilerPhase are "" for a filing by the controller, which
// works no issue.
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

// ComputeProject answers the rows of every issue of the project with Legion phase work, open or
// closed, each closed at the newest input its facts read, and every filing a Legion session of
// the project ever made, from one population read up to now (metrics.ReadProject): the whole
// read of a project, which the consumer writes whole.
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

// DefaultRepo is the repository ReadRepos answers for an issue whose own chain names none: the
// project's default repository, whichever it is. A reader takes it as the project's default at
// read time, so a write of a project's default repository rewrites no stored row: only the cut of
// the issues that reach a repository through the default moves, at read time
// (dispatch://INFRA-2916, plan D1 (vi)). No repository name starts with ':'.
const DefaultRepo = ":default"

var reposStatement = `
	with recursive subjects as (select unnest($1::text[]) as key), ` + refs.IssueRepoTerms + `
	select i.key, coalesce(repo.owned, '` + DefaultRepo + `'), ` + refs.IssueRepoTooDeep + `
	from issues i ` + refs.IssueRepoJoin + `
	where i.key = any($1::text[])`

// ReadRepos is the repository each of the keys resolves to, by key: the nearest repository its
// own chain names (the issue's, or an ancestor's), else DefaultRepo, which stands for its
// project's default repository; no entry for a key that is no issue. It is the repository a pass
// stores in a row of issue_facts, which a reader cuts an issue and a filing by. A parent chain the
// walk could not finish names no answer either: the issue page refuses
// such an issue rather than answer its project's default, which would be a wrong one, and a
// refusal here would stop every pass of the project's facts for good. The row holds no repository
// for it.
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
