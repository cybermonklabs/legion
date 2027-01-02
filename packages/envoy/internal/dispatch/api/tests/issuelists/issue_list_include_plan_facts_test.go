//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var factsOfPlansAlone = []string{"issue", "title", "closed_at", "plan", "duration_seconds", "failed_steps"}

type listedFacts struct {
	keys  []string
	facts map[string]map[string]json.RawMessage
	body  string
}

func walkListedFacts(t *testing.T, handler http.Handler, login, first string) listedFacts {
	t.Helper()
	walk := walkContinuedList(t, signedInAs(handler, login), first, nil)
	read := listedFacts{keys: walk.keys(), facts: map[string]map[string]json.RawMessage{}}
	for _, page := range walk.responses {
		members := apitest.DecodeBody[map[string]json.RawMessage](t, page)
		delete(members, "next")
		read.body += apitest.AsJSON(t, members)
		for _, row := range apitest.DecodeBody[struct {
			Items []struct {
				Key       string                     `json:"key"`
				PlanFacts map[string]json.RawMessage `json:"plan_facts"`
			} `json:"items"`
		}](t, page).Items {
			read.facts[row.Key] = row.PlanFacts
		}
	}
	return read
}

func factsOfProjectPlans(t *testing.T, handler http.Handler, login, query string, projects ...string) map[string]map[string]json.RawMessage {
	t.Helper()
	facts := map[string]map[string]json.RawMessage{}
	for _, project := range projects {
		path := "/api/v2/projects/" + project + "/plans?limit=200" + query
		page := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
		for _, item := range apitest.DecodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, page).Items {
			var key string
			if err := json.Unmarshal(item["issue"], &key); err != nil {
				t.Fatalf("%s: decode an issue's key: %v", path, err)
			}
			for _, member := range factsOfPlansAlone {
				if _, held := item[member]; !held {
					t.Errorf("%s answers %s without %s", path, key, member)
				}
				delete(item, member)
			}
			facts[key] = item
		}
	}
	return facts
}

type plansOfTwoProjects struct {
	handler                     http.Handler
	planned, crossed, idle      string
	ratedNatively, ratedByPlace string
	plannedInVault              string
	newestFirst, seen, ofVault  []string
}

