package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// commit_history_cost_test.go holds what a whole history costs: the process's memo of validated
// histories (CommitHistories), the stored keys of a whole read that stand in for a history
// (attributionFacts.historyKeys), the call slots a context carries (WithCallSlots), the histories
// one commit-pulls read reads side by side, the history deadline a context carries
// (WithHistoryDeadline), and the line a Delivery read writes of its calls.

// testCallPool is the size of the pool of calls a test's call slots take from beside their cap
// (withCallSlots), larger than any cap a test gives one read.
const testCallPool = 64

// withCallSlots is ctx carrying a cap of limit calls over a pool of testCallPool of its own
// (WithCallSlots).
func withCallSlots(ctx context.Context, limit int) context.Context {
	return WithCallSlots(ctx, make(chan struct{}, testCallPool), limit)
}

// longHistory is pull request number of repo as serveHistory serves it: 300 commits from a base of
// its own, past the 250 GitHub lists, so its read lists 3 pages and compares 2, the 161st commit
// carrying a trailer that names trailer where trailer is not "".
func longHistory(repo string, number int, trailer string) *servedHistory {
	return &servedHistory{repo: repo, number: number, base: fmt.Sprintf("%08x%032x", number, 0), title: "Tidy the build", branch: "topic",
		history: historyOfLength(number, 300, func(i int) string {
			if i == 160 && trailer != "" {
				return "an older step\n\nDispatch: " + trailer
			}
			return fmt.Sprintf("step %d", i)
		})}
}

// historyOptionsOf is what a caller that read h's pull request holds of it: its count, base and
// head.
func historyOptionsOf(h *servedHistory) historyOptions {
	count := h.count()
	return historyOptions{head: h.headSHA(), base: h.base, pull: &pullHistory{commits: &count, base: h.base, head: h.headSHA(), open: true}}
}

// TestACommitHistoryMemoHitCostsNoCall: a writer's whole read of a history past the 250 commits
// GitHub lists fills the process's memo (CommitHistories) under its repository, base and head, and
// a later read of the same history, by a caller that holds that base and head, answers the same
// messages before any page, with no call; a read of another pull request's history misses and
// costs its own calls.
func TestACommitHistoryMemoHitCostsNoCall(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	h := longHistory("acme/widgets", 7, "")
	calls := serveHistory(t, fake, h)
	other := longHistory("acme/gadgets", 8, "")
	otherCalls := serveHistory(t, fake, other)
	client := fake.newTestClient()
	memo := newCommitHistories(64<<20, 16<<20)
	read := func(h *servedHistory, owner, repo string) ([]string, int) {
		t.Helper()
		options := historyOptionsOf(h)
		options.memo, options.fills = memo, true
		token := func() (string, error) { return client.RepositoryToken(t.Context(), owner, repo) }
		messages, made, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, owner, repo, h.number, options)
		if err != nil {
			t.Fatalf("read the history of %s#%d: %v", h.repo, h.number, err)
		}
		return messages, made
	}
	first, made := read(h, "acme", "widgets")
	if want := messagesOfCommits(h.history); !slices.Equal(first, want) || made != 5 {
		t.Fatalf("the cold read answered %d messages in %d calls, want the 300 of the whole history in 5: 3 list pages and 2 comparison pages", len(first), made)
	}
	before := calls.total()
	again, made := read(h, "acme", "widgets")
	if !slices.Equal(again, first) || made != 0 || calls.total() != before {
		t.Fatalf("the warm read answered %d messages in %d calls (GitHub served %d), want the cold read's with no call", len(again), made, calls.total()-before)
	}
	if _, made := read(other, "acme", "gadgets"); made != 5 || otherCalls.total() != 5 {
		t.Fatalf("a read of another history made %d calls (GitHub served %d), want its own 5: the memo holds no other history", made, otherCalls.total())
	}
}

// TestTheHistoryMemoKeysAHistoryByItsRepositoryBaseAndHead: the memo answers a history under its
// repository, compared without case, its base and its head; another base or another head misses,
// and a nil memo answers nothing.
func TestTheHistoryMemoKeysAHistoryByItsRepositoryBaseAndHead(t *testing.T) {
	t.Parallel()
	memo := newCommitHistories(1<<20, 1<<20)
	memo.keep("Acme/Widgets", "base-1", "head-1", []string{"a step"})
	for _, row := range []struct {
		name             string
		repo, base, head string
		want             bool
	}{
		{"the same history, the repository in another case", "acme/widgets", "base-1", "head-1", true},
		{"another base", "acme/widgets", "base-2", "head-1", false},
		{"another head", "acme/widgets", "base-1", "head-2", false},
		{"another repository", "acme/gadgets", "base-1", "head-1", false},
		{"no base", "acme/widgets", "", "head-1", false},
	} {
		if _, held := memo.at(row.repo, row.base, row.head); held != row.want {
			t.Errorf("%s: the memo holds %s at %s...%s = %t, want %t", row.name, row.repo, row.base, row.head, held, row.want)
		}
	}
	var none *CommitHistories
	if _, held := none.at("acme/widgets", "base-1", "head-1"); held {
		t.Error("a nil memo holds a history, want none")
	}
	none.keep("acme/widgets", "base-1", "head-1", []string{"a step"})
}

// TestTheHistoryMemoDropsItsOldestHistoryPastItsBound: once the histories the memo holds pass its
// byte bound, it drops the one it kept longest ago first.
func TestTheHistoryMemoDropsItsOldestHistoryPastItsBound(t *testing.T) {
	t.Parallel()
	message := strings.Repeat("m", 1000)
	one := historyMemoSize([]string{message})
	memo := newCommitHistories(2*one, one)
	memo.keep("acme/widgets", "base", "head-1", []string{message})
	memo.keep("acme/widgets", "base", "head-2", []string{message})
	memo.keep("acme/widgets", "base", "head-3", []string{message})
	for head, want := range map[string]bool{"head-1": false, "head-2": true, "head-3": true} {
		if _, held := memo.at("acme/widgets", "base", head); held != want {
			t.Errorf("after three histories in a bound of two the memo holds the one at %s = %t, want %t", head, held, want)
		}
	}
}

