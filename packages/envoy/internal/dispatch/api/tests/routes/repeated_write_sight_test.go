//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countWritten(t *testing.T, database *store.Store) (written string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select format('%s issues, %s comments, %s questions, %s projects, %s asks, %s documents, %s versions',
		(select count(*) from issues), (select count(*) from comments), (select count(*) from going_requests), (select count(*) from projects),
		(select count(*) from asks), (select count(*) from artifacts), (select count(*) from artifact_versions))`).Scan(&written); err != nil {
		t.Fatalf("count what the writes stored: %v", err)
	}
	return written
}

func settleWrites(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	if err := api.ServerDepsForTest(served).Docs.Quiesce(t.Context()); err != nil {
		t.Fatalf("settle the documents: %v", err)
	}
}

func namesOfStoredRows(t *testing.T, database *store.Store) (names []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(name) from (
		select key from projects union all select key from issues union all select title from issues
		union all select id::text from artifacts union all select id::text from asks
		union all select unnest(array[id::text, body]) from comments where issue_key is not null or artifact_id is not null
	) stored(name) where length(name) > 3`).Scan(&names); err != nil {
		t.Fatalf("read the names that an answer may not hold: %v", err)
	}
	return names
}

func requireWritten(t *testing.T, what string, answer *httptest.ResponseRecorder, status int) {
	t.Helper()
	if answer.Code != status || apitest.Replayed(answer) {
		t.Fatalf("%s: %d %s, want %d from a first write", what, answer.Code, answer.Body.String(), status)
	}
}

func isKeptAnswer(answer *httptest.ResponseRecorder, status int) bool {
	return apitest.Replayed(answer) && answer.Code == status && !strings.Contains(answer.Body.String(), contracts.IdempotencyAnswerNotKept)
}

var stepsSentByAToken = []string{
	"PATCH /api/v2/agents/{session_id}",
	"PATCH /api/v2/issues/{key}: its design gates alone",
	"PATCH /api/v2/projects/{key}: its gated steps, by the deployment's daemon",
	"POST /api/v2/artifacts/{id}/asks: dry run",
	"POST /api/v2/comments/{id}/direct-replies",
	"POST /api/v2/comments/{id}/replies",
	"POST /api/v2/going-runs",
	"POST /api/v2/issues/{key}/asks: dry run",
	"POST /api/v2/issues/{key}/check-in/reminders",
	"POST /api/v2/issues/{key}/check-in/reports",
	"POST /api/v2/issues/{key}/handoffs",
	"POST /api/v2/issues/{key}/notice-comments",
	"POST /api/v2/issues/{key}/parent-approvals",
	"POST /api/v2/issues/{key}/role-failures",
	"POST /api/v2/issues/{key}/role-failures: a failure the issue holds",
	"POST /api/v2/issues/{key}/tasks/{task}/release/open",
	"POST /api/v2/issues/{key}/tasks/{task}/release/open: with the hand-back act",
	"POST /api/v2/messages/{id}/replies",
	"POST /api/v2/messages/{id}/replies: a follow-up",
	"POST /api/v2/projects/{key}/legion-outages",
	"POST /api/v2/projects/{key}/spec-check-results",
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report",
	"PUT /api/v2/comments/{id}/deliveries/{attempt}/state",
	"PUT /api/v2/going-runs/{id}/plan-review",
	"PUT /api/v2/going-runs/{id}/reversal",
	"PUT /api/v2/going-runs/{id}/state",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/plans/{id}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-session-set: the set it holds, in another order",
	"PUT /api/v2/issues/{key}/role-holder-set",
	"PUT /api/v2/issues/{key}/role-holder-set: the set it holds, in another order",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
	"PUT /api/v2/issues/{key}/steps/{id}",
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
	"PUT /api/v2/issues/{key}/workflow/import",
	"PUT /api/v2/issues/{key}/workflow/import/continuation",
	"PUT /api/v2/issues/{key}/workflow/waits/{id}",
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement",
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
	"PUT /api/v2/projects/{key}/legion/fence",
}

var stepsStillTaken = []string{
	"DELETE /api/v2/projects/{key}/access/persons/{email}",
	"PUT /api/v2/projects/{key}/access",
	"PUT /api/v2/projects/{key}/access/persons/{email}",
}

// stepsKeepingTheirAnswer answer their repeat as before once the project is hidden, each for its reason.
var stepsKeepingTheirAnswer = map[string]string{
	"DELETE /api/v2/artifacts/{id}": "the write removed the row of its own path; the kept 204 holds no word, and goes only to who removed it",
}

var patternsThatRefuseARepeat = []string{"/api/v2/issues", "/api/v2/projects", "/api/v2/issues/{key}/comments", "/api/v2/asks/{id}/rewrite", "/api/v2/asks/{id}/rewrites",
	"/api/v2/issues/{key}/tasks/{task}/release/open"}

