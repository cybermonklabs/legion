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
	"sync"
	"sync/atomic"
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

// errNoCountPastCap is a comparison at GitHub's cap whose ahead_by is smaller than its total, or
// names none: no answer of GitHub's then counts the history, so it is refused, and the same read
// meets it again (historyRefusedForGood).
var errNoCountPastCap = fmt.Errorf("its comparison counts %d commits, GitHub's cap of %d, and names no count of the history past it", githubCommitCap, githubCommitCap)

// errPastCapNeedsResultsRead is a history at GitHub's cap met by a read with no results read's
// history deadline (WithHistoryDeadline), such as an intake's head write or a reconcile pass,
// that neither the memo nor a hold answered: only the process's load of it reads such a history,
// and only a results read joins one (CommitHistories.historyAtCap). No later read of that reader
// takes such a history, so it is a lasting answer for that reader (historyRefusedForGood), and it
// says nothing of the history, so a stamp resting on it names no moment (HistoryNotReadYet).
var errPastCapNeedsResultsRead = fmt.Errorf("it counts %d commits, GitHub's cap, and only the process's load, which a results read on its history deadline joins, reads such a history", githubCommitCap)

// pastCapHeldError is a history at GitHub's cap whose load failed within the last
// CommitPullSettledFor for a cause other than the end of its deadline (CommitHistories.runLoad): a
// read answers it and asks GitHub nothing for the history (CommitHistories.answerAtCap). by is the
// id of the load that failed, cause is that failure's text, at when it was held, until when the
// hold ends, and lasting is whether that failure is one the same read meets again
// (commitReadRefusedForGood), which a write of the head takes it as. It names no failure of this
// read's own, so it unwraps to none.
type pastCapHeldError struct {
	by, cause string
	at, until time.Time
	lasting   bool
}

func (e *pastCapHeldError) Error() string {
	return fmt.Sprintf("the history is at GitHub's commit cap, and the process holds its load's failure of it (load %q) until %s: %s",
		e.by, e.until.UTC().Format(time.RFC3339), e.cause)
}

// holdPastCap holds err, the failure of the load by of the history of repoFull at base...head at
// GitHub's cap, for CommitPullSettledFor from at, on its server's results clock
// (HistoryLoads.Now), and answers the hold: until then each read of that history answers it
// (heldLocked) and asks GitHub nothing for it. A lasting failure (commitReadRefusedForGood) also
// drops what the loads of the history kept (historyProgress), which no later load needs. It drops
// every hold that has ended by at, so the holds are those of the last CommitPullSettledFor alone. A
// nil memo holds nothing, and answers nil.
func (m *CommitHistories) holdPastCap(repoFull, base, head, by string, err error, at time.Time) *pastCapHeldError {
	if m == nil || base == "" || head == "" {
		return nil
	}
	key := commitHistoryKey{repo: strings.ToLower(repoFull), base: base, head: head}
	held := &pastCapHeldError{by: by, cause: causeText(err), at: at, until: at.Add(CommitPullSettledFor), lasting: commitReadRefusedForGood(err)}
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.pastCapHeld, func(_ commitHistoryKey, held *pastCapHeldError) bool { return !held.until.After(at) })
	if m.pastCapHeld == nil {
		m.pastCapHeld = map[commitHistoryKey]*pastCapHeldError{}
	}
	m.pastCapHeld[key] = held
	if held.lasting {
		m.dropProgressLocked(key)
	}
	return held
}

