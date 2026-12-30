package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type historyCommit struct {
	sha, message string
}

type servedHistory struct {
	repo                string
	number              int
	merged              bool
	base                string
	history             []historyCommit
	commits             *int
	list                []historyCommit
	compared            []historyCommit
	total               *int
	status              string
	pageSize            int
	pageBytes           []int
	title, body, branch string
	mu                  sync.Mutex
	updated             string
	fail                func(w http.ResponseWriter, r *http.Request, what string, page int) bool
}

type historyCalls struct {
	pull, first, list, compare, commitPulls atomic.Int32
}

func (c *historyCalls) total() int {
	return int(c.pull.Load() + c.first.Load() + c.list.Load() + c.compare.Load() + c.commitPulls.Load())
}

func (c *historyCalls) String() string {
	return fmt.Sprintf("pull %d, first commit %d, list %d, comparison %d, commit pulls %d",
		c.pull.Load(), c.first.Load(), c.list.Load(), c.compare.Load(), c.commitPulls.Load())
}

type historyCallCounts struct {
	pull, first, list, compare, commitPulls int32
}

func (c *historyCalls) counts() historyCallCounts {
	return historyCallCounts{c.pull.Load(), c.first.Load(), c.list.Load(), c.compare.Load(), c.commitPulls.Load()}
}

func historyOfLength(number, n int, message func(i int) string) []historyCommit {
	commits := make([]historyCommit, n)
	for i := range commits {
		commits[i] = historyCommit{sha: fmt.Sprintf("%08x%032x", number, i+1), message: message(i)}
	}
	return commits
}

func messagesOfCommits(commits []historyCommit) []string {
	messages := make([]string, len(commits))
	for i, commit := range commits {
		messages[i] = commit.message
	}
	return messages
}

func (h *servedHistory) headSHA() string {
	return h.history[len(h.history)-1].sha
}

func (h *servedHistory) count() int {
	if h.commits != nil {
		return *h.commits
	}
	return len(h.history)
}

func (h *servedHistory) listed() []historyCommit {
	if h.list != nil {
		return h.list
	}
	return h.history[max(0, len(h.history)-pullRequestCommitListCap):]
}

func (h *servedHistory) comparison() []historyCommit {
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

func (h *servedHistory) setUpdated(at string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.updated = at
}

func (h *servedHistory) updatedAt() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cmp.Or(h.updated, "2026-11-28T12:57:00Z")
}

func (h *servedHistory) retitle(title string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.title = title
}

func (h *servedHistory) titleNow() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.title
}

func (h *servedHistory) pullJSON(listForm bool) map[string]any {
	state := "open"
	if h.merged {
		state = "closed"
	}
	repoJSON := map[string]any{"id": testRepositoryID(h.repo), "full_name": h.repo}
	answer := map[string]any{
		"id": testPullRequestID(h.repo, h.number), "number": h.number, "title": h.titleNow(), "body": h.body, "html_url": h.url(),
		"user": map[string]any{"login": "octocat"}, "labels": []any{}, "state": state, "merged": h.merged,
		"created_at": "2026-11-27T12:57:00Z", "updated_at": h.updatedAt(), "additions": 1, "deletions": 1,
		"head": map[string]any{"ref": cmp.Or(h.branch, "topic"), "sha": h.headSHA(), "repo": repoJSON},
		"base": map[string]any{"ref": "main", "sha": h.base, "repo": repoJSON},
	}
	if h.merged {
		answer["merged_at"], answer["merge_commit_sha"] = "2026-11-28T12:57:00Z", fmt.Sprintf("%040x", h.number)
	}
	if !listForm {
		answer["commits"] = h.count()
	}
	return answer
}

func (h *servedHistory) envelope(t *testing.T, action string) map[string]string {
	t.Helper()
	return envelopePayload(t, map[string]any{
		"action": action, "repository": map[string]any{"full_name": h.repo}, "pull_request": h.pullJSON(false),
	})
}

func commitsJSON(commits []historyCommit) []any {
	answer := make([]any, len(commits))
	for i, commit := range commits {
		answer[i] = map[string]any{"sha": commit.sha, "commit": map[string]any{
			"message": commit.message, "author": map[string]any{"date": "2026-11-27T12:57:00Z"},
		}}
	}
	return answer
}

func requestedPage(r *http.Request) int {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		return 1
	}
	return page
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
			calls.first.Add(1)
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
		page := requestedPage(r)
		from := min((page-1)*100, len(listed))
		to := min(from+100, len(listed))
		if to < len(listed) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		mustEncode(t, w, commitsJSON(listed[from:to]))
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/compare/{basehead}", h.repo), func(w http.ResponseWriter, r *http.Request) {
		if want := h.base + "..." + h.headSHA(); r.PathValue("basehead") != want {
			refuseRequest(t, w, "the comparison asked %s, want %s", r.PathValue("basehead"), want)
			return
		}
		calls.compare.Add(1)
		if failed(w, r, "compare") {
			return
		}
		asked, err := strconv.Atoi(r.URL.Query().Get("per_page"))
		if err != nil {
			refuseRequest(t, w, "the comparison asked per_page=%q", r.URL.Query().Get("per_page"))
			return
		}
		compared, size, page := h.comparison(), min(asked, cmp.Or(h.pageSize, 250)), requestedPage(r)
		from := min((page-1)*size, len(compared))
		to := min(from+size, len(compared))
		answer := map[string]any{"status": cmp.Or(h.status, "ahead"), "total_commits": h.compareTotal(), "commits": commitsJSON(compared[from:to])}
		body := mustMarshal(t, answer)
		if page <= len(h.pageBytes) && h.pageBytes[page-1] > len(body) {
			body = paddedWithFiles(t, answer, h.pageBytes[page-1])
		}
		_, _ = w.Write(body)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/commits/{sha}/pulls", h.repo), func(w http.ResponseWriter, _ *http.Request) {
		calls.commitPulls.Add(1)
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

func failing(what string, page, status int) func(http.ResponseWriter, *http.Request, string, int) bool {
	return func(w http.ResponseWriter, _ *http.Request, asked string, at int) bool {
		if asked != what || at != page {
			return false
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		return true
	}
}

func holding(what string, page int) func(http.ResponseWriter, *http.Request, string, int) bool {
	return func(_ http.ResponseWriter, r *http.Request, asked string, at int) bool {
		if asked != what || at != page {
			return false
		}
		<-r.Context().Done()
		return true
	}
}

const wholeHistoryBase = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func pullRequest300(number int, older, newer string) *servedHistory {
	return &servedHistory{repo: gadgetsRepo, number: number, merged: true, base: wholeHistoryBase, title: "feat: a long history",
		history: historyOfLength(number, 300, func(i int) string {
			switch {
			case i == 19 && older != "":
				return "Do the older step\n\nDispatch: " + older + "\nOmp-Session: ses-older-step"
			case i == 279 && newer != "":
				return "Do a newer step\n\nDispatch: " + newer
			}
			return fmt.Sprintf("step %d", i+1)
		})}
}

type wholeHistoryRig struct {
	pool      *store.Pool
	ctx       context.Context
	settings  DeliverySettings
	issues    firstSourceIssues
	unrelated string
	h         *servedHistory
	fake      *fakeGitHub
	calls     *historyCalls
	client    *githubapp.Client
	intake    *Intake
	answers   map[string][]byte
}

func newWholeHistoryRig(t *testing.T, number int, newer bool) *wholeHistoryRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	r := &wholeHistoryRig{pool: pool, ctx: ctx, settings: seedDeliverySettings(t, ctx, pool), issues: seedFirstSourceIssues(t, ctx, pool)}
	r.unrelated = seedGadgetsIssue(t, ctx, pool, 49)
	read := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: number + 1, HeadSHA: fmt.Sprintf("%040x", number+1), HeadRef: "other-work", BaseRef: "main", State: "open",
		IssueKey: &r.unrelated, AttributionSource: string(sourceTitleBody), AttributionComplete: true, Title: r.unrelated + ": other work",
		URL: firstSourceURL(number + 1), EventAt: &read, CheckedAt: &read, readInputs: &standsForNoInputs,
	}); err != nil {
		t.Fatalf("store the unrelated issue's head: %v", err)
	}
	newerKey := ""
	if newer {
		newerKey = r.issues.bystander
	}
	r.h = pullRequest300(number, r.issues.own, newerKey)
	r.fake = newFakeGitHub(t)
	noRuns(t, r.fake)
	r.calls = serveHistory(t, r.fake, r.h)
	r.client = r.fake.newTestClient()
	r.intake = newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), r.client, events.NewBroker(), nil, NewAttributor())
	r.answers = r.resultsAnswers(t)
	return r
}

func (r *wholeHistoryRig) resultsAnswers(t *testing.T) map[string][]byte {
	t.Helper()
	answers := map[string][]byte{}
	for _, issue := range []string{r.issues.own, r.issues.bystander, r.unrelated} {
		heads, err := NewAttributor().HeadsAttributedTo(r.ctx, r.pool, issue, HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatalf("read the heads %s's results stand at: %v", issue, err)
		}
		answers[issue] = mustMarshal(t, heads)
	}
	return answers
}

func headsHold(t *testing.T, answer []byte, number int) bool {
	t.Helper()
	var heads []AttributedHead
	if err := json.Unmarshal(answer, &heads); err != nil {
		t.Fatalf("decode a results answer: %v", err)
	}
	return slices.ContainsFunc(heads, func(head AttributedHead) bool { return head.Repo == gadgetsRepo && head.Number == number })
}

func (r *wholeHistoryRig) wantResultsAnswers(t *testing.T, step string) {
	t.Helper()
	answers := r.resultsAnswers(t)
	if !headsHold(t, answers[r.issues.own], r.h.number) {
		t.Errorf("%s: %s's results answer holds no head of #%d, want it: its whole history names %s", step, r.issues.own, r.h.number, r.issues.own)
	}
	if headsHold(t, answers[r.issues.bystander], r.h.number) {
		t.Errorf("%s: %s's results answer holds #%d's head, want none: only GitHub's 250-commit list names %s first", step, r.issues.bystander, r.h.number, r.issues.bystander)
	}
	if got, want := string(answers[r.unrelated]), string(r.answers[r.unrelated]); got != want {
		t.Errorf("%s: the unrelated %s's results answer is %s, want the bytes it answered before: %s", step, r.unrelated, got, want)
	}
}

type storedHistoryKeys struct {
	head, base     *string
	keys, trailers []string
	version        *int
}

func historyKeysOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) storedHistoryKeys {
	t.Helper()
	var keys storedHistoryKeys
	if err := pool.QueryRow(ctx, `select commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version
		from pull_request_heads where repo = $1 and number = $2`, repo, number).
		Scan(&keys.head, &keys.base, &keys.keys, &keys.trailers, &keys.version); err != nil {
		t.Fatalf("read the commit keys stored for %s#%d: %v", repo, number, err)
	}
	return keys
}

func (k storedHistoryKeys) filedAt(head string, trailers []string) bool {
	return k.head != nil && *k.head == head && k.base != nil && *k.base == "main" && k.version != nil &&
		*k.version == wholeHistoryKeysVersion && slices.Equal(k.trailers, trailers)
}

func (k storedHistoryKeys) String() string {
	deref := func(s *string) string {
		if s == nil {
			return "<none>"
		}
		return *s
	}
	version := "<none>"
	if k.version != nil {
		version = strconv.Itoa(*k.version)
	}
	return fmt.Sprintf("head %s, base %s, trailers %v, version %s", deref(k.head), deref(k.base), k.trailers, version)
}

type storedHeadRead struct {
	issue    string
	complete bool
	read     bool
	digest   *string
}

func headReadOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) storedHeadRead {
	t.Helper()
	var head storedHeadRead
	var issue *string
	if err := pool.QueryRow(ctx, `select issue_key, attribution_complete, checked_at is not null, read_inputs_digest
		from pull_request_heads where repo = $1 and number = $2`, repo, number).Scan(&issue, &head.complete, &head.read, &head.digest); err != nil {
		t.Fatalf("read the head row of %s#%d: %v", repo, number, err)
	}
	head.issue = creditedTo(issue)
	return head
}

type storedDeliveryRead struct {
	issue    string
	trailers []string
	sessions []string
	stale    bool
}

func deliveryReadOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int) storedDeliveryRead {
	t.Helper()
	var row storedDeliveryRead
	var issue *string
	if err := pool.QueryRow(ctx, `select issue_key, coalesce(attribution_commit_trailer_keys, '{}'), sessions, attribution_inputs_stale
		from delivery_pull_requests where repo = $1 and number = $2`, repo, number).Scan(&issue, &row.trailers, &row.sessions, &row.stale); err != nil {
		t.Fatalf("read the delivery row of %s#%d: %v", repo, number, err)
	}
	row.issue = creditedTo(issue)
	return row
}

func (r *wholeHistoryRig) mainCredit(t *testing.T, envelope bool) {
	t.Helper()
	payload := r.payload(t)
	facts := heldFacts(gadgetsRepo, gadgetsRepo, payload)
	facts.CommitMessages = messagesOfCommits(r.h.listed())
	attributed, err := NewAttributor().headAttribution(r.ctx, silentLog, r.pool, facts, gadgetsRepo)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	head := headRow(gadgetsRepo, "", payload, attributed, &now)
	head.FromEvent = envelope
	digest := &attributed.inputsDigest
	if envelope {
		digest = &standsForNoInputs
		head.BaseSHA = ""
	}
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if applied, _, err := upsertHeadRow(r.ctx, tx, head); err != nil || !applied.found {
		t.Fatalf("seed main's accepted head write: applied %+v, %v", applied, err)
	}
	if !envelope {
		keys := readCommitKeys(payloadCommitHead(payload), facts.CommitMessages)
		if _, err := tx.Exec(r.ctx, storeCommitKeys, gadgetsRepo, r.h.number, keys.head, keys.base, keys.keys, keys.trailerKeys, attributiontext.Version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(r.ctx, storeReadInputs, gadgetsRepo, r.h.number, digest); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	if got := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !got.complete || !got.read || got.digest == nil || *got.digest != *digest {
		t.Fatalf("main's write left %+v, want its complete stamped credit and digest %q", got, *digest)
	}
	keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
	if envelope && keys.head != nil || !envelope && (keys.version == nil || *keys.version != attributiontext.Version) {
		t.Fatalf("main's envelope %t left keys %v, want its original key-write shape", envelope, keys)
	}
}

func (r *wholeHistoryRig) closed(t *testing.T, delivery string) {
	t.Helper()
	wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, delivery), &r.settings, r.h.envelope(t, "closed"))
	if err != nil || !wrote {
		t.Fatalf("handle #%d's merge: stored a delivery row %t, %v; want true, nil", r.h.number, wrote, err)
	}
}

func (r *wholeHistoryRig) labeled(t *testing.T, delivery, at string) {
	t.Helper()
	r.h.setUpdated(at)
	if _, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, delivery), &r.settings, r.h.envelope(t, "labeled")); err != nil {
		t.Fatalf("handle #%d's label: %v", r.h.number, err)
	}
}

func (r *wholeHistoryRig) wantBothRows(t *testing.T, step, issue string) {
	t.Helper()
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != issue || !head.complete || !head.read {
		t.Errorf("%s: #%d's head row is credited to %q, complete %t, read %t; want %s, complete and read", step, r.h.number, head.issue, head.complete, head.read, issue)
	}
	if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); delivery.issue != issue {
		t.Errorf("%s: #%d's delivery row is credited to %q, want %s", step, r.h.number, delivery.issue, issue)
	}
}

func (r *wholeHistoryRig) wholeTrailers(newer bool) []string {
	if newer {
		return []string{r.issues.own, r.issues.bystander}
	}
	return []string{r.issues.own}
}

// TestAMergedListThatMayBeCutIsReadWhole: the delivery steps' history read (readPullRequestHistory)
// answers a merged pull request's whole history, oldest first. A list of 250 whose count is 250 is
// whole by itself; past that it reads GitHub's comparison of the base and the head, and answers it
// only where it ends at the head and adds up to the count. A list under 250 that ends at another
// head, a pull request that names no count, a comparison at GitHub's cap of 10,000 or past
// maxHistoryCommits, and one that counts other than the pull request answer no history, the last
// four for good, and the comparison ends after its page 1.
func TestAMergedListThatMayBeCutIsReadWhole(t *testing.T) {
	t.Parallel()
	const number = 8601
	step := func(i int) string { return fmt.Sprintf("step %d", i+1) }
	count := func(n int) *int { return &n }
	incomplete := func(final bool) func(error) bool {
		return func(err error) bool {
			var short *commitListIncompleteError
			return errors.As(err, &short) && short.Number == number && short.Final == final
		}
	}
	for _, row := range []struct {
		name          string
		history       *servedHistory
		noCount       bool
		read          func(error) bool
		messages      int
		forGood       bool
		list, compare int32
	}{
		{name: "a merged pull request of 300 commits", history: pullRequest300(number, "GDGT-48", "GDGT-647"),
			messages: 300, list: 3, compare: 2},
		{name: "a list of 250 the pull request counts", history: &servedHistory{history: historyOfLength(number, 250, step)},
			messages: 250, list: 3},
		{name: "a list of 120 that ends at another head", history: &servedHistory{history: historyOfLength(number, 121, step), list: historyOfLength(number, 120, step)},
			read: incomplete(false), list: 2},
		{name: "a pull request that names no count", history: &servedHistory{history: historyOfLength(number, 300, step)}, noCount: true,
			read: incomplete(true), forGood: true, list: 3},
		{name: "a comparison at GitHub's cap", history: &servedHistory{history: historyOfLength(number, 300, step), commits: count(maxHistoryCommits), total: count(maxHistoryCommits)},
			read: func(err error) bool { return errors.Is(err, errHistoryAtCap) }, forGood: true, list: 3, compare: 1},
		{name: "a comparison past maxHistoryCommits", history: &servedHistory{history: historyOfLength(number, 300, step), commits: count(maxHistoryCommits + 1), total: count(maxHistoryCommits + 1)},
			read: func(err error) bool { return errors.Is(err, errHistoryTooLong) }, forGood: true, list: 3, compare: 1},
		{name: "a comparison that counts other than the merged pull request", history: &servedHistory{history: historyOfLength(number, 300, step), total: count(299)},
			read: incomplete(true), forGood: true, list: 3, compare: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := row.history
			h.repo, h.number, h.merged = "acme/widgets", number, true
			h.base = cmp.Or(h.base, wholeHistoryBase)
			fake := newFakeGitHub(t)
			calls := serveHistory(t, fake, h)
			client := fake.newTestClient()
			var payload pullRequestPayload
			if err := json.Unmarshal(mustMarshal(t, h.pullJSON(false)), &payload); err != nil {
				t.Fatalf("decode the pull request: %v", err)
			}
			pull := historyOf(payload)
			if row.noCount {
				pull.commits = nil
			}
			token := func() (string, error) { return client.RepositoryToken(t.Context(), "acme", "widgets") }
			messages, read, err := readPullRequestHistory(t.Context(), noPageWaits{}, slog.New(slog.DiscardHandler), client, token, "acme", "widgets", number, pull, nil)
			switch {
			case row.read == nil && err != nil:
				t.Fatalf("the read answered %d messages and %v, want %d whole", len(messages), err, row.messages)
			case row.read == nil && !slices.Equal(messages, messagesOfCommits(h.history[len(h.history)-row.messages:])):
				t.Fatalf("the read answered %d messages, want the %d of the whole history, oldest first", len(messages), row.messages)
			case row.read != nil && (!row.read(err) || messages != nil):
				t.Fatalf("the read answered %d messages and %v, not the end the row names", len(messages), err)
			case row.read != nil && historyRefusedForGood(err) != row.forGood:
				t.Fatalf("historyRefusedForGood(%v) = %t, want %t", err, !row.forGood, row.forGood)
			}
			if got := calls.counts(); got.list != row.list || got.compare != row.compare || got.pull != 0 || int(got.list+got.compare) != read {
				t.Errorf("the read made %s and counted %d calls; want list %d, comparison %d, no read of the pull request, and those counted",
					calls, read, row.list, row.compare)
			}
		})
	}
}

type noPageWaits struct{}

func (noPageWaits) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func (noPageWaits) Now() time.Time { return time.Now() }

