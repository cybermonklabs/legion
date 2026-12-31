//go:build testhooks

package delivery_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type forwardMergeGitHubOptions struct {
	baseSHA             string
	defaultBranch       string
	mintedToken         string
	missingInstallation bool
	missingBranch       bool
	gitHubMergeable     bool
	branches            map[string]string
	commits             []string
	record              func(*http.Request)
}

func forwardMergeGitHub(t *testing.T, opts forwardMergeGitHubOptions) (string, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var branchReads atomic.Int32
	var pullsReads atomic.Int32
	upstream := githubtest.Server(t, githubtest.Spec{Record: opts.record, Handle: func(w http.ResponseWriter, r *http.Request) {
		branch, isBranch := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/git/ref/heads/")
		commit, isCommit := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/commits/")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/installation":
			if opts.missingInstallation {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","metadata":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
			var req struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode access token request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			if len(req.RepositoryIDs) == 0 {
				fmt.Fprintf(w, `{"token":"ghs_install_read","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`, expires)
				return
			}
			fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":11,"full_name":"acme/widgets"}]}`,
				opts.mintedToken, expires)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			fmt.Fprintf(w, `{"id":11,"full_name":"acme/widgets","default_branch":%q}`, cmp.Or(opts.defaultBranch, "main"))
		case r.Method == http.MethodGet && isBranch && (branch == "main" || opts.branches != nil):
			branchReads.Add(1)
			if got := r.Header.Get("Authorization"); got != "Bearer "+opts.mintedToken {
				t.Errorf("branch read used Authorization %q, want minted repository contents token", got)
			}
			sha, held := opts.branches[branch]
			if opts.branches == nil {
				sha, held = opts.baseSHA, !opts.missingBranch
			}
			if !held {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, "refs/heads/"+branch, sha)
		case r.Method == http.MethodGet && isCommit && opts.commits != nil:
			if !slices.Contains(opts.commits, commit) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit","status":"422"}`, commit)
				return
			}
			fmt.Fprint(w, commit)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls"):
			pullsReads.Add(1)
			fmt.Fprintf(w, `{"number":42,"mergeable":%t}`, opts.gitHubMergeable)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	return upstream, &branchReads, &pullsReads
}

func forwardMergeTestServer(t *testing.T, githubURL string, worker *conflicts.Client, withApp bool) http.Handler {
	t.Helper()
	opts := testserver.TestServerOptions{
		GithubAPIBase:  githubURL,
		ConflictWorker: worker,
	}
	if withApp {
		opts.App = &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)}
	}
	handler, _, _ := testserver.NewTestServer(t, opts)
	return handler
}

func forwardMergePath(owner, repo, base, from, to string) string {
	query := url.Values{"base": {base}, "from": {from}, "to": {to}}
	return "/api/v2/repositories/" + owner + "/" + repo + "/forward-merge?" + query.Encode()
}

