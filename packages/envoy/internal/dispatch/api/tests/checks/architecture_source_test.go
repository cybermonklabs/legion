//go:build testhooks

package checks_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	shaRelease = "dddddddddddddddddddddddddddddddddddddddd"
	shaBroken  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaNul     = "0000000000000000000000000000000000000000"
	shaNulKey  = "0000000000000000000000000000000000000001"
)

func syncSources(t *testing.T, handler http.Handler, project string) []apitest.ArchitectureSourceResponse {
	t.Helper()
	synced := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/sync", nil, "alice")
	if synced.Code != http.StatusOK {
		t.Fatalf("sync %s sources: status=%d body=%s", project, synced.Code, synced.Body.String())
	}
	return apitest.DecodeStrict[[]apitest.ArchitectureSourceResponse](t, synced)
}

func sourceID(t *testing.T, database *store.Store, project, repo string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(),
		`select id from architecture_sources where project_key = $1 and repo = $2`, project, repo).Scan(&id); err != nil {
		t.Fatalf("read the id of %s source %s: %v", project, repo, err)
	}
	return id
}

func sourceEvents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(project_key, '') || ' ' || (payload->'source'->>'repo') || '@' || (payload->'source'->>'branch') ||
		       ' deleted=' || (payload->>'deleted') || ' by ' || (actor->>'id')
		from events where type = 'settings.architecture_source.updated' order by id
	`)
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	defer rows.Close()
	events := []string{}
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read events: %v", err)
	}
	return events
}

// A project lists its sources in the order it added them; saving a repository it already has
// changes that source's branch in place.
func TestArchitectureSourcesListAddAndChangeBranch(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	fake.Installations["legion/arch"] = "write"
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")

	if empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture-sources", nil, "alice"); empty.Code != http.StatusOK ||
		strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("list without a source: status=%d body=%s", empty.Code, empty.Body.String())
	}
	if absent := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/architecture-sources", nil, "alice"); absent.Code != http.StatusNotFound {
		t.Fatalf("list for a project that does not exist: status=%d body=%s", absent.Code, absent.Body.String())
	}

	saved := testserver.PutSource(t, handler, "CORE", "Legion/Arch.git", "main")
	if got, want := saved.String(), "CORE legion/arch@main enabled=true commit=- error=- components=0"; got != want {
		t.Fatalf("saved source = %s, want %s", got, want)
	}
	testserver.SyncSource(t, handler, "CORE", "legion/arch")
	if fake.TokenMints != 1 {
		t.Fatalf("Settings and Refresh minted %d tokens, want 1: Refresh reuses the token Settings minted", fake.TokenMints)
	}
	var installationID int64
	if err := database.Pool.QueryRow(context.Background(),
		"select installation_id from architecture_sources where project_key = 'CORE' and repo = 'legion/arch'").Scan(&installationID); err != nil || installationID != 77 {
		t.Fatalf("persisted installation id: got %d, err %v, want 77", installationID, err)
	}

	testserver.PutSource(t, handler, "CORE", "acme/infra", "main")
	apitest.CreateTestProject(t, handler, "APP")
	testserver.PutSource(t, handler, "APP", "acme/infra", "main")
	testserver.SyncSource(t, handler, "CORE", "acme/infra")
	testserver.SyncSource(t, handler, "APP", "acme/infra")

	if got, want := apitest.SourceStrings(apitest.ListSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CORE sources = %q, want %q", got, want)
	}
	settings := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/architecture-sources", nil, "alice")
	if settings.Code != http.StatusOK {
		t.Fatalf("list every source: status=%d body=%s", settings.Code, settings.Body.String())
	}
	if got, want := apitest.SourceStrings(apitest.DecodeStrict[[]apitest.ArchitectureSourceResponse](t, settings)), []string{
		"APP acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
		"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("every source = %q, want %q", got, want)
	}

	if got, want := apitest.SourceStrings(syncSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("synced CORE sources = %q, want %q", got, want)
	}

	before := sourceID(t, database, "CORE", "legion/arch")
	if got, want := testserver.PutSource(t, handler, "CORE", "legion/arch", "release").String(), "CORE legion/arch@release enabled=true commit=- error=- components=2"; got != want {
		t.Fatalf("re-saved source = %s, want %s", got, want)
	}
	testserver.SyncSource(t, handler, "CORE", "legion/arch")
	if after := sourceID(t, database, "CORE", "legion/arch"); after != before {
		t.Fatalf("re-save moved legion/arch from id %d to %d", before, after)
	}
	if got, want := apitest.SourceStrings(apitest.ListSources(t, handler, "CORE")), []string{
		"CORE legion/arch@release enabled=true commit=" + apitest.ShaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CORE sources after the re-save and Refresh = %q, want %q", got, want)
	}

	if got, want := sourceEvents(t, database), []string{
		"CORE legion/arch@main deleted=false by alice",
		"CORE acme/infra@main deleted=false by alice",
		"APP acme/infra@main deleted=false by alice",
		"CORE legion/arch@release deleted=false by alice",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

// Removing one source retires only the components it projected: another source's components and
// edges stay, and an issue attached to one of each keeps the removed one as unknown. The times
// recorded for the removed components (component_facts) go with them; the other source's stay.
func TestArchitectureSourceDeleteRemovesOnlyItsComponents(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.TwoSourceFake())
	apitest.CreateTestProject(t, handler, "CORE")
	for _, repo := range []string{"legion/arch", "acme/infra"} {
		saved := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", repo), map[string]string{"branch": "main"}, "alice")
		apitest.RequireTaken(t, "save CORE's source "+repo, saved, http.StatusOK)
		apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, saved)
		if source := apitest.DecodeBody[model.ArchitectureSource](t, saved); source.Repo != repo || source.Branch != "main" {
			t.Fatalf("the saved source reads %+v, want %s on main", source, repo)
		}
	}
	requireSourceEvent(t, database, "settings.architecture_source.updated-writer.json", listedSource(t, handler, "CORE", "architecture-sources", "acme/infra"), false)
	synced := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/architecture-sources/sync", nil, "alice")
	apitest.RequireTaken(t, "sync CORE's sources", synced, http.StatusOK)
	if sources := apitest.DecodeStrict[[]model.ArchitectureSource](t, synced); len(sources) != 2 {
		t.Fatalf("the sync answered the sources %+v, want CORE's two", sources)
	}
	issue := apitest.CreateComponentIssue(t, handler, "Both sources", nil, map[string]any{"mode": "explicit", "ids": []string{"api", "deploy"}})

	projection := func() string {
		t.Helper()
		var components string
		var depends, snapshots int
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce((select string_agg(s.repo || ' ' || c.id, ', ' order by s.id, c.id)
			                 from components c join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id
			                 where c.project_key = 'CORE'), ''),
			       (select count(*) from component_depends where project_key = 'CORE'),
			       (select count(*) from architecture_snapshots where project_key = 'CORE')
		`).Scan(&components, &depends, &snapshots); err != nil {
			t.Fatalf("read the projection: %v", err)
		}
		return fmt.Sprintf("%s; depends=%d snapshots=%d", components, depends, snapshots)
	}
	if got, want := projection(), "legion/arch api, legion/arch store, acme/infra deploy; depends=1 snapshots=2"; got != want {
		t.Fatalf("projection before the delete = %q, want %q", got, want)
	}
	facts := func() string {
		t.Helper()
		var recorded string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(id || ' made=' || (made_at is not null and changed_at = made_at and digest is not null), ', ' order by id), '')
			from component_facts where project_key = 'CORE'
		`).Scan(&recorded); err != nil {
			t.Fatalf("read the component facts: %v", err)
		}
		return recorded
	}
	if got, want := facts(), "api made=true, deploy made=true, store made=true"; got != want {
		t.Fatalf("component facts before the delete = %q, want %q", got, want)
	}

	removed := listedSource(t, handler, "CORE", "architecture-sources", "legion/arch")
	if deleted := apitest.DispatchRequest(t, handler, http.MethodDelete, apitest.SourcePath("CORE", "Legion/Arch"), nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete legion/arch: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	requireSourceEvent(t, database, "settings.architecture_source.updated-writer-delete.json", removed, true)
	if got, want := projection(), "acme/infra deploy; depends=0 snapshots=2"; got != want {
		t.Fatalf("projection after the delete = %q, want %q", got, want)
	}
	if got, want := facts(), "deploy made=true"; got != want {
		t.Fatalf("component facts after the delete = %q, want %q", got, want)
	}
	read := apitest.DecodeBody[issues.IssueDetailForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
	if !reflect.DeepEqual(read.Components.IDs, []string{"deploy"}) || !reflect.DeepEqual(read.Components.Unknown, []string{"api"}) {
		t.Fatalf("issue components after the delete = %+v, want deploy live and api retired", read.Components)
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture-sources", nil, "alice")
	apitest.RequireTaken(t, "list CORE's sources after the delete", listed, http.StatusOK)
	if left := apitest.DecodeStrict[[]model.ArchitectureSource](t, listed); len(left) != 1 || left[0].Project != "CORE" || left[0].Repo != "acme/infra" ||
		left[0].Branch != "main" || !left[0].Enabled || left[0].LastCommit == nil || *left[0].LastCommit != apitest.ShaInfra ||
		left[0].LastError != nil || left[0].Components != 1 {
		t.Fatalf("CORE sources after the delete = %s, want acme/infra@main alone, enabled, at commit %s with no error and one component",
			listed.Body.String(), apitest.ShaInfra)
	}

	for _, repo := range []string{"legion/arch", "other/repo"} {
		again := apitest.DispatchRequest(t, handler, http.MethodDelete, apitest.SourcePath("CORE", repo), nil, "alice")
		if again.Code != http.StatusNotFound || apitest.DecodeBody[core.ErrorBody](t, again).Code != "SOURCE_NOT_FOUND" {
			t.Fatalf("delete %s, not a source: status=%d body=%s", repo, again.Code, again.Body.String())
		}
	}
	if got, want := sourceEvents(t, database), []string{
		"CORE legion/arch@main deleted=false by alice",
		"CORE acme/infra@main deleted=false by alice",
		"CORE legion/arch@main deleted=true by alice",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

func TestAgentUsesEveryArchitectureSourceRoute(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.TwoSourceFake())
	apitest.CreateTestProject(t, handler, "CORE")
	session := func(id string) map[string]string { return map[string]string{"kind": "session", "id": id} }
	writer := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)

	shared := apitest.AgentRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]any{
		"branch": "main", "actor": session("agent-architecture-put"),
	}, "agent-token")
	if shared.Code != http.StatusForbidden || shared.Header().Get("WWW-Authenticate") != core.InsufficientScopeChallengeForTest(model.ScopeSettings) {
		t.Fatalf("the shared token's put: status=%d body=%s, want 403 naming settings", shared.Code, shared.Body.String())
	}
	unnamed := apitest.AgentRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]any{"branch": "main"}, writer)
	if unnamed.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, unnamed).Code != "ACTOR_KIND" {
		t.Fatalf("agent put without an actor: status=%d body=%s", unnamed.Code, unnamed.Body.String())
	}
	for _, repo := range []string{"legion/arch", "acme/infra"} {
		saved := apitest.AgentRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", repo), map[string]any{
			"branch": "main", "actor": session("agent-architecture-put"),
		}, writer)
		if saved.Code != http.StatusOK {
			t.Fatalf("agent put %s: status=%d body=%s", repo, saved.Code, saved.Body.String())
		}
	}
	var authors string
	if err := database.Pool.QueryRow(t.Context(), `
		select string_agg(repo || ' by ' || (created_by->>'id'), ', ' order by id) from architecture_sources where project_key = 'CORE'
	`).Scan(&authors); err != nil || authors != "legion/arch by agent-architecture-put, acme/infra by agent-architecture-put" {
		t.Fatalf("source authors = %q (err %v)", authors, err)
	}

	for _, target := range []string{"/api/v1/settings/architecture-sources", "/api/v1/projects/CORE/architecture-sources"} {
		listed := apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
		if listed.Code != http.StatusOK || len(apitest.DecodeStrict[[]apitest.ArchitectureSourceResponse](t, listed)) != 2 {
			t.Fatalf("agent GET %s: status=%d body=%s", target, listed.Code, listed.Body.String())
		}
	}
	one := apitest.AgentRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "agent-token")
	if one.Code != http.StatusOK {
		t.Fatalf("agent sync legion/arch: status=%d body=%s", one.Code, one.Body.String())
	}
	if got, want := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, one).String(), "CORE legion/arch@main enabled=true commit="+apitest.ShaArch+" error=- components=2"; got != want {
		t.Fatalf("agent synced legion/arch = %s, want %s", got, want)
	}
	every := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/architecture-sources/sync", nil, "agent-token")
	if every.Code != http.StatusOK {
		t.Fatalf("agent sync every source: status=%d body=%s", every.Code, every.Body.String())
	}
	if got, want := apitest.SourceStrings(apitest.DecodeStrict[[]apitest.ArchitectureSourceResponse](t, every)), []string{
		"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("agent synced sources = %q, want %q", got, want)
	}
	if tree := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture", nil, "agent-token"); tree.Code != http.StatusOK {
		t.Fatalf("agent tree: status=%d body=%s", tree.Code, tree.Body.String())
	}
	removed := apitest.AgentRequest(t, handler, http.MethodDelete, apitest.SourcePath("CORE", "acme/infra"), map[string]any{
		"actor": session("agent-architecture-delete"),
	}, writer)
	if removed.Code != http.StatusNoContent {
		t.Fatalf("agent delete acme/infra: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if got, want := sourceEvents(t, database), []string{
		"CORE legion/arch@main deleted=false by agent-architecture-put",
		"CORE acme/infra@main deleted=false by agent-architecture-put",
		"CORE acme/infra@main deleted=true by agent-architecture-delete",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

func TestArchitectureSourceAccessFailuresAnswer409(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{Installations: map[string]string{"legion/noread": "none"}}
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")

	notInstalled := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/missing"), map[string]string{"branch": "main"}, "alice")
	body := apitest.DecodeBody[apitest.RefusalAnswer](t, notInstalled)
	if notInstalled.Code != http.StatusConflict || body.Code != "SOURCE_ACCESS" || body.Error != "Dispatch cannot read branch main of legion/missing: the GitHub App is not installed" {
		t.Fatalf("uninstalled repository: status=%d body=%s", notInstalled.Code, notInstalled.Body.String())
	}

	noContents := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/noread"), map[string]string{"branch": "main"}, "alice")
	body = apitest.DecodeBody[apitest.RefusalAnswer](t, noContents)
	if noContents.Code != http.StatusConflict || body.Code != "SOURCE_ACCESS" || !strings.Contains(body.Error, "Contents: read") {
		t.Fatalf("contents none: status=%d body=%s", noContents.Code, noContents.Body.String())
	}

	if sources := apitest.ListSources(t, handler, "CORE"); len(sources) != 0 {
		t.Fatalf("refused saves wrote sources: %q", apitest.SourceStrings(sources))
	}
	if events := sourceEvents(t, database); len(events) != 0 {
		t.Fatalf("refused saves wrote events: %q", events)
	}
}

func TestArchitectureSourceWithoutAppKeyAnswers409(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "CORE")
	response := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	body := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusConflict || body.Code != "SOURCE_ACCESS" || !strings.Contains(body.Error, "private key") {
		t.Fatalf("no app key: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestArchitectureSourceInputValidation(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read", "mona-cat_octo/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"mona-cat_octo/arch": {Commit: apitest.ShaArch, Files: apitest.ArchFiles()}},
	}
	handler, _ := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")

	for name, input := range map[string]struct{ repo, branch string }{
		"extra segment":                {"legion/arch%2Fdeep", "main"},
		"whitespace":                   {"legion/ar%20ch", "main"},
		"missing branch":               {"legion/arch", "  "},
		"owner charset":                {"leg!on/arch", "main"},
		"owner dot":                    {"le.gion/arch", "main"},
		"owner slash":                  {"leg%2Fion/arch", "main"},
		"owner edge dash":              {"-legion/arch", "main"},
		"owner edge underscore":        {"_legion/arch", "main"},
		"owner past 39 characters":     {strings.Repeat("a", 40) + "/arch", "main"},
		"dot-dot after .git trim":      {"legion/...git", "main"},
		"dot after .git trim":          {"legion/..git", "main"},
		"empty after .git trim":        {"legion/.git", "main"},
		"empty after two .git trims":   {"acme/.git.git", "main"},
		"dot-dot after two .git trims": {"acme/...git.git", "main"},
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", input.repo), map[string]string{"branch": input.branch}, "alice")
			if response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "SOURCE_INPUT" {
				t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
			}
		})
	}
	for _, request := range []struct{ method, target string }{
		{http.MethodDelete, apitest.SourcePath("CORE", "leg!on/arch")},
		{http.MethodPost, apitest.SourceSyncPath("CORE", "leg!on/arch")},
	} {
		response := apitest.DispatchRequest(t, handler, request.method, request.target, nil, "alice")
		if response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "SOURCE_INPUT" {
			t.Fatalf("%s %s: status=%d body=%s", request.method, request.target, response.Code, response.Body.String())
		}
	}
	if fake.TokenMints != 0 {
		t.Fatalf("invalid input reached GitHub: %d mints", fake.TokenMints)
	}
	if owner, name, err := checkkit.ParseSourceRepoForTest("/arch"); err == nil {
		t.Fatalf("parseSourceRepo(/arch) = %q, %q; want an empty owner refused", owner, name)
	}
	if owner, name, err := checkkit.ParseSourceRepoForTest(" Legion/Arch.git\n"); err != nil || owner != "legion" || name != "arch" {
		t.Fatalf("parseSourceRepo(%q) = %q, %q, %v; want legion and arch", " Legion/Arch.git\n", owner, name, err)
	}

	if saved := testserver.PutSource(t, handler, "CORE", "Mona-Cat_Octo/arch", "main"); saved.Repo != "mona-cat_octo/arch" {
		t.Fatalf("saved a managed user's source as %q, want mona-cat_octo/arch", saved.Repo)
	}

	missingProject := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("NOPE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	if missingProject.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, missingProject).Code != "PROJECT_NOT_FOUND" {
		t.Fatalf("unknown project: status=%d body=%s", missingProject.Code, missingProject.Body.String())
	}
}

func TestArchitectureSourceRePutRevalidatesBeforeWriting(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "write"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	}
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	testserver.SyncSource(t, handler, "CORE", "legion/arch")
	before := apitest.ListSources(t, handler, "CORE")
	if got, want := apitest.SourceStrings(before), []string{
		"CORE legion/arch@main enabled=true commit=" + apitest.ShaOne + " error=- components=2",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after Refresh = %q, want %q", got, want)
	}

	fake.Installations = map[string]string{}
	rePut := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]string{"branch": "release"}, "alice")
	if rePut.Code != http.StatusConflict || apitest.DecodeBody[apitest.RefusalAnswer](t, rePut).Code != "SOURCE_ACCESS" {
		t.Fatalf("re-put after uninstall: status=%d body=%s", rePut.Code, rePut.Body.String())
	}
	if after := apitest.ListSources(t, handler, "CORE"); !reflect.DeepEqual(after, before) {
		t.Fatalf("sources after the refused re-put = %q, want them as before it, last_sync_at included, %q", apitest.SourceStrings(after), apitest.SourceStrings(before))
	}
	if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events after the refused re-put = %q, want only the save's, %q", got, want)
	}
}

// Re-pointing a source at a branch the repository does not have is refused the same way, and the
// stored source keeps its branch, its sync bookkeeping and its components.
func TestArchitectureSourceRePutRefusesAMissingBranch(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	}
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	synced := testserver.SyncSource(t, handler, "CORE", "legion/arch")
	want := "CORE legion/arch@main enabled=true commit=" + apitest.ShaOne + " error=- components=2"
	if got := synced.String(); got != want {
		t.Fatalf("synced source = %s, want %s", got, want)
	}

	fake.Repos["legion/arch"].BranchMissing = true
	refused := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]string{"branch": "gone"}, "alice")
	if refused.Code != http.StatusConflict {
		t.Fatalf("re-put on a missing branch: status=%d body=%s, want 409 SOURCE_ACCESS", refused.Code, refused.Body.String())
	}
	if body := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); body.Code != "SOURCE_ACCESS" || body.Error != "Dispatch cannot read branch gone of legion/arch: the branch does not exist" {
		t.Fatalf("re-put on a missing branch: body=%s, want SOURCE_ACCESS naming gone on legion/arch", refused.Body.String())
	}
	sources := apitest.ListSources(t, handler, "CORE")
	if got := apitest.SourceStrings(sources); !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("sources after the refused re-put = %q, want %q", got, []string{want})
	}
	if sources[0].LastSyncAt == nil || synced.LastSyncAt == nil || *sources[0].LastSyncAt != *synced.LastSyncAt {
		t.Fatalf("refused re-put moved last_sync_at from %v to %v", synced.LastSyncAt, sources[0].LastSyncAt)
	}
	if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

// A save takes only the name of a branch the repository has. A full commit SHA, a relative ref,
// HEAD or a `refs/` path each resolve to a commit on the sync's commits read, but none is a
// branch: each is refused before any write, 409 SOURCE_ACCESS naming the value and the
// repository, with no source row and no event; and re-pointing a saved source at one leaves the
// source on its branch.
func TestArchitectureSourcePutRefusesACommitThatIsNoBranch(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	}
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	commitish := []string{apitest.ShaOne, "main~1", "main^", "HEAD", "refs/heads/main"}

	refuse := func(t *testing.T, branch string) {
		t.Helper()
		refused := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]string{"branch": branch}, "alice")
		if refused.Code != http.StatusConflict {
			t.Fatalf("put on %q: status=%d body=%s, want 409 SOURCE_ACCESS", branch, refused.Code, refused.Body.String())
		}
		if body := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); body.Code != "SOURCE_ACCESS" || body.Error != "Dispatch cannot read branch "+branch+" of legion/arch: the branch does not exist" {
			t.Fatalf("put on %q: body=%s, want SOURCE_ACCESS naming %s on legion/arch", branch, refused.Body.String(), branch)
		}
	}
	for _, branch := range commitish {
		t.Run("save "+branch, func(t *testing.T) {
			refuse(t, branch)
			if sources := apitest.ListSources(t, handler, "CORE"); len(sources) != 0 {
				t.Fatalf("refused save of %q wrote sources: %q", branch, apitest.SourceStrings(sources))
			}
			if events := sourceEvents(t, database); len(events) != 0 {
				t.Fatalf("refused save of %q wrote events: %q", branch, events)
			}
		})
	}

	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	testserver.SyncSource(t, handler, "CORE", "legion/arch")
	saved := apitest.ListSources(t, handler, "CORE")
	if got, want := apitest.SourceStrings(saved), []string{
		"CORE legion/arch@main enabled=true commit=" + apitest.ShaOne + " error=- components=2",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after Refresh = %q, want %q", got, want)
	}
	for _, branch := range commitish {
		t.Run("re-save "+branch, func(t *testing.T) {
			refuse(t, branch)
			if got := apitest.ListSources(t, handler, "CORE"); !reflect.DeepEqual(got, saved) {
				t.Fatalf("sources after the refused re-save of %q = %q, want them as the save's import left them, last_sync_at included, %q",
					branch, apitest.SourceStrings(got), apitest.SourceStrings(saved))
			}
			if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("source events after the refused re-save of %q = %q, want %q", branch, got, want)
			}
		})
	}
}

// The server's importer records a refusal of the notes under the build the server serves, so a
// process of another build reads that tree again.
func TestTheSyncRouteRecordsARefusalOfTheNotesUnderTheServersBuild(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	options := testserver.ArchitectureAppOptions(t, fake)
	options.BuildCommit = shaRelease
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	arch := fake.Repos["legion/arch"]
	arch.Commit = shaBroken
	arch.Files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}

	synced := testserver.SyncSource(t, handler, "CORE", "legion/arch")
	if synced.LastError == nil || !strings.Contains(*synced.LastError, "duplicate component id") {
		t.Fatalf("the sync of notes that do not parse = %s; want the parse failure on the row", synced)
	}
	var build string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(failed_tree_build, '<null>') from architecture_sources
		where project_key = 'CORE' and repo = 'legion/arch' and failed_tree_at = last_sync_at`).Scan(&build); err != nil {
		t.Fatalf("read the recorded refusal: %v", err)
	}
	if build != shaRelease {
		t.Fatalf("the refusal is recorded under build %q; want the server's, %q", build, shaRelease)
	}
}

