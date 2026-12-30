//go:build testhooks

package gateway_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const (
	gatewayResultPlaceholder = "agent-secrets-placeholder-result-Run4242abcdefghijklmnopqrstu"
	specResultsOtherCommit   = "89abcdef0123456789abcdef0123456789abcdef"
	otherJobsCheck           = "second-probe-passes"
)

func gatewayCLIProxyEnv() []string {
	var env []string
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		if value, set := os.LookupEnv(name); set {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func gatewayCopyReply(w http.ResponseWriter, response *httptest.ResponseRecorder, status int) {
	for key, values := range response.Header() {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(response.Body.Bytes())
}

func gatewayQuota(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	core.WriteJSON(w, http.StatusTooManyRequests, core.ErrorBody{Code: "FIRST_QUOTA", Error: "the gateway could not confirm this request"})
}

func gatewayMount(t *testing.T, served *api.ServerForTest, name string, enter func(), pad bool) http.Handler {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Method+" "+route.Pattern != name {
			continue
		}
		handle := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			enter()
			if !pad {
				handle(w, r)
				return
			}
			answer := httptest.NewRecorder()
			handle(answer, r)
			if answer.Code == http.StatusCreated {
				answer.Body.WriteString(strings.Repeat(" ", core.KeyedAnswerKeptForTest+1))
				answer.Header().Del("Content-Length")
			}
			gatewayCopyReply(w, answer, answer.Code)
		}
		mounted := http.NewServeMux()
		mounted.Handle(name, api.ServerRouteHandlerForTest(served, route))
		return mounted
	}
	t.Fatalf("the original route %s is absent", name)
	return nil
}

type gatewayFaultingProofStore struct {
	store interface {
		CheckAndSetDPoPProofUsed(context.Context, string, string, string, string, string, time.Time) (bool, error)
	}
	blocked atomic.Bool
	faults  atomic.Int64
}

func (s *gatewayFaultingProofStore) CheckAndSetDPoPProofUsed(ctx context.Context, jti, htm, htu, jkt, issuer string, until time.Time) (bool, error) {
	if s.blocked.Load() {
		s.faults.Add(1)
		return false, fmt.Errorf("record DPoP proof: %w", &pgconn.PgError{Severity: "FATAL", Code: "57P01", Message: "terminating connection due to administrator command"})
	}
	return s.store.CheckAndSetDPoPProofUsed(ctx, jti, htm, htu, jkt, issuer, until)
}

func TestGatewayResultCLIThroughMountedDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                              string
		mixed                             bool
		limiter                           time.Duration
		wantIngress, wantOrigin, wantRows int
		status                            int
		code                              string
	}{
		{"blocked-invalid", false, 0, 1, 0, 0, 201, "ANSWER_INVALID"},
		{"committed-invalid", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"blocked-quota-invalid", true, 0, 2, 0, 0, 429, "FIRST_QUOTA"},
		{"committed-quota-invalid", true, 0, 2, 1, 1, 429, "FIRST_QUOTA"},
		{"delivered-status-only", false, 0, 1, 1, 1, 200, "ANSWER_INVALID"},
		{"foreign-run", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"quota-foreign-run", true, 0, 2, 1, 1, 429, "FIRST_QUOTA"},
		{"foreign-project", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"foreign-commit", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"foreign-check", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"foreign-verdict", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"foreign-observed", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"foreign-repository", false, 0, 1, 1, 1, 201, "ANSWER_INVALID"},
		{"kept-receipt", false, 0, 1, 1, 1, 0, ""},
		{"quota-kept-receipt", true, 0, 2, 1, 1, 0, ""},
		{"marker", false, 0, 1, 2, 1, 409, "KEY_COMMITTED"},
		{"quota-marker", true, 0, 2, 2, 1, 429, "FIRST_QUOTA"},
		{"not-kept", false, 0, 1, 2, 1, 201, "ANSWER_NOT_KEPT"},
		{"quota-not-kept", true, 0, 2, 2, 1, 429, "FIRST_QUOTA"},
		{"clean-limiter-60", false, 60 * time.Second, 1, 1, 0, 429, "BROKER_TOKEN_RATE_LIMITED"},
		{"quota-limiter-60", true, 60 * time.Second, 2, 2, 1, 429, "FIRST_QUOTA"},
		{"reset-limiter-60", false, 60 * time.Second, 2, 2, 1, 429, "BROKER_TOKEN_RATE_LIMITED"},
		{"quota-limiter-35-replay", true, 35 * time.Second, 3, 3, 1, 0, ""},
		{"quota-limiter-35-invalid", true, 35 * time.Second, 3, 3, 1, 429, "FIRST_QUOTA"},
		{"quota-limiter-35-incomplete", true, 35 * time.Second, 2, 2, 1, 429, "FIRST_QUOTA"},
		{"clean-broker-503", false, 0, 1, 1, 0, 503, "BROKER_UNAVAILABLE"},
		{"quota-broker-503", true, 0, 2, 2, 1, 429, "FIRST_QUOTA"},
		{"reset-broker-503", false, 0, 2, 2, 1, 503, "BROKER_UNAVAILABLE"},
		{"clean-proof-503", false, 0, 0, 0, 0, 503, "PROOF_STORE_UNAVAILABLE"},
		{"quota-proof-503", true, 0, 0, 0, 1, 429, "FIRST_QUOTA"},
		{"reset-proof-503", false, 0, 0, 0, 1, 503, "PROOF_STORE_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := clocktest.New(time.Now())
			reset := strings.HasPrefix(tc.name, "reset-")
			isBrokerFault := strings.HasSuffix(tc.name, "broker-503")
			isProofFault := strings.HasSuffix(tc.name, "proof-503")
			const brokerFaultToken = "fixture-results-introspection-unavailable"
			proof := &gatewayFaultingProofStore{}
			rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{}, func(o *ciphertoken.Options) {
				o.Now = clock.Now
				if isProofFault {
					proof.store = o.Replay
					o.Replay = proof
				}
				if tc.limiter != 0 {
					o.AddressLimit = ratelimit.Limit{Every: tc.limiter, Burst: 1}
				}
			})
			if isBrokerFault {
				rig.Broker.Answers(brokerFaultToken, func(w http.ResponseWriter) {
					w.Header().Set("Retry-After", "60")
					core.WriteJSON(w, http.StatusServiceUnavailable, core.ErrorBody{Code: "UNAVAILABLE", Error: "the fixture broker could not verify the credential"})
				})
			}
			const expectedRun, foreignRun = 9007199254740992, 9007199254740993
			const observed = "the mounted probe passed"
			for _, id := range []int64{expectedRun, foreignRun} {
				rig.Github.CheckRuns[id] = apitest.SpecCheckRunAnswer{Name: "go-checks", HeadSHA: apitest.SpecResultsCommit}
			}
			tokenFor := func(id int64) string {
				return rig.Token(func(a *ciphertoken.Introspection) { a.CI.CheckRunID = strconv.FormatInt(id, 10) })
			}
			intended, renewed, foreign := tokenFor(expectedRun), tokenFor(expectedRun), tokenFor(foreignRun)
			foreignFact := strings.TrimPrefix(tc.name, "foreign-")
			seedProject, seedCommit, seedCheck := apitest.SpecResultsProject, apitest.SpecResultsCommit, apitest.ProbeCheck
			seedVerdict, seedObserved, seedRepo := "pass", observed, apitest.SpecResultsRepository
			switch foreignFact {
			case "project":
				seedProject = "OTHER"
			case "commit":
				seedCommit = specResultsOtherCommit
				rig.Github.CheckRuns[expectedRun] = apitest.SpecCheckRunAnswer{Name: "go-checks", HeadSHA: seedCommit}
				rig.Github.Files[seedCommit] = apitest.SpecResultsFiles
			case "check":
				seedCheck = otherJobsCheck
				rig.Github.CheckRuns[expectedRun] = apitest.SpecCheckRunAnswer{Name: "envoy-go", HeadSHA: seedCommit}
			case "verdict":
				seedVerdict = "fail"
			case "observed":
				seedObserved = "the other observation"
			case "repository":
				seedRepo = "example-org/other-repo"
			}
			if seedProject != apitest.SpecResultsProject || seedRepo != apitest.SpecResultsRepository {
				apitest.WantStatus(t, "set the seed project's admitted repository", rig.AsPerson(t, http.MethodPut,
					"/api/v1/projects/"+seedProject+"/default-repository", map[string]string{"repo": seedRepo}), http.StatusOK)
			}
			seedToken := rig.Token(func(a *ciphertoken.Introspection) {
				a.Projects = []string{seedProject}
				a.CI.CheckRunID = strconv.FormatInt(expectedRun, 10)
				a.CI.SHA = seedCommit
				a.CI.Repository = seedRepo
				a.CI.WorkflowRef = seedRepo + "/" + apitest.SpecResultsWorkflowPath + "@refs/heads/topic"
				a.Session = "ci-results:" + seedRepo + "/" + apitest.SpecResultsWorkflowPath
			})
			path := "/api/v1/projects/" + apitest.SpecResultsProject + "/results"
			var entries int
			pad := strings.HasSuffix(tc.name, "not-kept")
			mounted := gatewayMount(t, rig.Served, "POST /api/v1/projects/{key}/results", func() { entries++ }, pad)
			readPath := path + "?commit=" + apitest.SpecResultsCommit + "&check=" + apitest.ProbeCheck
			primer := func() {
				spent := rig.Serve(rig.Caller.Presenting(t, http.MethodGet, "/api/v1/whoami", "fixture-inactive-primer", nil))
				apitest.RequireRefused(t, spent, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
			}
			if tc.limiter != 0 && !tc.mixed && !reset {
				primer()
			}
			type attempt struct {
				Method, Path, Caller, Key, Body, OriginCode        string
				Origin, Delivered, Stored, Introspections, Handler int
				OriginReplies                                      []string
			}
			var mu sync.Mutex
			var attempts []attempt
			var origin, stored int
			var id string
			var firstAt, thirdAt time.Time
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet && r.URL.RequestURI() == readPath && r.Header.Get("Authorization") == "Bearer reader-fixture" {
					_, read := rig.GetResults(t, apitest.SpecResultsProject, apitest.SpecResultsCommit, apitest.ProbeCheck)
					gatewayCopyReply(w, read, read.Code)
					return
				}
				body, err := io.ReadAll(r.Body)
				a := attempt{Method: r.Method, Path: r.URL.RequestURI(), Caller: "result-grant", Key: r.Header.Get(contracts.IdempotencyKeyHeader), Body: string(body)}
				if err != nil || a.Method != http.MethodPost || a.Path != path || a.Key == "" || r.Header.Get("Authorization") != "DPoP "+gatewayResultPlaceholder || r.Header.Get("DPoP") != "" {
					t.Errorf("unexpected result ingress: %s %s key present=%t error=%v", a.Method, a.Path, a.Key != "", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				n := len(attempts) + 1
				if n == 1 {
					firstAt = time.Now()
				}
				if n == 3 {
					thirdAt = time.Now()
				}
				defer func() { a.Stored = rig.Stored(t); attempts = append(attempts, a) }()
				forwardAt := func(token, target, exactBody string) *httptest.ResponseRecorder {
					forwarded := rig.Caller.Presenting(t, r.Method, target, token, nil)
					forwarded.Body = io.NopCloser(strings.NewReader(exactBody))
					forwarded.ContentLength = int64(len(exactBody))
					forwarded.Header.Set("Content-Type", r.Header.Get("Content-Type"))
					forwarded.Header.Set(contracts.IdempotencyKeyHeader, a.Key)
					before := rig.Broker.Count()
					entered := entries
					response := httptest.NewRecorder()
					mounted.ServeHTTP(response, forwarded)
					a.Handler += entries - entered
					a.Introspections += int(rig.Broker.Count() - before)
					a.Origin = response.Code
					var refusal apitest.RefusalAnswer
					_ = json.Unmarshal(response.Body.Bytes(), &refusal)
					a.OriginCode = refusal.Code
					actualBody := response.Body.Bytes()
					if pad {
						actualBody = []byte(strings.TrimRight(response.Body.String(), " "))
					}
					a.OriginReplies = append(a.OriginReplies, fmt.Sprintf("%s body=%s HTTP %d %s response=%s sha256=%x", target, exactBody, response.Code, refusal.Code, actualBody, sha256.Sum256(response.Body.Bytes())))
					origin++
					return response
				}
				forward := func(token string) *httptest.ResponseRecorder {
					return forwardAt(token, r.URL.RequestURI(), a.Body)
				}
				read := func(run int64, response *httptest.ResponseRecorder) {
					created := apitest.Stored201(t, response)
					rows := rig.Read(t, apitest.SpecResultsCommit, apitest.ProbeCheck)
					if len(rows) != 1 || rows[0].ID != created.ID || rows[0].Attestation.Predicate.Run.CheckRunID != strconv.FormatInt(run, 10) || rows[0].Attestation.Predicate.Observed != observed {
						t.Errorf("the independent results GET answered %+v for %s, want one row for run %d with the submitted observation", rows, created.ID, run)
					}
					id = created.ID
				}
				invalid := func() {
					a.Delivered = http.StatusCreated
					w.Header().Set(contracts.IdempotencyKeyHeader, a.Key)
					core.WriteJSON(w, a.Delivered, map[string]any{})
				}
				if (tc.mixed || reset) && n == 1 {
					if tc.limiter != 0 || isBrokerFault || isProofFault {
						read(expectedRun, forward(intended))
						if tc.limiter != 0 {
							clock.Advance(tc.limiter)
							primer()
						}
					}
					if reset {
						connection, _, err := http.NewResponseController(w).Hijack()
						if err != nil {
							t.Errorf("close the gateway socket after the independent committed-result read: %v", err)
							return
						}
						_ = connection.Close()
						return
					}
					a.Delivered = http.StatusTooManyRequests
					gatewayQuota(w)
					return
				}
				if isBrokerFault || isProofFault {
					token := brokerFaultToken
					wantCode, retryAfter := "BROKER_UNAVAILABLE", "60"
					before := proof.faults.Load()
					if isProofFault {
						token = renewed
						wantCode, retryAfter = "PROOF_STORE_UNAVAILABLE", "1"
						proof.blocked.Store(true)
					}
					refused := forward(token)
					apitest.RequireRefused(t, refused, http.StatusServiceUnavailable, wantCode)
					wantProofFaults := int64(0)
					if isProofFault {
						wantProofFaults = 1
					}
					if got := refused.Header().Get("Retry-After"); got != retryAfter || a.Handler != 0 || proof.faults.Load()-before != wantProofFaults {
						t.Errorf("mounted %s: Retry-After=%q, handler entries=%d, proof faults=%d", wantCode, got, a.Handler, proof.faults.Load()-before)
					}
					a.Delivered = refused.Code
					gatewayCopyReply(w, refused, refused.Code)
					return
				}
				if tc.limiter != 0 {
					if !tc.mixed && !reset || n == 2 {
						refused := forward(renewed)
						apitest.RequireRefused(t, refused, http.StatusTooManyRequests, "BROKER_TOKEN_RATE_LIMITED")
						if got := refused.Header().Get("Retry-After"); got != strconv.Itoa(int(tc.limiter.Seconds())) || a.Introspections != 0 || a.Handler != 0 {
							t.Errorf("limiter answer: Retry-After=%q, introspections=%d, handler entries=%d", got, a.Introspections, a.Handler)
						}
						a.Delivered = refused.Code
						if strings.HasSuffix(tc.name, "-incomplete") {
							w.Header().Set("Retry-After", refused.Header().Get("Retry-After"))
							core.WriteJSON(w, refused.Code, map[string]string{"code": a.OriginCode})
						} else {
							gatewayCopyReply(w, refused, refused.Code)
						}
						return
					}
					clock.Advance(tc.limiter)
					receipt := forward(renewed)
					if !apitest.Replayed(receipt) {
						t.Errorf("third answer was not a real replay: %d %s", receipt.Code, receipt.Body)
					}
					read(expectedRun, receipt)
					if strings.HasSuffix(tc.name, "-invalid") {
						invalid()
						return
					}
					a.Delivered = receipt.Code
					gatewayCopyReply(w, receipt, receipt.Code)
					return
				}
				if strings.HasPrefix(tc.name, "blocked-") {
					invalid()
					return
				}
				if strings.Contains(tc.name, "foreign-run") {
					answer := forward(foreign)
					read(foreignRun, answer)
					a.Delivered = answer.Code
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				if strings.HasPrefix(tc.name, "foreign-") {
					seedBody := body
					if foreignFact != "project" && foreignFact != "repository" {
						var input map[string]any
						if err := json.Unmarshal(body, &input); err != nil {
							t.Fatal(err)
						}
						switch foreignFact {
						case "commit":
							input["commit"] = seedCommit
						case "check":
							input["check"] = seedCheck
						case "verdict":
							input["verdict"] = seedVerdict
						case "observed":
							input["observed"] = seedObserved
						}
						encoded, err := json.Marshal(input)
						if err != nil {
							t.Fatal(err)
						}
						seedBody = encoded
					}
					answer := forwardAt(seedToken, "/api/v1/projects/"+seedProject+"/results", string(seedBody))
					receipt := apitest.Stored201(t, answer)
					_, read := rig.GetResults(t, seedProject, seedCommit, seedCheck)
					rows := apitest.DecodeBody[api.SpecCheckResultsForTest](t, read).Results
					if len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].Attestation.Predicate.Project != seedProject ||
						rows[0].Attestation.Predicate.Check != seedCheck || rows[0].Attestation.Predicate.Verdict != seedVerdict ||
						rows[0].Attestation.Predicate.Observed != seedObserved || rows[0].Attestation.Predicate.Run.Repository != seedRepo {
						t.Errorf("seeded receipt did not match independent %s/%s/%s read: %+v", seedProject, seedCommit, seedCheck, rows)
					}
					id = receipt.ID
					a.Delivered = answer.Code
					gatewayCopyReply(w, answer, answer.Code)
					return
				}
				answer := forward(intended)
				if pad {
					if n <= tc.wantIngress {
						read(expectedRun, answer)
						answer = forward(intended)
					}
					apitest.RequireRefused(t, answer, http.StatusCreated, "ANSWER_NOT_KEPT")
					if !apitest.Replayed(answer) || a.Handler > 1 || answer.Header().Get(contracts.IdempotencyKeyHeader) != a.Key {
						t.Error("the terminal answer was not the mounted key layer's replay")
					}
				} else if strings.HasSuffix(tc.name, "marker") {
					if n <= tc.wantIngress {
						read(expectedRun, answer)
						apitest.LoseAnswer(t, rig.Database, a.Key)
						answer = forward(intended)
					}
					apitest.RequireRefused(t, answer, http.StatusConflict, "KEY_COMMITTED")
					if answer.Header().Get(contracts.IdempotencyKeyHeader) != a.Key {
						t.Error("mounted marker did not echo the submitted key")
					}
				} else {
					read(expectedRun, answer)
					if strings.HasSuffix(tc.name, "-invalid") {
						invalid()
						return
					}
				}
				a.Delivered = answer.Code
				if tc.name == "delivered-status-only" {
					a.Delivered = http.StatusOK
				}
				gatewayCopyReply(w, answer, a.Delivered)
			}))
			defer server.Close()
			runEnv := append(gatewayCLIProxyEnv(), "AGENT_SECRETS_MACHINE_IDENTITY=github-actions", "DISPATCH_RESULTS_TOKEN="+gatewayResultPlaceholder,
				fmt.Sprintf(`DISPATCH_RESULTS_RUN={"repository":%q,"check_run_id":"%d","placeholder_sha256":"%x"}`, apitest.SpecResultsRepository, expectedRun, sha256.Sum256([]byte(gatewayResultPlaceholder))))
			run := apitest.RunDispatchCLIWithCredential(t, server.URL, apitest.DecidingSession, t.TempDir(), runEnv,
				"result", "--project", apitest.SpecResultsProject, "--commit", apitest.SpecResultsCommit, "--check", apitest.ProbeCheck, "--verdict", "pass", "--observed", observed)
			stored = rig.Stored(t)
			mu.Lock()
			defer mu.Unlock()
			t.Logf("result ingress=%+v origin=%d handler=%d stored=%d CLI=%s", attempts, origin, entries, stored, run)
			if tc.wantIngress != 0 && (len(attempts) != tc.wantIngress || origin != tc.wantOrigin) || stored != tc.wantRows || entries != tc.wantRows {
				t.Errorf("ingress/origin/handler/stored = %d/%d/%d/%d, want %d/%d/%d/%d (0 ingress permits bounded proof retries)", len(attempts), origin, entries, stored, tc.wantIngress, tc.wantOrigin, tc.wantRows, tc.wantRows)
			}
			if isProofFault && (len(attempts) != origin || origin <= tc.wantRows || proof.faults.Load() != int64(origin-tc.wantRows)) {
				t.Errorf("want one real proof failure per post-commit or clean attempt, got ingress=%d origin=%d faults=%d", len(attempts), origin, proof.faults.Load())
			}
			if len(attempts) == 0 {
				t.Fatal("result command sent no request")
			}
			for _, a := range attempts[1:] {
				first := attempts[0]
				if a.Key != first.Key || a.Body != first.Body || a.Path != first.Path || a.Method != first.Method || a.Caller != first.Caller {
					t.Error("a retry changed the operation")
				}
			}
			if tc.wantIngress == 3 && (thirdAt.Sub(firstAt) < 30*time.Second || thirdAt.Sub(firstAt) >= 46*time.Second) {
				t.Errorf("third send was at %s after the first, want (30s, 46s)", thirdAt.Sub(firstAt))
			}
			if tc.code == "" {
				var receipt struct{ ID string }
				if run.Code != 0 || json.Unmarshal([]byte(run.Stdout), &receipt) != nil || id == "" || receipt.ID != id {
					t.Fatalf("want confirmed result %s: %s", id, run)
				}
				return
			}
			var refusal struct {
				Code     string `json:"write_outcome_unknown"`
				Status   int    `json:"status"`
				ReadBack string `json:"read_back"`
			}
			if run.Code != 1 || json.Unmarshal([]byte(run.Stdout), &refusal) != nil || refusal.Code != tc.code || refusal.Status != tc.status || refusal.ReadBack != `dispatch api --path "`+readPath+`"` || strings.Contains(run.Stdout, "landed_without_answer") {
				t.Errorf("want unknown %d %s with a result read-back: %s", tc.status, tc.code, run)
			}
			mu.Unlock()
			read := apitest.RunDispatchCLIWithCredential(t, server.URL, apitest.DecidingSession, t.TempDir(), append(gatewayCLIProxyEnv(), "DISPATCH_TOKEN=reader-fixture"), "api", "--path", readPath)
			mu.Lock()
			wantIDInRead := id != "" && seedProject == apitest.SpecResultsProject && seedCommit == apitest.SpecResultsCommit && seedCheck == apitest.ProbeCheck
			if read.Code != 0 || id != "" && strings.Contains(read.Stdout, id) != wantIDInRead || foreignFact == "observed" && strings.Contains(read.Stdout, observed) {
				t.Errorf("signed-in result read-back: %s", read)
			}
		})
	}
}
