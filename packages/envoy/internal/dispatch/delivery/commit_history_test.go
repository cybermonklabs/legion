package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type servedHistory struct {
	repo          string
	number        int
	merged        bool
	base          string
	history       []githubapp.Commit
	commits       *int
	list          []githubapp.Commit
	compared      []githubapp.Commit
	total         *int
	status        string
	pageSize      int
	pageBytes     []int
	title, branch string
	fail          func(w http.ResponseWriter, r *http.Request, what string, page int) bool
}

type historyCalls struct {
	pull, list, compare atomic.Int32
}

func (c *historyCalls) total() int {
	return int(c.pull.Load() + c.list.Load() + c.compare.Load())
}

func historyOfLength(number, n int, message func(i int) string) []githubapp.Commit {
	commits := make([]githubapp.Commit, n)
	for i := range commits {
		commits[i] = githubapp.Commit{SHA: fmt.Sprintf("%08x%032x", number, i+1), Message: message(i)}
	}
	return commits
}

func (h *servedHistory) headSHA() string {
	return h.history[len(h.history)-1].SHA
}

func (h *servedHistory) count() int {
	if h.commits != nil {
		return *h.commits
	}
	return len(h.history)
}

func (h *servedHistory) listed() []githubapp.Commit {
	if h.list != nil {
		return h.list
	}
	return h.history[max(0, len(h.history)-250):]
}

func (h *servedHistory) comparison() []githubapp.Commit {
	if h.compared != nil {
		return h.compared
	}
	return h.history
}

func (h *servedHistory) compareTotal() int {
	if h.total != nil {
		return *h.total
	}
	return len(h.comparison())
}

func (h *servedHistory) url() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", h.repo, h.number)
}

func (h *servedHistory) pullJSON(listForm bool) map[string]any {
	state := "open"
	if h.merged {
		state = "closed"
	}
	answer := map[string]any{
		"number": h.number, "title": h.title, "body": "", "html_url": h.url(),
		"user": map[string]any{"login": "octocat"}, "labels": []any{}, "state": state, "merged": h.merged,
		"created_at": "2026-11-27T12:57:00Z", "updated_at": "2026-11-28T12:57:00Z",
		"head": map[string]any{"ref": cmp.Or(h.branch, "topic"), "sha": h.headSHA(), "repo": map[string]any{"full_name": h.repo}},
		"base": map[string]any{"ref": "main", "sha": h.base, "repo": map[string]any{"full_name": h.repo}},
	}
	if h.merged {
		answer["merged_at"], answer["merge_commit_sha"] = "2026-11-28T12:57:00Z", fmt.Sprintf("%040x", h.number)
	}
	if !listForm {
		answer["commits"] = h.count()
	}
	return answer
}

func commitsJSON(commits []githubapp.Commit) []any {
	answer := make([]any, len(commits))
	for i, commit := range commits {
		answer[i] = map[string]any{"sha": commit.SHA, "commit": map[string]any{
			"message": commit.Message, "author": map[string]any{"date": "2026-11-27T12:57:00Z"},
		}}
	}
	return answer
}

func headCommitJSON(head string) []any {
	return commitsJSON([]githubapp.Commit{{SHA: head, Message: "the work"}})
}

func requestedPage(r *http.Request) int {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		return 1
	}
	return page
}

func writeListPage(t *testing.T, w http.ResponseWriter, r *http.Request, listed []githubapp.Commit) {
	t.Helper()
	page := requestedPage(r)
	from := min((page-1)*100, len(listed))
	to := min(from+100, len(listed))
	if to < len(listed) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	mustEncode(t, w, commitsJSON(listed[from:to]))
}

func serveHistory(t *testing.T, fake *fakeGitHub, h *servedHistory) *historyCalls {
	t.Helper()
	calls := &historyCalls{}
	pull := fmt.Sprintf("/repos/%s/pulls/%d", h.repo, h.number)
	failed := func(w http.ResponseWriter, r *http.Request, what string) bool {
		return h.fail != nil && h.fail(w, r, what, requestedPage(r))
	}
	fake.handle("GET "+pull, func(w http.ResponseWriter, r *http.Request) {
		calls.pull.Add(1)
		if failed(w, r, "pull") {
			return
		}
		mustEncode(t, w, h.pullJSON(false))
	})
	fake.handle("GET "+pull+"/commits", func(w http.ResponseWriter, r *http.Request) {
		listed := h.listed()
		if r.URL.Query().Get("per_page") == "1" {
			mustEncode(t, w, commitsJSON(listed[:1]))
			return
		}
		calls.list.Add(1)
		if failed(w, r, "list") {
			return
		}
		if got := r.URL.Query().Get("per_page"); got != "100" {
			t.Errorf("the commit list asked per_page=%s, want 100", got)
		}
		writeListPage(t, w, r, listed)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/compare/{basehead}", h.repo), func(w http.ResponseWriter, r *http.Request) {
		calls.compare.Add(1)
		if want := h.base + "..." + h.headSHA(); r.PathValue("basehead") != want {
			t.Errorf("the comparison asked %s, want %s", r.PathValue("basehead"), want)
		}
		if failed(w, r, "compare") {
			return
		}
		if got := r.URL.Query().Get("per_page"); got != strconv.Itoa(comparePageSize) {
			t.Errorf("the comparison asked per_page=%s, want %d", got, comparePageSize)
		}
		compared, size, page := h.comparison(), cmp.Or(h.pageSize, 250), requestedPage(r)
		from := min((page-1)*size, len(compared))
		to := min(from+size, len(compared))
		if to < len(compared) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		answer := map[string]any{"status": cmp.Or(h.status, "ahead"), "total_commits": h.compareTotal(), "commits": commitsJSON(compared[from:to])}
		body := mustMarshal(t, answer)
		if page <= len(h.pageBytes) && h.pageBytes[page-1] > len(body) {
			body = paddedWithFiles(t, answer, h.pageBytes[page-1])
		}
		_, _ = w.Write(body)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/commits/{sha}/pulls", h.repo), func(w http.ResponseWriter, r *http.Request) {
		mustEncode(t, w, []any{h.pullJSON(true)})
	})
	return calls
}

