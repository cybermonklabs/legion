package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// historyCaller is the caller kind of every call to GitHub a pull request's history read makes
// (githubrate.WithCaller): its commit list's pages, its read of the pull request and its
// comparison's pages, beneath whichever caller asked for the history, so the rate reading and
// envoy_dispatch_github_requests_total count history reads apart.
const historyCaller = "commit_history"

// errHistoryTooLong is the comparison's answer for a history past maxHistoryCommits
// (githubapp.CompareCommitList), which the same read meets again.
var errHistoryTooLong = githubapp.PageLimitError((maxHistoryCommits + comparePageSize - 1) / comparePageSize)

// errCommitListIncomplete is what a commitListIncompleteError unwraps to.
var errCommitListIncomplete = errors.New("the pull request's commits do not add up to its whole history")

// commitListIncompleteError is a history read whose answers do not add up to pull request
// Number's whole history: GitHub counts Want commits between Base and Head, and Got is what the
// read that did not agree found (Reason says which). Final is a pull request that is not open,
// whose base and head do not move again, so the same read meets the same answers.
type commitListIncompleteError struct {
	Number     int
	Want, Got  int
	Base, Head string
	Final      bool
	Reason     string
}

func (e *commitListIncompleteError) Error() string {
	return fmt.Sprintf("the history of PR #%d at %s...%s is incomplete: %s (GitHub counts %d commits, the read found %d)",
		e.Number, e.Base, e.Head, e.Reason, e.Want, e.Got)
}

func (e *commitListIncompleteError) Unwrap() error { return errCommitListIncomplete }

// historyRefusedForGood reports whether err is a history read GitHub's answers refuse for good:
// one that does not add up for a pull request that is not open, or one past maxHistoryCommits.
func historyRefusedForGood(err error) bool {
	var incomplete *commitListIncompleteError
	return errors.As(err, &incomplete) && incomplete.Final || errors.Is(err, errHistoryTooLong)
}

// pullHistory is what one read of a pull request (`GET /repos/{o}/{r}/pulls/{n}`) says of its
// history: GitHub's count of its commits (nil where the answer names none), the base and head
// commits they are counted between, and whether it is open.
type pullHistory struct {
	commits    *int
	base, head string
	open       bool
}

// historyOf is what payload, GitHub's answer for one pull request, says of its history. A caller
// that holds only the list form of a pull request (a commit's pull requests), which carries no
// count, holds none of it.
func historyOf(payload pullRequestPayload) pullHistory {
	return pullHistory{commits: payload.Commits, base: payload.Base.SHA, head: payload.Head.SHA, open: payload.State == "open"}
}

// historyOptions is what a caller of a history read (fetchCommitMessagesWithToken) holds and
// asks of it.
type historyOptions struct {
	// head is the head commit the caller holds the pull request at, "" where it holds none: the
	// key the request's memo keeps the read under (CommitMessageReads), and the head a read of the
	// pull request must still answer.
	head string
	// pull is what the caller's own read of the pull request (`GET pulls/{n}`) says of its history
	// (historyOf), nil where it made none: then the read reads the pull request where it needs it.
	pull *pullHistory
	// reads is the request's memo, whose read of the pull request a history read takes
	// (CommitMessageReads.pullRequest); nil reads it from GitHub.
	reads *CommitMessageReads
	// reserve is the backfill's second step of its reservation (readAttributionInputs), told the
	// comparison's pages left once page 1 names its total; an error it answers ends the read.
	reserve func(pagesLeft int) error
	// bound, where set, is the deadline of the read's own (the intake's, intakeTuning.historyTimeout).
	bound func(context.Context) (context.Context, context.CancelFunc)
}

// fetchCommitMessages reads a pull request's whole history (fetchCommitMessagesWithToken) asking
// the App for a token before each page: what its session trailers (sessionTrailers) and its
// commit-message issue keys (AttributionInputs.CommitKeys) are read from. Shared by Intake and
// Reconcile (both complete a PR the same way; reconcile must read them itself rather than carrying
// forward whatever a stale row already had, see store.go's UpsertPullRequest doc comment on why a
// partial row is never allowed to regress a complete one's attribution).
func fetchCommitMessages(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, number int, options historyOptions) ([]string, error) {
	token := func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }
	messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
	return messages, err
}