// TestAnIntakeCreditsBothRowsFromTheWholeHistory: the merge of #N (pullRequest300) through the
// intake credits both its head row and its delivery row from its whole history, own, never from
// GitHub's 250-commit list, which names bystander where commit 280 does (both) and nobody where it
// does not (older only). The head write reads the list's 3 pages, then the pull request for its
// count and base commit and the comparison's 2 pages, and files their keys at the head and main;
// the delivery step reads the pull request as it always does (FetchPullRequest) and takes the head
// write's messages, so the delivery row holds own's trailer first and commit 20's session. An
// envelope whose body the listener cut writes the head row incomplete with no read, so its delivery
// step reads the whole history itself, files the keys and stores the same inputs, but credits
// nothing at intake: the head row stays incomplete and unread, and the delivery row takes its
// nobody. The next reconcile pass completes the head row from those keys, walking no comparison,
// and both rows hold own.
func TestAnIntakeCreditsBothRowsFromTheWholeHistory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		newer    bool
		cutBody  bool
		wantHead string
		calls    historyCallCounts
	}{
		{name: "older only", calls: historyCallCounts{pull: 2, first: 1, list: 3, compare: 2}},
		{name: "both", newer: true, calls: historyCallCounts{pull: 2, first: 1, list: 3, compare: 2}},
		{name: "both, from a cut body", newer: true, cutBody: true, calls: historyCallCounts{pull: 1, first: 1, list: 3, compare: 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8602, row.newer)
			payload := r.h.envelope(t, "closed")
			if row.cutBody {
				payload["body_truncated"] = "true"
				delete(payload, "body_inputs")
			}
			wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, payload)
			if err != nil || !wrote {
				t.Fatalf("handle #%d's merge: stored a delivery row %t, %v; want true, nil", r.h.number, wrote, err)
			}
			head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
			switch {
			case row.cutBody && (head.issue != "" || head.complete || head.read):
				t.Errorf("#%d's head row from a cut body is credited to %q, complete %t, read %t; want nobody, incomplete and unread", r.h.number, head.issue, head.complete, head.read)
			case !row.cutBody && (head.issue != r.issues.own || !head.complete || !head.read):
				t.Errorf("#%d's head row is credited to %q, complete %t, read %t; want %s from its whole history, complete and read", r.h.number, head.issue, head.complete, head.read, r.issues.own)
			}
			if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedAt(r.h.headSHA(), r.wholeTrailers(row.newer)) {
				t.Errorf("#%d's stored commit keys are %v; want the whole history's %v at its head and main, under the whole-read version", r.h.number, keys, r.wholeTrailers(row.newer))
			}
			delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
			if !slices.Equal(delivery.trailers, r.wholeTrailers(row.newer)) || !slices.Contains(delivery.sessions, "ses-older-step") {
				t.Errorf("#%d's delivery row holds the commit trailers %v and the sessions %v; want %v, own first, and commit 20's session", r.h.number, delivery.trailers, delivery.sessions, r.wholeTrailers(row.newer))
			}
			switch {
			case row.cutBody && (delivery.issue != "" || !delivery.stale):
				t.Errorf("#%d's delivery row from a cut body is credited to %q, stale %t; want its head row's nobody, stale against its whole history", r.h.number, delivery.issue, delivery.stale)
			case !row.cutBody && (delivery.issue != r.issues.own || delivery.stale):
				t.Errorf("#%d's delivery row is credited to %q, stale %t; want %s, its head row's, and not stale", r.h.number, delivery.issue, delivery.stale, r.issues.own)
			}
			if got := r.calls.counts(); got != row.calls {
				t.Errorf("the merge made %s; want %+v", r.calls, row.calls)
			}
			if row.cutBody {
				NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).runOnce(r.ctx)
				if got := r.calls.counts(); got.compare != row.calls.compare {
					t.Errorf("the reconcile pass after the merge made calls up to %s; want no further comparison: the delivery step filed the keys", r.calls)
				}
				r.wantBothRows(t, "after a reconcile pass", r.issues.own)
			}
			r.wantResultsAnswers(t, "after the merge")
		})
	}
}

// TestASecondEventAtTheSameHeadAndBaseReadsNoHistory: after #N's merge filed its whole history's
// keys at its head and main, a `labeled` event of the same head and base, under another delivery,
// asks GitHub for no list, no comparison and no read of the pull request: the stored keys decide
// its write, and both rows keep own.
func TestASecondEventAtTheSameHeadAndBaseReadsNoHistory(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8603, true)
	r.closed(t, "merge")
	before := r.calls.counts()
	r.labeled(t, "label", "2026-11-28T13:30:00Z")
	if got := r.calls.counts(); got != before {
		t.Errorf("the label after the merge made calls up to %s, from %+v; want none", r.calls, before)
	}
	r.wantBothRows(t, "after the label", r.issues.own)
	r.wantResultsAnswers(t, "after the label")
}

// TestAReconcilePassKeepsTheWholeHistoryCredit: after #N's merge, a link change leaves its head row
// unread. The reconcile's refresh reads the pull request and GitHub's list, which may be cut, takes
// the keys the merge stored at its head and main, reads no comparison, and writes own again; the
// backfill and the walk change nothing, so both rows keep own.
func TestAReconcilePassKeepsTheWholeHistoryCredit(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8604, true)
	r.closed(t, "merge")
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set checked_at = null where repo = $1 and number = $2`, gadgetsRepo, r.h.number); err != nil {
		t.Fatalf("leave #%d's head row unread: %v", r.h.number, err)
	}
	before := r.calls.counts()
	NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).runOnce(r.ctx)
	got := r.calls.counts()
	if pull, list, compare := got.pull-before.pull, got.list-before.list, got.compare-before.compare; pull != 1 || list != 3 || compare != 0 {
		t.Errorf("the pass read the pull request %d times, %d list pages and %d comparison pages; want 1, 3 and none", pull, list, compare)
	}
	r.wantBothRows(t, "after a reconcile pass", r.issues.own)
	r.wantResultsAnswers(t, "after a reconcile pass")
}

// TestALaterHeadWriteKeepsTheWholeHistoryCredit: after #N's merge, each later write of its head row
// keeps own: a `labeled` event, which reads nothing; a results writer's refresh, whose memo reads
// GitHub's list and the pull request and takes the stored keys rather than read past the list; and
// a read-only results read, which answers own from the same reads.
func TestALaterHeadWriteKeepsTheWholeHistoryCredit(t *testing.T) {
	t.Parallel()
	for _, write := range []string{"a label", "a results writer's refresh", "a read-only results read"} {
		t.Run(write, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8605, true)
			r.closed(t, "merge")
			before := r.calls.counts()
			r.h.setUpdated("2026-11-28T13:30:00Z")
			want := historyCallCounts{pull: 1, list: 3}
			switch write {
			case "a label":
				r.labeled(t, "label", "2026-11-28T13:30:00Z")
				want = historyCallCounts{}
			case "a results writer's refresh":
				if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, events.NewBroker(), &CommitMessageReads{}, gadgetsRepo, r.h.number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", r.h.number, err)
				}
			case "a read-only results read":
				pulls, err := NewAttributor().ReadPullRequestHead(r.ctx, r.pool, r.client, &CommitMessageReads{}, gadgetsRepo, r.h.number, time.Now(), HeadAnswers{})
				if err != nil || len(pulls.Heads) != 1 || creditedTo(pulls.Heads[0].IssueKey) != r.issues.own {
					t.Fatalf("the read-only read of #%d answered %+v, %v; want one head credited to %s", r.h.number, pulls.Heads, err, r.issues.own)
				}
			}
			got := r.calls.counts()
			if delta := (historyCallCounts{pull: got.pull - before.pull, list: got.list - before.list, compare: got.compare - before.compare}); delta != want {
				t.Errorf("%s made %+v; want %+v", write, delta, want)
			}
			r.wantBothRows(t, "after "+write, r.issues.own)
			r.wantResultsAnswers(t, "after "+write)
		})
	}
}

// TestAStrongerSourceReadsNoHistory: #N's branch names own, a source above its commit trailers, so
// neither the intake's head write nor the reconcile's refresh reads its commit list or its
// comparison: unread commits cannot change that choice.
func TestAStrongerSourceReadsNoHistory(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"intake", "refresh"} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8606, true)
			r.h.branch = r.issues.own + "-the-work"
			switch writer {
			case "intake":
				if _, err := r.intake.handlePullRequestEnvelope(r.ctx, nil, r.h.envelope(t, "closed")); err != nil {
					t.Fatalf("handle #%d's merge: %v", r.h.number, err)
				}
			case "refresh":
				if err := NewAttributor().RefreshPullRequestHead(r.ctx, r.pool, r.client, nil, nil, gadgetsRepo, r.h.number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", r.h.number, err)
				}
			}
			if got := r.calls.counts(); got.list != 0 || got.compare != 0 {
				t.Errorf("the %s made %s; want no list and no comparison", writer, r.calls)
			}
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own {
				t.Errorf("#%d is credited to %q, want %s from its branch", r.h.number, head.issue, r.issues.own)
			}
		})
	}
}

// TestMainsCutListKeysAndKeptReadDecideNoMergedHead: #N stands as the release before this one left
// a merged pull request its refresh read: complete and read, credited to bystander from GitHub's
// 250-commit list, with that list's keys at its head and main under the parser's version and a
// real digest of its other inputs, and a delivery row of the same list. Neither decides a merged
// head: a `labeled` event reads the whole history once and credits own, the backfill then takes
// the keys that read filed, and a later head write keeps own.
func TestMainsCutListKeysAndKeptReadDecideNoMergedHead(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8607, true)
	var payload pullRequestPayload
	if err := json.Unmarshal(mustMarshal(t, r.h.pullJSON(false)), &payload); err != nil {
		t.Fatalf("decode the pull request: %v", err)
	}
	listed := messagesOfCommits(r.h.listed())
	facts := payloadFacts(gadgetsRepo, payload)
	digest := readInputsDigest(attributionInputsFrom(facts))
	read := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: r.h.number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "merged",
		IssueKey: &r.issues.bystander, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
		Title: r.h.title, URL: r.h.url(), EventAt: payload.UpdatedAt, CheckedAt: &read, MergedAt: payload.MergedAt,
		MergeCommitSHA:   *payload.MergeCommitSHA,
		PullRepositoryID: payload.Base.Repo.ID, PullRequestID: payload.ID,
		commitKeys: &headCommitKeys{head: r.h.headSHA(), base: "main", commitKeys: commitKeys{keys: attributiontext.Keys(listed...), trailerKeys: commitTrailerKeys(listed)}},
		readInputs: &digest,
	}); err != nil {
		t.Fatalf("store #%d as the release before read it: %v", r.h.number, err)
	}
	if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set commit_keys_version = $3 where repo = $1 and number = $2`,
		gadgetsRepo, r.h.number, attributiontext.Version); err != nil {
		t.Fatalf("file #%d's keys under the parser's version: %v", r.h.number, err)
	}
	listedFacts := facts
	listedFacts.CommitMessages = listed
	inputs := attributionInputsFrom(listedFacts)
	headRepo := gadgetsRepo
	inputs.HeadRepo = &headRepo
	merged := firstSourceMerged
	if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
		Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, IssueKey: &r.issues.bystander, Sessions: sessionTrailers(listed), Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store #%d's delivery row from the list: %v", r.h.number, err)
	}

	r.labeled(t, "label", "2026-11-28T13:30:00Z")
	if got := r.calls.counts(); got != (historyCallCounts{pull: 1, list: 3, compare: 2}) {
		t.Errorf("the label made %s; want the list's 3 pages, the pull request and the comparison's 2", r.calls)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own || !head.complete {
		t.Errorf("after the label #%d's head row is credited to %q, complete %t; want %s from its whole history", r.h.number, head.issue, head.complete, r.issues.own)
	}

	reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	before := r.calls.counts()
	if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
		t.Fatalf("read the attribution inputs: %v", err)
	}
	if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	if got := r.calls.counts(); got.compare != before.compare || got.list != before.list {
		t.Errorf("the backfill made calls up to %s, from %+v; want no list and no comparison: the keys the label filed decide", r.calls, before)
	}
	r.wantBothRows(t, "after the backfill", r.issues.own)

	r.labeled(t, "label again", "2026-11-28T14:00:00Z")
	r.wantBothRows(t, "after a later head write", r.issues.own)
	r.wantResultsAnswers(t, "after a later head write")
}

// TestAHistoryThatCannotBeReadWholeCreditsNothing: #N's whole history cannot be read: a comparison
// page GitHub answers 502 at each try, a comparison at GitHub's cap of 10,000, one past
// maxHistoryCommits, and, for the intake and the refresh, a comparison page GitHub holds past the
// history read's deadline: the intake's share of the message's deadline (boundCommitRead), and
// for the refresh, which holds no share, each request's own bound (githubapp.WithRequestTimeout),
// while the write's transaction keeps its time. On each path nothing is credited from the
// partial list and no keys are filed. The intake and the refresh each leave a head row that held
// own complete and read incomplete and still crediting own: unread for a cause that may pass, so
// a later pass reads it, and stamped for good otherwise; the intake stores no delivery row and is
// owed for a cause that may pass, and otherwise stores the row without its commits, and its error
// and the refresh's noted failure carry the deadline. The backfill keeps the row's inputs, listed
// again for a cause that may pass and backed off otherwise; partial completion leaves the row
// partial for a cause that may pass and completes it otherwise; each asks comparison page 1 once
// and, for the 502, page 2 at each of its three tries.
func TestAHistoryThatCannotBeReadWholeCreditsNothing(t *testing.T) {
	t.Parallel()
	commits := func(n int) *int { return &n }
	causes := []struct {
		name      string
		set       func(h *servedHistory)
		transient bool
		deadline  bool
		compare   int32
	}{
		{name: "a comparison page that fails", set: func(h *servedHistory) { h.fail = failing("compare", 2, http.StatusBadGateway) }, transient: true, compare: 4},
		{name: "a comparison at GitHub's cap", set: func(h *servedHistory) { h.commits, h.total = commits(maxHistoryCommits), commits(maxHistoryCommits) }, compare: 1},
		{name: "a comparison past maxHistoryCommits", set: func(h *servedHistory) {
			h.commits, h.total = commits(maxHistoryCommits+1), commits(maxHistoryCommits+1)
		}, compare: 1},
		{name: "a comparison page past the deadline", set: func(h *servedHistory) { h.fail = holding("compare", 2) }, transient: true, deadline: true},
	}
	for _, path := range []string{"intake", "backfill", "partial completion", "refresh"} {
		for _, cause := range causes {
			if cause.deadline && (path == "backfill" || path == "partial completion") {
				continue
			}
			t.Run(path+", "+cause.name, func(t *testing.T) {
				t.Parallel()
				r := newWholeHistoryRig(t, 8608, true)
				cause.set(r.h)
				number := r.h.number
				merged := firstSourceMerged
				wantHead := func(step string) {
					t.Helper()
					if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, number); head.issue != r.issues.own || head.complete || head.read == cause.transient {
						t.Errorf("%s: #%d's head row is credited to %q, complete %t, read %t; want %s as it held, incomplete and read %t",
							step, number, head.issue, head.complete, head.read, r.issues.own, !cause.transient)
					}
				}
				switch path {
				case "intake":
					seen := merged.Add(-time.Hour)
					if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
						Repo: gadgetsRepo, Number: number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "open",
						IssueKey: &r.issues.own, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
						Title: r.h.title, URL: r.h.url(), EventAt: &seen, CheckedAt: &seen, readInputs: &standsForNoInputs,
					}); err != nil {
						t.Fatalf("store #%d's open head row: %v", number, err)
					}
					ctx := withDeliveryID(r.ctx, "merge")
					if cause.deadline {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, headWriteReserve+2*time.Second)
						defer cancel()
					}
					wrote, err := r.intake.handlePullRequestEnvelope(ctx, &r.settings, r.h.envelope(t, "closed"))
					switch {
					case wrote == cause.transient || (err != nil) != cause.transient:
						t.Errorf("the merge stored a delivery row %t and answered %v; want one stored %t, and an error otherwise", wrote, err, !cause.transient)
					case errors.Is(err, errTimelineNotStored) != cause.transient:
						t.Errorf("the merge answered %v, owed %t; want owed %t", err, errors.Is(err, errTimelineNotStored), cause.transient)
					case cause.deadline && !errors.Is(err, context.DeadlineExceeded):
						t.Errorf("the merge answered %v; want the history read's deadline", err)
					}
					wantHead("after the merge")
					if cause.transient {
						if n := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, number); n != 0 {
							t.Errorf("#%d has %d delivery rows, want none", number, n)
						}
					} else {
						r.wantRefusedRow(t, "after the merge", r.issues.own)
					}
				case "backfill":
					seedHistoryHead(t, r, false)
					title := "feat: a long history"
					inputs := attributionInputsFrom(attributionFacts{Repo: gadgetsRepo, URL: r.h.url(), Title: title, HeadRef: "topic"})
					headRepo := gadgetsRepo
					inputs.HeadRepo = &headRepo
					if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
						Repo: gadgetsRepo, Number: number, Title: title, URL: r.h.url(), Author: "octocat",
						CreatedAt: &merged, MergedAt: &merged, Sessions: []string{"ses-stored"}, Attribution: &inputs,
					}); err != nil {
						t.Fatalf("store #%d's delivery row: %v", number, err)
					}
					if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, number); err != nil {
						t.Fatalf("forget #%d's inputs: %v", number, err)
					}
					if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcileAttributionInputs(r.ctx); err != nil {
						t.Fatalf("read the attribution inputs: %v", err)
					}
					if got := r.calls.counts(); got != (historyCallCounts{pull: 1, list: 3, compare: cause.compare}) {
						t.Errorf("the backfill made %s; want the pull request, the list's 3 pages and %d comparison pages", r.calls, cause.compare)
					}
					delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, number)
					if delivery.issue != "" || len(delivery.trailers) != 0 || !slices.Equal(delivery.sessions, []string{"ses-stored"}) || !delivery.stale {
						t.Errorf("#%d's delivery row is credited to %q with trailers %v, sessions %v, stale %t; want nobody, its stored inputs and stale",
							number, delivery.issue, delivery.trailers, delivery.sessions, delivery.stale)
					}
					unread, err := ListUnreadAttributionPullRequests(r.ctx, r.pool, attributionBackfillRows)
					if err != nil {
						t.Fatalf("list the unread rows: %v", err)
					}
					if listed := slices.ContainsFunc(unread, func(pr DeliveryPullRequest) bool { return pr.Number == number }); listed != cause.transient {
						t.Errorf("the next pass lists #%d: %t, want %t", number, listed, cause.transient)
					}
				case "partial completion":
					seedHistoryHead(t, r, false)
					if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
						Repo: gadgetsRepo, Number: number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
						CreatedAt: &merged, MergedAt: &merged, Partial: true,
					}); err != nil {
						t.Fatalf("store #%d as a partial row: %v", number, err)
					}
					if err := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor()).reconcilePartialPullRequests(r.ctx); err != nil {
						t.Fatalf("complete the partial rows: %v", err)
					}
					if got := r.calls.counts(); got != (historyCallCounts{pull: 1, first: 1, list: 3, compare: cause.compare}) {
						t.Errorf("partial completion made %s; want the pull request and its first commit, the list's 3 pages and %d comparison pages", r.calls, cause.compare)
					}
					var partial, unfetchable bool
					var issue *string
					if err := r.pool.QueryRow(r.ctx, `select partial, unfetchable_at is not null, issue_key from delivery_pull_requests where repo = $1 and number = $2`,
						gadgetsRepo, number).Scan(&partial, &unfetchable, &issue); err != nil {
						t.Fatalf("read #%d's delivery row: %v", number, err)
					}
					if partial != cause.transient || unfetchable || issue != nil {
						t.Errorf("#%d's delivery row is partial %t, unfetchable %t, credited to %q; want partial %t, not unfetchable, nobody",
							number, partial, unfetchable, creditedTo(issue), cause.transient)
					}
				case "refresh":
					seedHistoryHead(t, r, false)
					if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'commit_message' where repo = $1 and number = $2`,
						gadgetsRepo, number, r.issues.own); err != nil {
						t.Fatalf("credit #%d's head row to own: %v", number, err)
					}
					ctx, cancel := context.WithTimeout(withWholeReads(r.ctx), 30*time.Second)
					defer cancel()
					client := r.fake.newTestClient(githubapp.WithRequestTimeout(2 * time.Second))
					if err := NewAttributor().WithPageWaits(noPageWaits{}).RefreshPullRequestHead(ctx, r.pool, client, events.NewBroker(), nil, gadgetsRepo, number, time.Now()); err != nil {
						t.Fatalf("refresh #%d: %v", number, err)
					}
					wantHead("after the refresh")
					if failed := wholeReadOf(ctx, gadgetsRepo, number).failure(); cause.deadline && !errors.Is(failed, context.DeadlineExceeded) {
						t.Errorf("the refresh noted the failed history read %v; want the request's deadline", failed)
					}
				}
				if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, number); keys.head != nil || keys.trailers != nil {
					t.Errorf("#%d holds the commit keys %v after a history no read showed whole; want none", number, keys)
				}
				if credited := count(t, r.ctx, r.pool, `select count(*) from pull_request_heads where repo = $1 and number = $2 and issue_key = $3`, gadgetsRepo, number, r.issues.bystander) +
					count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where repo = $1 and number = $2 and issue_key = $3`, gadgetsRepo, number, r.issues.bystander); credited != 0 {
					t.Errorf("%d rows of #%d are credited to %s, which only the partial list names; want none", credited, number, r.issues.bystander)
				}
			})
		}
	}
}

func seedHistoryHead(t *testing.T, r *wholeHistoryRig, unread bool) {
	t.Helper()
	var checked *time.Time
	if !unread {
		read := time.Now().Add(-time.Hour)
		checked = &read
	}
	at := firstSourceMerged
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: r.h.number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "merged",
		AttributionSource: string(sourceNone), AttributionComplete: !unread, Title: r.h.title, URL: r.h.url(),
		EventAt: &at, CheckedAt: checked, MergedAt: &at, MergeCommitSHA: fmt.Sprintf("%040x", r.h.number),
		PullRepositoryID: testRepositoryID(gadgetsRepo), PullRequestID: testPullRequestID(gadgetsRepo, r.h.number),
	}); err != nil {
		t.Fatalf("store #%d's head row: %v", r.h.number, err)
	}
}

func historyLinesOf(t *testing.T, logged string) []string {
	t.Helper()
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(logged), "\n") {
		var record map[string]any
		if line == "" || json.Unmarshal([]byte(line), &record) != nil || record["msg"] != historyReadMessage {
			continue
		}
		lines = append(lines, fmt.Sprintf("%v#%v list_pages %v history_calls %v whole %v", record["repo"], record["number"], record["list_pages"], record["history_calls"], record["whole"]))
	}
	return lines
}