// The tour's keyed writes are walked in eight parts, each of every eighth step on a tour of its own: in four
// parts, a part took up to 59.4 s, near the 60 s case cap.
func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden1(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden2(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden3(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden4(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden5(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden6(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden7(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden8(t *testing.T) {
	t.Parallel()
	repeatHiddenPart(t)
}

func repeatHiddenParts() []func(*testing.T) {
	return []func(*testing.T){
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden1,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden2,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden3,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden4,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden5,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden6,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden7,
		TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden8,
	}
}

func repeatHiddenPart(t *testing.T) {
	t.Helper()
	parts := repeatHiddenParts()
	part := slices.IndexFunc(parts, func(test func(*testing.T)) bool { return apitest.TestName(test) == t.Name() })
	if part < 0 {
		t.Fatalf("repeatHiddenParts does not list %s, so nothing says which steps it walks", t.Name())
	}
	tour, names, patterns := witnessedTour(t), map[string]bool{}, map[string]bool{}
	var walked []testserver.TourStep
	ownNames, ownPatterns := map[string]bool{}, map[string]bool{}
	for index, step := range testserver.TourSteps() {
		route := tour.StepRoute(t, step)
		if !usecases.KeyedMethodForTest(route) {
			continue
		}
		names[step.NameMethod()] = true
		if !slices.Contains(stepsSentByAToken, step.NameMethod()) {
			patterns[route.Pattern] = true
			ownPatterns[route.Pattern] = ownPatterns[route.Pattern] || index%len(parts) == part
		}
		if index%len(parts) == part {
			ownNames[step.NameMethod()] = true
			walked = append(walked, step)
		}
	}
	found := repeatHidden(t, tour, walked)
	ofPart := func(listed []string) (held []string) {
		for _, name := range listed {
			if !names[name] {
				t.Errorf("the tour holds no step %q, which this test lists", name)
			}
			if ownNames[name] {
				held = append(held, name)
			}
		}
		return held
	}
	slices.Sort(found.sentByAToken)
	slices.Sort(found.stillTaken)
	slices.Sort(found.kept)
	if want := ofPart(stepsSentByAToken); !slices.Equal(found.sentByAToken, want) {
		t.Errorf("a token sends the steps %q, which this test leaves out, want %q", found.sentByAToken, want)
	}
	if want := ofPart(stepsStillTaken); !slices.Equal(found.stillTaken, want) {
		t.Errorf("a fresh write of the steps %q is still taken, so that their repeats aren't compared, want %q", found.stillTaken, want)
	}
	if want := ofPart(slices.Sorted(maps.Keys(stepsKeepingTheirAnswer))); !slices.Equal(found.kept, want) {
		t.Errorf("the steps %q keep their answer, want %q", found.kept, want)
	}
	for _, pattern := range patternsThatRefuseARepeat {
		if !patterns[pattern] || ownPatterns[pattern] && !slices.Contains(found.refused, pattern) {
			t.Errorf("no repeat of %s was refused: the tour doesn't hold it", pattern)
		}
	}
}

type hiddenRepeats struct {
	sentByAToken, stillTaken, kept, refused []string
}

func repeatHidden(t *testing.T, tour *testserver.RouteTour, steps []testserver.TourStep) (found hiddenRepeats) {
	t.Helper()
	for _, step := range steps {
		route := tour.StepRoute(t, step)
		t.Run(step.NameMethod(), func(t *testing.T) {
			tour, request := step.SetupMethod(t, tour)
			if request.As.Login == "" {
				found.sentByAToken = append(found.sentByAToken, step.NameMethod())
				return
			}
			key := uuid.NewString()
			first := tour.Send(t, route, request, key)
			requireWritten(t, "the first send", first, step.Status)
			settleWrites(t, tour.Served)
			var before []byte
			if err := tour.Database.Pool.QueryRow(t.Context(),
				`select coalesce(jsonb_object_agg(key, jsonb_build_array(owner, visibility)), '{}') from projects`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			restore := func() {
				apitest.SeedExec(t, tour.Database, "every project as it was", `update projects p
					set owner = held.value->>0, visibility = held.value->>1 from jsonb_each($1::jsonb) held where held.key = p.key`, string(before))
			}
			hidden, written := namesOfStoredRows(t, tour.Database), countWritten(t, tour.Database)
			apitest.SeedExec(t, tour.Database, "every project a stranger's", `update projects set owner = 'stranger@example.com', visibility = 'private'`)
			defer restore()
			again := tour.Send(t, route, request, key)
			if after := countWritten(t, tour.Database); after != written {
				t.Errorf("the repeat wrote: %s, before it %s", after, written)
			}

			takesAProject := route.Pattern == "/api/v2/projects"
			if takesAProject {
				if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusNotFound || code != apicode.ProjectNotFound.Name() {
					t.Errorf("the repeat answers %d %s, want 404 %s", again.Code, again.Body.String(), apicode.ProjectNotFound.Name())
				}
			}
			fresh := again
			if route.Sight == core.SightPathForTest || route.Sight == core.SightProjectSettingsForTest || route.Pattern == "/api/v2/issues" {
				if fresh = tour.Send(t, route, request, uuid.NewString()); fresh.Code < http.StatusBadRequest {
					found.stillTaken = append(found.stillTaken, step.NameMethod())
					return
				}
			}
			if fresh != again || takesAProject {
				found.refused = append(found.refused, route.Pattern)
				if reason, keeps := stepsKeepingTheirAnswer[step.NameMethod()]; keeps {
					found.kept = append(found.kept, step.NameMethod())
					if !isKeptAnswer(again, step.Status) || again.Body.Len() != 0 || fresh.Code != http.StatusNotFound {
						t.Errorf("the repeat answers %d %s, and a fresh write %d %s, want the kept answer without a word, and 404: %s",
							again.Code, again.Body.String(), fresh.Code, fresh.Body.String(), reason)
					}
				} else if !takesAProject && (again.Code < http.StatusBadRequest || again.Code != fresh.Code || again.Body.String() != fresh.Body.String()) {
					t.Errorf("the repeat answers %d %s\nwant what a fresh write answers its caller now: %d %s",
						again.Code, again.Body.String(), fresh.Code, fresh.Body.String())
				}
				restore()
				back := tour.Send(t, route, request, key)
				if !isKeptAnswer(back, step.Status) || first.Body.Len() != 0 && !apitest.JsonEqual(t,
					apitest.WithoutMembers(t, back.Body.Bytes(), step.ReplayMoves), string(apitest.WithoutMembers(t, first.Body.Bytes(), step.ReplayMoves))) {
					t.Errorf("once its caller sees the project again, the repeat answers %d %s\nwant the first answer: %d %s",
						back.Code, back.Body.String(), first.Code, first.Body.String())
				}
				return
			}
			sending := tour.Request(t, route, request, key)
			sent := sending.URL.String()
			if sending.Body != nil {
				var body bytes.Buffer
				if _, err := body.ReadFrom(sending.Body); err != nil {
					t.Fatal(err)
				}
				sent += body.String()
			}
			for _, name := range hidden {
				if strings.Contains(again.Body.String(), name) && !strings.Contains(sent, name) {
					t.Errorf("the repeat names %q of a project that its caller no longer sees: %d %s", name, again.Code, again.Body.String())
				}
			}
		})
	}
	return found
}

type repeatedWrite struct {
	name, path string
	body       map[string]any
	names      bool
	rereads    bool
}

const (
	repeatsHidden = "HIDDEN"
	repeatsOpen   = "OPEN"
)

func repeatedWrites(of apitest.ProjectFixture) []repeatedWrite {
	issue := map[string]any{"project": of.Key, "title": "Words of " + of.Key, "force": true}
	comment := map[string]any{"body": "Words of " + of.Key}
	return []repeatedWrite{
		{"an issue on v1", "/api/v1/issues", issue, true, false},
		{"an issue on v2", "/api/v2/issues", issue, true, false},
		{"a comment on v1", "/api/v1/issues/" + of.Issue + "/comments", comment, true, true},
		{"a comment on v2", "/api/v2/issues/" + of.Issue + "/comments", comment, true, true},
		{"a question of the project", "/api/v2/going-requests", map[string]any{"words": "What of " + of.Key + "?", "project": of.Key}, true, false},
		{"a question of every project", "/api/v2/going-requests", map[string]any{"words": "What of " + of.Key + " and the others?"}, false, false},
	}
}

func membersThatDiffer(t *testing.T, first, again []byte) (differing []string) {
	t.Helper()
	var before, after map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(first, &before), json.Unmarshal(again, &after)); err != nil {
		t.Fatalf("decode the first answer and the repeat: %v\n%s\n%s", err, first, again)
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if !bytes.Equal(before[name], after[name]) {
			differing = append(differing, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(after)) {
		if _, held := before[name]; !held {
			differing = append(differing, name)
		}
	}
	return differing
}

type repeatSender struct {
	name string
	send func(t *testing.T, path string, body map[string]any, key string) *httptest.ResponseRecorder
}

func personAtSignIn(handler http.Handler) repeatSender {
	return repeatSender{"the person at the sign-in", func(t *testing.T, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, handler, http.MethodPost, path, body, apitest.BrokerTestPerson, key)
	}}
}

func agentOfThePerson(t *testing.T, rig *testserver.BrokerTokenRig, name string, projects ...string) repeatSender {
	t.Helper()
	return agentHolding(t, rig, name, func(says *ciphertoken.Introspection) { says.Projects = projects })
}

func agentHolding(t *testing.T, rig *testserver.BrokerTokenRig, name string, shape func(*ciphertoken.Introspection)) repeatSender {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(caller.Jkt)
	says.Session = "ses-" + uuid.NewString()
	shape(&says)
	rig.Broker.Says(token, says)
	return repeatSender{name, func(t *testing.T, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}}
}

func TestAMessageKeepsItsSenderAndItsEventsWhereItsServerDiedAtTheDelivery(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules, EnvoyURL: listener.URL})
	(*api.ServerRequestKeyRenewalForTest(rig.Served)) = apitest.PastTheRun
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	apitest.SeedExec(t, rig.Database, "place the recipient in the open project", `insert into session_projects (session_id, project_key) values ('s1', $1)`, repeatsOpen)
	sender, another := agentOfThePerson(t, rig, "the sender", repeatsOpen), agentOfThePerson(t, rig, "another agent of the person", repeatsOpen)
	input := map[string]any{"body": "What of HIDDEN?", "delivery": "steer"}
	key := uuid.NewString()
	type sent struct {
		ID         string                `json:"id"`
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	committed, release := testserver.HoldAfterTheNextDeliveryCommit(t, rig.Served)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- sender.send(t, "/api/v2/agents/s1/messages", input, key) }()
	testwait.Receive(t, "the first send to commit", committed)
	apitest.SeedExec(t, rig.Database, "the lease of the first server lapses", `
		update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key like '%' || $1`, key)
	var message string
	var created int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select payload ->> 'id', id from events where type = 'comment.created' order by id desc limit 1`).Scan(&message, &created); err != nil {
		t.Fatal(err)
	}

	refused := another.send(t, "/api/v2/agents/s1/messages", input, key)
	if refused.Code != http.StatusCreated || !strings.Contains(refused.Body.String(), contracts.IdempotencyAnswerNotKept) ||
		strings.Contains(refused.Body.String(), message) || strings.Contains(refused.Body.String(), repeatsHidden) {
		t.Errorf("another agent repeats: %d %s, want %d and %s without the message", refused.Code, refused.Body.String(),
			http.StatusCreated, contracts.IdempotencyAnswerNotKept)
	}
	again := sender.send(t, "/api/v2/agents/s1/messages", input, key)
	if repeat := apitest.DecodeBody[sent](t, again); !isKeptAnswer(again, http.StatusCreated) || repeat.ID != message || !slices.Contains(repeat.Recipients.EventIDs, created) {
		t.Errorf("the sender repeats: %d %s, want message %s and its event %d", again.Code, again.Body.String(), message, created)
	}
	release()
	first := apitest.AwaitResponse(t, answered)
	requireWritten(t, "the first send", first, http.StatusCreated)
	if answer := apitest.DecodeBody[sent](t, first); answer.ID != message || !slices.Contains(answer.Recipients.EventIDs, created) {
		t.Errorf("the first send answers %s, want message %s and its event %d", first.Body.String(), message, created)
	}
	testserver.SettledMessageDelivery(t, rig.Database, message, 1)
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"s1"}) {
		t.Errorf("listener sends = %v, want the one of the first request", got)
	}
}

func TestAKeptAnswerGoesOnlyToWhoSeesWhatItNames(t *testing.T) {
	for at, write := range repeatedWrites(apitest.ProjectFixture{}) {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
			hidden := repeatedWrites(testserver.SeedProject(t, rig, repeatsHidden, "Hidden"))[at]
			open := repeatedWrites(testserver.SeedProject(t, rig, repeatsOpen, "Open"))[at]
			testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
			person := personAtSignIn(rig.Handler)
			own := agentOfThePerson(t, rig, "the project's own agent", repeatsHidden)
			other := agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
			unlisted := agentOfThePerson(t, rig, "an agent whose token lists no project")

			first := map[string]*httptest.ResponseRecorder{}
			writes := func(writer repeatSender, write repeatedWrite) string {
				t.Helper()
				key := uuid.NewString()
				answer := writer.send(t, write.path, write.body, key)
				requireWritten(t, writer.name+" writes", answer, http.StatusCreated)
				first[key] = answer
				return key
			}
			byPerson, byOwn := writes(person, hidden), writes(own, hidden)
			openByUnlisted, openByOther := writes(unlisted, open), writes(other, open)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			written := countWritten(t, rig.Database)

			gets := func(asker repeatSender, write repeatedWrite, keys ...string) {
				t.Helper()
				for _, key := range keys {
					answer := asker.send(t, write.path, write.body, key)
					kept := bytes.Equal(answer.Body.Bytes(), first[key].Body.Bytes())
					if write.rereads {
						differing := membersThatDiffer(t, first[key].Body.Bytes(), answer.Body.Bytes())
						if kept = len(differing) == 0 || slices.Equal(differing, []string{"write_recipients"}); !kept {
							t.Errorf("the repeat of %s differs in %q", write.name, differing)
						}
					}
					if !isKeptAnswer(answer, http.StatusCreated) || !kept {
						t.Errorf("%s repeats: %d %s\nwant the first answer byte for byte: %s", asker.name, answer.Code, answer.Body.String(), first[key].Body.String())
					}
				}
			}
			getsNothing := func(asker repeatSender, write repeatedWrite, keys ...string) {
				t.Helper()
				for _, key := range keys {
					answer := asker.send(t, write.path, write.body, key)
					if write.names && answer.Code != http.StatusNotFound {
						t.Errorf("%s repeats: %d %s, want 404", asker.name, answer.Code, answer.Body.String())
					}
					var kept struct {
						ID  string `json:"id"`
						Key string `json:"key"`
					}
					if err := json.Unmarshal(first[key].Body.Bytes(), &kept); err != nil || kept.ID+kept.Key == "" {
						t.Fatalf("the first answer names nothing (%v): %s", err, first[key].Body.String())
					}
					sent, err := json.Marshal([]any{write.path, write.body})
					if err != nil {
						t.Fatal(err)
					}
					for _, word := range []string{repeatsHidden, kept.ID, kept.Key} {
						if word != "" && strings.Contains(answer.Body.String(), word) && !strings.Contains(string(sent), word) {
							t.Errorf("%s repeats and reads %q: %d %s", asker.name, word, answer.Code, answer.Body.String())
						}
					}
				}
			}
			gets(person, hidden, byPerson, byOwn)
			gets(own, hidden, byOwn)
			getsNothing(other, hidden, byPerson, byOwn)
			gets(other, open, openByOther)
			gets(person, open, openByOther, openByUnlisted)
			if write.names {
				gets(own, hidden, byPerson)
				gets(other, open, openByUnlisted)
				getsNothing(unlisted, hidden, byPerson, byOwn)
				gets(unlisted, open, openByUnlisted, openByOther)
			} else {
				gets(unlisted, open, openByUnlisted)
				getsNothing(unlisted, hidden, byPerson, byOwn)
				getsNothing(unlisted, open, openByOther)
				getsNothing(own, hidden, byPerson)
				getsNothing(other, open, openByUnlisted)
			}

			apitest.SeedExec(t, rig.Database, "the person loses the project", `update projects set owner = 'stranger@example.com' where key = $1`, repeatsHidden)
			getsNothing(other, hidden, byPerson, byOwn)
			gets(other, open, openByOther)
			if write.names {
				getsNothing(person, hidden, byPerson, byOwn)
				getsNothing(own, hidden, byPerson, byOwn)
				getsNothing(unlisted, hidden, byPerson, byOwn)
			} else {
				gets(person, hidden, byPerson, byOwn)
			}
			gets(person, open, openByOther)

			apitest.SeedExec(t, rig.Database, "the person has the project again", `update projects set owner = $2 where key = $1`, repeatsHidden, apitest.BrokerTestPerson)
			gets(person, hidden, byPerson)
			gets(own, hidden, byOwn)
			restarted, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Store: rig.Database})
			gets(personAtSignIn(restarted), hidden, byPerson)
			if after := countWritten(t, rig.Database); after != written {
				t.Errorf("the repeats wrote: %s, before them %s", after, written)
			}
		})
	}
}

func holderOfAPersonalToken(t *testing.T, rig *testserver.BrokerTokenRig, name string) repeatSender {
	t.Helper()
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson)
	return repeatSender{name, func(t *testing.T, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "")
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}}
}

func TestAnAnswerThatNamesNoProjectGoesBackToItsWriterAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	const path = "/api/v2/going-requests"
	question := map[string]any{"words": "What of HIDDEN and the others?"}
	person, keys := personAtSignIn(rig.Handler), map[string]string{}
	for _, form := range []struct {
		name            string
		writer, another repeatSender
	}{
		{"sessions", agentOfThePerson(t, rig, "the session"), agentOfThePerson(t, rig, "another session")},
		{"personal tokens", holderOfAPersonalToken(t, rig, "the personal token"), holderOfAPersonalToken(t, rig, "another personal token")},
	} {
		t.Run(form.name, func(t *testing.T) {
			key := uuid.NewString()
			first := form.writer.send(t, path, question, key)
			requireWritten(t, form.writer.name+" asks", first, http.StatusCreated)
			for _, asker := range []repeatSender{form.writer, person} {
				if again := asker.send(t, path, question, key); !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() {
					t.Errorf("%s repeats: %d %s, want the first answer %s", asker.name, again.Code, again.Body.String(), first.Body.String())
				}
			}
			refused := form.another.send(t, path, question, key).Body.String()
			if !strings.Contains(refused, "ANSWER_NOT_KEPT") || strings.Contains(refused, repeatsHidden) || !strings.Contains(refused, "read what the request wrote") {
				t.Errorf("%s repeats: %s, want ANSWER_NOT_KEPT without the words", form.another.name, refused)
			}
			keys[form.name] = key
		})
	}
	t.Run("a success that stored nothing", func(t *testing.T) {
		apitest.SeedExec(t, rig.Database, "the write stored nothing", `update request_keys set committed_at = null where idempotency_key like '%' || $1`, keys["sessions"])
		refused := agentOfThePerson(t, rig, "a third session").send(t, path, question, keys["sessions"]).Body.String()
		if !strings.Contains(refused, "may have acted elsewhere") || strings.Contains(refused, "wrote nothing") {
			t.Errorf("another session repeats a success that stored nothing: %s, want no word that it may simply be sent again", refused)
		}
	})
	t.Run("a refusal", func(t *testing.T) {
		key, long := uuid.NewString(), map[string]any{"words": strings.Repeat("w", contracts.GoingWordsMax+1)}
		refusal := person.send(t, path, long, key)
		if refusal.Code != http.StatusBadRequest {
			t.Fatalf("a question over the limit: %d %s, want 400", refusal.Code, refusal.Body.String())
		}
		if again := person.send(t, path, long, key); !isKeptAnswer(again, refusal.Code) || again.Body.String() != refusal.Body.String() {
			t.Errorf("who got the refusal repeats: %d %s, want it again: %s", again.Code, again.Body.String(), refusal.Body.String())
		}
		if again := agentOfThePerson(t, rig, "a session").send(t, path, long, key); !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") {
			t.Errorf("a session repeats what was refused to the person: %d %s, want ANSWER_NOT_KEPT", again.Code, again.Body.String())
		}
	})
	t.Run("a session that the token names", func(t *testing.T) {
		const target = "/api/v2/priorities"
		session := "ses-" + uuid.NewString()
		named := agentHolding(t, rig, "the named session", func(says *ciphertoken.Introspection) { says.Session = session })
		requireWritten(t, "the session itself asks", named.send(t, path, question, uuid.NewString()), http.StatusCreated)
		priority := map[string]any{"title": "What HIDDEN needs first, " + session, "actor": map[string]any{"kind": "session", "id": session}}
		token, key := holderOfAPersonalToken(t, rig, "the personal token"), uuid.NewString()
		first := token.send(t, target, priority, key)
		requireWritten(t, "the token writes for a session", first, http.StatusCreated)
		var charged string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(charged_session, '') from request_keys where idempotency_key like '%' || $1`, key).Scan(&charged); err != nil || charged != session {
			t.Fatalf("the key is charged to %q (%v), want the session that the token named, or this proves nothing", charged, err)
		}
		if again := token.send(t, target, priority, key); !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() {
			t.Errorf("the token repeats: %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
		if refused := named.send(t, target, priority, key).Body.String(); !strings.Contains(refused, contracts.IdempotencyAnswerNotKept) || strings.Contains(refused, repeatsHidden) {
			t.Errorf("the session that the token named repeats: %s, want ANSWER_NOT_KEPT without the words", refused)
		}
	})
	t.Run("an answer that an earlier release kept", func(t *testing.T) {
		session := "ses-" + uuid.NewString()
		writer := agentHolding(t, rig, "the session", func(says *ciphertoken.Introspection) { says.Session = session })
		key := uuid.NewString()
		first := writer.send(t, path, question, key)
		requireWritten(t, "the session asks", first, http.StatusCreated)
		apitest.SeedExec(t, rig.Database, "the key holds its session alone", `update request_keys set headers = headers - $1::text, charged_session = $2
			where idempotency_key like '%' || $3`, core.StoredSuccessorValue+"writer", session, key)
		if again := writer.send(t, path, question, key); !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() {
			t.Errorf("the session repeats: %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
		}
		if refused := agentOfThePerson(t, rig, "another session").send(t, path, question, key).Body.String(); !strings.Contains(refused, "ANSWER_NOT_KEPT") {
			t.Errorf("another session repeats: %s, want ANSWER_NOT_KEPT", refused)
		}
	})
}

func TestAnAgentWithANamedTokenRepeatsOnlyWhatItsProjectHolds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	hidden := testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	named := func(name, project string) repeatSender {
		return agentHolding(t, rig, name, func(says *ciphertoken.Introspection) {
			says.ProjectScope, says.Projects = cipheroauth.ProjectScopeNamed, []string{project}
		})
	}
	own, other := named("the named token of the project", repeatsHidden), named("the named token of another project", repeatsOpen)
	var taken []string
	for _, write := range repeatedWrites(hidden) {
		key := uuid.NewString()
		first := own.send(t, write.path, write.body, key)
		if first.Code != http.StatusCreated {
			t.Logf("%s: the route refuses a named token: %d %s", write.name, first.Code, first.Body.String())
			continue
		}
		taken = append(taken, write.name)
		if again := own.send(t, write.path, write.body, key); !isKeptAnswer(again, http.StatusCreated) {
			t.Errorf("%s repeats %s: %d %s, want the kept answer", own.name, write.name, again.Code, again.Body.String())
		}
		again := other.send(t, write.path, write.body, key)
		if isKeptAnswer(again, http.StatusCreated) && !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") || !write.names && strings.Contains(again.Body.String(), repeatsHidden) ||
			write.names && again.Code < http.StatusBadRequest {
			t.Errorf("%s repeats %s: %d %s, want a refusal", other.name, write.name, again.Code, again.Body.String())
		}
	}
	if want := []string{"an issue on v1", "an issue on v2", "a comment on v1", "a comment on v2", "a question of the project", "a question of every project"}; !slices.Equal(taken, want) {
		t.Errorf("a named token of the project may send %q, want %q", taken, want)
	}
}

func TestAKeptAnswerNamesNoAgentThatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules, EnvoyURL: listener.URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	apitest.SeedExec(t, rig.Database, "the reviewer works in the hidden project, and the planner in the open one",
		`insert into session_projects (session_id, project_key) values ('reviewer', $1), ('planner', $2)`, repeatsHidden, repeatsOpen)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	person := personAtSignIn(rig.Handler)
	empty := map[string]any{"body": "Anyone?", "delivery": "steer", "session_ids": []string{"reviewer", "ghost"}}
	emptyKey, path := uuid.NewString(), "/api/v2/broadcasts"
	refusal := person.send(t, path, empty, emptyKey)
	if refusal.Code != http.StatusBadRequest || !strings.Contains(refusal.Body.String(), "Reviewer") {
		t.Fatalf("a broadcast that reaches nobody: %d %s, want 400 with the title of the one left out", refusal.Code, refusal.Body.String())
	}
	if again := person.send(t, path, empty, emptyKey); !isKeptAnswer(again, refusal.Code) || again.Body.String() != refusal.Body.String() {
		t.Errorf("while every project is public, the repeat answers %d %s, want the kept refusal %s", again.Code, again.Body.String(), refusal.Body.String())
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	if again := person.send(t, path, empty, emptyKey); again.Code != http.StatusBadRequest || !strings.Contains(again.Body.String(), contracts.IdempotencyAnswerNotKept) || strings.Contains(again.Body.String(), "Reviewer") {
		t.Errorf("once a project is private, the repeat answers %d %s, want ANSWER_NOT_KEPT without the title", again.Code, again.Body.String())
	}
	sent, key := map[string]any{"body": "A word.", "delivery": "steer", "session_ids": []string{"planner", "reviewer"}}, uuid.NewString()
	requireWritten(t, "a broadcast that leaves the reviewer out", person.send(t, path, sent, key), http.StatusCreated)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	leftOut := func(answer *httptest.ResponseRecorder) []core.BroadcastExclusion {
		t.Helper()
		if !isKeptAnswer(answer, http.StatusCreated) {
			t.Fatalf("the repeated broadcast answers %d %s, want it as sent", answer.Code, answer.Body.String())
		}
		return apitest.DecodeBody[struct {
			Excluded []core.BroadcastExclusion `json:"excluded"`
		}](t, answer).Excluded
	}
	if excluded := leftOut(person.send(t, path, sent, key)); len(excluded) != 1 || excluded[0].Title != "Reviewer" || excluded[0].Reason == contracts.NoLiveSession {
		t.Errorf("a member repeats a broadcast that left out %+v, want the reviewer with its title and reason", excluded)
	}
	apitest.SeedExec(t, rig.Database, "the person loses the project", `update projects set owner = 'stranger@example.com' where key = $1`, repeatsHidden)
	if excluded := leftOut(person.send(t, path, sent, key)); !slices.Equal(excluded, []core.BroadcastExclusion{{SessionID: "reviewer", Reason: contracts.NoLiveSession}}) {
		t.Errorf("who lost the project repeats a broadcast that left out %+v, want the reviewer as a session that isn't there", excluded)
	}
	apitest.SeedExec(t, rig.Database, "the person has the project again", `update projects set owner = $2 where key = $1`, repeatsHidden, apitest.BrokerTestPerson)
}

func TestAKeptRefusalOfAHiddenItemAnswersAsForAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Register:      apptest.RegisterModules,
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(modeltest.New(t).URL), Rules: reviewer.DefaultRules}),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	hidden, open := testserver.SeedProject(t, rig, repeatsHidden, "Hidden"), testserver.SeedProject(t, rig, repeatsOpen, "Open")
	apitest.RequireTaken(t, "answer the question", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+hidden.Ask+"/answer",
		map[string]any{"text": "That way."}, apitest.BrokerTestPerson), http.StatusOK)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	answer := map[string]any{"body": "Words.", "ask_id": open.Ask}
	for _, write := range []struct {
		name, path string
		body       map[string]any
	}{
		{"a rewrite of a closed question", "/api/v2/asks/" + hidden.Ask + "/instructed-rewrites", map[string]any{"instructions": "Shorter."}},
		{"an answer to a question of another issue on v1", "/api/v1/issues/" + hidden.Issue + "/comments", answer},
		{"an answer to a question of another issue on v2", "/api/v2/issues/" + hidden.Issue + "/comments", answer},
	} {
		t.Run(write.name, func(t *testing.T) {
			key := uuid.NewString()
			refusal := person.send(t, write.path, write.body, key)
			if refusal.Code < http.StatusBadRequest || refusal.Code >= http.StatusInternalServerError || apitest.Replayed(refusal) {
				t.Fatalf("the first send: %d %s, want a refusal that is kept", refusal.Code, refusal.Body.String())
			}
			if again := person.send(t, write.path, write.body, key); !isKeptAnswer(again, refusal.Code) || again.Body.String() != refusal.Body.String() {
				t.Errorf("a member repeats: %d %s, want the kept refusal %s", again.Code, again.Body.String(), refusal.Body.String())
			}
			asForMissing := func(asker repeatSender) {
				t.Helper()
				again, fresh := asker.send(t, write.path, write.body, key), asker.send(t, write.path, write.body, uuid.NewString())
				if again.Code != http.StatusNotFound || again.Code != fresh.Code || again.Body.String() != fresh.Body.String() || again.Body.String() == refusal.Body.String() {
					t.Errorf("%s repeats: %d %s, want what a fresh write answers: %d %s", asker.name, again.Code, strings.TrimSpace(again.Body.String()), fresh.Code, fresh.Body.String())
				}
			}
			asForMissing(other)
			apitest.SeedExec(t, rig.Database, "the person loses the project", `update projects set owner = 'stranger@example.com' where key = $1`, repeatsHidden)
			asForMissing(person)
			apitest.SeedExec(t, rig.Database, "the person has the project again", `update projects set owner = $2 where key = $1`, repeatsHidden, apitest.BrokerTestPerson)
			if again := person.send(t, write.path, write.body, key); !isKeptAnswer(again, refusal.Code) || again.Body.String() != refusal.Body.String() {
				t.Errorf("a member repeats once more: %d %s, want the kept refusal %s", again.Code, again.Body.String(), refusal.Body.String())
			}
		})
	}
}

func TestARepeatReadsAsBeforeWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Tracer: trace})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	of := testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	counted := personAtSignIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.Handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), apitest.CountedRead{}, true)))
	}))
	statements := map[string]int{
		"an issue on v1": 10, "an issue on v2": 10, "a comment on v1": 8, "a comment on v2": 8,
		"a question of the project": 6, "a question of every project": 6,
	}
	for _, write := range repeatedWrites(of) {
		t.Run(write.name, func(t *testing.T) {
			key := uuid.NewString()
			first := counted.send(t, write.path, write.body, key)
			requireWritten(t, "the first write", first, http.StatusCreated)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			trace.Take()
			again := counted.send(t, write.path, write.body, key)
			if !isKeptAnswer(again, http.StatusCreated) {
				t.Fatalf("the repeat answers %d %s, want the kept 201", again.Code, again.Body.String())
			}
			if differing := membersThatDiffer(t, first.Body.Bytes(), again.Body.Bytes()); len(differing) != 0 && !write.rereads {
				t.Fatalf("the repeat answers %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
			}
			sent := trace.Take()
			if want := statements[write.name]; len(sent) != want {
				t.Errorf("%s: the repeat sends %d statements while every project is public, want %d", write.name, len(sent), want)
			}
		})
	}
}

