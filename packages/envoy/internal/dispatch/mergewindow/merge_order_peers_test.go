package mergewindow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// peerRepo is the second repository named to the window in TestMergeOrderPassLoadsPeers.
const peerRepo = "o/peer"

// passLog is what one evaluator's pass did, in order: each load of a repository's snapshot
// ("load <repo>"), each read of o/peer GitHub answers before it mints a token scoped to it
// ("scope o/peer", githubapp's repositoryScopedToken), each question about forward merges the
// conflict worker took ("carry <repo>"), each conflict request ("ask <repo>"), and each check run
// the pass creates ("post <repo>"), once every repository of its installation is judged.
type passLog struct {
	mu       sync.Mutex
	entries  []string
	forwards []conflicts.ForwardMergeRequest
}

func (l *passLog) add(entry string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, entry)
}

func (l *passLog) read() ([]string, []conflicts.ForwardMergeRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.entries), slices.Clone(l.forwards)
}

// RoundTrip is the transport of the evaluator's GitHub client: it logs each read of o/peer, which
// a mint of a token scoped to it makes first, and each check run created.
func (l *passLog) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodGet && request.URL.Path == "/repos/"+peerRepo {
		l.add("scope " + peerRepo)
	}
	if repo, ok := strings.CutSuffix(strings.TrimPrefix(request.URL.Path, "/repos/"), "/check-runs"); ok && request.Method == http.MethodPost {
		l.add("post " + repo)
	}
	return http.DefaultTransport.RoundTrip(request)
}