// TestADeliveryHistoryReadWritesItsCalls: each delivery read of #N's history writes one Info line
// of it, whatever its answer, with the pages of its list, the pages it read past the list and
// whether the history is whole: the intake's head write and the backfill, ending whole, at a page
// GitHub answers 502 at each of its three tries, and at GitHub's cap. Each request past the list,
// each try of a page among them, counts under HistoryCaller: the head write's read of the pull
// request and every comparison page; the backfill's read of the pull request is its own, under its
// caller's kind.
func TestADeliveryHistoryReadWritesItsCalls(t *testing.T) {
	t.Parallel()
	count := func(n int) *int { return &n }
	for _, row := range []struct {
		name                       string
		set                        func(h *servedHistory)
		intake, backfill           string
		intakeCalls, backfillCalls int
	}{
		{name: "whole", set: func(*servedHistory) {},
			intake: "acme/gadgets#8609 list_pages 3 history_calls 3 whole true", intakeCalls: 3,
			backfill: "acme/gadgets#8609 list_pages 3 history_calls 2 whole true", backfillCalls: 2},
		{name: "a comparison page that fails", set: func(h *servedHistory) { h.fail = failing("compare", 2, http.StatusBadGateway) },
			intake: "acme/gadgets#8609 list_pages 3 history_calls 3 whole false", intakeCalls: 5,
			backfill: "acme/gadgets#8609 list_pages 3 history_calls 2 whole false", backfillCalls: 4},
		{name: "a comparison at GitHub's cap", set: func(h *servedHistory) { h.commits, h.total = count(maxHistoryCommits), count(maxHistoryCommits) },
			intake: "acme/gadgets#8609 list_pages 3 history_calls 2 whole false", intakeCalls: 2,
			backfill: "acme/gadgets#8609 list_pages 3 history_calls 1 whole false", backfillCalls: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, reader := range []string{"intake", "backfill"} {
				t.Run(reader, func(t *testing.T) {
					t.Parallel()
					r := newWholeHistoryRig(t, 8609, true)
					row.set(r.h)
					var mu sync.Mutex
					history := 0
					counter := githubrate.NewCounter()
					counter.SetRecorder(func(call githubrate.Call) {
						if call.Caller == HistoryCaller {
							mu.Lock()
							history++
							mu.Unlock()
						}
					})
					client := r.fake.newTestClient(githubapp.WithRateCounter(counter))
					var logged logtest.Buffer
					logger := slog.New(slog.NewJSONHandler(&logged, nil))
					want, calls := row.intake, row.intakeCalls
					switch reader {
					case "intake":
						tuning := tuningFor(t)
						tuning.log = logger
						intake := newIntake(tuning, nil, r.pool, deliveryTestLeases(t, r.pool), client, events.NewBroker(), nil, NewAttributor())
						_, _ = intake.handlePullRequestEnvelope(githubrate.WithCaller(r.ctx, IntakeCaller), nil, r.h.envelope(t, "closed"))
					case "backfill":
						want, calls = row.backfill, row.backfillCalls
						merged := firstSourceMerged
						if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
							Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat", CreatedAt: &merged, MergedAt: &merged,
						}); err != nil {
							t.Fatalf("store #%d's delivery row: %v", r.h.number, err)
						}
						reconcile := NewReconcile(r.pool, client, events.NewBroker(), NewAttributor())
						reconcile.log = logger
						if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
							t.Fatalf("read the attribution inputs: %v", err)
						}
					}
					if got := historyLinesOf(t, logged.String()); !slices.Equal(got, []string{want}) {
						t.Errorf("the %s wrote the history lines %q, want %q", reader, got, want)
					}
					mu.Lock()
					defer mu.Unlock()
					if history != calls {
						t.Errorf("the %s's calls counted %d under %s, want %d: the calls past the list", reader, history, HistoryCaller, calls)
					}
				})
			}
		})
	}
}

// TestAResultsMemoReadOfACutListReadsNoHistory: a results read of #N's commit (ReadCommitPulls with
// its request's memo), and the read-through a recorded result makes (ReadThroughCommitPulls, which
// holds none), ask GitHub for the pulls of the commit and GitHub's list alone, never the comparison
// or a read of the pull request. With the keys a whole read filed at #N's head and main the head is
// credited to own; without them it is credited from the list, to bystander, and the read-through's
// write files no keys and the digest of no inputs, so no later event keeps that credit.
func TestAResultsMemoReadOfACutListReadsNoHistory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reader string
		keys   bool
	}{
		{name: "a results read with the stored keys", reader: "results", keys: true},
		{name: "a results read with no stored keys", reader: "results"},
		{name: "the read-through of a recorded result with no stored keys", reader: "read-through"},
		{name: "the read-through of a recorded result with the stored keys", reader: "read-through", keys: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8610, true)
			want := r.issues.bystander
			if row.keys {
				seedHistoryHead(t, r, false)
				keys := readCommitKeys(payloadCommitHead(r.payload(t)), messagesOfCommits(r.h.history))
				if _, err := r.pool.Exec(r.ctx, storeCommitKeys, gadgetsRepo, r.h.number, keys.head, keys.base, keys.keys, keys.trailerKeys, wholeHistoryKeysVersion); err != nil {
					t.Fatalf("file #%d's whole history's keys: %v", r.h.number, err)
				}
				want = r.issues.own
			}
			var head PullRequestHead
			switch row.reader {
			case "results":
				pulls, err := NewAttributor().ReadCommitPulls(r.ctx, r.pool, r.client, &CommitMessageReads{}, gadgetsRepo, r.h.headSHA(), time.Now())
				if err != nil || len(pulls.Heads) != 1 {
					t.Fatalf("the results read of #%d's head answered %+v, %v; want one head", r.h.number, pulls.Heads, err)
				}
				head = pulls.Heads[0]
				if !row.keys && (head.commitKeys != nil || head.readInputs == nil || *head.readInputs != "") {
					t.Errorf("the results read answers #%d with keys %v and digest %v; want no keys and the digest of no inputs", r.h.number, head.commitKeys, head.readInputs)
				}
			case "read-through":
				if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, events.NewBroker(), gadgetsRepo, r.h.headSHA(), time.Now()); err != nil {
					t.Fatalf("read #%d through its head: %v", r.h.number, err)
				}
				stored := readHead(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
				head = stored.PullRequestHead
				if !row.keys {
					if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); keys.head != nil {
						t.Errorf("the read-through filed #%d's keys %v from a list that may be cut; want none", r.h.number, keys)
					}
					if read := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); read.digest == nil || *read.digest != "" {
						t.Errorf("the read-through stored #%d's digest %v; want the digest of no inputs", r.h.number, read.digest)
					}
				}
			}
			if creditedTo(head.IssueKey) != want {
				t.Errorf("the %s credits #%d to %q, want %s", row.reader, r.h.number, creditedTo(head.IssueKey), want)
			}
			if got := r.calls.counts(); got != (historyCallCounts{list: 3, commitPulls: 1}) {
				t.Errorf("the %s made %s; want the commit's pulls and the list's 3 pages alone", row.reader, r.calls)
			}
		})
	}
}

func TestNoPairingButTheThreeNamedWalksAHistoryTwiceInAPass(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"whole", "a page that fails, then answers", "refused for good"} {
		for _, head := range []string{"unread", "complete"} {
			for _, delivery := range []string{"read", "stale", "never read", "never read, two spellings", "partial", "partial, two spellings", "owed", "stale and owed"} {
				walks := 1
				switch {
				case head == "complete" && delivery == "read":
					walks = 0
				}
				lists := int32(-1)
				if read != "whole" {
					walks = min(walks, 1)
					lists = 3 * int32(walks)
				}
				t.Run(read+", "+head+" head row, "+delivery+" delivery row", func(t *testing.T) {
					t.Parallel()
					r := newWholeHistoryRig(t, 8611, true)
					var pageOnes, pageTwos atomic.Int32
					r.h.fail = func(w http.ResponseWriter, _ *http.Request, what string, page int) bool {
						switch {
						case what == "compare" && page == 1:
							pageOnes.Add(1)
						case what == "compare" && page == 2 && read == "a page that fails, then answers" && pageTwos.Add(1) <= githubPageAttempts:
							w.WriteHeader(http.StatusBadGateway)
							_, _ = fmt.Fprint(w, `{"message":"Bad Gateway"}`)
							return true
						}
						return false
					}
					if read == "refused for good" {
						capped := maxHistoryCommits
						r.h.commits, r.h.total = &capped, &capped
					}
					seedHistoryHead(t, r, head == "unread")
					if head == "complete" {
						if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'commit_message' where repo = $1 and number = $2`,
							gadgetsRepo, r.h.number, r.issues.bystander); err != nil {
							t.Fatalf("credit #%d's head row to the list's issue: %v", r.h.number, err)
						}
					}
					merged := firstSourceMerged
					pr := DeliveryPullRequest{Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat", CreatedAt: &merged, MergedAt: &merged}
					switch delivery {
					case "read", "stale", "stale and owed":
						facts := attributionFacts{Repo: gadgetsRepo, URL: r.h.url(), Title: r.h.title, HeadRef: "topic", CommitMessages: messagesOfCommits(r.h.history)}
						inputs := attributionInputsFrom(facts)
						headRepo := gadgetsRepo
						inputs.HeadRepo = &headRepo
						pr.Attribution, pr.Sessions = &inputs, sessionTrailers(facts.CommitMessages)
						if head == "complete" {
							pr.IssueKey = &r.issues.bystander
						}
					case "partial", "partial, two spellings":
						pr.Partial = true
					}
					if delivery != "owed" {
						if err := UpsertPullRequest(r.ctx, r.pool, pr); err != nil {
							t.Fatalf("store #%d's delivery row: %v", r.h.number, err)
						}
					}
					if strings.Contains(delivery, "owed") {
						const guid = "owed-merge"
						if _, err := r.pool.Exec(r.ctx, `insert into applied_deliveries (delivery_id, effect) values ($1, $2)`, guid, effectPullRequestHead); err != nil {
							t.Fatalf("claim the owed merge's head write: %v", err)
						}
						oweEnvelope(t, r.ctx, r.pool, guid, contracts.GithubResourceSubject("acme", "gadgets", "pr", strconv.Itoa(r.h.number)),
							string(mustMarshal(t, r.h.envelope(t, "closed"))), "a rate limit")
					}
					if strings.Contains(delivery, "stale") {
						if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
							t.Fatalf("forget #%d's inputs: %v", r.h.number, err)
						}
					}
					const otherSpelling = "Acme/Gadgets"
					if strings.HasSuffix(delivery, "two spellings") {
						(&everyMove{t: t, ctx: r.ctx, pool: r.pool}).copyDeliveryRow(r.h.number, otherSpelling)
					}
					reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
					reconcile.clock = noPageWaits{}
					reconcile.runOnce(r.ctx)
					if got := int(pageOnes.Load()); got != walks {
						t.Errorf("the pass walked #%d's comparison %d times, want %d (%s)", r.h.number, got, walks, r.calls)
					}
					if got := r.calls.list.Load(); lists >= 0 && got != lists {
						t.Errorf("the pass read %d pages of #%d's list, want %d: no step after the failed walk reads its history (%s)", got, r.h.number, lists, r.calls)
					}
					if read != "whole" || delivery == "read" && head == "complete" {
						return
					}
					r.wantBothRows(t, "after the pass", r.issues.own)
					if strings.HasSuffix(delivery, "two spellings") {
						if other := deliveryReadOf(t, r.ctx, r.pool, otherSpelling, r.h.number); other.issue != r.issues.own || !slices.Contains(other.sessions, "ses-older-step") {
							t.Errorf("#%d's row under %s is credited to %q with the sessions %v; want %s and commit 20's session from the one read",
								r.h.number, otherSpelling, other.issue, other.sessions, r.issues.own)
						}
					}
				})
			}
		}
	}
}

// TestACutListCreditGivesWayToTheWholeHistory: no write from GitHub's 250-commit list leaves #N
// credited to bystander on either row once a whole read has credited own. A results write stamps
// the head row bystander from the list (the read-through of a recorded result with the pull request
// updated at 13:00), and then the merge arrives: a `closed` envelope of 12:30 while GitHub answers
// 13:00, or GitHub's pull request and the envelope both updated at 12:30, 13:00 or 13:30, before,
// with or after the results write. The whole history the merge's head write reads credits own on
// both rows whatever the two update times, the head row keeps the later of the two, and the merge
// walks the comparison once. A results write in flight across the merge (ReadCommitPulls before
// it, StoreCommitPulls after it with the same updated_at) takes, under the row's lock, the keys the
// merge filed. A delivery row with no head row has its backfill credit own from the whole history
// and mark its keys as the whole history's at #N's head and main, and make no head row; the
// read-through of the commit then makes the head row and credits own from those keys at once.
func TestACutListCreditGivesWayToTheWholeHistory(t *testing.T) {
	t.Parallel()
	const resultsUpdated = "2026-11-28T13:00:00Z"
	for _, row := range []struct {
		name, githubUpdated, envelopeUpdated string
		legacy, bodyMention                  bool
	}{
		{name: "a results write stamped before the merge", githubUpdated: resultsUpdated, envelopeUpdated: "2026-11-28T12:30:00Z"},
		{name: "a merge GitHub updated before the results write", githubUpdated: "2026-11-28T12:30:00Z", envelopeUpdated: "2026-11-28T12:30:00Z"},
		{name: "a merge GitHub updated with the results write", githubUpdated: resultsUpdated, envelopeUpdated: resultsUpdated},
		{name: "a merge GitHub updated after the results write", githubUpdated: "2026-11-28T13:30:00Z", envelopeUpdated: "2026-11-28T13:30:00Z"},
		{name: "a results write in flight across the merge"},
		{name: "a delivery row with no head row"},
		{name: "a body mention's cut-list stamp", githubUpdated: "2026-11-28T12:30:00Z", envelopeUpdated: "2026-11-28T12:30:00Z", bodyMention: true},
		{name: "main's cut-list stamp", githubUpdated: resultsUpdated, envelopeUpdated: "2026-11-28T12:30:00Z", legacy: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8612, true)
			broker := events.NewBroker()
			wantTrailers := r.wholeTrailers(true)
			if row.bodyMention {
				r.h.body = "Follows " + r.issues.bystander
				r.h.history[279].message = "Do a newer step"
				wantTrailers = r.wholeTrailers(false)
			}
			switch row.name {
			case "a results write in flight across the merge":
				pulls, err := NewAttributor().ReadCommitPulls(r.ctx, r.pool, r.client, nil, gadgetsRepo, r.h.headSHA(), time.Now())
				if err != nil || len(pulls.Heads) != 1 || creditedTo(pulls.Heads[0].IssueKey) != r.issues.bystander {
					t.Fatalf("the read of #%d's commit answered %+v, %v; want one head credited to %s from the list", r.h.number, pulls.Heads, err, r.issues.bystander)
				}
				r.closed(t, "merge")
				if _, err := StoreCommitPulls(r.ctx, r.pool, broker, pulls); err != nil {
					t.Fatalf("store the read of #%d's commit: %v", r.h.number, err)
				}
			case "a delivery row with no head row":
				storeListedDelivery(t, r, &r.issues.bystander)
				if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
					t.Fatalf("forget #%d's inputs: %v", r.h.number, err)
				}
				if err := NewReconcile(r.pool, r.client, broker, NewAttributor()).reconcileAttributionInputs(r.ctx); err != nil {
					t.Fatalf("read the attribution inputs: %v", err)
				}
				if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, broker, AttributionResolveBatch); err != nil {
					t.Fatalf("attribute the stored rows: %v", err)
				}
				if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); delivery.issue != r.issues.own {
					t.Errorf("after the backfill and the walk #%d's delivery row is credited to %q, want %s from its whole history", r.h.number, delivery.issue, r.issues.own)
				}
				if n := count(t, r.ctx, r.pool, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2`, gadgetsRepo, r.h.number); n != 0 {
					t.Errorf("after the backfill #%d has %d head rows, want none: a delivery step makes no head row", r.h.number, n)
				}
				if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, broker, gadgetsRepo, r.h.headSHA(), time.Now()); err != nil {
					t.Fatalf("read #%d through its head: %v", r.h.number, err)
				}
			default:
				r.h.setUpdated(resultsUpdated)
				if row.legacy {
					r.mainCredit(t, false)
				} else {
					r.readThrough(t, broker)
				}
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.bystander || !head.complete || !head.read {
					t.Fatalf("the read-through left #%d credited to %q, complete %t, read %t; want %s from the list, complete and read",
						r.h.number, head.issue, head.complete, head.read, r.issues.bystander)
				}
				r.h.setUpdated(row.githubUpdated)
				payload := r.h.envelope(t, "closed")
				payload["updated_at"] = row.envelopeUpdated
				if wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, payload); err != nil || !wrote {
					t.Fatalf("handle #%d's merge: stored a delivery row %t, %v; want true, nil", r.h.number, wrote, err)
				}
				if row.legacy {
					if got := r.calls.compare.Load(); got != 2 {
						t.Errorf("the legacy credit recovery read %d comparison pages, want one two-page walk", got)
					}
				} else if got := r.calls.counts(); got != (historyCallCounts{pull: 2, first: 1, list: 6, compare: 2, commitPulls: 1}) {
					t.Errorf("the read-through and the merge made %s; want the read-through's list and the merge's one walk", r.calls)
				}
				var eventAt time.Time
				if err := r.pool.QueryRow(r.ctx, `select event_at from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, r.h.number).Scan(&eventAt); err != nil {
					t.Fatalf("read #%d's event time: %v", r.h.number, err)
				}
				if want, _ := time.Parse(time.RFC3339, max(resultsUpdated, row.githubUpdated)); !eventAt.Equal(want) {
					t.Errorf("after the merge #%d's head row holds the event time %s, want %s: the later of the results write's and the merge's", r.h.number, eventAt, want)
				}
			}
			r.wantBothRows(t, "after "+row.name, r.issues.own)
			for pass := range 2 {
				if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, broker, AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				r.wantBothRows(t, fmt.Sprintf("after %s and stored pass %d", row.name, pass+1), r.issues.own)
			}
			if row.name == "a delivery row with no head row" {
				if !deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
					t.Errorf("after %s #%d's delivery row does not mark its keys as the whole history's at its head and main", row.name, r.h.number)
				}
			} else if keys := historyKeysOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !keys.filedAt(r.h.headSHA(), wantTrailers) {
				t.Errorf("after %s #%d's stored commit keys are %v; want the whole history's at its head and main", row.name, r.h.number, keys)
			}
			r.wantResultsAnswers(t, "after "+row.name)
		})
	}
}

func deliveryKeysMarkedAt(t *testing.T, r *wholeHistoryRig, head string) bool {
	t.Helper()
	return count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
		where repo = $1 and number = $2 and attribution_keys_head = $3 and attribution_keys_base = 'main' and attribution_keys_version = $4`,
		gadgetsRepo, r.h.number, head, wholeHistoryKeysVersion) == 1
}

// TestACutListWriteKeepsALinkChangeSinceItsRead: a results read credits #N to bystander from
// GitHub's 250-commit list while its body cites a GitHub issue no Dispatch issue links. The body
// then drops the citation, the merge reads the whole history and credits own on both rows, and a
// Dispatch issue comes to link the cited GitHub issue. The results write that lands last finds,
// under the lock, that its own read now answers the linking issue, which a citation ranks above a
// commit trailer: the link changed since its read. As on main, it keeps own on both rows and leaves
// the head row incomplete and unread, rather than credit the linking issue from the whole keys and
// the body it read before the edit.
func TestACutListWriteKeepsALinkChangeSinceItsRead(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8617, true)
	const cited = "https://github.com/acme/gadgets/issues/8617"
	linking := seedGadgetsIssue(t, r.ctx, r.pool, 51)
	r.h.body = "Fixes " + cited
	pulls, err := NewAttributor().ReadCommitPulls(r.ctx, r.pool, r.client, nil, gadgetsRepo, r.h.headSHA(), time.Now())
	if err != nil || len(pulls.Heads) != 1 || creditedTo(pulls.Heads[0].IssueKey) != r.issues.bystander {
		t.Fatalf("the read of #%d's commit answered %+v, %v; want one head credited to %s from the list", r.h.number, pulls.Heads, err, r.issues.bystander)
	}
	r.h.body = ""
	r.closed(t, "merge")
	r.wantBothRows(t, "after the merge", r.issues.own)
	if _, err := r.pool.Exec(r.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, linking, cited); err != nil {
		t.Fatalf("link %s to %s: %v", linking, cited, err)
	}
	if _, err := StoreCommitPulls(r.ctx, r.pool, events.NewBroker(), pulls); err != nil {
		t.Fatalf("store the read of #%d's commit: %v", r.h.number, err)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own || head.complete || head.read {
		t.Errorf("after the results write #%d's head row is credited to %q, complete %t, read %t; want %s kept, incomplete and unread",
			r.h.number, head.issue, head.complete, head.read, r.issues.own)
	}
	if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); delivery.issue != r.issues.own {
		t.Errorf("after the results write #%d's delivery row is credited to %q, want %s kept", r.h.number, delivery.issue, r.issues.own)
	}
}

func (r *wholeHistoryRig) readThrough(t *testing.T, broker *events.Broker) {
	t.Helper()
	if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, broker, gadgetsRepo, r.h.headSHA(), time.Now()); err != nil {
		t.Fatalf("read #%d through its head: %v", r.h.number, err)
	}
}

func (r *wholeHistoryRig) wantCutListStamp(t *testing.T) {
	t.Helper()
	r.readThrough(t, events.NewBroker())
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.bystander || !head.complete || !head.read {
		t.Fatalf("the read-through left #%d credited to %q, complete %t, read %t; want %s from the list, complete and read",
			r.h.number, head.issue, head.complete, head.read, r.issues.bystander)
	}
}

