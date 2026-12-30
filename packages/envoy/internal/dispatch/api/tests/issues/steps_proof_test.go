//go:build testhooks

package issues_test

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func checkStepRouteRequiresProof(t *testing.T, suffix string, facts map[string]any, assertFacts func(*testing.T, workflowstore.StepRead)) {
	t.Helper()
	for _, version := range apitest.CommitSetVersions {
		for _, provenSessions := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/proven_sessions=%t", cmp.Or(strings.TrimPrefix(suffix, "/"), "step"), strings.TrimPrefix(version, "/api/"), provenSessions), func(t *testing.T) {
				issuer := apitest.NewServiceTokenIssuer(t)
				rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
				issue := testserver.CreateTestIssue(t, rig.Handler, "LEG", "Daemon step proof")
				if provenSessions {
					changed := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/projects/LEG/proven-sessions", nil, "alice")
					if !apitest.AnsweredProvenSessions(t, "enable proven sessions", http.StatusOK, changed) {
						t.Fatal("project still has proven_sessions disabled")
					}
				}
				if got := apitest.ListedProvenSessions(t, rig.Handler, "LEG"); got != provenSessions {
					t.Fatalf("project proven_sessions=%t, want %t", got, provenSessions)
				}

				serviceToken := issuer.MintMethod(t, apitest.ServiceTokenAudience)
				whoami := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v1/whoami", nil, serviceToken)
				if whoami.Code != http.StatusOK {
					t.Fatalf("legacy service credential was not authenticated: %d %s", whoami.Code, whoami.Body.String())
				}
				if caller := apitest.DecodeBody[apitest.WhoamiAnswer](t, whoami); caller.Service == nil || *caller.Service != apitest.ServiceTokenSubject {
					t.Fatalf("legacy service credential did not resolve to %s: %+v", apitest.ServiceTokenSubject, caller)
				}

				proven := testserver.DaemonStepSender(t, rig, "LEG")
				identity := map[string]any{"actor": apitest.DaemonSessionOf("LEG"), "task": "default", "step": 5, "kind": "step", "role": "acceptance", "generation": 1}
				body := apitest.WithFields(identity, facts)
				path := func(id string) string { return version + "/issues/" + issue + "/steps/" + id }
				for _, credential := range []struct{ name, token string }{
					{"shared bearer", "agent-token"}, {"legacy service account", serviceToken},
				} {
					t.Run(credential.name, func(t *testing.T) {
						newRun, existing, replay := uuid.NewString(), uuid.NewString(), uuid.NewString()
						testserver.RequireStepWrite(t, proven(t, path(existing), identity))
						testserver.RequireStepWrite(t, proven(t, path(replay)+suffix, body))
						started := testserver.StoredStep(t, rig.Database, issue, existing)
						finished := testserver.StoredStep(t, rig.Database, issue, replay)
						for _, run := range []workflowstore.StepRead{started, finished} {
							if !run.MadeBy.Proven || run.MadeBy.ID != "legion-daemon:LEG" {
								t.Fatalf("control run %s has the wrong maker: %+v", run.ID, run.MadeBy)
							}
						}
						if started.Result != "" || started.EndedAt != nil || started.PullRequest != nil ||
							started.Experiment != nil || started.StartCommit != "" || started.EndCommit != "" {
							t.Fatalf("control run already has facts this request should add: %s", apitest.AsJSON(t, started))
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
								apitest.WithFields(identity, map[string]any{"experiment": "planning", "variant": "b"}),
							})
						}
						for _, attempt := range attempts {
							t.Run(attempt.name, func(t *testing.T) {
								prior := testserver.StoredSteps(t, rig.Database, issue)
								nodes := apitest.CountRows(t, rig.Database, `select count(*) from workflow_nodes where kind = 'step' and id = $1`, attempt.id)
								tuples := apitest.CountRows(t, rig.Database, `select count(*) from workflow_tuples where from_id = $1`, attempt.id)
								events := testserver.DaemonProofIssueEvents(t, rig.Database, issue)
								answer := apitest.AgentRequest(t, rig.Handler, http.MethodPut, path(attempt.id)+suffix, attempt.body, credential.token)
								testserver.ExpectStepProofRefusal(t, answer, "legion-daemon:LEG")
								if suffix == "/experiment" {
									_, reason := testserver.RefusalOf(t, answer)
									if reason != "the credential must prove the daemon session legion-daemon:LEG to write this step record" {
										t.Errorf("experiment route returned %q instead of its session proof refusal", reason)
									}
								}
								after := testserver.StoredSteps(t, rig.Database, issue)
								if !reflect.DeepEqual(after, prior) {
									t.Errorf("refused write changed the stored runs: before=%s after=%s", apitest.AsJSON(t, prior), apitest.AsJSON(t, after))
								}
								if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_nodes where kind = 'step' and id = $1`, attempt.id); got != nodes {
									t.Errorf("refused write changed node count for %s from %d to %d", attempt.id, nodes, got)
								}
								if got := apitest.CountRows(t, rig.Database, `select count(*) from workflow_tuples where from_id = $1`, attempt.id); got != tuples {
									t.Errorf("refused write changed tuple count for %s from %d to %d", attempt.id, tuples, got)
								}
								testserver.RequireUnchangedDaemonProofIssueEvents(t, rig.Database, issue, events)
							})
						}
						testserver.RequireStepWrite(t, proven(t, path(existing)+suffix, body))
						assertFacts(t, testserver.StoredStep(t, rig.Database, issue, existing))
					})
				}
			})
		}
	}
}

// TestAPersonsReplayOfItsDaemonsKeyedStepWritesNothing pins a known limit of request keys on the
// v2 step and commit-set routes (a v1 PUT keeps no key: KeyedMethod). A key's answer is kept per
// person (requestKeyLogin), and the step writer's late gate passes a credential that holds person
// to the keyed layer before it asks for the daemon (gateDaemonWriter). So alice's personal token
// that sends her daemon's body under the daemon's key gets the daemon's stored 200, and the proof
// check does not run for that reply. The reply writes nothing: the stored runs, the issue's events
// and the request keys are as the daemon's write left them. The same body under a new key is no
// replay, and the handler refuses it: a person writes an acceptance alone.
func TestAPersonsReplayOfItsDaemonsKeyedStepWritesNothing(t *testing.T) {
	const version = "/api/v2"
	for _, route := range []struct {
		suffix string
		facts  map[string]any
	}{{"", nil}, {"/commit-set", map[string]any{"start_commit": apitest.HeadX}}} {
		t.Run(cmp.Or(strings.TrimPrefix(route.suffix, "/"), "step"), func(t *testing.T) {
			daemon, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
			issue := testserver.CreateTestIssue(t, daemon, "LEG", "A replayed daemon step")
			id, key := uuid.NewString(), "daemon-step-"+uuid.NewString()
			path := version + "/issues/" + issue + "/steps/" + id + route.suffix
			body := apitest.WithFields(apitest.StepIdentity(apitest.DaemonSessionOf("LEG")), route.facts)
			send := func(request *http.Request, key string) *httptest.ResponseRecorder {
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := httptest.NewRecorder()
				daemon.ServeHTTP(response, request)
				return response
			}

			first := send(daemon.DaemonRequest(t, path, body), key)
			testserver.RequireStepWrite(t, first)
			if replayed := first.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
				t.Fatalf("the daemon's first write answers %s %q, want no replay", contracts.IdempotencyReplayedHeader, replayed)
			}
			runs := testserver.StoredSteps(t, database, issue)
			events := testserver.DaemonProofIssueEvents(t, database, issue)
			keys := apitest.CountRows(t, database, `select count(*) from request_keys`)

			personal := testserver.PersonalTokenOwnedBy(t, database, apitest.BrokerTestPerson, model.ScopePerson)
			asPerson := func() *http.Request {
				return apitest.BrokerRequest(t, http.MethodPut, path, body, "Bearer "+personal, "")
			}
			replay := send(asPerson(), key)
			if replay.Code != http.StatusOK || replay.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the person's request under the daemon's key: status=%d %s=%q body=%s, want the stored 200 replayed",
					replay.Code, contracts.IdempotencyReplayedHeader, replay.Header().Get(contracts.IdempotencyReplayedHeader), replay.Body.String())
			}
			if replay.Body.String() != first.Body.String() {
				t.Errorf("the replay answers %s, want the daemon's stored answer %s", replay.Body.String(), first.Body.String())
			}
			if after := testserver.StoredSteps(t, database, issue); !reflect.DeepEqual(after, runs) {
				t.Errorf("the replay changed the stored runs: before=%s after=%s", apitest.AsJSON(t, runs), apitest.AsJSON(t, after))
			}
			if after := testserver.DaemonProofIssueEvents(t, database, issue); after != events {
				t.Errorf("the replay changed issue %s's event count from %d to %d", issue, events, after)
			}
			if after := apitest.CountRows(t, database, `select count(*) from request_keys`); after != keys {
				t.Errorf("the replay changed the request key count from %d to %d", keys, after)
			}

			fresh := send(asPerson(), "person-step-"+uuid.NewString())
			if code, _ := testserver.RefusalOf(t, fresh); fresh.Code != http.StatusForbidden || code != contracts.StepWriterCode ||
				fresh.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
				t.Errorf("the person's request under a new key: status=%d code=%q %s=%q body=%s, want 403 STEP_WRITER and no replay",
					fresh.Code, code, contracts.IdempotencyReplayedHeader, fresh.Header().Get(contracts.IdempotencyReplayedHeader), fresh.Body.String())
			}
		})
	}
}