func paddedWithFiles(t *testing.T, answer map[string]any, size int) []byte {
	t.Helper()
	const files = 300
	patched := func(patch int) []byte {
		list := make([]any, files)
		for i := range list {
			list[i] = map[string]any{"filename": fmt.Sprintf("file-%03d.txt", i), "status": "modified", "patch": strings.Repeat("+", patch)}
		}
		answer["files"] = list
		return mustMarshal(t, answer)
	}
	short := size - len(patched(0))
	if short < 0 {
		t.Errorf("a page of %d bytes holds no %d files", size, files)
		return mustMarshal(t, answer)
	}
	body := patched(short / files)
	if rest := size - len(body); rest > 0 {
		list := answer["files"].([]any)
		list[0].(map[string]any)["patch"] = strings.Repeat("+", short/files+rest)
		body = mustMarshal(t, answer)
	}
	if len(body) != size {
		t.Errorf("padded a comparison's page 1 to %d bytes, want %d", len(body), size)
	}
	return body
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Errorf("encode %T: %v", v, err)
	}
	return body
}

type noPageWaits struct{}

func (noPageWaits) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func messagesOfCommits(commits []githubapp.Commit) []string {
	messages := make([]string, len(commits))
	for i, commit := range commits {
		messages[i] = commit.Message
	}
	return messages
}

// TestCommitMessageReadsKeysByHead: one request's memo of its history reads (CommitMessageReads)
// keeps each read under the head its caller holds the pull request at, so a push between two
// reads of one request reads the new head's history, and a read at the first head again takes
// the first read's answer with no call.
func TestCommitMessageReadsKeysByHead(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	before := historyOfLength(7, 2, func(i int) string { return fmt.Sprintf("before the push %d", i) })
	after := append(slices.Clone(before), historyOfLength(8, 1, func(int) string { return "the push" })...)
	var pushed atomic.Bool
	calls := serveHistory(t, fake, &servedHistory{repo: "acme/widgets", number: 7, base: fmt.Sprintf("%040d", 0), history: before,
		fail: func(w http.ResponseWriter, r *http.Request, what string, _ int) bool {
			if !pushed.Load() || what != "list" {
				return false
			}
			writeListPage(t, w, r, after)
			return true
		}})
	client := fake.newTestClient()
	token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
	var reads CommitMessageReads
	read := func(head string) []string {
		t.Helper()
		messages, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", 7, historyOptions{head: head})
		if err != nil {
			t.Fatalf("read #7 at %s: %v", head, err)
		}
		return messages
	}
	if got := read(before[1].SHA); !slices.Equal(got, messagesOfCommits(before)) {
		t.Fatalf("the read at the first head answered %q, want %q", got, messagesOfCommits(before))
	}
	pushed.Store(true)
	if got := read(after[2].SHA); !slices.Equal(got, messagesOfCommits(after)) {
		t.Fatalf("the read at the pushed head answered %q, want that head's history %q", got, messagesOfCommits(after))
	}
	if got := read(before[1].SHA); !slices.Equal(got, messagesOfCommits(before)) {
		t.Fatalf("the read at the first head again answered %q, want the first read's %q", got, messagesOfCommits(before))
	}
	if got := calls.list.Load(); got != 2 {
		t.Fatalf("the three reads asked GitHub for %d commit lists, want one for each head", got)
	}
}

func TestADiscoveryHistoryReadAnswersALaterRefresh(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed comparison %t", failed), func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			history := longHistory(deliveryRepo, 7, "")
			history.merged = true
			if failed {
				history.fail = func(w http.ResponseWriter, _ *http.Request, what string, _ int) bool {
					if what != "compare" {
						return false
					}
					w.WriteHeader(http.StatusInternalServerError)
					return true
				}
			}
			calls := serveHistory(t, fake, history)
			client := fake.newTestClient()
			token := tokenFor(client, deliveryRepo)
			payload := history.pullJSON(true)
			payload["base"].(map[string]any)["sha"] = ""
			var discovered pullRequestPayload
			if err := json.Unmarshal(mustMarshal(t, payload), &discovered); err != nil {
				t.Fatal(err)
			}
			options := payloadRead(deliveryRepo, deliveryRepo, deliveryRepo, token, discovered, nil, false, false, silentLog).history
			var reads CommitMessageReads
			first, firstErr := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, options)
			if failed {
				if firstErr == nil || first != nil {
					t.Fatalf("the failed discovery answered %q and %v, want no messages and its source error", first, firstErr)
				}
			} else if firstErr != nil || !slices.Equal(first, messagesOfCommits(history.history)) {
				t.Fatalf("the discovery answered %q and %v, want the whole history", first, firstErr)
			}
			before := calls.total()
			refreshed, _, err := reads.pullRequest(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, "")
			if err != nil {
				t.Fatal(err)
			}
			options = payloadRead(deliveryRepo, deliveryRepo, deliveryRepo, token, refreshed, nil, false, false, silentLog).history
			again, againErr := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, options)
			if !slices.Equal(again, first) || againErr != firstErr {
				t.Errorf("the refresh answered %q and %v, want the discovery's messages %q and source error %v", again, againErr, first, firstErr)
			}
			if made := calls.total() - before; made != 0 {
				t.Errorf("the refresh made %d requests after discovery, want none", made)
			}
		})
	}
}

