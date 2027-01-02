//go:build testhooks

package issues_test

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// sendKeyed serves request to handler under the Idempotency-Key key.
func sendKeyed(handler http.Handler, request *http.Request, key string) *httptest.ResponseRecorder {
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// requireStoredAnswerReached holds response, to a request that sends another body under a key, to
// 422 KEY_REUSED: the keyed layer found the answer the key holds for the request's login, so a
// repeat of the stored body on that credential reaches the stored answer and not the handler.
func requireStoredAnswerReached(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
		t.Fatalf("%s: status=%d code=%q body=%s, want 422 %s: the key holds no answer for this credential's login",
			what, response.Code, code, response.Body.String(), contracts.IdempotencyKeyReused)
	}
}

// requireRefusedReplay holds response to 403 code with no answer replayed.
func requireRefusedReplay(t *testing.T, what string, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	got, reason := testserver.RefusalOf(t, response)
	if replayed := response.Header().Get(contracts.IdempotencyReplayedHeader); response.Code != http.StatusForbidden || got != code || replayed != "" {
		t.Errorf("%s: status=%d code=%q %s=%q reason=%q body=%s, want 403 %s and no answer replayed",
			what, response.Code, got, contracts.IdempotencyReplayedHeader, replayed, reason, response.Body.String(), code)
	}
}

// requireReplayOf holds response to the stored answer first, replayed.
func requireReplayOf(t *testing.T, what string, response, first *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK || !apitest.Replayed(response) || response.Body.String() != first.Body.String() {
		t.Errorf("%s: status=%d replayed=%t body=%s, want the stored 200 %s replayed",
			what, response.Code, apitest.Replayed(response), response.Body.String(), first.Body.String())
	}
}

// keepAnswerFor copies the answer stored under key to login, as a build that answered the same
// request from that login's credential would have kept it.
func keepAnswerFor(t *testing.T, database *store.Store, key, login string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		insert into request_keys
		select (jsonb_populate_record(k, jsonb_build_object('login', $2::text))).*
		from request_keys k where k.idempotency_key = $1 and k.login <> $2`, key, login)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("keep the answer under %q for %s: rows=%d, err=%v", key, login, tag.RowsAffected(), err)
	}
}

// keyedWriteState is what a refused repeat must leave as it found: the issue's runs, its role
// holders by session as the table holds them (daemon_proven included, which no read answers), the
// workflow graph that holds runs, attestations and plans, the issue's events and the request keys.
type keyedWriteState struct {
	runs    []workflowstore.StepRead
	holders []string
	graph   string
	events  int64
	keys    int64
}

func readKeyedWriteState(t *testing.T, database *store.Store, issue string) keyedWriteState {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select concat_ws(' ', role, session, claim, works_step, daemon_proven, recorded_at)
		from issue_role_session_holders where issue_key = $1 order by 1`, issue)
	if err != nil {
		t.Fatalf("read the role holders by session of %s: %v", issue, err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the role holders by session of %s: %v", issue, err)
	}
	var graph string
	if err := database.Pool.QueryRow(t.Context(), `
		select md5(
			coalesce((select string_agg(n::text, ',' order by n::text) from workflow_nodes n), '') || '|' ||
			coalesce((select string_agg(u::text, ',' order by u::text) from workflow_tuples u), ''))`).Scan(&graph); err != nil {
		t.Fatalf("read the workflow graph: %v", err)
	}
	return keyedWriteState{
		runs:    testserver.StoredSteps(t, database, issue),
		holders: holders,
		graph:   graph,
		events:  testserver.DaemonProofIssueEvents(t, database, issue),
		keys:    apitest.CountRows(t, database, `select count(*) from request_keys`),
	}
}

func requireUnchangedKeyedWriteState(t *testing.T, what string, before, after keyedWriteState) {
	t.Helper()
	if !reflect.DeepEqual(after.runs, before.runs) {
		t.Errorf("%s changed the stored runs: before=%s after=%s", what, apitest.AsJSON(t, before.runs), apitest.AsJSON(t, after.runs))
	}
	if !slices.Equal(after.holders, before.holders) {
		t.Errorf("%s changed the role holders by session: before=%q after=%q", what, before.holders, after.holders)
	}
	if after.graph != before.graph {
		t.Errorf("%s changed the workflow graph, which holds runs, attestations and plans", what)
	}
	if after.events != before.events {
		t.Errorf("%s changed the issue's event count from %d to %d", what, before.events, after.events)
	}
	if after.keys != before.keys {
		t.Errorf("%s changed the request key count from %d to %d", what, before.keys, after.keys)
	}
}

