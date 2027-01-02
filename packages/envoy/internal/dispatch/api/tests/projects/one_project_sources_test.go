//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sourceRig struct {
	handler  http.Handler
	database *store.Store
	github   *apitest.FakeGitHubApp
}

func newSourceRig(t *testing.T) sourceRig {
	t.Helper()
	github := apitest.SpecSourceFake("acme/app", "acme/lib")
	options := testserver.ArchitectureAppOptions(t, github)
	options.Register = apptest.RegisterModules
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	return sourceRig{handler, database, github}
}

func sourceBody(architecture, spec string) map[string]any {
	part := func(branch string) any {
		if branch == "" {
			return nil
		}
		return map[string]any{"branch": branch}
	}
	return map[string]any{"architecture": part(architecture), "spec": part(spec)}
}

func (rig sourceRig) put(t *testing.T, repo string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/projects/CORE/sources/"+repo, body, "alice")
}

func (rig sourceRig) remove(t *testing.T, repo string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodDelete, "/api/v2/projects/CORE/sources/"+repo, nil, "alice")
}

func sourceText(source projects.Source) string {
	architecture, spec := "none", "none"
	if source.Architecture != nil {
		architecture = source.Architecture.Branch
	}
	if source.Spec != nil {
		spec = source.Spec.Branch
	}
	return source.Repo + " architecture=" + architecture + " spec=" + spec
}

func (rig sourceRig) sources(t *testing.T) []string {
	t.Helper()
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/projects/CORE?include=sources", nil, "alice")
	apitest.RequireTaken(t, "the project's sources", answer, http.StatusOK)
	texts := []string{}
	for _, source := range *apitest.DecodeStrict[projects.Project](t, answer).Sources {
		texts = append(texts, sourceText(source))
	}
	return texts
}