func TestTheForwardMergeReadAnswersFromTheConflictWorker(t *testing.T) {
	t.Parallel()
	const (
		baseSHA        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		approvedFrom   = "1111111111111111111111111111111111111111"
		newTo          = "2222222222222222222222222222222222222222"
		conflictCommit = "3333333333333333333333333333333333333333"
		mintedToken    = "ghs_secret_scoped_contents_token"
	)

	t.Run("clean worker verdict contradicts GitHub unmergeable and sends resolved base SHA", func(t *testing.T) {
		t.Parallel()
		githubURL, branchReads, pullsReads := forwardMergeGitHub(t, forwardMergeGitHubOptions{
			baseSHA:         baseSHA,
			mintedToken:     mintedToken,
			gitHubMergeable: false,
		})
		var mu sync.Mutex
		var gotReq conflicts.ForwardMergeRequest
		var workerCalls atomic.Int32
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			workerCalls.Add(1)
			if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" {
				t.Errorf("worker request = %s %s, want POST /v1/forward-merges", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode worker request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotReq = req
			mu.Unlock()
			if !commitid.Valid(req.Base) {
				http.Error(w, "base is not a whole commit id", http.StatusBadRequest)
				return
			}
			if len(req.Pairs) != 1 {
				http.Error(w, "expected one pair", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
				Pair:             req.Pairs[0],
				ForwardMergeOnly: true,
				ConflictMerges:   []string{},
			}}})
		}))
		testcleanup.Add(t, worker.Close)

		handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
		response := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), mintedToken) {
			t.Fatalf("response leaked minted token: %s", response.Body.String())
		}
		got := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, response)
		if !got.Read || got.Base != baseSHA || got.From != approvedFrom || got.To != newTo ||
			!got.ForwardMergeOnly || got.ConflictMerges == nil || len(got.ConflictMerges) != 0 || got.Reason != "" {
			t.Errorf("answer = %+v, want read=true base=%s clean empty inventory", got, baseSHA)
		}
		mu.Lock()
		req := gotReq
		mu.Unlock()
		if req.Repo != "acme/widgets" || req.FetchToken != mintedToken || req.Base != baseSHA ||
			!slices.Equal(req.Pairs, []conflicts.ForwardMergePair{{From: approvedFrom, To: newTo}}) {
			t.Fatalf("worker request = %+v, want repo acme/widgets, resolved base %s, minted token and pair", req, baseSHA)
		}
		if branchReads.Load() != 1 || pullsReads.Load() != 0 || workerCalls.Load() != 1 {
			t.Fatalf("counts: branchReads=%d pullsReads=%d workerCalls=%d, want 1, 0, 1",
				branchReads.Load(), pullsReads.Load(), workerCalls.Load())
		}
	})

	t.Run("valid false and contradictory flag with conflicts preserve worker verdict", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			only      bool
			conflicts []string
		}{
			{name: "valid false with named conflicts", only: false, conflicts: []string{conflictCommit}},
			{name: "valid false with empty conflict list", only: false, conflicts: []string{}},
			{name: "contradictory true flag with named conflicts", only: true, conflicts: []string{conflictCommit}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
					baseSHA:         baseSHA,
					mintedToken:     mintedToken,
					gitHubMergeable: true,
				})
				var workerCalls atomic.Int32
				worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					workerCalls.Add(1)
					var req conflicts.ForwardMergeRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Errorf("decode worker request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
						Pair:             req.Pairs[0],
						ForwardMergeOnly: tc.only,
						ConflictMerges:   tc.conflicts,
					}}})
				}))
				testcleanup.Add(t, worker.Close)

				handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
				response := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				got := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, response)
				if !got.Read || got.Base != baseSHA || got.From != approvedFrom || got.To != newTo ||
					got.ForwardMergeOnly != tc.only || got.ConflictMerges == nil || !slices.Equal(got.ConflictMerges, tc.conflicts) || got.Reason != "" {
					t.Fatalf("answer = %+v, want read=true only=%t conflicts=%v", got, tc.only, tc.conflicts)
				}
				if workerCalls.Load() != 1 {
					t.Fatalf("workerCalls = %d, want 1", workerCalls.Load())
				}
			})
		}
	})

	t.Run("worker timeout is not read with one worker request and no retry", func(t *testing.T) {
		t.Parallel()
		githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
			baseSHA:     baseSHA,
			mintedToken: mintedToken,
		})
		var workerCalls atomic.Int32
		transport := apitest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempt := workerCalls.Add(1)
			var req conflicts.ForwardMergeRequest
			if r.Body != nil {
				_ = json.NewDecoder(r.Body).Decode(&req)
				_ = r.Body.Close()
			}
			if attempt == 1 {
				return nil, context.DeadlineExceeded
			}
			pair := conflicts.ForwardMergePair{From: approvedFrom, To: newTo}
			if len(req.Pairs) > 0 {
				pair = req.Pairs[0]
			}
			body, err := json.Marshal(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
				Pair:             pair,
				ForwardMergeOnly: true,
				ConflictMerges:   []string{},
			}}})
			if err != nil {
				return nil, err
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
				Request:    r,
			}, nil
		})

		timeoutClient := conflicts.NewClient("http://conflict-worker.invalid", &http.Client{Transport: transport})
		handler := forwardMergeTestServer(t, githubURL, timeoutClient, true)
		response := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), mintedToken) {
			t.Fatalf("timeout response leaked minted token: %s", response.Body.String())
		}
		got := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, response)
		if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Reason == "" || got.Base != baseSHA {
			t.Fatalf("timeout answer = %+v, want read=false with reason and base=%s", got, baseSHA)
		}
		if workerCalls.Load() != 1 {
			t.Fatalf("workerCalls = %d, want 1 (no retry on timeout)", workerCalls.Load())
		}
	})

	t.Run("missing App access or unreadable repository is not read", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			withApp bool
			opts    forwardMergeGitHubOptions
		}{
			{name: "no App key configured", withApp: false},
			{name: "App not installed on repository", withApp: true, opts: forwardMergeGitHubOptions{baseSHA: baseSHA, mintedToken: mintedToken, missingInstallation: true}},
			{name: "base branch missing", withApp: true, opts: forwardMergeGitHubOptions{baseSHA: baseSHA, mintedToken: mintedToken, missingBranch: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				githubURL, _, _ := forwardMergeGitHub(t, tc.opts)
				var workerCalls atomic.Int32
				worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					workerCalls.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				testcleanup.Add(t, worker.Close)

				handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), tc.withApp)
				response := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				if strings.Contains(response.Body.String(), mintedToken) {
					t.Fatalf("access error leaked minted token: %s", response.Body.String())
				}
				got := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, response)
				if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Reason == "" {
					t.Fatalf("access error answer = %+v, want read=false with reason", got)
				}
				if workerCalls.Load() != 0 {
					t.Fatalf("workerCalls = %d, want 0 when access or branch resolution fails", workerCalls.Load())
				}
			})
		}
	})

	t.Run("per-answer worker Error and old-worker omitted inventory are not read", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
		}{
			{
				name: "per-answer worker Error",
				body: fmt.Sprintf(`{"answers":[{"pair":{"from":%q,"to":%q},"error":"git fetch failed using %s"}]}`, approvedFrom, newTo, mintedToken),
			},
			{
				name: "per-answer worker Error crossing the reason bound",
				body: fmt.Sprintf(`{"answers":[{"pair":{"from":%q,"to":%q},"error":%q}]}`, approvedFrom, newTo,
					strings.Repeat("x", githubapp.ReasonBytes-len(mintedToken)/2)+mintedToken+strings.Repeat("y", 64)),
			},
			{
				name: "old worker omitting conflict_merges",
				body: fmt.Sprintf(`{"answers":[{"pair":{"from":%q,"to":%q},"forward_merge_only":true}]}`, approvedFrom, newTo),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
					baseSHA:     baseSHA,
					mintedToken: mintedToken,
				})
				var workerCalls atomic.Int32
				worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					workerCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, tc.body)
				}))
				testcleanup.Add(t, worker.Close)

				handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
				response := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				if strings.Contains(response.Body.String(), mintedToken) {
					t.Fatalf("worker error leaked minted token: %s", response.Body.String())
				}
				got := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, response)
				if strings.Contains(got.Reason, mintedToken[:len(mintedToken)/2]) {
					t.Fatal("structured worker Error exposed a credential fragment at the reason bound")
				}
				if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Reason == "" || got.Base != baseSHA {
					t.Fatalf("%s answer = %+v, want read=false with reason and base=%s", tc.name, got, baseSHA)
				}
				if workerCalls.Load() != 1 {
					t.Fatalf("workerCalls = %d, want 1", workerCalls.Load())
				}
			})
		}
	})

	t.Run("unauthenticated and invalid input follow route conventions", func(t *testing.T) {
		t.Parallel()
		handler := forwardMergeTestServer(t, "", nil, false)

		unauth := httptest.NewRecorder()
		handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil))
		if unauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status=%d body=%s, want 401", unauth.Code, unauth.Body.String())
		}

		badRepo := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", ".git", "main", approvedFrom, newTo), nil, "agent-token")
		if code, _ := testserver.RefusalOf(t, badRepo); badRepo.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" {
			t.Fatalf("bad repo status=%d body=%s, want 400 INVALID_REPOSITORY", badRepo.Code, badRepo.Body.String())
		}

		for _, target := range []string{
			forwardMergePath("acme", "widgets", "", approvedFrom, newTo),
			forwardMergePath("acme", "widgets", "main", "not-a-sha", newTo),
			forwardMergePath("acme", "widgets", "main", approvedFrom, "NOT-LOWER-HEX"),
		} {
			badQuery := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
			if code, _ := testserver.RefusalOf(t, badQuery); badQuery.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Fatalf("bad query %s status=%d body=%s, want 400 INVALID_QUERY", target, badQuery.Code, badQuery.Body.String())
			}
		}
	})
}

