//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func plantWord(t *testing.T, database *store.Store, person, word, project, ask, artifact string) {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, database, "a definition of "+word, `
		insert into definitions (id, person, ask_id, artifact_id, project, words)
		values ($1, $2, nullif($3, '')::uuid, nullif($4, '')::uuid, nullif($5, ''), array[$6::text])`,
		id, person, ask, artifact, project, word)
	if err := database.RecordDefineUse(t.Context(), database.Pool, store.DefineUse{
		DefinitionID: id, Person: person, Project: project, Words: []string{word},
	}); err != nil {
		t.Fatalf("record that %s asked about %s: %v", person, word, err)
	}
}

func seedArchitectureSource(t *testing.T, database *store.Store, project string) {
	t.Helper()
	apitest.SeedExec(t, database, project+"'s architecture source", `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, last_error)
		values ($1, 'acme/' || lower($1), 'main', 7, $2, $1 || ' has no such branch')`, project, hiddenAgent)
}

const hiddenAgent = `{"kind":"session","id":"` + apitest.SightHiddenSession + `","project":"` + apitest.SightHidden + `","origin":{"session_title":"At work in HIDDEN"}}`

func plantFinding(t *testing.T, database *store.Store, person, project, issue, words string) {
	t.Helper()
	apitest.SeedExec(t, database, "a finding of "+project+" under "+issue, `
		with named as (select gen_random_uuid()::text as lens),
		nodes as (
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select held.kind, held.id, held.supertag, 'project', 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0, $2
			from named, lateral (values ('lens', lens, 'lens'), ('block', 'lens/' || lens || '#f1', 'finding')) held (kind, id, supertag)
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select held.from_kind, held.from_id, held.kind, held.to_kind, held.to_id, now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0
		from named, lateral (values
			('lens', lens, 'has_kind', 'lens_kind', 'trade-off'),
			('lens', lens, 'part_of', 'issue', $3::text),
			('block', 'lens/' || lens || '#f1', 'part_of', 'lens', lens),
			('block', 'lens/' || lens || '#f1', 'text', 'value', $4::text),
			('block', 'lens/' || lens || '#f1', 'authored_by', 'person', $1::text)) held (from_kind, from_id, kind, to_kind, to_id)`,
		person, project, issue, words)
}

func plantQuestion(t *testing.T, database *store.Store, person, project, words string) {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, database, "a question of the command bar in "+project, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, $3, $4, jsonb_build_object($5::text, $6::text), now(), jsonb_build_object('kind', 'user', 'id', $7::text), 0, $8)`,
		graphstore.KindInteraction, id, graphstore.VisibilityProject, graphstore.StateLive, graphstore.AttributeWords, words, person, project)
	apitest.SeedExec(t, database, "the author of that question", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, now(), jsonb_build_object('kind', 'user', 'id', $5::text), 0)`,
		graphstore.KindInteraction, id, graphstore.TupleAuthoredBy, graphstore.KindPerson, person)
}

func TestTheseListsGiveAPrivateProjectToItsMembersAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := testserver.SightFixtureOn(t, rig, func(f *testserver.SightFixture) {
		for _, of := range []apitest.ProjectFixture{f.Seen, f.Hidden} {
			seedArchitectureSource(t, rig.Database, of.Key)
			testserver.SeededID(t, rig, "comment", "/api/v1/artifacts/"+of.Document+"/comments", map[string]any{"body": "A remark on " + of.Key + "'s document."})
			apitest.RequireTaken(t, "write "+of.Key+"'s constraint", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+of.Issue+"/constraints",
				map[string]any{"standard": of.Key + "'s rule", "reference": of.Key + "'s notes"}), http.StatusCreated)
			apitest.RequireTaken(t, "write "+of.Key+"'s second constraint", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+of.Issue+"/constraints",
				map[string]any{"standard": "An unplaced rule on " + of.Key, "reference": of.Key + "'s notes"}), http.StatusCreated)
			apitest.SeedExec(t, rig.Database, "take the project off its node", `update graph_nodes set project_key = null
				where kind = $1 and attributes->>'standard' = 'An unplaced rule on ' || $2`, graphstore.KindConstraint, of.Key)
			plantFinding(t, rig.Database, apitest.BrokerTestPerson, apitest.SightSeen, of.Issue, "A finding on "+of.Key)
			plantQuestion(t, rig.Database, apitest.BrokerTestPerson, of.Key, "What is "+of.Key+" for?")
			plantWord(t, rig.Database, apitest.SightControl, "word-in-"+of.Key, "", "", of.Document)
		}
		deleted := testserver.SeededID(t, rig, "comment", "/api/v1/issues/"+f.Seen.Issue+"/comments", map[string]any{"body": "A remark to delete."})
		apitest.SeedExec(t, rig.Database, "HIDDEN's agent deletes it", `update comments set body = '', deleted_at = now(), deleted_by = $2 where id = $1`, deleted, hiddenAgent)
		apitest.RequireTaken(t, "name HIDDEN's session in the new-issue settings", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
			"/api/v1/settings/new-issue", map[string]any{"label": "filed-by-hand", "session": apitest.SightHiddenSession}, apitest.BrokerTestPerson), http.StatusOK)
	})
	agents := map[string]testserver.TourCaller{
		apitest.SightControl:  testserver.NewReportReadWorker(t, rig, apitest.SightHidden, apitest.SightControl),
		apitest.SightOutsider: testserver.NewReportReadWorker(t, rig, apitest.SightSeen, apitest.SightOutsider),
	}
	written := func(of string) []string {
		return []string{"A remark on " + of + ".", "A remark on " + of + "'s document.", of + "'s rule", "An unplaced rule on " + of, "A finding on " + of, "What is " + of + " for?"}
	}
	words := "/words?reader=" + url.QueryEscape(apitest.SightControl)
	rows := []struct {
		target       string
		agent        bool
		seen, hidden []string
	}{
		{"/api/v1/settings/project-default-assignees", false, []string{apitest.SightSeen}, []string{apitest.SightHidden}},
		{"/api/v1/settings/architecture-sources", false, []string{"acme/seen", "/projects/SEEN/"}, []string{"acme/hidden", "/projects/HIDDEN/", "At work in HIDDEN"}},
		{"/api/v1/settings/new-issue", false, []string{"filed-by-hand"}, []string{apitest.SightHiddenSession}},
		{"/api/v2/settings/new-issue", false, []string{"filed-by-hand"}, []string{apitest.SightHiddenSession}},
		{"/api/v1/people/" + apitest.BrokerTestPerson + "/nodes", false, written(apitest.SightSeen), append(written(apitest.SightHidden), "At work in HIDDEN")},
		{"/api/v2/nodes?person=" + apitest.BrokerTestPerson, false, written(apitest.SightSeen), append(written(apitest.SightHidden), "At work in HIDDEN")},
		{"/api/v1" + words, true, []string{"word-in-SEEN"}, []string{"word-in-HIDDEN"}},
		{"/api/v2" + words, true, []string{"word-in-SEEN"}, []string{"word-in-HIDDEN"}},
		{"/api/v1/people", false, []string{apitest.SightControl}, nil},
		{"/api/v1/users", false, []string{apitest.SightControl}, nil},
		{"/api/v2/users", false, []string{apitest.SightControl}, nil},
	}
	require := func(when, login string, target string, agent bool, want, without []string) {
		t.Helper()
		var response *httptest.ResponseRecorder
		if agent {
			response = rig.Serve(agents[login].Broker.Presenting(t, http.MethodGet, target, agents[login].Token, nil))
		} else {
			response = apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
		}
		answer := fmt.Sprintf("%v\n%s", response.Header(), response.Body.String())
		if response.Code != http.StatusOK {
			t.Fatalf("%s, %s as %s: %d %s", when, target, login, response.Code, answer)
		}
		for _, text := range want {
			if !strings.Contains(answer, text) {
				t.Errorf("%s, %s as %s lacks %q: %s", when, target, login, text, answer)
			}
		}
		for _, text := range without {
			if strings.Contains(strings.ToUpper(answer), strings.ToUpper(text)) {
				t.Errorf("%s, %s as %s names %q: %s", when, target, login, text, answer)
			}
		}
	}
	for _, row := range rows {
		every := slices.Concat(row.seen, row.hidden)
		require("while HIDDEN is private", apitest.SightControl, row.target, row.agent, every, nil)
		require("while HIDDEN is private", apitest.SightOutsider, row.target, row.agent, row.seen, append([]string{apitest.SightHidden}, row.hidden...))
	}
	f.HiddenNoLonger(t)
	for _, row := range rows {
		require("while every project is public", apitest.SightOutsider, row.target, row.agent, slices.Concat(row.seen, row.hidden), nil)
	}
}

func TestASpecSourceHidesItsWriterFromACallerWhoDoesNotSeeThatAgentsProject(t *testing.T) {
	t.Parallel()
	options := testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake("acme/seen"))
	options.TestHooks = true
	rig := testserver.NewBrokerTokenRigOn(t, options)
	f := testserver.SightFixtureOn(t, rig, func(*testserver.SightFixture) {
		apitest.SeedExec(t, rig.Database, "SEEN's spec source, which HIDDEN's agent named", `
			insert into spec_sources (project_key, repo, branch, enabled, created_by) values ($1, 'acme/seen', 'main', true, $2)`,
			apitest.SightSeen, hiddenAgent)
	})
	require := func(when, login string, named bool) {
		t.Helper()
		for _, version := range []string{"/api/v1", "/api/v2"} {
			sources := version + "/projects/" + apitest.SightSeen + "/spec-sources"
			for _, send := range []struct {
				what, method, target string
				body                 any
			}{
				{"the list", http.MethodGet, sources, nil},
				{"a save that changes nothing", http.MethodPut, sources + "/acme/seen", map[string]string{"branch": "main"}},
				{"a save of another branch", http.MethodPut, sources + "/acme/seen", map[string]string{"branch": "release"}},
				{"a save of the first branch again", http.MethodPut, sources + "/acme/seen", map[string]string{"branch": "main"}},
			} {
				response := apitest.DispatchRequest(t, rig.Handler, send.method, send.target, send.body, login)
				answer := response.Body.String()
				if response.Code != http.StatusOK || !strings.Contains(answer, "acme/seen") {
					t.Fatalf("%s, %s at %s as %s: %d %s", when, send.what, version, login, response.Code, answer)
				}
				for _, text := range []string{apitest.SightHiddenSession, "At work in HIDDEN"} {
					if strings.Contains(answer, text) != named {
						t.Errorf("%s, %s at %s as %s names %q: %t, want %t: %s", when, send.what, version, login, text, !named, named, answer)
					}
				}
			}
		}
	}
	require("while HIDDEN is private", apitest.SightControl, true)
	require("while HIDDEN is private", apitest.SightOutsider, false)
	var written, real int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where payload->'source'->'created_by'->>'id' = $1)
		from events where type = 'settings.spec_source.updated'`, apitest.SightHiddenSession).Scan(&written, &real); err != nil {
		t.Fatal(err)
	}
	if written == 0 || real != written {
		t.Errorf("%d of the %d events of the source name the agent that named it, want each", real, written)
	}
	f.HiddenNoLonger(t)
	require("while every project is public", apitest.SightOutsider, true)
}