// A sync of one source imports that source alone, sent to /api/v1's one-source route (which
// `dispatch architecture-sync --repo` calls) or to POST /api/v2/projects/{key}/architecture-syncs
// with that repository alone in repos. A happy import answers the updated row. A rejected model, or
// a read that GitHub fails, still answers 200 with the reason on the row, because the HTTP call
// itself succeeded and the previous projection stays up. A missing branch is 409 on the /api/v1
// route alone: TestV2ArchitectureSyncAnswersAnAccessFailureOnTheSourcesRow holds /api/v2's answer.
func TestArchitectureSourceSyncRoute(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	arch := fake.Repos["legion/arch"]
	arch.Commit = apitest.ShaOne

	if missing := apitest.AgentRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "agent-token"); missing.Code != http.StatusNotFound ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, missing).Code != "SOURCE_NOT_FOUND" {
		t.Fatalf("sync without a source: status=%d body=%s", missing.Code, missing.Body.String())
	}
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	testserver.PutSource(t, handler, "CORE", "acme/infra", "main")
	if want := []string{"legion/arch@main", "acme/infra@main"}; !reflect.DeepEqual(fake.HeadReads, want) {
		t.Fatalf("branch reads of the saves = %q, want %q", fake.HeadReads, want)
	}
	infra := testserver.SyncSource(t, handler, "CORE", "acme/infra")
	if got, want := infra.String(), "CORE acme/infra@main enabled=true commit="+apitest.ShaInfra+" error=- components=1"; got != want {
		t.Fatalf("acme/infra after its Refresh = %s, want %s", got, want)
	}
	fake.HeadReads = nil
	if other := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "other/repo"), nil, "alice"); other.Code != http.StatusNotFound ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, other).Code != "SOURCE_NOT_FOUND" {
		t.Fatalf("sync of a repository that is not a source: status=%d body=%s", other.Code, other.Body.String())
	}

	synced := apitest.AgentRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "agent-token")
	if synced.Code != http.StatusOK {
		t.Fatalf("sync: status=%d body=%s", synced.Code, synced.Body.String())
	}
	if got := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, synced); got.String() != "CORE legion/arch@main enabled=true commit="+apitest.ShaOne+" error=- components=2" || got.LastSyncAt == nil {
		t.Fatalf("sync response: %s (last_sync_at %v)", got, got.LastSyncAt)
	}
	components := func() string {
		t.Helper()
		var ids string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(id, ',' order by id), '') from components where project_key = 'CORE'
		`).Scan(&ids); err != nil {
			t.Fatalf("read components: %v", err)
		}
		return ids
	}
	// acme/infra's Refresh imported its one component, deploy; the sync of legion/arch adds api and store.
	if got := components(); got != "api,deploy,store" {
		t.Fatalf("components = %q, want api,deploy,store", got)
	}

	arch.Commit = shaBroken
	arch.Files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	rejected := testserver.SyncSource(t, handler, "CORE", "legion/arch")
	if rejected.LastError == nil || !strings.Contains(*rejected.LastError, "duplicate component id") {
		t.Fatalf("rejected response last_error: %s", rejected)
	}
	if rejected.LastCommit == nil || *rejected.LastCommit != apitest.ShaOne || rejected.Components != 2 {
		t.Fatalf("rejected import moved the source: %s", rejected)
	}
	if got := components(); got != "api,deploy,store" {
		t.Fatalf("components after a rejected import = %q, want api,deploy,store", got)
	}

	arch.Commit = shaNul
	arch.Files = map[string]string{"api.md": "---\ntitle: \"HTTP\\0API\"\n---\nThe API.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"}
	escaped := testserver.SyncSource(t, handler, "CORE", "legion/arch")
	if escaped.LastError == nil || !strings.Contains(*escaped.LastError, "api.md: front matter title") || escaped.LastCommit == nil || *escaped.LastCommit != apitest.ShaOne {
		t.Fatalf("front matter NUL response: %s", escaped)
	}

	arch.Commit = shaNulKey
	arch.Files = map[string]string{"api.md": "---\n\"\\0\": value\n---\nThe API.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"}
	key := testserver.SyncSource(t, handler, "CORE", "legion/arch")
	if key.LastError == nil || !strings.Contains(*key.LastError, "api.md: front matter") || strings.IndexByte(*key.LastError, 0) >= 0 || key.LastCommit == nil || *key.LastCommit != apitest.ShaOne {
		t.Fatalf("front matter NUL key response: %s", key)
	}

	arch.TreeStatus = http.StatusInternalServerError
	syncUnderAKey := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice", "sync-while-github-fails")
	}
	unread := syncUnderAKey()
	if unread.Code != http.StatusOK {
		t.Fatalf("sync while GitHub fails: status=%d body=%s", unread.Code, unread.Body.String())
	}
	failed := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, unread)
	if failed.LastError == nil || !strings.Contains(*failed.LastError, "status 500") || failed.LastCommit == nil || *failed.LastCommit != apitest.ShaOne {
		t.Fatalf("sync while GitHub fails: %s; want GitHub's failure on the row", failed)
	}
	arch.TreeStatus = 0
	if again := syncUnderAKey(); again.Code != http.StatusOK || !apitest.Replayed(again) || apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, again).String() != failed.String() {
		t.Fatalf("the same sync sent again under its key: status=%d replayed=%t body=%s; want %s replayed", again.Code, apitest.Replayed(again), again.Body.String(), failed)
	}

	arch.BranchMissing = true
	blocked := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice")
	if blocked.Code != http.StatusConflict || apitest.DecodeBody[apitest.RefusalAnswer](t, blocked).Code != "SOURCE_ACCESS" {
		t.Fatalf("missing branch: status=%d body=%s", blocked.Code, blocked.Body.String())
	}

	for _, read := range fake.HeadReads {
		if read != "legion/arch@main" {
			t.Fatalf("the one-source sync read %s; head reads %q", read, fake.HeadReads)
		}
	}
	if got := apitest.ListSources(t, handler, "CORE")[1]; !reflect.DeepEqual(got, infra) {
		t.Fatalf("acme/infra after legion/arch's syncs = %s (last_sync_at %v), want it as its Refresh left it, %s (last_sync_at %v)",
			got, got.LastSyncAt, infra, infra.LastSyncAt)
	}
}

// TestASharedImportIsStoredAfterItsFirstCallerSignsOut holds the import before its head lookup:
// a caller that comes after that lookup makes an import of its own, which would hide a refusal
// of the shared one.
func TestASharedImportIsStoredAfterItsFirstCallerSignsOut(t *testing.T) {
	t.Parallel()
	app, fakeClock := apitest.TwoSourceFake(), clocktest.New(time.Now())
	var holding atomic.Bool
	asked, release := make(chan struct{}), make(chan struct{})
	app.RepositoryRead = func() {
		if !holding.CompareAndSwap(true, false) {
			return
		}
		close(asked)
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}
	options := testserver.ArchitectureAppOptions(t, app)
	options.Store, options.Clock = storetest.Open(t), fakeClock
	sessions := peoplestore.NewPgSessionStore(options.Store.Pool)
	options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}
	handler, database, _ := testserver.NewTestServer(t, options)
	signIn := apitest.SeedCheckCookie(t, database)
	asPerson := func(method, target string, body any) *http.Request {
		request := apitest.NewDispatchRequest(t, method, target, body, "")
		request.Header["Cookie"] = signIn["Cookie"]
		return request
	}
	if created := apitest.ServedBy(handler, asPerson(http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "CORE"})); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body)
	}
	if saved := apitest.ServedBy(handler, asPerson(http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]string{"branch": "main"})); saved.Code != http.StatusOK {
		t.Fatalf("save the source: status=%d body=%s", saved.Code, saved.Body)
	}

	holding.Store(true)
	target := apitest.SourceSyncPath("CORE", "legion/arch")
	keyed := asPerson(http.MethodPost, target, nil)
	keyed.Header.Set(contracts.IdempotencyKeyHeader, "shared-import")
	first := apitest.StartResultRequest(handler, keyed)
	testwait.Receive(t, "the first caller's import to read GitHub", asked)
	goroutines, second := make(chan uint64, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() {
		goroutines <- goroutinetest.ID()
		second <- apitest.AgentRequest(t, handler, http.MethodPost, target, nil, "agent-token")
	}()
	joining := testwait.Receive(t, "the second caller's goroutine to start", goroutines)
	apitest.AwaitParked(t, "the second caller's goroutine", joining, "select", "architecture.(*Importer).syncAfter", func() string {
		select {
		case answer := <-second:
			return fmt.Sprintf("the second caller was answered %d %s while GitHub held the import, want it waiting for the import", answer.Code, answer.Body)
		default:
			return ""
		}
	})

	if err := sessions.RevokeSessions(t.Context(), apitest.CheckPerson); err != nil {
		t.Fatalf("sign the first caller out: %v", err)
	}
	fakeClock.Advance(apitest.RevokedWithin)
	if next := apitest.ServedBy(handler, asPerson(http.MethodGet, "/api/v1/whoami", nil)); next.Code != http.StatusUnauthorized {
		t.Fatalf("the signed-out caller's next request: status=%d body=%s, want 401", next.Code, next.Body)
	}
	close(release)

	answer := testwait.Receive(t, "the second caller's answer", second)
	testwait.Receive(t, "the first caller's answer", first)
	if answer.Code != http.StatusOK {
		t.Errorf("the second caller, whose credential stands: status=%d body=%s, want 200", answer.Code, answer.Body)
	} else if got, want := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, answer).String(), "CORE legion/arch@main enabled=true commit="+apitest.ShaArch+" error=- components=2"; got != want {
		t.Errorf("the second caller was answered %s, want %s", got, want)
	}
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(last_commit, '') || ' ' ||
		       coalesce((select string_agg(id, ',' order by id) from components where project_key = 'CORE'), '')
		from architecture_sources where project_key = 'CORE'
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored import: %v", err)
	}
	if want := apitest.ShaArch + " api,store"; stored != want {
		t.Errorf("the stored commit and components = %q, want %q", stored, want)
	}
	if marked := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = 'shared-import' and committed_at is not null`); marked != 1 {
		t.Errorf("the shared import marked %d of its first caller's keys committed, want 1", marked)
	}
	if want := []string{"legion/arch@main", "legion/arch@main"}; !reflect.DeepEqual(app.HeadReads, want) {
		t.Errorf("head reads of the save and the one shared import = %q, want %q", app.HeadReads, want)
	}
}