func (r *wholeHistoryRig) refuseTheWholeHistory() {
	capped := maxHistoryCommits
	r.h.commits, r.h.total = &capped, &capped
}

func (r *wholeHistoryRig) wantNoBystander(t *testing.T, step string) {
	t.Helper()
	if credited := count(t, r.ctx, r.pool, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2 and issue_key = $3`, gadgetsRepo, r.h.number, r.issues.bystander) +
		count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where lower(repo) = lower($1) and number = $2 and issue_key = $3`, gadgetsRepo, r.h.number, r.issues.bystander); credited != 0 {
		t.Errorf("%s: %d rows of #%d are credited to %s, which only the 250-commit list names; want none", step, credited, r.h.number, r.issues.bystander)
	}
}

// TestATransientWholeReadFailureLeavesTheRowUnread: merged #N's head row is stamped read with no
// whole keys, by a results read-through crediting bystander from GitHub's 250-commit list, or by a
// release before this one crediting own from its commits with no digest of its inputs. A `labeled`
// envelope of the row's own updated_at then reads the whole history, and comparison page 2 answers
// 502 at each of its tries. Its write leaves the row incomplete and unread, whatever the stamp it
// found, so the reconcile's next pass reads the row again: the cut list's credit becomes nobody, and
// the older release's own stays as the issue an incomplete write keeps.
func TestATransientWholeReadFailureLeavesTheRowUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, kept string }{
		{name: "a cut list's stamp"},
		{name: "an older release's stamp", kept: "own"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8618, true)
			updated, want := "2026-11-28T13:00:00Z", ""
			if row.kept == "" {
				r.h.setUpdated(updated)
				r.wantCutListStamp(t)
			} else {
				updated, want = firstSourceUpdated, r.issues.own
				seedHistoryHead(t, r, false)
				if _, err := r.pool.Exec(r.ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'commit_message' where repo = $1 and number = $2`,
					gadgetsRepo, r.h.number, r.issues.own); err != nil {
					t.Fatalf("credit #%d's head row to own: %v", r.h.number, err)
				}
			}
			r.h.fail = failing("compare", 2, http.StatusBadGateway)
			r.labeled(t, "label", updated)
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != want || head.complete || head.read {
				t.Errorf("after the failed read #%d's head row is credited to %q, complete %t, read %t; want %q, incomplete and unread",
					r.h.number, head.issue, head.complete, head.read, want)
			}
			stale, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
			if err != nil {
				t.Fatalf("list the stale heads: %v", err)
			}
			if !slices.ContainsFunc(stale, func(head PullRequestHead) bool { return head.Number == r.h.number }) {
				t.Errorf("the reconcile's next pass offers %v; want #%d, which the failed read left unread", stale, r.h.number)
			}
		})
	}
}

func TestARefusedHistoryUnderAnUnknownRepositoryIDClearsOnlyACutListCredit(t *testing.T) {
	t.Parallel()
	storeOwn := func(t *testing.T, r *wholeHistoryRig, unread bool) string {
		t.Helper()
		seedHistoryHead(t, r, unread)
		r.legacyExec(t, `update pull_request_heads set issue_key = '`+r.issues.own+`', attribution_source = 'commit_message' where repo = $1 and number = $2`)
		seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, 0)
		return r.issues.own
	}
	for _, row := range []struct {
		name     string
		stored   string
		credited func(t *testing.T, r *wholeHistoryRig) string
		origin   creditOrigin
		cleared  bool
		envelope bool
		rule     int
	}{
		{name: "an unread issue of unknown origin", rule: attributionRuleUnidentified,
			credited: func(t *testing.T, r *wholeHistoryRig) string { return storeOwn(t, r, true) }},
		{name: "an issue read before its id became unknown", rule: attributionRuleUnidentified,
			credited: func(t *testing.T, r *wholeHistoryRig) string { return storeOwn(t, r, false) }},
		{name: "an older rule's issue at another head commit", stored: "head_sha = repeat('d', 40), attribution_rule = 7", rule: 7,
			credited: func(t *testing.T, r *wholeHistoryRig) string { return storeOwn(t, r, false) }},
		{name: "an issue that a read of the cut list kept", rule: attributionRuleUnidentified,
			credited: func(t *testing.T, r *wholeHistoryRig) string {
				own := storeOwn(t, r, true)
				r.readThrough(t, events.NewBroker())
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != own || !head.complete || !head.read {
					t.Fatalf("the read of the cut list left the head %+v, want %s kept, complete and read", head, own)
				}
				return own
			}},
		{name: "a cut list's credit", origin: creditCut, cleared: true, rule: attributionRuleUncredited,
			credited: func(t *testing.T, r *wholeHistoryRig) string {
				r.wantCutListStamp(t)
				seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, 0)
				return r.issues.bystander
			}},
		{name: "an envelope over a cut list's credit", origin: creditCut, cleared: true, rule: attributionRuleUncredited, envelope: true,
			credited: func(t *testing.T, r *wholeHistoryRig) string {
				r.wantCutListStamp(t)
				seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, 0)
				return r.issues.bystander
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22611, true)
			seedProjectRepositoryID(t, r.ctx, r.pool, "OTHR", gadgetsRepo, testRepositoryID(gadgetsRepo))
			if _, err := r.pool.Exec(r.ctx, `update project_repository_ids set recorded_at = now() - interval '1 day'`); err != nil {
				t.Fatal(err)
			}
			credited := row.credited(t, r)
			held, err := readHeadCredit(r.ctx, r.pool, gadgetsRepo, r.h.number)
			if err != nil || held.origin != row.origin {
				t.Fatalf("the head's credit has origin %d, %v, want %d", held.origin, err, row.origin)
			}
			storeListedDelivery(t, r, nil)
			if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
				t.Fatal(err)
			}
			r.wantCredit(t, "after the stored walk", credited)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			if row.stored != "" {
				r.legacyExec(t, `update pull_request_heads set `+row.stored+` where repo = $1 and number = $2`)
			}
			before := readHead(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
			r.refuseTheWholeHistory()
			if row.envelope {
				r.labeled(t, "refused-cut-history", "2026-11-28T14:00:00Z")
			} else {
				r.legacyBackfill(t)
				if !r.legacyBackedOff(t) {
					t.Error("the refused delivery does not back off")
				}
			}
			if row.cleared {
				credited = ""
			}
			r.wantCredit(t, "after the refused history", credited)
			offered := func() bool {
				t.Helper()
				stale, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
				if err != nil {
					t.Fatal(err)
				}
				return slices.ContainsFunc(stale, func(head PullRequestHead) bool { return head.Number == r.h.number })
			}
			head, due := readHead(t, r.ctx, r.pool, gadgetsRepo, r.h.number), row.stored != ""
			if head.CheckedAt == nil || head.attributionRule != row.rule || offered() != due {
				t.Errorf("after the refused history the head is read at %v under rule %d, offered %t; want it read under rule %d, offered %t",
					head.CheckedAt, head.attributionRule, offered(), row.rule, due)
			}
			if !row.cleared && before.CheckedAt != nil && (head.CheckedAt == nil || !head.CheckedAt.Equal(*before.CheckedAt)) {
				t.Errorf("the refused history moved the head's read time from %v to %v", before.CheckedAt, head.CheckedAt)
			}
			seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo))
			if !offered() {
				t.Error("once the project's id is recorded the reconcile does not offer the head a refresh")
			}
		})
	}
}

func TestARefusedHistoryStampsOnlyTheMergedHeadItNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stored string
		answer       func(t *testing.T, r *wholeHistoryRig)
		cut          bool
		stillRefused bool
		refreshes    int
	}{
		{name: "the same merged pull request"},
		{name: "a row still open", stored: "state = 'open', merge_commit_sha = default, merged_at = null", refreshes: 1},
		{name: "another head commit", stored: "head_sha = repeat('d', 40)", refreshes: 2},
		{name: "another base", stored: "base_ref = 'release'", refreshes: 2},
		{name: "another repository's id", stored: "pull_repository_id = pull_repository_id + 1", refreshes: 2},
		{name: "another pull request's id", stored: "pull_request_id = pull_request_id + 1", refreshes: 2},
		{name: "another head commit whose refresh is still refused", stored: "head_sha = repeat('d', 40)", stillRefused: true, refreshes: 1},
		{name: "another pull request's id whose refresh is still refused", stored: "pull_request_id = pull_request_id + 1", stillRefused: true, refreshes: 1},
		{name: "held through a fork", stored: "held_repository_id = pull_repository_id + 7", refreshes: 2},
		{name: "no ids", stored: "pull_repository_id = null, pull_request_id = null", refreshes: 1},
		{name: "a cut list's credit with no ids in the row or answer", stored: "pull_repository_id = null, pull_request_id = null, held_repository_id = null", cut: true, refreshes: 1,
			answer: func(t *testing.T, r *wholeHistoryRig) {
				r.h.fail = func(w http.ResponseWriter, _ *http.Request, what string, _ int) bool {
					if what != "pull" {
						return false
					}
					answer := r.h.pullJSON(false)
					answer["id"] = 0
					answer["base"].(map[string]any)["repo"] = map[string]any{"id": 0, "full_name": gadgetsRepo}
					mustEncode(t, w, answer)
					return true
				}
			}},
		{name: "an answer that is not the merge", refreshes: 1,
			answer: func(_ *testing.T, r *wholeHistoryRig) { r.h.merged = false }},
		{name: "a cut list's credit at another head commit", stored: "head_sha = repeat('d', 40)", cut: true, refreshes: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22612, true)
			var credited *string
			if row.cut {
				r.wantCutListStamp(t)
				credited = &r.issues.bystander
			} else {
				seedHistoryHead(t, r, true)
			}
			stampLegacyAttributionRule(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
			if row.stored != "" {
				r.legacyExec(t, `update pull_request_heads set `+row.stored+` where repo = $1 and number = $2`)
			}
			if row.cut {
				r.legacyExec(t, fmt.Sprintf(`update pull_request_heads set credit_origin = %d where repo = $1 and number = $2`, creditCut))
			}
			storeListedDelivery(t, r, credited)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			offered := func() bool {
				t.Helper()
				stale, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
				if err != nil {
					t.Fatal(err)
				}
				return slices.ContainsFunc(stale, func(head PullRequestHead) bool { return head.Number == r.h.number })
			}
			r.refuseTheWholeHistory()
			if row.answer != nil {
				row.answer(t, r)
			}
			moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander))

			if got := r.legacyBackfill(t); got != (historyCallCounts{pull: 1, list: 3, compare: 1}) {
				t.Fatalf("the backfill made %+v calls, want one read of the history GitHub refuses for good", got)
			}
			read, rule, moved := false, attributionRuleUnidentified, 0
			if row.refreshes == 0 {
				read, rule = true, AttributionRuleVersion
			}
			if row.cut {
				moved = 1
			}
			if head := readHead(t, r.ctx, r.pool, gadgetsRepo, r.h.number); (head.CheckedAt != nil) != read || head.attributionRule != rule || offered() == read {
				t.Errorf("after the refusal the head is read at %v under rule %d, offered %t; want read %t under rule %d, offered %t",
					head.CheckedAt, head.attributionRule, offered(), read, rule, !read)
			}
			r.wantCredit(t, "after the refusal", "")
			if got := len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander)) - moves; got != moved {
				t.Errorf("the refusal appended %d attribution events, want %d", got, moved)
			}
			if !r.legacyBackedOff(t) {
				t.Error("the refused delivery does not back off")
			}
			if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
				t.Errorf("the next backfill made %+v calls of the refused history, want none", got)
			}

			if !row.stillRefused {
				r.h.commits, r.h.total = nil, nil
			}
			r.h.fail, r.h.merged = nil, true
			for refresh := 1; refresh <= row.refreshes; refresh++ {
				r.refresh(t)
				held, err := readHeadCredit(r.ctx, r.pool, gadgetsRepo, r.h.number)
				if err != nil {
					t.Fatal(err)
				}
				if held.state != "merged" || held.head != r.h.headSHA() || held.base != "main" ||
					!samePullIdentity(held.ids, heldIdentity(gadgetsRepo, gadgetsRepo, r.payload(t))) {
					t.Errorf("refresh %d left the head %+v, want the merge GitHub answers", refresh, held)
				}
				settled := refresh == row.refreshes
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.complete != (settled && !row.stillRefused) || head.read != settled || offered() == settled {
					t.Errorf("refresh %d of %d left the head %+v, offered %t; want it complete %t, read and no longer offered: %t",
						refresh, row.refreshes, head, offered(), settled && !row.stillRefused, settled)
				}
			}
			if row.stillRefused {
				r.wantCredit(t, "after the refused refresh", "")
				if got := r.legacyBackfill(t); got != (historyCallCounts{}) || offered() {
					t.Errorf("the next reconcile made %+v calls and offered the refused head %t, want no calls and no offered head", got, offered())
				}
			} else if row.refreshes > 0 {
				r.wantBothRows(t, "after the refreshes", r.issues.own)
			}
		})
	}
}

type storedHeadState struct {
	read, offered, unordered bool
	base, issue              string
	origin                   creditOrigin
}

func (r *wholeHistoryRig) headState(t *testing.T, step string) storedHeadState {
	t.Helper()
	var got storedHeadState
	if err := r.pool.QueryRow(r.ctx, `select checked_at is not null, base_sha_unordered, coalesce(base_sha, ''), coalesce(issue_key, ''), coalesce(credit_origin, 0)
		from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, r.h.number).
		Scan(&got.read, &got.unordered, &got.base, &got.issue, &got.origin); err != nil {
		t.Fatalf("%s: read #%d's head row: %v", step, r.h.number, err)
	}
	stale, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("%s: list the stale heads: %v", step, err)
	}
	got.offered = slices.ContainsFunc(stale, func(head PullRequestHead) bool { return head.Number == r.h.number })
	return got
}

func (r *wholeHistoryRig) wantHeadState(t *testing.T, step string, want storedHeadState) {
	t.Helper()
	if got := r.headState(t, step); got != want {
		t.Errorf("%s: #%d's head row is %+v, want %+v", step, r.h.number, got, want)
	}
}

func TestAnEventThatSaysOpenKeepsAMarkedRowsCertifiedCredit(t *testing.T) {
	t.Parallel()
	for _, event := range []struct{ name, at string }{
		{"an older event", "2026-11-28T13:10:00Z"},
		{"an event of the same second", "2026-11-28T13:30:00Z"},
		{"a newer event", "2026-11-28T13:50:00Z"},
	} {
		t.Run(event.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8690, false)
			r.h.merged = false
			r.linkTo(t, r.issues.own)
			r.labeled(t, "opened", "2026-11-28T13:30:00Z")
			certified := r.headState(t, "after the first event")
			if !certified.read || certified.offered || certified.issue != r.issues.own || certified.origin != creditDirect {
				t.Fatalf("#%d's head row is %+v, want it read and credited to %s by its link", r.h.number, certified, r.issues.own)
			}
			left, err := NewAttributor().LeaveClosedHeadsUnread(r.ctx, r.pool, gadgetsRepo, "main", strings.Repeat("1", 40), fmt.Sprintf("feat: the work (#%d)", r.h.number))
			if err != nil || left != 1 {
				t.Fatalf("the push that may have merged #%d marked %d rows (%v), want 1", r.h.number, left, err)
			}
			r.labeled(t, "late", event.at)
			certified.read, certified.offered = false, true
			r.wantHeadState(t, "after "+event.name+" on the marked row", certified)
		})
	}
}

func (r *wholeHistoryRig) linkTo(t *testing.T, issue string) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, issue, r.h.url()); err != nil {
		t.Errorf("link %s to #%d: %v", issue, r.h.number, err)
	}
	if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
		t.Errorf("leave #%d's head row unread: %v", r.h.number, err)
	}
}

func TestARefusedEnvelopeThatClearsACutListCreditKeepsTheUnreadMark(t *testing.T) {
	t.Parallel()
	const stored, older, newer = "2026-11-28T15:00:00Z", "2026-11-28T14:00:00Z", "2026-11-28T16:00:00Z"
	for _, row := range []struct {
		name, at               string
		unread, otherBase, due bool
	}{
		{name: "the same second over a read row", at: stored},
		{name: "an older event over a read row", at: older},
		{name: "a newer event over an unread row", at: newer, unread: true},
		{name: "the same second over an unread row", at: stored, unread: true, due: true},
		{name: "an older event over an unread row", at: older, unread: true, due: true},
		{name: "the same second and another base commit over a read row", at: stored, otherBase: true, due: true},
	} {
		for _, cut := range []bool{true, false} {
			credit := "a credit of unknown origin"
			if cut {
				credit = "a cut list's credit"
			}
			t.Run(row.name+"/"+credit, func(t *testing.T) {
				t.Parallel()
				r := newWholeHistoryRig(t, 22613, true)
				r.h.setUpdated(stored)
				r.wantCutListStamp(t)
				before := storedHeadState{read: !row.unread, offered: row.unread, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut}
				issue, moved := "", 1
				if !cut {
					r.legacyExec(t, `update pull_request_heads set credit_origin = null where repo = $1 and number = $2`)
					before.origin, issue, moved = 0, r.issues.bystander, 0
				}
				if row.unread {
					if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
						t.Fatal(err)
					}
				}
				r.wantHeadState(t, "before the event", before)
				moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander))

				r.refuseTheWholeHistory()
				if row.otherBase {
					r.h.base = strings.Repeat("e", 40)
				}
				r.labeled(t, "refused", row.at)
				r.wantHeadState(t, "after the refused event",
					storedHeadState{read: !row.due, offered: row.due, unordered: row.otherBase, base: wholeHistoryBase, issue: issue})

				if row.due {
					r.h.setUpdated(stored)
					r.refresh(t)
					r.wantHeadState(t, "after one refused refresh", storedHeadState{read: true, base: r.h.base, issue: issue})
					if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.complete {
						t.Errorf("the refresh completed #%d's head row, whose history GitHub refuses", r.h.number)
					}
				}
				if cut {
					r.wantNoBystander(t, "after the refusals")
				}
				appended := attributionEvents(t, r.ctx, r.pool, r.issues.bystander)[moves:]
				if len(appended) != moved {
					t.Fatalf("the refusals appended %d attribution events, want %d", len(appended), moved)
				}
				if cut && (creditedTo(appended[0].Payload.From) != r.issues.bystander || appended[0].Payload.To != nil) {
					t.Errorf("the refusal moved #%d from %q to %q, want from %s to nobody", r.h.number,
						creditedTo(appended[0].Payload.From), creditedTo(appended[0].Payload.To), r.issues.bystander)
				}
			})
		}
	}
}

func TestARefusedDeliveryReadLeavesUnreadAHeadItDoesNotSettle(t *testing.T) {
	t.Parallel()
	const at = "2026-11-28T15:00:00Z"
	for _, link := range []bool{true, false} {
		name := "a base commit its events leave ambiguous"
		if link {
			name = "a link added since the head was read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22614, true)
			r.refuseTheWholeHistory()
			r.labeled(t, "first", at)
			r.wantHeadState(t, "after the first event", storedHeadState{read: true, base: wholeHistoryBase})
			storeListedDelivery(t, r, nil)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			due := storedHeadState{offered: true, base: wholeHistoryBase}
			settled := storedHeadState{read: true, base: wholeHistoryBase}
			if link {
				r.linkTo(t, r.issues.own)
				settled.issue, settled.origin = r.issues.own, creditDirect
			} else {
				r.h.base = strings.Repeat("e", 40)
				r.labeled(t, "second", at)
				due.unordered, settled.base = true, r.h.base
			}
			r.wantHeadState(t, "before the refused read", due)

			if got := r.legacyBackfill(t); got != (historyCallCounts{pull: 1, list: 3, compare: 1}) {
				t.Fatalf("the backfill made %+v calls, want one read of the history GitHub refuses for good", got)
			}
			r.wantHeadState(t, "after the refused read", due)
			if !r.legacyBackedOff(t) {
				t.Error("the refused delivery does not back off")
			}

			r.refresh(t)
			r.wantHeadState(t, "after one refresh", settled)
			r.wantCredit(t, "after one refresh", settled.issue)
		})
	}
}

