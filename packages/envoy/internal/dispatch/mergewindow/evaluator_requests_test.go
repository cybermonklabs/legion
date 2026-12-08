package mergewindow_test

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// seenRequest is one HTTP request the recorder saw reach the fake GitHub: its method, the path
// GitHub answered it at, the credential it carried, and the status GitHub answered.
type seenRequest struct {
	method, path, token string
	status              int
}

// requestRecorder is the transport of the evaluator's own client. It records every request the
// fake GitHub receives, whatever context made it, so the test reads what GitHub saw rather than
// what the evaluator says it counted.
type requestRecorder struct {
	mu   sync.Mutex
	seen []seenRequest
}

func (r *requestRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	seen := seenRequest{method: request.Method, path: request.URL.EscapedPath(),
		token: strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")}
	if response != nil {
		seen.status = response.StatusCode
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, seen)
	return response, err
}

// requests is every request recorded so far.
func (r *requestRecorder) requests() []seenRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

// loggedRequestCount is one entry of a pass log's `requests` field, read back as the log carries
// it. The evaluator and reconcile use the same fields.
type loggedRequestCount struct {
	Endpoint     string `json:"endpoint"`
	Repository   string `json:"repository"`
	Installation string `json:"installation"`
	Answer       int    `json:"answer"`
	Count        int    `json:"count"`
}

// githubEndpoint names the evaluator routes the fake GitHub receives, without object names.
func githubEndpoint(path string) (template string, installation int64) {
	const repo = "/repos/{owner}/{repo}"
	switch {
	case path == "/app":
		return "/app", 0
	case path == "/graphql":
		return "/graphql", 0
	case path == "/repos/"+mergewindowtest.Repo:
		return repo, 0
	case path == "/repos/"+mergewindowtest.Repo+"/check-runs":
		return repo + "/check-runs", 0
	case strings.HasPrefix(path, "/repos/"+mergewindowtest.Repo+"/check-runs/"):
		return repo + "/check-runs/{id}", 0
	case strings.HasPrefix(path, "/repos/"+mergewindowtest.Repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		return repo + "/commits/{ref}/check-runs", 0
	}
	if rest, ok := strings.CutPrefix(path, "/app/installations/"); ok {
		id, suffix, _ := strings.Cut(rest, "/")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			switch suffix {
			case "access_tokens":
				return "/app/installations/{installation}/access_tokens", n
			case "":
				return "/app/installations/{installation}", n
			}
		}
	}
	if strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/installation") && strings.Count(path, "/") == 4 {
		return "/repos/{owner}/{repo}/installation", 0
	}
	return "/{other}", 0
}

// countsOf is what the pass log must hold for the requests the recorder saw: one entry per
// endpoint, repository, App installation and answer, with the number of requests of that key, in
// the order the evaluator writes them. A request that carries a token the fake minted is of the
// fake's one installation, 1; one that carries the App's own JWT names none.
func countsOf(gh *mergewindowtest.GitHub, seen []seenRequest) []loggedRequestCount {
	totals := map[loggedRequestCount]int{}
	for _, request := range seen {
		endpoint, installation := githubEndpoint(request.path)
		if installation == 0 && gh.Minted(request.token) {
			installation = 1
		}
		key := loggedRequestCount{Endpoint: request.method + " " + endpoint, Repository: mergewindowtest.Repo, Answer: request.status}
		if installation != 0 {
			key.Installation = strconv.FormatInt(installation, 10)
		}
		totals[key]++
	}
	counts := make([]loggedRequestCount, 0, len(totals))
	for key, count := range totals {
		key.Count = count
		counts = append(counts, key)
	}
	slices.SortFunc(counts, func(a, b loggedRequestCount) int {
		return cmp.Or(cmp.Compare(a.Endpoint, b.Endpoint), cmp.Compare(a.Repository, b.Repository),
			cmp.Compare(a.Installation, b.Installation), cmp.Compare(a.Answer, b.Answer))
	})
	return counts
}