func TestAnExplicitBaseReadJoinsAnOmittedBaseHistoryUnderWay(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	history := longHistory(deliveryRepo, 7, "")
	history.merged = true
	entered, release := make(chan struct{}), make(chan struct{})
	var released atomic.Bool
	unblock := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	defer unblock()
	var compares atomic.Int32
	history.fail = func(_ http.ResponseWriter, r *http.Request, what string, page int) bool {
		if what == "compare" && page == 1 && compares.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		return false
	}
	calls := serveHistory(t, fake, history)
	client := fake.newTestClient()
	token := tokenFor(client, deliveryRepo)
	listed := history.pullJSON(true)
	listed["base"].(map[string]any)["sha"] = ""
	var discovered pullRequestPayload
	if err := json.Unmarshal(mustMarshal(t, listed), &discovered); err != nil {
		t.Fatal(err)
	}
	omitted := payloadRead(deliveryRepo, deliveryRepo, deliveryRepo, token, discovered, nil, false, false, silentLog).history
	var reads CommitMessageReads
	type answer struct {
		messages []string
		err      error
	}
	first := make(chan answer, 1)
	go func() {
		messages, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, omitted)
		first <- answer{messages, err}
	}()
	testwait.Receive(t, "the omitted-base read's first comparison page", entered)
	refreshed, made, err := reads.pullRequest(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, "")
	if err != nil || made != 0 {
		t.Fatalf("the refresh's pull request answered %v in %d requests, want the in-flight history's completed payload", err, made)
	}
	explicit := payloadRead(deliveryRepo, deliveryRepo, deliveryRepo, token, refreshed, nil, false, false, silentLog).history
	omittedKey := historyKey{repo: deliveryRepo, number: history.number, head: omitted.head, base: omitted.at.base, at: omitted.at}
	explicitKey := historyKey{repo: deliveryRepo, number: history.number, head: explicit.head, base: explicit.base, at: explicit.at}
	reads.mu.Lock()
	underWay, joined := reads.reads[omittedKey], reads.reads[explicitKey]
	reads.mu.Unlock()
	if underWay == nil || joined != underWay {
		t.Fatalf("the explicit base read's key holds %p while the omitted-base read under way is %p, want the same read", joined, underWay)
	}
	second := make(chan answer, 1)
	go func() {
		messages, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, explicit)
		second <- answer{messages, err}
	}()
	unblock()
	want := messagesOfCommits(history.history)
	for name, ch := range map[string]chan answer{"the omitted-base read": first, "the explicit base read": second} {
		got := testwait.Receive(t, name, ch)
		if got.err != nil || !slices.Equal(got.messages, want) {
			t.Errorf("%s answered %d messages and %v, want the whole history", name, len(got.messages), got.err)
		}
	}
	if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{1, 3, 2} {
		t.Errorf("the two reads made pull/list/compare requests %v, want one history's [1 3 2]", got)
	}
}

func TestARequestHistoryMemoKeepsItsCapturedIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*servedHistory, *pullRequestPayload, *historyOptions)
		pages  int32
	}{
		{name: "discovery omits the base SHA of the refreshed pull request", change: func(_ *servedHistory, _ *pullRequestPayload, options *historyOptions) {
			options.base, options.pull = "", nil
		}},
		{name: "the base SHA moves under the same branch", pages: 5, change: func(h *servedHistory, payload *pullRequestPayload, options *historyOptions) {
			h.base = fmt.Sprintf("%040x", 99)
			h.history = h.history[20:]
			payload.Base.SHA = h.base
			count := h.count()
			payload.Commits = &count
			options.base = h.base
			pull := historyOf(*payload)
			options.pull = &pull
		}},
		{name: "the same comparison has another base branch proof", pages: 5, change: func(_ *servedHistory, _ *pullRequestPayload, options *historyOptions) {
			options.at.base = "release"
		}},
		{name: "discovery omits the base SHA under another base branch proof", pages: 5, change: func(_ *servedHistory, _ *pullRequestPayload, options *historyOptions) {
			options.at.base, options.base, options.pull = "release", "", nil
		}},
		{name: "the same comparison has an open rather than merged proof", pages: 5, change: func(_ *servedHistory, _ *pullRequestPayload, options *historyOptions) {
			options.at.merged = false
		}},
		{name: "the same comparison is read through another repository token", pages: 5, change: func(_ *servedHistory, _ *pullRequestPayload, options *historyOptions) {
			options.via = "acme-fork/widgets"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			history := longHistory(deliveryRepo, 7, "")
			history.merged = true
			calls := serveHistory(t, fake, history)
			client := fake.newTestClient()
			token := tokenFor(client, deliveryRepo)
			var reads CommitMessageReads
			payload, _, err := reads.pullRequest(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, "")
			if err != nil {
				t.Fatal(err)
			}
			options := payloadRead(deliveryRepo, deliveryRepo, deliveryRepo, token, payload, nil, false, false, silentLog).history
			if got, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, options); err != nil ||
				!slices.Equal(got, messagesOfCommits(history.history)) {
				t.Fatalf("the first history read answered %q and %v", got, err)
			}
			before := calls.total()
			row.change(history, &payload, &options)
			if got, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, options); err != nil ||
				!slices.Equal(got, messagesOfCommits(history.history)) {
				t.Fatalf("the second history read answered %q and %v, want its captured history", got, err)
			}
			if made := calls.total() - before; made != int(row.pages) {
				t.Errorf("the second history read made %d requests, want %d", made, row.pages)
			}
		})
	}
	t.Run("another token route cannot reuse a successful pull request or history", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		history := longHistory(deliveryRepo, 7, "")
		serveHistory(t, fake, history)
		client := fake.newTestClient()
		token := tokenFor(client, deliveryRepo)
		var reads CommitMessageReads
		payload, _, err := reads.pullRequest(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, "")
		if err != nil {
			t.Fatal(err)
		}
		options := payloadRead(deliveryRepo, deliveryRepo, deliveryRepo, token, payload, nil, false, false, silentLog).history
		if _, err := reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", history.number, options); err != nil {
			t.Fatal(err)
		}
		refused := errors.New("the other repository token was refused")
		otherToken := func(context.Context) (string, error) { return "", refused }
		if _, _, err := reads.pullRequest(t.Context(), noPageWaits{}, client, otherToken, "acme", "widgets", history.number, "acme-fork/widgets"); !errors.Is(err, refused) {
			t.Errorf("the other token's pull request read answered %v, want its refusal", err)
		}
		options.via, options.base, options.pull = "acme-fork/widgets", "", nil
		if got, err := reads.read(t.Context(), noPageWaits{}, client, otherToken, "acme", "widgets", history.number, options); !errors.Is(err, refused) || got != nil {
			t.Errorf("the other token's history read answered %q and %v, want no messages and its refusal", got, err)
		}
	})
}