// A body without repos imports every source of the project, so one that misspells it must import none.
func TestASyncWithAMisspelledMemberImportsNothing(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	testserver.PutSource(t, handler, "CORE", "acme/infra", "main")
	send := func(member string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/projects/CORE/architecture-syncs", map[string]any{member: []string{"acme/infra"}}, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, "the-import-of-one-source")
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	stored := func() (rows string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from events)::text || ' events and ' || string_agg(to_jsonb(s)::text, ' ' order by id) from architecture_sources s`).Scan(&rows); err != nil {
			t.Fatalf("read the stored sources: %v", err)
		}
		return rows
	}
	before, reads := stored(), len(fake.HeadReads)
	for _, misspelled := range []string{"repo", "Repos"} {
		answer := send(misspelled)
		var refusal struct{ Code, Error string }
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("an import with %s: %d %s: %v", misspelled, answer.Code, answer.Body, err)
		}
		if answer.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || !strings.Contains(refusal.Error, "body."+misspelled) {
			t.Errorf("an import with %s: %d %s, want 400 INVALID_INPUT that names it", misspelled, answer.Code, answer.Body)
		}
		if after := stored(); after != before || len(fake.HeadReads) != reads {
			t.Errorf("the refused import with %s read the heads %q and left %s, want no read and %s", misspelled, fake.HeadReads[reads:], after, before)
		}
	}
	if answer := send("repos"); answer.Code != http.StatusOK {
		t.Errorf("the same key with repos: %d %s, want 200", answer.Code, answer.Body)
	}
	if got, want := fake.HeadReads[reads:], []string{"acme/infra@main"}; !slices.Equal(got, want) {
		t.Errorf("the import that is spelled right read the heads %q, want %q", got, want)
	}
}

func TestASyncWhoseCommitFailsLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	const v2 = "/api/v2/projects/CORE/architecture-syncs"
	const archHead, infraHead = "abababababababababababababababababababab", "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	both := []string{"legion/arch", "acme/infra"}
	for _, route := range []struct {
		name, target string
		body         any
		imports      []string
	}{
		{"one source", apitest.SourceSyncPath("CORE", "acme/infra"), nil, []string{"acme/infra"}},
		{"every source", "/api/v1/projects/CORE/architecture-sources/sync", nil, both},
		{"every source for an older client", "/api/v1/projects/CORE/architecture-source/sync", nil, both},
		{"every source at v2", v2, map[string]any{}, both},
		{"named sources at v2", v2, map[string]any{"repos": both}, both},
	} {
		for _, commit := range []struct{ name, wrote string }{
			{"of the installation", `select installation_id = 77 from architecture_sources where repo = 'acme/infra'`},
			{"of the import", `select exists (select from components where id = 'deploy')`},
		} {
			t.Run(route.name+", the commit "+commit.name, func(t *testing.T) {
				t.Parallel()
				fake := apitest.TwoSourceFake()
				handler, database := testserver.NewArchitectureSourceServer(t, fake)
				apitest.CreateTestProject(t, handler, "CORE")
				testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
				testserver.PutSource(t, handler, "CORE", "acme/infra", "main")
				apitest.SeedExec(t, database, "installations that GitHub has replaced",
					`update architecture_sources set installation_id = 1`)
				fake.Repos["legion/arch"].Commit, fake.Repos["acme/infra"].Commit = archHead, infraHead
				var savesEvents int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&savesEvents); err != nil {
					t.Fatalf("read the last event of the saves: %v", err)
				}
				send := func(ctx context.Context) *httptest.ResponseRecorder {
					request := apitest.NewDispatchRequest(t, http.MethodPost, route.target, route.body, "alice").WithContext(ctx)
					request.Header.Set(contracts.IdempotencyKeyHeader, "sync-after-a-failed-commit")
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					return response
				}

				var failed atomic.Bool
				broken := send(store.WithBeforeRequestWriteCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
					var wrote bool
					if err := tx.QueryRow(ctx, commit.wrote).Scan(&wrote); err != nil {
						return err
					}
					if wrote {
						failed.Store(true)
						return fmt.Errorf("the test fails the commit %s", commit.name)
					}
					return nil
				}))
				if !failed.Load() {
					t.Fatalf("no commit %s was failed: %d %s", commit.name, broken.Code, broken.Body)
				}
				if broken.Code != http.StatusInternalServerError {
					t.Errorf("the sync whose commit failed: %d %s, want 500", broken.Code, broken.Body)
				}
				for _, source := range apitest.ListSources(t, handler, "CORE") {
					if source.LastError != nil {
						t.Errorf("the failed commit is recorded as the result of a sync: %s", source)
					}
				}
				again := send(t.Context())
				if again.Code != http.StatusOK || apitest.Replayed(again) {
					t.Fatalf("the same sync sent again under its key: %d %s (replayed=%t), want 200 run", again.Code, again.Body, apitest.Replayed(again))
				}
				want := []string{
					"CORE legion/arch@main enabled=true commit=- error=- components=0",
					"CORE acme/infra@main enabled=true commit=" + infraHead + " error=- components=1",
				}
				if len(route.imports) == 2 {
					want[0] = "CORE legion/arch@main enabled=true commit=" + archHead + " error=- components=2"
				}
				if got := apitest.SourceStrings(apitest.ListSources(t, handler, "CORE")); !reflect.DeepEqual(got, want) {
					t.Errorf("both tries left the sources %q, want %q", got, want)
				}
				rows, err := database.Pool.Query(t.Context(), `
					select type || ' ' || (payload->>'repo') from events where type like 'architecture.%' and id > $1 order by id`, savesEvents)
				if err != nil {
					t.Fatalf("read the events of the imports: %v", err)
				}
				events, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the events of the imports: %v", err)
				}
				synced := make([]string, len(route.imports))
				for index, repo := range route.imports {
					synced[index] = "architecture.synced " + repo
				}
				if !reflect.DeepEqual(events, synced) {
					t.Errorf("both tries left the events %q, want %q", events, synced)
				}
			})
		}
	}
}

// The every-source Refresh imports each source whatever another's import did, and answers every
// row with its own outcome: one source's model error or access failure is on that row, and the
// other source still imports.
func TestArchitectureSourcesSyncEverySource(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	for _, target := range []string{"/api/v1/projects/CORE/architecture-sources/sync", "/api/v1/projects/NOPE/architecture-sources/sync"} {
		missing := apitest.DispatchRequest(t, handler, http.MethodPost, target, nil, "alice")
		if missing.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, missing).Code != "SOURCE_NOT_FOUND" {
			t.Fatalf("POST %s without a source: status=%d body=%s", target, missing.Code, missing.Body.String())
		}
	}

	healthy := map[string]string{
		"legion/arch": "CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=- components=2",
		"acme/infra":  "CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=- components=1",
	}
	for _, tc := range []struct {
		name    string
		failing string
		access  bool
		want    string
	}{
		{"model error on the second source", "acme/infra", false,
			`CORE acme/infra@main enabled=true commit=` + apitest.ShaInfra + ` error=broken.md: unknown parent "nowhere" components=1`},
		{"model error on the first source", "legion/arch", false,
			`CORE legion/arch@main enabled=true commit=` + apitest.ShaArch + ` error=broken.md: unknown parent "nowhere" components=2`},
		{"access failure on the second source", "acme/infra", true,
			"CORE acme/infra@main enabled=true commit=" + apitest.ShaInfra + " error=the branch does not exist: main on acme/infra components=1"},
		{"access failure on the first source", "legion/arch", true,
			"CORE legion/arch@main enabled=true commit=" + apitest.ShaArch + " error=the branch does not exist: main on legion/arch components=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := apitest.TwoSourceFake()
			handler, _ := testserver.NewArchitectureSourceServer(t, fake)
			apitest.CreateTestProject(t, handler, "CORE")
			testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
			testserver.PutSource(t, handler, "CORE", "acme/infra", "main")
			if got, want := apitest.SourceStrings(syncSources(t, handler, "CORE")), []string{healthy["legion/arch"], healthy["acme/infra"]}; !reflect.DeepEqual(got, want) {
				t.Fatalf("first sync = %q, want %q", got, want)
			}

			failing := fake.Repos[tc.failing]
			if tc.access {
				failing.BranchMissing = true
			} else {
				failing.Commit = shaBroken
				failing.Files = map[string]string{"broken.md": "---\ntitle: Broken\nparent: nowhere\n---\nBroken.\n"}
			}
			fake.HeadReads = nil
			synced := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/architecture-sources/sync", nil, "alice")
			if synced.Code != http.StatusOK {
				t.Fatalf("sync every source: status=%d body=%s", synced.Code, synced.Body.String())
			}
			if want := []string{"legion/arch@main", "acme/infra@main"}; !reflect.DeepEqual(fake.HeadReads, want) {
				t.Fatalf("head reads = %q, want both sources attempted: %q", fake.HeadReads, want)
			}
			want := []string{healthy["legion/arch"], healthy["acme/infra"]}
			if tc.failing == "legion/arch" {
				want[0] = tc.want
			} else {
				want[1] = tc.want
			}
			rows := apitest.DecodeStrict[[]apitest.ArchitectureSourceResponse](t, synced)
			if got := apitest.SourceStrings(rows); !reflect.DeepEqual(got, want) {
				t.Fatalf("sync every source = %q, want %q", got, want)
			}
			for _, row := range rows {
				if row.LastSyncAt == nil || row.CreatedAt == "" || !strings.Contains(string(row.CreatedBy), `"alice"`) {
					t.Fatalf("row %s: last_sync_at %v created_at %q created_by %s", row, row.LastSyncAt, row.CreatedAt, row.CreatedBy)
				}
			}
			if got := apitest.SourceStrings(apitest.ListSources(t, handler, "CORE")); !reflect.DeepEqual(got, want) {
				t.Fatalf("listed after the sync = %q, want %q", got, want)
			}
		})
	}
}

// Re-pointing a source at another branch whose architecture files are
// byte-identical must still re-project: the PUT resets the subtree memory so
// the next sync records a snapshot for the new branch's commit rather than
// taking the unchanged-tree short-circuit against the old branch's import.
func TestArchitectureSourceRePutReprojectsAnIdenticalTree(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	}
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	testserver.SyncSource(t, handler, "CORE", "legion/arch")

	fake.Repos["legion/arch"].Commit = shaRelease
	testserver.PutSource(t, handler, "CORE", "legion/arch", "release")
	testserver.SyncSource(t, handler, "CORE", "legion/arch")

	var snapshots int
	var snapshotCommit string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), (select commit from architecture_snapshots where project_key = 'CORE' order by id desc limit 1)
		from architecture_snapshots where project_key = 'CORE'
	`).Scan(&snapshots, &snapshotCommit); err != nil {
		t.Fatalf("snapshots: %v", err)
	}
	if snapshots != 2 || snapshotCommit != shaRelease {
		t.Fatalf("snapshots = %d newest %q, want 2 with %s (the re-pointed source must re-project)", snapshots, snapshotCommit, shaRelease)
	}
	var owned string
	if err := database.Pool.QueryRow(context.Background(), `
		select string_agg(distinct s.commit, ',') from components c
		join architecture_snapshots s on s.id = c.snapshot_id where c.project_key = 'CORE'
	`).Scan(&owned); err != nil || owned != shaRelease {
		t.Fatalf("components owned by snapshot %q err %v, want %s", owned, err, shaRelease)
	}
}