// serve is a conflict worker that logs each request and answers every forward-merge pair a
// forward merge of the base alone and every conflict question clean.
func (l *passLog) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/forward-merges":
		var request conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		l.mu.Lock()
		l.entries = append(l.entries, "carry "+request.Repo)
		l.forwards = append(l.forwards, request)
		l.mu.Unlock()
		response := conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{}}
		for _, pair := range request.Pairs {
			response.Answers = append(response.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true})
		}
		_ = json.NewEncoder(w).Encode(response)
	case "/v1/conflicts":
		var request conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		l.add("ask " + request.Repo)
		response := conflicts.Response{Answers: []conflicts.Answer{}}
		for _, question := range request.Questions {
			response.Answers = append(response.Answers, conflicts.Answer{Question: question, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(response)
	default:
		http.Error(w, "no such route", http.StatusNotFound)
	}
}

// TestMergeOrderPassLoadsPeers: a pass loads each repository named to the window once, before any
// repository's pass judges, and a repository's pass reads from those loads the snapshot of each
// other repository that holds an open pull request of an issue on an order path into its own
// issues. It prepares that peer's approval carry, with a fetch token of the peer's own, before
// asking its own conflict questions. Check tokens are minted first to group installations.
// With no order path into its issues (an order out of them alone, or none), or with one only from
// an issue that has no open pull request yet, it keeps no peer and prepares no peer's carry before
// its own questions, and no repository is loaded again.
// Negative control: a pass that keeps no peer prepares no carry of o/peer before o/r's conflict
// questions in the first row, one that keeps a peer for an order out of its issues prepares one
// in the second, and a pass that loads a peer in each repository's pass loads o/peer twice in the
// first and the last.
func TestMergeOrderPassLoadsPeers(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// orders is o/r's merge order: its pull request's issue is ACME-1, and o/peer's pull
		// request's is ACME-2.
		orders    map[string]mergewindow.MergeOrder
		peerLoads int
		// lends is whether o/peer lends o/r rank, so o/r's pass prepares o/peer's carry.
		lends bool
	}{
		{"a dependent's pull request in another repository", map[string]mergewindow.MergeOrder{
			"ACME-1": {Known: true, Project: "ACME"},
			"ACME-2": {Known: true, After: []string{"ACME-1"}, Project: "ACME"},
		}, 1, true},
		{"a predecessor's pull request in another repository", map[string]mergewindow.MergeOrder{
			"ACME-1": {Known: true, After: []string{"ACME-2"}, Project: "ACME"},
			"ACME-2": {Known: true, Project: "ACME"},
		}, 1, false},
		{"no merge order", nil, 1, false},
		{"a dependent with no open pull request yet", map[string]mergewindow.MergeOrder{
			"ACME-1": {Known: true, Project: "ACME"},
			"ACME-3": {Known: true, After: []string{"ACME-1"}, Project: "ACME"},
		}, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			log := &passLog{}
			worker := httptest.NewServer(http.HandlerFunc(log.serve))
			t.Cleanup(worker.Close)
			p := 2
			head1, head7, approved7 := strings.Repeat("1", 40), strings.Repeat("7", 40), strings.Repeat("a", 40)
			pull := func(number int, head, approved, issue string) mergewindow.PullRequest {
				return mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, HeadRef: "branch-" + issue, BaseRef: "main",
					Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: approved}}, StackKnown: true,
					Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue, Project: "ACME", Priority: &p, BoardRank: issue}}
			}
			h.Evaluator.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: log}))
			h.Evaluator.Worker = conflicts.NewClient(worker.URL, worker.Client())
			h.Evaluator.Repos = []string{mergewindowtest.Repo, peerRepo}
			h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
				log.add("load " + repo)
				if repo == peerRepo {
					// ACME-2's pull request, approved at a commit its head only merges the base into.
					return mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "peer-base",
						PullRequests: []mergewindow.PullRequest{pull(7, head7, approved7, "ACME-2")}}, nil
				}
				// A lower-ranked request makes o/r ask a conflict question, marking when its
				// judgement reads the ranks that a peer's approval carry can change.
				otherHead := strings.Repeat("4", 40)
				other := pull(4, otherHead, otherHead, "")
				other.Rank = mergewindow.DeliveryRank{Known: true}
				return mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: "base",
					PullRequests: []mergewindow.PullRequest{pull(1, head1, head1, "ACME-1"), other}, MergeOrders: row.orders}, nil
			}
			h.Pass()

			entries, forwards := log.read()
			loads := 0
			for _, entry := range entries {
				if entry == "load "+peerRepo {
					loads++
				}
			}
			if loads != row.peerLoads {
				t.Fatalf("the pass loaded %s %d times, want %d: %q", peerRepo, loads, row.peerLoads, entries)
			}
			if !row.lends {
				// After the installation check-token mints, o/r asks its own questions
				// before o/peer's judgement mints its contents token and asks its carry.
				if want := []string{"load " + mergewindowtest.Repo, "load " + peerRepo, "scope " + peerRepo, "ask " + mergewindowtest.Repo, "scope " + peerRepo, "carry " + peerRepo, "post " + mergewindowtest.Repo}; len(entries) < len(want) || !slices.Equal(entries[:len(want)], want) {
					t.Fatalf("the pass did %q, want it to begin %q", entries, want)
				}
				return
			}
			// After the installation check-token mints, o/r reads o/peer from the pass's
			// loads, mints a contents token scoped to it and asks its approval carry before
			// asking its own conflict questions. o/peer's own judgement then reuses both.
			want := []string{"load " + mergewindowtest.Repo, "load " + peerRepo, "scope " + peerRepo, "scope " + peerRepo, "carry " + peerRepo, "ask " + mergewindowtest.Repo, "post " + mergewindowtest.Repo}
			if len(entries) < len(want) || !slices.Equal(entries[:len(want)], want) {
				t.Fatalf("the pass did %q, want it to begin %q", entries, want)
			}
			carry := forwards[0]
			if carry.Base != "peer-base" || !slices.Equal(carry.Pairs, []conflicts.ForwardMergePair{{From: approved7, To: head7}}) {
				t.Fatalf("o/r's pass asked %+v about o/peer, want %s to %s over peer-base", carry, approved7, head7)
			}
			if carry.FetchToken == "" || !h.GitHub.Minted(carry.FetchToken) || strings.Contains(carry.FetchToken, "checks") {
				t.Fatalf("o/r's pass asked about o/peer with the token %q, want a contents token the App minted", carry.FetchToken)
			}
		})
	}
}