func (rig sourceRig) events(t *testing.T) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select split_part(type, '.', 2) || ' ' || (payload->'source'->>'repo') || '@' || (payload->'source'->>'branch') ||
		       ' deleted=' || (payload->>'deleted') || ' by ' || (actor->>'id')
		from events where type in ('settings.architecture_source.updated', 'settings.spec_source.updated') order by id`)
	if err != nil {
		t.Fatalf("read the events of the sources: %v", err)
	}
	defer rows.Close()
	events := []string{}
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("read an event of a source: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of the sources: %v", err)
	}
	return events
}

// TestASourceHoldsBothPartsOfItsRepository sets a source from nothing to both parts, to one part, and to none. Each write
// asks GitHub for the branches that the source does not have yet and for no other, and appends one event for each part
// that it changes. A write that changes nothing asks GitHub nothing and appends nothing.
func TestASourceHoldsBothPartsOfItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSourceRig(t)
	for _, step := range []struct {
		name, repo, architecture, spec string
		asked, events                  []string
	}{
		{"both parts, each from a branch of its own", "acme/app", "main", "release", []string{"acme/app@main", "acme/app@release"},
			[]string{"architecture_source acme/app@main deleted=false by alice", "spec_source acme/app@release deleted=false by alice"}},
		{"the same again", "acme/app", "main", "release", nil, nil},
		{"the spec from another branch, with space around its name", "acme/app", "main", " main ", []string{"acme/app@main"},
			[]string{"spec_source acme/app@main deleted=false by alice"}},
		{"the architecture taken away", "acme/app", "", "main", nil, []string{"architecture_source acme/app@main deleted=true by alice"}},
		{"both from one new branch", "acme/app", "release", "release", []string{"acme/app@release"},
			[]string{"architecture_source acme/app@release deleted=false by alice", "spec_source acme/app@release deleted=false by alice"}},
		{"the spec taken away", "acme/app", "release", "", nil, []string{"spec_source acme/app@release deleted=true by alice"}},
		{"a second repository with a spec alone", "acme/lib", "", "main", []string{"acme/lib@main"},
			[]string{"spec_source acme/lib@main deleted=false by alice"}},
	} {
		before := len(rig.events(t))
		rig.github.HeadReads = nil
		answer := rig.put(t, step.repo, sourceBody(step.architecture, step.spec))
		apitest.RequireTaken(t, step.name, answer, http.StatusOK)
		set := apitest.DecodeBody[projects.Source](t, answer)
		want := sourceText(projects.Source{Repo: step.repo, Architecture: architectureOf(step.architecture), Spec: specOf(step.spec)})
		if got := sourceText(set); got != want {
			t.Errorf("%s: the answer is %q, want %q", step.name, got, want)
		}
		if held := rig.sources(t); !slices.Contains(held, want) {
			t.Errorf("%s: the project reads %q, want %q among them", step.name, held, want)
		}
		if !slices.Equal(rig.github.HeadReads, step.asked) {
			t.Errorf("%s: GitHub was asked for %q, want %q", step.name, rig.github.HeadReads, step.asked)
		}
		if events := rig.events(t)[before:]; !slices.Equal(events, step.events) {
			t.Errorf("%s: appended %q, want %q", step.name, events, step.events)
		}
	}
	if held, want := rig.sources(t), []string{"acme/app architecture=release spec=none", "acme/lib architecture=none spec=main"}; !slices.Equal(held, want) {
		t.Errorf("the project reads %q, want %q in the order of the names", held, want)
	}

	apitest.RequireTaken(t, "both parts of acme/app", rig.put(t, "acme/app", sourceBody("release", "main")), http.StatusOK)
	before := len(rig.events(t))
	apitest.RequireTaken(t, "the source taken away", rig.remove(t, "acme/app"), http.StatusNoContent)
	if events, want := rig.events(t)[before:], []string{
		"architecture_source acme/app@release deleted=true by alice", "spec_source acme/app@main deleted=true by alice",
	}; !slices.Equal(events, want) {
		t.Errorf("the source taken away appended %q, want %q", events, want)
	}
	apitest.RequireTaken(t, "a source with a spec alone taken away", rig.remove(t, "acme/lib"), http.StatusNoContent)
	if held := rig.sources(t); len(held) != 0 {
		t.Errorf("the project reads %q, want nothing", held)
	}
	apitest.RequireRefused(t, rig.remove(t, "acme/app"), http.StatusNotFound, apicode.SourceNotFound.Name())
}

func architectureOf(branch string) *projects.SourceArchitecture {
	if branch = strings.TrimSpace(branch); branch == "" {
		return nil
	}
	return &projects.SourceArchitecture{Branch: branch}
}

func specOf(branch string) *projects.SourceSpec {
	if branch = strings.TrimSpace(branch); branch == "" {
		return nil
	}
	return &projects.SourceSpec{Branch: branch}
}

// TestASourceSetAgainWritesAndImportsNothing reads each part's stored row with its xmin, which the database changes at
// every write of a row, also at one of the same values. read_owed_at is where an import of the architecture is queued.
// Each step clears it first, as the end of an import does, since an import that is still owed would hide a new one.
func TestASourceSetAgainWritesAndImportsNothing(t *testing.T) {
	t.Parallel()
	rig := newSourceRig(t)
	stored := func() (architecture, spec string, queued bool) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select a.xmin::text || ' ' || to_jsonb(a)::text, s.xmin::text || ' ' || to_jsonb(s)::text, a.read_owed_at is not null
			from architecture_sources a join spec_sources s using (project_key, repo)`).Scan(&architecture, &spec, &queued); err != nil {
			t.Fatalf("read the stored parts of the source: %v", err)
		}
		return architecture, spec, queued
	}
	apitest.RequireTaken(t, "the source", rig.put(t, "acme/app", sourceBody("main", "main")), http.StatusOK)
	if _, _, queued := stored(); !queued {
		t.Fatal("a new source queued no import of its architecture")
	}
	for _, step := range []struct {
		name, architecture, spec                 string
		architectureWritten, specWritten, queued bool
		events                                   []string
	}{
		{name: "both parts as they are", architecture: "main", spec: "main"},
		{name: "the spec alone from another branch", architecture: "main", spec: "release", specWritten: true,
			events: []string{"spec_source acme/app@release deleted=false by alice"}},
		{name: "the architecture alone from another branch", architecture: "release", spec: "release", architectureWritten: true, queued: true,
			events: []string{"architecture_source acme/app@release deleted=false by alice"}},
		{name: "both parts as they are after the changes", architecture: "release", spec: "release"},
	} {
		if _, err := rig.database.Pool.Exec(t.Context(), `update architecture_sources set read_owed_at = null`); err != nil {
			t.Fatalf("%s: end the import before it: %v", step.name, err)
		}
		architecture, spec, _ := stored()
		before := len(rig.events(t))
		apitest.RequireTaken(t, step.name, rig.put(t, "acme/app", sourceBody(step.architecture, step.spec)), http.StatusOK)
		architectureAfter, specAfter, queued := stored()
		if written := architectureAfter != architecture; written != step.architectureWritten {
			t.Errorf("%s: the architecture's row was written: %t, want %t; it was %s and is %s", step.name, written, step.architectureWritten, architecture, architectureAfter)
		}
		if written := specAfter != spec; written != step.specWritten {
			t.Errorf("%s: the spec's row was written: %t, want %t; it was %s and is %s", step.name, written, step.specWritten, spec, specAfter)
		}
		if queued != step.queued {
			t.Errorf("%s: an import was queued: %t, want %t", step.name, queued, step.queued)
		}
		if events := rig.events(t)[before:]; !slices.Equal(events, step.events) {
			t.Errorf("%s: appended %q, want %q", step.name, events, step.events)
		}
	}
}

