package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

type holdsRequests struct {
	compares, lookups, mints, total int
}

func (r holdsRequests) String() string {
	return fmt.Sprintf("%d compares, %d installation lookups, %d token mints, %d in total", r.compares, r.lookups, r.mints, r.total)
}

func atMostMain(head, main holdsRequests) error {
	if head.compares > main.compares || head.total > main.total {
		return fmt.Errorf("head sent %v, over main's %v", head, main)
	}
	return nil
}

type holdsGitHub struct {
	counter *githubtest.Counter
	key     string
	mu      sync.Mutex
	answer  func(base, head string) (int, string)
}

func newHoldsGitHub(t *testing.T) *holdsGitHub {
	t.Helper()
	g := &holdsGitHub{answer: func(string, string) (int, string) { return http.StatusOK, "behind" }}
	_, g.key = githubtest.Key(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":1,"app_slug":"holds-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_holds","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "per_page=1&page=2" {
			t.Errorf("a compare asked %q, want main's direct page 2 of one commit", r.URL.RawQuery)
		}
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		g.mu.Lock()
		answer := g.answer
		g.mu.Unlock()
		status, said := answer(base, head)
		if status != http.StatusOK {
			if said == "" {
				said = http.StatusText(status)
			}
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, said)
			return
		}
		fmt.Fprintf(w, `{"status":%q}`, said)
	})
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return g
}

func (g *holdsGitHub) answering(answer func(base, head string) (int, string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer = answer
}

func (g *holdsGitHub) client(t *testing.T) *githubapp.Client {
	t.Helper()
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.holds", PEM: g.key}, g.counter.URL())
	if err != nil || client == nil {
		t.Fatalf("the App client: %v", err)
	}
	return client
}

func (g *holdsGitHub) since(n int) holdsRequests {
	var counted holdsRequests
	for _, r := range g.counter.Requests()[n:] {
		counted.total++
		switch {
		case strings.Contains(r.Path, "/compare/"):
			counted.compares++
		case strings.HasSuffix(r.Path, "/installation"):
			counted.lookups++
		case strings.HasSuffix(r.Path, "/access_tokens"):
			counted.mints++
		}
	}
	return counted
}

type holdsStore struct {
	origin                                        *mergewindowtest.Origin
	served                                        *mergewindowtest.StallingOrigin
	worker                                        *conflicts.Client
	workerCalls                                   atomic.Int32
	main, merge, later, beside, unrelated, absent string
}

func newHoldsStore(t *testing.T) *holdsStore {
	t.Helper()
	s := &holdsStore{origin: mergewindowtest.NewOrigin(t)}
	o := s.origin
	work := o.Clone(t)
	s.main = o.SHA("main")
	s.merge = o.Commit(t, work, s.main, "the merge", map[string]string{"merge.txt": "merge\n"})
	s.later = o.Commit(t, work, s.merge, "a result whose history holds the merge", map[string]string{"later.txt": "later\n"})
	s.beside = o.Commit(t, work, s.main, "a result beside the merge", map[string]string{"beside.txt": "beside\n"})
	s.unrelated = o.Git(t, work, "commit-tree", o.Git(t, work, "rev-parse", s.main+"^{tree}"), "-m", "no common history")
	o.Push(t, work, s.unrelated)
	s.absent = o.Commit(t, work, s.merge, "a result the store has not fetched", map[string]string{"absent.txt": "absent\n"})
	s.served = o.ServeStalling(t)
	s.worker = s.workerOver(t, t.TempDir())
	return s
}

func (s *holdsStore) workerOver(t *testing.T, gitDir string) *conflicts.Client {
	t.Helper()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, s.served.URL, 1))
	t.Cleanup(server.Close)
	counted := &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		s.workerCalls.Add(1)
		return server.Client().Transport.RoundTrip(r)
	})}
	return conflicts.NewClient(server.URL, counted)
}

