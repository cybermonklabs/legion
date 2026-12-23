package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// maxHistoryListed bounds the commits one history read's comparisons list, its head's and its
// gap's: twice maxHistoryCommits, since a gap comparison lists again the commits of its edge that
// an earlier comparison already listed. It counts commits rather than pages, so a GitHub that
// serves fewer commits a page bounds the same history the same way.
const maxHistoryListed = 2 * maxHistoryCommits

// maxGapDateQueries bounds the GraphQL queries of commit dates one history read takes, and
// gapDatesPerQuery is the commits one query asks for: one query of 200 cost 1 point and answered
// in under a second.
const (
	maxGapDateQueries = 10
	gapDatesPerQuery  = 200
)

// pastCapLeastLeft is the least of its history deadline a read must have left to take the
// process's read of a history past the cap (CommitHistories.takePastCap): the fastest such history
// measured took 16 s to read.
const pastCapLeastLeft = 16 * time.Second

// errNoCountPastCap is a comparison at GitHub's cap whose ahead_by is smaller than its total, or
// names none: no answer of GitHub's then counts the history, so it is refused.
var errNoCountPastCap = fmt.Errorf("its comparison counts %d commits, GitHub's cap of %d, and names no count of the history past it: %w", githubCommitCap, githubCommitCap, errHistoryAtCap)

// errPastCapNeedsResultsRead is a history at GitHub's cap met by a read with no results read's
// history deadline (WithHistoryDeadline), such as an intake's head write or a reconcile pass. No
// later read of that reader takes such a history, so it is a lasting answer for that reader
// (historyRefusedForGood), while a results read, which has the deadline, reads it.
var errPastCapNeedsResultsRead = fmt.Errorf("its comparison counts %d commits, GitHub's cap, and only a results read, on its history deadline, reads such a history", githubCommitCap)

// errRememberedPastCap ends a head's comparison whose history the process's memo came to hold
// while the read waited for the process's read past the cap.
var errRememberedPastCap = errors.New("the memo holds the history now")

// pastCapBusyError is a history at GitHub's cap that this results read did not read: the
// process's one read of such a history was another read's for as long as this read waited, or too
// little of this read's history deadline was left. It decides nothing of the history: a later read
// takes it.
type pastCapBusyError struct {
	reason string
	cause  error
}

func (e *pastCapBusyError) Error() string {
	if e.cause == nil {
		return "the history is at GitHub's commit cap, and " + e.reason
	}
	return fmt.Sprintf("the history is at GitHub's commit cap, and %s: %v", e.reason, e.cause)
}

func (e *pastCapBusyError) Unwrap() error { return e.cause }

// pastCapLeftError is a failed read of a history its comparison's page 1 found at GitHub's cap
// (comparisonPastCap) that is none of the lasting answers the same read meets again
// (commitReadRefusedForGood), so a later results read can take the history: one that missed its
// turn (*pastCapBusyError), one its history deadline stopped while it waited or read
// (historyStoppedError), one whose counts do not add up yet for an open pull request, or one
// GitHub failed now. It says what the failure says and unwraps to it.
type pastCapLeftError struct{ err error }

func (e *pastCapLeftError) Error() string { return e.err.Error() }

func (e *pastCapLeftError) Unwrap() error { return e.err }

// leftForResultsRead reports whether err, a failed history read, left a history at GitHub's cap to
// a later results read: a read with no history deadline (errPastCapNeedsResultsRead) or one whose
// failure another read can get past (pastCapLeftError).
func leftForResultsRead(err error) bool {
	var left *pastCapLeftError
	return errors.Is(err, errPastCapNeedsResultsRead) || errors.As(err, &left)
}

// comparisonPastCap reports whether first, page 1 of a history's comparison, is at GitHub's cap,
// so that the history is read through its gap (readPastCap): total_commits at the cap. That holds
// where ahead_by equals the total too, since a listing from a merge base GitHub names can hold
// commits the base holds and leave out older commits of the head, and only the gap read's count
// shows it whole. A total at the cap whose ahead_by is smaller, or absent, is refused
// (errNoCountPastCap); an ahead_by past maxHistoryCommits is errHistoryTooLong.
func comparisonPastCap(first githubapp.ComparisonHead) (bool, error) {
	switch {
	case first.Total < githubCommitCap:
		return false, nil
	case first.AheadBy < first.Total:
		return false, errNoCountPastCap
	case first.AheadBy > maxHistoryCommits:
		return false, fmt.Errorf("GitHub counts %d commits past the merge base, past %d: %w", first.AheadBy, maxHistoryCommits, errHistoryTooLong)
	}
	return true, nil
}