func TestALinkMadeDuringAHeadsReadOutlivesItsWrite(t *testing.T) {
	t.Parallel()
	const at = "2026-11-28T15:00:00Z"
	for _, row := range []struct {
		name, body                          string
		link, refused, refresh, beforeWrite bool
		want                                storedHeadState
	}{
		{name: "a refused envelope", link: true, refused: true,
			want: storedHeadState{offered: true, base: wholeHistoryBase}},
		{name: "a refused envelope whose body mentions an issue", body: "Follows GDGT-647", refused: true,
			want: storedHeadState{read: true, base: wholeHistoryBase}},
		{name: "a whole envelope", link: true,
			want: storedHeadState{offered: true, base: wholeHistoryBase}},
		{name: "a whole envelope overtaken before its write", beforeWrite: true,
			want: storedHeadState{offered: true, base: wholeHistoryBase}},
		{name: "a refused refresh", link: true, refused: true, refresh: true,
			want: storedHeadState{offered: true, base: wholeHistoryBase}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22615, true)
			r.h.body = row.body
			seedHistoryHead(t, r, true)
			r.wantHeadState(t, "before the read", storedHeadState{offered: true})
			if row.refused {
				r.refuseTheWholeHistory()
			}
			var linked atomic.Bool
			r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
				if row.link && what == "compare" && linked.CompareAndSwap(false, true) {
					r.linkTo(t, r.issues.bystander)
				}
				return false
			}
			if row.beforeWrite {
				pause := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
				pause.skip.Store(1)
				traced := storetest.Traced(t, r.pool, pause, nil)
				intake := newIntake(tuningFor(t), nil, traced, deliveryTestLeases(t, r.pool), r.client, events.NewBroker(), nil, NewAttributor())
				r.h.setUpdated(at)
				payload := r.h.envelope(t, "labeled")
				answered := make(chan error, 1)
				go func() {
					_, err := intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "event"), &r.settings, payload)
					answered <- err
				}()
				select {
				case <-pause.paused:
				case err := <-answered:
					t.Fatalf("the event ended before its attribution paused: %v", err)
				}
				_, linkErr := r.pool.Exec(r.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, r.issues.bystander, r.h.url())
				close(pause.release)
				eventErr := <-answered
				if linkErr != nil {
					t.Fatalf("link %s to #%d: %v", r.issues.bystander, r.h.number, linkErr)
				}
				if eventErr != nil {
					t.Fatalf("handle #%d's label: %v", r.h.number, eventErr)
				}
			} else if row.refresh {
				r.h.setUpdated(at)
				r.refresh(t)
			} else {
				r.labeled(t, "event", at)
			}
			if linked.Load() != row.link {
				t.Fatalf("the read made the link %t, want %t", linked.Load(), row.link)
			}
			r.wantHeadState(t, "after the write", row.want)
			if row.want.offered {
				r.refresh(t)
				r.wantHeadState(t, "after the next refresh",
					storedHeadState{read: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditDirect})
			}
		})
	}
}

func (r *wholeHistoryRig) wantCredit(t *testing.T, step, issue string) {
	t.Helper()
	head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
	delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
	if head.issue != issue || delivery.issue != issue {
		t.Errorf("%s: #%d's head row is credited to %q and its delivery row to %q, want %q", step, r.h.number, head.issue, delivery.issue, issue)
	}
}

func TestABackfillWhoseWholeWriteIsRefusedMarksNoInputsRead(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial %t", partial), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8619, true)
			titled := seedGadgetsIssue(t, r.ctx, r.pool, 52)
			broker := events.NewBroker()
			r.h.setUpdated("2026-11-28T12:00:00Z")
			r.h.retitle(titled + ": a long history")
			r.readThrough(t, broker)
			if partial {
				merged := firstSourceMerged
				if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
					Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
					CreatedAt: &merged, MergedAt: &merged, IssueKey: &titled, Partial: true,
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				storeListedDelivery(t, r, &titled)
				if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
					t.Fatal(err)
				}
			}
			r.h.retitle("feat: a long history")
			r.h.setUpdated("2026-11-28T12:30:00Z")
			var retitled atomic.Bool
			r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
				if what == "compare" && page == 2 && retitled.CompareAndSwap(false, true) {
					r.h.retitle(titled + ": a long history")
					r.h.setUpdated("2026-11-28T13:00:00Z")
					if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, broker, gadgetsRepo, r.h.headSHA(), time.Now()); err != nil {
						t.Errorf("read the newer head during the whole walk: %v", err)
					}
				}
				return false
			}
			reconcile := NewReconcile(r.pool, r.client, broker, NewAttributor())
			reconcile.clock = noPageWaits{}
			if partial {
				if err := reconcile.reconcilePartialPullRequests(r.ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			if !retitled.Load() {
				t.Fatal("the whole read never reached comparison page 2")
			}
			if deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
				t.Error("the rejected head application marked delivery proof")
			}
			for range 2 {
				if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, broker, AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != titled {
					t.Errorf("the rejected read changed head credit to %q, want newer %s", head.issue, titled)
				}
				if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != titled || !partial && !row.stale {
					t.Errorf("the rejected read left delivery %+v, want newer %s with its unread inputs", row, titled)
				}
			}
			if partial {
				rows, err := ListPartialPullRequests(r.ctx, r.pool)
				if err != nil || !slices.ContainsFunc(rows, func(pr DeliveryPullRequest) bool { return pr.Number == r.h.number }) {
					t.Errorf("completion consumed the rejected read: partial rows %v, %v", rows, err)
				}
			} else {
				rows, err := ListUnreadAttributionPullRequests(r.ctx, r.pool, attributionBackfillRows)
				if err != nil || !slices.ContainsFunc(rows, func(pr DeliveryPullRequest) bool { return pr.Number == r.h.number }) {
					t.Errorf("backfill consumed the rejected read: unread rows %v, %v", rows, err)
				}
			}
		})
	}
}

func TestPartialCompletionCompletesEverySpellingFromOneRead(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{true, false} {
		t.Run(fmt.Sprintf("partial %t", partial), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8620, true)
			const otherSpelling = "Acme/Gadgets"
			spelled := pullRequest300(r.h.number, r.issues.own, r.issues.bystander)
			spelled.repo = otherSpelling
			spelledCalls := serveHistory(t, r.fake, spelled)
			r.wantCutListStamp(t)
			storeListedDelivery(t, r, &r.issues.bystander)
			merged := firstSourceMerged
			if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
				Repo: otherSpelling, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
				CreatedAt: &merged, MergedAt: &merged, Partial: partial,
			}); err != nil {
				t.Fatalf("store #%d under %s: %v", r.h.number, otherSpelling, err)
			}
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			reconcile.clock = noPageWaits{}
			if partial {
				if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`,
					gadgetsRepo, r.h.number); err != nil {
					t.Fatal(err)
				}
				if err := reconcile.reconcilePartialPullRequests(r.ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
				t.Fatal(err)
			}
			if got := r.calls.compare.Load() + spelledCalls.compare.Load(); got != 2 {
				t.Errorf("the read used %d comparison pages of #%d across %s and %s, want one two-page walk", got, r.h.number, gadgetsRepo, otherSpelling)
			}
			for pass := range 3 {
				if pass > 0 {
					if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
						t.Fatal(err)
					}
				}
				r.wantBothRows(t, "after the read and the stored walk", r.issues.own)
				for _, repo := range []string{gadgetsRepo, otherSpelling} {
					if row := deliveryReadOf(t, r.ctx, r.pool, repo, r.h.number); row.issue != r.issues.own || !slices.Equal(row.trailers, r.wholeTrailers(true)) {
						t.Errorf("#%d's row under %s is %+v; want %s with whole-history trailers %v", r.h.number, repo, row, r.issues.own, r.wholeTrailers(true))
					}
					stored, err := ScanPullRequest(r.pool.QueryRow(r.ctx, `select `+PullRequestColumns+`
						from delivery_pull_requests where repo = $1 and number = $2`, repo, r.h.number))
					if err != nil {
						t.Fatalf("read #%d under %s after stored pass %d: %v", r.h.number, repo, pass, err)
					}
					if stored.Partial {
						t.Errorf("#%d's row under %s is still partial after completion and %d stored passes; want complete", r.h.number, repo, pass)
					}
				}
			}
		})
	}
}

func TestAMainShortHistoryCreditKeepsItsEventOrdering(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"an older whole read", "a transient labeled read"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22601, false)
			r.h.history = historyOfLength(r.h.number, 30, func(i int) string {
				if i == 0 {
					return "Work for " + r.issues.own
				}
				return fmt.Sprintf("step %d", i+1)
			})
			r.h.setUpdated("2026-11-28T13:00:00Z")
			r.mainCredit(t, true)
			storeListedDelivery(t, r, &r.issues.own)
			switch step {
			case "an older whole read":
				r.h.body = "Follows " + r.issues.bystander
				r.h.setUpdated("2026-11-28T12:30:00Z")
			case "a transient labeled read":
				r.h.fail = failing("list", 1, http.StatusBadGateway)
			}
			r.labeled(t, "label", r.h.updatedAt())
			for range 2 {
				if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own {
					t.Errorf("%s replaced main's short-history credit with %q, want %s", step, head.issue, r.issues.own)
				}
				if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); row.issue != r.issues.own {
					t.Errorf("%s replaced the delivery credit with %q, want %s", step, row.issue, r.issues.own)
				}
			}
			var at time.Time
			if err := r.pool.QueryRow(r.ctx, `select event_at from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, r.h.number).Scan(&at); err != nil {
				t.Fatal(err)
			}
			if want, _ := time.Parse(time.RFC3339, "2026-11-28T13:00:00Z"); !at.Equal(want) {
				t.Errorf("main's event time became %s, want %s", at, want)
			}
		})
	}
}

func TestARefusedWholeReadClearsACutListCredit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, step          string
		negative, transient bool
	}{
		{name: "backfill refusal", step: "backfill"},
		{name: "completion refusal", step: "completion"},
		{name: "merge refusal", step: "merge"},
		{name: "negative refusal", step: "backfill", negative: true},
		{name: "backfill transient", step: "backfill", transient: true},
		{name: "completion transient", step: "completion", transient: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8621, !row.negative)
			if row.negative {
				r.readThrough(t, events.NewBroker())
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || !head.complete || !head.read {
					t.Fatalf("the cut-list negative was %+v, want complete and stamped with no issue", head)
				}
			} else {
				r.wantCutListStamp(t)
			}
			if row.transient {
				r.h.fail = failing("compare", 2, http.StatusBadGateway)
			} else {
				r.refuseTheWholeHistory()
			}
			merged := firstSourceMerged
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			reconcile.clock = noPageWaits{}
			switch row.step {
			case "backfill":
				storeListedDelivery(t, r, &r.issues.bystander)
				if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
					t.Fatal(err)
				}
				if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
					t.Fatal(err)
				}
			case "completion":
				if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
					Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
					CreatedAt: &merged, MergedAt: &merged, Partial: true,
				}); err != nil {
					t.Fatal(err)
				}
				if err := reconcile.reconcilePartialPullRequests(r.ctx); err != nil {
					t.Fatal(err)
				}
			case "merge":
				r.closed(t, "merge")
			}
			for range 2 {
				if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
					t.Fatal(err)
				}
				if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || head.complete || head.read == row.transient {
					t.Errorf("after %s the head is %+v; want nobody, incomplete, read %t", row.name, head, !row.transient)
				}
				r.wantNoBystander(t, "after "+row.name+" and the stored walk")
			}
		})
	}
}

func (r *wholeHistoryRig) losingTheNextClear(t *testing.T) *store.Pool {
	t.Helper()
	return storetest.Traced(t, r.pool, &failedTransactionRead{sql: clearCutListCreditQuery}, nil)
}

func (r *wholeHistoryRig) deliveryStep(pool *store.Pool, partial bool) func(ctx context.Context) error {
	reconcile := NewReconcile(pool, r.client, events.NewBroker(), NewAttributor())
	reconcile.clock = noPageWaits{}
	if partial {
		return reconcile.reconcilePartialPullRequests
	}
	return reconcile.reconcileAttributionInputs
}

func (r *wholeHistoryRig) wantRefusalNotStored(t *testing.T, step string) {
	t.Helper()
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.bystander {
		t.Errorf("%s: #%d's head row is %+v; want the cut list's %s, whose clear was lost", step, r.h.number, head, r.issues.bystander)
	}
	r.wantDeliveryEnd(t, step, false)
}

func (r *wholeHistoryRig) wantRefusalStored(t *testing.T, step string) {
	t.Helper()
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || head.complete || !head.read {
		t.Errorf("%s: #%d's head row is %+v; want nobody, incomplete and read", step, r.h.number, head)
	}
	r.wantNoBystander(t, step)
	r.wantDeliveryEnd(t, step, true)
}

func (r *wholeHistoryRig) wantDeliveryEnd(t *testing.T, step string, refused bool) {
	t.Helper()
	var partial, unfetchable, waits bool
	if err := r.pool.QueryRow(r.ctx, `select partial, unfetchable_at is not null, attribution_retry_after is not null
		from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number).Scan(&partial, &unfetchable, &waits); err != nil {
		t.Fatal(err)
	}
	if unfetchable || waits != refused || refused && partial {
		t.Errorf("%s: #%d's delivery row is partial %t, unfetchable %t and backed off %t; want it backed off %t, never unfetchable, and complete once refused",
			step, r.h.number, partial, unfetchable, waits, refused)
	}
}

func TestARefusalWhoseWriteIsLostIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"redelivered merge", "partial completion", "backfill"} {
		for _, overtaken := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, overtaken %t", step, overtaken), func(t *testing.T) {
				t.Parallel()
				r := newWholeHistoryRig(t, 8626, true)
				r.storeCutCredit(t)
				r.refuseTheWholeHistory()
				pool := r.pool
				if overtaken {
					var marked atomic.Bool
					r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
						if what == "compare" && marked.CompareAndSwap(false, true) {
							if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
								t.Errorf("write #%d's head row during its read: %v", r.h.number, err)
							}
						}
						return false
					}
				} else {
					pool = r.losingTheNextClear(t)
				}
				merge, partial := step == "redelivered merge", step == "partial completion"
				read := func() error { return r.deliveryStep(pool, partial)(r.ctx) }
				if partial {
					r.legacyExec(t, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`)
				}
				if merge {
					if _, err := r.pool.Exec(r.ctx, `insert into applied_deliveries (delivery_id, effect) values ('merge', $1)`, effectPullRequestHead); err != nil {
						t.Fatal(err)
					}
					intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, r.pool), r.client, events.NewBroker(), nil, NewAttributor())
					read = func() error {
						_, err := intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, r.h.envelope(t, "closed"))
						return err
					}
				}
				if err := read(); errors.Is(err, errTimelineNotStored) != merge || !merge && err != nil {
					t.Errorf("the read whose write was lost answered %v; want the merge owed and the pass whole", err)
				}
				r.wantRefusalNotStored(t, "after the lost write")
				if err := read(); err != nil {
					t.Errorf("the next read answered %v; want the refusal stored", err)
				}
				r.wantRefusalStored(t, "after the next read")
			})
		}
	}
}

func TestARefusalWhoseHeadWriteFailsEndsNoDeliveryInItsPass(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial %t", partial), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8627, true)
			r.storeCutCredit(t)
			r.refuseTheWholeHistory()
			if partial {
				r.legacyExec(t, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`)
			}
			if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
				t.Fatal(err)
			}
			pool := r.losingTheNextClear(t)
			reconcile := NewReconcile(pool, r.client, events.NewBroker(), NewAttributor())
			reconcile.clock = noPageWaits{}
			pass := func() {
				ctx := withWholeReads(r.ctx)
				if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
					t.Fatalf("refresh the stale heads: %v", err)
				}
				if err := r.deliveryStep(pool, partial)(ctx); err != nil {
					t.Fatalf("read the delivery row in the same pass: %v", err)
				}
			}
			pass()
			r.wantRefusalNotStored(t, "after the pass whose head write failed")
			pass()
			r.wantRefusalStored(t, "after the next pass")
		})
	}
}

func TestARateLimitWhoseFailureIsNotStoredStopsThePass(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial %t", partial), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8628, true)
			r.storeCutCredit(t)
			if partial {
				r.legacyExec(t, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`)
			}
			r.h.fail = func(w http.ResponseWriter, _ *http.Request, what string, _ int) bool {
				if what != "compare" {
					return false
				}
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			err := r.deliveryStep(r.losingTheNextClear(t), partial)(r.ctx)
			if _, limited := githubapp.AsRateLimit(err); !limited {
				t.Errorf("the pass ended with %v; want GitHub's rate limit", err)
			}
			r.wantRefusalNotStored(t, "after the rate limit")
		})
	}
}

// TestACutBodyAfterACutListStampCreditsNothing: a results read-through stamps merged #N credited to
// bystander from GitHub's 250-commit list. The merge's `closed` envelope then arrives with a body
// the listener cut and no body inputs, so its head write reads no commits; its delivery step reads
// the whole history, files its keys, and leaves the head row incomplete. Neither row keeps the cut
// list's bystander: both credit nobody at intake, and the next reconcile pass completes them.
func TestACutBodyAfterACutListStampCreditsNothing(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8622, true)
	r.wantCutListStamp(t)
	payload := r.h.envelope(t, "closed")
	payload["body_truncated"] = "true"
	delete(payload, "body_inputs")
	if wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, payload); err != nil || !wrote {
		t.Fatalf("handle #%d's merge: stored a delivery row %t, %v; want true, nil", r.h.number, wrote, err)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || head.complete || head.read {
		t.Errorf("after the cut merge #%d's head row is credited to %q, complete %t, read %t; want nobody, incomplete and unread",
			r.h.number, head.issue, head.complete, head.read)
	}
	if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); delivery.issue != "" {
		t.Errorf("after the cut merge #%d's delivery row is credited to %q, want nobody", r.h.number, delivery.issue)
	}
	r.wantNoBystander(t, "after the cut merge")
	reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	reconcile.clock = noPageWaits{}
	reconcile.runOnce(r.ctx)
	r.wantBothRows(t, "after a reconcile pass", r.issues.own)
}

// TestACompletionRefusalAfterACutBodyStampsTheHeadRow: #N's comparison counts GitHub's cap of 10,000
// commits. The merge's `closed` envelope arrives with a body the listener cut and no body inputs, so
// its head write reads no commits and leaves the head row incomplete and unread. Its delivery step
// reads the history, meets the refusal, and stamps the head row read, as the refresh stamps a
// refusal: the reconcile's next pass does not read it again. It stores the delivery row.
func TestACompletionRefusalAfterACutBodyStampsTheHeadRow(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8623, true)
	r.refuseTheWholeHistory()
	payload := r.h.envelope(t, "closed")
	payload["body_truncated"] = "true"
	delete(payload, "body_inputs")
	if wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, payload); err != nil || !wrote {
		t.Errorf("the merge stored a delivery row %t and answered %v; want true, nil", wrote, err)
	}
	r.wantRefusedRow(t, "after the refused merge", "")
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || head.complete || !head.read {
		t.Errorf("after the refused merge #%d's head row is credited to %q, complete %t, read %t; want nobody, incomplete and read",
			r.h.number, head.issue, head.complete, head.read)
	}
	stale, err := ListStalePullRequestHeads(r.ctx, r.pool, PullRequestHeadBatch)
	if err != nil {
		t.Fatalf("list the stale heads: %v", err)
	}
	if slices.ContainsFunc(stale, func(head PullRequestHead) bool { return head.Number == r.h.number }) {
		t.Errorf("the reconcile's next pass offers #%d, whose whole history GitHub refuses for good; want it stamped", r.h.number)
	}
}

