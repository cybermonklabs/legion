package mergewindow_test

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/logtest"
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
// it. Its fields are the reconcile's (delivery.windowRequestCount), which the evaluator's
// mergewindow.requestCount matches.
type loggedRequestCount struct {
	Endpoint     string `json:"endpoint"`
	Repository   string `json:"repository"`
	Installation string `json:"installation"`
	Answer       int    `json:"answer"`
	Count        int    `json:"count"`
}

// githubEndpoint is the endpoint template githubapp reports for path (githubapp.requestEndpoint)
// over the routes a pass of the evaluator uses, and the installation the path itself names: the
// token mint and the repository's installation lookup are named routes, and the App identity
// read, the repository lookup and the check-run reads and writes are `/{other}`.
func githubEndpoint(path string) (template string, installation int64) {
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

			var passLines []string
			var noChecksWrite int
			for line := range strings.Lines(logged.String()) {
				var record map[string]any
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatalf("a log line that is no JSON: %q", line)
				}
				if record["msg"] == "dispatch: merge window pass" {
					passLines = append(passLines, line)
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
			var record struct {
				Requests []loggedRequestCount `json:"requests"`
			}
			if err := json.Unmarshal([]byte(passLines[0]), &record); err != nil {
				t.Fatalf("the pass log line is no JSON: %v\n%s", err, passLines[0])
			}
			var total int
			for _, entry := range record.Requests {
				total += entry.Count
			}
			if total != len(seen) {
				t.Errorf("the pass counted %d requests, GitHub received %d", total, len(seen))
			}
			if want := countsOf(h.GitHub, seen); !slices.Equal(record.Requests, want) {
				t.Errorf("the pass's request counts:\n got %+v\nwant %+v\nGitHub received %+v", record.Requests, want, seen)
			}
		})
	}
}