func TestAWriteThatDoesNotSayWhatItsKeptAnswerNamesIsRefused(t *testing.T) {
	t.Parallel()
	route := core.ApiRouteForTest{Method: http.MethodPost, Pattern: "/api/v2/tour-inventions", Version: core.ApiV2, Sight: core.SightFilteredForTest}
	if refused := api.UnstatedKeptAnswersForTest([]core.ApiRouteForTest{route}); !slices.Equal(refused, []string{"POST /api/v2/tour-inventions"}) {
		t.Errorf("the start refuses %v, want the write that nobody judged", refused)
	}
	recovers := core.ApiRouteForTest{Method: http.MethodPost, Pattern: "/api/v2/issues", Version: core.ApiV2, Sight: core.SightFilteredForTest, Resumes: true}
	if refused := api.RecoveredNamingWritesForTest([]core.ApiRouteForTest{route, recovers}); !slices.Equal(refused, []string{"POST /api/v2/issues"}) {
		t.Errorf("the start refuses %v, want the write that names an issue and answers from a record too", refused)
	}
	carries := core.ApiRouteForTest{Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/result-carries", Version: core.ApiV2, Sight: core.SightPathForTest, Resumes: true}
	if refused := api.RecoveredNamingWritesForTest([]core.ApiRouteForTest{carries}); !slices.Equal(refused, []string{"POST /api/v2/issues/{key}/result-carries"}) {
		t.Errorf("the start refuses %v, want the result that names its check's issue and answers from a record too", refused)
	}
	route.Sight = core.SightPathForTest
	if refused := api.UnstatedKeptAnswersForTest([]core.ApiRouteForTest{route}); len(refused) != 0 {
		t.Errorf("the start refuses %v, want none: the gate reads the row of its path", refused)
	}
}

// TestTheKeyedLayersOwnStatementsRunAsTheOwnerOnARequestPool sends keyed writes through a server on storetest.Request,
// whose role has no right on request_keys, so a keyed-layer statement that these writes reach outside the owner rule
// fails with 42501. They reach the claim and the in-flight read, the settle, the held key's read on a repeat, a
// takeover, the delete of an expired key, the lookup of a refused command-bar run, the read of an invocation's steps and
// a release. The server stores no display tree here: text_trees takes one from the server's own pool alone.
func TestTheKeyedLayersOwnStatementsRunAsTheOwnerOnARequestPool(t *testing.T) {
	t.Parallel()
	_, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, database, deps, apitest.BrokerTestPerson, "full", "")
	deps.Store = storetest.Request(t, database)
	requests := testserver.DirectServer(deps)
	*api.ServerBeforeTreeStoreForTest(requests) = runtime.Goexit
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(requests) {
		if route.Pattern != "/api/v2/going-requests" && route.Pattern != "/api/v2/me/invocations/{id}" {
			continue
		}
		handler := api.ServerRouteHandlerForTest(requests, route)
		mux.HandleFunc(route.Method+" "+route.Pattern, func(w http.ResponseWriter, r *http.Request) {
			viewer, err := access.Resolve(r.Context(), database.Pool, model.BrowserActor(r.Header.Get("X-Dispatch-User")))
			if err != nil {
				t.Errorf("resolve the reader of %s: %v", r.URL.Path, err)
			}
			handler(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Open: viewer.Open})))
		})
	}
	const path = "/api/v2/going-requests"
	question := map[string]any{"words": "Which way does the key go?"}
	send := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, mux, http.MethodPost, path, question, apitest.BrokerTestPerson, key)
	}
	kept := uuid.NewString()
	requireWritten(t, "the first write", send(kept), http.StatusCreated)
	if again := send(kept); !isKeptAnswer(again, http.StatusCreated) {
		t.Errorf("the repeat answers %d %s, want the kept 201", again.Code, again.Body.String())
	}
	for _, lost := range []struct{ what, change string }{
		{"a key whose write lost its answer and its lease", `status = null, headers = null, response = null, committed_at = null, recovery = null, leased_at = now() - interval '1 hour'`},
		{"a key past its lifetime", `created_at = now() - interval '3 days'`},
	} {
		key := uuid.NewString()
		requireWritten(t, "a write under "+lost.what, send(key), http.StatusCreated)
		apitest.SeedExec(t, database, lost.what, `update request_keys set `+lost.change+` where idempotency_key = $1`, key)
		requireWritten(t, "the write sent again under "+lost.what, send(key), http.StatusCreated)
	}
	refusedRun := apitest.NewDispatchRequest(t, http.MethodPost, path, question, apitest.BrokerTestPerson)
	refusedRun.Header.Set(contracts.IdempotencyKeyHeader, kept)
	refusedRun.Header.Set(contracts.GoingRunHeader, uuid.NewString())
	answer := httptest.NewRecorder()
	mux.ServeHTTP(answer, refusedRun)
	if answer.Code >= http.StatusInternalServerError {
		t.Errorf("a write for a run that is gone, under a key that answered, answers %d %s", answer.Code, answer.Body.String())
	}
	if steps := apitest.KeyedRequest(t, mux, http.MethodGet, "/api/v2/me/invocations/no-such-invocation", nil, apitest.BrokerTestPerson, ""); steps.Code != http.StatusOK {
		t.Errorf("the read of an invocation's steps answers %d %s, want 200", steps.Code, steps.Body.String())
	}
	released := uuid.NewString()
	requireWritten(t, "a write whose key is released", send(released), http.StatusCreated)
	var claim core.RequestKeyClaim
	if err := database.Pool.QueryRow(t.Context(), `update request_keys set status = null, headers = null, response = null, committed_at = null, recovery = null
		where idempotency_key = $1 returning login, idempotency_key, attempt, created_at`, released).Scan(&claim.Login, &claim.Key, &claim.Attempt, &claim.CreatedAt); err != nil {
		t.Fatalf("take the answer out of the released key: %v", err)
	}
	requestkit.Of(requests.Server).ReleaseRequestKey(store.WithViewer(t.Context(), store.Viewer{Person: apitest.BrokerTestPerson, Open: true}), claim)
	if left := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, released); left != 0 {
		t.Errorf("the release left %d rows of its key, want none", left)
	}
}