func TestTheForwardMergeReadSaysWhetherEachNewCommitMergesTheBase(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	s5 := func(line string) string { return "s1\ns2\ns3\ns4\n" + line + "\ns6\ns7\ns8\ns9\n" }
	base := o.Commit(t, work, o.SHA("main"), "the base edits s5", map[string]string{"s.txt": s5("s5 base")})
	mergeBase := func(from string, clean bool, files map[string]string) string {
		o.Git(t, work, "checkout", "--quiet", "--detach", from)
		if clean {
			o.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		o.Git(t, work, "add", "-A")
		sha := o.Git(t, work, "commit-tree", "-m", "merge the base", "-p", from, "-p", base, o.Git(t, work, "write-tree"))
		o.Push(t, work, sha)
		o.Git(t, work, "checkout", "--quiet", "--detach", sha)
		return sha
	}
	clean := mergeBase(o.SHA("p14"), true, nil)
	resolved := mergeBase(o.SHA("p11"), false, map[string]string{"s.txt": s5("s5 base and priority")})
	edited := mergeBase(o.SHA("p14"), true, map[string]string{"edit.txt": "an edit the merge adds\n"})
	ordinary := o.Commit(t, work, o.SHA("p14"), "an ordinary commit", map[string]string{"own.txt": "own\n"})

	worker := forwardMergeRealWorker(t, o, nil)
	githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{baseSHA: base, mintedToken: "ghs_forward_merge_contents_token"})
	handler := forwardMergeTestServer(t, githubURL, worker, true)
	for _, row := range []struct {
		name, from, to string
		baseOnly, only bool
		conflicts      []string
	}{
		{"a clean merge of the base", o.SHA("p14"), clean, true, true, []string{}},
		{"a merge of the base that resolves a conflict", o.SHA("p11"), resolved, true, false, []string{resolved}},
		{"a merge of the base that adds a file neither parent has", o.SHA("p14"), edited, true, false, []string{edited}},
		{"an ordinary commit", o.SHA("p14"), ordinary, false, false, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := apitest.AgentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", row.from, row.to), nil, "agent-token")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var got struct {
				Read             bool     `json:"read"`
				ForwardMergeOnly bool     `json:"forward_merge_only"`
				BaseMergesOnly   *bool    `json:"base_merges_only"`
				ConflictMerges   []string `json:"conflict_merges"`
				Reason           string   `json:"reason"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !got.Read || got.Reason != "" || got.BaseMergesOnly == nil || *got.BaseMergesOnly != row.baseOnly ||
				got.ForwardMergeOnly != row.only || got.ConflictMerges == nil || !slices.Equal(got.ConflictMerges, row.conflicts) {
				t.Fatalf("answer = %s, want read=true base_merges_only=%t forward_merge_only=%t conflict_merges=%v", response.Body.String(), row.baseOnly, row.only, row.conflicts)
			}
		})
	}
}

func forwardMergeRealWorker(t *testing.T, origin *mergewindowtest.Origin, record func(*http.Request, conflicts.ForwardMergeRequest)) *conflicts.Client {
	t.Helper()
	realServer := httptest.NewServer(conflicts.NewHandler(t.TempDir(), origin.URL(), 2))
	testcleanup.Add(t, realServer.Close)
	realWorker := conflicts.NewClient(realServer.URL, realServer.Client())
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.ForwardMergeRequest
		body, err := io.ReadAll(r.Body)
		if err == nil {
			err = json.Unmarshal(body, &req)
		}
		if err != nil {
			t.Error(err)
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if record != nil {
			record(r, req)
		}
		req.Repo = mergewindowtest.Repo
		answer, err := realWorker.ForwardMerges(r.Context(), req)
		if err != nil {
			t.Error(err)
			http.Error(w, "forward-merge read failed", http.StatusBadGateway)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	testcleanup.Add(t, worker.Close)
	return conflicts.NewClient(worker.URL, worker.Client())
}

func TestAForwardMergeWorkerHTTPErrorDoesNotExposeRepeatedCredentialsAtTheReadBoundary(t *testing.T) {
	t.Parallel()
	const token = "ghs_repeated_fixture_credential_must_not_be_returned"
	const diagnostic = "worker refused fetch"
	for _, tc := range []struct {
		echoes       int
		clippedBytes int
	}{
		{echoes: 2, clippedBytes: len(token) / 2},
		{echoes: 4, clippedBytes: len(token) - 1},
		{echoes: 8, clippedBytes: 3},
	} {
		t.Run(fmt.Sprintf("%d echoes and %d boundary bytes", tc.echoes, tc.clippedBytes), func(t *testing.T) {
			t.Parallel()
			base := strings.Repeat("a", 40)
			from := strings.Repeat("1", 40)
			to := strings.Repeat("2", 40)
			githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
				baseSHA: base, mintedToken: token,
			})
			prefix := diagnostic + ": " + strings.Repeat(token+" ", tc.echoes)
			lastStart := 512 + len(token) - tc.clippedBytes
			body := prefix + strings.Repeat("x", lastStart-len(prefix)) + token
			var workerCalls atomic.Int32
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				workerCalls.Add(1)
				var req conflicts.ForwardMergeRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode worker request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" || req.FetchToken != token {
					t.Error("worker did not receive the forward-merge request's credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, body)
			}))
			testcleanup.Add(t, worker.Close)
			handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, worker.Client()), true)
			response := apitest.AgentRequest(t, handler, http.MethodGet,
				forwardMergePath("acme", "widgets", "main", from, to), nil, "agent-token")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want a not-read response", response.Code, response.Body.String())
			}
			got := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, response)
			if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Base != base || got.From != from || got.To != to {
				t.Fatalf("worker HTTP error answer = %+v, want read=false with the requested pair and resolved base", got)
			}
			_, tail, hasDiagnostic := strings.Cut(got.Reason, diagnostic)
			if !strings.Contains(got.Reason, "502") || !hasDiagnostic {
				t.Fatalf("worker error lost its failure status or safe diagnostic: %s", got.Reason)
			}
			if strings.Contains(got.Reason, token[:tc.clippedBytes]) || strings.Contains(response.Body.String(), token) {
				t.Fatal("forward-merge response exposed a credential fragment after repeated echoes shortened the worker error")
			}
			if len(diagnostic)+len(tail) > 512 {
				t.Fatalf("worker diagnostic has %d bytes, want at most 512", len(diagnostic)+len(tail))
			}
			if workerCalls.Load() != 1 {
				t.Fatalf("workerCalls = %d, want 1", workerCalls.Load())
			}
		})
	}
}

const (
	hiddenForwardBase  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hiddenForwardFrom  = "1111111111111111111111111111111111111111"
	hiddenForwardTo    = "2222222222222222222222222222222222222222"
	hiddenForwardToken = "ghs_contents_token_of_a_named_repository"
)

type forwardMergeHold struct {
	path              string
	entered, released chan struct{}
}

type namedRepositoryRig struct {
	database                 *store.Store
	serving                  testserver.TestServerOptions
	installed, missing       http.Handler
	githubAsked, workerAsked atomic.Int32
	branchReads              *atomic.Int32
	holding                  atomic.Pointer[forwardMergeHold]
}

func newNamedRepositoryRig(t *testing.T) *namedRepositoryRig {
	t.Helper()
	rig := &namedRepositoryRig{database: storetest.Open(t)}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.workerAsked.Add(1)
		rig.pass(r)
		var asked conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil || len(asked.Pairs) != 1 {
			t.Errorf("the conflict worker was asked %+v (%v), want one pair", asked, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: asked.Pairs[0], ForwardMergeOnly: true, ConflictMerges: []string{},
		}}})
	}))
	testcleanup.Add(t, worker.Close)
	githubURL, branchReads, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
		baseSHA: hiddenForwardBase, mintedToken: hiddenForwardToken,
		record: func(r *http.Request) {
			rig.githubAsked.Add(1)
			rig.pass(r)
		},
	})
	rig.branchReads = branchReads
	rig.serving = testserver.TestServerOptions{Store: rig.database, GithubAPIBase: githubURL, ConflictWorker: conflicts.NewClient(worker.URL, nil),
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)}}
	rig.installed, _, _ = testserver.NewTestServer(t, rig.serving)
	missing := rig.serving
	missing.GithubAPIBase, _, _ = forwardMergeGitHub(t, forwardMergeGitHubOptions{missingInstallation: true})
	rig.missing, _, _ = testserver.NewTestServer(t, missing)
	return rig
}

func (rig *namedRepositoryRig) pass(r *http.Request) {
	hold := rig.holding.Load()
	if hold != nil && strings.HasSuffix(r.URL.Path, hold.path) && rig.holding.CompareAndSwap(hold, nil) {
		close(hold.entered)
		<-hold.released
	}
}

func (rig *namedRepositoryRig) hide(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "the private project naming the repository", `
		insert into projects (key, name, default_assignee, owner, visibility, default_repo)
		values ('HIDE', 'Hidden', 'alice', 'alice', 'private', 'acme/widgets')`)
	rig.listBob(t)
}

func (rig *namedRepositoryRig) show(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "a public project naming the repository by its spec source", `
		insert into projects (key, name, default_assignee, owner) values ('SHOWN', 'Shown', 'alice', 'alice')`)
	apitest.SeedExec(t, rig.database, "the public project's spec source", `
		insert into spec_sources (project_key, repo, branch, created_by) values ('SHOWN', 'acme/widgets', 'main', '{"kind":"user","id":"alice"}')`)
}

func (rig *namedRepositoryRig) listBob(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "bob on the private project's list", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('HIDE', 'person', 'bob', '{"kind":"user","id":"alice"}') on conflict do nothing`)
}

func (rig *namedRepositoryRig) readAsBobLeaves(t *testing.T, wait, path, target string) *httptest.ResponseRecorder {
	t.Helper()
	rig.listBob(t)
	hold := &forwardMergeHold{path: path, entered: make(chan struct{}), released: make(chan struct{})}
	release := sync.OnceFunc(func() { close(hold.released) })
	defer release()
	rig.holding.Store(hold)
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
	served := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.installed.ServeHTTP(response, request)
		served <- response
	}()
	testwait.Receive(t, "bob's read to wait on "+wait, hold.entered)
	apitest.SeedExec(t, rig.database, "bob off the private project's list", `delete from project_access where project_key = 'HIDE' and principal = 'bob'`)
	release()
	return testwait.Receive(t, "bob's answer", served)
}