// TestAPersonsReplayOfItsDaemonsKeyedStepIsRefused: a key's answer is kept per person
// (requestKeyLogin), and the step writer's late gate passes a credential that holds person to the
// keyed layer before it asks for the daemon (gateDaemonWriter). So alice's personal token that sends
// her daemon's body under the daemon's key reaches the daemon's stored 200 (control: her other body
// under that key is 422 KEY_REUSED). The v2 step and commit-set rows ask her repeat what the handler
// asks her write (authorizeStoredStepRun), and the daemon's body names the daemon's session, which no
// person's token may name as its own (refuseSessionOfAnotherPerson), so the repeat is 403
// ACTOR_SESSION_MISMATCH, replays nothing and writes nothing. The daemon's own repeat is the stored
// 200. The same body under a new key is no replay, and it is refused the same way. A v1 PUT keeps no
// key (KeyedMethod).
func TestAPersonsReplayOfItsDaemonsKeyedStepIsRefused(t *testing.T) {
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

			first := sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key)
			testserver.RequireStepWrite(t, first)
			if replayed := first.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
				t.Fatalf("the daemon's first write answers %s %q, want no replay", contracts.IdempotencyReplayedHeader, replayed)
			}

			personal := testserver.PersonalTokenOwnedBy(t, database, apitest.BrokerTestPerson, model.ScopePerson)
			asPerson := func(body map[string]any) *http.Request {
				return apitest.BrokerRequest(t, http.MethodPut, path, body, "Bearer "+personal, "")
			}
			requireStoredAnswerReached(t, "the person's other body under the daemon's key",
				sendKeyed(daemon, asPerson(apitest.WithFields(body, map[string]any{"generation": 2})), key))
			before := readKeyedWriteState(t, database, issue)
			requireRefusedReplay(t, "the person's request under the daemon's key", sendKeyed(daemon, asPerson(body), key), apicode.ActorSessionMismatch.V1Name())
			requireUnchangedKeyedWriteState(t, "the person's refused repeat", before, readKeyedWriteState(t, database, issue))
			requireReplayOf(t, "the daemon's repeat", sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key), first)

			fresh := sendKeyed(daemon, asPerson(body), "person-step-"+uuid.NewString())
			if code, _ := testserver.RefusalOf(t, fresh); fresh.Code != http.StatusForbidden || code != apicode.ActorSessionMismatch.V1Name() ||
				fresh.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
				t.Errorf("the person's request under a new key: status=%d code=%q %s=%q body=%s, want 403 ACTOR_SESSION_MISMATCH and no replay",
					fresh.Code, code, contracts.IdempotencyReplayedHeader, fresh.Header().Get(contracts.IdempotencyReplayedHeader), fresh.Body.String())
			}
		})
	}
}