func (r *commitMessageRead) failed() error {
	if r == nil {
		return nil
	}
	select {
	case <-r.done:
		if !r.abandoned {
			return r.err
		}
	default:
	}
	return nil
}

func TestCommitMessageReadsHistoryReadErrorSeparatesHeadsAndAbandonedReads(t *testing.T) {
	t.Parallel()
	const source = "upstream/widgets"
	const head = "1111111111111111111111111111111111111111"
	fake := newFakeGitHub(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var failureStatus atomic.Int32
	failureStatus.Store(http.StatusBadGateway)
	fake.handle("GET /repos/upstream/widgets/pulls/19/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(failureStatus.Load()))
		fmt.Fprint(w, `{"message":"upstream down"}`)
	})
	fake.handle("GET /repos/upstream/widgets/pulls/20/commits", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	client := fake.newTestClient()
	token := tokenFor(client, source)
	options := historyOptions{head: head, base: "captured-base"}
	var reads CommitMessageReads
	_, failed := reads.read(t.Context(), noPageWaits{}, client, token, "upstream", "widgets", 19, options)
	var status *githubapp.StatusError
	if !errors.As(failed, &status) || status.Status != http.StatusBadGateway {
		t.Fatalf("history answered %v, want its 502", failed)
	}
	key := historyKeyFor(source, 19, options)
	if got := reads.reads[key].failed(); got != failed {
		t.Fatalf("exact completed outcome = %v, want the original failure %v", got, failed)
	}
	for _, changed := range []historyKey{
		historyKeyFor(source, 19, historyOptions{head: head, base: "other-base"}),
		historyKeyFor(source, 19, historyOptions{head: "other-head", base: options.base}),
		historyKeyFor(source, 19, historyOptions{head: head, base: options.base, via: "acme/widgets"}),
	} {
		if got := reads.reads[changed].failed(); got != nil {
			t.Errorf("another captured identity %+v borrowed %v", changed, got)
		}
	}
	otherBase := options
	otherBase.base = "other-base"
	failureStatus.Store(http.StatusUnprocessableEntity)
	if _, err := reads.read(t.Context(), noPageWaits{}, client, token, "upstream", "widgets", 19, otherBase); !errors.As(err, &status) || status.Status != http.StatusUnprocessableEntity {
		t.Fatalf("the changed base answered %v, want its own 422 rather than the first base's 502", err)
	}
	if _, err := reads.read(t.Context(), noPageWaits{}, client, token, "upstream", "widgets", 19, options); err != failed {
		t.Fatalf("the original base answered %v after another base failed, want its original error %v", err, failed)
	}
	var cancelled CommitMessageReads
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := cancelled.read(ctx, noPageWaits{}, client, token, "upstream", "widgets", 20, options)
		done <- err
	}()
	testwait.Receive(t, "the history read to start", entered)
	key = historyKeyFor(source, 20, options)
	cancelled.mu.Lock()
	underWay := cancelled.reads[key]
	cancelled.mu.Unlock()
	if got := underWay.failed(); got != nil {
		t.Fatalf("a read under way answered %v", got)
	}
	cancel()
	if got := testwait.Receive(t, "the abandoned history", done); got == nil {
		t.Fatal("the cancelled read answered no error")
	}
	close(release)
	if got := cancelled.reads[key].failed(); got != nil {
		t.Fatalf("an abandoned read answered %v", got)
	}
}