func (rig *namedRepositoryRig) read(t *testing.T, handler http.Handler, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodGet, forwardMergePath("Acme", "Widgets", "main", hiddenForwardFrom, hiddenForwardTo), nil, login)
}

func (rig *namedRepositoryRig) wantMissing(t *testing.T, what string, got *httptest.ResponseRecorder) {
	t.Helper()
	missing := rig.read(t, rig.missing, "alice")
	control := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, missing)
	if missing.Code != http.StatusOK || control.Read || control.Base != "" || control.From != hiddenForwardFrom || control.To != hiddenForwardTo ||
		!strings.Contains(control.Reason, "the GitHub App is not installed on acme/widgets") {
		t.Fatalf("the control answered %d %s, want read=false naming the App's absence", missing.Code, missing.Body.String())
	}
	wantSameForwardMerge(t, what, got, "a repository without the App", missing)
}

func gitLinesInOrder(answer string) string {
	const said = "could not read the pair: git: "
	before, rest, found := strings.Cut(answer, said)
	if !found {
		return answer
	}
	text, after, _ := strings.Cut(rest, `"`)
	lines := strings.Split(text, `\n`)
	slices.Sort(lines)
	return before + said + strings.Join(lines, `\n`) + `"` + after
}

func wantSameForwardMerge(t *testing.T, what string, got *httptest.ResponseRecorder, control string, want *httptest.ResponseRecorder) {
	t.Helper()
	if got.Code != want.Code || gitLinesInOrder(got.Body.String()) != gitLinesInOrder(want.Body.String()) || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
		t.Errorf("%s answered %d %s, want the answer of %s, %d %s", what, got.Code, got.Body.String(), control, want.Code, want.Body.String())
	}
}

func (rig *namedRepositoryRig) wantRead(t *testing.T, what string, got *httptest.ResponseRecorder) {
	t.Helper()
	if got.Code != http.StatusOK {
		t.Errorf("%s answered %d %s, want 200", what, got.Code, got.Body.String())
		return
	}
	if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, got); !answer.Read || !answer.ForwardMergeOnly || answer.Base != hiddenForwardBase || answer.Reason != "" {
		t.Errorf("%s answered %+v, want the conflict worker's verdict", what, answer)
	}
}