func (s *holdsStore) fetchByTheWindow(t *testing.T, commits ...string) {
	t.Helper()
	before := s.served.Taken()
	pairs := make([]conflicts.ForwardMergePair, len(commits))
	for i, commit := range commits {
		pairs[i] = conflicts.ForwardMergePair{From: s.main, To: commit}
	}
	if _, err := s.worker.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: s.main, Pairs: pairs}); err != nil {
		t.Fatalf("the merge window's own fetch: %v", err)
	}
	if s.served.Taken() == before {
		t.Fatal("the merge window's own fetch took no request of the origin, so the origin's count cannot show a fetch")
	}
}

func keptHold(t *testing.T, pool *store.Pool, repo, commit, merge string) (holds, found bool) {
	t.Helper()
	err := pool.QueryRow(t.Context(), `
		select holds from commit_holds where repo = $1 and commit_sha = $2 and merge_sha = $3
	`, repo, commit, merge).Scan(&holds)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read the kept answer of %s holding %s: %v", commit, merge, err)
	}
	return holds, true
}

type holdsAsk struct {
	answer    delivery.HoldAnswer
	err       error
	requests  holdsRequests
	transport int64
}

func ask(t *testing.T, g *holdsGitHub, s *holdsStore, pool *store.Pool, client *githubapp.Client, worker *conflicts.Client, repo, commit, merge string, readOnly bool) holdsAsk {
	t.Helper()
	before, taken := len(g.counter.Requests()), s.served.Taken()
	answer, err := (&delivery.Branches{}).CommitHolds(t.Context(), pool, client, delivery.NewStoreReads(t.Context(), worker), repo, commit, merge, time.Now(), readOnly)
	return holdsAsk{answer: answer, err: err, requests: g.since(before), transport: s.served.Taken() - taken}
}

// TestCommitHoldsAnswersAPairTheStoreHoldsWithNoGitHubRequest asks each pair the merge window's
// store holds twice, each time through a client with an empty token cache: with the store (head)
// and with no store, main's path. Head sends no request, not even the installation lookup or the
// token mint; main sends both and the compare.
func TestCommitHoldsAnswersAPairTheStoreHoldsWithNoGitHubRequest(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	s.fetchByTheWindow(t, s.later, s.beside, s.unrelated)
	mainPool, headPool := storetest.Open(t).Pool, storetest.Open(t).Pool
	for _, tc := range []struct {
		name, commit, merge string
		status              int
		said                string
		want                delivery.HoldAnswer
	}{
		{"identical", s.merge, s.merge, http.StatusOK, "identical", delivery.Holds},
		{"the result descends from the merge", s.later, s.merge, http.StatusOK, "behind", delivery.Holds},
		{"the merge descends from the result", s.merge, s.later, http.StatusOK, "ahead", delivery.DoesNotHold},
		{"the result is beside the merge", s.beside, s.merge, http.StatusOK, "diverged", delivery.DoesNotHold},
		{"unrelated histories", s.unrelated, s.merge, http.StatusNotFound, "No common ancestor between " + s.unrelated + " and " + s.merge + ".", delivery.DoesNotHold},
	} {
		g.answering(func(string, string) (int, string) { return tc.status, tc.said })
		main := ask(t, g, s, mainPool, g.client(t), nil, "o/r", tc.commit, tc.merge, false)
		calls := s.workerCalls.Load()
		head := ask(t, g, s, headPool, g.client(t), s.worker, "O/r", tc.commit, tc.merge, false)
		if main.answer != tc.want || head.answer != tc.want {
			t.Errorf("%s: main answered %v and head %v, want %v", tc.name, main.answer, head.answer, tc.want)
		}
		if want := (holdsRequests{compares: 1, lookups: 1, mints: 1, total: 3}); main.requests != want {
			t.Errorf("%s: main sent %v, want %v", tc.name, main.requests, want)
		}
		if head.requests != (holdsRequests{}) || head.transport != 0 {
			t.Errorf("%s: head sent %v and %d git transport requests, want none", tc.name, head.requests, head.transport)
		}
		if got := s.workerCalls.Load() - calls; got != 1 {
			t.Errorf("%s: head asked the worker %d times, want once", tc.name, got)
		}
		if err := atMostMain(head.requests, main.requests); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if holds, found := keptHold(t, headPool, "o/r", tc.commit, tc.merge); !found || holdAnswerOfKept(holds) != tc.want {
			t.Errorf("%s: head kept %v, %v for the pair, want %v kept under the lowercased repository", tc.name, holds, found, tc.want)
		}
	}
}

