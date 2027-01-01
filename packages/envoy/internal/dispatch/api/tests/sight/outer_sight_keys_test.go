//go:build testhooks

package sight_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

var outerSightKeyTable = regexp.MustCompile(`(?i)\brequest_key(s|_steps)\b`)

type outerSightKeySent struct {
	key        string
	answer     *httptest.ResponseRecorder
	statements []apitest.RequestTraceStatement
}

type outerSightKeyPair struct {
	write   testserver.UnreadableRowWrite
	row     apitest.UnreadableRowSeeded
	callers []apitest.UnreadableRowCaller
	missing bool
}

func TestAnOuterSightRefusalLooksUpClaimsAndKeepsNoRequestKey(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL, Oidc: issuer.Verifier(t), Tracer: apitest.RequestTracer{}, Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	seeds := &testserver.UnreadableRowSeeds{T: t, Rig: rig}
	private := seeds.Place(apitest.PrivateTestProject)

	mounted := map[string]core.ApiRouteForTest{}
	for _, route := range testserver.ServedRoutes(rig.Served) {
		mounted[route.Method+" "+route.Pattern] = route
	}
	var outer, kept []testserver.UnreadableRowWrite
	var list strings.Builder
	for _, write := range seeds.RouteWrites() {
		held, why := outerSightHolds(t, rig.Served, mounted, write)
		kind := "not outer sight"
		if held {
			kind = "outer sight"
			outer = append(outer, write)
			if outerSightKeepsKeys(write) {
				kept = append(kept, write)
			}
		}
		list.WriteString(kind + "\t" + write.Route + "\t" + why + "\n")
	}

	personal := apitest.MintPersonalToken(t, rig.Handler, apitest.UnlistedPerson, "the unlisted person's token", nil).Token
	const personBroker = "the unlisted person's broker token naming no project"
	brokerAnswer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	brokerAnswer.Person, brokerAnswer.Session = apitest.UnlistedPerson, "unlisted-person-broker-session"
	rig.Broker.Says(personBroker, brokerAnswer)
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return apitest.BrokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	browser := apitest.UnreadableRowCaller{Name: "the unlisted person at a browser", Request: func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.UnlistedPerson)
	}}
	personalToken := apitest.UnreadableRowCaller{Name: "the unlisted person's personal token", NamesSession: true, Request: bearer(personal)}
	persons := []apitest.UnreadableRowCaller{browser, personalToken, {Name: personBroker, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return rig.Caller.Presenting(t, method, path, personBroker, body)
	}}}
	sharedAgent := apitest.UnreadableRowCaller{Name: "the shared agent token, naming another session", NamesSession: true, Scopeless: true, Request: bearer("agent-token")}
	agents := []apitest.UnreadableRowCaller{sharedAgent, {Name: "a service-account token of the bare issuer, naming another session", NamesSession: true, Scopeless: true,
		Request: bearer(issuer.MintMethod(t, apitest.ServiceTokenAudience))}}
	readers := []apitest.UnreadableRowCaller{browser, personalToken}
	agentNames := map[string]bool{}
	for _, agent := range agents {
		agentNames[agent.Name] = true
	}
	var callerNames []string
	for _, caller := range slices.Concat(persons, agents) {
		callerNames = append(callerNames, caller.Name)
	}
	t.Logf("the writes of the unreadable-rows tests that the outer sight hold answers, read from the mounted route table:\n%s"+
		"the callers it holds there, none of them a project-scoped, limited or delegated token, an administrator, an access account or a privacy store:\n\t%s",
		list.String(), strings.Join(callerNames, "\n\t"))
	if len(kept) == 0 {
		t.Fatal("the mounted route table puts no write that keeps keys behind the outer sight hold")
	}

	var pairs []outerSightKeyPair
	add := func(writes []testserver.UnreadableRowWrite, rows []apitest.UnreadableRowSeeded, missing bool, callers func(testserver.UnreadableRowWrite) []apitest.UnreadableRowCaller) {
		for index, write := range writes {
			if held, _ := outerSightHolds(t, rig.Served, mounted, write); held {
				pairs = append(pairs, outerSightKeyPair{write: write, row: rows[index], callers: callers(write), missing: missing})
			}
		}
	}
	add(outer, seeds.Seed(outer, private), true, func(write testserver.UnreadableRowWrite) []apitest.UnreadableRowCaller {
		if write.Missing == apicode.ResultNotFound {
			return persons
		}
		return slices.Concat(persons, agents)
	})
	onlyReaders := func(testserver.UnreadableRowWrite) []apitest.UnreadableRowCaller { return readers }
	storedWrites, storedRows := seeds.Stored(private)
	add(storedWrites, storedRows, true, onlyReaders)
	orderWrites, orderRows := seeds.Order(private)
	add(orderWrites, orderRows, false, onlyReaders)
	sharedWrites, sharedRows := seeds.SharedHidden(private)
	add(sharedWrites, sharedRows, true, func(testserver.UnreadableRowWrite) []apitest.UnreadableRowCaller {
		return []apitest.UnreadableRowCaller{sharedAgent}
	})
	noProjectWrites, noProjectRows := seeds.NoProject(private, seeds.FileOf(apitest.UnreadableRowConversation))
	add(noProjectWrites, noProjectRows, true, onlyReaders)
	seeds.Sessions()
	refusedPartyWrites, refusedPartyRows, _, _ := seeds.RefusedParty(private)
	add(refusedPartyWrites, refusedPartyRows, true, onlyReaders)

	sender := &testserver.UnreadableRowSender{Rig: rig, Missing: uuid.NewString()}
	keptRows := seeds.Seed(kept, private)
	keeps := make([][]string, len(kept))
	var keptKeys []string
	for index, write := range kept {
		row := keptRows[index]
		for _, keeper := range readers {
			key := uuid.NewString()
			keeps[index] = append(keeps[index], key)
			keptKeys = append(keptKeys, key)
			for _, sent := range []struct{ what, id, key string }{{"a full id no row holds", sender.Missing, uuid.NewString()}, {"the row " + row.Id, row.Id, key}} {
				answer, statements := outerSightKeySend(t, sender, keeper, write, sent.id, row.IfMatch, sent.key)
				what := write.Route + ", " + keeper.Name + " on " + sent.what + " while " + apitest.PrivateTestProject + " was public, under the key " + sent.key
				if got := answer.Header().Get(contracts.IdempotencyKeyHeader); got != sent.key {
					t.Errorf("%s: %d, Idempotency-Key %q, want the key it sent: the request did not reach the keyed layer", what, answer.Code, got)
				}
				if !slices.ContainsFunc(statements, func(statement apitest.RequestTraceStatement) bool {
					return outerSightKeyTable.MatchString(statement.Sql)
				}) {
					t.Errorf("%s: the tracer saw none of its %d statements on request_keys, want the keyed layer's: the probe does not see the keyed layer", what, len(statements))
				}
			}
		}
	}
	held := apitest.RequestKeysNaming(t, rig.Database, keptKeys...)
	for _, key := range keptKeys {
		if held[key] == "" {
			t.Errorf("request_keys holds no row of the key %q kept while %s was public", key, apitest.PrivateTestProject)
		}
	}
	rig.MakePrivate(t)

	for _, pair := range pairs {
		t.Run(pair.write.Route, func(t *testing.T) {
			status, code, message := 0, "", ""
			for _, caller := range pair.callers {
				if pair.missing {
					status, code, message = pair.write.MissingAnswer(caller)
					if route := mounted[pair.write.Method+" "+pair.write.Path]; route.Caller.Kind == core.CallerPersonForTest && agentNames[caller.Name] {
						status, code = answerOn(route, apicode.OAuthScopeRequired)
						message = ""
					}
				}
				const what = "a request under a fresh Idempotency-Key"
				missingKey, rowKey := uuid.NewString(), uuid.NewString()
				absent, absentStatements := outerSightKeySend(t, sender, caller, pair.write, sender.Missing, pair.row.IfMatch, missingKey)
				hidden, hiddenStatements := outerSightKeySend(t, sender, caller, pair.write, pair.row.Id, pair.row.IfMatch, rowKey)
				sender.Answers(t, caller, pair.write, what, pair.row, absent, hidden, status, code, message)
				requireOuterSightKeyUnread(t, pair.write.Route+", "+caller.Name+", "+what,
					outerSightKeySent{missingKey, absent, absentStatements}, outerSightKeySent{rowKey, hidden, hiddenStatements})
				if named := apitest.RequestKeysNaming(t, rig.Database, missingKey, rowKey); len(named) != 0 {
					t.Errorf("%s, %s, %s: request_keys holds rows naming its keys: %v, want none: the outer sight hold answers before the keyed layer keeps a key",
						pair.write.Route, caller.Name, what, named)
				}
			}
		})
	}
	for index, write := range kept {
		t.Run(write.Route+", repeated under a kept key", func(t *testing.T) {
			row := keptRows[index]
			for at, keeper := range readers {
				key := keeps[index][at]
				for _, caller := range readers {
					what := "a repeat under the key " + key + " that " + keeper.Name + " kept while " + apitest.PrivateTestProject + " was public"
					missingKey := uuid.NewString()
					absent, absentStatements := outerSightKeySend(t, sender, caller, write, sender.Missing, row.IfMatch, missingKey)
					repeat, repeatStatements := outerSightKeySend(t, sender, caller, write, row.Id, row.IfMatch, key)
					status, code, message := write.MissingAnswer(caller)
					sender.Answers(t, caller, write, what, row, absent, repeat, status, code, message)
					requireOuterSightKeyUnread(t, write.Route+", "+caller.Name+", "+what,
						outerSightKeySent{missingKey, absent, absentStatements}, outerSightKeySent{key, repeat, repeatStatements})
					if now := apitest.RequestKeysNaming(t, rig.Database, key)[key]; now != held[key] {
						t.Errorf("%s, %s, %s: the kept key's row changed:\nbefore %s\nafter  %s\nwant it as it was: the outer sight hold answers before the keyed layer",
							write.Route, caller.Name, what, held[key], now)
					}
					if named := apitest.RequestKeysNaming(t, rig.Database, missingKey); len(named) != 0 {
						t.Errorf("%s, %s, %s: request_keys holds rows naming the fresh key %q: %v, want none", write.Route, caller.Name, what, missingKey, named)
					}
				}
			}
		})
	}
}