//nolint:paralleltest // testing.AllocsPerRun changes GOMAXPROCS.
func TestAwaitingAnIdleArchitectureImporterDoesNotStartAWait(t *testing.T) {
	for _, tc := range []struct {
		name     string
		importer *architecture.Importer
	}{
		{"no importer", nil},
		{"idle importer", new(architecture.Importer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := testserver.DirectServer(core.Deps{ArchitectureDeps: core.ArchitectureDeps{Architecture: tc.importer}})
			if allocations := testing.AllocsPerRun(100, func() { testserver.AwaitArchitectureImports(t, srv) }); allocations != 0 {
				t.Errorf("waiting with no import running allocated %.0f times per call, want zero", allocations)
			}
		})
	}
}

func TestAwaitingBackgroundWritesWaitsForTheScheduledImport(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	reached, held := make(chan struct{}), make(chan struct{})
	var reach, release sync.Once
	answers := fake.Handler(t)
	options := testserver.ArchitectureAppOptions(t, fake)
	options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/git/trees/") {
			reach.Do(func() { close(reached) })
			<-held
		}
		answers.ServeHTTP(w, r)
	}})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	t.Cleanup(func() { release.Do(func() { close(held) }) })
	apitest.CreateTestProject(t, handler, "CORE")
	imports := func() int64 {
		return apitest.CountRows(t, database, `select count(*) from events where project_key = 'CORE' and type like 'architecture.%'`)
	}

	saved := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourceV1Path("CORE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("put CORE source legion/arch: status=%d body=%s", saved.Code, saved.Body.String())
	}
	endTheSaveHold(t, database)
	startArchitectureSchedule(t, served)
	testwait.Receive(t, "the scheduled import to read the source's tree", reached)
	awaited := make(chan struct{})
	go func() {
		defer close(awaited)
		testserver.AwaitBackgroundWrites(t, served)
	}()
	testwait.Quiet(t, "testserver.AwaitBackgroundWrites's return while the scheduled import is held", awaited, time.Second,
		"testserver.AwaitBackgroundWrites cannot signal that it is still waiting for the held import")
	if got := imports(); got != 0 {
		t.Fatalf("the import held in its tree read appended %d architecture events, want none yet", got)
	}
	release.Do(func() { close(held) })
	testwait.Receive(t, "testserver.AwaitBackgroundWrites's return once the import is released", awaited)
	sources := apitest.ListSources(t, handler, "CORE")
	if len(sources) != 1 || sources[0].LastSyncAt == nil || sources[0].LastCommit == nil || *sources[0].LastCommit != apitest.ShaArch {
		t.Fatalf("after testserver.AwaitBackgroundWrites the sources are %v, want legion/arch read at %s", apitest.SourceStrings(sources), apitest.ShaArch)
	}
	if got := imports(); got != 1 {
		t.Fatalf("after testserver.AwaitBackgroundWrites the import appended %d architecture events, want 1", got)
	}
}