// TestAHistoryPastThePerReadBoundIsNotKept: a history whose messages pass the memo's bound on one
// history is not kept, and the histories the memo held stay.
func TestAHistoryPastThePerReadBoundIsNotKept(t *testing.T) {
	t.Parallel()
	memo := newCommitHistories(1<<20, 4096)
	memo.keep("acme/widgets", "base", "short", []string{"a step"})
	memo.keep("acme/widgets", "base", "long", []string{strings.Repeat("m", 4097)})
	if _, held := memo.at("acme/widgets", "base", "long"); held {
		t.Error("the memo keeps a history past its bound on one history, want it read from GitHub at each read")
	}
	if _, held := memo.at("acme/widgets", "base", "short"); !held {
		t.Error("the memo dropped the history it held when it refused one past its bound on one history")
	}
}

// TestTheMemoKeepsTheLongestHistoriesAtTheirMeasuredSize: at the size a measured history's
// messages took, 1.9 MB as a decoded []string for 4,205 commits, the memo's production bounds keep
// every history a read takes whole: its bound on one history (commitHistoryReadBytes) keeps one of
// maxHistoryCommits, and its floor (commitHistoryMemoFloor) holds 21 histories of #10241's 6,829
// commits at once, 14 of githubCommitCap's 10,000 and 7 of maxHistoryCommits.
func TestTheMemoKeepsTheLongestHistoriesAtTheirMeasuredSize(t *testing.T) {
	t.Parallel()
	message := strings.Repeat("m", 1_900_000/4_205-commitMessageHeaderBytes)
	for _, row := range []struct{ commits, held int }{{6_829, 21}, {githubCommitCap, 14}, {maxHistoryCommits, 7}} {
		messages := slices.Repeat([]string{message}, row.commits)
		memo := newCommitHistories(commitHistoryMemoFloor, commitHistoryReadBytes)
		for i := range row.held {
			memo.keep("acme/widgets", "base", fmt.Sprint(i), messages)
		}
		for i := range row.held {
			if _, held := memo.at("acme/widgets", "base", fmt.Sprint(i)); !held {
				t.Fatalf("the memo at its floor dropped history %d of the %d of %d commits it was given, want every one held", i+1, row.held, row.commits)
			}
		}
	}
}

// TestOnlyAWritersWholeHistoryFillsTheMemo: only a whole history a writer's read validated through
// a comparison fills the memo. A read-only caller's read fills nothing, so a writer's read of the
// same history afterwards still costs every call; and a history that does not add up, past
// maxHistoryCommits, whose comparison GitHub fails to answer, or whose caller went away mid-read,
// leaves nothing.
func TestOnlyAWritersWholeHistoryFillsTheMemo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fills bool
		serve func(h *servedHistory) func()
	}{
		{name: "a read-only caller's whole read"},
		{name: "a merged pull request the comparison counts otherwise", fills: true, serve: func(h *servedHistory) func() {
			total := 299
			h.merged, h.total = true, &total
			return nil
		}},
		{name: "a comparison past maxHistoryCommits", fills: true, serve: func(h *servedHistory) func() {
			total := maxHistoryCommits + 1
			h.total = &total
			return nil
		}},
		{name: "a comparison GitHub fails at every try", fills: true, serve: func(h *servedHistory) func() {
			h.fail = func(w http.ResponseWriter, _ *http.Request, what string, _ int) bool {
				if what != "compare" {
					return false
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			return nil
		}},
		{name: "a read whose caller went away mid-read", fills: true, serve: func(h *servedHistory) func() {
			asked := make(chan struct{})
			var once sync.Once
			h.fail = func(_ http.ResponseWriter, r *http.Request, what string, page int) bool {
				if what != "compare" || page != 2 {
					return false
				}
				once.Do(func() { close(asked) })
				<-r.Context().Done()
				return true
			}
			return func() { <-asked }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			h := longHistory("acme/widgets", 7, "")
			var asked func()
			if row.serve != nil {
				asked = row.serve(h)
			}
			serveHistory(t, fake, h)
			client := fake.newHoldingClient()
			memo := newCommitHistories(64<<20, 16<<20)
			options := historyOptionsOf(h)
			options.memo, options.fills = memo, row.fills
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if asked != nil {
				go func() {
					asked()
					cancel()
				}()
			}
			token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
			_, _, err := fetchCommitMessagesWithToken(ctx, noPageWaits{}, client, token, "acme", "widgets", h.number, options)
			if row.fills && err == nil {
				t.Fatalf("the read answered the whole history, want the row's failure")
			}
			if _, held := memo.at("acme/widgets", h.base, h.headSHA()); held {
				t.Fatalf("the memo holds the history after %s, want nothing", row.name)
			}
		})
	}
	t.Run("a writer's read after a read-only caller's costs every call", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		h := longHistory("acme/widgets", 7, "")
		calls := serveHistory(t, fake, h)
		client := fake.newTestClient()
		memo := newCommitHistories(64<<20, 16<<20)
		token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
		for _, fills := range []bool{false, true} {
			options := historyOptionsOf(h)
			options.memo, options.fills = memo, fills
			if _, _, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number, options); err != nil {
				t.Fatalf("read the history (a writer's: %t): %v", fills, err)
			}
		}
		if got := calls.total(); got != 10 {
			t.Fatalf("a read-only caller's read and a writer's after it made %d calls, want 5 each: the read-only read fills nothing", got)
		}
		if _, held := memo.at("acme/widgets", h.base, h.headSHA()); !held {
			t.Fatal("the writer's whole read left nothing in the memo")
		}
	})
}