func (r *wholeHistoryRig) deliveryRow(t *testing.T) DeliveryPullRequest {
	t.Helper()
	row, err := ScanPullRequest(r.pool.QueryRow(r.ctx, `select `+PullRequestColumns+` from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number))
	if err != nil {
		t.Fatalf("read #%d's delivery row: %v", r.h.number, err)
	}
	return row
}

func (r *wholeHistoryRig) wantGitHubsFacts(t *testing.T, step string, row DeliveryPullRequest) {
	t.Helper()
	created, merged := time.Date(2026, 11, 27, 12, 57, 0, 0, time.UTC), time.Date(2026, 11, 28, 12, 57, 0, 0, time.UTC)
	commit, lines := fmt.Sprintf("%040x", r.h.number), 1
	sameCount := func(got *int) bool { return got != nil && *got == lines }
	if row.Title != r.h.titleNow() || row.URL != r.h.url() || row.Author != "octocat" || row.Rework != IsRework(r.h.titleNow()) ||
		!sameMoment(row.CreatedAt, &created) || !sameMoment(row.MergedAt, &merged) || !sameMoment(row.FirstCommitAt, &created) ||
		!sameText(row.MergeCommitSHA, &commit) || !sameCount(row.Additions) || !sameCount(row.Deletions) || row.Partial || row.UnfetchableAt != nil {
		t.Errorf("%s: #%d's delivery row is %s; want every fact GitHub's answer gives, complete and fetchable", step, r.h.number, mustMarshal(t, row))
	}
}

func (r *wholeHistoryRig) wantRefusedRow(t *testing.T, step, issue string) {
	t.Helper()
	row, inputs := r.deliveryRow(t), deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
	r.wantGitHubsFacts(t, step, row)
	if row.Attribution == nil || len(row.Attribution.CommitKeys) != 0 || len(inputs.trailers) != 0 || len(row.Sessions) != 0 || !inputs.stale || inputs.issue != issue || !r.legacyBackedOff(t) {
		t.Errorf("%s: #%d's delivery row is %s with inputs stale %t, backed off %t; want it credited to %q, nothing of the cut commit list, stale and backed off",
			step, r.h.number, mustMarshal(t, row), inputs.stale, r.legacyBackedOff(t), issue)
	}
	waiting, err := ListPullRequestsWaitingAt(r.ctx, r.pool, gadgetsRepo, time.Now())
	if err != nil {
		t.Fatalf("list the pull requests that wait for a deploy: %v", err)
	}
	if !slices.ContainsFunc(waiting, func(pr DeliveryPullRequest) bool { return pr.Number == r.h.number }) {
		t.Errorf("%s: the pull requests that wait for a deploy do not hold #%d", step, r.h.number)
	}
}

func TestAMergeWhoseHistoryIsRefusedForGoodStoresItsDeliveryRow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		titled, replays bool
	}{
		{name: "its head write meets the refusal"},
		{name: "only its delivery step meets the refusal", titled: true},
		{name: "the reconcile replays it", replays: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22641, true)
			r.refuseTheWholeHistory()
			issue := ""
			if row.titled {
				issue = r.issues.own
				r.h.retitle(issue + ": a long history")
			}
			pass := func() {
				reconcile := r.legacyReconcile()
				reconcile.mergedHeadRecords = noHeadRecord{}
				reconcile.runOnce(r.ctx)
			}
			if row.replays {
				oweEnvelope(t, r.ctx, r.pool, "merge", contracts.GithubResourceSubject("acme", "gadgets", "pr", strconv.Itoa(r.h.number)),
					string(mustMarshal(t, r.h.envelope(t, "closed"))), "a rate limit")
				pass()
				if owed := count(t, r.ctx, r.pool, `select count(*) from delivery_owed_envelopes`); owed != 0 {
					t.Errorf("the replay left %d owed deliveries, want none", owed)
				}
			} else {
				r.closed(t, "merge")
			}
			r.wantRefusedRow(t, "after the merge", issue)
			read := r.calls.counts()
			if read.compare != 1 {
				t.Errorf("the merge asked %d comparison pages, want 1: its steps read a refused history once", read.compare)
			}

			if wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, r.h.envelope(t, "closed")); wrote || err != nil {
				t.Errorf("the merge delivered again stored a delivery row %t and answered %v; want false, nil", wrote, err)
			}
			pass()
			pass()
			r.wantRefusedRow(t, "after the same delivery and two passes", issue)
			if again := r.calls.counts(); again.list != read.list || again.compare != read.compare {
				t.Errorf("the same delivery and two passes made calls up to %s, from %+v; want no read of the refused history", r.calls, read)
			}
			r.closed(t, "another delivery")
			r.wantRefusedRow(t, "after another delivery of the merge", issue)
		})
	}
}

func TestARefusedMergeKeepsWhatACompleteDeliveryRowHolds(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22642, true)
	r.closed(t, "merge")
	r.wantBothRows(t, "after the merge", r.issues.own)
	held := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number)
	if !r.legacyProved(t) || len(held.sessions) == 0 || held.stale {
		t.Fatalf("the merge left #%d's delivery row %+v, proved %t; want the whole history's sessions and proof", r.h.number, held, r.legacyProved(t))
	}

	r.refuseTheWholeHistory()
	r.h.retitle("fix: a long history")
	compared := r.calls.counts().compare
	r.closed(t, "another delivery")
	if got := r.calls.counts().compare - compared; got != 1 {
		t.Fatalf("the other delivery asked %d comparison pages, want the one GitHub refuses", got)
	}
	r.wantBothRows(t, "after the refused merge", r.issues.own)
	r.wantGitHubsFacts(t, "after the refused merge", r.deliveryRow(t))
	if row := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !r.legacyProved(t) || row.stale ||
		!slices.Equal(row.sessions, held.sessions) || !slices.Equal(row.trailers, held.trailers) {
		t.Errorf("the refused merge left #%d's delivery row %+v, proved %t; want %+v with its proof", r.h.number, row, r.legacyProved(t), held)
	}
}

func TestARefusedMergeOlderThanAReopenStoresNoDeliveryRow(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22643, true)
	r.refuseTheWholeHistory()
	reopened := firstSourceMerged.Add(time.Hour)
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: r.h.number, HeadSHA: r.h.headSHA(), HeadRef: "topic", BaseRef: "main", State: "open",
		AttributionSource: string(sourceNone), Title: r.h.title, URL: r.h.url(), EventAt: &reopened, FromEvent: true, Reopened: true,
		PullRepositoryID: testRepositoryID(gadgetsRepo), PullRequestID: testPullRequestID(gadgetsRepo, r.h.number),
	}); err != nil {
		t.Fatalf("store #%d's reopened head row: %v", r.h.number, err)
	}
	if wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, r.h.envelope(t, "closed")); wrote || err != nil {
		t.Errorf("the merge before the reopen stored a delivery row %t and answered %v; want false, nil", wrote, err)
	}
	if r.calls.counts().compare != 1 {
		t.Errorf("the merge made %s; want the one comparison GitHub refuses", r.calls)
	}
	if n := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number); n != 0 {
		t.Errorf("#%d has %d delivery rows after a merge older than its reopen, want none", r.h.number, n)
	}
}

// TestAHealthyRedeliveryAfterAFailedPageCreditsBothRows: the merge's head write reads #N's whole
// history, and comparison page 2 answers 502 at each of its tries, so the head row is written
// incomplete and unread and the merge is owed. Delivered again once GitHub answers, the merge's head
// write is not made again, and its delivery step reads the whole history, credits own on the head
// row it finds incomplete, and stores the delivery row own.
func TestAHealthyRedeliveryAfterAFailedPageCreditsBothRows(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8624, true)
	r.h.fail = failing("compare", 2, http.StatusBadGateway)
	ctx := withDeliveryID(r.ctx, "merge")
	if wrote, err := r.intake.handlePullRequestEnvelope(ctx, &r.settings, r.h.envelope(t, "closed")); wrote || err == nil {
		t.Fatalf("the first handling of #%d's merge stored a delivery row %t and answered %v; want none, owed", r.h.number, wrote, err)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.complete || head.read {
		t.Fatalf("after the failed page #%d's head row is complete %t, read %t; want incomplete and unread", r.h.number, head.complete, head.read)
	}
	r.h.fail = nil
	if wrote, err := r.intake.handlePullRequestEnvelope(ctx, &r.settings, r.h.envelope(t, "closed")); err != nil || !wrote {
		t.Fatalf("the merge delivered again stored a delivery row %t, %v; want true, nil", wrote, err)
	}
	r.wantBothRows(t, "after the redelivery", r.issues.own)
}

// TestADeliveryStepMakesNoHeadRowAtItsCommit: merged #N, of 300 commits, has a delivery row and no
// head row. The backfill, and partial completion, read its whole history and store its delivery
// row, and make no head row at its head commit H: no pull request is stored at H (HeadStoredAt), so
// the results read of another issue with a result at H still asks GitHub for H's pull requests and
// finds its own open pull request there, as main does.
func TestADeliveryStepMakesNoHeadRowAtItsCommit(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"the backfill", "partial completion"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8625, true)
			other := seedGadgetsIssue(t, r.ctx, r.pool, 53)
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			reconcile.clock = noPageWaits{}
			switch step {
			case "the backfill":
				storeListedDelivery(t, r, nil)
				if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
					t.Fatalf("forget #%d's inputs: %v", r.h.number, err)
				}
				if err := reconcile.reconcileAttributionInputs(r.ctx); err != nil {
					t.Fatalf("read the attribution inputs: %v", err)
				}
			case "partial completion":
				merged := firstSourceMerged
				if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
					Repo: gadgetsRepo, Number: r.h.number, Title: r.h.title, URL: r.h.url(), Author: "octocat",
					CreatedAt: &merged, MergedAt: &merged, Partial: true,
				}); err != nil {
					t.Fatalf("store #%d as a partial row: %v", r.h.number, err)
				}
				if err := reconcile.reconcilePartialPullRequests(r.ctx); err != nil {
					t.Fatalf("complete the partial rows: %v", err)
				}
			}
			if got := r.calls.compare.Load(); got != 2 {
				t.Fatalf("%s read %d comparison pages of #%d, want 2: one walk (%s)", step, got, r.h.number, r.calls)
			}
			if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !slices.Equal(delivery.trailers, r.wholeTrailers(true)) {
				t.Errorf("after %s #%d's delivery row holds the commit trailers %v, want %v from its whole history", step, r.h.number, delivery.trailers, r.wholeTrailers(true))
			}
			stored, _, err := HeadStoredAt(r.ctx, r.pool, gadgetsRepo, r.h.headSHA(), other, HeadAnswers{})
			if err != nil {
				t.Fatalf("read the heads stored at #%d's head: %v", r.h.number, err)
			}
			if stored {
				t.Errorf("after %s a pull request is stored at #%d's head %s, want none: a delivery step makes no head row, so %s's results read still discovers its own pull request there",
					step, r.h.number, r.h.headSHA(), other)
			}
		})
	}
}

// TestAFailedHeadWriteKeepsTheHistoryItRead: the merge's head write reads #N's whole history, then
// cannot resolve the issues it names, so the head row is not stored and the event is owed. The
// delivery step takes the messages that read answered rather than walk the comparison again: it
// stores the delivery row with own's trailer first and commit 20's session, marks its keys as the
// whole history's, and makes no head row. The owed event delivered again makes the head row from
// those keys, with no list and no comparison, and both rows hold own.
func TestAFailedHeadWriteKeepsTheHistoryItRead(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8613, true)
	var pages, pulls atomic.Int32
	rename := func(from, to string) {
		if _, err := r.pool.Exec(r.ctx, `alter table `+from+` rename to `+to); err != nil {
			t.Errorf("rename %s to %s: %v", from, to, err)
		}
	}
	r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
		switch {
		case what == "compare" && page == 2 && pages.Add(1) == 1:
			rename("issues", "issues_away")
		case what == "pull" && pulls.Add(1) == 2:
			rename("issues_away", "issues")
		}
		return false
	}
	wrote, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, r.h.envelope(t, "closed"))
	if !wrote || !errors.Is(err, ErrHeadNotStored) {
		t.Fatalf("handle #%d's merge: stored a delivery row %t, %v; want true and the head row not stored", r.h.number, wrote, err)
	}
	if got := r.calls.compare.Load(); got != 2 {
		t.Errorf("the merge read %d comparison pages, want 2: one walk, whose messages the delivery step takes (%s)", got, r.calls)
	}
	if n := count(t, r.ctx, r.pool, `select count(*) from pull_request_heads where lower(repo) = lower($1) and number = $2`, gadgetsRepo, r.h.number); n != 0 {
		t.Errorf("after the merge #%d has %d head rows, want none: its head write failed and a delivery step makes no head row", r.h.number, n)
	}
	if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !slices.Equal(delivery.trailers, r.wholeTrailers(true)) || !slices.Contains(delivery.sessions, "ses-older-step") {
		t.Errorf("#%d's delivery row holds the commit trailers %v and the sessions %v; want %v, own first, and commit 20's", r.h.number, delivery.trailers, delivery.sessions, r.wholeTrailers(true))
	}
	if !deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
		t.Errorf("#%d's delivery row does not mark its keys as the whole history's at its head and main", r.h.number)
	}
	if _, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "merge"), &r.settings, r.h.envelope(t, "closed")); err != nil {
		t.Fatalf("handle #%d's owed merge again: %v", r.h.number, err)
	}
	if got := r.calls.counts(); got.list != 3 || got.compare != 2 {
		t.Errorf("the merge and its redelivery made %s; want the head write's 3 list pages and one walk", r.calls)
	}
	r.wantBothRows(t, "after the redelivery", r.issues.own)
}

type failedTransactionRead struct {
	sql    string
	failed atomic.Bool
}

func (f *failedTransactionRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() != 'T' || !strings.Contains(data.SQL, f.sql) || !f.failed.CompareAndSwap(false, true) {
		return ctx
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func (*failedTransactionRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestALabelWhoseHeadWriteCannotReadTheStoredCreditIsHandedBack(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8614, true)
	read := &failedTransactionRead{sql: `select ` + headCreditColumns + ` from pull_request_heads`}
	intake := newIntake(tuningFor(t), nil, storetest.Traced(t, r.pool, read, nil), deliveryTestLeases(t, r.pool), r.client, events.NewBroker(), nil, NewAttributor())
	label := func() error {
		_, err := intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, "label"), &r.settings, r.h.envelope(t, "labeled"))
		return err
	}
	if err := label(); !read.failed.Load() || !errors.Is(err, ErrHeadNotStored) {
		t.Errorf("the label's head write failed its read of the stored credit %t and answered %v; want true and the head not stored, so that the event is handed back",
			read.failed.Load(), err)
	}
	if err := label(); err != nil {
		t.Fatalf("handle the label delivered again: %v", err)
	}
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != r.issues.own || !head.complete || !head.read {
		t.Errorf("after the label delivered again #%d's head row is credited to %q, complete %t, read %t; want %s, complete and read",
			r.h.number, head.issue, head.complete, head.read, r.issues.own)
	}
}

// TestAMergeClaimCommitsOnlyWithItsDeliveryRow: the first handling of #N's merge, a history of 30
// commits, fails to store its delivery row after the point where it claims the delivery's
// pull_request effect, so the claim rolls back with the row and the handling is owed. The same
// envelope delivered again, whose head write the first handling stored, fetches the pull request,
// reads its commit list and stores the row once, with its claim.
func TestAMergeClaimCommitsOnlyWithItsDeliveryRow(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 8614, false)
	r.h.history = historyOfLength(r.h.number, 30, func(i int) string { return fmt.Sprintf("step %d", i+1) })
	var pulls atomic.Int32
	r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
		if what == "pull" && pulls.Add(1) == 1 {
			if _, err := r.pool.Exec(r.ctx, `alter table delivery_pull_requests rename to delivery_pull_requests_away`); err != nil {
				t.Errorf("take the delivery rows' table away: %v", err)
			}
		}
		return false
	}
	claims := func() int {
		return count(t, r.ctx, r.pool, `select count(*) from applied_deliveries where delivery_id = $1 and effect = $2`, "merge", effectPullRequest)
	}
	ctx := withDeliveryID(r.ctx, "merge")
	if wrote, err := r.intake.handlePullRequestEnvelope(ctx, &r.settings, r.h.envelope(t, "closed")); wrote || !errors.Is(err, errTimelineNotStored) {
		t.Fatalf("the first handling of #%d's merge stored a delivery row %t and answered %v; want none, owed", r.h.number, wrote, err)
	}
	if _, err := r.pool.Exec(r.ctx, `alter table delivery_pull_requests_away rename to delivery_pull_requests`); err != nil {
		t.Fatalf("give the delivery rows' table back: %v", err)
	}
	if n := claims(); n != 0 {
		t.Errorf("the first handling left %d claims of the merge's pull_request effect and no delivery row, want none: a claim commits only with its row", n)
	}
	before := r.calls.counts()
	if wrote, err := r.intake.handlePullRequestEnvelope(ctx, &r.settings, r.h.envelope(t, "closed")); err != nil || !wrote {
		t.Fatalf("the merge delivered again stored a delivery row %t, %v; want true, nil", wrote, err)
	}
	if got := r.calls.counts(); got.pull-before.pull != 1 || got.list-before.list != 1 {
		t.Errorf("the merge delivered again made %s, from %+v; want one read of the pull request and the list's one page", r.calls, before)
	}
	if n := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number); n != 1 {
		t.Errorf("#%d has %d delivery rows, want 1", r.h.number, n)
	}
	if n := claims(); n != 1 {
		t.Errorf("the merge's pull_request effect is claimed %d times, want once, with the row", n)
	}
}

// TestARefreshThatFailsAfterItsWholeReadLeavesThePassNothingToRead: in one reconcile pass the head
// refresh of #N, whose head row is unread, reads its whole history and then fails to write it:
// before its write, where it cannot resolve the issues the history names, and inside its write,
// where the transaction rolls back at the merge's branch seed after resolution, the commit keys and
// the head row are written. The backfill of #N's stale delivery row in the same pass asks GitHub
// nothing of it and leaves the row for a later pass: the pass walks the comparison once.
func TestARefreshThatFailsAfterItsWholeReadLeavesThePassNothingToRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, table string }{
		{name: "before its write", table: "issues"},
		{name: "inside its write", table: "branch_commits"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 8615, true)
			seedHistoryHead(t, r, true)
			storeListedDelivery(t, r, nil)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatalf("forget #%d's inputs: %v", r.h.number, err)
			}
			var pages, pageOnes atomic.Int32
			r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
				switch {
				case what == "compare" && page == 1:
					pageOnes.Add(1)
				case what == "compare" && page == 2 && pages.Add(1) == 1:
					if _, err := r.pool.Exec(r.ctx, `alter table `+row.table+` rename to `+row.table+`_away`); err != nil {
						t.Errorf("take %s away: %v", row.table, err)
					}
				}
				return false
			}
			ctx := withWholeReads(r.ctx)
			reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
			reconcile.clock = noPageWaits{}
			if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
				t.Fatalf("refresh the stale heads: %v", err)
			}
			if _, err := r.pool.Exec(r.ctx, `alter table `+row.table+`_away rename to `+row.table); err != nil {
				t.Fatalf("give %s back: %v", row.table, err)
			}
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.read {
				t.Errorf("#%d's head row is read after a refresh whose write failed; want it unread", r.h.number)
			}
			before := r.calls.counts()
			if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
				t.Fatalf("read the attribution inputs: %v", err)
			}
			if got := r.calls.counts(); got != before || pageOnes.Load() != 1 {
				t.Errorf("the backfill made calls up to %s, from %+v, and the pass walked the comparison %d times; want no call and one walk",
					r.calls, before, pageOnes.Load())
			}
			unread, err := ListUnreadAttributionPullRequests(r.ctx, r.pool, attributionBackfillRows)
			if err != nil {
				t.Fatalf("list the unread rows: %v", err)
			}
			if !slices.ContainsFunc(unread, func(pr DeliveryPullRequest) bool { return pr.Number == r.h.number }) {
				t.Errorf("the next pass lists %v; want #%d, which this pass left for it", unread, r.h.number)
			}
		})
	}
}

func TestABackfillCandidateFailureDefersTheSamePassReplay(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22603, true)
	r.wantCutListStamp(t)
	storeListedDelivery(t, r, nil)
	if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
		t.Fatal(err)
	}
	const delivery = "whole-history-candidate-failure"
	if _, err := r.pool.Exec(r.ctx, `insert into applied_deliveries (delivery_id, effect) values ($1, $2)`,
		delivery, effectPullRequestHead); err != nil {
		t.Fatal(err)
	}
	oweEnvelope(t, r.ctx, r.pool, delivery, contracts.GithubResourceSubject("acme", "gadgets", "pr", strconv.Itoa(r.h.number)),
		string(mustMarshal(t, r.h.envelope(t, "closed"))), "the timeline is still owed")
	var failed atomic.Bool
	r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
		if what == "compare" && page == 2 && failed.CompareAndSwap(false, true) {
			if _, err := r.pool.Exec(r.ctx, `alter table issues rename to issues_away`); err != nil {
				t.Errorf("refuse the candidate read: %v", err)
			}
		}
		return false
	}
	ctx := withWholeReads(r.ctx)
	reconcile := NewReconcile(r.pool, r.client, events.NewBroker(), NewAttributor())
	reconcile.clock = noPageWaits{}
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatal(err)
	}
	if !failed.Load() {
		t.Fatal("the backfill never reached the candidate-read failure")
	}
	if _, err := r.pool.Exec(r.ctx, `alter table issues_away rename to issues`); err != nil {
		t.Fatal(err)
	}
	if got := r.calls.compare.Load(); got != 2 {
		t.Fatalf("the failed candidate read used %d comparison pages, want one two-page walk", got)
	}
	if _, err := reconcile.replayOwedDeliveries(ctx, &r.settings, time.Now(), true, nil); err != nil {
		t.Fatal(err)
	}
	if got := r.calls.compare.Load(); got != 2 {
		t.Errorf("the same pass's timeline replay used %d comparison pages in total, want the first walk's two", got)
	}
	if deliveryKeysMarkedAt(t, r, r.h.headSHA()) {
		t.Error("the failed application or its same-pass replay certified delivery proof")
	}
	if err := reconcile.reconcileAttributionInputs(withWholeReads(r.ctx)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatal(err)
	}
	if got := r.calls.compare.Load(); got != 4 {
		t.Errorf("the healthy later pass used %d comparison pages in total, want exactly one new walk", got)
	}
	r.wantBothRows(t, "after the healthy later pass", r.issues.own)
}

func TestAWholeHistoryReadAfterAMarkCompletesTheHead(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"backfill", "partial completion", "merge completion"} {
		for _, during := range []bool{false, true} {
			name := step
			if during {
				name += " with a mark during its GET"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newWholeHistoryRig(t, 22616, true)
				r.wantCutListStamp(t)
				storeListedDelivery(t, r, &r.issues.bystander)
				if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
					t.Fatal(err)
				}
				var marked atomic.Bool
				if during {
					r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
						if what == "pull" && marked.CompareAndSwap(false, true) {
							if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
								t.Errorf("mark the head during its GitHub GET: %v", err)
							}
						}
						return false
					}
				} else if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
					t.Fatal(err)
				}
				switch step {
				case "backfill":
					r.legacyBackfill(t)
				case "partial completion":
					r.legacyExec(t, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`)
					rows, err := historyDeliveryRows(r.ctx, r.pool, gadgetsRepo, r.h.number)
					if err != nil {
						t.Fatal(err)
					}
					if err := r.legacyReconcile().completePartialPullRequests(r.ctx, rows); err != nil {
						t.Fatal(err)
					}
				case "merge completion":
					wrote, err := NewAttributor().storeMergedDelivery(r.ctx, noPageWaits{}, silentLog, r.pool, events.NewBroker(),
						r.client, r.settings, r.h.envelope(t, "closed"), r.h.number, nil)
					if err != nil || !wrote {
						t.Fatalf("complete the marked merge: wrote %t, %v; want true, nil", wrote, err)
					}
				}
				settled := storedHeadState{read: true, base: wholeHistoryBase, issue: r.issues.own, origin: creditWhole}
				if during {
					if !marked.Load() {
						t.Fatal("the delivery read did not reach the pull request GET")
					}
					due := settled
					due.read, due.offered = false, true
					r.wantHeadState(t, "after the whole-history read", due)
					if !headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).complete {
						t.Error("the whole-history read left the head incomplete")
					}
					if delivery := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); delivery.issue != r.issues.own {
						t.Errorf("the whole-history read credited the delivery to %q, want %s", delivery.issue, r.issues.own)
					}
				} else {
					r.wantBothRows(t, "after the whole-history read", r.issues.own)
					r.wantHeadState(t, "after the whole-history read", settled)
				}
				if !r.legacyProved(t) {
					t.Error("the whole-history read left the delivery unproved")
				}
				if partial := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests
					where repo = $1 and number = $2 and partial`, gadgetsRepo, r.h.number); partial != 0 {
					t.Error("the completed delivery remains partial")
				}
				if during {
					r.refresh(t)
					r.wantBothRows(t, "after the healthy refresh", r.issues.own)
					r.wantHeadState(t, "after the healthy refresh", settled)
				}
			})
		}
	}
}

func TestALegacyEnvelopeRecoveryAfterAMarkCompletesTheHead(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22617, true)
	r.mainCredit(t, false)
	storeListedDelivery(t, r, &r.issues.bystander)
	if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
		t.Fatal(err)
	}
	r.labeled(t, "recover-marked-legacy", "2026-11-28T14:00:00Z")
	r.wantBothRows(t, "after the legacy envelope recovery", r.issues.own)
	r.wantHeadState(t, "after the legacy envelope recovery",
		storedHeadState{read: true, base: wholeHistoryBase, issue: r.issues.own, origin: creditWhole})
}

func TestAMarkDuringARefusedDeliveryGETKeepsTheHeadDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		unread, before bool
	}{
		{name: "already unread false"},
		{name: "already unread true", unread: true},
		{name: "marked before the GET", unread: true, before: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22618, true)
			seedHistoryHead(t, r, row.unread)
			storeListedDelivery(t, r, nil)
			if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
				t.Fatal(err)
			}
			r.refuseTheWholeHistory()
			var marked atomic.Bool
			if row.before {
				if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
					t.Fatal(err)
				}
			} else {
				r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, _ int) bool {
					if what == "pull" && marked.CompareAndSwap(false, true) {
						if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
							t.Errorf("mark the head during its GitHub GET: %v", err)
						}
					}
					return false
				}
			}
			if got := r.legacyBackfill(t); row.before && got != (historyCallCounts{pull: 1, list: 3, compare: 1}) {
				t.Errorf("the backfill made %+v calls, want one metadata read and one refused comparison", got)
			}
			if !row.before && !marked.Load() {
				t.Fatal("the delivery read did not reach the pull request GET")
			}
			r.wantHeadState(t, "after the refused read", storedHeadState{read: row.before, offered: !row.before})
			if !r.legacyBackedOff(t) {
				t.Error("the refused delivery does not back off")
			}
			if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
				t.Errorf("the backed-off delivery made %+v calls, want none", got)
			}
			r.h.fail, r.h.commits, r.h.total = nil, nil, nil
			r.refresh(t)
			r.wantBothRows(t, "after the healthy refresh", r.issues.own)
			r.wantHeadState(t, "after the healthy refresh",
				storedHeadState{read: true, base: wholeHistoryBase, issue: r.issues.own, origin: creditWhole})
		})
	}
}

func TestAPartialCompletionThatCannotReadTheMarksStaysPartialAlone(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22619, true)
	r.wantCutListStamp(t)
	storeListedDelivery(t, r, &r.issues.bystander)
	r.legacyExec(t, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`)
	healthy := &servedHistory{
		repo: deliveryRepo, number: 22620, merged: true, base: wholeHistoryBase, title: "feat: a healthy completion",
		history: historyOfLength(22620, 1, func(int) string { return "feat: a widget" }),
	}
	serveHistory(t, r.fake, healthy)
	merged := firstSourceMerged
	if err := UpsertPullRequest(r.ctx, r.pool, DeliveryPullRequest{
		Repo: healthy.repo, Number: healthy.number, Title: healthy.title, URL: healthy.url(), Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, Partial: true,
	}); err != nil {
		t.Fatal(err)
	}
	partials, err := ListPartialPullRequests(r.ctx, r.pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(partials) != 2 || partials[0].Repo != r.h.repo || partials[0].Number != r.h.number ||
		partials[1].Repo != healthy.repo || partials[1].Number != healthy.number {
		t.Fatalf("the partial rows are %+v, want the failing pull followed by the healthy pull", partials)
	}
	reconcile := r.legacyReconcile()
	before := r.calls.counts()
	err = boundedFanOut(r.ctx, 1, rowsByPullRequest(partials), func(ctx context.Context, rows []DeliveryPullRequest) error {
		if rows[0].Repo == r.h.repo && rows[0].Number == r.h.number {
			if _, err := r.pool.Exec(r.ctx, `alter sequence pull_request_unread_marks rename to pull_request_unread_marks_away`); err != nil {
				t.Errorf("take the unread marks' sequence away: %v", err)
				return err
			}
			defer func() {
				if _, err := r.pool.Exec(r.ctx, `alter sequence pull_request_unread_marks_away rename to pull_request_unread_marks`); err != nil {
					t.Errorf("give the unread marks' sequence back: %v", err)
				}
			}()
		}
		return reconcile.completePartialPullRequests(ctx, rows)
	})
	if err != nil {
		t.Errorf("the unread-mark failure canceled the completion pass: %v", err)
	}
	if got := r.calls.counts(); got != before {
		t.Errorf("the failed completion changed its GitHub calls from %+v to %+v, want none", before, got)
	}
	partials, err = ListPartialPullRequests(r.ctx, r.pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(partials) != 1 || partials[0].Repo != r.h.repo || partials[0].Number != r.h.number {
		t.Errorf("the next pass offers %+v, want only the pull whose unread-mark read failed", partials)
	}
	healthyRows, err := historyDeliveryRows(r.ctx, r.pool, healthy.repo, healthy.number)
	if err != nil {
		t.Fatal(err)
	}
	if len(healthyRows) != 1 || healthyRows[0].Partial {
		t.Errorf("the healthy pull's rows are %+v, want its completed delivery", healthyRows)
	}
	failedRows, err := historyDeliveryRows(r.ctx, r.pool, r.h.repo, r.h.number)
	if err != nil {
		t.Fatal(err)
	}
	if len(failedRows) != 1 || !failedRows[0].Partial {
		t.Fatalf("the failed pull's rows are %+v, want its partial delivery", failedRows)
	}
	if err := reconcile.completePartialPullRequests(r.ctx, failedRows); err != nil {
		t.Fatal(err)
	}
	if partials, err := ListPartialPullRequests(r.ctx, r.pool); err != nil || len(partials) != 0 {
		t.Errorf("after recovery the next pass offers %+v, %v; want no partial rows", partials, err)
	}
	r.wantBothRows(t, "after the healthy recovery", r.issues.own)
	if !r.legacyProved(t) {
		t.Error("the healthy recovery left the delivery unproved")
	}
}

func (r *wholeHistoryRig) storeCutCredit(t *testing.T) {
	t.Helper()
	r.wantCutListStamp(t)
	r.wantHeadState(t, "after the cut list's stamp",
		storedHeadState{read: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
	storeListedDelivery(t, r, &r.issues.bystander)
	if err := ForgetAttributionInputs(r.ctx, r.pool, gadgetsRepo, r.h.number); err != nil {
		t.Fatal(err)
	}
}

func (r *wholeHistoryRig) loseRepositoryID(t *testing.T, project string, recordedElsewhere bool) {
	t.Helper()
	seedProjectRepositoryID(t, r.ctx, r.pool, project, gadgetsRepo, 0)
	if recordedElsewhere {
		seedProjectRepositoryID(t, r.ctx, r.pool, "OTHR", gadgetsRepo, testRepositoryID(gadgetsRepo))
	}
	if _, err := r.pool.Exec(r.ctx, `update project_repository_ids set recorded_at = now() - interval '1 day'`); err != nil {
		t.Fatal(err)
	}
}

func (r *wholeHistoryRig) attributeStoredRows(t *testing.T) {
	t.Helper()
	if _, err := NewAttributor().AttributePullRequests(r.ctx, r.pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatal(err)
	}
}

func (r *wholeHistoryRig) wantWaitingForID(t *testing.T, step string) {
	t.Helper()
	r.wantCredit(t, step, "")
	r.wantHeadState(t, step, storedHeadState{read: true, base: wholeHistoryBase, origin: creditCut})
	if headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).complete {
		t.Errorf("%s: #%d's head row is complete; want it incomplete while a repository id is unknown", step, r.h.number)
	}
}

func (r *wholeHistoryRig) wantProvedDelivery(t *testing.T, step string) {
	t.Helper()
	if stale, proved := deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).stale, r.legacyProved(t); stale || !proved {
		t.Errorf("%s: #%d's delivery inputs are stale %t and proved %t; want them fresh and proved", step, r.h.number, stale, proved)
	}
}

func (r *wholeHistoryRig) wantOneMoveToNobody(t *testing.T, step string, before int) {
	t.Helper()
	appended := attributionEvents(t, r.ctx, r.pool, r.issues.bystander)[before:]
	if len(appended) != 1 {
		t.Fatalf("%s: %s has %d new attribution events, want one", step, r.issues.bystander, len(appended))
	}
	if from, to := creditedTo(appended[0].Payload.From), creditedTo(appended[0].Payload.To); from != r.issues.bystander || to != "" {
		t.Errorf("%s: #%d moved from %q to %q, want from %s to nobody", step, r.h.number, from, to, r.issues.bystander)
	}
}

func (r *wholeHistoryRig) recoverOnceTheIDIsRecorded(t *testing.T) {
	t.Helper()
	seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo))
	r.wantHeadState(t, "once the id is recorded",
		storedHeadState{read: true, offered: true, base: wholeHistoryBase, origin: creditCut})
	r.refresh(t)
	r.wantBothRows(t, "after the refresh with the id recorded", r.issues.own)
}