// TestAShortCommitListThatEndsAtAnotherHeadIsIncomplete covers an unpinned read and an intake
// whose pinned comparison fails. Neither takes another head's list as a whole answer.
func TestAShortCommitListThatEndsAtAnotherHeadIsIncomplete(t *testing.T) {
	t.Parallel()
	t.Run("the history read", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		h := &servedHistory{repo: "acme/widgets", number: 7, base: fmt.Sprintf("%040d", 0),
			history: historyOfLength(7, 3, func(i int) string { return fmt.Sprintf("step %d", i) })}
		calls := serveHistory(t, fake, h)
		client := fake.newTestClient()
		token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
		logged := &logtest.Buffer{}
		var reads CommitMessageReads
		read := func(head string) ([]string, error) {
			return reads.read(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number,
				historyOptions{head: head, base: h.base, logger: slog.New(slog.NewJSONHandler(logged, nil))})
		}
		before := h.history[1].SHA
		for _, step := range []string{"the read", "a second read"} {
			messages, err := read(before)
			var incomplete *commitListIncompleteError
			if !errors.As(err, &incomplete) || incomplete.Final || messages != nil {
				t.Fatalf("%s at the head before the push answered %d messages and %v, want none and an incomplete history that is not final", step, len(messages), err)
			}
			if calls.total() != 1 {
				t.Fatalf("after %s at the head before the push GitHub served %d requests, want the list's one page", step, calls.total())
			}
		}
		if err := reads.reads[historyKeyFor(h.repo, h.number, historyOptions{head: before, base: h.base})].failed(); !errors.Is(err, errCommitListIncomplete) {
			t.Fatalf("the request's memo holds the read's error as %v, want the incomplete history", err)
		}
		messages, err := read(h.headSHA())
		if err != nil || !slices.Equal(messages, messagesOfCommits(h.history)) {
			t.Fatalf("the read at the list's own head answered %q and %v, want the whole list %q", messages, err, messagesOfCommits(h.history))
		}
		if calls.list.Load() != 2 || calls.pull.Load() != 0 || calls.compare.Load() != 0 {
			t.Fatalf("GitHub served %d list pages, %d pull request reads and %d comparison pages in the three reads; want 2, 0 and 0",
				calls.list.Load(), calls.pull.Load(), calls.compare.Load())
		}
		var counted []string
		for _, line := range logtest.JSONLines(t, logged.String()) {
			counted = append(counted, fmt.Sprintf("%v calls, whole %v", line["calls"], line["whole"]))
		}
		if want := []string{"1 calls, whole false", "0 calls, whole false", "1 calls, whole true"}; !slices.Equal(counted, want) {
			t.Fatalf("the three reads' lines count %q, want %q: the memo answers the second with no page", counted, want)
		}
	})
	t.Run("an empty list", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		h := &servedHistory{repo: "acme/widgets", number: 8, base: fmt.Sprintf("%040d", 0), list: []githubapp.Commit{},
			history: historyOfLength(8, 3, func(i int) string { return fmt.Sprintf("step %d", i) })}
		calls := serveHistory(t, fake, h)
		client := fake.newTestClient()
		token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
		messages, made, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptions{head: h.headSHA(), base: h.base})
		var incomplete *commitListIncompleteError
		if !errors.As(err, &incomplete) || incomplete.Final || incomplete.Got != 0 || messages != nil {
			t.Fatalf("the read of an empty commit list answered %d messages and %v, want none and an incomplete history of no commits that is not final", len(messages), err)
		}
		if made != 1 || calls.total() != 1 {
			t.Fatalf("the read counted %d calls and GitHub served %d, want the list's one page", made, calls.total())
		}
	})
	t.Run("an intake's head write", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issues := seedFirstSourceIssues(t, ctx, pool)
		const number = 6151
		h := &servedHistory{repo: "acme/gadgets", number: number, base: fmt.Sprintf("%040d", 0), title: "feat: the work", branch: "topic",
			history: historyOfLength(number, 3, func(i int) string {
				if i == 2 {
					return "The pushed step\n\nDispatch: " + issues.own
				}
				return fmt.Sprintf("step %d", i)
			})}
		fake := newFakeGitHub(t)
		serveHistory(t, fake, h)
		fake.handle("GET /repos/acme/gadgets/compare/main..."+h.history[1].SHA, func(w http.ResponseWriter, r *http.Request) {
			if want := "/repos/acme/gadgets/compare/main..." + h.history[1].SHA; r.URL.Path != want {
				t.Errorf("the pinned comparison asked %s, want %s", r.URL.Path, want)
			}
			w.WriteHeader(http.StatusBadGateway)
			mustEncode(t, w, map[string]any{"message": "the pinned history is temporarily unavailable"})
		})
		tuning := tuningFor(t)
		clock := fakeIntakeClock()
		tuning.clock = clock
		intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
		before := h.history[1].SHA
		pull := h.pullJSON(false)
		pull["head"].(map[string]any)["sha"] = before
		envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": h.repo}, "pull_request": pull})
		handled := make(chan error, 1)
		go func() {
			_, err := intake.handlePullRequestEnvelope(ctx, nil, envelope)
			handled <- err
		}()
		for attempt := 1; attempt < githubPageAttempts; attempt++ {
			at := clock.Now().Add(time.Duration(attempt) * githubPageRetryWait)
			clock.AwaitArmedAt(t, "the pinned comparison's retry", at)
			clock.Set(at)
		}
		if err := testwait.Receive(t, "the envelope at the head before the push to finish after its comparison retries", handled); err != nil {
			t.Fatalf("handle the envelope at the head before the push: %v", err)
		}
		var complete, wholeRead, keysKept bool
		if err := pool.QueryRow(ctx, `select attribution_complete, attribution_whole_read_at is not null, attribution_commit_keys_head is not null
			from pull_request_heads where repo = $1 and number = $2`, h.repo, number).Scan(&complete, &wholeRead, &keysKept); err != nil {
			t.Fatalf("read the head of #%d: %v", number, err)
		}
		if head := readHead(t, ctx, pool, h.repo, number); head.HeadSHA != before || complete || wholeRead || keysKept || head.IssueKey != nil {
			t.Fatalf("the head of #%d is at %s, complete = %t, with a whole-read marker %t and history keys %t, credited to %q; want it at %s, incomplete, crediting nobody, with neither",
				number, head.HeadSHA, complete, wholeRead, keysKept, creditedTo(head.IssueKey), before)
		}
	})
}

// TestAPullRequestThatNamesNoCountGivesNoCount: a history past the 250 commits GitHub lists whose
// read of the pull request names no count of its commits is incomplete, and its error names no
// count of GitHub's, since GitHub gave none.
func TestAPullRequestThatNamesNoCountGivesNoCount(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	h := longHistory("acme/widgets", 7, "")
	h.fail = func(w http.ResponseWriter, _ *http.Request, what string, _ int) bool {
		if what != "pull" {
			return false
		}
		mustEncode(t, w, h.pullJSON(true))
		return true
	}
	serveHistory(t, fake, h)
	client := fake.newTestClient()
	token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
	_, _, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptions{head: h.headSHA()})
	var incomplete *commitListIncompleteError
	if !errors.Is(err, errCommitListIncomplete) || !errors.As(err, &incomplete) {
		t.Fatalf("the read answered %v, want an incomplete history", err)
	}
	got := *incomplete
	got.Reason = ""
	if want := (commitListIncompleteError{Number: h.number, Want: -1, Got: len(h.listed()), Base: h.base, Head: h.headSHA()}); got != want {
		t.Fatalf("the incomplete history is %+v, want %+v: GitHub's count held as -1, since its answer named none, beside the listed commits the read found", got, want)
	}
	if strings.Contains(err.Error(), "GitHub counts") {
		t.Fatalf("the error reads %q, want no count of GitHub's: its answer named none", err)
	}
}

