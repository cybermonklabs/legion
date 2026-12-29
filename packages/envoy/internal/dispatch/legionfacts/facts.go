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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

// computeKeys answers the rows of the named issues, each closed at the newest input its facts
// read (metrics.ProjectFactsClosed), and the filings of the filed issues filed names that a
// Legion session of the project filed, computed over one population read up to now
// (metrics.ReadIssues). That population is wider than the keys asked for, because an issue's
// hours read its whole tree and a filing reads its filer's issue, and the rows of the keys alone
// are kept: a key that carries no Legion phase work gets no row, as it gets no facts entry. It is
// what one pass of the consumer computes for a project it does not read whole. kept is the inputs
// the process keeps of each issue between its computations, which the read takes from and adds to
// (metrics.Kept), and nil for a computation that keeps nothing.
func computeKeys(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *metrics.Kept) ([]Row, []Filing, error) {
	return computeKeysWith(ctx, metrics.ReadIssues, pool, project, keys, filed, now, kept)
}

// issuesRead is how a computation of keys reads its population: metrics.ReadIssues, which walks
// the keys' trees, or metrics.ReadIssuesWhole, which reads the project's issues and the daemon's
// report of them whole. Both answer one population for the same arguments.
type issuesRead func(ctx context.Context, pool *store.Pool, project string, keys, filed []string, now time.Time, kept *metrics.Kept) (*metrics.Population, error)

// computeKeysWith is computeKeys over the population read answers (issuesRead).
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

// rowsOf turns the population's facts into rows, in key order: each issue's facts closed at the
// newest input they read and their growth after it (metrics.ProjectFactsClosed), which no clock
// moves, so a row whose inputs did not move is the row the table already holds. wanted names the
// issues to keep, whose facts alone are computed, and a nil wanted keeps every issue with facts.
// now is the moment the row is written, its UpdatedAt.
//
// The waiting reason is the one card rule (legion.CardWaiting), read through the one waiting
// line (legion.WaitingLine), which the board builds from its own cards. The daemon's admission
// block is the population's (metrics.Population.Admission), read in the one snapshot its issues'
// observations are read in, so a row's line numbers the issues by the block of the moment their
// phases and slots are of (dispatch://INFRA-1077's b1d6bd0512, "one answer reads one snapshot"),
// as the board reads its header and its cards. The repositories are read once for every row kept
// (ReadRepos). The count of the tuples of each issue's plans is the population's, read in the
// statement that read its plans (metrics.Issue.PlanTuples), and so is the count of the tuples of
// its runs, read in the statement that read its runs (metrics.Issue.RunTuples).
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

// filingsOf turns the population's filings into rows, classified by metric 4's own rule
// (metrics.ProjectFilings, one per filed issue).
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

// reposStatement resolves the repository of every issue its one argument names, by the server's
// one walk of an issue's chain (refs.IssueRepoTerms), which the issue page reads a page of issues
// by, and answers the nearest one the chain names, else DefaultRepo. The text is built once, at
// start, as refs builds its own statement over the same terms.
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

// lineIssue is what the waiting line reads of one issue the daemon reports (legion.LineIssue):
// the phase of its newest `phase` observation and the slot of its newest `slot` one. An issue none
// of whose fields holds a value at its newest observation is one the daemon's recorded state does
// not carry — the Legion state intake recorded nothing of it, or wrote each of its fields `null`
// when it left the daemon's state — which is the rule the board's own line reads its issues by
// (legion.ReadCurrent's Newest, api/legion_board.go's issues map), and the line numbers it in no
// place and draws it no card.
func lineIssue(population *metrics.Population, key string) (legion.LineIssue, bool) {
	issue := population.Issues[key]
	if issue == nil || !carriedByTheNewestRead(issue) {
		return legion.LineIssue{}, false
	}
	phase, _ := newestPhase(issue)
	return legion.LineIssue{Phase: phase, Slot: newestSlot(issue)}, true
}

// carriedByTheNewestRead is whether one of the issue's fields holds a value at its newest
// observation: the newest good read carries the issue (the rule of legion.ReadCurrent's Newest).
func carriedByTheNewestRead(issue *metrics.Issue) bool {
	for _, marks := range issue.Observed {
		if len(marks) > 0 && marks[len(marks)-1].Value != "null" {
			return true
		}
	}
	return false
}

// reasonOf is why the issue waits, by the one card rule (legion.CardWaiting), and "" where the
// rule answers that it waits for nothing. The rule reads the issue's phase, the column it stands
// in, its place in the daemon's waiting line, the issues a blocker link holds it on, when it
// entered its phase, and the wait the daemon recorded. The line answers the middle three, as it
// answers them for the card the board draws of the same issue. The phase and the wait come from
// the newest observations of the issue, which the population already holds.
//
// An issue the board draws no card for stands in no column, and the rule then answers that it
// waits for nothing: a child its tree has not started is counted on the card above it, and the
// stored row of it says what that card says of it, which is nothing.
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

// newestPhase is the phase the issue is in and when it entered it: the newest `phase` observation
// and the moment it was recorded, since the Legion state intake writes a row only where the value
// moved. The marks are in order, so the newest is the last.
func newestPhase(issue *metrics.Issue) (string, *time.Time) {
	marks := issue.Observed[legion.FieldPhase]
	if len(marks) == 0 {
		return "", nil
	}
	newest := marks[len(marks)-1]
	since := newest.At.UTC()
	return legion.JSONString([]byte(newest.Value)), &since
}

// newestSlot is the slot the issue holds of its own, from its newest `slot` observation, and nil
// where it holds none or where the daemon sent a value of another shape (legion.ParseSlot).
func newestSlot(issue *metrics.Issue) *int {
	marks := issue.Observed[legion.FieldSlot]
	if len(marks) == 0 {
		return nil
	}
	slot, _ := legion.ParseSlot([]byte(marks[len(marks)-1].Value))
	return slot
}

// newestWait is the wait the daemon recorded of the issue, from its newest `waiting_on`
// observation (legion.ParseWait). A value of another shape, and a wait with no kind, read as no
// wait at all, which is the one decode the board reads the same field by.
func newestWait(issue *metrics.Issue) *legion.Wait {
	marks := issue.Observed[legion.FieldWaitingOn]
	if len(marks) == 0 {
		return nil
	}
	wait, _ := legion.ParseWait([]byte(marks[len(marks)-1].Value))
	return wait
}