// The forward-merge read answers for a repository that only projects hidden from its caller name as it
// answers for one the App is not installed on, and asks neither GitHub nor the conflict worker. What
// the caller's credential sees decides it, not its person alone. A repository no project names, or
// one the caller sees a project name, is read as before.
func TestTheForwardMergeReadHidesARepositoryOnlyHiddenProjectsName(t *testing.T) {
	t.Parallel()
	rig := newNamedRepositoryRig(t)
	rig.wantRead(t, "carol's read of a repository no project names", rig.read(t, rig.installed, "carol"))
	rig.hide(t)

	mint := func(name string, projects ...string) string {
		asked := map[string]any{"name": name, "scopes": []string{model.ScopePerson}}
		if len(projects) > 0 {
			asked["projects"] = projects
		}
		minted := apitest.DispatchRequest(t, rig.installed, http.MethodPost, "/api/v2/me/agent-tokens", asked, "alice")
		apitest.RequireTaken(t, "mint alice's token "+name, minted, http.StatusCreated)
		return apitest.DecodeBody[core.CreateAgentTokenResponse](t, minted).Token
	}
	unlisted, listed := mint("lists none"), mint("lists HIDE", "HIDE")
	asPerson := func(login string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return rig.read(t, rig.installed, login) }
	}
	asToken := func(token string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.installed, http.MethodGet, forwardMergePath("acme", "widgets", "main", hiddenForwardFrom, hiddenForwardTo), nil, token)
		}
	}
	hidden := []struct {
		caller string
		read   func() *httptest.ResponseRecorder
	}{
		{"a person on no list of the project", asPerson("carol")},
		{"the shared agent token, which names no person", asToken("agent-token")},
		{"the owner's token that lists no project", asToken(unlisted)},
	}
	wantHidden := func(when string) {
		t.Helper()
		for _, row := range hidden {
			github, worker := rig.githubAsked.Load(), rig.workerAsked.Load()
			rig.wantMissing(t, when+", "+row.caller, row.read())
			if asked, sent := rig.githubAsked.Load()-github, rig.workerAsked.Load()-worker; asked != 0 || sent != 0 {
				t.Errorf("%s, %s: GitHub was asked %d times and the conflict worker %d, want neither", when, row.caller, asked, sent)
			}
		}
	}
	wantHidden("before any caller's read")
	for _, row := range []struct {
		caller string
		read   func() *httptest.ResponseRecorder
	}{
		{"the project's owner", asPerson("alice")},
		{"a person on the project's list", asPerson("bob")},
		{"the owner's token that lists the project", asToken(listed)},
	} {
		rig.wantRead(t, row.caller, row.read())
	}
	wantHidden("after the project's readers read it")

	rig.show(t)
	for _, row := range hidden {
		rig.wantRead(t, "once a public project names it too, "+row.caller, row.read())
	}
}

// The read's own refusals, of its caller, its path and query, a server with no conflict worker and one
// with no App key, answer as they do for any repository.
func TestTheForwardMergeReadRefusesBeforeItReadsWhoNamesARepository(t *testing.T) {
	t.Parallel()
	rig := newNamedRepositoryRig(t)
	rig.hide(t)
	apitest.SeedExec(t, rig.database, "a restricted member", `insert into people (email, member_kind) values ('dave', 'restricted')`)
	for _, refusal := range []struct {
		name, login, target string
		status              int
		code                string
	}{
		{"no person", "", forwardMergePath("acme", "widgets", "main", hiddenForwardFrom, hiddenForwardTo), http.StatusUnauthorized, "NO_IDENTITY"},
		{"a restricted member", "dave", forwardMergePath("acme", "widgets", "main", hiddenForwardFrom, hiddenForwardTo), http.StatusForbidden, "RESTRICTED_MEMBER"},
		{"a name GitHub gives no repository", "carol", forwardMergePath("acme", ".git", "main", hiddenForwardFrom, hiddenForwardTo), http.StatusBadRequest, "INVALID_REPOSITORY"},
		{"a commit that is none", "carol", forwardMergePath("acme", "widgets", "main", "not-a-sha", hiddenForwardTo), http.StatusBadRequest, "INVALID_QUERY"},
	} {
		got := apitest.DispatchRequest(t, rig.installed, http.MethodGet, refusal.target, nil, refusal.login)
		if code, _ := testserver.RefusalOf(t, got); got.Code != refusal.status || code != refusal.code {
			t.Errorf("%s: answered %d %s, want %d %s", refusal.name, got.Code, got.Body.String(), refusal.status, refusal.code)
		}
	}
	keyless, workerless := rig.serving, rig.serving
	keyless.App, workerless.ConflictWorker = nil, nil
	for _, unread := range []struct {
		name, reason string
		serving      testserver.TestServerOptions
	}{
		{"a server with no conflict worker", "the conflict worker is not configured", workerless},
		{"an App with no key", "the app has no private key configured", keyless},
	} {
		handler, _, _ := testserver.NewTestServer(t, unread.serving)
		seen, hidden := rig.read(t, handler, "alice"), rig.read(t, handler, "carol")
		if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, seen); seen.Code != http.StatusOK || answer.Read || !strings.Contains(answer.Reason, unread.reason) {
			t.Errorf("%s answered the project's owner %d %+v, want read=false saying %q", unread.name, seen.Code, answer, unread.reason)
		}
		if hidden.Code != seen.Code || hidden.Body.String() != seen.Body.String() {
			t.Errorf("%s answered a person who does not see the project %d %s, want the owner's %d %s", unread.name, hidden.Code, hidden.Body.String(), seen.Code, seen.Body.String())
		}
	}
	if github, worker := rig.githubAsked.Load(), rig.workerAsked.Load(); github != 0 || worker != 0 {
		t.Errorf("the refusals asked GitHub %d times and the conflict worker %d, want neither", github, worker)
	}
}

// A caller who stops seeing every project that names the repository while the read waits is answered
// as for a repository the App is not installed on, with nothing the wait brought, and the read goes no
// further than the step it waited on.
func TestTheForwardMergeReadRechecksTheRepositoryAfterItsWaits(t *testing.T) {
	t.Parallel()
	rig := newNamedRepositoryRig(t)
	rig.hide(t)
	for _, wait := range []struct {
		name, path            string
		branchReads, workerAt int32
	}{
		{"the contents token", "/access_tokens", 0, 0},
		{"the base branch", "/git/ref/heads/main", 1, 0},
		{"the conflict worker", "/v1/forward-merges", 1, 1},
	} {
		t.Run(wait.name, func(t *testing.T) {
			branches, asked := rig.branchReads.Load(), rig.workerAsked.Load()
			got := rig.readAsBobLeaves(t, wait.name, wait.path, forwardMergePath("acme", "widgets", "main", hiddenForwardFrom, hiddenForwardTo))
			rig.wantMissing(t, "bob, removed while the read waited on "+wait.name+",", got)
			if strings.Contains(got.Body.String(), hiddenForwardToken) {
				t.Errorf("the answer carries the contents token: %s", got.Body.String())
			}
			if reads, sent := rig.branchReads.Load()-branches, rig.workerAsked.Load()-asked; reads != wait.branchReads || sent != wait.workerAt {
				t.Errorf("the read made %d branch reads and %d conflict worker calls, want %d and %d", reads, sent, wait.branchReads, wait.workerAt)
			}
		})
	}
}

const forwardItemsDefault = "trunk"

type forwardItemsRig struct {
	*namedRepositoryRig
	lacking        testserver.TestServerOptions
	base, from, to string
	tips           map[string]string
	mu             sync.Mutex
	asked          []string
	workerRequests []forwardItemsWorkerRequest
}

type forwardItemsWorkerRequest struct {
	request conflicts.ForwardMergeRequest
	body    string
}