// TestAHistoryAtGitHubsCountCapIsNeverWhole: GitHub's counts of a history stop at 10,000. For a
// branch 10,844 commits ahead of its base it answers the pull request's count as 10,000 and its
// comparison's total as 10,000, and the comparison lists the newest 10,000 commits. So a total of
// 10,000 is no count of a whole history, whatever the pull request counts. The read fails at the
// cap (errHistoryAtCap), which GitHub's answers refuse for good (historyRefusedForGood), after page
// 1 of the comparison alone; its error names GitHub's cap, and it answers no message.
// An intake's head write of the branch of 10,844 commits, whose newest commit's trailer names an
// issue, stores its row incomplete, crediting nobody, with no whole-read marker and no history
// keys.
func TestAHistoryAtGitHubsCountCapIsNeverWhole(t *testing.T) {
	t.Parallel()
	step := func(i int) string { return fmt.Sprintf("step %d", i) }
	atCap := 10_000
	ahead := historyOfLength(6152, 10_844, step)
	for _, row := range []struct {
		name    string
		history *servedHistory
	}{
		{name: "a pull request that counts 10,000 of a branch 10,844 ahead",
			history: &servedHistory{history: ahead, commits: &atCap, compared: ahead[len(ahead)-atCap:]}},
		{name: "a comparison whose total is 10,000 beside a count of 300",
			history: &servedHistory{history: historyOfLength(6152, 300, step), total: &atCap}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := row.history
			h.repo, h.number, h.base = "acme/widgets", 6152, fmt.Sprintf("%040d", 0)
			fake := newFakeGitHub(t)
			calls := serveHistory(t, fake, h)
			client := fake.newTestClient()
			token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
			messages, made, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", h.number,
				historyOptions{head: h.headSHA(), base: h.base})
			if messages != nil || !errors.Is(err, errHistoryAtCap) || !historyRefusedForGood(err) {
				t.Fatalf("the read answered %d messages and %v, want none and a history at GitHub's cap, refused for good", len(messages), err)
			}
			if !strings.Contains(err.Error(), "cap of 10000") {
				t.Errorf("the error reads %q, want it to name GitHub's cap of 10000", err)
			}
			if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{1, 3, 1} || made != 5 {
				t.Errorf("the fake served %d pull request reads, %d list pages and %d comparison pages, and the read counted %d calls; want 1, 3, 1 and 5",
					got[0], got[1], got[2], made)
			}
		})
	}
	t.Run("an intake's head write", func(t *testing.T) {
		t.Parallel()
		pool, ctx := deliveryTestPool(t)
		issues := seedFirstSourceIssues(t, ctx, pool)
		const number = 6153
		history := historyOfLength(number, 10_844, func(i int) string {
			if i == 10_843 {
				return "The newest step\n\nDispatch: " + issues.own
			}
			return step(i)
		})
		h := &servedHistory{repo: "acme/gadgets", number: number, base: fmt.Sprintf("%040d", 0), title: "Tidy the build", branch: "topic",
			history: history, commits: &atCap, compared: history[len(history)-atCap:]}
		fake := newFakeGitHub(t)
		calls := serveHistory(t, fake, h)
		tuning := tuningFor(t)
		tuning.clock = fakeIntakeClock()
		intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
		envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": h.repo}, "pull_request": h.pullJSON(false)})
		if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
			t.Fatalf("handle the envelope: %v", err)
		}
		var complete, wholeRead, keysKept bool
		if err := pool.QueryRow(ctx, `select attribution_complete, attribution_whole_read_at is not null, attribution_commit_keys_head is not null
			from pull_request_heads where repo = $1 and number = $2`, h.repo, number).Scan(&complete, &wholeRead, &keysKept); err != nil {
			t.Fatalf("read the head of #%d: %v", number, err)
		}
		if head := readHead(t, ctx, pool, h.repo, number); complete || wholeRead || keysKept || head.IssueKey != nil {
			t.Fatalf("the head of #%d is complete = %t, with a whole-read marker %t and history keys %t, credited to %q; want it incomplete, crediting nobody, with neither",
				number, complete, wholeRead, keysKept, creditedTo(head.IssueKey))
		}
		if got := calls.compare.Load(); got != 1 {
			t.Errorf("the intake asked %d pages of the comparison, want page 1 alone: its total is at GitHub's cap", got)
		}
	})
}

