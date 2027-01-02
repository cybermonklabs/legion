//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

// TestTaskLaunchRechecksThePresentedCredentialAfterGitHubRead ends the daemon's token while
// GitHub holds the launch's answer. The refused launch is the second step of a named invocation, and
// its answer is still the one that a new request of the token gets, which names no step. That holds
// too where a new leader raised the project's fence meanwhile, GitHub answers a rate limit, and the
// fence refuses the transaction that records it: the answer names no project and no fence. The
// broker is asked before the launch's transaction opens, so the launch holds no lock meanwhile, and
// the ended token is refused before a run that went to another project's team is.
//
// Control: a recheck whose refusal is written as the handler's own names the first step.
func TestTaskLaunchRechecksThePresentedCredentialAfterGitHubRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		revoke         bool
		review         bool
		scopedContents bool
		raised         bool
		reassigned     bool
	}{
		{name: "live_credential"},
		{name: "revoked_credential", revoke: true},
		{name: "revoked_review_credential", revoke: true, review: true},
		{name: "revoked_review_contents_credential", revoke: true, review: true, scopedContents: true},
		{name: "revoked_review_credential_of_a_deposed_daemon", revoke: true, review: true, raised: true},
		{name: "revoked_credential_of_a_reassigned_run", revoke: true, reassigned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const selectedHead = apitest.TaskWorkflowHead
			const pinnedHead = apitest.LifecycleNextHead
			f := testserver.NewTaskWorkflowRig(t)
			project := core.LegionProjectOfForTest(f.Issue.Key)
			repo := apitest.SettlementRepo
			wantRepositoryID := apitest.TestRepositoryIDOf(repo)
			repoPath := "/repos/" + repo
			tokenPath := fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation)
			f.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, f.Handler, project, repo)
			task := map[string]any{"id": "work", "role": "implementer", "workspace": "worktree"}
			revision := ""
			githubPath := repoPath + "/git/ref/heads/main"
			githubStatus := http.StatusOK
			githubBody := fmt.Sprintf(`{"ref":"refs/heads/main","object":{"type":"commit","sha":%q}}`, selectedHead)
			if tc.review {
				const pull = apitest.SettlementPull
				task = map[string]any{"id": "work", "role": "reviewer", "repository": repo, "pull_request": pull}
				revision = selectedHead
				apitest.WriteHead(t, f.Database, repo, pull, revision, "open", f.Issue.Key)
				apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
				pullID := apitest.TestPullID(wantRepositoryID, pull)
				repository := fmt.Sprintf(`{"id":%d,"full_name":%q}`, wantRepositoryID, repo)
				githubPath = fmt.Sprintf("%s/pulls/%d", repoPath, pull)
				githubBody = fmt.Sprintf(`{"id":%d,"number":%d,"base":{"sha":%q,"repo":%s},"head":{"sha":%q,"repo":%s}}`,
					pullID, pull, pinnedHead, repository, revision, repository)
				apitest.SeedExec(t, f.Database, "record the current review base", `update pull_request_heads
					set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
					where repo = $1 and number = $2`, repo, pull, pinnedHead)
				apitest.HoldFixtureSignedLaunchObservation(t, f.Database, repo, pull)
			} else {
				apitest.WriteHead(t, f.Database, repo, apitest.SettlementPull, pinnedHead, "open", "")
			}
			f.SetPlan(t,
				task,
				map[string]any{"id": "pinned", "role": "implementer", "workspace": "worktree"},
			)
			team := uuid.NewString()
			bindingFor := func(attempt, revision string) report.Binding {
				return report.Binding{TeamRun: team, BindingID: uuid.NewString(),
					ReadinessRevision: f.LaunchRevision(t, attempt), Revision: revision}
			}
			attempt := f.Take(t, "work", team)
			var pinnedAttempt string
			var pinnedBinding report.Binding
			if !tc.revoke {
				pinnedAttempt = f.Take(t, "pinned", team)
				pinnedBinding = bindingFor(pinnedAttempt, pinnedHead)
			}
			binding := bindingFor(attempt, revision)

			broker := ciphertest.NewRig(t)
			daemonSession := core.LegionDaemonSessionPrefixForTest + project
			brokerURL := broker.DelegationReplica(t, ciphertest.DaemonExchangeAccount+"="+project+"="+ciphertest.ExchangePerson+"="+daemonSession)
			daemon := mintLaunchAuthorityDaemon(t, broker, brokerURL)
			verifierClock := clocktest.New(time.Now())
			verifierOptions := func(client *http.Client) func(*ciphertoken.Options) {
				return func(options *ciphertoken.Options) {
					options.BrokerURL = brokerURL
					options.Account = ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, broker.UIToken))
					options.Now = verifierClock.Now
					options.HTTP = client
				}
			}
			newVerifier := func(client *http.Client) *ciphertoken.Verifier {
				return apitest.StubBrokerTokens(t, f.BrokerTokens, verifierOptions(client))(f.Database)
			}
			owner := store.IssueOwner(f.Issue.Key)
			var introspections atomic.Int32
			var recheckArmed atomic.Bool
			verifier := newVerifier(&http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == ciphertoken.IntrospectPath {
					introspections.Add(1)
					if recheckArmed.Load() {
						var held bool
						var open int
						var err error
						if !testwait.Holds(2*time.Second, testwait.Poll, func() bool {
							held, open, err = launchHolds(t.Context(), f.Database, f.Issue.Key)
							return err == nil && !held && open == 0
						}) {
							t.Errorf("while the broker is asked after GitHub, the issue owner is held = %t and %d transactions stand open (%v), want neither", held, open, err)
						}
					}
				}
				return http.DefaultTransport.RoundTrip(r)
			})})
			deps := api.ServerDepsForTest(f.Served)
			deps.BrokerTokens = verifier
			if tc.raised {
				deps.CredentialCheck = time.Hour
			}

			githubStarted := make(chan struct{})
			githubReleased := make(chan struct{})
			githubAnswered := make(chan struct{})
			releaseGitHub := sync.OnceFunc(func() { close(githubReleased) })
			defer releaseGitHub()
			var githubReads atomic.Int32
			heldGitHub := func(w http.ResponseWriter, r *http.Request) {
				if githubReads.Add(1) != 1 {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				close(githubStarted)
				select {
				case <-githubReleased:
					if tc.raised {
						apitest.DiscoveryRateLimited.Write(w)
					} else {
						w.WriteHeader(githubStatus)
						_, _ = io.WriteString(w, githubBody)
					}
					close(githubAnswered)
				case <-r.Context().Done():
				}
			}

			launchGitHub := http.NewServeMux()
			launchGitHub.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				githubtest.Unexpected(t, w, r)
			})
			if tc.review {
				contentsID := wantRepositoryID
				if tc.scopedContents {
					contentsID++
					githubPath, githubStatus = tokenPath, http.StatusCreated
				}
				contents := fmt.Sprintf(`{"token":"ghs_review_contents","expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
					time.Now().Add(time.Hour).Format(time.RFC3339), contentsID, repo)
				if tc.scopedContents {
					githubBody = contents
				} else {
					launchGitHub.HandleFunc("GET "+githubPath, heldGitHub)
				}
				launchGitHub.HandleFunc("GET "+repoPath+"/installation", func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"id":%d,"app_slug":"dispatch-tour","permissions":{"contents":"read","pull_requests":"read","metadata":"read"}}`, apitest.TourInstallation)
				})
				launchGitHub.HandleFunc("GET "+repoPath, func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, contentsID, repo)
				})
				launchGitHub.HandleFunc("POST "+tokenPath, func(w http.ResponseWriter, r *http.Request) {
					var mint struct {
						RepositoryIDs []int64           `json:"repository_ids"`
						Permissions   map[string]string `json:"permissions"`
					}
					if err := json.NewDecoder(r.Body).Decode(&mint); err != nil {
						t.Errorf("decode GitHub token request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if len(mint.RepositoryIDs) == 0 {
						f.Github.Serve(w, r)
						return
					}
					if len(mint.RepositoryIDs) != 1 || mint.RepositoryIDs[0] != contentsID ||
						len(mint.Permissions) != 1 || mint.Permissions["contents"] != "read" {
						t.Errorf("GitHub token request selected repositories %v with permissions %v, want only %d and Contents read",
							mint.RepositoryIDs, mint.Permissions, contentsID)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if tc.scopedContents {
						heldGitHub(w, r)
						return
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, contents)
				})
				deps.ConflictWorker = conflicts.NewClient("http://conflict-worker.invalid", &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
					if tc.scopedContents {
						t.Errorf("unexpected conflict worker request %s %s", r.Method, r.URL.Path)
						return nil, errors.New("unexpected conflict worker request")
					}
					return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: http.NoBody}, nil
				})})
			} else {
				launchGitHub.HandleFunc("GET "+repoPath+"/installation", f.Github.Serve)
				launchGitHub.HandleFunc("GET "+repoPath, f.Github.Serve)
				launchGitHub.HandleFunc("POST "+tokenPath, f.Github.Serve)
				launchGitHub.HandleFunc("GET "+githubPath, heldGitHub)
			}
			var githubRequests atomic.Int32
			githubURL := githubtest.Server(t, githubtest.Spec{
				Record: func(*http.Request) { githubRequests.Add(1) },
				Handle: launchGitHub.ServeHTTP,
			})
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.tour", PEM: apitest.FixtureAppPEM(t)}, githubURL,
				githubapp.WithLimits(ratelimit.New(f.Database.Pool)))
			if err != nil {
				t.Fatalf("create launch GitHub client: %v", err)
			}
			deps.GitHub = client

			var freshHandler http.Handler
			if tc.revoke {
				freshHandler, _, _, _ = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
					BrokerTokens: apitest.StubBrokerTokens(t, f.BrokerTokens, verifierOptions(http.DefaultClient))})
			}
			invoked := func(request *http.Request) *http.Request {
				if tc.revoke {
					request.Header.Set("Dispatch-Invocation-Id", "a-note-and-a-launch")
					request.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("a", 64))
				}
				return request
			}
			note := invoked(f.RequestFor(t, http.MethodPost, "/comments", daemon, map[string]any{"body": "The launch follows."}))
			note.Header.Set(contracts.IdempotencyKeyHeader, "note")
			apitest.WantStatus(t, "the daemon's note before its launch", f.Serve(note), http.StatusCreated)

			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := pgx.BeginFunc(ctx, f.Database.Pool, func(tx pgx.Tx) error {
				if err := store.LockOwner(ctx, tx, owner); err != nil {
					return err
				}
				held, open, err := launchHolds(ctx, f.Database, f.Issue.Key)
				if err == nil && (!held || open == 0) {
					t.Errorf("the probe reports the issue owner held = %t and %d open transactions while the control transaction holds it, want both", held, open)
				}
				return err
			}); err != nil {
				t.Fatalf("check the owner lock probe against a held lock: %v", err)
			}
			request := invoked(f.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1", daemon, binding)).WithContext(ctx)
			presented, ok := ciphertoken.Presented(request)
			if !ok || presented != daemon.Token {
				t.Fatal("the launch did not present the minted daemon credential")
			}
			response := make(chan *httptest.ResponseRecorder, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				response <- f.Serve(request)
			}()
			t.Cleanup(func() { testwait.Receive(t, "the held launch handler to exit", finished) })
			select {
			case <-githubStarted:
			case early := <-response:
				t.Fatalf("the launch returned before reading GitHub %s: %d %s", githubPath, early.Code, early.Body.String())
			case <-ctx.Done():
				t.Fatalf("the launch did not reach GitHub %s: %v", githubPath, ctx.Err())
			}
			if free, err := apitest.IssueOwnerIsFree(ctx, f.Database, f.Issue.Key); err != nil || !free {
				t.Fatalf("issue owner lock free while GitHub held the response = %t, error %v, want a free lock", free, err)
			}

			if tc.raised {
				requireFenceAnswer(t, "the raise while GitHub holds the launch", f.Serve(daemon.Broker.Presenting(t, http.MethodPut,
					"/api/v2/projects/"+project+"/legion/fence", presented, map[string]any{"epoch": 1})), project, 1)
			}
			if tc.reassigned {
				apitest.SeedExec(t, f.Database, "give the launch's run to another project's team",
					`update workflow_task_attempts set team_project = 'ELSE' where issue_key = $1 and id = $2::uuid`, f.Issue.Key, attempt)
			}
			fresh := httptest.NewRecorder()
			if tc.revoke {
				revokeLaunchAuthorityToken(t, ctx, brokerURL, broker.UIToken, presented)
				if _, _, err := newVerifier(http.DefaultClient).LiveKeptUntil(ctx, request); !errors.Is(err, ciphertoken.ErrNotActive) {
					t.Fatalf("a fresh verifier checked the presented credential after revocation: %v, want an inactive token", err)
				}
				freshHandler.ServeHTTP(fresh, daemon.Broker.Presenting(t, http.MethodGet, "/api/v2/me", presented, nil).WithContext(ctx))
				apitest.RequireRefused(t, fresh, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
			}
			cached, _, err := verifier.LiveKeptUntil(ctx, request)
			if err != nil || cached.Session != daemonSession || !cached.LegionStatus ||
				len(cached.Projects) != 1 || cached.Projects[0] != project {
				t.Fatalf("cached credentials named session %q, projects %v and daemon scope %t (error %v), want %s with daemon scope for %s",
					cached.Session, cached.Projects, cached.LegionStatus, err, daemonSession, project)
			}
			const beforeTheRecheck = 2
			if calls := introspections.Load(); calls != beforeTheRecheck {
				t.Fatalf("broker introspections before releasing GitHub = %d, want one for admission and one for who holds the session, which the rig's own daemon proved for another person", calls)
			}

			recheckArmed.Store(true)
			releaseGitHub()
			answer := testwait.Receive(t, "the launch response after GitHub answered", response)
			recheckArmed.Store(false)
			select {
			case <-githubAnswered:
			default:
				t.Errorf("GitHub %s did not send the delayed response", githubPath)
			}
			var launches int
			var head string
			var repositoryID int64
			if err := f.Database.Pool.QueryRow(ctx, `select count(*), coalesce(max(placement->>'revision'), ''),
				coalesce(max((placement->>'repository_id')::bigint), 0)
				from workflow_run_launches where issue_key = $1 and run_id = $2::uuid`, f.Issue.Key, attempt).Scan(&launches, &head, &repositoryID); err != nil {
				t.Fatalf("read stored launches for %s: %v", attempt, err)
			}
			if tc.revoke {
				if answer.Code != http.StatusUnauthorized {
					t.Errorf("the launch with the revoked daemon credential returned %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE", answer.Code, answer.Body.String())
				} else {
					apitest.RequireRefused(t, answer, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
				}
				if answer.Body.String() != fresh.Body.String() {
					t.Errorf("the in-flight launch was refused with %s, want what the token's fresh request got: %s", answer.Body, fresh.Body)
				}
				if echoed := answer.Header().Values(contracts.IdempotencyKeyHeader); len(echoed) != 0 {
					t.Errorf("the refused launch names its key %q, want no key, as the refusal of a new request names none", echoed)
				}
				if launches != 0 {
					t.Errorf("the revoked daemon credential stored %d launches, want zero", launches)
				}
				if said := answer.Body.String(); strings.Contains(said, project) || strings.Contains(said, "fence") {
					t.Errorf("the refusal of the ended credential names its project or the fence: %s", said)
				}
				if limits := apitest.CountRows(t, f.Database, `select count(*) from github_rate_limits`); limits != 0 {
					t.Errorf("the launch stored %d GitHub rate limits, want none: GitHub answers one to the deposed daemon alone, whose record the fence refuses", limits)
				}
			} else {
				confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the live daemon's launch", answer, http.StatusOK))
				if confirmation.Placement == nil || confirmation.Placement.Workspace != "worktree" ||
					confirmation.Placement.Revision != selectedHead || confirmation.Placement.Repository != repo {
					t.Errorf("the live launch returned placement %+v, want a worktree for %s at %s", confirmation.Placement, repo, selectedHead)
				}
				if launches != 1 || head != selectedHead || repositoryID != wantRepositoryID {
					t.Errorf("the live daemon stored %d launches at %q for repository ID %d, want one at %q for repository ID %d",
						launches, head, repositoryID, selectedHead, wantRepositoryID)
				}
			}
			if calls := introspections.Load(); calls != beforeTheRecheck+1 {
				t.Errorf("broker introspections after GitHub answered = %d, want one fresh check more than the %d before it", calls, beforeTheRecheck)
			}
			if reads := githubReads.Load(); reads != 1 {
				t.Errorf("GitHub reads of %s = %d, want one", githubPath, reads)
			}

			if !tc.revoke {
				before := introspections.Load()
				beforeGitHub := githubRequests.Load()
				pinned := f.RequestFor(t, http.MethodPut, "/runs/"+pinnedAttempt+"/launches/1", daemon, pinnedBinding).WithContext(ctx)
				confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm a launch with a supplied revision", f.Serve(pinned), http.StatusOK))
				if confirmation.Placement == nil || confirmation.Placement.Revision != pinnedHead ||
					confirmation.Placement.RepositoryID != wantRepositoryID {
					t.Errorf("the launch with a supplied revision returned placement %+v, want head %s and repository ID %d",
						confirmation.Placement, pinnedHead, wantRepositoryID)
				}
				if calls := introspections.Load() - before; calls != 0 {
					t.Errorf("a launch with a supplied revision made %d extra broker introspections, want zero", calls)
				}
				if reads := githubRequests.Load() - beforeGitHub; reads != 0 {
					t.Errorf("a launch with a supplied revision made %d GitHub requests, want zero", reads)
				}
			}
		})
	}
}