// heldLocked is the failure m holds, at at, for the history of key (holdPastCap), and false where it
// holds none. The caller holds m.mu.
func (m *CommitHistories) heldLocked(key commitHistoryKey, at time.Time) (*pastCapHeldError, bool) {
	held, found := m.pastCapHeld[key]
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

// readPastCap answers the whole history of a pull request past GitHub's cap, from window, the
// commits its head's comparison listed (oldest first), and head, what that comparison's page 1
// said: the commits the window left out are read, round by round, through comparisons of head's
// merge base M with each edge of what has been read, until no edge is left.
//
// GitHub lists the first 10,000 commits of its walk of the history from the comparison's tip,
// which takes the newest by committer date first and a parent only after its child, so where the
// dates agree with the history the window is its newest 10,000, and the commits it leaves out are
// the oldest, as of the window's oldest commit or older. An edge is a parent of a read commit that
// has not been read, other than M; only an edge dated no later than the window's oldest commit is
// compared, and the edges' dates come from GraphQL, gapDatesPerQuery at a time. The comparison
// M...edge names the merge base of M and the edge, an older commit of M's where the edge comes
// before the branch's later merges of M's history; with one merge base it lists exactly the
// commits of the edge that M does not hold, which are commits of the head that M does not hold.
//
// A round compares its edges side by side, comparePagesWide at a time, and reads a comparison
// whole where its page 1 counts no more commits than were still unread as the round began
// (head.AheadBy less those read). Of one that counts more, or is at GitHub's cap, it reads only
// page 1 and the last page (githubapp.ErrComparisonEnds): such a comparison lists again commits
// already read, and the last page holds the commits GitHub's walk reached first from the edge, the
// edge itself and the commits behind it that a misleading date leaves out of the window, as a
// chain of merge-group commits dated 2000-01-01 is. Every commit a comparison lists is a commit of
// its edge that M's merge base with it does not hold.
//
// Where M and an edge have a second merge base, its comparison can also list commits M holds, so
// no read stops on reaching head.AheadBy: every picked edge is compared, and the history is whole
// only where the count read once no edge is left is exactly head.AheadBy. A date only picks the
// edges to compare, and a count only chooses between a whole comparison and its ends; one that
// misleads leaves the count short or over, and the history is refused.
//
// The history is laid out as an uncut comparison orders it: the commits read past the window by
// committer date, then the window as GitHub listed it. The commits the comparisons list, the
// window's and the gap's, stay within maxHistoryListed; past that bound, or maxGapDateQueries, the
// history is errHistoryTooLong. A window that lists a commit twice, a commit GitHub names no date
// for, or a count that does not add up is incomplete through lasting, which the caller makes an
// answer the same head's read meets again (commitListIncompleteError.Final), since the comparisons
// of that merge base and head do not change. The calls it answers are its comparison pages and its
// queries, none for a page or a date kept holds, which keeps each page and date it reads
// (historyProgress).
func readPastCap(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), retry githubapp.PageRetry, owner, repo string, head githubapp.ComparisonHead, window []githubapp.ComparedCommit, lasting func(got int, reason string) error, kept *historyProgress) ([]githubapp.ComparedCommit, int, error) {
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
	var listedAll atomic.Int64
	listedAll.Store(int64(len(window)))
	read[head.MergeBase] = struct{}{}
	edges := unreadParents(window, read)
	dated := map[string]time.Time{}
	var gap []githubapp.ComparedCommit
	calls, queries := 0, 0
	for len(edges) > 0 {
		var undated []string
		for _, edge := range edges {
			if _, known := dated[edge]; known {
				continue
			}
			if date, known := kept.date(edge); known {
				dated[edge] = date
				continue
			}
			undated = append(undated, edge)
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
				kept.keepDate(edge, date)
			}
		}
		picked := slices.DeleteFunc(slices.Clone(edges), func(edge string) bool { _, done := read[edge]; return done || dated[edge].After(cut) })
		slices.SortFunc(picked, func(a, b string) int { return cmp.Or(dated[b].Compare(dated[a]), strings.Compare(a, b)) })
		unread := max(head.AheadBy-(len(read)-1), 0)
		refused := func(reason string) error { return lasting(len(read), reason) }
		compared, pages, err := compareEdges(ctx, client, token, retry, owner, repo, head.MergeBase, picked, unread, &listedAll, refused, kept)
		calls += pages
		if err != nil {
			return nil, calls, err
		}
		var listed []githubapp.ComparedCommit
		for _, commits := range compared {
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

// compareEdges compares mergeBase...edge for each of edges, comparePagesWide at a time, and
// answers each comparison's commits, by the edge's place in edges, and the pages they took. A
// comparison whose page 1 is at GitHub's cap or counts more than unread commits answers its first
// and last pages alone (githubapp.ErrComparisonEnds); each comparison adds the commits it lists to
// listedAll. Each choice rests on unread alone, so the answers are the same whatever order the
// comparisons end in. Ends that do not end at their edge are refused through refused, since the
// comparisons of that merge base and edge do not change. The first comparison that fails, or
// listedAll passing maxHistoryListed, ends the others and is the error.
func compareEdges(ctx context.Context, client *githubapp.Client, token func() (string, error), retry githubapp.PageRetry, owner, repo, mergeBase string, edges []string, unread int, listedAll *atomic.Int64, refused func(reason string) error, kept *historyProgress) ([][]githubapp.ComparedCommit, int, error) {
	compared := make([][]githubapp.ComparedCommit, len(edges))
	tooMany := fmt.Errorf("the read past GitHub's commit cap lists more than %d commits: %w", maxHistoryListed, errHistoryTooLong)
	var pages, next atomic.Int64
	walk, cut := context.WithCancelCause(ctx)
	defer cut(nil)
	var readers sync.WaitGroup
	for range min(comparePagesWide(ctx), len(edges)) {
		readers.Go(func() {
			for walk.Err() == nil {
				index := int(next.Add(1) - 1)
				if index >= len(edges) {
					return
				}
				ends := false
				commits, asked, err := client.CompareCommitList(walk, owner, repo, mergeBase, edges[index], comparePageSize, maxHistoryCommits, comparePagesWide(walk), commitPageLimit,
					token, retry, func(first githubapp.ComparisonHead, _ int) error {
						if first.Total >= githubCommitCap || first.Total > unread {
							ends = true
							return githubapp.ErrComparisonEnds
						}
						if listedAll.Add(int64(first.Total)) > maxHistoryListed {
							return tooMany
						}
						return nil
					}, kept.comparisonPages())
				pages.Add(int64(asked))
				switch {
				case errors.Is(err, githubapp.ErrEndsNotAtHead):
					cut(refused(err.Error()))
				case err != nil:
					cut(err)
				case ends && listedAll.Add(int64(len(commits))) > maxHistoryListed:
					cut(tooMany)
				default:
					compared[index] = commits
				}
			}
		})
	}
	readers.Wait()
	if err := context.Cause(walk); err != nil {
		return nil, int(pages.Load()), err
	}
	return compared, int(pages.Load()), nil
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