// TestAKeyedWritesTransactionKeepsItsKeyAsTheOwnerOnARequestPool runs, with no handler, the hold of a key until its
// recovery point is bound, the bind of that point and the commit mark, in one transaction of a request pool whose role
// has no right on request_keys, so a statement of the three outside the owner rule fails with 42501.
func TestAKeyedWritesTransactionKeepsItsKeyAsTheOwnerOnARequestPool(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	requests := storetest.Request(t, database)
	var claim core.RequestKeyClaim
	if err := database.Pool.QueryRow(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ('alice', $1, 'digest', 'POST', '/api/v2/issues/{key}/comments') returning login, idempotency_key, attempt, created_at`,
		uuid.NewString()).Scan(&claim.Login, &claim.Key, &claim.Attempt, &claim.CreatedAt); err != nil {
		t.Fatalf("claim a key: %v", err)
	}
	var running atomic.Bool
	running.Store(true)
	ctx := context.WithValue(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}), core.RequestKeyClaimKey{}, claim)
	ctx = store.WithBeforeCommit(ctx, requestkit.MarkRequestKeyCommitted(claim, &running, func() string { return "" }, nil))
	tx, err := requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var recovery core.RecoveryHandle[core.CommentRecovery]
	if err := recovery.HoldUntilBound(ctx, tx); err != nil {
		t.Fatalf("hold the key: %v", err)
	}
	if err := recovery.Bind(ctx, tx, core.CommentRecovery{CommentID: uuid.NewString()}); err != nil {
		t.Fatalf("bind the recovery point: %v", err)
	}
	// The request's Write-class statement: without one the store runs no before-commit step, so the commit mark never runs.
	if _, err := tx.Exec(ctx, `update issues set title = title where false`); err != nil {
		t.Fatalf("send a statement of the class Write: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit under the key's mark: %v", err)
	}
	var bound, marked bool
	if err := database.Pool.QueryRow(t.Context(), `select recovery is not null, committed_at is not null from request_keys where idempotency_key = $1`,
		claim.Key).Scan(&bound, &marked); err != nil || !bound || !marked {
		t.Errorf("the transaction left its key bound %t and marked %t (%v), want both", bound, marked, err)
	}
}