func launchHolds(ctx context.Context, database *store.Store, issue string) (owner bool, transactions int, err error) {
	free, err := apitest.IssueOwnerIsFree(ctx, database, issue)
	if err != nil {
		return false, 0, err
	}
	err = database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
		where datname = current_database() and state like 'idle in transaction%'`).Scan(&transactions)
	return !free, transactions, err
}

func mintLaunchAuthorityDaemon(t *testing.T, broker *ciphertest.Rig, brokerURL string) testserver.TourCaller {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	projected := broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, uuid.NewString())
	answer := ciphertest.TokenForm(t, brokerURL, key, ciphertest.PodExchangeForm(projected, ""))
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("exchange the daemon's pod credential: HTTP %d, access token present = %t", answer.Status, answer.AccessToken != "")
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	return testserver.TourCaller{Token: answer.AccessToken, Broker: &testserver.BrokerCaller{Caller: caller, Jkt: caller.JKT()}}
}

func revokeLaunchAuthorityToken(t *testing.T, ctx context.Context, brokerURL, accountToken, presented string) {
	t.Helper()
	form := url.Values{
		"client_id":       {cipheroauth.ExchangeClientID},
		"token_type_hint": {"access_token"},
		"token":           {presented},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, brokerURL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("build the daemon credential revocation request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+accountToken)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("revoke the presented daemon credential: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("revoke the presented daemon credential: got HTTP %d, want 200 after commit", response.StatusCode)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatalf("read the credential revocation response: %v", err)
	}
}