func outerSightHolds(t *testing.T, served *api.ServerForTest, mounted map[string]core.ApiRouteForTest, write testserver.UnreadableRowWrite) (bool, string) {
	t.Helper()
	name := write.Method + " " + write.Path
	route, found := mounted[name]
	switch {
	case !found:
		t.Fatalf("the server mounts no route %s", name)
	case route.Sight != core.SightPathForTest:
		return false, "classed " + route.Sight.String() + ", not " + core.SightPathForTest.String()
	case core.CallerKindFactsBrowserLateOfForTest(core.CallerKindFactsOfForTest(route.Caller.Kind)):
		t.Fatalf("%s refuses a browser sign-in late: the outer sight hold hands one on there", name)
	case api.ServerHeldByTheHiddenTargetCheckForTest(served, route):
		return false, "the hidden-target check holds its rows, not the outer sight hold"
	}
	return true, "classed " + core.SightPathForTest.String() + " with no hidden-target check"
}

func outerSightKeepsKeys(write testserver.UnreadableRowWrite) bool {
	return !write.V1() || write.Method == http.MethodPost || write.Method == http.MethodPatch
}

func outerSightKeySend(t *testing.T, sender *testserver.UnreadableRowSender, caller apitest.UnreadableRowCaller, write testserver.UnreadableRowWrite, id, ifMatch, key string) (*httptest.ResponseRecorder, []apitest.RequestTraceStatement) {
	t.Helper()
	trace := &apitest.RequestTrace{}
	traced := caller
	traced.Request = func(t *testing.T, method, path string, body any) *http.Request {
		request := caller.Request(t, method, path, body)
		return request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace))
	}
	header := apitest.UnreadableRowKeyed(key)
	if ifMatch != "" {
		header.Set("If-Match", ifMatch)
	}
	return sender.SendWith(t, traced, write, write.Body, id, header), trace.Read()
}

func requireOuterSightKeyUnread(t *testing.T, what string, sent ...outerSightKeySent) {
	t.Helper()
	for _, each := range sent {
		header := each.answer.Header()
		if key, replayed := header.Get(contracts.IdempotencyKeyHeader), header.Get(contracts.IdempotencyReplayedHeader); key != "" || replayed != "" {
			t.Errorf("%s, under the key %q: answered Idempotency-Key %q and Idempotency-Replayed %q, want neither: the outer sight hold answers before the keyed layer",
				what, each.key, key, replayed)
		}
		for _, statement := range each.statements {
			if outerSightKeyTable.MatchString(statement.Sql) {
				t.Errorf("%s, under the key %q: the server ran %q, want no statement on request_keys: the outer sight hold answers before the keyed layer looks up, claims or keeps a key",
					what, each.key, strings.Join(strings.Fields(statement.Sql), " "))
			}
		}
	}
}

func answerOn(route core.ApiRouteForTest, code apicode.Code) (int, string) {
	if route.Version == core.ApiV2ForTest {
		return code.Status(), code.Name()
	}
	return code.V1Status(), code.V1Name()
}
