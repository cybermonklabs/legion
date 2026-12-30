//go:build testhooks

package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

type gatewayRawAttempt struct {
	Method, Path, Caller, Key, Nonce, Body, OriginBody string
	OriginStatus, DeliveredStatus                      int
}

func gatewayRawOrigin(handler http.Handler, r *http.Request, body string) *httptest.ResponseRecorder {
	forward := httptest.NewRequest(r.Method, r.URL.RequestURI(), strings.NewReader(body))
	forward.Header = r.Header.Clone()
	forward.Header.Set("Accept-Encoding", "identity")
	forward.Header.Del("Authorization")
	forward.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, forward)
	return response
}

func gatewayRawCLI(t *testing.T, url string, args ...string) apitest.CliRun {
	t.Helper()
	return apitest.RunDispatchCLIWithCredential(t, url, apitest.DecidingSession, t.TempDir(), append(gatewayCLIProxyEnv(), "DISPATCH_TOKEN=fixture-raw-caller"), append([]string{"api"}, args...)...)
}

func gatewayRawPost(t *testing.T, url, path string, body any) apitest.CliRun {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return gatewayRawCLI(t, url, "--method", "POST", "--path", path, "--body", string(encoded))
}

func gatewayRawReadIngress(t *testing.T, w http.ResponseWriter, r *http.Request, path string) (gatewayRawAttempt, bool) {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	attempt := gatewayRawAttempt{Method: r.Method, Path: r.URL.RequestURI(), Caller: "alice", Key: r.Header.Get(contracts.IdempotencyKeyHeader), Nonce: r.Header.Get("X-Dispatch-Write-Request"), Body: string(body)}
	if err != nil || attempt.Method != http.MethodPost || attempt.Path != path || attempt.Key != "" || r.Header.Get("Authorization") != "Bearer fixture-raw-caller" {
		t.Errorf("unexpected raw ingress: method=%s path=%s keyed=%t error=%v", attempt.Method, attempt.Path, attempt.Key != "", err)
		w.WriteHeader(http.StatusBadRequest)
		return attempt, false
	}
	return attempt, true
}

