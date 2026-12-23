package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
// measured took 16 s to read. pastCapHeldLeast is the least it must have had left when it took that
// read for a stop at that deadline to be held (heldAtGitHubsCap): the slowest of the ten histories
// measured read in 32 s at GitHub's pace, so a read with less may have stopped for want of time.
const (
	pastCapLeastLeft = 16 * time.Second
	pastCapHeldLeast = 32 * time.Second
)

// errNoCountPastCap is a comparison at GitHub's cap whose ahead_by is smaller than its total, or
// names none: no answer of GitHub's then counts the history, so it is refused, and the same read
// meets it again (historyRefusedForGood).
var errNoCountPastCap = fmt.Errorf("its comparison counts %d commits, GitHub's cap of %d, and names no count of the history past it", githubCommitCap, githubCommitCap)

// errPastCapNeedsResultsRead is a history at GitHub's cap met by a read with no results read's
// history deadline (WithHistoryDeadline), such as an intake's head write or a reconcile pass. No
// later read of that reader takes such a history, so it is a lasting answer for that reader
// (historyRefusedForGood), while a results read, which has the deadline, reads it. It is the
// turn's wait of a reader that never takes the turn (pastCapError.left).
var errPastCapNeedsResultsRead = fmt.Errorf("its comparison counts %d commits, GitHub's cap, and only a results read, on its history deadline, reads such a history", githubCommitCap)

// errRememberedPastCap ends a head's comparison whose history, or a held failure of it
// (CommitHistories.holdPastCap), the process's memo came to hold while the read waited for the
// process's read past the cap.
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

// pastCapError is a failed read of a history its comparison's page 1 found at GitHub's cap
// (comparisonPastCap). left says the failure says nothing of the history: the read failed while it
// waited for the process's one read of such a history (CommitHistories.takePastCap), since another
// read held it until this read's deadline ended the wait, too little of the deadline was left, or
// the read has no results read's deadline (errPastCapNeedsResultsRead); its caller left; or its
// deadline stopped it after it took that read with less than pastCapHeldLeast left. No later read
// waits such a failure out (leftForResultsRead). Any other failure, once page 1 found the cap,
// could change only on another full read, so the process holds it for CommitPullSettledFor
// (heldAtGitHubsCap, CommitHistories.holdPastCap): a stop at the deadline of a read that had the
// time a history takes, which a warm memo or an idle GitHub could still finish, an answer GitHub
// failed, a rate limit among them, and an answer the same head and the same GitHub give again,
// such as gap comparisons that do not add up (readPastCap), which is also refused for good for
// that head, since a push makes a new head. It says what the failure says and unwraps to it.
type pastCapError struct {
	err  error
	left bool
}

func (e *pastCapError) Error() string { return e.err.Error() }

func (e *pastCapError) Unwrap() error { return e.err }

// leftForResultsRead reports whether err, a failed history read, failed at GitHub's cap in a way
// that says nothing of the history (pastCapError.left), which holds no reader off it.
func leftForResultsRead(err error) bool {
	var atCap *pastCapError
	return errors.As(err, &atCap) && atCap.left
}

// heldAtGitHubsCap reports whether err, a failed history read, failed at GitHub's cap in a way the
// process holds for CommitPullSettledFor (pastCapError, CommitHistories.holdPastCap).
func heldAtGitHubsCap(err error) bool {
	var atCap *pastCapError
	return errors.As(err, &atCap) && !atCap.left
}

// pastCapHeldError is a history at GitHub's cap whose read failed within the last
// CommitPullSettledFor in a way the process holds (heldAtGitHubsCap): a read on a history deadline
// answers it and asks GitHub nothing for the history (CommitHistories.heldPastCap). by is the id of
// the read that failed (ReadIDOf), cause is that failure's text, until is when the hold ends, and
// lasting is whether that failure is one the same read meets again (commitReadRefusedForGood),
// which a write of the head takes it as. It names no failure of this read's own, so it unwraps to
// none.
type pastCapHeldError struct {
	by, cause string
	until     time.Time
	lasting   bool
}

func (e *pastCapHeldError) Error() string {
	return fmt.Sprintf("the history is at GitHub's commit cap, and the process holds an earlier read's failure of it (read %q) until %s: %s",
		e.by, e.until.UTC().Format(time.RFC3339), e.cause)
}

// holdPastCap holds err, the failure of a read of the history of repoFull at base...head at
// GitHub's cap (heldAtGitHubsCap) by the read by, for CommitPullSettledFor from at, the moment
// that read read at (WithHistoryDeadline): until then each read of that history on a history
// deadline answers it (heldPastCap) and asks GitHub nothing for it. It drops every hold that has
// ended by at, so the holds are those of the last CommitPullSettledFor alone. A nil memo holds
// nothing.
func (m *CommitHistories) holdPastCap(repoFull, base, head, by string, err error, at time.Time) {
	if m == nil || base == "" || head == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.pastCapHeld, func(_ commitHistoryKey, held *pastCapHeldError) bool { return !held.until.After(at) })
	if m.pastCapHeld == nil {
		m.pastCapHeld = map[commitHistoryKey]*pastCapHeldError{}
	}
	m.pastCapHeld[commitHistoryKey{repo: strings.ToLower(repoFull), base: base, head: head}] = &pastCapHeldError{
		by: by, cause: err.Error(), until: at.Add(CommitPullSettledFor), lasting: commitReadRefusedForGood(err),
	}
}

// heldPastCap is the failure the process holds, at at, for the history of repoFull at base...head
// (holdPastCap), and false where it holds none.
func (m *CommitHistories) heldPastCap(repoFull, base, head string, at time.Time) (*pastCapHeldError, bool) {
	if m == nil || base == "" || head == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	held, found := m.pastCapHeld[commitHistoryKey{repo: strings.ToLower(repoFull), base: base, head: head}]
	if !found || !held.until.After(at) {
		return nil, false
	}
	return held, true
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
// history is errHistoryTooLong. A window that lists a commit twice, a commit GitHub names no date
// for, or a count that does not add up is incomplete through lasting, which the caller makes an
// answer the same head's read meets again (commitListIncompleteError.Final), since the
// comparisons of that merge base and head do not change. The calls it answers are its comparison
// pages and its queries.
func readPastCap(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), retry githubapp.PageRetry, owner, repo string, head githubapp.ComparisonHead, window []githubapp.ComparedCommit, lasting func(got int, reason string) error) ([]githubapp.ComparedCommit, int, error) {
	read := make(map[string]struct{}, head.AheadBy)
	cut := window[0].CommittedAt
	for _, commit := range window {
		if _, twice := read[commit.SHA]; twice {
			return nil, 0, lasting(len(read), "the comparison lists the commit "+commit.SHA+" twice")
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
					return nil, calls, lasting(len(read), "GitHub names no date for the commit "+edge)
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
		return nil, calls, lasting(len(read), fmt.Sprintf("the comparisons past GitHub's commit cap read %d commits, and GitHub counts %d past the merge base", len(read), head.AheadBy))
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