// takePastCap waits, within ctx, for the process's one read of a history past GitHub's cap, and
// answers its release. One read at a time, so that a read finishes the history it holds rather
// than sharing its calls with every capped history at once and finishing none.
//
// Only a read on a history deadline takes it (WithHistoryDeadline, a results read's): such a read
// keeps what it finishes for every later read, while a read with no such deadline, such as an
// intake's head write, would hold the process's read for its own bound and leave nothing, so it
// meets errPastCapNeedsResultsRead. A read with less than pastCapLeastLeft of its deadline left,
// before it waits or once it holds the read, gives it up. A nil memo holds no such read, and every
// caller on a deadline takes one.
func (m *CommitHistories) takePastCap(ctx context.Context) (func(), error) {
	deadline, _ := ctx.Value(historyDeadlineKey{}).(*historyDeadline)
	if deadline == nil {
		return nil, errPastCapNeedsResultsRead
	}
	tooLate := func() error {
		if due, set := deadline.stop.Deadline(); set && time.Until(due) < pastCapLeastLeft {
			return &pastCapBusyError{reason: fmt.Sprintf("less than %s of the read's GitHub deadline is left", pastCapLeastLeft)}
		}
		return nil
	}
	if err := tooLate(); err != nil {
		return nil, err
	}
	if m == nil {
		return func() {}, nil
	}
	select {
	case m.pastCap <- struct{}{}:
	case <-ctx.Done():
		return nil, &pastCapBusyError{reason: "another history at GitHub's cap was being read", cause: context.Cause(ctx)}
	}
	release := func() { <-m.pastCap }
	if err := tooLate(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// readPastCap answers the whole history of a pull request past GitHub's cap, from window, the
// newest commits its head's comparison listed (oldest first), and head, what that comparison's
// page 1 said: the commits the window left out are read through comparisons of head's merge base
// M with each edge of what has been read, until no edge is left.
//
// An edge is a parent of a read commit that has not been read, other than M. GitHub left out the
// oldest commits by committer date, so only an edge dated no later than the window's oldest commit
// is compared, newest first; the edges' dates come from GraphQL, gapDatesPerQuery at a time. The
// comparison M...edge names the merge base of M and the edge, an older commit of M's where the
// edge comes before the branch's later merges of M's history; with one merge base it lists exactly
// the commits of the edge that M does not hold, which are commits of the head that M does not
// hold. So reading exactly head.AheadBy distinct commits, M's own count of them, reads them all.
// Where M and an edge have a second merge base, its comparison can also list commits M holds, so
// no read stops on reaching that count: every picked edge is compared, and the history is whole
// only where the count read once no edge is left is exactly head.AheadBy. A date only picks the
// edges to compare; one that misleads leaves the count short, and the history is refused.
//
// The history is laid out as an uncut comparison orders it: the commits read past the window by
// committer date, then the window as GitHub listed it. The commits the comparisons list, the
// window's and the gap's, stay within maxHistoryListed; past that bound, or maxGapDateQueries, the
// history is errHistoryTooLong. A window that lists a commit twice, or a count that does not add
// up, is incomplete. The calls it answers are its comparison pages and its queries.
func readPastCap(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), retry githubapp.PageRetry, owner, repo string, head githubapp.ComparisonHead, window []githubapp.ComparedCommit, incomplete func(got int, reason string) error) ([]githubapp.ComparedCommit, int, error) {
	read := make(map[string]struct{}, head.AheadBy)
	cut := window[0].CommittedAt
	for _, commit := range window {
		if _, twice := read[commit.SHA]; twice {
			return nil, 0, incomplete(len(read), "the comparison lists the commit "+commit.SHA+" twice")
		}
		read[commit.SHA] = struct{}{}
		if commit.CommittedAt.Before(cut) {
			cut = commit.CommittedAt
		}
	}
	listedAll := len(window)
	read[head.MergeBase] = struct{}{}
	edges := unreadParents(window, read)
	dated := map[string]time.Time{}
	var gap []githubapp.ComparedCommit
	calls, queries := 0, 0
	for len(edges) > 0 {
		var undated []string
		for _, edge := range edges {
			if _, known := dated[edge]; !known {
				undated = append(undated, edge)
			}
		}
		for batch := range slices.Chunk(undated, gapDatesPerQuery) {
			if queries == maxGapDateQueries {
				return nil, calls, fmt.Errorf("the read past GitHub's commit cap needs more than %d queries of commit dates: %w", maxGapDateQueries, errHistoryTooLong)
			}
			queries++
			calls++
			dates, err := commitDates(ctx, waits, client, token, owner, repo, batch)
			if err != nil {
				return nil, calls, err
			}
			for _, edge := range batch {
				date, named := dates[edge]
				if !named {
					return nil, calls, incomplete(len(read), "GitHub names no date for the commit "+edge)
				}
				dated[edge] = date
			}
		}
		picked := slices.DeleteFunc(slices.Clone(edges), func(edge string) bool { return dated[edge].After(cut) })
		slices.SortFunc(picked, func(a, b string) int { return cmp.Or(dated[b].Compare(dated[a]), strings.Compare(a, b)) })
		var listed []githubapp.ComparedCommit
		for _, edge := range picked {
			if _, done := read[edge]; done {
				continue
			}
			commits, pages, err := client.CompareCommitList(ctx, owner, repo, head.MergeBase, edge, comparePageSize, maxHistoryCommits, comparePagesWide(ctx), commitPageLimit,
				token, retry, func(first githubapp.ComparisonHead, _ int) error {
					if listedAll += first.Total; listedAll > maxHistoryListed {
						return fmt.Errorf("the read past GitHub's commit cap lists more than %d commits: %w", maxHistoryListed, errHistoryTooLong)
					}
					return nil
				})
			calls += pages
			if err != nil {
				return nil, calls, err
			}
			for _, commit := range commits {
				if _, done := read[commit.SHA]; !done {
					read[commit.SHA] = struct{}{}
					gap = append(gap, commit)
					listed = append(listed, commit)
				}
			}
		}
		edges = unreadParents(listed, read)
	}
	delete(read, head.MergeBase)
	if len(read) != head.AheadBy {
		return nil, calls, incomplete(len(read), fmt.Sprintf("the comparisons past GitHub's commit cap read %d commits, and GitHub counts %d past the merge base", len(read), head.AheadBy))
	}
	slices.SortStableFunc(gap, func(a, b githubapp.ComparedCommit) int { return a.CommittedAt.Compare(b.CommittedAt) })
	return append(gap, window...), calls, nil
}

// unreadParents is the parents of commits that read does not hold, each once, in the order the
// commits name them.
func unreadParents(commits []githubapp.ComparedCommit, read map[string]struct{}) []string {
	seen := map[string]struct{}{}
	var edges []string
	for _, commit := range commits {
		for _, parent := range commit.Parents {
			if _, done := read[parent]; done {
				continue
			}
			if _, twice := seen[parent]; !twice {
				seen[parent] = struct{}{}
				edges = append(edges, parent)
			}
		}
	}
	return edges
}

// commitDates answers the committer date of each of shas in owner/repo, through one GraphQL query
// that asks each as an object of its own, its sha a GitObjectID variable. A sha GitHub names no
// commit for is absent.
func commitDates(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, shas []string) (map[string]time.Time, error) {
	var parameters, objects strings.Builder
	variables := map[string]any{"owner": owner, "name": repo}
	for i, sha := range shas {
		fmt.Fprintf(&parameters, ", $s%d: GitObjectID!", i)
		fmt.Fprintf(&objects, " c%[1]d: object(oid: $s%[1]d) { ... on Commit { oid committedDate } }", i)
		variables[fmt.Sprintf("s%d", i)] = sha
	}
	query := "query($owner: String!, $name: String!" + parameters.String() + ") { repository(owner: $owner, name: $name) {" + objects.String() + " } }"
	current, err := token()
	if err != nil {
		return nil, fmt.Errorf("mint installation token for the dates of %s/%s's commits: %w", owner, repo, err)
	}
	body, status, header, err := queryGitHubPage(ctx, waits, client, current, query, variables)
	if err == nil {
		err = githubapp.CheckResponse(status, header, body)
	}
	if err != nil {
		return nil, fmt.Errorf("the dates of %d of %s/%s's commits: %w", len(shas), owner, repo, err)
	}
	var response struct {
		Data struct {
			Repository map[string]*struct {
				OID           string    `json:"oid"`
				CommittedDate time.Time `json:"committedDate"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("decode the dates of %s/%s's commits: %w", owner, repo, err)
	}
	if len(response.Errors) > 0 {
		return nil, fmt.Errorf("the dates of %s/%s's commits: %s", owner, repo, response.Errors[0].Message)
	}
	dates := make(map[string]time.Time, len(shas))
	for _, commit := range response.Data.Repository {
		if commit != nil && commit.OID != "" {
			dates[commit.OID] = commit.CommittedDate
		}
	}
	return dates, nil
}