// treeHold holds each read of one commit's trees until it is let go, or until its request ends.
type treeHold struct {
	reached chan struct{}
	release chan struct{}
	reach   sync.Once
	let     sync.Once
	waiting atomic.Int32
}

func newTreeHold() *treeHold {
	return &treeHold{reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *treeHold) letGo() { h.let.Do(func() { close(h.release) }) }

// movingArchitectureHead answers legion/arch's head lookups with head, and the trees and blobs of
// each commit from files. It holds each tree read of a commit the test holds (hold) until that
// hold is let go, answers each blob read with blobStatus while it is set, and sends every other
// request to next. reads holds in order the paths of the head lookups, trees and blobs it got.
type movingArchitectureHead struct {
	next  http.Handler
	files map[string]map[string]string

	mu             sync.Mutex
	head           string
	heads          int
	holds          map[string]*treeHold
	blobStatus     int
	metadataStatus int
	reads          []string
}

// hold holds the tree reads of commit from now on, until the hold it answers is let go; the test's
// end lets it go.
func (m *movingArchitectureHead) hold(t *testing.T, commit string) *treeHold {
	t.Helper()
	held := newTreeHold()
	t.Cleanup(held.letGo)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holds[commit] = held
	return held
}

func (m *movingArchitectureHead) moveHead(commit string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.head = commit
}

// headLookups counts the importer's lookups of the head (GET .../commits/main); a save's check of
// the branch reads git/ref/heads and is not counted.
func (m *movingArchitectureHead) headLookups() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.heads
}

// failBlobs answers each blob read with status from now on, or, with status 0, the blob again.
func (m *movingArchitectureHead) failBlobs(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.blobStatus = status
}

func (m *movingArchitectureHead) failMetadata(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.metadataStatus = status
}

// readsFrom answers the paths of the head lookups, trees and blobs asked for after the first from.
func (m *movingArchitectureHead) readsFrom(from int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.reads[from:])
}

func (m *movingArchitectureHead) readCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.reads)
}

func (m *movingArchitectureHead) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/legion/arch", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		status := m.metadataStatus
		m.mu.Unlock()
		if status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		m.next.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /repos/legion/arch/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		head := m.head
		m.mu.Unlock()
		fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, head)
	})
	mux.HandleFunc("GET /repos/legion/arch/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.heads++
		m.reads = append(m.reads, r.URL.Path)
		head := m.head
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/vnd.github.sha")
		fmt.Fprint(w, head)
	})
	mux.HandleFunc("GET /repos/legion/arch/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		m.mu.Lock()
		held := m.holds[commit]
		m.reads = append(m.reads, r.URL.Path)
		m.mu.Unlock()
		if held != nil {
			held.waiting.Add(1)
			held.reach.Do(func() { close(held.reached) })
			select {
			case <-held.release:
			case <-r.Context().Done():
				return
			}
		}
		files := m.files[commit]
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		digest := sha256.New()
		for _, name := range names {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, files[name])
		}
		subSHA := "tree-" + hex.EncodeToString(digest.Sum(nil))[:12]
		var tree map[string]any
		if dir == ".dispatch" {
			tree = map[string]any{"sha": "dispatch-" + subSHA, "truncated": false, "tree": []map[string]any{
				{"path": "architecture", "mode": "040000", "type": "tree", "sha": subSHA},
			}}
		} else {
			entries := []map[string]any{}
			for _, name := range names {
				entries = append(entries, map[string]any{
					"path": name, "mode": "100644", "type": "blob", "sha": commit + "." + name, "size": len(files[name]),
				})
			}
			tree = map[string]any{"sha": subSHA, "truncated": false, "tree": entries}
		}
		if err := json.NewEncoder(w).Encode(tree); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /repos/legion/arch/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.reads = append(m.reads, r.URL.Path)
		status := m.blobStatus
		m.mu.Unlock()
		if status != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		commit, name, _ := strings.Cut(r.PathValue("sha"), ".")
		content, ok := m.files[commit][name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.Handle("/", m.next)
	mux.ServeHTTP(w, r)
}

// movingArchitectureRig is a server whose GitHub serves legion/arch's head at apitest.ShaOne, then apitest.ShaTwo
// once the test moves it. heldOne holds each tree read of apitest.ShaOne until the test lets it go; the holds
// are let go before the GitHub server closes.
type movingArchitectureRig struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	moving   *movingArchitectureHead
	heldOne  *treeHold
	options  testserver.TestServerOptions
}