func TestGatewayRawUUIDCLIThroughMountedDispatch(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked-first=%t", blocked), func(t *testing.T) {
			handler, database, _ := testserver.PreconditionTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A conditional edit", "before")
			artifact := issue.PrimaryArtifactID
			path := "/api/v1/artifacts/" + artifact + "/edits"
			readPath := "/api/v1/artifacts/" + artifact + "/text"
			const summary = "Replace the word once"
			original := apitest.ReadDocumentPrecondition(t, handler, artifact)
			var mu sync.Mutex
			var attempts []gatewayRawAttempt
			var restores int
			countNamed := func() int {
				var n int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1 and summary = $2 and markdown = 'writer' || chr(10)`, artifact, summary).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet && r.URL.RequestURI() == readPath {
					answer := gatewayRawOrigin(handler, r, "")
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				attempt, valid := gatewayRawReadIngress(t, w, r, path)
				if !valid {
					return
				}
				defer func() { attempts = append(attempts, attempt) }()
				if len(attempts) == 0 && blocked {
					attempt.DeliveredStatus = http.StatusTooManyRequests
					gatewayQuota(w)
					return
				}
				answer := gatewayRawOrigin(handler, r, attempt.Body)
				attempt.OriginStatus, attempt.OriginBody = answer.Code, answer.Body.String()
				apitest.WantStatus(t, "apply the conditional edit", answer, http.StatusOK)
				if len(attempts) != 0 {
					attempt.DeliveredStatus = answer.Code
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				if current := apitest.ReadDocumentPrecondition(t, handler, artifact); current.Markdown != "writer\n" || countNamed() != 1 {
					t.Errorf("before masking the first 200: text=%q, named versions=%d", current.Markdown, countNamed())
				}
				back := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
					"ops":     []map[string]string{{"op": "replace", "find": "writer", "with": "before"}},
					"summary": "Restore the starting text",
				}, "bob")
				apitest.WantStatus(t, "a separate actor restores the initial document", back, http.StatusOK)
				restores++
				if restored := apitest.ReadDocumentPrecondition(t, handler, artifact); restored != original {
					t.Errorf("restored text and token = %+v, want %+v before releasing 429", restored, original)
				}
				attempt.DeliveredStatus = http.StatusTooManyRequests
				gatewayQuota(w)
			}))
			defer server.Close()
			run := gatewayRawPost(t, server.URL, path, map[string]any{
				"ops":          []map[string]string{{"op": "replace", "find": "before", "with": "writer"}},
				"summary":      summary,
				"precondition": map[string]string{"document": original.Token},
			})
			current := apitest.ReadDocumentPrecondition(t, handler, artifact)
			cliRead := gatewayRawCLI(t, server.URL, "--path", readPath)
			mu.Lock()
			defer mu.Unlock()
			wantNamed := 1
			if blocked {
				wantNamed = 0
			}
			t.Logf("edit ingress=%+v restores=%d named=%d final=%+v CLI=%s", attempts, restores, countNamed(), current, run)
			if len(attempts) != 1 || restores != wantNamed || countNamed() != wantNamed || current != original {
				t.Errorf("want one application send, %d named version and restoration writes, and the original text/token", wantNamed)
			}
			var read apitest.DocumentPreconditionRead
			if cliRead.Code != 0 || json.Unmarshal([]byte(cliRead.Stdout), &read) != nil || read != current {
				t.Errorf("CLI /text read-back must match the independent text and token %+v: %s", current, cliRead)
			}
			if printed := run.Stdout + run.Stderr; run.Code != 1 || !strings.Contains(printed, "429") || !strings.Contains(printed, "FIRST_QUOTA") || !strings.Contains(printed, readPath) {
				t.Errorf("want the first 429 and direct UUID read-back: %s", run)
			}
		})
	}
}

type gatewayStoredHeadFailure struct {
	docs.VersionedStore
	room  string
	armed atomic.Bool
	hits  atomic.Int32
}

func (p *gatewayStoredHeadFailure) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if p.armed.Load() && room == p.room && p.armed.CompareAndSwap(true, false) {
		p.hits.Add(1)
		return persistence.LoadResult{}, errors.New("fixture lost the stored-head read after commit")
	}
	return p.VersionedStore.Load(ctx, room)
}

func TestGatewayRawEditLossCLIThroughMountedDispatch(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"known-loss", "unknown-loss", "uncontended", "no-op"} {
		t.Run(variant, func(t *testing.T) {
			var fault *gatewayStoredHeadFailure
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, DocsTestOptions: apitest.DocsTestOptions{
				DocumentTestHooks: true, BrowserPeers: true,
				Persistence: func(database *store.Store) docs.VersionedStore {
					fault = &gatewayStoredHeadFailure{VersionedStore: docs.NewPgVersioned(database)}
					return fault
				},
			}})
			documents := deps.Docs.(*docs.Service)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An edit loss verdict", "Alpha paragraph.\n\nBravo paragraph.\n")
			artifact := issue.PrimaryArtifactID
			fault.room = artifact
			base := "/api/v1/artifacts/" + artifact
			path, readPath := base+"/edits", base+"/text"
			changed := "Alpha paragraph edited."
			if variant == "known-loss" {
				peer := apitest.ConnectBrowserPeer(t, documents, artifact)
				t.Cleanup(peer.Close)
			}
			initial := apitest.ReadDocumentPrecondition(t, handler, artifact)
			blocks := apitest.ReadDocumentPreconditionBlocks(t, handler, artifact)
			if len(blocks) < 2 {
				t.Fatal("fixture needs separate Alpha and Bravo blocks")
			}
			var mu sync.Mutex
			var attempts []gatewayRawAttempt
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet && r.URL.RequestURI() == readPath {
					answer := gatewayRawOrigin(handler, r, "")
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				attempt, valid := gatewayRawReadIngress(t, w, r, path)
				if !valid {
					return
				}
				answer := gatewayRawOrigin(handler, r, attempt.Body)
				attempt.OriginStatus, attempt.DeliveredStatus, attempt.OriginBody = answer.Code, answer.Code, answer.Body.String()
				attempts = append(attempts, attempt)
				gatewayCopyReply(w, answer, answer.Code)
			}))
			defer server.Close()
			const summary = "Observe the loss verdict"
			park := variant == "known-loss" || variant == "unknown-loss"
			if park {
				if err := documents.ArmLiveWritePause(artifact, docs.PauseAfterCommit); err != nil {
					t.Fatal(err)
				}
				defer documents.ReleaseLiveWritePause(artifact, docs.PauseAfterCommit)
			}
			result := make(chan apitest.CliRun, 1)
			body := map[string]any{
				"ops":          []map[string]string{{"op": "replace", "find": "Alpha paragraph.", "with": changed}},
				"summary":      summary,
				"precondition": map[string]string{"document": initial.Token},
			}
			if variant == "no-op" {
				body = map[string]any{"ops": []any{}}
			}
			go func() { result <- gatewayRawPost(t, server.URL, path, body) }()
			if park {
				if err := documents.AwaitLiveWriteParked(testwait.Context(t), artifact, docs.PauseAfterCommit); err != nil {
					t.Fatal(err)
				}
				var snapshot string
				if err := database.Pool.QueryRow(t.Context(), `select markdown from artifact_versions where artifact_id = $1 and summary = $2`, artifact, summary).Scan(&snapshot); err != nil || !strings.Contains(snapshot, changed) {
					t.Fatalf("committed edit before publication: %q %v", snapshot, err)
				}
				if variant == "known-loss" {
					apitest.RemoveBlockAsABrowserDoes(t, documents, artifact, blocks[0].ID)
				} else {
					fault.armed.Store(true)
				}
				if released, err := documents.ReleaseLiveWritePause(artifact, docs.PauseAfterCommit); err != nil || !released {
					t.Fatalf("release post-commit pause: %t %v", released, err)
				}
			}
			run := testwait.Receive(t, "the raw edit command to exit", result)
			current := apitest.ReadDocumentPrecondition(t, handler, artifact)
			cliRead := gatewayRawCLI(t, server.URL, "--path", readPath)
			mu.Lock()
			defer mu.Unlock()
			t.Logf("loss fixture %s ingress=%+v fault hits=%d live=%q CLI=%s", variant, attempts, fault.hits.Load(), current.Markdown, run)
			if len(attempts) != 1 || attempts[0].OriginStatus != http.StatusOK {
				t.Fatalf("want one real change response: %+v", attempts)
			}
			var answer struct {
				Changed bool
				Version *struct{ Number int }
				Lost    json.RawMessage `json:"lost_ops"`
			}
			if err := json.Unmarshal([]byte(attempts[0].OriginBody), &answer); err != nil {
				t.Fatal(err)
			}
			wantLost, wantExit := "[]", 0
			switch variant {
			case "known-loss":
				wantLost, wantExit = "[0]", 1
			case "unknown-loss":
				wantLost, wantExit = "null", 1
			case "no-op":
				wantLost = "null"
			}
			if string(answer.Lost) != wantLost || answer.Changed != (variant != "no-op") ||
				(answer.Version != nil) != (variant != "no-op") || answer.Version != nil && answer.Version.Number < 1 {
				t.Errorf("wrong committed edit verdict: %s", attempts[0].OriginBody)
			}
			if variant == "unknown-loss" && fault.hits.Load() != 1 {
				t.Error("the real stored-head read did not take the planted post-commit fault")
			}
			if variant == "no-op" && current != initial || !strings.Contains(current.Markdown, "Bravo paragraph.") ||
				variant != "no-op" && strings.Contains(current.Markdown, changed) != (variant != "known-loss") {
				t.Errorf("unexpected live document: %q", current.Markdown)
			}
			if cliRead.Code != 0 || !strings.Contains(cliRead.Stdout, current.Token) {
				t.Errorf("authorized raw edit read-back: %s", cliRead)
			}
			if output := run.Stdout + run.Stderr; run.Code != wantExit || (wantExit == 1 && (!strings.Contains(output, readPath) || !strings.Contains(output, "200"))) {
				t.Errorf("want exit %d and read-back on unknown: %s", wantExit, run)
			}
		})
	}
}

func TestGatewayImportStatusCLIThroughMountedDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, external, storedLink string
		substitute                 bool
	}{
		{"ascii", "acme/widgets#73", "", false},
		{"status-substituted", "acme/widgets#73", "", true},
		{"unicode", "ACME/Wİdgets.git#73", "", false},
		{"mixed-case-stored-link", "ACME/Wİdgets.git#73", "https://github.com/acme/Wİdgets/issues/73", false},
		{"mixed-case-status-substituted", "ACME/Wİdgets.git#73", "https://github.com/acme/Wİdgets/issues/73", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			const repo = "acme/widgets"
			const path = "/api/v1/issues"
			project := core.LegionProjectOfForTest(rig.Issue.Key)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, project, repo)
			rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
			})
			unread := testserver.ServeOriginalPull(t, rig, http.StatusNotFound, "")
			body := map[string]any{"project": project, "title": "The imported pull", "external": repo + "#73"}
			created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, "alice")
			rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "import while its pull is unreadable", created, http.StatusCreated)).Key
			if unread.Load() != 1 || testserver.ReadOriginalPullWorkflow(t, rig).OpeningPullRequest != nil {
				t.Fatal("fixture did not start with an unresolved opening pull")
			}
			apitest.SeedExec(t, rig.Database, "set up an import from before the typed creation fact", `update events set payload = payload - 'opening_github_reference' where issue_key = $1 and type = 'issue.created'`, rig.Issue.Key)
			wantLink := model.ExternalLink{URL: "https://github.com/acme/widgets/issues/73", Kind: "github_issue"}
			if tc.storedLink != "" {
				wantLink.URL = tc.storedLink
				patched := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path+"/"+rig.Issue.Key,
					map[string]any{"external_links": []model.ExternalLink{wantLink}}, "alice")
				saved := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "save the mixed-case link", patched, http.StatusOK))
				if !slices.Contains(saved.ExternalLinks, wantLink) {
					t.Fatalf("the issue update did not save the original spelling: %+v", saved.ExternalLinks)
				}
			}
			verified := testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			body["external"] = tc.external
			issueCount := func() int {
				var n int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issues where project_key = $1`, project).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := issueCount()
			readPath := path + "?project=" + project
			var mu sync.Mutex
			var attempts []gatewayRawAttempt
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet && r.URL.RequestURI() == readPath {
					answer := gatewayRawOrigin(rig.Handler, r, "")
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				attempt, valid := gatewayRawReadIngress(t, w, r, path)
				if !valid {
					return
				}
				answer := gatewayRawOrigin(rig.Handler, r, attempt.Body)
				attempt.OriginStatus, attempt.OriginBody, attempt.DeliveredStatus = answer.Code, answer.Body.String(), answer.Code
				if encoding := answer.Header().Get("Content-Encoding"); encoding != "" {
					t.Errorf("the origin did not honor identity encoding: %q", encoding)
					attempts = append(attempts, attempt)
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				found := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "reimport and commit opening reference verification", answer, http.StatusOK))
				if !slices.Contains(found.ExternalLinks, wantLink) ||
					answer.Header().Get("X-Dispatch-Write-Receipt") == "" {
					t.Errorf("the existing import did not return a bound reply for the stored link: %v", found.ExternalLinks)
				}
				opening := testserver.ReadOriginalPullWorkflow(t, rig).OpeningPullRequest
				if found.Key != rig.Issue.Key || found.Title != body["title"] || opening == nil || opening.Repository != repo || opening.Number != 73 || opening.RepositoryID == 0 || opening.PullID == 0 || issueCount() != before {
					t.Errorf("committed import read before delivery: key=%s title=%q opening=%+v issue count=%d", found.Key, found.Title, opening, issueCount())
				}
				if tc.substitute {
					attempt.DeliveredStatus = http.StatusCreated
				}
				attempts = append(attempts, attempt)
				gatewayCopyReply(w, answer, attempt.DeliveredStatus)
			}))
			defer server.Close()
			run := gatewayRawPost(t, server.URL, path, body)
			read := gatewayRawCLI(t, server.URL, "--path", readPath)
			mu.Lock()
			defer mu.Unlock()
			t.Logf("import ingress=%+v authorized project read=%s CLI=%s", attempts, read, run)
			if len(attempts) != 1 || issueCount() != before || verified.Load() != 1 || read.Code != 0 || !strings.Contains(read.Stdout, rig.Issue.Key) {
				t.Fatalf("want one origin import, one opening pull lookup, no new issue and its project read-back: ingress=%d issue count=%d->%d pull lookups=%d read exit=%d key found=%t",
					len(attempts), before, issueCount(), verified.Load(), read.Code, strings.Contains(read.Stdout, rig.Issue.Key))
			}
			if tc.substitute {
				if output := run.Stdout + run.Stderr; run.Code != 1 || !strings.Contains(output, "201") || !strings.Contains(output, readPath) {
					t.Errorf("want status-only substitution to be unknown with a project read-back: %s", run)
				}
			} else if run.Code != 0 || !strings.Contains(run.Stdout, rig.Issue.Key) {
				t.Errorf("want the genuine existing-import 200: %s", run)
			}
		})
	}
}