// TestAStoredDaemonAnswerReplaysOnlyToAProvenCredential: the eight v2 rows that take a daemon's
// record only from a credential that proves its session (the step, commit-set, experiment,
// attestation, pull-request attestation, positional plan and both role-holder rows) ask a repeat
// under an Idempotency-Key for that proof too (AuthorizeStoredSuccess). Here the shared token, which
// proves no session, holds the daemon's stored 200 under its own login, as a build that took the
// shared token's record would have kept one (control: its other body under the key is 422
// KEY_REUSED). Its repeat of the stored body is 403 with the refusal the handler gives its write
// under a new key, replays nothing and writes nothing, and the daemon's own repeat is the stored 200.
func TestAStoredDaemonAnswerReplaysOnlyToAProvenCredential(t *testing.T) {
	daemon, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	stepIssue := testserver.CreateTestIssue(t, daemon, "LEG", "Replayed daemon records")
	planIssue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, apitest.DispatchRequest(t, daemon, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LEG", "title": "A replayed plan"}, "alice")).Key
	if planIssue == "" {
		t.Fatal("the plan's issue was not made")
	}
	holderIssue := testserver.RoleHolderIssue(t, daemon)
	legion := apitest.DaemonSessionOf("LEG")
	run := func(suffix string) string {
		return "/api/v2/issues/" + stepIssue + "/steps/" + uuid.NewString() + suffix
	}
	identity := func(facts map[string]any) map[string]any {
		return apitest.WithFields(apitest.StepIdentity(legion), facts)
	}
	holders := func(session string) map[string]any {
		return map[string]any{
			"actor":   apitest.DaemonSessionOf("ACME"),
			"holders": []map[string]any{{"role": "implementer", "session": session}},
		}
	}
	attestation := func(verdict string) map[string]any { return apitest.AttestationBody(legion, uuid.NewString(), verdict) }
	for _, route := range []struct {
		name, issue, path, code string
		body, other             map[string]any
	}{
		{"step", stepIssue, run(""), contracts.StepWriterCode, identity(nil), identity(map[string]any{"generation": 2})},
		{"commit-set", stepIssue, run("/commit-set"), contracts.StepWriterCode,
			identity(map[string]any{"start_commit": apitest.HeadX}), identity(map[string]any{"start_commit": apitest.HexOf("f")})},
		{"experiment", stepIssue, run("/experiment"), contracts.StepWriterCode,
			identity(map[string]any{"experiment": "planning", "variant": "b"}), identity(map[string]any{"experiment": "planning", "variant": "c"})},
		{"attestation", stepIssue, "/api/v2/issues/" + stepIssue + "/attestations/1/a/c/1", contracts.StepWriterCode, attestation("pass"), attestation("fail")},
		{"pull-request-attestation", stepIssue, "/api/v2/issues/" + stepIssue + "/pull-request-attestations/1/a/c/2/acme/widgets/12",
			contracts.StepWriterCode, attestation("pass"), attestation("fail")},
		{"positional plan", planIssue, "/api/v2/issues/" + planIssue + "/plans/" + uuid.NewString(), contracts.StepWriterCode,
			apitest.DefaultPlanBody(legion, 1), apitest.DefaultPlanBody(legion, 2)},
		{"role-holder-set", holderIssue, "/api/v2/issues/" + holderIssue + "/role-holder-set", "ROLE_HOLDER_NOT_PROVEN", holders("ses-a"), holders("ses-b")},
		{"role-holder-session-set", holderIssue, "/api/v2/issues/" + holderIssue + "/role-holder-session-set", "ROLE_HOLDER_NOT_PROVEN", holders("ses-c"), holders("ses-d")},
	} {
		t.Run(route.name, func(t *testing.T) {
			key := "daemon-" + uuid.NewString()
			first := sendKeyed(daemon, daemon.DaemonRequest(t, route.path, route.body), key)
			if first.Code != http.StatusOK || apitest.Replayed(first) {
				t.Fatalf("the daemon's write: status=%d replayed=%t body=%s, want a first 200", first.Code, apitest.Replayed(first), first.Body.String())
			}
			keepAnswerFor(t, database, key, core.RequestKeyAgentTokenForTest)
			shared := func(body map[string]any) *http.Request {
				return apitest.BrokerRequest(t, http.MethodPut, route.path, body, "Bearer agent-token", "")
			}
			requireStoredAnswerReached(t, "the shared token's other body under the key", sendKeyed(daemon, shared(route.other), key))
			before := readKeyedWriteState(t, database, route.issue)
			repeat := sendKeyed(daemon, shared(route.body), key)
			requireRefusedReplay(t, "the shared token's repeat", repeat, route.code)
			requireUnchangedKeyedWriteState(t, "the shared token's refused repeat", before, readKeyedWriteState(t, database, route.issue))
			requireReplayOf(t, "the daemon's repeat", sendKeyed(daemon, daemon.DaemonRequest(t, route.path, route.body), key), first)

			fresh := sendKeyed(daemon, shared(route.body), "shared-"+uuid.NewString())
			requireRefusedReplay(t, "the shared token's write under a new key", fresh, route.code)
			if _, refused := testserver.RefusalOf(t, repeat); refused != "" {
				if _, handler := testserver.RefusalOf(t, fresh); refused != handler {
					t.Errorf("the refusal of the repeat is %q, and the handler refuses the write %q: want the handler's words", refused, handler)
				}
			}
		})
	}
}

// TestAPersonsReplayOfItsOwnKeyedAcceptanceIsTheStoredAnswer: the replay check of the step and
// commit-set rows asks a person's repeat what the handler asks her write (authorizeStoredStepRun),
// so the assignee's own keyed acceptance replays to her as it was answered, and the repeat writes
// nothing. Once another person is the assignee, her repeat is 403 STEP_WRITER, as her write is
// (refuseAllButTheAssignee), and replays nothing; made the assignee again, she reaches it again.
func TestAPersonsReplayOfItsOwnKeyedAcceptanceIsTheStoredAnswer(t *testing.T) {
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A replayed acceptance")
	assign := func(t *testing.T, login string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update issues set assignee = $2 where key = $1`, issue, login); err != nil {
			t.Fatalf("make %s the assignee of %s: %v", login, issue, err)
		}
	}
	for _, route := range []struct {
		suffix string
		body   map[string]any
	}{
		{"", apitest.AcceptanceBody()},
		{"/commit-set", map[string]any{"task": "default", "step": 4, "kind": "step", "role": "acceptance", "generation": 1, "end_commit": apitest.HexOf("e")}},
	} {
		t.Run(cmp.Or(strings.TrimPrefix(route.suffix, "/"), "step"), func(t *testing.T) {
			id, key := uuid.NewString(), "acceptance-"+uuid.NewString()
			path := "/api/v2/issues/" + issue + "/steps/" + id + route.suffix
			first := apitest.KeyedRequest(t, handler, http.MethodPut, path, route.body, "alice", key)
			if first.Code != http.StatusOK || apitest.Replayed(first) {
				t.Fatalf("her acceptance: status=%d replayed=%t body=%s, want a first 200", first.Code, apitest.Replayed(first), first.Body.String())
			}
			if maker := testserver.StoredStep(t, database, issue, id).MadeBy; maker.Kind != "user" || maker.ID != "alice" {
				t.Fatalf("her acceptance was made by %+v, want alice", maker)
			}
			before := readKeyedWriteState(t, database, issue)
			requireReplayOf(t, "her repeat", apitest.KeyedRequest(t, handler, http.MethodPut, path, route.body, "alice", key), first)
			requireUnchangedKeyedWriteState(t, "her repeat", before, readKeyedWriteState(t, database, issue))

			assign(t, "bob")
			before = readKeyedWriteState(t, database, issue)
			requireRefusedReplay(t, "her repeat once bob is the assignee",
				apitest.KeyedRequest(t, handler, http.MethodPut, path, route.body, "alice", key), contracts.StepWriterCode)
			requireUnchangedKeyedWriteState(t, "her refused repeat", before, readKeyedWriteState(t, database, issue))
			assign(t, "alice")
			requireReplayOf(t, "her repeat as the assignee again", apitest.KeyedRequest(t, handler, http.MethodPut, path, route.body, "alice", key), first)
		})
	}
}

// TestAPersonsReplayOfItsDaemonsWriteToItsOwnRunIsRefused: the daemon may write a field a person
// never states (fix_check) onto the acceptance she made, under its key, and her personal token
// reaches that stored 200 (control: her other body under the key is 422 KEY_REUSED). She made the
// run, and her write of that body is still refused: it names the daemon's session, which no person's
// token may name as its own (refuseSessionOfAnotherPerson). So her repeat is 403
// ACTOR_SESSION_MISMATCH, replays nothing and writes nothing. The daemon's own repeat is the stored
// 200.
func TestAPersonsReplayOfItsDaemonsWriteToItsOwnRunIsRefused(t *testing.T) {
	daemon, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, daemon, "LEG", "A replayed daemon write to her run")
	id := uuid.NewString()
	path := "/api/v2/issues/" + issue + "/steps/" + id
	if made := apitest.DispatchRequest(t, daemon, http.MethodPut, path, apitest.AcceptanceBody(), "alice"); made.Code != http.StatusOK {
		t.Fatalf("her acceptance: status=%d body=%s, want 200", made.Code, made.Body.String())
	}
	path += "/commit-set"
	key := "daemon-fix-check-" + uuid.NewString()
	body := map[string]any{"actor": apitest.DaemonSessionOf("LEG"), "task": "default", "step": 4, "kind": "step", "role": "acceptance", "generation": 1, "fix_check": "k-ci"}
	first := sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key)
	if first.Code != http.StatusOK || apitest.Replayed(first) {
		t.Fatalf("the daemon's write to her run: status=%d replayed=%t body=%s, want a first 200", first.Code, apitest.Replayed(first), first.Body.String())
	}
	if maker := testserver.StoredStep(t, database, issue, id).MadeBy; maker.Kind != "user" || maker.ID != "alice" {
		t.Fatalf("after the daemon's write the run was made by %+v, want alice", maker)
	}
	personal := testserver.PersonalTokenOwnedBy(t, database, apitest.BrokerTestPerson, model.ScopePerson)
	asPerson := func(body map[string]any) *http.Request {
		return apitest.BrokerRequest(t, http.MethodPut, path, body, "Bearer "+personal, "")
	}
	requireStoredAnswerReached(t, "her other body under the daemon's key", sendKeyed(daemon, asPerson(apitest.WithFields(body, map[string]any{"fix_check": "k-other"})), key))
	before := readKeyedWriteState(t, database, issue)
	requireRefusedReplay(t, "her repeat of the daemon's write", sendKeyed(daemon, asPerson(body), key), apicode.ActorSessionMismatch.V1Name())
	requireUnchangedKeyedWriteState(t, "her refused repeat", before, readKeyedWriteState(t, database, issue))
	requireReplayOf(t, "the daemon's repeat", sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key), first)
}

// TestAnotherDaemonsReplayOfAMakersKeyedAnswerIsRefused: a key's answer is kept per person, so the
// broker tokens of two daemons of one person reach one stored answer. The run's maker, OTH's daemon,
// sends a keyed body with no actor that proposes another pull request than the one its run holds;
// the run keeps its own, and the maker's write is a 200. BRK's daemon proves its own session, and
// it reaches that answer (control: its other body under the key is 422 KEY_REUSED). Its write of
// that body is refused, since only the maker's proven daemon adds or changes a run's pull request
// (workflowstore.requireStepPullRequestWriter); so its repeat is 403 STEP_WRITER in the handler's
// words, replays nothing and writes nothing (writeIssueStep in check mode). The maker's repeat is
// the stored 200.
func TestAnotherDaemonsReplayOfAMakersKeyedAnswerIsRefused(t *testing.T) {
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	apitest.CreateAdviceProject(t, handler, apitest.BrokerTestProject)
	apitest.CreateAdviceProject(t, handler, "OTH")
	issue := testserver.CreateAdviceIssue(t, handler, "OTH", "A replayed answer of the run's maker", nil).Key
	daemonToken := func(project string) string {
		token := "replay-daemon-" + project + "-" + handler.Caller.Jkt
		handler.Broker.Says(token, testserver.LiveDaemonTokenOf(handler.Caller.Jkt, project))
		return token
	}
	maker, other := daemonToken("OTH"), daemonToken(apitest.BrokerTestProject)
	send := func(token, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		return sendKeyed(handler, handler.Caller.Presenting(t, http.MethodPut, path, token, body), key)
	}
	identity := apitest.StepIdentity(apitest.DaemonSessionOf("OTH"))
	for _, route := range []struct {
		name, suffix string
		facts        map[string]any
	}{
		{"step", "", map[string]any{"result": "passed", "ended_at": apitest.StepEnd}},
		{"experiment", "/experiment", map[string]any{"experiment": "planning", "variant": "b"}},
	} {
		t.Run(route.name, func(t *testing.T) {
			id := uuid.NewString()
			path := "/api/v2/issues/" + issue + "/steps/" + id
			testserver.RequireStepWrite(t, send(maker, path, apitest.WithFields(identity, map[string]any{"repo": "acme/widgets", "pull_request": 12}), "made-"+uuid.NewString()))
			body := apitest.WithFields(apitest.WithFields(identity, route.facts), map[string]any{"repo": "acme/widgets", "pull_request": 13})
			delete(body, "actor")
			key := "maker-" + uuid.NewString()
			first := send(maker, path+route.suffix, body, key)
			if first.Code != http.StatusOK || apitest.Replayed(first) {
				t.Fatalf("the maker's write: status=%d replayed=%t body=%s, want a first 200", first.Code, apitest.Replayed(first), first.Body.String())
			}
			run := testserver.StoredStep(t, database, issue, id)
			testserver.AssertProofTestPullRequest(t, run)
			if !run.MadeBy.Proven || run.MadeBy.ID != "legion-daemon:OTH" {
				t.Fatalf("the run was made by %+v, want OTH's proven daemon", run.MadeBy)
			}
			requireStoredAnswerReached(t, "the other daemon's other body under the maker's key",
				send(other, path+route.suffix, apitest.WithFields(body, map[string]any{"pull_request": 14}), key))
			before := readKeyedWriteState(t, database, issue)
			repeat := send(other, path+route.suffix, body, key)
			requireRefusedReplay(t, "the other daemon's repeat", repeat, contracts.StepWriterCode)
			requireUnchangedKeyedWriteState(t, "the other daemon's refused repeat", before, readKeyedWriteState(t, database, issue))
			requireReplayOf(t, "the maker's repeat", send(maker, path+route.suffix, body, key), first)

			fresh := send(other, path+route.suffix, body, "other-"+uuid.NewString())
			requireRefusedReplay(t, "the other daemon's write under a new key", fresh, contracts.StepWriterCode)
			if _, refused := testserver.RefusalOf(t, repeat); refused != "" {
				if _, written := testserver.RefusalOf(t, fresh); refused != written {
					t.Errorf("the refusal of the repeat is %q, and the handler refuses the write %q: want the handler's words", refused, written)
				}
			}
		})
	}
}

// TestAKeyedPlanOfTasksReplaysOnlyWhileItsWriterMayWriteIt: the issue's own daemon writes a plan
// of tasks under a key while no task holds the plan, and its repeat is the stored 200. Once the plan
// task is recorded with no current attempt, core.RequireTaskPlanSelection refuses that daemon's
// write of the plan (409 RUN_REPORT_CONFLICT); so its repeat under the key is refused as its write
// under a new key is, in the same words, and replays nothing and writes nothing
// (authorizeStoredPlanEdit, taskPlanWriter).
func TestAKeyedPlanOfTasksReplaysOnlyWhileItsWriterMayWriteIt(t *testing.T) {
	daemon, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, daemon, "LEG", "A replayed plan of tasks")
	path := "/api/v2/issues/" + issue + "/plans/" + uuid.NewString()
	body := map[string]any{
		"actor": apitest.DaemonSessionOf("LEG"), "source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "change", "role": "implementer", "merges": false}},
	}
	key := "plan-" + uuid.NewString()
	first := sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key)
	if first.Code != http.StatusOK || apitest.Replayed(first) {
		t.Fatalf("the daemon's plan of tasks: status=%d replayed=%t body=%s, want a first 200", first.Code, apitest.Replayed(first), first.Body.String())
	}
	requireReplayOf(t, "the daemon's repeat while no task holds the plan", sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key), first)

	if _, err := database.Pool.Exec(t.Context(), `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $2)`,
		issue, workflowstore.PlanningTaskKey); err != nil {
		t.Fatalf("record the plan task of %s with no current attempt: %v", issue, err)
	}
	before := readKeyedWriteState(t, database, issue)
	repeat := sendKeyed(daemon, daemon.DaemonRequest(t, path, body), key)
	requireUnchangedKeyedWriteState(t, "the refused repeat", before, readKeyedWriteState(t, database, issue))
	fresh := sendKeyed(daemon, daemon.DaemonRequest(t, path, body), "plan-"+uuid.NewString())
	freshCode, freshReason := testserver.RefusalOf(t, fresh)
	if fresh.Code != http.StatusConflict || freshCode != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the daemon's plan under a new key once the plan task is held by no attempt: status=%d body=%s, want 409 RUN_REPORT_CONFLICT",
			fresh.Code, fresh.Body.String())
	}
	code, reason := testserver.RefusalOf(t, repeat)
	if repeat.Code != fresh.Code || code != freshCode || reason != freshReason || apitest.Replayed(repeat) {
		t.Errorf("the daemon's repeat under the key: status=%d code=%q reason=%q replayed=%t, want the refusal of its write under a new key, %d %q %q, and no replay",
			repeat.Code, code, reason, apitest.Replayed(repeat), fresh.Code, freshCode, freshReason)
	}
}