func holdAnswerOfKept(holds bool) delivery.HoldAnswer {
	if holds {
		return delivery.Holds
	}
	return delivery.DoesNotHold
}

// TestCommitHoldsAnswersAResultRecordedBeforeOrAfterItsMerge: a pair forms at the later of its
// two records, and the merge window's own fetches bring its commits in either order. A result
// recorded after its merge holds it; one recorded before its merge, beside it, does not. Once the
// store holds both, either is answered from the store with no request.
func TestCommitHoldsAnswersAResultRecordedBeforeOrAfterItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pair func(s *holdsStore) (first, second string)
		want delivery.HoldAnswer
	}{
		{"result after its merge", func(s *holdsStore) (string, string) { return s.merge, s.later }, delivery.Holds},
		{"result before its merge", func(s *holdsStore) (string, string) { return s.beside, s.merge }, delivery.DoesNotHold},
	} {
		g, s := newHoldsGitHub(t), newHoldsStore(t)
		pool := storetest.Open(t).Pool
		first, second := tc.pair(s)
		s.fetchByTheWindow(t, first)
		s.fetchByTheWindow(t, second)
		result := second
		if tc.want == delivery.DoesNotHold {
			result = first
		}
		head := ask(t, g, s, pool, g.client(t), s.worker, "o/r", result, s.merge, false)
		if head.answer != tc.want || head.requests != (holdsRequests{}) || head.transport != 0 {
			t.Errorf("%s: head answered %v with %v and %d git transport requests, want %v with none", tc.name, head.answer, head.requests, head.transport, tc.want)
		}
	}
}