func TestARefusedSourceWritesNeitherPart(t *testing.T) {
	t.Parallel()
	rig := newSourceRig(t)
	apitest.RequireTaken(t, "the source", rig.put(t, "acme/app", sourceBody("main", "main")), http.StatusOK)
	before := rig.events(t)
	for _, refused := range []struct {
		name, repo string
		body       any
		status     int
		code       apicode.Code
	}{
		{"GitHub answers for the first branch and not for the second", "acme/app", sourceBody("release", "no-such-branch"), http.StatusConflict, apicode.SourceAccess},
		{"GitHub answers for the second branch and not for the first", "acme/app", sourceBody("no-such-branch", "release"), http.StatusConflict, apicode.SourceAccess},
		{"a repository that the app cannot read", "acme/unknown", sourceBody("main", ""), http.StatusConflict, apicode.SourceAccess},
		{"neither part", "acme/app", sourceBody("", ""), http.StatusBadRequest, apicode.InvalidInput},
		{"a branch of spaces", "acme/app", sourceBody("main", "  "), http.StatusBadRequest, apicode.InvalidInput},
		{"a repository that is no name", "acme/bad%20repo", sourceBody("main", ""), http.StatusBadRequest, apicode.InvalidInput},
		{"a body without an architecture", "acme/app", map[string]any{"spec": map[string]any{"branch": "release"}}, http.StatusBadRequest, apicode.InvalidInput},
		{"a body without a spec", "acme/app", map[string]any{"architecture": map[string]any{"branch": "release"}}, http.StatusBadRequest, apicode.InvalidInput},
	} {
		t.Run(refused.name, func(t *testing.T) {
			apitest.RequireRefused(t, rig.put(t, refused.repo, refused.body), refused.status, refused.code.Name())
			if held, want := rig.sources(t), []string{"acme/app architecture=main spec=main"}; !slices.Equal(held, want) {
				t.Errorf("the project reads %q, want %q", held, want)
			}
			if events := rig.events(t); !slices.Equal(events, before) {
				t.Errorf("the events are %q, want %q", events, before)
			}
		})
	}
	for method, body := range map[string]any{http.MethodPut: sourceBody("main", ""), http.MethodDelete: nil} {
		answer := apitest.DispatchRequest(t, rig.handler, method, "/api/v2/projects/NOSUCH/sources/acme/app", body, "alice")
		apitest.RequireRefused(t, answer, http.StatusNotFound, apicode.ProjectNotFound.Name())
	}
}

// TestARepeatedWriteOfASourceRunsOnce sends a PUT and a DELETE again under their keys, each after another write has
// undone it: the repeat gets the first answer, and the other write stands.
func TestARepeatedWriteOfASourceRunsOnce(t *testing.T) {
	t.Parallel()
	rig := newSourceRig(t)
	send := func(method, key string, body any) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.handler, method, "/api/v2/projects/CORE/sources/acme/app", body, "alice", key)
	}
	set := send(http.MethodPut, "set-it", sourceBody("main", "release"))
	apitest.RequireTaken(t, "the source", set, http.StatusOK)
	apitest.RequireTaken(t, "the source taken away", send(http.MethodDelete, "remove-it", nil), http.StatusNoContent)
	before := rig.events(t)

	again := send(http.MethodPut, "set-it", sourceBody("main", "release"))
	if again.Code != set.Code || again.Body.String() != set.Body.String() {
		t.Errorf("the repeated PUT answered %d %s, want the first answer, %d %s", again.Code, again.Body, set.Code, set.Body)
	}
	if held := rig.sources(t); len(held) != 0 {
		t.Errorf("after the repeated PUT the project reads %q, want nothing", held)
	}

	apitest.RequireTaken(t, "the source set anew", send(http.MethodPut, "set-it-anew", sourceBody("main", "")), http.StatusOK)
	apitest.RequireTaken(t, "the repeated DELETE", send(http.MethodDelete, "remove-it", nil), http.StatusNoContent)
	if held, want := rig.sources(t), []string{"acme/app architecture=main spec=none"}; !slices.Equal(held, want) {
		t.Errorf("after the repeated DELETE the project reads %q, want %q", held, want)
	}
	if events, want := rig.events(t)[len(before):], []string{"architecture_source acme/app@main deleted=false by alice"}; !slices.Equal(events, want) {
		t.Errorf("the repeats and the new PUT appended %q, want %q", events, want)
	}
}

