package api

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func storedSteps(t *testing.T, database *store.Store, issue string) []workflowstore.StepRead {
	t.Helper()
	runs, err := workflowstore.IssueSteps(t.Context(), database.Pool, issue)
	if err != nil {
		t.Fatalf("read stored runs of %s: %v", issue, err)
	}
	return runs
}

func storedStep(t *testing.T, database *store.Store, issue, id string) workflowstore.StepRead {
	t.Helper()
	for _, run := range storedSteps(t, database, issue) {
		if run.ID == id {
			return run
		}
	}
	t.Fatalf("issue %s has no stored run %s", issue, id)
	return workflowstore.StepRead{}
}

func assertProofTestPullRequest(t *testing.T, run workflowstore.StepRead) {
	t.Helper()
	if run.PullRequest == nil || run.PullRequest.Repo != "acme/widgets" || run.PullRequest.Number != 12 {
		t.Errorf("run %s names pull request %+v, want acme/widgets#12", run.ID, run.PullRequest)
	}
}

func expectStepProofRefusal(t *testing.T, response *httptest.ResponseRecorder, session string) {
	t.Helper()
	code, reason := refusalOf(t, response)
	lower := strings.ToLower(reason)
	if response.Code != http.StatusForbidden || code != contracts.StepWriterCode ||
		!strings.Contains(reason, session) ||
		!(strings.Contains(lower, "proof") || strings.Contains(lower, "must prove") || strings.Contains(lower, "does not prove")) {
		t.Errorf("status=%d code=%q reason=%q, want 403 STEP_WRITER naming the missing session proof for %s",
			response.Code, code, reason, session)
	}
}

type daemonStepHandler struct {
	http.Handler
	broker *ciphertokentest.StubBroker
	caller *brokerCaller
}

func newStepTestServer(t *testing.T, options testServerOptions) (*daemonStepHandler, *store.Store, Deps, *server) {
	t.Helper()
	if options.tracer != nil {
		if options.store == nil {
			options.store = storetest.Open(t)
		}
		// The trace measures the application transaction, not the broker replay write.
		rig := newBrokerTokenRigOn(t, options, func(token *ciphertoken.Options) {
			token.Replay = dpopreplay.NewDPoPProofs(options.store.Pool)
		})
		return rig.daemon, rig.database, rig.deps, rig.served
	}
	rig := newBrokerTokenRigOn(t, options)
	return rig.daemon, rig.database, rig.deps, rig.served
}

func newStepTestHandler(t *testing.T) *daemonStepHandler {
	t.Helper()
	handler, _, _, _ := newStepTestServer(t, testServerOptions{})
	return handler
}

func (h *daemonStepHandler) request(t *testing.T, path string, body any) *http.Request {
	t.Helper()
	fields, _ := body.(map[string]any)
	actor, _ := fields["actor"].(map[string]any)
	session, _ := actor["id"].(string)
	project, daemon := strings.CutPrefix(session, legionDaemonSessionPrefix)
	if !daemon || project == "" {
		t.Fatalf("daemon request to %s needs a Legion daemon actor, got %q", path, session)
	}
	token := "fixture-daemon-" + project + "-" + h.caller.jkt
	h.broker.Says(token, liveDaemonTokenOf(h.caller.jkt, project))
	return h.caller.presenting(t, http.MethodPut, path, token, body)
}

func daemonStepRequest(t *testing.T, daemon *daemonStepHandler, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	daemon.ServeHTTP(response, daemon.request(t, path, body))
	return response
}

func daemonStepSender(t *testing.T, rig *brokerTokenRig, project string) func(*testing.T, string, any) *httptest.ResponseRecorder {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "step-daemon-" + uuid.NewString()
	rig.broker.Says(token, liveDaemonTokenOf(caller.jkt, project))
	return func(t *testing.T, path string, body any) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPut, path, token, body))
	}
}