// newMovingArchitectureServer serves CORE with the rig's GitHub.
func newMovingArchitectureServer(t *testing.T) movingArchitectureRig {
	t.Helper()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	}
	rig := movingArchitectureRig{moving: &movingArchitectureHead{
		next: fake.Handler(t), head: apitest.ShaOne, holds: map[string]*treeHold{},
		files: map[string]map[string]string{apitest.ShaOne: apitest.ArchFiles(), apitest.ShaTwo: apitest.InfraFiles()},
	}}
	rig.options = testserver.ArchitectureAppOptions(t, fake)
	rig.options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: rig.moving.ServeHTTP})
	rig.heldOne = rig.moving.hold(t, apitest.ShaOne)
	rig.handler, rig.database, _, rig.served = testserver.NewRegisteredTestServer(t, rig.options)
	apitest.CreateTestProject(t, rig.handler, "CORE")
	return rig
}

// anotherProcess starts a second server on the rig's database and GitHub, as a second process of
// one deployment: its importer shares no flight with the first server's.
func (rig movingArchitectureRig) anotherProcess(t *testing.T) http.Handler {
	t.Helper()
	options := rig.options
	options.Store = rig.database
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	return handler
}

func startArchitectureSchedule(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		architecture.Run(ctx, api.ServerDepsForTest(served).Architecture)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func saveArchSource(t *testing.T, handler http.Handler, what string) {
	t.Helper()
	saveArchSourceOn(t, handler, "main", what)
}

func saveArchSourceOn(t *testing.T, handler http.Handler, branch, what string) {
	t.Helper()
	saved := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourceV1Path("CORE", "legion/arch"), map[string]string{"branch": branch}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("%s of CORE's legion/arch: status=%d body=%s", what, saved.Code, saved.Body.String())
	}
}

func syncedCommits(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload->>'commit' from events where project_key = 'CORE' and type = 'architecture.synced' order by id
	`)
	if err != nil {
		t.Fatalf("read the architecture.synced events: %v", err)
	}
	defer rows.Close()
	var commits []string
	for rows.Next() {
		var commit string
		if err := rows.Scan(&commit); err != nil {
			t.Fatalf("scan an architecture.synced event: %v", err)
		}
		commits = append(commits, commit)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the architecture.synced events: %v", err)
	}
	return commits
}

func requireArchSourceSettledAt(t *testing.T, handler http.Handler, database *store.Store, commit string) {
	t.Helper()
	requireArchNotesAt(t, handler, commit)
	if owed := apitest.CountRows(t, database, `select count(*) from architecture_sources where read_owed_at is not null`); owed != 0 {
		t.Fatalf("%d sources are still owed a read; want none", owed)
	}
}

func requireArchNotesAt(t *testing.T, handler http.Handler, commit string) {
	t.Helper()
	sources := apitest.ListSources(t, handler, "CORE")
	if len(sources) != 1 || sources[0].LastCommit == nil || *sources[0].LastCommit != commit || sources[0].LastError != nil {
		t.Fatalf("the sources are %v; want legion/arch at %s with no error", apitest.SourceStrings(sources), commit)
	}
}

// A save in Settings is imported 5 minutes after the first save no read has served yet, as the
// release before imports a saved source at its next pass, at most 5 minutes after its last one: a
// new source, and a source GitHub last answered more than 5 minutes before, are read 5 minutes after
// their save and not sooner, and a second save a minute after the first shares the first's read.
func TestASettingsSaveIsImportedWithinFiveMinutes(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	rig.heldOne.letGo()
	saved := func(what string) int {
		t.Helper()
		saveArchSource(t, rig.handler, what)
		testserver.AwaitBackgroundWrites(t, rig.served)
		return rig.moving.headLookups()
	}
	requireHeld := func(what, from, to string) {
		t.Helper()
		if held := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources
			where read_owed_at is not null and read_retry_at between now() + $1::interval and now() + $2::interval`, from, to); held != 1 {
			t.Fatalf("after %s, %d sources are owed a read held until between %s and %s from now; want legion/arch", what, held, from, to)
		}
	}

	if got := saved("the save of a new source"); got != 0 {
		t.Fatalf("the save of a new source made %d head lookups before 5 minutes passed; want none", got)
	}
	requireHeld("the save of a new source", "4 minutes 50 seconds", "5 minutes")
	reachTheSaveHold(t, rig)
	if got := rig.moving.headLookups(); got != 1 {
		t.Fatalf("the save of a new source made %d head lookups once 5 minutes passed; want 1, its import", got)
	}
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaOne)

	rig.moving.moveHead(apitest.ShaTwo)
	if _, err := rig.database.Pool.Exec(t.Context(), `update architecture_sources set answered_at = answered_at - interval '6 minutes'`); err != nil {
		t.Fatalf("move the source's last answer 6 minutes back: %v", err)
	}
	if got := saved("the save of a source answered 6 minutes ago"); got != 1 {
		t.Fatalf("the save of a source answered 6 minutes ago made %d head lookups in all before 5 minutes passed; want 1, the import", got)
	}
	requireHeld("the save of a source answered 6 minutes ago", "4 minutes 50 seconds", "5 minutes")
	reachTheSaveHold(t, rig)
	if got := rig.moving.headLookups(); got != 2 {
		t.Fatalf("the save of a source answered 6 minutes ago made %d head lookups in all once 5 minutes passed; want 2", got)
	}
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaTwo)

	rig.moving.moveHead(apitest.ShaOne)
	saved("a save")
	if _, err := rig.database.Pool.Exec(t.Context(), `update architecture_sources set read_retry_at = read_retry_at - interval '1 minute'`); err != nil {
		t.Fatalf("move the time the save holds the read until a minute back, as a minute passing does: %v", err)
	}
	if got := saved("a second save a minute later"); got != 2 {
		t.Fatalf("two saves a minute apart made %d head lookups in all before 5 minutes after the first; want 2, no new read", got)
	}
	requireHeld("a second save a minute later", "3 minutes 50 seconds", "4 minutes")
	reachTheSaveHold(t, rig)
	if got := rig.moving.headLookups(); got != 3 {
		t.Fatalf("two saves a minute apart made %d head lookups in all once 5 minutes after the first passed; want 3, one read for both", got)
	}
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaOne)
	if got, want := syncedCommits(t, rig.database), []string{apitest.ShaOne, apitest.ShaTwo, apitest.ShaOne}; !reflect.DeepEqual(got, want) {
		t.Fatalf("architecture.synced events name %v; want %v", got, want)
	}
}

func TestASecondSettingsSaveOfTheImportedHeadKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	rig.heldOne.letGo()
	saveArchSource(t, rig.handler, "configure the source")
	reachTheSaveHold(t, rig)

	rig.moving.moveHead(apitest.ShaTwo)
	saveArchSource(t, rig.handler, "the first save")
	reachTheSaveHold(t, rig)
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaTwo)
	if _, err := rig.database.Pool.Exec(t.Context(), `update architecture_sources
		set last_sync_at = last_sync_at - interval '1 minute',
		    succeeded_at = succeeded_at - interval '1 minute',
		    answered_at = answered_at - interval '1 minute'
		where project_key = 'CORE' and repo = 'legion/arch'`); err != nil {
		t.Fatal(err)
	}
	before := apitest.ListSources(t, rig.handler, "CORE")[0]
	reads := rig.moving.readCount()

	second := apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.SourceV1Path("CORE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	if second.Code != http.StatusOK {
		t.Fatalf("second Settings save: status=%d body=%s", second.Code, second.Body.String())
	}
	saved := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, second)
	if !reflect.DeepEqual(saved.LastCommit, before.LastCommit) || !reflect.DeepEqual(saved.LastSyncAt, before.LastSyncAt) {
		t.Fatalf("second Settings save discarded the imported head: %s", second.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, rig.served)
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaTwo)
	if extra := rig.moving.readsFrom(reads); len(extra) != 0 {
		t.Errorf("second Settings save started another import: %v", extra)
	}
	if got, want := syncedCommits(t, rig.database), []string{apitest.ShaOne, apitest.ShaTwo}; !reflect.DeepEqual(got, want) {
		t.Errorf("architecture.synced events name %v, want %v", got, want)
	}
	if got := len(sourceEvents(t, rig.database)); got != 3 {
		t.Errorf("recorded %d Settings saves, want 3 including the save that kept the import", got)
	}
}

func TestASettingsSaveRepairsTheMapAfterRepositoryMetadataReturns(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	rig.heldOne.letGo()
	saveArchSource(t, rig.handler, "configure the source")
	reachTheSaveHold(t, rig)

	requireMapHead := func(commit string) {
		t.Helper()
		var got string
		err := rig.database.Pool.QueryRow(t.Context(), `select commit_sha
			from ci_check_map_heads where repo = 'legion/arch'`).Scan(&got)
		if err != nil || got != commit {
			t.Fatalf("CI checks map head = %q, %v; want %s", got, err, commit)
		}
	}
	requireMapHead(apitest.ShaOne)
	rig.options.Store = rig.database
	rig.handler, _, _, rig.served = testserver.NewRegisteredTestServer(t, rig.options)
	rig.moving.moveHead(apitest.ShaTwo)
	rig.moving.failMetadata(http.StatusServiceUnavailable)
	refreshed := apitest.DispatchRequest(t, rig.handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice")
	if refreshed.Code != http.StatusOK {
		t.Fatalf("Refresh during repository metadata outage: %d %s", refreshed.Code, refreshed.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, rig.served)
	requireArchNotesAt(t, rig.handler, apitest.ShaTwo)
	if owed := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources
		where read_owed_at is not null and read_retry_at > now()`); owed != 1 {
		t.Fatalf("repository metadata outage left %d scheduled retries; want one", owed)
	}
	requireMapHead(apitest.ShaOne)

	rig.moving.failMetadata(0)
	saveArchSource(t, rig.handler, "the save after repository metadata returned")
	if owed := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources where read_owed_at is not null`); owed != 1 {
		t.Fatalf("save left %d reads owed after the CI checks map fell behind; want one", owed)
	}
	reachTheSaveHold(t, rig)
	requireMapHead(apitest.ShaTwo)
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaTwo)
}