func newForwardItemsRig(t *testing.T, tips ...string) *forwardItemsRig {
	t.Helper()
	rig := &forwardItemsRig{namedRepositoryRig: &namedRepositoryRig{database: storetest.Open(t)}}
	holding, lacking := mergewindowtest.NewOrigin(t), mergewindowtest.NewOrigin(t)
	work := holding.Clone(t)
	rig.from = holding.SHA("p14")
	rig.base = holding.Commit(t, work, holding.SHA("main"), "the base edits s5", map[string]string{"s.txt": "s1\ns2\ns3\ns4\ns5 base\ns6\ns7\ns8\ns9\n"})
	holding.Git(t, work, "checkout", "--quiet", "--detach", rig.from)
	holding.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", rig.base)
	if err := os.WriteFile(filepath.Join(work, "edit.txt"), []byte("an edit the merge adds\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	holding.Git(t, work, "add", "-A")
	tree := holding.Git(t, work, "write-tree")
	merge := func(message string) string {
		return holding.Git(t, work, "commit-tree", "-m", message, "-p", rig.from, "-p", rig.base, tree)
	}
	rig.to = merge("a merge of no pull request")
	rig.tips = map[string]string{forwardItemsDefault: rig.base}
	pushed := []string{rig.to}
	for _, tip := range tips {
		rig.tips[tip] = merge("the tip of " + tip)
		pushed = append(pushed, rig.tips[tip])
	}
	holding.Push(t, work, pushed...)
	lacking.Git(t, work, "push", "--quiet", lacking.Repository(), rig.to+":refs/fixture/"+rig.to)

	rig.hide(t)
	rig.show(t)
	apitest.SeedExec(t, rig.database, "an issue of each project", `
		insert into issues (key, project_key, number, title, status, created_by, rank) values
			('HIDE-1', 'HIDE', 1, 'A hidden issue', 'todo', '{"kind":"user","id":"alice"}', 'U1'),
			('SHOWN-1', 'SHOWN', 1, 'A shown issue', 'todo', '{"kind":"user","id":"alice"}', 'U1')`)

	kept := []string{rig.base, rig.from, rig.to}
	rig.serving = testserver.TestServerOptions{Store: rig.database, App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)}}
	rig.lacking = rig.serving
	rig.serving.GithubAPIBase, rig.branchReads, _ = forwardMergeGitHub(t, forwardMergeGitHubOptions{
		defaultBranch: forwardItemsDefault, mintedToken: hiddenForwardToken, branches: rig.tips, commits: slices.Concat(kept, pushed),
		record: func(r *http.Request) {
			rig.note(r.URL.Path)
			rig.pass(r)
		},
	})
	rig.serving.ConflictWorker = forwardMergeRealWorker(t, holding, func(r *http.Request, _ conflicts.ForwardMergeRequest) {
		rig.noteWorker(t, r)
		rig.pass(r)
	})
	rig.lacking.GithubAPIBase, _, _ = forwardMergeGitHub(t, forwardMergeGitHubOptions{
		defaultBranch: forwardItemsDefault, mintedToken: hiddenForwardToken, branches: map[string]string{forwardItemsDefault: rig.base}, commits: kept,
	})
	rig.lacking.ConflictWorker = forwardMergeRealWorker(t, lacking, nil)
	rig.installed, _, _ = testserver.NewTestServer(t, rig.serving)
	rig.missing, _, _ = testserver.NewTestServer(t, rig.lacking)
	return rig
}

func (rig *forwardItemsRig) note(asked ...string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.asked = append(rig.asked, asked...)
}

func (rig *forwardItemsRig) noteWorker(t *testing.T, r *http.Request) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read the worker's request: %v", err)
	}
	sent := forwardItemsWorkerRequest{body: string(body)}
	if err := json.Unmarshal(body, &sent.request); err != nil {
		t.Errorf("decode the worker's request: %v", err)
	}
	rig.workerAsked.Add(1)
	rig.note(sent.body)
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.workerRequests = append(rig.workerRequests, sent)
}

func (rig *forwardItemsRig) requests() []forwardItemsWorkerRequest {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.workerRequests)
}

func (rig *forwardItemsRig) naming(commits ...string) int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	named := 0
	for _, asked := range rig.asked {
		if slices.ContainsFunc(commits, func(commit string) bool { return strings.Contains(asked, commit) }) {
			named++
		}
	}
	return named
}

func forwardItemsVerdict(base, from, to string, baseMergesOnly bool) api.ForwardMergesResponseForTest {
	return api.ForwardMergesResponseForTest{Read: true, Base: base, From: from, To: to, BaseMergesOnly: baseMergesOnly, ConflictMerges: []string{to}}
}

func (rig *forwardItemsRig) wantVerdict(t *testing.T, what string, handler http.Handler, login, base string, want api.ForwardMergesResponseForTest) {
	t.Helper()
	got := apitest.DispatchRequest(t, handler, http.MethodGet, forwardMergePath("Acme", "Widgets", base, want.From, want.To), nil, login)
	if got.Code != http.StatusOK {
		t.Errorf("%s answered %s %d %s, want 200", what, login, got.Code, got.Body.String())
		return
	}
	if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, got); !reflect.DeepEqual(answer, want) {
		t.Errorf("%s answered %s %+v, want the conflict worker's %+v", what, login, answer, want)
	}
}

func (rig *forwardItemsRig) wantLacking(t *testing.T, what string, installed, missing http.Handler, target string, hidden ...string) {
	t.Helper()
	control := apitest.DispatchRequest(t, missing, http.MethodGet, target, nil, "alice")
	lacking := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, control)
	if control.Code != http.StatusOK || lacking.Read || lacking.Reason == "" {
		t.Fatalf("%s: the control answered %d %s, want read=false with a reason", what, control.Code, control.Body.String())
	}
	named, before := rig.naming(hidden...), len(rig.requests())
	for _, reader := range []struct {
		name string
		got  *httptest.ResponseRecorder
	}{
		{"a person on no list of the project", apitest.DispatchRequest(t, installed, http.MethodGet, target, nil, "carol")},
		{"the shared agent token, which names no person", apitest.AgentRequest(t, installed, http.MethodGet, target, nil, "agent-token")},
	} {
		wantSameForwardMerge(t, what+", "+reader.name, reader.got, "a repository that lacks it", control)
	}
	if sent := rig.naming(hidden...) - named; sent != 0 {
		t.Errorf("%s: GitHub and the conflict worker were asked about the hidden commit %d times, want never", what, sent)
	}
	requests, calls := rig.requests()[before:], 0
	if lacking.Base != "" {
		calls = 2
	}
	if len(requests) != calls {
		t.Errorf("%s: the two reads sent the conflict worker %d requests, want %d", what, len(requests), calls)
	}
	for _, sent := range requests {
		for _, pair := range sent.request.Pairs {
			if cmp.Compare(pair.From, pair.To) != cmp.Compare(lacking.From, lacking.To) {
				t.Errorf("%s: the conflict worker was sent %+v for %s and %s, want two commits that are equal or sort as those do", what, pair, lacking.From, lacking.To)
			}
		}
	}
}