func requireStepWrite(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("write step: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func checkStepRouteRequiresProof(t *testing.T, suffix string, facts map[string]any, assertFacts func(*testing.T, workflowstore.StepRead)) {
	t.Helper()
	for _, version := range commitSetVersions {
		for _, provenSessions := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/proven_sessions=%t", cmp.Or(strings.TrimPrefix(suffix, "/"), "step"), strings.TrimPrefix(version, "/api/"), provenSessions), func(t *testing.T) {
				issuer := newServiceTokenIssuer(t)
				rig := newBrokerTokenRigOn(t, testServerOptions{oidc: issuer.verifier(t)})
				issue := createTestIssue(t, rig.handler, "LEG", "Daemon step proof")
				if provenSessions {
					changed := sessionRequest(t, rig.handler, http.MethodPut, "/api/v1/projects/LEG/proven-sessions", map[string]any{"actor": daemonSessionOf("LEG")})
					if !answeredProvenSessions(t, "enable proven sessions", http.StatusOK, changed) {
						t.Fatal("project still has proven_sessions disabled")
					}
				}
				if got := listedProvenSessions(t, rig.handler, "LEG"); got != provenSessions {
					t.Fatalf("project proven_sessions=%t, want %t", got, provenSessions)
				}

				serviceToken := issuer.mint(t, serviceTokenAudience)
				whoami := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/whoami", nil, serviceToken)
				if whoami.Code != http.StatusOK {
					t.Fatalf("legacy service credential was not authenticated: %d %s", whoami.Code, whoami.Body.String())
				}
				if caller := decodeBody[whoamiAnswer](t, whoami); caller.Service == nil || *caller.Service != serviceTokenSubject {
					t.Fatalf("legacy service credential did not resolve to %s: %+v", serviceTokenSubject, caller)
				}

				proven := daemonStepSender(t, rig, "LEG")
				identity := map[string]any{"actor": daemonSessionOf("LEG"), "task": "default", "step": 5, "kind": "step", "role": "acceptance", "generation": 1}
				body := withFields(identity, facts)
				path := func(id string) string { return version + "/issues/" + issue + "/steps/" + id }
				for _, credential := range []struct{ name, token string }{
					{"shared bearer", "agent-token"}, {"legacy service account", serviceToken},
				} {
					t.Run(credential.name, func(t *testing.T) {
						newRun, existing, replay := uuid.NewString(), uuid.NewString(), uuid.NewString()
						requireStepWrite(t, proven(t, path(existing), identity))
						requireStepWrite(t, proven(t, path(replay)+suffix, body))
						started := storedStep(t, rig.database, issue, existing)
						finished := storedStep(t, rig.database, issue, replay)
						for _, run := range []workflowstore.StepRead{started, finished} {
							if !run.MadeBy.Proven || run.MadeBy.ID != "legion-daemon:LEG" {
								t.Fatalf("control run %s has the wrong maker: %+v", run.ID, run.MadeBy)
							}
						}
						if started.Result != "" || started.EndedAt != nil || started.PullRequest != nil ||
							started.Experiment != nil || started.StartCommit != "" || started.EndCommit != "" {
							t.Fatalf("control run already has facts this request should add: %s", asJSON(t, started))
						}
						assertFacts(t, finished)
						type attempt struct {
							name, id string
							body     map[string]any
						}
						attempts := []attempt{
							{"new run", newRun, body}, {"new facts on proven run", existing, body}, {"no-change replay", replay, body},
						}
						if suffix == "/experiment" {
							withoutPair := maps.Clone(body)
							delete(withoutPair, "repo")
							delete(withoutPair, "pull_request")
							attempts = append(attempts, attempt{"new facts without pull request", existing, withoutPair})
							attempts = append(attempts, attempt{
								"experiment and variant alone", uuid.NewString(),
								withFields(identity, map[string]any{"experiment": "planning", "variant": "b"}),
							})
						}
						for _, attempt := range attempts {
							t.Run(attempt.name, func(t *testing.T) {
								prior := storedSteps(t, rig.database, issue)
								nodes := countRows(t, rig.database, `select count(*) from workflow_nodes where kind = 'step' and id = $1`, attempt.id)
								tuples := countRows(t, rig.database, `select count(*) from workflow_tuples where from_id = $1`, attempt.id)
								events := daemonProofIssueEvents(t, rig.database, issue)
								answer := agentRequest(t, rig.handler, http.MethodPut, path(attempt.id)+suffix, attempt.body, credential.token)
								expectStepProofRefusal(t, answer, "legion-daemon:LEG")
								if suffix == "/experiment" {
									_, reason := refusalOf(t, answer)
									if reason != "the credential must prove the daemon session legion-daemon:LEG to write this step record" {
										t.Errorf("experiment route returned %q instead of its session proof refusal", reason)
									}
								}
								after := storedSteps(t, rig.database, issue)
								if !reflect.DeepEqual(after, prior) {
									t.Errorf("refused write changed the stored runs: before=%s after=%s", asJSON(t, prior), asJSON(t, after))
								}
								if got := countRows(t, rig.database, `select count(*) from workflow_nodes where kind = 'step' and id = $1`, attempt.id); got != nodes {
									t.Errorf("refused write changed node count for %s from %d to %d", attempt.id, nodes, got)
								}
								if got := countRows(t, rig.database, `select count(*) from workflow_tuples where from_id = $1`, attempt.id); got != tuples {
									t.Errorf("refused write changed tuple count for %s from %d to %d", attempt.id, tuples, got)
								}
								requireUnchangedDaemonProofIssueEvents(t, rig.database, issue, events)
							})
						}
						// The same request can add facts to this run when its maker proves the session.
						requireStepWrite(t, proven(t, path(existing)+suffix, body))
						assertFacts(t, storedStep(t, rig.database, issue, existing))
					})
				}
			})
		}
	}
}

func daemonProofIssueEvents(t *testing.T, database *store.Store, issue string) int64 {
	t.Helper()
	return countRows(t, database, `select count(*) from events where issue_key = $1 or payload ->> 'issue' = $1`, issue)
}

func requireUnchangedDaemonProofIssueEvents(t *testing.T, database *store.Store, issue string, before int64) {
	t.Helper()
	if after := daemonProofIssueEvents(t, database, issue); after != before {
		t.Errorf("refused write changed issue %s event count from %d to %d", issue, before, after)
	}
}