func TestGatewayRawIssueAdmissionCLIThroughMountedDispatch(t *testing.T) {
	t.Parallel()
	const target, other = "PROJA", "PROJB"
	const path = "/api/v1/issues"
	const title, otherTitle = "The issue requested by this command", "An unrelated issue in the other project"
	for _, tc := range []struct {
		name, token, code string
		status, entries   int
	}{
		{"broker", "unavailable", "BROKER_UNAVAILABLE", 503, 0},
		{"proof", "authorized", "PROOF_STORE_UNAVAILABLE", 503, 0},
		{"limiter", "authorized", "BROKER_TOKEN_RATE_LIMITED", 429, 0},
		{"neither-scope", "unscoped", "ISSUE_CREATE_SCOPE_REQUIRED", 403, 0},
		{"other-project-scope", "other-project", "ISSUE_CREATE_SCOPE_REQUIRED", 403, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(time.Now())
			proof := &gatewayFaultingProofStore{}
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssuesTestOptions: apitest.IssuesTestOptions{IssueCreateScope: true}}, func(o *ciphertoken.Options) {
				o.Now = clock.Now
				switch tc.name {
				case "proof":
					proof.store = o.Replay
					o.Replay = proof
				case "limiter":
					o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
				}
			})
			apitest.CreateTestProject(t, rig.Handler, target, other)
			apitest.WantStatus(t, "seed the unrelated issue", rig.AsPerson(t, http.MethodPost, path,
				map[string]any{"project": other, "title": otherTitle}), http.StatusCreated)
			caller := testserver.NewBrokerCaller(t)
			rig.Broker.Says("authorized", apitest.LiveIssueCreateToken(caller.Jkt, target, "ses_scope_fixture"))
			rig.Broker.Says("other-project", apitest.LiveIssueCreateToken(caller.Jkt, other, "ses_scope_fixture"))
			unscoped := apitest.LiveNamedToken(caller.Jkt)
			unscoped.Session, unscoped.Projects, unscoped.Scope = "ses_scope_fixture", []string{target}, ""
			rig.Broker.Says("unscoped", unscoped)
			rig.Broker.Answers("unavailable", func(w http.ResponseWriter) {
				w.Header().Set("Retry-After", "60")
				core.WriteJSON(w, http.StatusServiceUnavailable, core.ErrorBody{Code: "UNAVAILABLE", Error: "the fixture broker could not verify the credential"})
			})
			if tc.name == "proof" {
				proof.blocked.Store(true)
			}
			if tc.name == "limiter" {
				primer := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", "inactive-primer", nil))
				apitest.RequireRefused(t, primer, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
			}
			count := func(project string) int {
				var rows int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from issues where project_key = $1`, project).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			var mu sync.Mutex
			var attempts []gatewayRawAttempt
			entries := 0
			mount := gatewayMount(t, rig.Served, "POST /api/v1/issues", func() { entries++ }, false)
			token := tc.token
			readPath, otherReadPath := path+"?project="+target, path+"?project="+other
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet && (r.URL.RequestURI() == readPath || r.URL.RequestURI() == otherReadPath) {
					answer := rig.AsPerson(t, http.MethodGet, r.URL.RequestURI(), nil)
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				attempt, valid := gatewayRawReadIngress(t, w, r, path)
				if !valid {
					return
				}
				forward := caller.Presenting(t, r.Method, r.URL.RequestURI(), token, nil)
				forward.Body = io.NopCloser(strings.NewReader(attempt.Body))
				forward.ContentLength = int64(len(attempt.Body))
				forward.Header.Set("Content-Type", r.Header.Get("Content-Type"))
				if attempt.Nonce != "" {
					forward.Header.Set("X-Dispatch-Write-Request", attempt.Nonce)
				}
				answer := httptest.NewRecorder()
				mount.ServeHTTP(answer, forward)
				attempt.OriginStatus, attempt.DeliveredStatus, attempt.OriginBody = answer.Code, answer.Code, answer.Body.String()
				attempts = append(attempts, attempt)
				gatewayCopyReply(w, answer, answer.Code)
			}))
			defer server.Close()
			body := map[string]any{"project": target, "title": title, "force": true}
			run := gatewayRawPost(t, server.URL, path, body)
			read := gatewayRawCLI(t, server.URL, "--path", readPath)
			otherRead := gatewayRawCLI(t, server.URL, "--path", otherReadPath)
			mu.Lock()
			t.Logf("issue admission ingress/origin=%+v handler=%d stored target/other=%d/%d read=%s other-read=%s CLI=%s",
				attempts, entries, count(target), count(other), read, otherRead, run)
			if len(attempts) != 1 || entries != tc.entries || count(target) != 0 || count(other) != 1 {
				mu.Unlock()
				t.Fatalf("want one ingress and origin call, %d handler entries and zero issue effects", tc.entries)
			}
			var refusal apitest.RefusalAnswer
			attempt := attempts[0]
			token = "authorized"
			mu.Unlock()
			if err := json.Unmarshal([]byte(attempt.OriginBody), &refusal); err != nil || refusal.Error == "" || refusal.Code != tc.code || attempt.OriginStatus != tc.status {
				t.Fatalf("wrong mounted pre-effect response: %+v", attempt)
			}
			if (proof.faults.Load() == 1) != (tc.name == "proof") {
				t.Errorf("want exactly one proof recording failure for the proof branch, got %d", proof.faults.Load())
			}
			if read.Code != 0 || strings.Contains(read.Stdout, title) || strings.Contains(read.Stdout, otherTitle) ||
				otherRead.Code != 0 || !strings.Contains(otherRead.Stdout, otherTitle) {
				t.Errorf("project-filtered signed-in reads: %s and %s", read, otherRead)
			}
			if output := run.Stdout + run.Stderr; run.Code != 1 || !strings.Contains(output, tc.code) ||
				!strings.Contains(output, strconv.Itoa(tc.status)) || !strings.Contains(output, readPath) ||
				strings.Contains(output, "before the result handler ran") || strings.Contains(output, "nothing was stored") {
				t.Errorf("want unknown with HTTP %d %s and runnable issue read-back: %s", tc.status, tc.code, run)
			}
			proof.blocked.Store(false)
			if tc.name == "limiter" {
				clock.Advance(time.Minute)
			}
			positive := gatewayRawPost(t, server.URL, path, body)
			read = gatewayRawCLI(t, server.URL, "--path", readPath)
			mu.Lock()
			defer mu.Unlock()
			if len(attempts) != 2 || attempts[1].OriginStatus != http.StatusCreated || entries != tc.entries+1 ||
				count(target) != 1 || count(other) != 1 || positive.Code != 0 ||
				read.Code != 0 || !strings.Contains(read.Stdout, title) || strings.Contains(read.Stdout, otherTitle) {
				t.Errorf("restoring admission must write the one issue and make it readable: ingress/origin=%+v handler=%d CLI=%s read=%s", attempts, entries, positive, read)
			}
		})
	}
}