func (rig *forwardItemsRig) wantRechecked(t *testing.T, base, to, hidden string, standIns int32) {
	t.Helper()
	target := forwardMergePath("Acme", "Widgets", base, rig.from, to)
	for _, wait := range []struct {
		name, path string
		workerAt   int32
	}{
		{"the contents token", "/access_tokens", 0},
		{"the base branch", "/git/ref/heads/" + base, 0},
		{"the conflict worker", "/v1/forward-merges", 1},
	} {
		t.Run("access that ends during the wait for "+wait.name, func(t *testing.T) {
			asked, named := rig.workerAsked.Load(), rig.naming(hidden)
			got := rig.readAsBobLeaves(t, wait.name, wait.path, target)
			wantSameForwardMerge(t, "bob, removed while the read waited on "+wait.name+",", got, "a repository that lacks it",
				apitest.DispatchRequest(t, rig.missing, http.MethodGet, target, nil, "alice"))
			if sent := rig.workerAsked.Load() - asked; sent != wait.workerAt+standIns {
				t.Errorf("the read made %d conflict worker calls, want %d", sent, wait.workerAt+standIns)
			}
			if sent := rig.naming(hidden) - named; sent != int(wait.workerAt) {
				t.Errorf("GitHub and the conflict worker were asked about the hidden commit %d times, want %d", sent, wait.workerAt)
			}
		})
	}
}

// In a repository its caller reads, a commit that heads a hidden pull request, or did before a push,
// answers as a commit the repository lacks, and neither GitHub nor the conflict worker is asked about
// it. The heads are stored by the writer that stores GitHub's events, since a close and a reopen each
// drop the former heads that the check states read.
func TestTheForwardMergeReadAnswersAHiddenPullRequestsCommitAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newForwardItemsRig(t, "open", "open-former", "closed", "closed-former", "reopened", "reopened-former",
		"linked", "linked-former", "shared", "shown-linked", "unread", "shown", "unheld")
	tips := rig.tips
	for _, pull := range []struct {
		number int
		issue  string
		writes []apitest.HeadWrite
	}{
		{1, "HIDE-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["open-former"], 0), apitest.PushOf(tips["open-former"], tips["open"], 10)}},
		{2, "HIDE-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["closed-former"], 0), apitest.PushOf(tips["closed-former"], tips["closed"], 10),
			apitest.PrEventOf("closed", tips["closed"], 20)}},
		{3, "HIDE-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["reopened-former"], 0), apitest.PushOf(tips["reopened-former"], tips["reopened"], 10),
			apitest.PrEventOf("closed", tips["reopened"], 20), apitest.PrEventOf("reopened", tips["reopened"], 30)}},
		{4, "", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["linked-former"], 0), apitest.PushOf(tips["linked-former"], tips["linked"], 10)}},
		{5, "SHOWN-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["shared"], 0)}},
		{6, "HIDE-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["shared"], 0)}},
		{7, "SHOWN-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["shown"], 0)}},
		{8, "", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["unheld"], 0)}},
		{9, "SHOWN-1", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["shown-linked"], 0)}},
		{10, "", []apitest.HeadWrite{apitest.PrEventOf("opened", tips["unread"], 0)}},
	} {
		for _, write := range pull.writes {
			apitest.WriteHeadOf(t, rig.database, "Acme/Widgets", pull.number, pull.issue, write)
		}
	}
	apitest.SeedExec(t, rig.database, "the hidden issue's links", `
		insert into issue_external_links (issue_key, url, kind) values
			('HIDE-1', 'https://GitHub.com/ACME/Widgets/pull/4/files', 'url'),
			('HIDE-1', 'https://github.com/acme/widgets/pull/9/files', 'url')`)
	for number, issue := range map[int]string{7: "SHOWN-1", 8: "", 9: "SHOWN-1"} {
		apitest.StorePullRequestWords(t, rig.database, "Acme/Widgets", number, issue)
	}
	pairs := func(commit string) []api.ForwardMergesResponseForTest {
		return []api.ForwardMergesResponseForTest{
			forwardItemsVerdict(rig.base, commit, rig.to, false),
			forwardItemsVerdict(rig.base, rig.from, commit, true),
		}
	}

	rig.wantVerdict(t, "the control's repository", rig.missing, "alice", forwardItemsDefault, forwardItemsVerdict(rig.base, rig.from, rig.to, true))
	for _, hidden := range []struct{ name, tip string }{
		{"the head of an open pull request", "open"},
		{"a head a push replaced", "open-former"},
		{"the head of a closed pull request", "closed"},
		{"a head a push replaced before the close", "closed-former"},
		{"a head a push replaced before the close and the reopen", "reopened-former"},
		{"the head of a pull request only an issue's link holds", "linked"},
		{"a head a push to that pull request replaced", "linked-former"},
		{"a commit that heads a hidden and a visible pull request", "shared"},
		{"the head of a visible issue's pull request that a hidden issue links", "shown-linked"},
		{"the head of a pull request whose words nobody has read", "unread"},
	} {
		t.Run(hidden.name, func(t *testing.T) {
			commit := tips[hidden.tip]
			for _, pair := range pairs(commit) {
				target := forwardMergePath("Acme", "Widgets", forwardItemsDefault, pair.From, pair.To)
				rig.wantLacking(t, "before any reader's read", rig.installed, rig.missing, target, commit)
				rig.wantVerdict(t, "a repository that holds it", rig.installed, "bob", forwardItemsDefault, pair)
				rig.wantLacking(t, "after a reader's read", rig.installed, rig.missing, target, commit)
			}
		})
	}

	absent := strings.Repeat("f", 40)
	for _, pair := range []struct {
		name, from, to string
		hidden         []string
	}{
		{"two hidden commits", tips["open"], tips["closed"], []string{tips["open"], tips["closed"]}},
		{"one hidden commit twice", tips["open"], tips["open"], []string{tips["open"]}},
		{"a hidden from and a missing to", tips["open"], absent, []string{tips["open"]}},
		{"a missing from and a hidden to", absent, tips["open"], []string{tips["open"]}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			target := forwardMergePath("Acme", "Widgets", forwardItemsDefault, pair.from, pair.to)
			rig.wantLacking(t, pair.name, rig.installed, rig.missing, target, pair.hidden...)
		})
	}

	t.Run("every other commit", func(t *testing.T) {
		for _, tip := range []string{"shown", "unheld"} {
			for _, pair := range pairs(tips[tip]) {
				rig.wantVerdict(t, "the head "+tip, rig.installed, "carol", forwardItemsDefault, pair)
			}
		}
		rig.wantVerdict(t, "a pair no pull request heads", rig.installed, "carol", forwardItemsDefault, forwardItemsVerdict(rig.base, rig.from, rig.to, true))
	})

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.noteWorker(t, r)
		http.Error(w, "the worker is down", http.StatusBadGateway)
	}))
	testcleanup.Add(t, down.Close)
	uninstalled, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{missingInstallation: true})
	for _, failure := range []struct {
		name, reason, base string
		fail               func(*testserver.TestServerOptions)
	}{
		{"a server with no conflict worker", "the conflict worker is not configured", forwardItemsDefault,
			func(serving *testserver.TestServerOptions) { serving.ConflictWorker = nil }},
		{"an App with no key", "the app has no private key configured", forwardItemsDefault,
			func(serving *testserver.TestServerOptions) { serving.App = nil }},
		{"an App installed on no repository", "the GitHub App is not installed on acme/widgets", forwardItemsDefault,
			func(serving *testserver.TestServerOptions) { serving.GithubAPIBase = uninstalled }},
		{"a base branch the repository lacks", "Dispatch could not resolve the base branch", "absent",
			func(*testserver.TestServerOptions) {}},
		{"a conflict worker that is down", "the conflict worker answered /v1/forward-merges 502", forwardItemsDefault,
			func(serving *testserver.TestServerOptions) {
				serving.ConflictWorker = conflicts.NewClient(down.URL, down.Client())
			}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			holding, lacking := rig.serving, rig.lacking
			failure.fail(&holding)
			failure.fail(&lacking)
			installed, _, _ := testserver.NewTestServer(t, holding)
			missing, _, _ := testserver.NewTestServer(t, lacking)
			target := forwardMergePath("Acme", "Widgets", failure.base, rig.from, tips["open"])
			seen := apitest.DispatchRequest(t, installed, http.MethodGet, target, nil, "bob")
			if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, seen); seen.Code != http.StatusOK || answer.Read || !strings.Contains(answer.Reason, failure.reason) {
				t.Errorf("answered a reader of both projects %d %+v, want read=false saying %q", seen.Code, answer, failure.reason)
			}
			rig.wantLacking(t, failure.name, installed, missing, target, tips["open"])
		})
	}

	rig.wantRechecked(t, forwardItemsDefault, tips["open"], tips["open"], 1)
}