// TestStoredCommitKeysReachEveryReader: where no messages were read, the keys a stored whole read
// holds (attributionFacts.historyKeys) reach every reader of commit-derived input: the inputs
// (attributionInputsFrom), the deciding input of a commit trailer and of a commit mention, which
// is the keys-only text the walk of the stored rows gives, and the write-time recheck
// (headAttributionCheck), which judges with them and does not read a credit they decided as
// overtaken.
func TestStoredCommitKeysReachEveryReader(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	trailed := seedHeadIssue(t, ctx, pool, 811)
	mentioned := seedHeadIssue(t, ctx, pool, 812)
	url := "https://github.com/" + deliveryRepo + "/pull/81"
	facts := func(keys *commitKeys) attributionFacts {
		return attributionFacts{Repo: deliveryRepo, URL: url, Title: "Tidy the build", HeadRef: "topic", historyKeys: keys}
	}
	trailers := &commitKeys{trailers: []string{trailed}, mentions: []string{trailed, mentioned}}
	inputs := attributionInputsFrom(facts(trailers))
	if !slices.Equal(inputs.CommitTrailerKeys, []string{trailed}) || !slices.Equal(inputs.CommitKeys, []string{trailed, mentioned}) {
		t.Errorf("the inputs of stored keys are trailers %v and mentions %v, want %v and %v", inputs.CommitTrailerKeys, inputs.CommitKeys, []string{trailed}, []string{trailed, mentioned})
	}
	attributor := NewAttributor()
	for _, row := range []struct {
		name          string
		keys          *commitKeys
		issue, reason string
	}{
		{"a commit trailer", trailers, trailed, "a Dispatch: trailer of a commit names " + trailed},
		{"a commit mention", &commitKeys{trailers: []string{}, mentions: []string{mentioned}}, mentioned, mentioned + " mentioned in a commit message"},
	} {
		attributed, err := attributor.headAttribution(ctx, silentLog, pool, nil, facts(row.keys), deliveryRepo)
		if err != nil {
			t.Fatalf("%s: attribute: %v", row.name, err)
		}
		if creditedTo(attributed.issueKey) != row.issue || attributed.source != string(sourceCommitMessage) || attributed.reason != row.reason {
			t.Errorf("%s: credits %q from %s for %q, want %q from %s for %q", row.name, creditedTo(attributed.issueKey), attributed.source,
				attributed.reason, row.issue, sourceCommitMessage, row.reason)
		}
	}
	head := PullRequestHead{
		Repo: deliveryRepo, Number: 81, HeadSHA: sha("8"), HeadRef: "topic", BaseRef: "main", State: "open",
		IssueKey: &trailed, AttributionSource: string(sourceCommitMessage), AttributionComplete: true, URL: url,
		attributionCheck: &headAttributionCheck{attributor: attributor, facts: facts(trailers), headRepo: deliveryRepo},
	}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("write the head: %v", err)
	}
	var complete bool
	if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = 81`, deliveryRepo).Scan(&complete); err != nil {
		t.Fatalf("read the head: %v", err)
	}
	if stored := readHead(t, ctx, pool, deliveryRepo, 81); creditedTo(stored.IssueKey) != trailed || !complete {
		t.Errorf("the recheck left the head credited to %q, complete = %t, want %s, complete: the stored keys decided the write's credit", creditedTo(stored.IssueKey), complete, trailed)
	}
}

// TestADeliveryHistoryReadWritesItsCalls: a Delivery read whose attribution needs a history writes
// one Info line of it, whoever answers it: the intake's, the reconcile's refresh and its backfill,
// naming the repository, the number, the calls the history read made and whether the history is
// whole. The backfill's read, which the process's memo answers once the refresh earlier in the
// pass filled it, writes 0 calls.
func TestADeliveryHistoryReadWritesItsCalls(t *testing.T) {
	t.Parallel()
	historyLines := func(t *testing.T, logs []map[string]any) []string {
		t.Helper()
		var lines []string
		for _, record := range logs {
			if record["msg"] == historyReadMessage {
				lines = append(lines, fmt.Sprintf("%v#%v calls %v whole %v", record["repo"], record["number"], record["calls"], record["whole"]))
			}
		}
		return lines
	}
	t.Run("the intake", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		logs := captureIntakeLogs(t)
		fake := newFakeGitHub(t)
		h := longHistory("acme/gadgets", 6151, "")
		serveHistory(t, fake, h)
		intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
		envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": h.pullJSON(false)})
		if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
			t.Fatalf("handle the envelope: %v", err)
		}
		if got, want := historyLines(t, logs()), []string{"acme/gadgets#6151 calls 6 whole true"}; !slices.Equal(got, want) {
			t.Fatalf("the intake wrote the history lines %q, want %q: its list's 3 pages, its read of the pull request and the comparison's 2", got, want)
		}
	})
	t.Run("the reconcile's refresh and its backfill, which the memo answers", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		seedDeliverySettings(t, ctx, pool)
		fake := newFakeGitHub(t)
		fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
			mustEncode(t, w, searchResponseJSON(0, nil, false, ""))
		})
		noRuns(t, fake)
		h := longHistory("acme/widgets", 6152, "")
		h.merged = true
		serveHistory(t, fake, h)
		if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
			Repo: "acme/widgets", Number: h.number, HeadSHA: h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "open",
		}); err != nil {
			t.Fatalf("store the head of #%d: %v", h.number, err)
		}
		seedUnreadAttribution(t, ctx, pool, h.number)
		var buffer logtest.Buffer
		reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor().WithCommitHistories(NewCommitHistories()))
		reconcile.log = slog.New(slog.NewJSONHandler(&buffer, nil))
		reconcile.runOnce(ctx)
		if got, want := historyLines(t, logtest.JSONLines(t, buffer.String())), []string{
			"acme/widgets#6152 calls 5 whole true", "acme/widgets#6152 calls 0 whole true",
		}; !slices.Equal(got, want) {
			t.Fatalf("the pass wrote the history lines %q, want %q: the refresh's list pages and comparison pages, then the backfill's read, which the memo answers", got, want)
		}
	})
}

// TestAHistoryWhoseCallerWentAwayLeavesNoAnswer: within one request's memo (CommitMessageReads), a
// history read whose caller went away mid-read is no answer of its key: a caller that waited on it
// reads the history again on its own context rather than taking the first caller's error, and its
// whole read is the key's answer from then on.
func TestAHistoryWhoseCallerWentAwayLeavesNoAnswer(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	h := longHistory("acme/widgets", 7, "")
	asked := make(chan struct{})
	var held atomic.Bool
	held.Store(true)
	h.fail = func(_ http.ResponseWriter, r *http.Request, what string, _ int) bool {
		if what != "compare" || !held.Load() {
			return false
		}
		held.Store(false)
		close(asked)
		<-r.Context().Done()
		return true
	}
	calls := serveHistory(t, fake, h)
	client := fake.newHoldingClient()
	token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
	var reads CommitMessageReads
	first, leave := context.WithCancel(t.Context())
	firstDone := make(chan error, 1)
	go func() {
		_, err := reads.read(first, noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptionsOf(h))
		firstDone <- err
	}()
	testwait.Receive(t, "the first caller's read to ask for the comparison", asked)
	secondDone := make(chan []string, 1)
	go func() {
		messages, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptionsOf(h))
		if err != nil {
			t.Errorf("the waiting caller's read: %v", err)
		}
		secondDone <- messages
	}()
	leave()
	if err := testwait.Receive(t, "the first caller's read to end", firstDone); err == nil {
		t.Fatal("the read whose caller went away answered no error")
	}
	if got := testwait.Receive(t, "the waiting caller's read to end", secondDone); !slices.Equal(got, messagesOfCommits(h.history)) {
		t.Fatalf("the waiting caller's read answered %d messages, want the whole history: it reads again on its own context", len(got))
	}
	before := calls.total()
	if got, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptionsOf(h)); err != nil || !slices.Equal(got, messagesOfCommits(h.history)) || calls.total() != before {
		t.Fatalf("a later caller answered %d messages and %v in %d calls, want the second read's answer with no call", len(got), err, calls.total()-before)
	}
}

// TestAHistoryStoppedAtItsDeadlineStaysIncompleteForTheRequest: a history read that the results
// read's history deadline stops (WithHistoryDeadline) answers an error with the deadline's cause,
// tells the deadline's report what it made (HistoryStop), is kept as the key's answer for the rest
// of the request, so no later caller of the request asks GitHub for it again, and fills nothing in
// the process's memo.
func TestAHistoryStoppedAtItsDeadlineStaysIncompleteForTheRequest(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	h := longHistory("acme/widgets", 7, "")
	asked := make(chan struct{})
	var once sync.Once
	h.fail = func(_ http.ResponseWriter, r *http.Request, what string, page int) bool {
		if what != "compare" || page != 2 {
			return false
		}
		once.Do(func() { close(asked) })
		<-r.Context().Done()
		return true
	}
	calls := serveHistory(t, fake, h)
	client := fake.newHoldingClient()
	token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
	cause := errors.New("the test's history deadline passed")
	stop, passDeadline := context.WithCancelCause(t.Context())
	var stops []HistoryStop
	var mu sync.Mutex
	ctx := WithHistoryDeadline(t.Context(), stop, time.Now(), func(stopped HistoryStop) {
		mu.Lock()
		defer mu.Unlock()
		stops = append(stops, stopped)
	})
	reads := CommitMessageReads{Writer: true}
	memo := newCommitHistories(64<<20, 16<<20)
	options := historyOptionsOf(h)
	options.memo = memo
	go func() {
		<-asked
		passDeadline(cause)
	}()
	if _, err := reads.read(ctx, noPageWaits{}, client, token, "acme", "widgets", h.number, options); !errors.Is(err, cause) {
		t.Fatalf("the read stopped at its deadline answered %v, want the deadline's cause", err)
	}
	mu.Lock()
	reported := slices.Clone(stops)
	mu.Unlock()
	if len(reported) != 1 || reported[0].Repo != "acme/widgets" || reported[0].Number != h.number || reported[0].Calls != 5 || reported[0].PagesLeft != 1 {
		t.Fatalf("the deadline was told %+v, want one stop of acme/widgets#%d after 5 pages (3 list pages, 2 comparison pages) with 1 page left", reported, h.number)
	}
	before := calls.total()
	if _, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number, options); !errors.Is(err, cause) || calls.total() != before {
		t.Fatalf("a later caller of the request answered %v in %d calls, want the stopped read's answer with no call", err, calls.total()-before)
	}
	if _, held := memo.at("acme/widgets", h.base, h.headSHA()); held {
		t.Fatal("a history stopped at its deadline filled the memo")
	}
}

// TestEachTryOfAPageTakesACallSlot: a page read on a context that carries call slots
// (WithCallSlots) takes one for each try, for that try alone: the try is asked holding one call of
// the read's cap and one of the pool, with a cap of one a second read waits while the first's try
// is under way and asks once it ends, and a wait whose context ends answers that context's error.
// It runs in a synctest bubble, so the second read's wait is seen to block (synctest.Wait).
func TestEachTryOfAPageTakesACallSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := withCallSlots(t.Context(), 1)
		slots := ctx.Value(callSlotsKey{}).(callSlots)
		release := make(chan struct{})
		// A row that fails while the first try is held lets it go, so the bubble ends with no
		// goroutine blocked.
		letGo := sync.OnceFunc(func() { close(release) })
		defer letGo()
		first := make(chan error, 1)
		go func() {
			_, _, _, err := askGitHubPage(ctx, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
				if len(slots.limit) != 1 || len(slots.pool) != 1 {
					t.Errorf("the try was asked while the read's cap held %d calls and the pool %d, want the one call it took of each", len(slots.limit), len(slots.pool))
				}
				<-release
				return nil, http.StatusOK, nil, nil
			})
			first <- err
		}()
		synctest.Wait()
		waiting, giveUp := context.WithCancel(ctx)
		giveUp()
		if _, _, _, err := askGitHubPage(waiting, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
			t.Error("a try asked while the one slot was taken")
			return nil, http.StatusOK, nil, nil
		}); !errors.Is(err, context.Canceled) {
			t.Fatalf("a wait for the slot whose context ended answered %v, want context.Canceled", err)
		}
		var secondAsked atomic.Bool
		second := make(chan struct{})
		go func() {
			defer close(second)
			_, _, _, _ = askGitHubPage(ctx, noPageWaits{}, func(context.Context) ([]byte, int, http.Header, error) {
				secondAsked.Store(true)
				return nil, http.StatusOK, nil, nil
			})
		}()
		synctest.Wait()
		if secondAsked.Load() {
			t.Fatal("a second try asked while the first held the one slot")
		}
		letGo()
		if err := <-first; err != nil {
			t.Fatalf("the first read: %v", err)
		}
		<-second
		if !secondAsked.Load() {
			t.Fatal("the second read ended without asking once the first's try ended")
		}
		if len(slots.limit) != 0 || len(slots.pool) != 0 {
			t.Fatalf("once both reads ended the cap holds %d calls and the pool %d, want both given back", len(slots.limit), len(slots.pool))
		}
	})
}

// TestACancelledWaitGivesBackWhatItTook: a call takes its read's cap first and the process's pool
// second (takeCallSlot), so a read's calls that wait for its cap hold none of the pool, and a wait
// whose context ends gives back what it took. One that ends while it holds the cap and waits for
// the pool, which another read filled, and one that ends while it waits for the cap, which its own
// read filled, each leave both counts holding only the calls taken before it, and both are empty
// once those are given back.
func TestACancelledWaitGivesBackWhatItTook(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// pool is the size of the pool and limit the waiting read's cap; own and other are the
		// calls the waiting read and another read on the same pool took before the wait.
		pool, limit, own, other int
		// holding is the calls of the cap the wait holds while it waits.
		holding int
	}{
		{name: "a wait for the pool", pool: 1, limit: 2, other: 1, holding: 1},
		{name: "a wait for the cap", pool: 2, limit: 1, own: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pool := make(chan struct{}, row.pool)
				read, other := WithCallSlots(t.Context(), pool, row.limit), WithCallSlots(t.Context(), pool, row.pool)
				limit := read.Value(callSlotsKey{}).(callSlots).limit
				var releases []func()
				take := func(ctx context.Context, count int) {
					for range count {
						release, err := takeCallSlot(ctx)
						if err != nil {
							t.Fatalf("take a call before the wait: %v", err)
						}
						releases = append(releases, release)
					}
				}
				take(read, row.own)
				take(other, row.other)
				waiting, giveUp := context.WithCancel(read)
				answered := make(chan error, 1)
				go func() {
					release, err := takeCallSlot(waiting)
					if err == nil {
						release()
					}
					answered <- err
				}()
				synctest.Wait()
				if len(limit) != row.own+row.holding || len(pool) != row.own+row.other {
					t.Fatalf("while the wait waits, the cap holds %d calls and the pool %d, want %d and %d", len(limit), len(pool), row.own+row.holding, row.own+row.other)
				}
				giveUp()
				if err := <-answered; !errors.Is(err, context.Canceled) {
					t.Fatalf("the wait whose context ended answered %v, want context.Canceled", err)
				}
				if len(limit) != row.own || len(pool) != row.own+row.other {
					t.Fatalf("after the ended wait the cap holds %d calls and the pool %d, want %d and %d: the wait kept what it took",
						len(limit), len(pool), row.own, row.own+row.other)
				}
				for _, release := range releases {
					release()
				}
				if len(limit) != 0 || len(pool) != 0 {
					t.Fatalf("once every call is given back the cap holds %d and the pool %d, want both empty", len(limit), len(pool))
				}
			})
		})
	}
}

// commitPullsHistories serves on fake the pull requests of one commit of repo, each with its
// history (serveHistory's formats), the list of the commit's pull requests naming them all in their
// order; hold sees each comparison request first and answers it where it returns true. It answers
// the most requests of the histories that were under way at once.
func commitPullsHistories(t *testing.T, fake *fakeGitHub, repo string, hold func(w http.ResponseWriter, r *http.Request, h *servedHistory) bool, histories ...*servedHistory) *atomic.Int32 {
	t.Helper()
	var inFlight, peak atomic.Int32
	enter := func() func() {
		now := inFlight.Add(1)
		for {
			seen := peak.Load()
			if now <= seen || peak.CompareAndSwap(seen, now) {
				break
			}
		}
		return func() { inFlight.Add(-1) }
	}
	byNumber := map[string]*servedHistory{}
	for _, h := range histories {
		byNumber[fmt.Sprint(h.number)] = h
	}
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/{number}", repo), func(w http.ResponseWriter, r *http.Request) {
		defer enter()()
		mustEncode(t, w, byNumber[r.PathValue("number")].pullJSON(false))
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/{number}/commits", repo), func(w http.ResponseWriter, r *http.Request) {
		defer enter()()
		writeListPage(t, w, r, byNumber[r.PathValue("number")].listed())
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/compare/{basehead}", repo), func(w http.ResponseWriter, r *http.Request) {
		defer enter()()
		var h *servedHistory
		for _, held := range histories {
			if r.PathValue("basehead") == held.base+"..."+held.headSHA() {
				h = held
			}
		}
		if h == nil {
			t.Errorf("the comparison asked %s, which no history serves", r.PathValue("basehead"))
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if hold != nil && hold(w, r, h) {
			return
		}
		compared, page := h.comparison(), requestedPage(r)
		from, to := min((page-1)*250, len(compared)), min(page*250, len(compared))
		if to < len(compared) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, map[string]any{"status": "ahead", "total_commits": h.compareTotal(), "commits": commitsJSON(compared[from:to])})
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/commits/{sha}/pulls", repo), func(w http.ResponseWriter, r *http.Request) {
		listed := make([]any, len(histories))
		for i, h := range histories {
			listed[i] = h.pullJSON(true)
		}
		mustEncode(t, w, listed)
	})
	return &peak
}

// TestReadCommitPullsReadsHistoriesSideBySideInGitHubsOrder: a commit-pulls read on a context that
// carries call slots, with a request's memo, starts the history of each pull request whose commits
// can decide in a goroutine of its own, so the three histories are under way at once, and answers
// the rows in GitHub's order. Where an attribution fails part-way, a rate limit of the second
// history, the read answers the rows before it with its error, and only once the third history,
// which it started and never cancels, has ended.
func TestReadCommitPullsReadsHistoriesSideBySideInGitHubsOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := []string{seedHeadIssue(t, ctx, pool, 821), seedHeadIssue(t, ctx, pool, 822), seedHeadIssue(t, ctx, pool, 823)}
	histories := func() []*servedHistory {
		return []*servedHistory{
			longHistory(deliveryRepo, 821, issues[0]), longHistory(deliveryRepo, 822, issues[1]), longHistory(deliveryRepo, 823, issues[2]),
		}
	}
	t.Run("three histories under way at once", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		var arrived atomic.Int32
		all := make(chan struct{})
		commitPullsHistories(t, fake, deliveryRepo, func(_ http.ResponseWriter, r *http.Request, _ *servedHistory) bool {
			if requestedPage(r) != 1 {
				return false
			}
			if arrived.Add(1) == 3 {
				close(all)
			}
			select {
			case <-all:
			case <-r.Context().Done():
				return true
			}
			return false
		}, histories()...)
		pulls, err := NewAttributor().ReadCommitPulls(withCallSlots(ctx, 8), pool, fake.newHoldingClient(), &CommitMessageReads{}, HeadAnswers{}, deliveryRepo, sha("c"), time.Now())
		if err != nil {
			t.Fatalf("read the commit's pull requests: %v", err)
		}
		var credited []string
		for _, head := range pulls.Heads {
			credited = append(credited, fmt.Sprintf("#%d %s", head.Number, creditedTo(head.IssueKey)))
		}
		if want := []string{"#821 " + issues[0], "#822 " + issues[1], "#823 " + issues[2]}; !slices.Equal(credited, want) {
			t.Fatalf("the read answered %q, want %q: each whole history's credit, in GitHub's order", credited, want)
		}
	})
	t.Run("an attribution that fails part-way", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		thirdAsked, releaseThird := make(chan struct{}), make(chan struct{})
		// A row that fails while the third history is held lets it go, so the fake's close does not
		// wait on its held request.
		letThirdGo := sync.OnceFunc(func() { close(releaseThird) })
		defer letThirdGo()
		limited := make(chan struct{})
		commitPullsHistories(t, fake, deliveryRepo, func(w http.ResponseWriter, r *http.Request, h *servedHistory) bool {
			switch h.number {
			case 822:
				// Answered once the third history's comparison is under way, so the rate limit the
				// client keeps holds no request of the third history off GitHub before it is asked.
				select {
				case <-thirdAsked:
				case <-r.Context().Done():
					return true
				}
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit."}`)
				close(limited)
				return true
			case 823:
				if requestedPage(r) == 1 {
					close(thirdAsked)
					select {
					case <-releaseThird:
					case <-r.Context().Done():
						return true
					}
				}
			}
			return false
		}, histories()...)
		type answer struct {
			pulls CommitPulls
			err   error
			// thirdEnded is whether the third history's read had ended as the read answered.
			thirdEnded bool
		}
		reads := &CommitMessageReads{}
		answered := make(chan answer, 1)
		go func() {
			pulls, err := NewAttributor().ReadCommitPulls(withCallSlots(ctx, 8), pool, fake.newHoldingClient(), reads, HeadAnswers{}, deliveryRepo, sha("c"), time.Now())
			answered <- answer{pulls, err, historyReadEnded(reads, deliveryRepo, 823)}
		}()
		testwait.Receive(t, "the second history's rate limit", limited)
		testwait.Receive(t, "the third history to ask its comparison", thirdAsked)
		testwait.Quiet(t, "the read's answer while the third history is held", answered, 500*time.Millisecond,
			"no state the test reads shows the read choosing between answering at the second history's failure and "+
				"waiting for the third, real HTTP and Postgres keep it out of a synctest bubble, and the one later action "+
				"whose effect would show it, letting the third history go, is what a read that waits waits for")
		letThirdGo()
		got := testwait.Receive(t, "the read to answer", answered)
		if _, ok := githubapp.AsRateLimit(got.err); !ok || len(got.pulls.Heads) != 1 || got.pulls.Heads[0].Number != 821 {
			t.Fatalf("the read answered %d rows and %v, want #821's alone and the rate limit", len(got.pulls.Heads), got.err)
		}
		if !got.thirdEnded {
			t.Fatal("the read answered before the third history it started had ended")
		}
	})
}