// Each pass counts every GitHub request it makes, by endpoint, repository, App installation and
// answer (dispatch://INFRA-6534/spec#b-r-rate-first), and logs them on every return once it may
// call GitHub: its token mints, the App identity read, the check-run reads and the check-run
// writes, the one GitHub refuses among them, and the reads of a check-token mint that fails.
func TestEvaluatorPassCountsEachRequest(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		name string
		// arrange readies the window before the measured pass.
		arrange func(x *pair)
		// kinds are the requests the measured pass must make: a count of nothing matches a log of
		// nothing, so a pass that made none of them proves nothing.
		kinds []string
		// noChecksWrite is whether the measured pass's check-token mint fails because the App
		// lacks Checks write (githubapp.ErrNoChecksWrite), which its one error line says.
		noChecksWrite bool
	}{
		{
			name: "posts, one of them refused",
			arrange: func(x *pair) {
				h := x.h
				h.Approve(2, x.q)
				// A create whose answer is lost leaves an unresolved write, so the measured pass
				// reads the App's identity and the head's check runs before it writes anything.
				h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", LoseResponse: true})
				h.Pass()
				// Q at a new head gives the measured pass a create GitHub takes beside the one
				// it refuses.
				q2 := h.Commit(x.q, "q edits s again", map[string]string{"s.txt": "q2\n"})
				h.Push(2, q2)
				h.Settle(2, q2)
				h.Approve(2, q2)
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusUnprocessableEntity, 1)
			},
			kinds: []string{"token mint", "App identity read", "check-run read",
				"check-run write GitHub took", "check-run write GitHub refused"},
		},
		{
			name: "conflict-merge account read",
			arrange: func(x *pair) {
				h := x.h
				o := h.Origin
				work := o.Clone(t)
				base := o.Commit(t, work, x.base, "base edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
				mine := o.Commit(t, work, x.base, "head edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
				resolved := mergeWithEdits(t, o, work, mine, map[string]string{"s.txt": body("s", map[int]string{5: "s5 resolved"})}, "resolve base merge", mine, base)
				h.GitHub.SetCommitAccounts(resolved, "bob", "carol")
				h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
					s := window(pull(1, issueRank(2, "ACME", "A"), atHead(resolved)))
					s.BaseSHA, s.PullRequests[0].FirstApproved = base, mine
					return s, nil
				}
			},
			kinds: []string{"token mint", "commit account read", "check-run write GitHub took"},
		},
		{
			name: "an App without Checks write",
			arrange: func(x *pair) {
				x.h.Approve(2, x.q)
				x.h.GitHub.SetChecksPermission("read")
			},
			// The installation's answer carries its grant, which the client keeps
			// (githubapp.Client.installation), so a cold mint reads the grant from there.
			kinds:         []string{"installation read"},
			noChecksWrite: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newPair(t)
			h := x.h
			row.arrange(x)

			var logged logtest.Buffer
			recorder := &requestRecorder{}
			// Another process's evaluator of the same window, holding none of the setup's
			// tokens or grants, so the measured pass mints its own and the recorder sees every
			// request that pass makes.
			counted := replica(h.Evaluator)
			counted.Log = slog.New(slog.NewJSONHandler(&logged, nil))
			counted.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: recorder}))
			counted.Pass(t.Context())

			seen := recorder.requests()
			kinds := map[string]bool{}
			for _, request := range seen {
				switch {
				case strings.HasSuffix(request.path, "/access_tokens"):
					kinds["token mint"] = true
				case request.method == http.MethodGet && request.path == "/repos/"+mergewindowtest.Repo+"/installation":
					kinds["installation read"] = true
				case request.path == "/app":
					kinds["App identity read"] = true
				case request.path == "/graphql":
					kinds["commit account read"] = true
				case request.method == http.MethodGet && strings.HasSuffix(request.path, "/check-runs"):
					kinds["check-run read"] = true
				case request.method == http.MethodPost && request.status == http.StatusCreated:
					kinds["check-run write GitHub took"] = true
				case request.method == http.MethodPost && request.status == http.StatusUnprocessableEntity:
					kinds["check-run write GitHub refused"] = true
				}
			}
			for _, kind := range row.kinds {
				if !kinds[kind] {
					t.Fatalf("the pass made no %s, so its counts prove nothing; GitHub saw %+v", kind, seen)
				}
			}

			var passLines []map[string]any
			var noChecksWrite int
			for _, record := range logtest.JSONLines(t, logged.String()) {
				if record["msg"] == "dispatch: merge window pass" {
					passLines = append(passLines, record)
				}
				if record["level"] == "ERROR" && record["permission"] == "checks" {
					noChecksWrite++
				}
			}
			want := 0
			if row.noChecksWrite {
				want = 1
			}
			if noChecksWrite != want {
				t.Fatalf("logged %d errors naming the Checks permission, want %d:\n%s", noChecksWrite, want, logged.String())
			}
			if len(passLines) != 1 {
				t.Fatalf("the pass logged %d pass lines, want one:\n%s", len(passLines), logged.String())
			}
			requests, ok := passLines[0]["requests"].([]any)
			if !ok {
				t.Fatalf("the pass log has no requests array: %+v", passLines[0])
			}
			got := make([]loggedRequestCount, 0, len(requests))
			var total int
			for _, request := range requests {
				entry := request.(map[string]any)
				count := int(entry["count"].(float64))
				total += count
				got = append(got, loggedRequestCount{
					Endpoint: entry["endpoint"].(string), Repository: entry["repository"].(string),
					Installation: entry["installation"].(string), Answer: int(entry["answer"].(float64)), Count: count,
				})
			}
			if total != len(seen) {
				t.Errorf("the pass counted %d requests, GitHub received %d", total, len(seen))
			}
			if want := countsOf(h.GitHub, seen); !slices.Equal(got, want) {
				t.Errorf("the pass's request counts:\n got %+v\nwant %+v\nGitHub received %+v", got, want, seen)
			}
		})
	}
}