func TestAnAgentReadsNoWordThatWasAskedAboutInAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := testserver.SightFixtureOn(t, rig, func(f *testserver.SightFixture) {
		plantWord(t, rig.Database, apitest.SightControl, "seen-in-a-document", "", "", f.Seen.Document)
		plantWord(t, rig.Database, apitest.SightControl, "seen-in-a-question", apitest.SightSeen, f.Seen.Ask, "")
		plantWord(t, rig.Database, apitest.SightControl, "document-with-its-project", apitest.SightHidden, "", f.Hidden.Document)
		plantWord(t, rig.Database, apitest.SightControl, "document-without-its-project", "", "", f.Hidden.Document)
		plantWord(t, rig.Database, apitest.SightControl, "question-without-its-project", "", f.Hidden.Ask, "")
		if err := rig.Database.RecordDefineUse(t.Context(), rig.Database.Pool, store.DefineUse{
			DefinitionID: "gone", Person: apitest.SightControl, Words: []string{"without-a-definition"},
		}); err != nil {
			t.Fatal(err)
		}
	})
	seen := []string{"seen-in-a-document", "seen-in-a-question"}
	every := append([]string{"document-with-its-project", "document-without-its-project", "question-without-its-project", "without-a-definition"}, seen...)
	outside := testserver.NewReportReadWorker(t, rig, apitest.SightSeen, apitest.SightOutsider)
	require := func(when string, want []string) {
		t.Helper()
		for _, version := range []string{"/api/v1", "/api/v2"} {
			target := version + "/words?reader=" + url.QueryEscape(apitest.SightControl)
			for _, page := range []struct {
				query string
				want  []string
			}{{"", want}, {"&offset=50", nil}} {
				response := rig.Serve(outside.Broker.Presenting(t, http.MethodGet, target+page.query, outside.Token, nil))
				if response.Code != http.StatusOK {
					t.Fatalf("%s, %s%s: %d %s", when, target, page.query, response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[core.PageForTest[store.ReaderWord]](t, response)
				var words []string
				for _, item := range answer.Items {
					words = append(words, item.Word)
				}
				slices.Sort(words)
				if !slices.Equal(words, slices.Sorted(slices.Values(page.want))) || answer.Total != len(want) {
					t.Errorf("%s, %s%s answers %q of %d, want %q of %d", when, target, page.query, words, answer.Total, page.want, len(want))
				}
			}
		}
	}
	require("while HIDDEN is private", seen)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, version+"/words?reader="+url.QueryEscape(apitest.SightControl), nil, apitest.SightOutsider)
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "READER_WORDS_FORBIDDEN") || strings.Contains(refused.Body.String(), "in-a-document") {
			t.Errorf("%s asks for another person's words at %s: %d %s, want 403 READER_WORDS_FORBIDDEN", apitest.SightOutsider, version, refused.Code, refused.Body.String())
		}
	}
	f.HiddenNoLonger(t)
	require("while every project is public", every)
}

func TestTheseListsReadAsBeforeWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Tracer: trace}), nil)
	statements := func(target string) (judged, all int) {
		t.Helper()
		for range 2 {
			trace.Take()
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, apitest.SightOutsider)
			response := httptest.NewRecorder()
			f.Rig.Handler.ServeHTTP(response, request.WithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true)))
			if response.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", target, response.Code, response.Body.String())
			}
		}
		for _, sent := range trace.Take() {
			all++
			if strings.Contains(sent.Sql, "->'sees'") {
				judged++
			}
		}
		return judged, all
	}
	targets := []string{"/api/v1/settings/project-default-assignees", "/api/v1/settings/architecture-sources",
		"/api/v2/words?reader=" + url.QueryEscape(apitest.SightOutsider)}
	private := map[string]int{}
	for _, target := range targets {
		judged, all := statements(target)
		if judged != 1 {
			t.Errorf("%s judges %d statements while a project is private, want its list alone", target, judged)
		}
		private[target] = all
	}
	f.HiddenNoLonger(t)
	for _, target := range targets {
		if judged, all := statements(target); judged != 0 || all != private[target] {
			t.Errorf("%s sends %d statements and judges %d while every project is public, want %d and none", target, all, judged, private[target])
		}
	}
}