func seedPlansOfTwoProjects(t *testing.T) plansOfTwoProjects {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	seen, hidden := apitest.CreateListedIssues(t, handler, "SEEN", 5), apitest.CreateListedIssues(t, handler, "VAULT", 2)
	testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", "SEEN")
	planned, crossed, idle, ratedNatively, ratedByPlace := seen[0], seen[1], seen[2], seen[3], seen[4]
	document := uuid.NewString()
	for _, key := range []string{planned, crossed, hidden[0]} {
		project, _, _ := strings.Cut(key, "-")
		daemon := apitest.DaemonSessionOf(project)
		apitest.PutPlanRecordOK(t, handler, key, uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))
		apitest.PutPlanRecordOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.DefaultPlanBody(daemon, 2), map[string]any{
			"source": "owner", "artifact_id": document, "version": 2,
			"tasks": []map[string]any{{"id": "web", "steps": []string{"implementer", "tester"}}},
		}))
		apitest.RecordRuns(t, handler, project, key,
			apitest.Run{Kind: "step", Role: "implementer", Place: 1, Started: new(apitest.At(1)), Ended: new(apitest.At(4)), Result: "passed"},
			apitest.Run{Kind: "step", Role: "tester", Place: 2, Started: new(apitest.At(4)), Ended: new(apitest.At(6)), Result: "failed"})
		for generation, reason := range map[int]string{1: "The tests came late in " + key, 2: "The second plan fit " + key} {
			apitest.PutRatingOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(daemon, generation),
				map[string]any{"rating": generation + 2, "rating_reason": reason}))
		}
	}
	const nativeSecret, positionalSecret = "A native retro of VAULT's agent", "A positional retro of VAULT's agent"
	ofVault := []string{"VAULT", nativeSecret, positionalSecret}
	for _, key := range []string{crossed, ratedNatively} {
		run := uuid.NewString()
		apitest.SeedFinishedAttempt(t, database, key, uuid.NewString(), run, "generated/retro/1/work", "retro", "retro", "pass", "", 30, 90, new(1), new(nativeSecret))
		apitest.SeedExec(t, database, "give the native run to VAULT's agent",
			`update workflow_task_attempts set team_project = 'VAULT' where issue_key = $1 and id = $2`, key, run)
		ofVault = append(ofVault, run)
	}
	for _, key := range []string{crossed, ratedByPlace} {
		run := uuid.NewString()
		apitest.PutRatingOK(t, handler, key, run, apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("SEEN"), 1),
			map[string]any{"rating": 2, "rating_reason": positionalSecret}))
		apitest.SeedExec(t, database, "give the positional run to VAULT's agent",
			`update workflow_nodes set made_by = '{"kind":"session","id":"legion-daemon:VAULT"}' where kind = 'step' and id = $1`, run)
		ofVault = append(ofVault, run)
	}
	apitest.SeedExec(t, database, "hand a task of each plan to an issue of VAULT", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,0,child_issue}', to_jsonb($1::text))
		where kind = 'plan'`, hidden[1])
	newestFirst := []string{hidden[1], crossed, ratedNatively, idle, ratedByPlace, hidden[0], planned}
	for index, key := range newestFirst {
		apitest.CloseIssueAt(t, handler, database, key, apitest.At(200-index))
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	return plansOfTwoProjects{
		handler: handler, planned: planned, crossed: crossed, idle: idle, ratedNatively: ratedNatively, ratedByPlace: ratedByPlace,
		plannedInVault: hidden[0],
		newestFirst:    newestFirst, seen: []string{crossed, ratedNatively, idle, ratedByPlace, planned}, ofVault: ofVault,
	}
}

func TestTheListOfDoneIssuesCarriesTheFactsOfTheirPlans(t *testing.T) {
	t.Parallel()
	fixture := seedPlansOfTwoProjects(t)
	handler := fixture.handler
	for _, reader := range []struct {
		login          string
		projects, want []string
		seesVault      bool
	}{
		{"alice", []string{"SEEN", "VAULT"}, fixture.newestFirst, true},
		{"bob", []string{"SEEN"}, fixture.seen, false},
	} {
		plans := factsOfProjectPlans(t, handler, reader.login, "", reader.projects...)
		if got, want := slices.Sorted(maps.Keys(plans)), slices.Sorted(slices.Values(reader.want)); !slices.Equal(got, want) {
			t.Fatalf("the plans of %v list %v to %s, want %v", reader.projects, got, reader.login, want)
		}
		for _, page := range []string{"limit=2&continuation=true", "limit=200"} {
			target := "/api/v2/issues?project=SEEN&project=VAULT&status=done&sort=-closed_at&include=plan_facts&" + page
			read := walkListedFacts(t, handler, reader.login, target)
			if !slices.Equal(read.keys, reader.want) {
				t.Errorf("%s lists %v to %s, want %v", target, read.keys, reader.login, reader.want)
			}
			for key, want := range plans {
				if got := read.facts[key]; !maps.EqualFunc(got, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
					t.Errorf("%s gives %s the facts of %s as\n%s\nwant what its project's plans answer\n%s", target, reader.login, key, apitest.AsJSON(t, got), apitest.AsJSON(t, want))
				}
			}
			for _, text := range fixture.ofVault {
				if strings.Contains(read.body, text) != reader.seesVault {
					t.Errorf("%s shows %s %q: %t, want %t", target, reader.login, text, !reader.seesVault, reader.seesVault)
				}
			}
		}
	}
}

// The filter keeps of done issues what the plans of their projects keep for the same reader. Two
// issues of SEEN have a rating alone, each of a run that an agent of the private project VAULT
// recorded. They are kept and counted for alice, who reads VAULT, and for no other reader: not for
// bob, and not for a member restricted to SEEN.
func TestThePlannedOrRatedFilterOfTheListsKeepsWhatTheirProjectsPlansKeep(t *testing.T) {
	t.Parallel()
	f := seedPlansOfTwoProjects(t)
	const filter = "planned_or_rated=true"
	for _, reader := range []struct {
		login          string
		projects, want []string
	}{
		{"alice", []string{"SEEN", "VAULT"}, []string{f.crossed, f.ratedNatively, f.ratedByPlace, f.plannedInVault, f.planned}},
		{"bob", []string{"SEEN"}, []string{f.crossed, f.planned}},
		{apitest.AccessRestricted, []string{"SEEN"}, []string{f.crossed, f.planned}},
	} {
		t.Run(reader.login, func(t *testing.T) {
			send := func(target string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, reader.login)
			}
			kept := slices.Sorted(maps.Keys(factsOfProjectPlans(t, f.handler, reader.login, "&"+filter, reader.projects...)))
			if want := slices.Sorted(slices.Values(reader.want)); !slices.Equal(kept, want) {
				t.Fatalf("the plans of %v with %s list %v, want %v", reader.projects, filter, kept, want)
			}
			ofSeen := slices.DeleteFunc(slices.Clone(reader.want), func(key string) bool { return !strings.HasPrefix(key, "SEEN-") })
			const every = "/api/v2/issues?status=done&sort=-closed_at&" + filter
			const one = "/api/v2/projects/SEEN/issues?status=done&sort=-closed_at&" + filter
			for target, want := range map[string][]string{
				every: reader.want, every + "&limit=1": reader.want, every + "&limit=1&continuation=true": reader.want,
				every + "&limit=1&include=plan_facts":                   reader.want,
				every + "&limit=1&include=plan_facts&continuation=true": reader.want,
				every + "&project=SEEN&limit=1":                         ofSeen,
				one + "&limit=1":                                        ofSeen,
				one + "&limit=1&continuation=true":                      ofSeen,
				one + "&limit=1&include=plan_facts":                     ofSeen,
				every + "&ref=" + f.planned:                             {f.planned},
				every + "&ref=" + f.idle:                                {},
				every + "&ref=" + f.idle + "&include=plan_facts":        {},
				every + "&key=" + f.idle + "&key=" + f.planned:          {f.planned},
				every + "&check_in=no-such-session":                     {},
			} {
				if got := apitest.FollowV2IssuePages(t, send, target, len(want)); !slices.Equal(got, want) {
					t.Errorf("GET %s lists %v to %s, want %v", target, got, reader.login, want)
				}
			}
			for target, want := range map[string]int{every + "&limit=0": len(reader.want), one + "&limit=0": len(ofSeen)} {
				if page := apitest.DecodeV2IssueListPage(t, send(target)); len(page.Items) != 0 || page.Total == nil || *page.Total != want {
					t.Errorf("GET %s answers %s %+v, want the total %d alone", target, reader.login, page, want)
				}
			}
			for _, form := range []string{"&limit=1", "&limit=1&continuation=true"} {
				var next string
				if page := apitest.DecodeV2IssueListPage(t, send(every+form)); page.Next != nil {
					next = *page.Next
				}
				if !strings.Contains(next, filter+"&") {
					t.Fatalf("GET %s names the next page %q, want one with %s", every+form, next, filter)
				}
				apitest.RequireRefused(t, send(strings.Replace(next, filter+"&", "", 1)), http.StatusBadRequest, apicode.PageTokenFilters.Name())
			}
		})
	}

	send := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
	}
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/SEEN/issues"} {
		whole, total := apitest.FetchAllV2IssuePages(t, send, path, 100)
		if got := apitest.FollowV2IssuePages(t, send, path+"?planned_or_rated=false", total); !slices.Equal(got, v2ItemKeys(whole)) {
			t.Errorf("GET %s?planned_or_rated=false lists %v, want %v, as without it", path, got, v2ItemKeys(whole))
		}
		for _, value := range []string{"yes", "1", "True"} {
			refusal := apitest.RequireRefused(t, send(path+"?planned_or_rated="+value), http.StatusBadRequest, apicode.InvalidQuery.Name(), "planned_or_rated")
			other := apitest.RequireRefused(t, send(path+"?open_asks="+value), http.StatusBadRequest, apicode.InvalidQuery.Name())
			if want := strings.ReplaceAll(other.Error, "open_asks", "planned_or_rated"); refusal.Error != want {
				t.Errorf("GET %s refuses planned_or_rated=%s with %q, want the words for open_asks, %q", path, value, refusal.Error, want)
			}
		}
	}
}

func seedPlansOf(t *testing.T, database *store.Store, keys []string) {
	t.Helper()
	apitest.SeedExec(t, database, "a plan for each of the issues", `
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'plan', 'plan-of-' || key, 'plan', 'project', 'live', jsonb_build_object('issue', key), now(), '{}', 0
		from unnest($1::text[]) as key`, keys)
	apitest.SeedExec(t, database, "the link of each plan to its issue", `
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'plan', 'plan-of-' || key, 'part_of', 'issue', key, now(), '{}', 0
		from unnest($1::text[]) as key`, keys)
}

func TestEachPageReadsPlanFactsWithAPlanForItsKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.CreateListedIssues(t, handler, "SEEN", 3)
	for index, key := range keys {
		apitest.CloseIssueAt(t, handler, database, key, apitest.At(index))
	}
	if err := storetest.RunScript(ctx, database.Pool, `do $$ begin
		execute format('alter database %I set plan_cache_mode = force_generic_plan', current_database());
	end $$`); err != nil {
		t.Fatalf("make generic plans the database's default: %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	const plain = "/api/v2/issues?project=SEEN&status=done&sort=-closed_at&limit=1"
	const byOffset = plain + "&include=plan_facts"
	later, _ := apitest.NextTargetOf(t, rig.serve(t, "alice", byOffset+"&continuation=true"))
	planModes := func(target string) (modes []string) {
		rig.trace.setHook(func(_ context.Context, connection *pgx.Conn, sql string, _ []any) {
			if !strings.Contains(sql, "records as (") {
				return
			}
			var mode string
			if err := connection.QueryRow(ctx, `select current_setting('plan_cache_mode')`).Scan(&mode); err != nil {
				t.Errorf("%s: read the plan mode of the facts statement: %v", target, err)
			}
			modes = append(modes, mode)
		})
		apitest.WantStatus(t, target, rig.serve(t, "alice", target), http.StatusOK)
		rig.trace.setHook(nil)
		return modes
	}
	for _, target := range []string{byOffset, byOffset + "&continuation=true", later, byOffset + "&key=" + keys[0]} {
		if modes := planModes(target); !slices.Equal(modes, []string{"force_custom_plan"}) {
			t.Errorf("%s reads the plan facts under plan_cache_mode %v, want once under force_custom_plan", target, modes)
		}
	}
	for _, target := range []string{plain, plain + "&continuation=true"} {
		if modes := planModes(target); len(modes) != 0 {
			t.Errorf("%s reads the plan facts %d times, want never without include=plan_facts", target, len(modes))
		}
	}
}