func TestASameHeadSettingsSaveRepairsAnUntypedDependency(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	rig.heldOne.letGo()
	saveArchSource(t, rig.handler, "configure the source")
	reachTheSaveHold(t, rig)
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaOne)
	tag, err := rig.database.Pool.Exec(t.Context(), `update component_depends set kind = null
		where project_key = 'CORE' and kind = 'build'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("leave one dependency from a previous release: %v, %v", tag, err)
	}

	saveArchSource(t, rig.handler, "the save with an untyped dependency")
	if owed := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources where read_owed_at is not null`); owed != 1 {
		t.Fatalf("save left %d reads owed with an untyped dependency; want one", owed)
	}
	reachTheSaveHold(t, rig)
	if edges := apitest.CountRows(t, rig.database, `select count(*) from component_depends where project_key = 'CORE' and kind = 'build'`); edges != 1 {
		t.Fatalf("the new import wrote %d build dependencies; want one", edges)
	}
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaOne)
}

// A save in Settings while a read GitHub did not answer waits out its backoff makes the source due
// 5 minutes after the save, and the wake then reads the head after the save.
func TestASettingsSaveShortensABackoffToFiveMinutes(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	rig.heldOne.letGo()
	saveArchSource(t, rig.handler, "the first save")
	reachTheSaveHold(t, rig)
	tag, err := rig.database.Pool.Exec(t.Context(), `update architecture_sources
		set read_owed_at = now(), read_marks = read_marks + 1, read_failures = 3, read_retry_at = now() + interval '1 hour',
		    answered_at = answered_at - interval '6 minutes'
		where project_key = 'CORE' and repo = 'legion/arch'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("leave the source owed a read that waits an hour after a failed read: %v", err)
	}
	rig.moving.moveHead(apitest.ShaTwo)
	saveArchSource(t, rig.handler, "the save during the backoff")
	testserver.AwaitBackgroundWrites(t, rig.served)
	if got := rig.moving.headLookups(); got != 1 {
		t.Errorf("the save during the backoff made %d head lookups in all before 5 minutes passed; want 1, the first import", got)
	}
	if held := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources
		where read_failures = 3 and read_retry_at between now() + interval '4 minutes 50 seconds' and now() + interval '5 minutes'`); held != 1 {
		t.Fatalf("%d sources keep their failed reads and are due 5 minutes after the save; want legion/arch", held)
	}
	reachTheSaveHold(t, rig)
	if got := rig.moving.headLookups(); got != 2 {
		t.Errorf("the save during the backoff made %d head lookups in all once 5 minutes passed; want 2", got)
	}
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaTwo)
}

// A save in Settings after a read GitHub failed on a blob makes the read after the save ask GitHub
// for the head first, not for the blob the failed read stopped at: the settings trigger adds a mark
// to an owed source past the marks the failed read's parts counted, so the read does not probe,
// and the save's handler clears last_sync_at, so the failed read is no longer the source's last
// read. The test checks each guard on the row the real handler wrote, since either alone makes the
// next read start from the head lookup.
func TestASaveAfterAFailedReadStartsTheNextReadFromTheHeadLookup(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	rig.heldOne.letGo()
	saveArchSource(t, rig.handler, "the first save")
	rig.moving.failBlobs(http.StatusServiceUnavailable)
	reachTheSaveHold(t, rig)
	if failed := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources
		where read_parts->'failed'->'blob' is not null`); failed != 1 {
		t.Fatalf("%d sources keep a failed blob; want legion/arch, whose read GitHub failed on a blob", failed)
	}
	rig.moving.failBlobs(0)
	from := rig.moving.readCount()
	saveArchSource(t, rig.handler, "the save after the failed read")
	if marked := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources
		where project_key = 'CORE' and repo = 'legion/arch' and read_marks > (read_parts->>'marks')::bigint`); marked != 1 {
		t.Errorf("after the save %d sources hold a mark past the marks the failed read's parts counted; want legion/arch, which the settings trigger marks", marked)
	}
	if cleared := apitest.CountRows(t, rig.database, `select count(*) from architecture_sources
		where project_key = 'CORE' and repo = 'legion/arch' and last_sync_at is null and read_parts is not null`); cleared != 1 {
		t.Errorf("after the save %d sources keep the failed read's parts with no last read; want legion/arch, whose last_sync_at the handler clears", cleared)
	}
	reachTheSaveHold(t, rig)
	if reads := rig.moving.readsFrom(from); len(reads) == 0 || !strings.Contains(reads[0], "/commits/") {
		t.Errorf("after the save the read asked GitHub for %v; want the head lookup first, not the blob the failed read stopped at", reads)
	}
	requireArchSourceSettledAt(t, rig.handler, rig.database, apitest.ShaOne)
}

// endTheSaveHold moves the time a save holds legion/arch's read until to just past.
func endTheSaveHold(t *testing.T, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `update architecture_sources set read_retry_at = now() - interval '1 second'
		where project_key = 'CORE' and repo = 'legion/arch' and read_retry_at is not null`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reach the time the save holds the read until: %v", err)
	}
}

// reachTheSaveHold ends the time a save holds legion/arch's read, wakes the importer and waits for
// its reads.
func reachTheSaveHold(t *testing.T, rig movingArchitectureRig) {
	t.Helper()
	endTheSaveHold(t, rig.database)
	api.ServerDepsForTest(rig.served).Architecture.Wake()
	testserver.AwaitBackgroundWrites(t, rig.served)
}

// heldSource is legion/arch's claim token and its count of marks.
type heldSource struct {
	claim string
	marks int64
}