// A base that is the head branch, in the repository itself, of a hidden pull request answers as a
// branch the repository lacks, unless it is the default branch, and so does a branch that no pull request
// has yet and whose name holds the key of a hidden issue.
func TestTheForwardMergeReadAnswersAHiddenPullRequestsBranchAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newForwardItemsRig(t, "hide-1-work", "legion/HIDE-1", "linked-work", "shared-work", "main", "legion/HIDE-1-next", "shown-1-work", "shown-1-own", "release",
		"legion/HIDE-99", "patch-1", "a fork's patch-1")
	pull := func(number int, branch, head, state, issue string) {
		t.Helper()
		apitest.SeedExec(t, rig.database, "the pull request of "+head, `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, event_at, checked_at)
			values ('Acme/Widgets', $1, $2, $3, 'stable', $4, nullif($5, ''), case when $5 = '' then 'none' else 'title' end, now(), now())`,
			number, rig.tips[head], branch, state, issue)
	}
	pull(1, "hide-1-work", "hide-1-work", "open", "HIDE-1")
	pull(2, "legion/HIDE-1", "legion/HIDE-1", "closed", "HIDE-1")
	pull(3, "linked-work", "linked-work", "open", "")
	pull(4, "shared-work", "shared-work", "open", "HIDE-1")
	pull(5, "shared-work", "shared-work", "open", "SHOWN-1")
	pull(6, "main", "main", "open", "HIDE-1")
	pull(7, forwardItemsDefault, forwardItemsDefault, "open", "HIDE-1")
	pull(8, "shown-1-work", "shown-1-work", "open", "SHOWN-1")
	pull(9, "patch-1", "a fork's patch-1", "open", "HIDE-1")
	pull(10, "shown-1-own", "shown-1-own", "open", "SHOWN-1")
	apitest.StorePullRequestWords(t, rig.database, "Acme/Widgets", 8, "SHOWN-1")
	apitest.StorePullRequestWords(t, rig.database, "Acme/Widgets", 10, "SHOWN-1")
	apitest.SeedExec(t, rig.database, "the last pull request's fork", `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, '', false from pull_request_heads where number = 9`)
	apitest.SeedExec(t, rig.database, "the hidden issue's links", `
		insert into issue_external_links (issue_key, url, kind) values
			('HIDE-1', 'https://GitHub.com/ACME/Widgets/pull/3/files', 'url'),
			('HIDE-1', 'https://github.com/acme/widgets/pull/8/files', 'url')`)
	verdict := func(branch string) api.ForwardMergesResponseForTest {
		return forwardItemsVerdict(rig.tips[branch], rig.from, rig.to, true)
	}

	rig.wantVerdict(t, "the control's repository", rig.missing, "alice", forwardItemsDefault, verdict(forwardItemsDefault))
	for _, hidden := range []struct{ name, branch string }{
		{"the branch of an open pull request", "hide-1-work"},
		{"the branch of a closed pull request", "legion/HIDE-1"},
		{"the branch of a pull request only an issue's link holds", "linked-work"},
		{"the branch of a hidden and a visible pull request", "shared-work"},
		{"a branch named main that is not the default", "main"},
		{"a branch without a pull request whose name holds a hidden issue's key", "legion/HIDE-1-next"},
		{"the branch of a visible issue's pull request that a hidden issue links", "shown-1-work"},
	} {
		t.Run(hidden.name, func(t *testing.T) {
			target, tip := forwardMergePath("Acme", "Widgets", hidden.branch, rig.from, rig.to), rig.tips[hidden.branch]
			rig.wantLacking(t, "before any reader's read", rig.installed, rig.missing, target, tip)
			rig.wantVerdict(t, "a repository that holds it", rig.installed, "bob", hidden.branch, verdict(hidden.branch))
			rig.wantLacking(t, "after a reader's read", rig.installed, rig.missing, target, tip)
		})
	}

	for _, shown := range []struct{ name, branch string }{
		{"the default branch, which heads a hidden pull request", forwardItemsDefault},
		{"the branch of a visible issue's pull request", "shown-1-own"},
		{"a branch of no pull request", "release"},
		{"a branch without a pull request whose name holds the key of no issue", "legion/HIDE-99"},
		{"a branch whose name a hidden pull request's fork gives its own", "patch-1"},
	} {
		t.Run(shown.name, func(t *testing.T) {
			rig.wantVerdict(t, "the repository", rig.installed, "carol", shown.branch, verdict(shown.branch))
		})
	}

	rig.wantRechecked(t, "hide-1-work", rig.to, rig.tips["hide-1-work"], 0)
}