// fetchCommitMessagesWithToken is the one history read every caller makes: pull request number's
// commit messages, oldest first, whole, or no messages and an error. Each page asks token for its
// installation token, by readGitHubPage's rule, and waits between its tries on waits. It also
// answers how many pages it asked GitHub for, of the list, the pull request and the comparison,
// a failed one included, so a caller can count what a read cost (reconcileAttributionInputs' call
// budget). Every call runs under historyCaller, and under options.bound where it is set.
//
// GitHub's list of a pull request's commits holds its newest 250 at most and names no page after
// them, so a list under pullRequestCommitListCap from a walk that maxCommitPages did not cap is
// whole. Otherwise the read takes the pull request's count, base and head (options.pull, or a read
// of the pull request through options.reads), and a list as long as that count, ending at that
// head, is whole. Past that, the history is the comparison of base...head, accepted only where page
// 1's total is the count (checked before any other page, so it costs one page), every page holds
// that total, the commits read are that total, the last is the head and every listed commit is
// among them. Any miss is a *commitListIncompleteError, and a comparison past maxHistoryCommits is
// errHistoryTooLong. A read of the pull request whose head is not the caller's (options.head) is a
// miss too: the history read is of another head than the one the caller writes.
func fetchCommitMessagesWithToken(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, options historyOptions) ([]string, int, error) {
	ctx = githubrate.WithCaller(ctx, historyCaller)
	if options.bound != nil {
		var cancel context.CancelFunc
		ctx, cancel = options.bound(ctx)
		defer cancel()
	}
	list, calls, err := client.PullRequestCommitList(ctx, owner, repo, number, maxCommitPages, commitPageLimit, token, pageRetry(waits))
	capped := errors.Is(err, githubapp.PageLimitError(maxCommitPages))
	if err != nil && !capped {
		return nil, calls, err
	}
	if !capped && len(list) < pullRequestCommitListCap {
		return commitMessagesOf(list), calls, nil
	}
	pull := options.pull
	if pull == nil {
		payload, read, err := options.reads.pullRequest(ctx, waits, client, token, owner, repo, number)
		calls += read
		if err != nil {
			return nil, calls, err
		}
		history := historyOf(payload)
		pull = &history
	}
	want := 0
	if pull.commits != nil {
		want = *pull.commits
	}
	incomplete := func(got int, reason string) error {
		return &commitListIncompleteError{Number: number, Want: want, Got: got, Base: pull.base, Head: pull.head, Final: !pull.open, Reason: reason}
	}
	if pull.commits == nil {
		return nil, calls, incomplete(len(list), "GitHub's answer for the pull request names no count of its commits")
	}
	if options.head != "" && pull.head != options.head {
		return nil, calls, incomplete(len(list), "the pull request's head is "+pull.head+", not "+options.head)
	}
	if len(list) == 0 || list[len(list)-1].SHA != pull.head {
		return nil, calls, incomplete(len(list), "the commit list does not end at the head")
	}
	if !capped && want == len(list) {
		return commitMessagesOf(list), calls, nil
	}
	compared, pages, err := client.CompareCommitList(ctx, owner, repo, pull.base, pull.head, comparePageSize, maxHistoryCommits, commitPageLimit,
		token, pageRetry(waits), func(total, pagesLeft int) error {
			if total != want {
				return incomplete(total, "the comparison counts another number of commits")
			}
			if options.reserve != nil {
				return options.reserve(pagesLeft)
			}
			return nil
		})
	calls += pages
	if err != nil {
		return nil, calls, err
	}
	if len(compared) == 0 || compared[len(compared)-1].SHA != pull.head {
		return nil, calls, incomplete(len(compared), "the comparison does not end at the head")
	}
	held := make(map[string]struct{}, len(compared))
	for _, commit := range compared {
		held[commit.SHA] = struct{}{}
	}
	for _, commit := range list {
		if _, ok := held[commit.SHA]; !ok {
			return nil, calls, incomplete(len(compared), "the comparison lacks the listed commit "+commit.SHA)
		}
	}
	return commitMessagesOf(compared), calls, nil
}

func commitMessagesOf(commits []githubapp.Commit) []string {
	messages := make([]string, len(commits))
	for i, commit := range commits {
		messages[i] = commit.Message
	}
	return messages
}

// historyKey is the key a request's memo keeps one history read under (CommitMessageReads): the
// repository, lowercased, the pull request's number and the head its caller holds it at.
type historyKey struct {
	repo   string
	number int
	head   string
}