// TestTheRemovalOfASourceNamesItsWriter takes a source away by the body's actor, by the query's session and by a person,
// and refuses a bearer that names no session.
func TestTheRemovalOfASourceNamesItsWriter(t *testing.T) {
	t.Parallel()
	rig := newSourceRig(t)
	settings := testserver.PersonalTokenHolding(t, rig.database, model.ScopeSettings)
	const source = "/api/v2/projects/CORE/sources/acme/app"
	named := map[string]any{"actor": map[string]any{"kind": "session", "id": "ses-in-the-body"}}
	for _, removal := range []struct {
		name, query string
		body        any
		writer      string
	}{
		{"the body's actor", "", named, "ses-in-the-body"},
		{"the query's session", "?session=ses-in-the-query", map[string]any{}, "ses-in-the-query"},
		{"the body's actor before the query's session", "?session=ses-in-the-query", named, "ses-in-the-body"},
	} {
		t.Run(removal.name, func(t *testing.T) {
			apitest.RequireTaken(t, "the source", rig.put(t, "acme/app", sourceBody("main", "")), http.StatusOK)
			apitest.RequireTaken(t, "the removal", apitest.AgentRequest(t, rig.handler, http.MethodDelete, source+removal.query, removal.body, settings), http.StatusNoContent)
			events := rig.events(t)
			if last, want := events[len(events)-1], "architecture_source acme/app@main deleted=true by "+removal.writer; last != want {
				t.Errorf("the removal appended %q, want %q", last, want)
			}
		})
	}
	apitest.RequireTaken(t, "the source", rig.put(t, "acme/app", sourceBody("main", "")), http.StatusOK)
	apitest.RequireRefused(t, apitest.AgentRequest(t, rig.handler, http.MethodDelete, source, map[string]any{}, settings), http.StatusBadRequest, apicode.ActorKind.Name())
	if held := rig.sources(t); len(held) != 1 {
		t.Errorf("after the refused removal the project reads %q, want its source", held)
	}
}

// TestTheRemovalOfASourceRefusesASessionOfAnother has a project's controller, whose credential proves its session, name
// another one. The source stays, and the controller then removes it as itself.
func TestTheRemovalOfASourceRefusesASessionOfAnother(t *testing.T) {
	t.Parallel()
	options := testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake("acme/app"))
	options.Register = apptest.RegisterModules
	rig := testserver.NewControllerAPIRig(t, options)
	rig.SaySession("controller", apitest.BrokerTestProject, apitest.BrokerTestSession)
	rig.PublishRevision(t, apitest.BrokerTestProject, new(apitest.BrokerTestSession), 1)
	source := "/api/v2/projects/" + apitest.BrokerTestProject + "/sources/acme/app"
	apitest.RequireTaken(t, "the source", rig.AsPerson(t, http.MethodPut, source, sourceBody("main", "")), http.StatusOK)

	const another = "ses-of-another-agent"
	named := map[string]any{"actor": map[string]any{"kind": "session", "id": another}}
	apitest.RequireRefused(t, rig.Send(t, "controller", http.MethodDelete, source, named), http.StatusForbidden, apicode.ActorSessionMismatch.Name())
	apitest.RequireRefused(t, rig.Send(t, "controller", http.MethodDelete, source+"?session="+another, nil), http.StatusForbidden, apicode.ActorSessionMismatch.Name())
	apitest.RequireTaken(t, "the controller's own removal", rig.Send(t, "controller", http.MethodDelete, source, nil), http.StatusNoContent)
}
