package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

// servedHistory is one pull request as a fake GitHub serves its history (serveHistory), in the
// formats GitHub answered for cybermonklabs/legion#10593 (testdata/pull-10593*.json,
// testdata/compare-10593-page-*.json): the pull request with its count of commits and its base and
// head commits, its commit list, GitHub's newest 250 of them at most, 100 to a page, and the
// comparison of its base and head, oldest first, 250 to a page, each page naming the next.
type servedHistory struct {
	repo   string
	number int
	// state is the pull request's state, open where empty; merged makes it closed and merged.
	state  string
	merged bool
	base   string
	// history is the pull request's whole history, oldest first; its last commit is the head.
	history []githubapp.Commit
	// commits is the count the pull request answers, len(history) where nil.
	commits *int
	// head is the head the pull request answers, history's last where empty.
	head string
	// list is what the commit list answers, history's newest 250 where nil.
	list []githubapp.Commit
	// compared is what the comparison lists, history where nil; total is its total_commits,
	// len(compared) where nil; status its status, ahead where empty; pageSize the commits a page of
	// it holds, 250 where 0; pageBytes pads its page p with files to pageBytes[p-1] bytes, as long
	// as GitHub's pages measured.
	compared  []githubapp.Commit
	total     *int
	status    string
	pageSize  int
	pageBytes []int
	// title, body, branch and headRepo are the pull request's own (headRepo is repo where empty).
	title, body, branch, headRepo string
	// fail answers a request itself where it says so: what is "pull", "list" or "compare", and page
	// the page the request asked for.
	fail func(w http.ResponseWriter, r *http.Request, what string, page int) bool
}

// historyCalls counts the requests a fake GitHub served for one pull request's history: its reads
// of the pull request, of its commit list's pages and of its comparison's pages.
type historyCalls struct {
	pull, list, compare atomic.Int32
}

func (c *historyCalls) total() int {
	return int(c.pull.Load() + c.list.Load() + c.compare.Load())
}

// historyOfLength is n commits of pull request number, oldest first, whose i-th carries
// message(i), each with a sha of its own.
func historyOfLength(number, n int, message func(i int) string) []githubapp.Commit {
	commits := make([]githubapp.Commit, n)
	for i := range commits {
		commits[i] = githubapp.Commit{SHA: fmt.Sprintf("%08x%032x", number, i+1), Message: message(i)}
	}
	return commits
}

func (h *servedHistory) headSHA() string {
	if h.head != "" {
		return h.head
	}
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

// pullJSON is the pull request as GitHub answers it: alone (GET pulls/{n}), with its count of
// commits, or in the list form of a commit's pull requests, which carries no count.
func (h *servedHistory) pullJSON(listForm bool) map[string]any {
	state := cmp.Or(h.state, "open")
	if h.merged {
		state = "closed"
	}
	answer := map[string]any{
		"number": h.number, "title": h.title, "body": h.body, "html_url": h.url(),
		"user": map[string]any{"login": "octocat"}, "labels": []any{}, "state": state, "merged": h.merged,
		"created_at": "2026-11-27T12:57:00Z", "updated_at": "2026-11-28T12:57:00Z",
		"head": map[string]any{"ref": cmp.Or(h.branch, "topic"), "sha": h.headSHA(), "repo": map[string]any{"full_name": cmp.Or(h.headRepo, h.repo)}},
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

// requestedPage is the page r asks for, 1 where it names none.
func requestedPage(r *http.Request) int {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		return 1
	}
	return page
}

// writeListPage answers r, a read of a pull request's commit list, with its page of listed, 100
// to a page, naming the next page while one is left.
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

// serveHistory serves h on fake: the pull request, its commit list (and the one commit a
// first-commit read asks for, per_page=1, which it does not count), its comparison, and the list
// of a commit's pull requests for any commit, which names h alone. It counts what it served.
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

// paddedWithFiles is answer with a files list of 300 entries, as GitHub lists at most on a
// comparison's page 1, whose patches bring the whole body to size bytes. It runs in a fake's
// handler, so a miss fails the test with t.Error.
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

// mustMarshal is v as JSON. It runs in a fake's handler too, so a failure is a t.Error.
func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Errorf("encode %T: %v", v, err)
	}
	return body
}

// noPageWaits is a page clock whose waits between a page's tries end at once, for a row that asks
// a page GitHub fails at every try.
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
	token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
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

// TestAnIntakeWhoseHistoryReadPassesItsDeadlineWritesTheRowIncomplete (A15): an intake's head
// write whose history read GitHub holds past the read's own deadline (intakeTuning.historyTimeout,
// on the intake's clock) writes the head row anyway, within the handler's message timeout, which
// has not passed: incomplete, crediting nobody, and unread, so the reconcile reads the history
// whole. The envelope is not handed back: the write is no failure of the head's.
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