// historyReadEnded is whether reads holds a read of pull request number of repo's history that has
// ended.
func historyReadEnded(reads *CommitMessageReads, repo string, number int) bool {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	for key, held := range reads.reads {
		if key.repo != strings.ToLower(repo) || key.number != number {
			continue
		}
		select {
		case <-held.done:
			return true
		default:
		}
	}
	return false
}

// TestAReadWithNoRequestMemoReadsItsHistoriesInTurn: a commit-pulls read with no request memo, or
// on a context that carries no call slots, starts no goroutine: it reads each history in turn, in
// GitHub's order, one request at a time.
func TestAReadWithNoRequestMemoReadsItsHistoriesInTurn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := []string{seedHeadIssue(t, ctx, pool, 831), seedHeadIssue(t, ctx, pool, 832)}
	for _, row := range []struct {
		name     string
		ctx      context.Context
		messages *CommitMessageReads
	}{
		{"call slots and no request memo", withCallSlots(ctx, 8), nil},
		{"a request memo and no call slots", ctx, &CommitMessageReads{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			var mu sync.Mutex
			var order []int
			peak := commitPullsHistories(t, fake, deliveryRepo, func(_ http.ResponseWriter, _ *http.Request, h *servedHistory) bool {
				mu.Lock()
				defer mu.Unlock()
				order = append(order, h.number)
				return false
			}, longHistory(deliveryRepo, 831, issues[0]), longHistory(deliveryRepo, 832, issues[1]))
			pulls, err := NewAttributor().ReadCommitPulls(row.ctx, pool, fake.newTestClient(), row.messages, HeadAnswers{}, deliveryRepo, sha("d"), time.Now())
			if err != nil || len(pulls.Heads) != 2 {
				t.Fatalf("the read answered %d rows and %v, want both", len(pulls.Heads), err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(order, []int{831, 831, 832, 832}) || peak.Load() != 1 {
				t.Fatalf("the read compared %v with %d requests under way at most, want each history's two pages in turn, one request at a time", order, peak.Load())
			}
		})
	}
}

// TestAHistoryReadAsksTheWidthItsCallerGives: a history read asks its comparison's pages after
// page 1 as many at a time as its context gives (comparePagesWide): a results read as many as its
// call slots' cap, an intake's head write intakeHistoryWidth, a reconcile pass's refresh, whose
// context carries neither, one at a time, and one at a time for a width under 1. Each row's
// comparison has 10 pages after page 1, and the fake holds each of them it is asked until the
// row's width of them are under way, so a read that asks one more is seen.
func TestAHistoryReadAsksTheWidthItsCallerGives(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	// direct is a read of h on the context on gives, by a caller that holds h's count, base and
	// head.
	direct := func(on func(context.Context) context.Context) func(t *testing.T, fake *fakeGitHub, h *servedHistory) func() error {
		return func(t *testing.T, fake *fakeGitHub, h *servedHistory) func() error {
			client, ctx := fake.newHoldingClient(), on(t.Context())
			token := func() (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
			return func() error {
				messages, _, err := fetchCommitMessagesWithToken(ctx, noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptionsOf(h))
				if err == nil && len(messages) != len(h.history) {
					return fmt.Errorf("the read answered %d messages, want the %d of the whole history", len(messages), len(h.history))
				}
				return err
			}
		}
	}
	// writtenComplete fails unless pool holds h's head row complete, as a write from its whole
	// history stores it.
	writtenComplete := func(ctx context.Context, pool *store.Pool, h *servedHistory) error {
		var complete bool
		if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = $2`, h.repo, h.number).Scan(&complete); err != nil {
			return fmt.Errorf("read the head of #%d: %w", h.number, err)
		}
		if !complete {
			return fmt.Errorf("the head of #%d is incomplete, want it written from its whole history", h.number)
		}
		return nil
	}
	for i, row := range []struct {
		name  string
		width int
		// start readies the row's read of h in the test's goroutine and answers the read, which
		// runs in another.
		start func(t *testing.T, fake *fakeGitHub, h *servedHistory) func() error
	}{
		{name: "a results read's call slots", width: 3, start: direct(func(ctx context.Context) context.Context { return withCallSlots(ctx, 3) })},
		{name: "an intake's head write", width: intakeHistoryWidth, start: func(t *testing.T, fake *fakeGitHub, h *servedHistory) func() error {
			tuning := tuningFor(t)
			tuning.clock = fakeIntakeClock()
			intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newHoldingClient(), events.NewBroker(), nil, NewAttributor())
			envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": h.repo}, "pull_request": h.pullJSON(false)})
			ctx := t.Context()
			return func() error {
				if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
					return err
				}
				return writtenComplete(ctx, pool, h)
			}
		}},
		{name: "a reconcile pass's refresh", width: 1, start: func(t *testing.T, fake *fakeGitHub, h *servedHistory) func() error {
			// A pool of the row's own, since the pass reads every unread row its pool holds.
			pool, ctx := deliveryTestPool(t)
			if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
				Repo: h.repo, Number: h.number, HeadSHA: h.headSHA(), HeadRef: h.branch, BaseRef: "main", State: "open",
			}); err != nil {
				t.Fatalf("store #%d unread: %v", h.number, err)
			}
			reconcile := NewReconcile(pool, fake.newHoldingClient(), nil, NewAttributor())
			return func() error {
				if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
					return err
				}
				return writtenComplete(ctx, pool, h)
			}
		}},
		{name: "a width under 1", width: 1, start: direct(func(ctx context.Context) context.Context { return withHistoryWidth(ctx, 0) })},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			number := 841 + i
			h := &servedHistory{repo: deliveryRepo, number: number, base: fmt.Sprintf("%08x%032x", number, 0), title: "Tidy the build", branch: "topic",
				history: historyOfLength(number, 11*comparePageSize, func(i int) string { return fmt.Sprintf("step %d", i) })}
			release := make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			defer letGo()
			var held atomic.Int32
			reached, past := make(chan struct{}), make(chan int32, 1)
			reach := sync.OnceFunc(func() { close(reached) })
			fake := newFakeGitHub(t)
			peak := commitPullsHistories(t, fake, deliveryRepo, func(_ http.ResponseWriter, r *http.Request, _ *servedHistory) bool {
				if requestedPage(r) == 1 {
					return false
				}
				select {
				case <-release:
					return false
				default:
				}
				switch n := held.Add(1); {
				case n == int32(row.width):
					reach()
				case n > int32(row.width):
					select {
					case past <- n:
					default:
					}
				}
				select {
				case <-release:
					return false
				case <-r.Context().Done():
					return true
				}
			}, h)
			read := row.start(t, fake, h)
			done := make(chan error, 1)
			go func() { done <- read() }()
			testwait.Receive(t, "the row's width of comparison pages after page 1 to be under way", reached)
			testwait.Quiet(t, "the count of comparison pages under way past the row's width", past, 500*time.Millisecond,
				"no state the test reads shows the read deciding to ask no more pages while these are held: its pages "+
					"arrive over real HTTP, which keeps it out of a synctest bubble, and the one later action whose effect "+
					"would show it, letting the held pages go, is what lets the read ask more")
			letGo()
			if err := testwait.Receive(t, "the history read to end", done); err != nil {
				t.Fatalf("the history read: %v", err)
			}
			if got := peak.Load(); got != int32(row.width) {
				t.Fatalf("%d of the comparison's pages were under way at once, want %d", got, row.width)
			}
		})
	}
}

// TestAnIntakeHistoryOfMaxCommitsFitsItsDeadlineAtWidthTwo: the intake's head write
// (recordPullRequestHead) of a pull request of 9,999 commits, the longest history a read takes
// whole, one under githubCommitCap, every page of whose history GitHub answers after the slowest
// latency #10241's reads measured, 1.37 s on the intake's clock, reads it whole inside its history
// deadline (intakeTuning.historyTimeout, 40 s) at intakeHistoryWidth, 44 calls in 25 rounds, and
// stores the row complete.
// TestAnIntakeHistoryOfMaxCommitsPassesItsDeadlineAtWidthOne is its control.
func TestAnIntakeHistoryOfMaxCommitsFitsItsDeadlineAtWidthTwo(t *testing.T) {
	t.Parallel()
	if complete, took := writeIntakeHeadOfMaxCommits(t, 851, intakeHistoryWidth); !complete {
		t.Fatalf("the head row is incomplete after %s on the intake's clock at %d pages at a time, want it complete inside the history deadline", took, intakeHistoryWidth)
	}
}

// TestAnIntakeHistoryOfMaxCommitsPassesItsDeadlineAtWidthOne: the control of
// TestAnIntakeHistoryOfMaxCommitsFitsItsDeadlineAtWidthTwo, the same head write one page at a
// time (withHistoryWidth(ctx, 1)): its 44 rounds pass the history deadline, and the row is stored
// incomplete.
func TestAnIntakeHistoryOfMaxCommitsPassesItsDeadlineAtWidthOne(t *testing.T) {
	t.Parallel()
	if complete, took := writeIntakeHeadOfMaxCommits(t, 852, 1); complete {
		t.Fatalf("the head row is complete after %s on the intake's clock one page at a time, want it incomplete past the history deadline", took)
	}
}

// writeIntakeHeadOfMaxCommits runs the intake's head write of pull request number, a history of
// 9,999 commits whose every page GitHub answers 1.37 s after it is asked on the intake's fake
// clock, width pages of its comparison at a time, and answers whether the row is stored complete
// and how far the clock moved. It moves the clock one latency only once the round's pages, the
// commit list's 3, the pull request and the comparison's page 1 one at a time and then
// min(width, pages left), are waiting on it, and fails where a round asks more.
func writeIntakeHeadOfMaxCommits(t *testing.T, number, width int) (complete bool, took time.Duration) {
	t.Helper()
	const latency = 1370 * time.Millisecond
	pool, _ := deliveryTestPool(t)
	clock := fakeIntakeClock()
	h := &servedHistory{repo: deliveryRepo, number: number, base: fmt.Sprintf("%08x%032x", number, 0), title: "Tidy the build", branch: "topic",
		history: historyOfLength(number, githubCommitCap-1, func(i int) string { return fmt.Sprintf("step %d", i) }),
		fail: func(_ http.ResponseWriter, r *http.Request, _ string, _ int) bool {
			select {
			case <-clock.After(latency):
				return false
			case <-r.Context().Done():
				return true
			}
		}}
	fake := newFakeGitHub(t)
	serveHistory(t, fake, h)
	tuning := tuningFor(t)
	tuning.clock = clock
	intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newHoldingClient(), events.NewBroker(), nil, NewAttributor())
	handling, cancel := clock.WithTimeout(t.Context(), tuning.messageTimeout)
	defer cancel()
	envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": h.repo}, "pull_request": h.pullJSON(false)})
	start := clock.Now()
	cut := start.Add(tuning.historyTimeout())
	done := make(chan error, 1)
	go func() {
		_, err := intake.recordPullRequestHead(withHistoryWidth(handling, width), envelope, number)
		done <- err
	}()
	rounds := []int{1, 1, 1, 1, 1}
	for left := (githubCommitCap-1+comparePageSize-1)/comparePageSize - 1; left > 0; left -= width {
		rounds = append(rounds, min(width, left))
	}
	waiting := func(armed []time.Time, due time.Time) int {
		count := 0
		for _, at := range armed {
			if at.Equal(due) {
				count++
			}
		}
		return count
	}
	for round, asked := range rounds {
		due := clock.Now().Add(latency)
		armed := clock.AwaitArmedWhere(t, fmt.Sprintf("round %d's %d pages to wait on GitHub's latency", round+1, asked), func(armed []time.Time) bool {
			return waiting(armed, due) >= asked
		})
		if got := waiting(armed, due); got != asked {
			t.Fatalf("round %d asked %d pages at once, want %d", round+1, got, asked)
		}
		clock.Advance(latency)
		if !clock.Now().Before(cut) {
			break
		}
	}
	if err := testwait.Receive(t, "the head write", done); err != nil {
		t.Fatalf("write the head of #%d: %v", number, err)
	}
	if err := pool.QueryRow(t.Context(), `select attribution_complete from pull_request_heads where repo = $1 and number = $2`, h.repo, number).Scan(&complete); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	return complete, clock.Now().Sub(start)
}