// CommitMessageReads is one results read's memo of the history reads its attributions make
// (attributeHead): what each read of a pull request's history answered, its messages or its error,
// by the repository, lowercased, the pull request's number and the head its caller holds it at,
// and what each read of a pull request a history read needed answered, by the repository and the
// number. Two commits of one read whose pull requests GitHub names as the same pull request at
// the same head attribute it twice, and the second attribution takes the first's answer, whether
// it read the messages or failed, rather than reading the history again: one read fetches each key
// from GitHub once. A push between two of its reads is a new head, which reads the new head's
// history. A results read attributes side by side in its speculative reads
// (api/results_comparison.go, comparisonReader.prefetchCommitPulls), so a caller of a key whose
// read is under way waits for that read's answer, and its merge-time refresh reads through the same
// memo (api/results_merge.go, refreshMerge; Attributor.RefreshPullRequestHead,
// Attributor.ReadPullRequestHead), taking the pull request a history read already read
// (readPullRequestHead). The reader makes one and drops it with its request, so no answer reaches
// another request (ReadCommitPulls). Nil holds nothing and reads every time, which every other
// caller of the attribution passes: the record-time read-through, the reconcile and the intakes,
// but for an `edited` envelope that an intake's memo of its last commit read answers
// (headCommitMessages.commitReads).
type CommitMessageReads struct {
	mu    sync.Mutex
	reads map[historyKey]*commitMessageRead
	pulls map[pullRequestKey]*pullRequestRead
}

// commitMessageRead is one history read CommitMessageReads holds: done is closed once messages
// and err hold its answer.
type commitMessageRead struct {
	done     chan struct{}
	messages []string
	err      error
}

// pullRequestRead is one read of a pull request CommitMessageReads holds: done is closed once
// payload and err hold its answer.
type pullRequestRead struct {
	done    chan struct{}
	payload pullRequestPayload
	err     error
}

// read is pull request number's history at options.head and the error of its read
// (fetchCommitMessagesWithToken), read once for each key of m: a later caller of the key takes the
// first's answer, waiting for it while it is under way, and gives up when its own ctx ends first.
// A nil m reads every time.
func (m *CommitMessageReads) read(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int, options historyOptions) ([]string, error) {
	options.reads = m
	if m == nil {
		messages, _, err := fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
		return messages, err
	}
	key := historyKey{repo: strings.ToLower(owner + "/" + repo), number: number, head: options.head}
	m.mu.Lock()
	held, found := m.reads[key]
	if !found {
		if m.reads == nil {
			m.reads = map[historyKey]*commitMessageRead{}
		}
		held = &commitMessageRead{done: make(chan struct{})}
		m.reads[key] = held
	}
	m.mu.Unlock()
	if found {
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		held.messages, _, held.err = fetchCommitMessagesWithToken(ctx, waits, client, token, owner, repo, number, options)
		close(held.done)
	}
	// Clipped, so a caller that appends to its messages copies them rather than writing into
	// another caller's.
	return slices.Clip(held.messages), held.err
}

// pullRequest is pull request number of owner/repo as GitHub answers it (fetchPullRequestPayload,
// under a token token answers) and the calls it made, read once for each key of m as read reads a
// history: a later caller takes the first's answer, and a nil m reads every time.
func (m *CommitMessageReads) pullRequest(ctx context.Context, waits pageClock, client *githubapp.Client, token func() (string, error), owner, repo string, number int) (pullRequestPayload, int, error) {
	fetch := func() (pullRequestPayload, int, error) {
		current, err := token()
		if err != nil {
			return pullRequestPayload{}, 0, fmt.Errorf("mint installation token for %s/%s PR #%d: %w", owner, repo, number, err)
		}
		payload, err := fetchPullRequestPayload(ctx, waits, client, current, owner, repo, number)
		return payload, 1, err
	}
	if m == nil {
		return fetch()
	}
	key := pullRequestKey{repo: strings.ToLower(owner + "/" + repo), number: number}
	m.mu.Lock()
	held, found := m.pulls[key]
	if !found {
		if m.pulls == nil {
			m.pulls = map[pullRequestKey]*pullRequestRead{}
		}
		held = &pullRequestRead{done: make(chan struct{})}
		m.pulls[key] = held
	}
	m.mu.Unlock()
	if found {
		select {
		case <-held.done:
			return held.payload, 0, held.err
		case <-ctx.Done():
			return pullRequestPayload{}, 0, ctx.Err()
		}
	}
	var calls int
	held.payload, calls, held.err = fetch()
	close(held.done)
	return held.payload, calls, held.err
}
