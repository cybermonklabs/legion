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
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func countWritten(t *testing.T, database *store.Store) (written int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from issues) + (select count(*) from comments) +
		(select count(*) from going_requests) + (select count(*) from projects) + (select count(*) from asks) +
		(select count(*) from artifacts) + (select count(*) from artifact_versions)`).Scan(&written); err != nil {
		t.Fatalf("count what the writes stored: %v", err)
	}
	return written
}

func namesOfStoredRows(t *testing.T, database *store.Store) (names []string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(name) from (
		select key from projects union all select key from issues union all select title from issues
		union all select id::text from artifacts union all select id::text from asks
		union all select id::text from comments union all select body from comments
	) stored(name) where length(name) > 3`).Scan(&names); err != nil {
		t.Fatalf("read the names that an answer may not hold: %v", err)
	}
	return names
}

// requireWritten holds a first send to a write that took place. Two refusals of one key compare as equal, so a test of a
// repeat that doesn't ask this proves nothing.
func requireWritten(t *testing.T, what string, answer *httptest.ResponseRecorder, status int) {
	t.Helper()
	if answer.Code != status || apitest.Replayed(answer) {
		t.Fatalf("%s: %d %s, want %d from a first write", what, answer.Code, answer.Body.String(), status)
	}
}

func isKeptAnswer(answer *httptest.ResponseRecorder, status int) bool {
	return apitest.Replayed(answer) && answer.Code == status
}

func TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden(t *testing.T) {
	tour := witnessedTour(t)
	refused := 0
	for _, step := range testserver.TourSteps() {
		route := tour.StepRoute(t, step)
		if !core.KeyedMethodForTest(route) {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			tour, request := step.SetupMethod(t, tour)
			if request.As.Login == "" {
				return
			}
			key := uuid.NewString()
			first := tour.Send(t, route, request, key)
			requireWritten(t, "the first send", first, step.Status)
			testserver.AwaitBackgroundWrites(t, tour.Served)
			var before []byte
			if err := tour.Database.Pool.QueryRow(t.Context(),
				`select jsonb_object_agg(key, jsonb_build_array(owner, visibility)) from projects`).Scan(&before); err != nil {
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
				t.Errorf("the repeat wrote: %d rows, before it %d", after, written)
			}

			takesAProject := step.Pattern == "/api/v2/projects"
			fresh := again
			if route.Sight == core.SightPathForTest || route.Sight == core.SightProjectSettingsForTest || step.Pattern == "/api/v2/issues" {
				if fresh = tour.Send(t, route, request, uuid.NewString()); fresh.Code < http.StatusBadRequest {
					return
				}
			}
			if fresh != again || takesAProject {
				refused++
				if again.Code < http.StatusBadRequest || again.Code != fresh.Code || again.Body.String() != fresh.Body.String() {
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
	if refused < 80 {
		t.Errorf("%d repeats were refused, want 80 and more: the tour no longer hides what its writes name", refused)
	}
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
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.PersonScopedTokenAnswer(caller.Jkt)
	says.Session, says.Projects = "ses-"+uuid.NewString(), projects
	rig.Broker.Says(token, says)
	return repeatSender{name, func(t *testing.T, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}}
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
				gets(unlisted, hidden, byPerson, byOwn)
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
				t.Errorf("the repeats wrote: %d rows, before them %d", after, written)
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
	route.Sight = core.SightPathForTest
	if refused := api.UnstatedKeptAnswersForTest([]core.ApiRouteForTest{route}); len(refused) != 0 {
		t.Errorf("the start refuses %v, want none: the gate reads the row of its path", refused)
	}
}