func storeIssueOfOldOwner(t *testing.T, r *wholeHistoryRig) string {
	t.Helper()
	const issue = "ZZOL-5"
	seedProjectRepository(t, r.ctx, r.pool, "ZZOL", "Old owner", gadgetsRepo)
	if _, err := r.pool.Exec(r.ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'ZZOL', 5, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1)`, issue); err != nil {
		t.Fatal(err)
	}
	return issue
}

func TestACertifiedCutCreditWaitsForQualifiedRepositoryIDs(t *testing.T) {
	t.Parallel()
	const label, laterLabel, latestLabel = "2026-11-28T14:00:00Z", "2026-11-28T15:00:00Z", "2026-11-28T16:00:00Z"
	for _, route := range []struct {
		name     string
		headOnly bool
		read     func(t *testing.T, r *wholeHistoryRig)
	}{
		{name: "backfill", read: func(t *testing.T, r *wholeHistoryRig) { r.legacyBackfill(t) }},
		{name: "partial completion", read: func(t *testing.T, r *wholeHistoryRig) {
			r.legacyExec(t, `update delivery_pull_requests set partial = true where repo = $1 and number = $2`)
			rows, err := historyDeliveryRows(r.ctx, r.pool, gadgetsRepo, r.h.number)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.legacyReconcile().completePartialPullRequests(r.ctx, rows); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "merge completion", read: func(t *testing.T, r *wholeHistoryRig) {
			r.h.setUpdated(label)
			wrote, err := NewAttributor().storeMergedDelivery(r.ctx, noPageWaits{}, silentLog, r.pool, events.NewBroker(), r.client,
				r.settings, r.h.envelope(t, "closed"), r.h.number, nil)
			if err != nil || !wrote {
				t.Fatalf("complete #%d's merge: stored a delivery row %t, %v; want true, nil", r.h.number, wrote, err)
			}
		}},
		{name: "closed event", read: func(t *testing.T, r *wholeHistoryRig) {
			r.h.setUpdated(label)
			r.closed(t, "merge")
		}},
		{name: "refresh", headOnly: true, read: func(t *testing.T, r *wholeHistoryRig) { r.refresh(t) }},
		{name: "labeled event", headOnly: true, read: func(t *testing.T, r *wholeHistoryRig) { r.labeled(t, "label", label) }},
	} {
		for _, recordedElsewhere := range []bool{false, true} {
			holder := "no project has the id"
			if recordedElsewhere {
				holder = "another project has the id"
			}
			t.Run(route.name+"/"+holder, func(t *testing.T) {
				t.Parallel()
				r := newWholeHistoryRig(t, 22621, true)
				r.storeCutCredit(t)
				r.loseRepositoryID(t, "GDGT", recordedElsewhere)
				moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander))
				route.read(t, r)
				r.wantWaitingForID(t, "after the "+route.name)
				if route.headOnly {
					if r.legacyProved(t) {
						t.Errorf("the %s proved the delivery inputs, which only a delivery read proves", route.name)
					}
					r.legacyBackfill(t)
					r.wantWaitingForID(t, "after the backfill")
				}
				r.wantProvedDelivery(t, "after the delivery read")

				for _, later := range []struct {
					name string
					read func()
				}{
					{name: "a later label", read: func() { r.labeled(t, "later-label", laterLabel) }},
					{name: "a second later label", read: func() { r.labeled(t, "latest-label", latestLabel) }},
					{name: "a later refresh", read: func() { r.refresh(t) }},
				} {
					later.read()
					r.wantWaitingForID(t, "after "+later.name)
					r.wantProvedDelivery(t, "after "+later.name)
					if got := r.legacyBackfill(t); got != (historyCallCounts{}) {
						t.Errorf("the backfill after %s made %+v calls, want none", later.name, got)
					}
					r.attributeStoredRows(t)
					r.wantWaitingForID(t, "after "+later.name+" and the stored walk")
				}
				if got := r.calls.compare.Load(); got != 2 {
					t.Errorf("the reads asked for %d comparison pages, want the 2 of one whole read", got)
				}
				r.wantOneMoveToNobody(t, "while the id is unknown", moves)

				r.recoverOnceTheIDIsRecorded(t)
				r.legacyBackfill(t)
				r.attributeStoredRows(t)
				r.wantBothRows(t, "after the recovery and the stored walk", r.issues.own)
				r.wantHeadState(t, "after the recovery and the stored walk",
					storedHeadState{read: true, base: wholeHistoryBase, issue: r.issues.own, origin: creditWhole})
				r.wantProvedDelivery(t, "after the recovery")
			})
		}
	}

	stampedByHand := func(t *testing.T, r *wholeHistoryRig, stamp func(marks int64) error) {
		t.Helper()
		marks, err := unreadMarksMade(r.ctx, r.pool)
		if err != nil {
			t.Fatal(err)
		}
		if err := stamp(marks); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *wholeHistoryRig)
	}{
		{name: "a refresh gives a qualified issue the credit of an old owner without an id", run: func(t *testing.T, r *wholeHistoryRig) {
			r.issues.bystander = storeIssueOfOldOwner(t, r)
			r.h.history = pullRequest300(r.h.number, r.issues.own, r.issues.bystander).history
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "ZZOL", false)
			r.refresh(t)
			r.wantBothRows(t, "after the refresh", r.issues.own)
		}},
		{name: "a backfill gives a qualified issue the credit of an old owner without an id", run: func(t *testing.T, r *wholeHistoryRig) {
			r.issues.bystander = storeIssueOfOldOwner(t, r)
			r.h.history = pullRequest300(r.h.number, r.issues.own, r.issues.bystander).history
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "ZZOL", false)
			r.legacyBackfill(t)
			r.wantBothRows(t, "after the backfill", r.issues.own)
		}},
		{name: "an old owner with an id gives way to an issue without one", run: func(t *testing.T, r *wholeHistoryRig) {
			r.issues.bystander = storeIssueOfOldOwner(t, r)
			r.h.history[279].message = r.issues.bystander + ": do a newer step"
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", false)
			r.refresh(t)
			r.wantWaitingForID(t, "after the refresh")
			r.recoverOnceTheIDIsRecorded(t)
		}},
		{name: "every id is known and the whole history names no issue", run: func(t *testing.T, r *wholeHistoryRig) {
			r.h.history = pullRequest300(r.h.number, "", "").history
			r.h.body = "Follows " + r.issues.bystander
			r.storeCutCredit(t)
			r.h.body = ""
			r.refresh(t)
			r.wantCredit(t, "after the refresh", "")
			if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); !head.complete || !head.read {
				t.Errorf("after the refresh the head is %+v, want it complete and read with no issue", head)
			}
		}},
		{name: "GitHub does not find the pull request", run: func(t *testing.T, r *wholeHistoryRig) {
			gone := failing("pull", 1, http.StatusNotFound)
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", true)
			r.refresh(t)
			r.wantWaitingForID(t, "after the refresh")
			r.h.fail = gone
			r.refresh(t)
			r.wantWaitingForID(t, "after the 404")
			r.h.fail = nil
			r.labeled(t, "label", label)
			r.wantWaitingForID(t, "after the 404 and a label")
			r.h.fail = gone
			r.refresh(t)
			seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo))
			r.wantHeadState(t, "after a 404, once the id is recorded",
				storedHeadState{read: true, offered: true, base: wholeHistoryBase, origin: creditCut})
			r.refresh(t)
			r.wantHeadState(t, "after a 404 with the id recorded",
				storedHeadState{read: true, base: wholeHistoryBase, origin: creditCut})
			r.h.fail = nil
			r.labeled(t, "later-label", laterLabel)
			r.wantBothRows(t, "after a label with the id recorded", r.issues.own)
		}},
		{name: "the merge window stamps an unreadable head", run: func(t *testing.T, r *wholeHistoryRig) {
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", true)
			r.refresh(t)
			stampedByHand(t, r, func(marks int64) error {
				return stampRefusedWindowHead(r.ctx, r.pool, gadgetsRepo, r.h.number, marks, time.Now())
			})
			r.wantWaitingForID(t, "after the window's stamp")
			r.labeled(t, "label", label)
			r.wantWaitingForID(t, "after the window's stamp and a label")
			r.recoverOnceTheIDIsRecorded(t)
		}},
		{name: "a parent's pull request answers unmerged", run: func(t *testing.T, r *wholeHistoryRig) {
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", false)
			r.refresh(t)
			r.legacyExec(t, `update pull_request_heads set read_via = 'octocat/gadgets' where repo = $1 and number = $2`)
			r.legacyExec(t, fmt.Sprintf(`update pull_request_heads set credit_origin = %d where repo = $1 and number = $2`, creditCut))
			due := func() bool {
				t.Helper()
				parents, err := listDueParentPullRequests(r.ctx, r.pool, time.Now().Add(time.Minute), PullRequestHeadBatch)
				if err != nil {
					t.Fatal(err)
				}
				return slices.ContainsFunc(parents, func(head PullRequestHead) bool { return head.Number == r.h.number })
			}
			parent := readHead(t, r.ctx, r.pool, gadgetsRepo, r.h.number).PullRequestHead
			stampedByHand(t, r, func(marks int64) error {
				return stampRefusedParentAnswer(r.ctx, r.pool, parent, "closed", marks, time.Now())
			})
			r.wantWaitingForID(t, "after the parent's stamp")
			if due() {
				t.Error("the parent pass offers the head while its project's repository id is unknown")
			}
			seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo))
			if !due() {
				t.Error("once the id is recorded the parent pass does not offer the head")
			}
		}},
		{name: "GitHub's answer is older than the cut list's", run: func(t *testing.T, r *wholeHistoryRig) {
			r.h.setUpdated("2026-11-28T13:00:00Z")
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", true)
			r.h.setUpdated("2026-11-28T12:30:00Z")
			moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander))
			r.legacyBackfill(t)
			r.wantCredit(t, "after the backfill", r.issues.bystander)
			r.wantHeadState(t, "after the backfill",
				storedHeadState{offered: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
			r.h.setUpdated("2026-11-28T13:00:00Z")
			r.refresh(t)
			r.wantWaitingForID(t, "after a current refresh")
			r.wantOneMoveToNobody(t, "after a current refresh", moves)
			r.legacyBackfill(t)
			r.wantWaitingForID(t, "after a current backfill")
			r.wantProvedDelivery(t, "after a current backfill")
			r.recoverOnceTheIDIsRecorded(t)
		}},
		{name: "a late, older event whose body trailer names an issue without an id", run: func(t *testing.T, r *wholeHistoryRig) {
			old := storeIssueOfOldOwner(t, r)
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "ZZOL", false)
			r.h.body = "Dispatch: " + old
			r.labeled(t, "late", "2026-11-28T10:00:00Z")
			r.wantCredit(t, "after the late event", r.issues.bystander)
			r.wantHeadState(t, "after the late event",
				storedHeadState{offered: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
		}},
		{name: "a mark made during the read is owed another", run: func(t *testing.T, r *wholeHistoryRig) {
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", true)
			var marked atomic.Bool
			r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
				if what == "compare" && page == 2 && marked.CompareAndSwap(false, true) {
					if err := NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{r.h.url()}); err != nil {
						t.Errorf("mark the head during its history read: %v", err)
					}
				}
				return false
			}
			r.refresh(t)
			if !marked.Load() {
				t.Fatal("the refresh did not reach the comparison's page 2")
			}
			r.wantCredit(t, "after the marked refresh", "")
			r.wantHeadState(t, "after the marked refresh", storedHeadState{offered: true, base: wholeHistoryBase, origin: creditCut})
			r.refresh(t)
			r.wantWaitingForID(t, "after the next refresh")
			r.recoverOnceTheIDIsRecorded(t)
		}},
		{name: "a failed delivery read leaves the waiting head read", run: func(t *testing.T, r *wholeHistoryRig) {
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", false)
			r.refresh(t)
			r.wantWaitingForID(t, "after the refresh")
			r.h.fail = failing("compare", 2, http.StatusBadGateway)
			if got := r.legacyBackfill(t); got.compare < 2 {
				t.Fatalf("the backfill made %+v calls, want it to reach the failing comparison page", got)
			}
			r.wantWaitingForID(t, "after the failed backfill")
			r.h.fail = nil
			r.recoverOnceTheIDIsRecorded(t)
		}},
		{name: "a refused delivery read clears the credit and leaves the head waiting", run: func(t *testing.T, r *wholeHistoryRig) {
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", false)
			r.refuseTheWholeHistory()
			if got := r.legacyBackfill(t); got.compare != 1 {
				t.Fatalf("the backfill made %+v calls, want one refused comparison", got)
			}
			r.wantWaitingForID(t, "after the refused backfill")
			r.h.commits, r.h.total = nil, nil
			r.labeled(t, "label", label)
			r.wantWaitingForID(t, "after the refused backfill and a label")
			r.recoverOnceTheIDIsRecorded(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newWholeHistoryRig(t, 22621, true))
		})
	}

	for _, row := range []struct {
		name   string
		origin creditOrigin
		store  func(t *testing.T, r *wholeHistoryRig) string
	}{
		{name: "a credit of unknown origin", store: func(t *testing.T, r *wholeHistoryRig) string {
			r.wantCutListStamp(t)
			r.legacyExec(t, `update pull_request_heads set credit_origin = null where repo = $1 and number = $2`)
			return r.issues.bystander
		}},
		{name: "a direct credit", origin: creditDirect, store: func(t *testing.T, r *wholeHistoryRig) string {
			r.h.retitle(r.issues.own + ": a long history")
			r.refresh(t)
			return r.issues.own
		}},
		{name: "a whole-history credit", origin: creditWhole, store: func(t *testing.T, r *wholeHistoryRig) string {
			r.refresh(t)
			return r.issues.own
		}},
	} {
		t.Run(row.name+" stays while the id is unknown", func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22621, true)
			credited := row.store(t, r)
			wantKept := func(step string) {
				t.Helper()
				r.wantHeadState(t, step, storedHeadState{read: true, base: wholeHistoryBase, issue: credited, origin: row.origin})
				if !headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).complete {
					t.Errorf("%s: #%d's head row is incomplete; want it to keep its complete credit", step, r.h.number)
				}
			}
			wantKept("before the id is lost")
			r.loseRepositoryID(t, "GDGT", false)
			r.refresh(t)
			wantKept("after a refresh")
			r.labeled(t, "label", label)
			wantKept("after a label")
		})
	}
}

func TestTheTextOfAnOlderWholeReadDecidesNoCredit(t *testing.T) {
	t.Parallel()
	const older, stored = "2026-11-28T10:00:00Z", "2026-11-28T12:57:00Z"
	follows := func(issue string) string { return "Follows " + issue }
	withText := func(r *wholeHistoryRig, body, updated string, read func()) {
		current, at := r.h.body, r.h.updatedAt()
		r.h.body = body
		r.h.setUpdated(updated)
		read()
		r.h.body = current
		r.h.setUpdated(at)
	}
	late := func(t *testing.T, r *wholeHistoryRig, delivery, body string, edit func(envelope map[string]string)) {
		t.Helper()
		var envelope map[string]string
		withText(r, body, older, func() { envelope = r.h.envelope(t, "labeled") })
		edit(envelope)
		if _, err := r.intake.handlePullRequestEnvelope(withDeliveryID(r.ctx, delivery), &r.settings, envelope); err != nil {
			t.Fatalf("handle #%d's late label: %v", r.h.number, err)
		}
	}
	lateEvent := func(t *testing.T, r *wholeHistoryRig, body string) {
		t.Helper()
		late(t, r, "late", body, func(map[string]string) {})
	}
	cutBody := func(envelope map[string]string) {
		envelope["body_truncated"] = "true"
		delete(envelope, "body_inputs")
	}
	laggingAnswer := func(t *testing.T, r *wholeHistoryRig, body string) {
		t.Helper()
		withText(r, body, older, func() { r.refresh(t) })
	}
	wantSettled := func(t *testing.T, r *wholeHistoryRig, issue string) {
		t.Helper()
		if got := r.refresh(t); got.compare != 0 {
			t.Errorf("the current refresh made %+v calls, want no comparison: the older read filed the whole keys", got)
		}
		r.wantCredit(t, "after the current refresh", issue)
		r.wantHeadState(t, "after the current refresh", storedHeadState{read: true, base: wholeHistoryBase, issue: issue, origin: creditWhole})
		if !headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).complete {
			t.Errorf("after the current refresh #%d's head row is incomplete", r.h.number)
		}
	}
	for _, route := range []struct {
		name string
		read func(t *testing.T, r *wholeHistoryRig, body string)
	}{
		{name: "a late event", read: lateEvent},
		{name: "a lagging answer", read: laggingAnswer},
	} {
		for _, row := range []struct {
			name          string
			commit        func(t *testing.T, r *wholeHistoryRig) string
			current, held func(r *wholeHistoryRig) string
			old           func(t *testing.T, r *wholeHistoryRig) string
		}{
			{name: "only the old body names an issue",
				current: func(*wholeHistoryRig) string { return "" }, held: func(*wholeHistoryRig) string { return "" },
				old: func(_ *testing.T, r *wholeHistoryRig) string { return follows(r.issues.own) }},
			{name: "the bodies name two issues",
				current: func(r *wholeHistoryRig) string { return follows(r.issues.bystander) },
				held:    func(r *wholeHistoryRig) string { return r.issues.bystander },
				old:     func(_ *testing.T, r *wholeHistoryRig) string { return follows(r.issues.own) }},
			{name: "only the current body names an issue",
				current: func(r *wholeHistoryRig) string { return follows(r.issues.bystander) },
				held:    func(r *wholeHistoryRig) string { return r.issues.bystander },
				old:     func(*testing.T, *wholeHistoryRig) string { return "" }},
			{name: "a commit past the list mentions another issue",
				commit:  func(_ *testing.T, r *wholeHistoryRig) string { return "Work for " + r.issues.own },
				current: func(r *wholeHistoryRig) string { return follows(r.issues.bystander) },
				held:    func(r *wholeHistoryRig) string { return r.issues.bystander },
				old:     func(*testing.T, *wholeHistoryRig) string { return "" }},
			{name: "a commit past the list mentions an issue without an id",
				commit: func(t *testing.T, r *wholeHistoryRig) string {
					issue := storeIssueOfOldOwner(t, r)
					r.loseRepositoryID(t, "ZZOL", false)
					return "Work for " + issue
				},
				current: func(r *wholeHistoryRig) string { return follows(r.issues.bystander) },
				held:    func(r *wholeHistoryRig) string { return r.issues.bystander },
				old:     func(*testing.T, *wholeHistoryRig) string { return "" }},
			{name: "the old body names an issue without an id",
				current: func(r *wholeHistoryRig) string { return follows(r.issues.bystander) },
				held:    func(r *wholeHistoryRig) string { return r.issues.bystander },
				old: func(t *testing.T, r *wholeHistoryRig) string {
					issue := storeIssueOfOldOwner(t, r)
					r.loseRepositoryID(t, "ZZOL", false)
					return follows(issue)
				}},
		} {
			t.Run(route.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				r := newWholeHistoryRig(t, 22641, true)
				r.h.history = pullRequest300(r.h.number, "", "").history
				if row.commit != nil {
					r.h.history[19].message = row.commit(t, r)
				}
				r.h.body = row.current(r)
				held := row.held(r)
				r.readThrough(t, events.NewBroker())
				var credited *string
				if held != "" {
					credited = &held
				}
				storeListedDelivery(t, r, credited)
				r.wantHeadState(t, "before the older read", storedHeadState{read: true, base: wholeHistoryBase, issue: held, origin: creditCut})
				old := row.old(t, r)
				moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.own)) + len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander))

				route.read(t, r, old)
				r.wantCredit(t, "after the older read", held)
				r.wantHeadState(t, "after the older read", storedHeadState{offered: true, base: wholeHistoryBase, issue: held, origin: creditCut})
				if got := r.calls.compare.Load(); got != 2 {
					t.Errorf("the older read asked for %d comparison pages, want the 2 of one whole read", got)
				}
				wantSettled(t, r, held)
				if got := len(attributionEvents(t, r.ctx, r.pool, r.issues.own)) + len(attributionEvents(t, r.ctx, r.pool, r.issues.bystander)); got != moves {
					t.Errorf("the reads appended %d attribution events, want none: the credit never moved", got-moves)
				}
			})
		}
		t.Run(route.name+"/an issue that the old body names is made during the read", func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22641, true)
			r.h.history = pullRequest300(r.h.number, "", "").history
			r.h.body = follows(r.issues.bystander)
			r.wantCutListStamp(t)
			storeListedDelivery(t, r, &r.issues.bystander)
			pause := &pauseAfterQuery{sql: attributionCandidatesQuery, paused: make(chan struct{}), release: make(chan struct{})}
			pause.skip.Store(math.MaxInt32)
			r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
				if what == "compare" && page == 2 {
					pause.skip.Store(0)
				}
				return false
			}
			traced := *r
			traced.pool = storetest.Traced(t, r.pool, pause, nil)
			traced.intake = newIntake(tuningFor(t), nil, traced.pool, deliveryTestLeases(t, r.pool), r.client, events.NewBroker(), nil, NewAttributor())
			read, made := make(chan struct{}), make(chan error, 1)
			go func() {
				select {
				case <-pause.paused:
				case <-read:
					made <- errors.New("the older read ended before its whole history was judged")
					return
				}
				_, err := r.pool.Exec(r.ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
					values ('GDGT-977', 'GDGT', 977, 'GDGT-977', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'GDGT-977')`)
				close(pause.release)
				made <- err
			}()
			route.read(t, &traced, follows("GDGT-977"))
			close(read)
			if err := <-made; err != nil {
				t.Fatalf("make GDGT-977 between the judgement and the write: %v", err)
			}
			r.wantCredit(t, "after the older read", r.issues.bystander)
			r.wantHeadState(t, "after the older read",
				storedHeadState{offered: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
			wantSettled(t, r, r.issues.bystander)
		})
		t.Run(route.name+"/a commit's trailer outranks both bodies", func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22641, false)
			r.h.body = follows(r.issues.bystander)
			r.wantCutListStamp(t)
			storeListedDelivery(t, r, &r.issues.bystander)
			moves := len(attributionEvents(t, r.ctx, r.pool, r.issues.own))
			route.read(t, r, "")
			r.wantBothRows(t, "after the older read", r.issues.own)
			appended := attributionEvents(t, r.ctx, r.pool, r.issues.own)[moves:]
			if len(appended) != 1 || creditedTo(appended[0].Payload.From) != r.issues.bystander || creditedTo(appended[0].Payload.To) != r.issues.own {
				t.Errorf("the older read appended the attribution events %+v, want one move from %s to %s", appended, r.issues.bystander, r.issues.own)
			}
		})
	}
	t.Run("the cut credit is written during a late event's read", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22641, true)
		r.h.history = pullRequest300(r.h.number, "", "").history
		r.h.body = follows(r.issues.bystander)
		storeListedDelivery(t, r, &r.issues.bystander)
		var written atomic.Bool
		r.h.fail = func(_ http.ResponseWriter, _ *http.Request, what string, page int) bool {
			if what == "compare" && page == 2 && written.CompareAndSwap(false, true) {
				if _, _, err := NewAttributor().ReadThroughCommitPulls(r.ctx, r.pool, r.client, events.NewBroker(), gadgetsRepo, r.h.headSHA(), time.Now()); err != nil {
					t.Errorf("read #%d through its head during the event's read: %v", r.h.number, err)
				}
			}
			return false
		}
		lateEvent(t, r, follows(r.issues.own))
		if !written.Load() {
			t.Fatal("the late event did not reach the comparison's page 2")
		}
		r.wantHeadState(t, "after the late event",
			storedHeadState{offered: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
		wantSettled(t, r, r.issues.bystander)
	})
	for _, delivered := range []bool{false, true} {
		t.Run(fmt.Sprintf("a merge completion with a lagging answer runs again, a delivery row stored %t", delivered), func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22641, true)
			r.h.history = pullRequest300(r.h.number, "", "").history
			r.h.body = follows(r.issues.bystander)
			r.wantCutListStamp(t)
			stored := 0
			if delivered {
				storeListedDelivery(t, r, &r.issues.bystander)
				stored = 1
			}
			merge := r.h.envelope(t, "closed")
			complete := func() (bool, error) {
				return NewAttributor().storeMergedDelivery(withDeliveryID(r.ctx, "merge"), noPageWaits{}, silentLog, r.pool, events.NewBroker(), r.client,
					r.settings, merge, r.h.number, nil)
			}
			withText(r, "Dispatch: "+r.issues.own, older, func() {
				if wrote, err := complete(); err == nil || wrote {
					t.Errorf("the completion with a lagging answer stored a delivery row %t, %v; want an error, so that the merge comes again", wrote, err)
				}
			})
			r.wantHeadState(t, "after the lagging completion",
				storedHeadState{offered: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
			if got := count(t, r.ctx, r.pool, `select count(*) from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, r.h.number); got != stored {
				t.Errorf("after the lagging completion #%d has %d delivery rows, want %d", r.h.number, got, stored)
			}
			if wrote, err := complete(); err != nil || !wrote {
				t.Errorf("the merge delivered again stored a delivery row %t, %v; want true, nil", wrote, err)
			}
			r.wantBothRows(t, "after the merge delivered again", r.issues.bystander)
		})
	}
	t.Run("a commit's trailer credits no row that waits for its own body's trailer", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22641, true)
		r.storeCutCredit(t)
		named := storeIssueOfOldOwner(t, r)
		r.loseRepositoryID(t, "ZZOL", false)
		r.h.body = "Dispatch: " + named
		r.labeled(t, "named", "2026-11-28T14:00:00Z")
		r.wantWaitingForID(t, "after the body names an issue without an id")
		seedProjectRepositoryID(t, r.ctx, r.pool, "ZZOL", gadgetsRepo, testRepositoryID(gadgetsRepo))
		lateEvent(t, r, "")
		r.wantCredit(t, "after the late event", "")
		r.wantHeadState(t, "after the late event", storedHeadState{read: true, offered: true, base: wholeHistoryBase, origin: creditCut})
		r.refresh(t)
		r.wantBothRows(t, "after the current refresh", named)
	})
	for _, row := range []struct {
		name string
		edit func(envelope map[string]string)
	}{
		{"whose body was cut", cutBody},
		{"that names no head repository", func(envelope map[string]string) { delete(envelope, "head_repo") }},
		{"whose head repository was deleted", func(envelope map[string]string) {
			delete(envelope, "head_repo")
			envelope["head_repo_deleted"] = "true"
		}},
		{"that carries no repository id", func(envelope map[string]string) {
			delete(envelope, "pull_repository_id")
			delete(envelope, "pull_request_id")
		}},
		{"whose title decides without the commits", func(envelope map[string]string) { envelope["title"] = "GDGT-48: the work" }},
	} {
		t.Run("a late event "+row.name+" owes a read", func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22641, true)
			r.h.history = pullRequest300(r.h.number, "", "").history
			r.h.body = follows(r.issues.bystander)
			r.wantCutListStamp(t)
			storeListedDelivery(t, r, &r.issues.bystander)
			late(t, r, "late", "", row.edit)
			if got := r.calls.compare.Load(); got != 0 {
				t.Errorf("the late event asked for %d comparison pages, want none", got)
			}
			r.wantCredit(t, "after the late event", r.issues.bystander)
			r.wantHeadState(t, "after the late event",
				storedHeadState{offered: true, base: wholeHistoryBase, issue: r.issues.bystander, origin: creditCut})
			r.refresh(t)
			r.wantBothRows(t, "after the current refresh", r.issues.bystander)
		})
	}
	t.Run("an older answer whose commit list fails clears the credit", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22641, true)
		r.h.history = pullRequest300(r.h.number, "", "").history
		r.h.body = follows(r.issues.bystander)
		r.wantCutListStamp(t)
		storeListedDelivery(t, r, &r.issues.bystander)
		withText(r, "", older, func() {
			r.h.fail = failing("list", 1, http.StatusBadGateway)
			r.readThrough(t, events.NewBroker())
			r.h.fail = nil
		})
		r.wantCredit(t, "after the older answer", "")
		r.refresh(t)
		r.wantBothRows(t, "after the current refresh", r.issues.bystander)
	})
	t.Run("an older backfill's cited issue is linked later", func(t *testing.T) {
		t.Parallel()
		const cited = "https://github.com/acme/gadgets/issues/795"
		r := newWholeHistoryRig(t, 22641, false)
		r.h.body = follows(r.issues.bystander)
		r.wantCutListStamp(t)
		storeListedDelivery(t, r, &r.issues.bystander)
		if _, err := r.pool.Exec(r.ctx, `update delivery_pull_requests set attribution_inputs_stale = true where repo = $1 and number = $2`,
			gadgetsRepo, r.h.number); err != nil {
			t.Fatal(err)
		}
		withText(r, "Fixes "+cited, older, func() { r.legacyBackfill(t) })
		r.wantCredit(t, "after the older backfill", r.issues.own)
		if !deliveryReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number).stale {
			t.Errorf("after the older backfill #%d's delivery inputs are fresh, want them stale", r.h.number)
		}
		if _, err := r.pool.Exec(r.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')`, r.unrelated, cited); err != nil {
			t.Fatalf("link %s to the cited issue: %v", r.unrelated, err)
		}
		r.attributeStoredRows(t)
		r.wantCredit(t, "after the stored walk", r.issues.own)
		r.legacyBackfill(t)
		r.wantCredit(t, "after a current backfill", r.issues.own)
		r.wantProvedDelivery(t, "after a current backfill")
	})
	t.Run("late events leave a waiting row as it is", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22641, true)
		r.h.history = pullRequest300(r.h.number, "", "").history
		r.h.body = follows(r.issues.bystander)
		r.storeCutCredit(t)
		r.loseRepositoryID(t, "GDGT", true)
		r.refresh(t)
		r.wantWaitingForID(t, "after the refresh without the id")
		late(t, r, "whole", "", func(map[string]string) {})
		r.wantWaitingForID(t, "after a late event that read the commits")
		late(t, r, "cut", "", cutBody)
		r.wantWaitingForID(t, "after a late event whose body was cut")
		seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo))
		wantSettled(t, r, r.issues.bystander)
	})
	for _, tc := range []struct{ name, updated string }{
		{name: "an event of the row's own second"},
		{name: "a newer event", updated: "2026-11-28T13:00:00Z"},
	} {
		t.Run(tc.name+" leaves a waiting row unread where its commit list fails, and a late one does not", func(t *testing.T) {
			t.Parallel()
			r := newWholeHistoryRig(t, 22641, true)
			r.h.history = pullRequest300(r.h.number, "", "").history
			r.h.body = follows(r.issues.bystander)
			r.storeCutCredit(t)
			r.loseRepositoryID(t, "GDGT", true)
			r.readThrough(t, events.NewBroker())
			r.wantWaitingForID(t, "after the read-through without the id")
			r.h.fail = failing("list", 1, http.StatusBadGateway)
			listed := r.calls.list.Load()
			late(t, r, "late", "", func(map[string]string) {})
			if r.calls.list.Load() == listed {
				t.Fatal("the late event asked for no commit list")
			}
			r.wantWaitingForID(t, "after a late event whose commit list failed")
			r.labeled(t, "current", cmp.Or(tc.updated, r.h.updatedAt()))
			r.wantHeadState(t, "after a current event whose commit list failed", storedHeadState{offered: true, base: wholeHistoryBase, origin: creditCut})
		})
	}
	t.Run("a waiting row takes no credit from stored keys", func(t *testing.T) {
		t.Parallel()
		r := newWholeHistoryRig(t, 22641, true)
		r.h.history = pullRequest300(r.h.number, "", "").history
		r.h.body = follows(r.issues.bystander)
		r.storeCutCredit(t)
		r.loseRepositoryID(t, "GDGT", true)
		r.refresh(t)
		r.wantWaitingForID(t, "after the refresh without the id")
		seedProjectRepositoryID(t, r.ctx, r.pool, "GDGT", gadgetsRepo, testRepositoryID(gadgetsRepo))
		for _, read := range []func(*testing.T, *wholeHistoryRig, string){lateEvent, laggingAnswer} {
			read(t, r, follows(r.issues.own))
			r.wantCredit(t, "after an older read", "")
			r.wantHeadState(t, "after an older read", storedHeadState{read: true, offered: true, base: wholeHistoryBase, origin: creditCut})
		}
		wantSettled(t, r, r.issues.bystander)
	})
}