// TestAnIntakeWhoseHistoryReadPassesItsDeadlineWritesTheRowIncomplete: an intake's head
// write whose history read GitHub holds past the read's own deadline (intakeTuning.historyTimeout,
// on the intake's clock) writes the head row anyway, within the handler's message timeout, which
// has not passed: incomplete, crediting nobody, and unread. The envelope is not handed back: the
// write is no failure of the head's.
func TestAnIntakeWhoseHistoryReadPassesItsDeadlineWritesTheRowIncomplete(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 6150
	history := historyOfLength(number, 300, func(i int) string {
		if i == 10 {
			return "An older step\n\nDispatch: " + issues.own
		}
		return fmt.Sprintf("step %d", i)
	})
	asked := make(chan struct{}, 1)
	fake := newFakeGitHub(t)
	h := &servedHistory{repo: "acme/gadgets", number: number, base: fmt.Sprintf("%040d", 0), title: "feat: the work", branch: "topic", history: history,
		fail: func(_ http.ResponseWriter, r *http.Request, what string, _ int) bool {
			if what != "compare" {
				return false
			}
			select {
			case asked <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return true
		}}
	serveHistory(t, fake, h)
	clock := fakeIntakeClock()
	tuning := tuningFor(t)
	tuning.clock = clock
	intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newHoldingClient(), events.NewBroker(), nil, NewAttributor())
	handling, cancel := clock.WithTimeout(ctx, tuning.messageTimeout)
	defer cancel()
	envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": h.pullJSON(false)})
	handled := make(chan error, 1)
	go func() {
		_, err := intake.handlePullRequestEnvelope(handling, nil, envelope)
		handled <- err
	}()
	testwait.Receive(t, "the history read to ask for the comparison", asked)
	clock.Advance(tuning.historyTimeout())
	if err := testwait.Receive(t, "the envelope's handling to end once its history read's deadline passed", handled); err != nil {
		t.Fatalf("the envelope's handling answered %v, want none: a head row written without its history is no failure to hand back", err)
	}
	if handling.Err() != nil {
		t.Fatalf("the handler's own deadline passed at %s: %v; want the head written inside it", tuning.historyTimeout(), handling.Err())
	}
	var complete bool
	if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = 'acme/gadgets' and number = $1`, number).Scan(&complete); err != nil {
		t.Fatalf("read the head of #%d: %v", number, err)
	}
	if head := readHead(t, ctx, pool, "acme/gadgets", number); complete || head.CheckedAt != nil || head.IssueKey != nil || head.HeadSHA != h.headSHA() {
		t.Fatalf("the head of #%d is at %s, complete = %t, read at %v and credited to %q; want it at %s, incomplete, unread and crediting nobody",
			number, head.HeadSHA, complete, head.CheckedAt, creditedTo(head.IssueKey), h.headSHA())
	}
}

func TestAnIntakesLateHistoryTokenMintEndsAtTheHistoryDeadline(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	clock := fakeIntakeClock()
	tuning := tuningFor(t)
	tuning.clock = clock
	fake := newFakeGitHub(t)
	minting := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	fake.handle("POST /app/installations/1/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read the token mint request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if fake.tokenMints.Add(1) == 1 {
			w.WriteHeader(http.StatusCreated)
			mustEncode(t, w, map[string]any{"token": "ghs_fake_1_1", "expires_at": time.Now().Add(time.Minute)})
			return
		}
		close(minting)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	h := &servedHistory{repo: "acme/gadgets", number: 6154, base: fmt.Sprintf("%040d", 0), title: "Tidy the build", branch: "topic",
		history: historyOfLength(6154, 300, func(i int) string { return fmt.Sprintf("step %d", i) })}
	h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
		if what == "list" && page == 1 {
			clock.Advance(tuning.historyTimeout() - time.Second)
		}
		return false
	}
	calls := serveHistory(t, fake, h)
	intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newHoldingClient(), events.NewBroker(), nil, NewAttributor())
	handling, cancel := clock.WithTimeout(ctx, tuning.messageTimeout)
	defer cancel()
	envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": h.repo}, "pull_request": h.pullJSON(false)})
	handled := make(chan error, 1)
	started := clock.Now()
	go func() {
		_, err := intake.handlePullRequestEnvelope(handling, nil, envelope)
		handled <- err
	}()
	testwait.Receive(t, "the second history page's token mint", minting)
	if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{0, 1, 0} {
		t.Fatalf("the held mint follows pull/list/compare calls %v, want [0 1 0]: it must be list page 2's token", got)
	}
	if made := fake.tokenMints.Load(); made != 2 {
		t.Fatalf("the held mint is number %d, want 2", made)
	}
	if elapsed := clock.Now().Sub(started); elapsed != tuning.historyTimeout()-time.Second {
		t.Fatalf("the held mint started %s into the history read, want %s", elapsed, tuning.historyTimeout()-time.Second)
	}
	clock.Advance(time.Second)
	err, ended := testwait.Within(handled, 2*time.Second)
	if !ended {
		cancel()
		testwait.Receive(t, "the old token callback to stop after its handler is canceled", handled)
		t.Fatal("the history's late token mint outlived its own deadline")
	}
	if err != nil {
		t.Fatalf("handle the envelope: %v", err)
	}
	if handling.Err() != nil {
		t.Fatalf("the handler ended with %v before its head write", handling.Err())
	}
	var complete, wholeRead bool
	if err := pool.QueryRow(ctx, `select attribution_complete, attribution_whole_read_at is not null
		from pull_request_heads where repo = $1 and number = $2`, h.repo, h.number).Scan(&complete, &wholeRead); err != nil {
		t.Fatalf("read the head row: %v", err)
	}
	head := readHead(t, ctx, pool, h.repo, h.number)
	if complete || wholeRead || head.CheckedAt != nil || head.IssueKey != nil || head.HeadSHA != h.headSHA() {
		t.Fatalf("the head is %+v, complete %t, whole %t; want the envelope's head incomplete, unread and uncredited", head, complete, wholeRead)
	}
	if got := [3]int32{calls.pull.Load(), calls.list.Load(), calls.compare.Load()}; got != [3]int32{0, 1, 0} {
		t.Errorf("the read made pull/list/compare calls %v, want [0 1 0]: the failed token mint counts no page", got)
	}
}

func TestAPinnedShortListComparisonMustBeWholeAndRetryableWhileOpen(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	const moved = "2222222222222222222222222222222222222222"
	for _, row := range []struct {
		name    string
		status  int
		total   int
		last    string
		refused bool
		whole   bool
	}{
		{name: "the pinned head answers whole", total: 1, last: head, whole: true},
		{name: "a transient failure stays retryable", status: http.StatusBadGateway},
		{name: "another last head stays retryable", total: 1, last: moved},
		{name: "GitHub's count cap is no whole history", total: 10_000, last: head, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: moved, Message: "another head"}}))
			})
			fake.handle("GET /repos/acme/widgets/compare/main..."+head, func(w http.ResponseWriter, _ *http.Request) {
				if row.status != 0 {
					w.WriteHeader(row.status)
					mustEncode(t, w, map[string]any{"message": "temporarily unavailable"})
					return
				}
				mustEncode(t, w, map[string]any{"total_commits": row.total,
					"commits": commitsJSON([]githubapp.Commit{{SHA: row.last, Message: "the pinned work"}})})
			})
			client := fake.newTestClient()
			token := func(ctx context.Context) (string, error) { return client.RepositoryToken(ctx, "acme", "widgets") }
			messages, _, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", 7,
				historyOptions{head: head, at: commitHead{sha: head, base: "main", baseRead: true}})
			if row.whole {
				if err != nil || !slices.Equal(messages, []string{"the pinned work"}) {
					t.Fatalf("the pinned comparison answered %q and %v, want its whole history", messages, err)
				}
			} else if err == nil || messages != nil || commitReadRefusedForGood(err) != row.refused {
				t.Fatalf("the pinned comparison answered %q and %v, refused for good %t; want no messages and refusal %t",
					messages, err, commitReadRefusedForGood(err), row.refused)
			}
		})
	}
}

func TestHistoryCountContradictionsAndSiblingFailures(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	const base = "0000000000000000000000000000000000000001"
	t.Run("short list with supplied 10,000 cap fails before exit", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		var listCalls atomic.Int32
		fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) {
			listCalls.Add(1)
			mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: head, Message: "only one"}}))
		})
		client := fake.newTestClient()
		token := tokenFor(client, "acme/widgets")
		atCap := githubCommitCap
		messages, _, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", 7,
			historyOptions{head: head, base: base, pull: &pullHistory{commits: &atCap, base: base, head: head, open: true}})
		if messages != nil || !errors.Is(err, errHistoryAtCap) || !historyRefusedForGood(err) {
			t.Fatalf("short list at cap answered %q and %v, want errHistoryAtCap refused for good", messages, err)
		}
		if got := listCalls.Load(); got != 0 {
			t.Errorf("short list at cap made %d list calls, want 0", got)
		}
	})
	t.Run("short list with contradictory supplied count fails", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		fake.handle("GET /repos/acme/widgets/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, commitsJSON([]githubapp.Commit{{SHA: head, Message: "only one"}}))
		})
		client := fake.newTestClient()
		token := tokenFor(client, "acme/widgets")
		wantCount := 5
		messages, _, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", 7,
			historyOptions{head: head, base: base, pull: &pullHistory{commits: &wantCount, base: base, head: head, open: true}})
		if messages != nil || !errors.Is(err, errCommitListIncomplete) {
			t.Fatalf("contradictory short list answered %q and %v, want errCommitListIncomplete", messages, err)
		}
	})
	t.Run("memo hit with contradictory supplied count fails", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		client := fake.newTestClient()
		token := tokenFor(client, "acme/widgets")
		memo := newCommitHistories(64<<20, 16<<20)
		memo.keep("acme/widgets", base, head, []string{"first", "second"})
		wantCount := 5
		messages, made, err := fetchCommitMessagesWithToken(t.Context(), noPageWaits{}, client, token, "acme", "widgets", 7,
			historyOptions{head: head, base: base, memo: memo, pull: &pullHistory{commits: &wantCount, base: base, head: head, open: true}})
		if messages != nil || !errors.Is(err, errCommitListIncomplete) || made != 0 {
			t.Fatalf("contradictory memo hit answered %q, %d calls, %v; want errCommitListIncomplete in 0 calls", messages, made, err)
		}
	})
	t.Run("nondeadline sibling page failure survives a later history deadline", func(t *testing.T) {
		t.Parallel()
		fake := newFakeGitHub(t)
		h := &servedHistory{repo: "acme/widgets", number: 8, base: base,
			history: historyOfLength(8, 750, func(i int) string { return fmt.Sprintf("step %d", i) })}
		page3Entered := make(chan struct{})
		page2Go := make(chan struct{})
		stop, expire := context.WithCancelCause(t.Context())
		deadlineErr := errors.New("history deadline expired")
		h.fail = func(w http.ResponseWriter, r *http.Request, what string, page int) bool {
			if what != "compare" {
				return false
			}
			switch page {
			case 2:
				<-page2Go
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprint(w, `{"message":"validation failed"}`)
				return true
			case 3:
				close(page3Entered)
				<-r.Context().Done()
				expire(deadlineErr)
				return true
			}
			return false
		}
		serveHistory(t, fake, h)
		client := fake.newTestClient()
		token := tokenFor(client, "acme/widgets")
		go func() {
			<-page3Entered
			close(page2Go)
		}()
		ctx := WithCallSlots(WithHistoryDeadline(t.Context(), stop, nil), make(chan struct{}, 4), 2)
		messages, _, err := fetchCommitMessagesWithToken(ctx, noPageWaits{}, client, token, "acme", "widgets", h.number, historyOptionsOf(h))
		var statusErr *githubapp.StatusError
		if messages != nil || !errors.As(err, &statusErr) || statusErr.Status != http.StatusUnprocessableEntity {
			t.Fatalf("sibling 422 before deadline answered %q and %v, want 422 preserved", messages, err)
		}
		if errors.Is(err, deadlineErr) {
			t.Errorf("later deadline replaced the sibling 422 error: %v", err)
		}
	})
}