// TestCommitHoldsAsksMainsOneCompareForAPairTheStoreLacks: where the store lacks a commit of the
// pair, holds no store of the repository, or fails its walk for a missing object, head acquires
// the token as main does and sends main's one compare, and starts no fetch. A later ask, after the
// merge window's own fetch brought the commit, is answered from the store.
func TestCommitHoldsAsksMainsOneCompareForAPairTheStoreLacks(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	s.fetchByTheWindow(t, s.later, s.beside)
	mainWant := holdsRequests{compares: 1, lookups: 1, mints: 1, total: 3}
	check := func(name string, head, main holdsAsk, want delivery.HoldAnswer) {
		t.Helper()
		if head.answer != want || main.answer != want {
			t.Errorf("%s: head answered %v and main %v, want %v", name, head.answer, main.answer, want)
		}
		if main.requests != mainWant || head.requests != main.requests {
			t.Errorf("%s: head sent %v and main %v, want main's %v each", name, head.requests, main.requests, mainWant)
		}
		if head.transport != 0 {
			t.Errorf("%s: head took %d git transport requests, want none: a missing commit waits for the merge window's own fetch", name, head.transport)
		}
		if err := atMostMain(head.requests, main.requests); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	mainPool, headPool := storetest.Open(t).Pool, storetest.Open(t).Pool
	g.answering(func(string, string) (int, string) { return http.StatusOK, "behind" })
	mainAsk := ask(t, g, s, mainPool, g.client(t), nil, "o/r", s.absent, s.merge, false)
	check("the store lacks the result", ask(t, g, s, headPool, g.client(t), s.worker, "o/r", s.absent, s.merge, false), mainAsk, delivery.Holds)
	if holds, found := keptHold(t, headPool, "o/r", s.absent, s.merge); !found || !holds {
		t.Errorf("the compare's answer was kept as %v, %v; want a yes", holds, found)
	}

	mainAsk = ask(t, g, s, mainPool, g.client(t), nil, "o/other", s.later, s.merge, false)
	check("no store of the repository", ask(t, g, s, headPool, g.client(t), s.worker, "o/other", s.later, s.merge, false), mainAsk, delivery.Holds)

	broken := filepath.Join(t.TempDir(), "git")
	brokenStore := filepath.Join(broken, "o", "r")
	if err := os.MkdirAll(filepath.Dir(brokenStore), 0o700); err != nil {
		t.Fatal(err)
	}
	s.origin.Git(t, broken, "init", "--quiet", "--bare", brokenStore)
	for _, sha := range []string{s.later, s.beside} {
		writeCommitObject(t, s.origin, brokenStore, sha)
	}
	g.answering(func(string, string) (int, string) { return http.StatusOK, "diverged" })
	mainAsk = ask(t, g, s, mainPool, g.client(t), nil, "o/r", s.later, s.beside, false)
	check("the walk meets a missing object", ask(t, g, s, headPool, g.client(t), s.workerOver(t, broken), "o/r", s.later, s.beside, false), mainAsk, delivery.DoesNotHold)

	g.answering(func(string, string) (int, string) { return http.StatusBadGateway, "" })
	failed := ask(t, g, s, headPool, g.client(t), s.worker, "o/r", s.absent, s.later, false)
	if failed.answer != delivery.HoldUnknown || failed.requests.compares != 1 || failed.transport != 0 {
		t.Fatalf("a cold ask GitHub failed answered %v with %v and %d git transport requests, want unknown, one compare, no fetch", failed.answer, failed.requests, failed.transport)
	}
	s.fetchByTheWindow(t, s.absent)
	warm := ask(t, g, s, headPool, g.client(t), s.worker, "o/r", s.absent, s.later, false)
	if warm.answer != delivery.DoesNotHold || warm.requests != (holdsRequests{}) || warm.transport != 0 {
		t.Errorf("after the merge window's own fetch the ask answered %v with %v and %d git transport requests, want does not hold with none", warm.answer, warm.requests, warm.transport)
	}
}

func writeCommitObject(t *testing.T, o *mergewindowtest.Origin, store, sha string) {
	t.Helper()
	body := o.Git(t, o.Repository(), "cat-file", "commit", sha)
	write := exec.CommandContext(t.Context(), "git", "-C", store, "hash-object", "-t", "commit", "-w", "--stdin")
	write.Env = o.Environment()
	write.Stdin = bytes.NewReader([]byte(body + "\n"))
	out, err := write.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != sha {
		t.Fatalf("write commit %s into the store: %v\n%s", sha, err, out)
	}
}

// TestCommitHoldsRepeatedFailureSendsOneCompareAnAsk: a compare that fails answers unknown and
// stores nothing, on main and on head, so each ask is a new attempt of one compare; the store is
// never fetched for it.
func TestCommitHoldsRepeatedFailureSendsOneCompareAnAsk(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	s.fetchByTheWindow(t, s.later)
	g.answering(func(string, string) (int, string) { return http.StatusBadGateway, "" })
	run := func(worker *conflicts.Client) (holdsRequests, int64) {
		pool, client := storetest.Open(t).Pool, g.client(t)
		before, taken := len(g.counter.Requests()), s.served.Taken()
		for i := range 3 {
			if got := ask(t, g, s, pool, client, worker, "o/r", s.absent, s.merge, false); got.answer != delivery.HoldUnknown || got.err == nil || got.requests.compares != 1 {
				t.Fatalf("ask %d answered %v, %v with %v; want unknown, the compare's error and one compare", i+1, got.answer, got.err, got.requests)
			}
		}
		if _, found := keptHold(t, pool, "o/r", s.absent, s.merge); found {
			t.Fatal("a failed compare kept an answer, want none")
		}
		return g.since(before), s.served.Taken() - taken
	}
	main, _ := run(nil)
	head, transport := run(s.worker)
	if want := (holdsRequests{compares: 3, lookups: 1, mints: 1, total: 5}); main != want || head != main {
		t.Errorf("three failed asks: head sent %v and main %v, want main's %v each", head, main, want)
	}
	if transport != 0 {
		t.Errorf("three failed asks took %d git transport requests, want none", transport)
	}
}

// TestCommitHoldsAStoredAnswerAsksNeitherGitHubNorTheStore: a pair commit_holds already answers
// costs no request, no token and no git command, on head as on main.
func TestCommitHoldsAStoredAnswerAsksNeitherGitHubNorTheStore(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ('o/r', $1, $2, true, now())
	`, s.absent, s.merge); err != nil {
		t.Fatal(err)
	}
	calls := s.workerCalls.Load()
	for name, worker := range map[string]*conflicts.Client{"main": nil, "head": s.worker} {
		if got := ask(t, g, s, pool, g.client(t), worker, "o/r", s.absent, s.merge, false); got.answer != delivery.Holds || got.requests != (holdsRequests{}) || got.transport != 0 {
			t.Errorf("%s: a stored answer answered %v with %v and %d git transport requests, want holds with none", name, got.answer, got.requests, got.transport)
		}
	}
	if got := s.workerCalls.Load() - calls; got != 0 {
		t.Errorf("a stored answer asked the worker %d times, want none", got)
	}
}

// TestCommitHoldsReadOnlyStoresNothing: a read-only ask answers from the store or from GitHub and
// stores neither answer.
func TestCommitHoldsReadOnlyStoresNothing(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	s.fetchByTheWindow(t, s.later)
	pool := storetest.Open(t).Pool
	warm := ask(t, g, s, pool, g.client(t), s.worker, "o/r", s.later, s.merge, true)
	if warm.answer != delivery.Holds || warm.requests != (holdsRequests{}) {
		t.Errorf("a read-only warm ask answered %v with %v, want holds with no request", warm.answer, warm.requests)
	}
	cold := ask(t, g, s, pool, g.client(t), s.worker, "o/r", s.absent, s.merge, true)
	if cold.answer != delivery.Holds || cold.requests.compares != 1 {
		t.Errorf("a read-only cold ask answered %v with %v, want holds with one compare", cold.answer, cold.requests)
	}
	for _, commit := range []string{s.later, s.absent} {
		if _, found := keptHold(t, pool, "o/r", commit, s.merge); found {
			t.Errorf("a read-only ask kept an answer for %s, want none", commit)
		}
	}
}

// TestCommitHoldsRequestBoundCatchesAPlantedExcess is the control of the bound the tests above
// check: a cold ask that sends a second compare is over main's compares, and a warm ask that
// acquires a token is over main's total where main's token was live. Each unplanted ask passes.
func TestCommitHoldsRequestBoundCatchesAPlantedExcess(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	s.fetchByTheWindow(t, s.later)
	pool := storetest.Open(t).Pool
	live := g.client(t)
	if _, err := live.RepositoryToken(t.Context(), "o", "r"); err != nil {
		t.Fatal(err)
	}
	measure := func(worker *conflicts.Client, commit string, plant func(context.Context) error) holdsRequests {
		t.Helper()
		before := len(g.counter.Requests())
		if _, err := (&delivery.Branches{}).CommitHolds(t.Context(), pool, live, delivery.NewStoreReads(t.Context(), worker), "o/r", commit, s.merge, time.Now(), true); err != nil {
			t.Fatal(err)
		}
		if plant != nil {
			if err := plant(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		return g.since(before)
	}
	for _, tc := range []struct {
		name, commit string
		plant        func(context.Context) error
	}{
		{"a cold ask that sends a second compare", s.absent, func(ctx context.Context) error {
			token, err := live.RepositoryToken(ctx, "o", "r")
			if err == nil {
				_, err = live.CommitOnBranch(ctx, token, "o", "r", s.absent, s.merge)
			}
			return err
		}},
		{"a warm ask that acquires a token", s.later, func(ctx context.Context) error {
			_, err := g.client(t).RepositoryToken(ctx, "o", "r")
			return err
		}},
	} {
		main := measure(nil, tc.commit, nil)
		if want := (holdsRequests{compares: 1, total: 1}); main != want {
			t.Fatalf("%s: main with a live token sent %v, want %v", tc.name, main, want)
		}
		if err := atMostMain(measure(s.worker, tc.commit, nil), main); err != nil {
			t.Errorf("%s, unplanted: %v", tc.name, err)
		}
		if err := atMostMain(measure(s.worker, tc.commit, tc.plant), main); err == nil {
			t.Errorf("%s: the bound passed an ask over main's %v", tc.name, main)
		}
	}
}

// TestCommitHoldsAWorkerThatCannotAnswerSendsMainsRequests: an older worker with no ancestry
// route, a worker that fails, and a worker whose answer is no ancestry answer for the pair each
// leave the ask on main's path, with main's requests and main's answer, which is kept.
func TestCommitHoldsAWorkerThatCannotAnswerSendsMainsRequests(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	main := ask(t, g, s, storetest.Open(t).Pool, g.client(t), nil, "o/r", s.later, s.merge, false)
	if main.answer != delivery.Holds || main.requests != (holdsRequests{compares: 1, lookups: 1, mints: 1, total: 3}) {
		t.Fatalf("main answered %v with %v, want holds with one compare, lookup and mint", main.answer, main.requests)
	}
	answering := func(answer func(req conflicts.AncestryRequest) map[string]string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req conflicts.AncestryRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(answer(req))
		}
	}
	for _, tc := range []struct {
		name  string
		serve http.HandlerFunc
	}{
		{"an older worker with no ancestry route", http.NotFound},
		{"a worker that fails", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the worker failed", http.StatusInternalServerError)
		}},
		{"a worker that answers an unknown status", answering(func(req conflicts.AncestryRequest) map[string]string {
			return map[string]string{"repo": req.Repo, "ancestor": req.Ancestor, "commit": req.Commit, "status": "maybe"}
		})},
		{"a worker that answers for another pair", answering(func(req conflicts.AncestryRequest) map[string]string {
			return map[string]string{"repo": req.Repo, "ancestor": req.Commit, "commit": req.Ancestor, "status": "does_not_hold"}
		})},
	} {
		server := httptest.NewServer(tc.serve)
		t.Cleanup(server.Close)
		pool := storetest.Open(t).Pool
		head := ask(t, g, s, pool, g.client(t), conflicts.NewClient(server.URL, server.Client()), "o/r", s.later, s.merge, false)
		if head.answer != main.answer || head.requests != main.requests || head.transport != 0 {
			t.Errorf("%s: head answered %v with %v and %d git transport requests, want main's %v with %v", tc.name, head.answer, head.requests, head.transport, main.answer, main.requests)
		}
		if holds, found := keptHold(t, pool, "o/r", s.later, s.merge); !found || !holds {
			t.Errorf("%s: kept %v, %v, want main's yes kept", tc.name, holds, found)
		}
	}
}

// TestStoreReadsSpendOneBudgetOfWaitingForTheWorkerPerRequest asks six pairs under one request's
// budget, as a close or a results read asks its pairs. A hung worker is waited for once and a busy
// one not at all: that ask ends the budget, so each later pair goes to GitHub at once. A worker that
// answers slowly is waited for until the waits sum to the budget, and no longer. The budget a request
// context carries holds for every StoreReads made under it, as for the check reads of each attempt
// of a close. Each sends main's requests. A store that answers missing ends nothing: the next pair,
// which the store holds, is answered from it. The control makes new store reads for each pair with
// no request budget and counts six asks of a busy worker.
func TestStoreReadsSpendOneBudgetOfWaitingForTheWorkerPerRequest(t *testing.T) {
	t.Parallel()
	g, s := newHoldsGitHub(t), newHoldsStore(t)
	pool := storetest.Open(t).Pool
	commits := []string{s.later, s.beside, s.unrelated, s.absent, s.later, s.beside}
	sixAsks := func(reads func() *delivery.StoreReads) (holdsRequests, time.Duration) {
		t.Helper()
		client := g.client(t)
		before, started := len(g.counter.Requests()), time.Now()
		for _, commit := range commits {
			if _, err := (&delivery.Branches{}).CommitHolds(t.Context(), pool, client, reads(), "o/r", commit, s.merge, time.Now(), true); err != nil {
				t.Fatal(err)
			}
		}
		return g.since(before), time.Since(started)
	}
	main, _ := sixAsks(func() *delivery.StoreReads { return nil })
	if want := (holdsRequests{compares: len(commits), lookups: 1, mints: 1, total: len(commits) + 2}); main != want {
		t.Fatalf("main sent %v, want %v", main, want)
	}
	var asked atomic.Int32
	release := make(chan struct{})
	answer := func(w http.ResponseWriter, r *http.Request, status conflicts.AncestryStatus) {
		var req conflicts.AncestryRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"repo": req.Repo, "ancestor": req.Ancestor, "commit": req.Commit, "status": string(status)})
	}
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(hung.Close)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		select {
		case <-r.Context().Done():
			return
		case <-release:
			return
		case <-time.After(2 * time.Second):
		}
		answer(w, r, conflicts.AncestryMissing)
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	busy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		answer(w, r, conflicts.AncestryBusy)
	}))
	t.Cleanup(busy.Close)
	oneReads := func(worker *conflicts.Client) func() *delivery.StoreReads {
		shared := delivery.NewStoreReads(t.Context(), worker)
		return func() *delivery.StoreReads { return shared }
	}
	for _, tc := range []struct {
		name               string
		server             *httptest.Server
		reads              func(worker *conflicts.Client) func() *delivery.StoreReads
		minAsked, maxAsked int32
		within             time.Duration
	}{
		{"a hung worker", hung, oneReads, 1, 1, 9 * time.Second},
		{"a worker that answers missing after 2s", slow, oneReads, 2, 3, 9 * time.Second},
		{"a busy worker", busy, oneReads, 1, 1, 5 * time.Second},
		{"a busy worker asked through new store reads for each pair under one request's budget", busy, func(worker *conflicts.Client) func() *delivery.StoreReads {
			request := delivery.WithStoreReadBudget(t.Context())
			return func() *delivery.StoreReads {
				return delivery.NewStoreReads(delivery.WithStoreReadBudget(request), worker)
			}
		}, 1, 1, 5 * time.Second},
		{"the control: a busy worker asked through new store reads for each pair with no request budget", busy, func(worker *conflicts.Client) func() *delivery.StoreReads {
			return func() *delivery.StoreReads { return delivery.NewStoreReads(t.Context(), worker) }
		}, int32(len(commits)), int32(len(commits)), 5 * time.Second},
	} {
		asked.Store(0)
		head, took := sixAsks(tc.reads(conflicts.NewClient(tc.server.URL, tc.server.Client())))
		got := asked.Load()
		t.Logf("%s: six asks took %s, asked the worker %d times and sent %v", tc.name, took.Round(time.Millisecond), got, head)
		if head != main {
			t.Errorf("%s: head sent %v, want main's %v", tc.name, head, main)
		}
		if got < tc.minAsked || got > tc.maxAsked {
			t.Errorf("%s: the worker was asked %d times, want %d to %d", tc.name, got, tc.minAsked, tc.maxAsked)
		}
		if took >= tc.within {
			t.Errorf("%s: six asks took %s, want under %s", tc.name, took, tc.within)
		}
	}
	s.fetchByTheWindow(t, s.later)
	reads := delivery.NewStoreReads(t.Context(), s.worker)
	missing := askThrough(t, g, s, pool, reads, s.absent)
	held := askThrough(t, g, s, pool, reads, s.later)
	if missing.requests.compares != 1 || held.requests != (holdsRequests{}) || held.answer != delivery.Holds {
		t.Errorf("after a missing answer the request sent %v, then %v for a pair the store holds and answered %v; want the store's holds with no request",
			missing.requests, held.requests, held.answer)
	}
}

func askThrough(t *testing.T, g *holdsGitHub, s *holdsStore, pool *store.Pool, reads *delivery.StoreReads, commit string) holdsAsk {
	t.Helper()
	before, taken := len(g.counter.Requests()), s.served.Taken()
	answer, err := (&delivery.Branches{}).CommitHolds(t.Context(), pool, g.client(t), reads, "o/r", commit, s.merge, time.Now(), true)
	return holdsAsk{answer: answer, err: err, requests: g.since(before), transport: s.served.Taken() - taken}
}