func TestARefusedHeadOfUnknownCreditCompletesAtItsNextEvent(t *testing.T) {
	t.Parallel()
	r := newWholeHistoryRig(t, 22631, true)
	r.loseRepositoryID(t, "GDGT", true)
	r.h.body = "Follows " + r.issues.own
	r.refuseTheWholeHistory()
	r.labeled(t, "refused", "2026-11-28T14:00:00Z")
	held, err := readHeadCredit(r.ctx, r.pool, gadgetsRepo, r.h.number)
	if err != nil {
		t.Fatal(err)
	}
	rule := readHead(t, r.ctx, r.pool, gadgetsRepo, r.h.number).attributionRule
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || head.complete || !head.read || held.origin != 0 || rule != attributionRuleUncredited {
		t.Fatalf("the refused label left the head %+v with origin %d under rule %d, want no issue, incomplete, read, origin 0 and rule %d",
			head, held.origin, rule, attributionRuleUncredited)
	}
	r.h.commits, r.h.total = nil, nil
	r.labeled(t, "healthy", "2026-11-28T15:00:00Z")
	if head := headReadOf(t, r.ctx, r.pool, gadgetsRepo, r.h.number); head.issue != "" || !head.complete || !head.read {
		t.Errorf("the next label left the head %+v, want it complete and read with no issue", head)
	}
}