func heldSourceOf(t *testing.T, database *store.Store) heldSource {
	t.Helper()
	var held heldSource
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(read_claim, ''), read_marks from architecture_sources where project_key = 'CORE' and repo = 'legion/arch'
	`).Scan(&held.claim, &held.marks); err != nil {
		t.Fatalf("read legion/arch's claim and marks: %v", err)
	}
	return held
}

// awaitTheRefreshBesideTheHeldRead waits for a Refresh to write its mark on legion/arch, and fails
// if it took the claim of the held read: a Refresh waits for a read that may still ask GitHub.
func awaitTheRefreshBesideTheHeldRead(t *testing.T, database *store.Store, held heldSource, who string) {
	t.Helper()
	var now heldSource
	testwait.Eventually(t, who+" to write its mark", func() bool {
		now = heldSourceOf(t, database)
		return now.marks > held.marks
	})
	if held.claim == "" || now.claim != held.claim {
		t.Fatalf("%s left the claim %q of the read that held legion/arch as %q; want that claim kept", who, now.claim, held.claim)
	}
}

// A save in Settings during a read of the source leaves the read's claim in place, so no read starts
// beside it, and adds one to the source's count of saves, so the read, which read the settings the
// save replaced, stores nothing. The read the save owes is the one import after it, 5 minutes after
// the save: it reads the moved head, and only that head's import is recorded. Both saves go through
// the Settings PUT.
func TestASettingsSaveDuringAReadKeepsItsClaimAndTheReadStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne
	claimOf := func() (claim *string, saves int64) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `
			select read_claim, settings_saves from architecture_sources where project_key = 'CORE'
		`).Scan(&claim, &saves); err != nil {
			t.Fatalf("read the source's claim: %v", err)
		}
		return claim, saves
	}

	saveArchSource(t, handler, "the first save")
	endTheSaveHold(t, database)
	startArchitectureSchedule(t, served)
	testwait.Receive(t, "the scheduled read to reach its tree read at "+apitest.ShaOne, heldOne.reached)
	held, saves := claimOf()
	if held == nil {
		t.Fatal("the source holds no claim while the scheduled read is held; want that read's claim")
	}
	moving.moveHead(apitest.ShaTwo)
	saveArchSource(t, handler, "the second save, during the held read")
	if claim, after := claimOf(); claim == nil || *claim != *held || after != saves+1 {
		t.Fatalf("after the second save the source holds claim %v with %d saves; want the held read's claim %s kept and %d saves",
			claim, after, *held, saves+1)
	}
	lookups := moving.headLookups()
	if lookups != 1 {
		t.Errorf("while the read was held the importer made %d head lookups, want one", lookups)
	}
	heldOne.letGo()
	testserver.AwaitBackgroundWrites(t, served)
	if more := moving.headLookups() - lookups; more != 0 {
		t.Fatalf("after the held read ended, before 5 minutes after the save, the importer looked the head up %d more times; want none", more)
	}
	reachTheSaveHold(t, rig)
	if more := moving.headLookups() - lookups; more != 1 {
		t.Fatalf("5 minutes after the save the importer had looked the head up %d more times; want 1, the read the second save owes", more)
	}
	requireArchSourceSettledAt(t, handler, database, apitest.ShaTwo)
	if got, want := syncedCommits(t, database), []string{apitest.ShaTwo}; !reflect.DeepEqual(got, want) {
		t.Fatalf("architecture.synced events name %v; want %v: the held read stores nothing", got, want)
	}
}

// A person's sync in another process, past a scheduled read held at its tree read whose claim
// lapsed, stores the moved head; a save in Settings and a second sync after it never let the held
// read store the earlier head. In the held read's own process a sync would wait for that read.
func TestASettingsReSaveAfterASyncPastAHeldReadNeverLeavesTheEarlierHead(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne

	saveArchSource(t, handler, "the first save")
	endTheSaveHold(t, database)
	startArchitectureSchedule(t, served)
	testwait.Receive(t, "the scheduled read to reach its tree read at "+apitest.ShaOne, heldOne.reached)
	if _, err := database.Pool.Exec(context.Background(),
		`update architecture_sources set read_claim_until = now() - interval '1 second' where read_claim is not null`); err != nil {
		t.Fatalf("let the held read's claim lapse: %v", err)
	}
	moving.moveHead(apitest.ShaTwo)
	other := rig.anotherProcess(t)
	if synced := testserver.SyncSource(t, other, "CORE", "legion/arch"); synced.LastCommit == nil || *synced.LastCommit != apitest.ShaTwo {
		t.Fatalf("the person's sync answered %s; want legion/arch at %s", synced, apitest.ShaTwo)
	}
	saveArchSource(t, handler, "the save after the sync")
	testserver.SyncSource(t, other, "CORE", "legion/arch")
	heldOne.letGo()
	testserver.AwaitBackgroundWrites(t, served)
	requireArchSourceSettledAt(t, handler, database, apitest.ShaTwo)
	if got := syncedCommits(t, database); slices.Contains(got, apitest.ShaOne) || !slices.Contains(got, apitest.ShaTwo) {
		t.Fatalf("architecture.synced events name %v; want %s and never %s: the held read stores nothing", got, apitest.ShaTwo, apitest.ShaOne)
	}
}

// A Refresh that waits for a held read, whose mark a save in Settings then leaves unanswered by
// fencing that read, answers the read after the save: the head after the save. The Refresh goes
// through a process other than the held read's; in that process it would wait for the read too.
func TestARefreshWaitingForAReadASettingsSaveFencesAnswersTheReadAfterTheSave(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne
	firstProcess := rig.anotherProcess(t)

	saveArchSource(t, handler, "the first save")
	endTheSaveHold(t, database)
	startArchitectureSchedule(t, served)
	testwait.Receive(t, "the save's read to reach its tree read at "+apitest.ShaOne, heldOne.reached)
	held := heldSourceOf(t, database)
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		first <- apitest.DispatchRequest(t, firstProcess, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice")
	}()
	awaitTheRefreshBesideTheHeldRead(t, database, held, "the Refresh")
	moving.moveHead(apitest.ShaTwo)
	heldTwo := moving.hold(t, apitest.ShaTwo)
	saveArchSource(t, handler, "the save during the held read")
	var answeredMarks int64
	if err := database.Pool.QueryRow(context.Background(),
		`select answered_marks from architecture_sources where project_key = 'CORE'`).Scan(&answeredMarks); err != nil || answeredMarks != 0 {
		t.Fatalf("after the save the source's answered mark is %d (err %v); want 0: an answer stored before the save covers no mark", answeredMarks, err)
	}
	if got := heldOne.waiting.Load(); got != 1 {
		t.Fatalf("%d reads waited at the tree read of %s; want 1, the held read, with the Refresh waiting for it", got, apitest.ShaOne)
	}
	heldOne.letGo()
	testwait.Receive(t, "a read of the head after the save", heldTwo.reached)
	select {
	case answer := <-first:
		t.Fatalf("the first Refresh answered before its new read completed: %d %s", answer.Code, answer.Body.String())
	default:
	}
	heldTwo.letGo()
	answer := testwait.Receive(t, "the first Refresh's answer after the new read", first)
	if answer.Code != http.StatusOK {
		t.Fatalf("the first Refresh answered %d %s; want 200", answer.Code, answer.Body.String())
	}
	if got := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, answer).ArchitectureSourceResponse; got.LastCommit == nil || *got.LastCommit != apitest.ShaTwo {
		t.Fatalf("the first Refresh answered %s; want legion/arch at %s after a new read", got, apitest.ShaTwo)
	}
	testserver.AwaitBackgroundWrites(t, served)
	requireArchSourceSettledAt(t, handler, database, apitest.ShaTwo)
}

// A save in Settings that moves a source to another branch while a person's Refresh waits for a
// read of the old branch fences that read: it stores nothing, and the Refresh then answers the read
// of the new branch, never the row the save cleared. The Refresh and both saves go through the HTTP
// routes, the Refresh through a process other than the held read's.
func TestARefreshDuringASaveThatChangesTheBranchAnswersTheNewBranch(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne
	answered := make(chan *httptest.ResponseRecorder, 1)

	saveArchSource(t, handler, "the save on main")
	endTheSaveHold(t, database)
	startArchitectureSchedule(t, served)
	testwait.Receive(t, "the save's read to reach its tree read at "+apitest.ShaOne, heldOne.reached)
	held := heldSourceOf(t, database)
	other := rig.anotherProcess(t)
	go func() {
		answered <- apitest.DispatchRequest(t, other, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice")
	}()
	awaitTheRefreshBesideTheHeldRead(t, database, held, "the Refresh of main")
	moving.moveHead(apitest.ShaTwo)
	saveArchSourceOn(t, handler, "release", "the save on release, during the Refresh")
	heldOne.letGo()
	answer := testwait.Receive(t, "the Refresh's answer", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("the Refresh answered %d %s; want 200", answer.Code, answer.Body.String())
	}
	got := apitest.DecodeStrict[testserver.ArchitectureSourceWrite](t, answer).ArchitectureSourceResponse
	if got.Branch != "release" || got.LastCommit == nil || *got.LastCommit != apitest.ShaTwo || got.LastError != nil {
		t.Fatalf("the Refresh answered %s; want legion/arch on release at %s with no error, not the row the save cleared", got, apitest.ShaTwo)
	}
	testserver.AwaitBackgroundWrites(t, served)
	requireArchSourceSettledAt(t, handler, database, apitest.ShaTwo)
	if got := syncedCommits(t, database); slices.Contains(got, apitest.ShaOne) || !slices.Contains(got, apitest.ShaTwo) {
		t.Fatalf("architecture.synced events name %v; want %s and never %s: the reads of main store nothing", got, apitest.ShaTwo, apitest.ShaOne)
	}
}

// A source's access refusal, on a put and on a sync, answers 409 SOURCE_ACCESS, and its one log
// line names the code, the route that met the refusal and one site in the handler's file.
func TestASourceAccessRefusalLogsItsCodeAndTheHandlerThatMetIt(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ArchFiles()}},
	}
	logged, logger := apitest.ServerLog()
	options := testserver.ArchitectureAppOptions(t, fake)
	options.Logger = logger
	handler, _, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
	fake.Repos["legion/arch"].BranchMissing = true
	sites := map[string]string{}
	for _, refused := range []struct {
		name, operation string
		response        *httptest.ResponseRecorder
	}{
		{"a put", `operation="PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}"`,
			apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"), map[string]string{"branch": "release"}, "alice")},
		{"a sync", `operation="POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync"`,
			apitest.DispatchRequest(t, handler, http.MethodPost, apitest.SourceSyncPath("CORE", "legion/arch"), nil, "alice")},
	} {
		if code, _ := testserver.RefusalOf(t, refused.response); refused.response.Code != http.StatusConflict || code != "SOURCE_ACCESS" {
			t.Errorf("%s on a missing branch answered %d %s, want 409 SOURCE_ACCESS", refused.name, refused.response.Code, refused.response.Body.String())
		}
		var lines []string
		for _, entry := range strings.Split(logged.String(), "\n") {
			if strings.Contains(entry, "access check") && strings.Contains(entry, refused.operation) {
				lines = append(lines, entry)
			}
		}
		if len(lines) != 1 {
			t.Errorf("%s: %d access-check log lines name %s, want one:\n%s", refused.name, len(lines), refused.operation, logged.String())
			continue
		}
		line := lines[0]
		if !strings.Contains(line, " code=SOURCE_ACCESS ") || strings.Count(line, " site=") != 1 ||
			!strings.Contains(line, "architecture_source.go:") {
			t.Errorf("%s: the access-check log line names no code=SOURCE_ACCESS or not one site in the handler's file: %s", refused.name, line)
			continue
		}
		site, _, _ := strings.Cut(line[strings.Index(line, " site=")+len(" site="):], " ")
		sites[refused.name] = site
	}
	if sites["a put"] == sites["a sync"] {
		t.Errorf("the put and the sync log the same site %q, not each its handler's", sites["a put"])
	}
}

func TestASyncShowsNoAgentOfAHiddenProject(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.TwoSourceFake())
	apitest.CreateTestProject(t, handler, "CORE")
	apitest.CreateTestProject(t, handler, "HIDDEN")
	apitest.RequireTaken(t, "add a source", apitest.DispatchRequest(t, handler, http.MethodPut, apitest.SourcePath("CORE", "legion/arch"),
		map[string]string{"branch": "main"}, "alice"), http.StatusOK)
	apitest.SeedExec(t, database, "HIDDEN's agent added it", `update architecture_sources
		set created_by = '{"kind":"session","id":"session-of-hidden","project":"HIDDEN","origin":{"session_title":"At work in HIDDEN"}}'`)
	const v2 = "/api/v2/projects/CORE/architecture-syncs"
	syncs := []struct {
		name, target string
		body         any
	}{
		{"every source", "/api/v1/projects/CORE/architecture-sources/sync", nil},
		{"every source for an older client", "/api/v1/projects/CORE/architecture-source/sync", nil},
		{"one source", apitest.SourceSyncPath("CORE", "legion/arch"), nil},
		{"every source at v2", v2, map[string]any{}},
		{"a named source at v2", v2, map[string]any{"repos": []string{"legion/arch"}}},
	}
	names := func(name, target string, body any) bool {
		t.Helper()
		synced := apitest.DispatchRequest(t, handler, http.MethodPost, target, body, "alice")
		if synced.Code != http.StatusOK || !strings.Contains(synced.Body.String(), "legion/arch") {
			t.Fatalf("a sync of %s: %d %s", name, synced.Code, synced.Body.String())
		}
		return strings.Contains(synced.Body.String(), "At work in HIDDEN") || strings.Contains(synced.Body.String(), "session-of-hidden")
	}
	for _, sync := range syncs {
		if !names(sync.name, sync.target, sync.body) {
			t.Errorf("a sync of %s hides who added it while every project is public", sync.name)
		}
	}
	apitest.SeedExec(t, database, "HIDDEN is a stranger's", `update projects set owner = 'stranger@example.com', visibility = 'private' where key = 'HIDDEN'`)
	for _, sync := range syncs {
		if names(sync.name, sync.target, sync.body) {
			t.Errorf("a sync of %s names HIDDEN's agent to somebody who doesn't see HIDDEN", sync.name)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAChangeOfASourceWaitsForItsSyncWithoutTheProject(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name, method string
		body         any
		want         int
	}{
		{name: "a put", method: http.MethodPut, body: map[string]string{"branch": "release"}, want: http.StatusOK},
		{name: "the removal", method: http.MethodDelete, want: http.StatusNoContent},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewArchitectureSourceServer(t, apitest.TwoSourceFake())
			apitest.CreateTestProject(t, handler, "CORE")
			testserver.PutSource(t, handler, "CORE", "legion/arch", "main")
			ctx := testwait.Context(t)
			importing, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the sync: %v", err)
			}
			defer func() { _ = importing.Rollback(context.Background()) }()
			if _, err := importing.Exec(ctx, `select 1 from architecture_sources where project_key = 'CORE' order by id for update`); err != nil {
				t.Fatalf("lock the source as its sync does: %v", err)
			}
			answered := apitest.ServeRequest(t, handler, change.method, apitest.SourcePath("CORE", "legion/arch"), change.body, "alice")
			testwait.Until(t, change.name+" to wait for the source", func() (string, bool) {
				select {
				case early := <-answered:
					t.Fatalf("%s answered %d %s before it waited for the source", change.name, early.Code, early.Body.String())
				default:
				}
				atLock, err := storetest.CountLockWaits(ctx, database, "%")
				if err != nil {
					t.Fatalf("count the waits at a lock: %v", err)
				}
				inMemory := database.Pool.WritersInMemoryForTest()
				return fmt.Sprintf("%d wait at a lock and %d in memory", atLock, inMemory), atLock+inMemory > 0
			})
			if err := store.LockOwner(ctx, importing, store.ProjectOwner("CORE")); err != nil {
				t.Fatalf("the sync, which has the source, takes the project: %v", err)
			}
			if err := importing.Commit(ctx); err != nil {
				t.Fatalf("commit the sync: %v", err)
			}
			if response := apitest.AwaitResponse(t, answered); response.Code != change.want {
				t.Errorf("%s answered %d %s after the sync, want %d", change.name, response.Code, response.Body.String(), change.want)
			}
		})
	}
}
