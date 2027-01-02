//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type listedArtifact struct {
	ID, Slug, Kind, Name string
	IssueKey             string           `json:"issue_key"`
	Primary              bool             `json:"primary"`
	VersionCount         int              `json:"version_count"`
	Version              *int             `json:"version"`
	Unsettled            *bool            `json:"unsettled"`
	Token                *string          `json:"token"`
	Retired              bool             `json:"retired"`
	DeletedBy            *model.Actor     `json:"deleted_by"`
	Markdown             *string          `json:"markdown"`
	Blocks               *json.RawMessage `json:"blocks"`
	DeletedAt            *string          `json:"deleted_at"`
}

type artifactsListed struct {
	Items []listedArtifact
	Total int
	Next  *string
}

func (listed artifactsListed) slugs() []string {
	slugs := make([]string, 0, len(listed.Items))
	for _, item := range listed.Items {
		slugs = append(slugs, item.Slug)
	}
	return slugs
}

type artifactsWorld struct {
	handler                       http.Handler
	database                      *store.Store
	issue, plain                  string
	spec, plan, guide, old, photo string
}

const artifactsSession = "01a1058e-f14f-7684-87eb-3dc885955552"

func newArtifactsWorld(t *testing.T) artifactsWorld {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Files: filestest.NewMemory()})
	world := artifactsWorld{handler: handler, database: database}
	apitest.RequireTaken(t, "the project", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}, "alice"), http.StatusCreated)
	issue := func(body map[string]any) string {
		t.Helper()
		made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")
		apitest.RequireTaken(t, "an issue", made, http.StatusCreated)
		return apitest.DecodeBody[struct{ Key string }](t, made).Key
	}
	world.issue = issue(map[string]any{"project": "TEST", "title": "With a spec", "spec": "# Spec\n\nWhat it does.\n"})
	world.plain = issue(map[string]any{"project": "TEST", "title": "Without one", "force": true})
	upload := func(owner, name, content string) string {
		t.Helper()
		return apitest.UploadDocument(t, handler, "/api/v1/"+owner, name, content).Artifact.ID
	}
	world.plan = upload("issues/"+world.issue, "plan.md", "# Plan\n")
	world.guide = upload("projects/TEST", "guide.md", "# Guide\n\nHow to.\n")
	world.old = upload("issues/"+world.issue, "old.md", "# Old\n")
	photo := apitest.MultipartRequest(t, handler, "/api/v2/issues/"+world.issue+"/artifacts", map[string]string{"name": "photo.png"}, "photo.png", "image/png", apitest.PngBytes("p"), "alice")
	apitest.RequireTaken(t, "the photo", photo, http.StatusCreated)
	world.photo = apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, photo).Artifact.ID
	apitest.RequireTaken(t, "the conversation's file", apitest.MultipartRequest(t, handler, "/api/v2/agents/"+artifactsSession+"/artifacts",
		map[string]string{"name": "log.txt"}, "log.txt", "text/plain", []byte("log"), "alice"), http.StatusCreated)
	world.spec = world.list(t, "issue="+world.issue+"&slug=spec").Items[0].ID
	testserver.AwaitSettledDocuments(t, database)
	apitest.MarkDeleted(t, database, world.old, 1)
	return world
}

func (world artifactsWorld) list(t *testing.T, query string) artifactsListed {
	t.Helper()
	answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+query, nil, "alice")
	apitest.RequireTaken(t, "the artifacts by "+query, answer, http.StatusOK)
	return apitest.DecodeBody[artifactsListed](t, answer)
}

func TestTheListOfArtifactsAnswersTheRowsOfTheListOfEachOwner(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	for _, same := range []struct {
		one, old string
		slugs    []string
	}{
		{"issue=" + world.issue, "issues/" + world.issue + "/artifacts?", []string{"spec", "plan-md", "photo-png"}},
		{"issue=" + world.issue + "&include=text,blocks", "issues/" + world.issue + "/artifacts?include=text,blocks", []string{"spec", "plan-md", "photo-png"}},
		{"issue=" + world.issue + "&include_deleted=true&include=text", "issues/" + world.issue + "/artifacts?include_deleted=true&include=text", []string{"spec", "plan-md", "old-md", "photo-png"}},
		{"issue=" + world.issue + "&slug=plan.md", "issues/" + world.issue + "/artifacts?slug=plan.md", []string{"plan-md"}},
		{"issue=" + world.issue + "&limit=2", "issues/" + world.issue + "/artifacts?limit=2", []string{"spec", "plan-md"}},
		{"issue=" + world.plain, "issues/" + world.plain + "/artifacts?", []string{"spec"}},
		{"project=TEST&issue_specs=false", "projects/TEST/artifacts?", []string{"plan-md", "guide-md", "photo-png"}},
		{"project=TEST&issue_specs=false&include=text&slug=plan-md", "projects/TEST/artifacts?include=text&slug=plan-md", []string{"plan-md"}},
		{"project=TEST&issue=none&include=blocks", "projects/TEST/artifacts?issue=none&include=blocks", []string{"guide-md"}},
		{"project=TEST&issue_specs=false&reference=photo.png", "projects/TEST/artifacts?reference=photo.png", []string{"photo-png"}},
		{"agent=" + artifactsSession, "agents/" + artifactsSession + "/artifacts?", []string{"log-txt"}},
		{"agent=" + artifactsSession + "&slug=log-txt", "agents/" + artifactsSession + "/artifacts?slug=log-txt", []string{"log-txt"}},
	} {
		one := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+same.one, nil, "alice")
		old := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/"+same.old, nil, "alice")
		apitest.RequireTaken(t, "the artifacts by "+same.one, one, http.StatusOK)
		apitest.RequireTaken(t, "the list "+same.old, old, http.StatusOK)
		type page struct {
			Items json.RawMessage
			Total int
		}
		is, was := apitest.DecodeBody[page](t, one), apitest.DecodeBody[page](t, old)
		if is.Total != was.Total || !bytes.Equal(is.Items, was.Items) {
			t.Errorf("%s: answered %s\nthe list %s answered %s", same.one, one.Body.String(), same.old, old.Body.String())
		}
		if slugs := apitest.DecodeBody[artifactsListed](t, one).slugs(); !slices.Equal(slugs, same.slugs) {
			t.Errorf("%s: answered %q, want %q", same.one, slugs, same.slugs)
		}
	}
}

func TestAProjectsListHoldsTheSpecsOfItsIssuesUntilOneFilterLeavesThemOut(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	for _, kept := range []struct {
		query string
		slugs []string
		total int
	}{
		{"project=TEST", []string{"spec", "spec", "plan-md", "guide-md", "photo-png"}, 5},
		{"project=TEST&issue_specs=true", []string{"spec", "spec", "plan-md", "guide-md", "photo-png"}, 5},
		{"project=TEST&issue_specs=false", []string{"plan-md", "guide-md", "photo-png"}, 3},
		{"project=TEST&issue=none", []string{"guide-md"}, 1},
		{"project=TEST&issue=none&issue_specs=false", []string{"guide-md"}, 1},
		{"project=TEST&slug=spec", []string{"spec", "spec"}, 2},
		{"project=TEST&slug=spec&issue_specs=false", []string{}, 0},
		{"project=TEST&reference=" + world.spec, []string{"spec"}, 1},
		{"project=TEST&limit=1", []string{"spec"}, 5},
		{"project=TEST&limit=0", []string{}, 5},
		{"project=TEST&limit=0&include_deleted=true", []string{}, 6},
		{"issue=" + world.issue + "&limit=0", []string{}, 3},
		{"agent=" + artifactsSession + "&limit=0", []string{}, 1},
	} {
		if listed := world.list(t, kept.query); !slices.Equal(listed.slugs(), kept.slugs) || listed.Total != kept.total {
			t.Errorf("%s: answered %q of %d, want %q of %d", kept.query, listed.slugs(), listed.Total, kept.slugs, kept.total)
		}
	}
}

func TestTheListOfNamedArtifactsLeavesOutWhatIsNotThere(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	absent := uuid.NewString()
	for _, named := range []struct {
		query string
		slugs []string
		total int
	}{
		{"ids=" + world.guide, []string{"guide-md"}, 1},
		{"ids=" + world.photo + "," + world.guide + "," + world.spec, []string{"spec", "guide-md", "photo-png"}, 3},
		{"ids=" + world.guide + "," + absent, []string{"guide-md"}, 1},
		{"ids=" + absent, []string{}, 0},
		{"ids=" + world.guide + "," + world.guide + "&limit=1", []string{"guide-md"}, 1},
		{"ids=" + strings.ToUpper(world.guide), []string{"guide-md"}, 1},
		{"ids=" + world.old, []string{}, 0},
		{"ids=" + world.old + "&include_deleted=true", []string{"old-md"}, 1},
		{"ids=" + world.guide + "," + world.spec + "&limit=0", []string{}, 2},
	} {
		if listed := world.list(t, named.query); !slices.Equal(listed.slugs(), named.slugs) || listed.Total != named.total {
			t.Errorf("%s: answered %q of %d, want %q of %d", named.query, listed.slugs(), listed.Total, named.slugs, named.total)
		}
	}
	with := world.list(t, "ids="+world.guide+","+world.photo+"&include=text,blocks")
	if len(with.Items) != 2 || with.Items[0].Markdown == nil || *with.Items[0].Markdown != "# Guide\n\nHow to.\n" || with.Items[0].Blocks == nil ||
		with.Items[1].Markdown != nil || with.Items[1].Blocks != nil {
		t.Errorf("ids= with include=text,blocks answered %+v, want the guide with its text and its blocks and the photo with neither", with.Items)
	}
}

// A filter that no row of the handler's table names would be taken beside every owner, also one whose list
// does not read it.
func TestEachFilterOfTheListNamesItsOwners(t *testing.T) {
	t.Parallel()
	var filters []string
	input := reflect.TypeFor[artifacts.ListInput]()
	for index := range input.NumField() {
		key, _, _ := strings.Cut(input.Field(index).Tag.Get("query"), ",")
		if key != "" && !slices.Contains([]string{"project", "agent", "ids", "source"}, key) {
			filters = append(filters, key)
		}
	}
	slices.Sort(filters)
	if placed := documents.ArtifactFiltersForTest(); !slices.Equal(filters, placed) {
		t.Errorf("the list takes the filters %q, and the table of their owners holds %q", filters, placed)
	}
}

func TestTheListOfArtifactsRefusesAQueryInDoubt(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	ids := func(count int) string {
		named := make([]string, 0, count)
		for range count {
			named = append(named, uuid.NewString())
		}
		return "ids=" + strings.Join(named, ",")
	}
	for _, refused := range []struct {
		query  string
		status int
		code   string
		words  []string
	}{
		{"", http.StatusBadRequest, "INVALID_INPUT", []string{"exactly one of issue, project, agent, ids, source"}},
		{"issue=" + world.issue + "&project=TEST", http.StatusBadRequest, "INVALID_INPUT", []string{"exactly one of issue, project, agent, ids, source"}},
		{"issue=none", http.StatusBadRequest, "INVALID_INPUT", []string{"exactly one of issue, project, agent, ids, source"}},
		{"issue=none&project=TEST&ids=" + world.guide, http.StatusBadRequest, "INVALID_INPUT", []string{"exactly one of issue, project, agent, ids, source"}},
		{"issue=", http.StatusBadRequest, "INVALID_INPUT", []string{"issue"}},
		{"ids=", http.StatusBadRequest, "INVALID_INPUT", []string{"ids"}},
		{"issue=" + world.issue + "&issue=" + world.plain, http.StatusBadRequest, "INVALID_INPUT", []string{"issue"}},
		{"issue=none&issue=" + world.issue, http.StatusBadRequest, "INVALID_INPUT", []string{"issue"}},
		{"ids=" + world.guide + "&ids=" + world.plan, http.StatusBadRequest, "INVALID_INPUT", []string{"ids", "2 times"}},
		{"agent=" + artifactsSession + "&include_deleted=true", http.StatusBadRequest, "INVALID_INPUT", []string{"include_deleted", "agent"}},
		{"ids=" + world.guide + "&slug=guide-md", http.StatusBadRequest, "INVALID_INPUT", []string{"slug", "ids"}},
		{"agent=" + artifactsSession + "&include=text", http.StatusBadRequest, "INVALID_INPUT", []string{"include", "agent"}},
		{"issue=" + world.issue + "&reference=plan.md", http.StatusBadRequest, "INVALID_INPUT", []string{"reference", "project"}},
		{"issue=" + world.issue + "&issue_specs=false", http.StatusBadRequest, "INVALID_INPUT", []string{"issue_specs", "project"}},
		{"project=TEST&offset=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", []string{"offset"}},
		{"project=TEST&limit=201", http.StatusBadRequest, "INVALID_INPUT", []string{"200"}},
		{"project=TEST&limit=21&include=text", http.StatusBadRequest, "INVALID_INPUT", []string{"20"}},
		{"project=TEST&limit=-1", http.StatusBadRequest, "INVALID_INPUT", nil},
		{"issue=TEST-9999", http.StatusNotFound, "ISSUE_NOT_FOUND", nil},
		{"project=NOSUCH", http.StatusNotFound, "PROJECT_NOT_FOUND", nil},
		{"source=artifact:" + world.guide + "&ids=" + world.guide, http.StatusBadRequest, "INVALID_INPUT", []string{"exactly one of issue, project, agent, ids, source"}},
		{"source=", http.StatusBadRequest, "INVALID_INPUT", []string{"source"}},
		{"source=" + world.guide, http.StatusBadRequest, "INVALID_INPUT", []string{"source", "artifact, ask, comment, message"}},
		{"source=issue:" + world.guide, http.StatusBadRequest, "INVALID_INPUT", []string{"source", "artifact, ask, comment, message"}},
		{"source=artifact:" + world.guide[:8], http.StatusBadRequest, "INVALID_INPUT", []string{"source", "a whole id"}},
		{"source=artifact:" + strings.ReplaceAll(world.guide, "-", ""), http.StatusBadRequest, "INVALID_INPUT", []string{"source", "a whole id"}},
		{"source=artifact:" + world.guide + "&source=ask:x", http.StatusBadRequest, "INVALID_INPUT", []string{"source", "ask:x"}},
		{"source=artifact:" + world.guide + "&slug=guide-md", http.StatusBadRequest, "INVALID_INPUT", []string{"slug", "source"}},
		{"source=artifact:" + world.guide + "&limit=21&include=text,questions", http.StatusBadRequest, "INVALID_INPUT", []string{"20"}},
		{"ids=" + world.guide + "&include=questions", http.StatusBadRequest, "INVALID_INPUT", []string{"include=questions", "ids", "source"}},
		{ids(257), http.StatusBadRequest, "CAP_EXCEEDED", []string{"ids", "257", "256"}},
		{ids(257) + "&limit=0", http.StatusBadRequest, "CAP_EXCEEDED", []string{"ids", "256"}},
	} {
		answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+refused.query, nil, "alice")
		code, text := testserver.RefusalOf(t, answer)
		if answer.Code != refused.status || code != refused.code {
			t.Errorf("%.80s: answered %d %.300s, want %d %s", refused.query, answer.Code, answer.Body.String(), refused.status, refused.code)
			continue
		}
		for _, word := range refused.words {
			if !strings.Contains(text, word) {
				t.Errorf("%.80s: the refusal does not hold %q: %s", refused.query, word, text)
			}
		}
	}
	if listed := world.list(t, "agent=a%2Fb"); listed.Total != 0 || listed.Items == nil {
		t.Errorf("a session id that no session has answered %+v, want an empty list", listed)
	}
	if listed := world.list(t, ids(200)+"&limit=200"); listed.Total != 0 || listed.Items == nil {
		t.Errorf("200 ids of nothing with limit=200 answered %+v, want an empty list", listed)
	}
	if listed := world.list(t, ids(256)+"&limit=0"); listed.Total != 0 {
		t.Errorf("256 ids of nothing with limit=0 answered %+v, want the count 0", listed)
	}
}

// A caller that reads an issue's spec by its slug can tell each thing that may stand there: a document
// with its text, a file or a picture as its own kind, nothing, and no such issue.
func TestTheSpecOfAnIssueIsReadByItsSlugWhateverStandsThere(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	spec := func(issue string) string { return "issue=" + issue + "&slug=spec&include=text" }
	if listed := world.list(t, spec(world.issue)); len(listed.Items) != 1 || listed.Items[0].Kind != "doc" || !listed.Items[0].Primary ||
		listed.Items[0].Markdown == nil || *listed.Items[0].Markdown != "# Spec\n\nWhat it does.\n" {
		t.Errorf("the spec: %+v, want the document with its text", listed)
	}
	if listed := world.list(t, spec(world.plain)); len(listed.Items) != 1 || listed.Items[0].Kind != "doc" || listed.Items[0].Markdown == nil || *listed.Items[0].Markdown != "" {
		t.Errorf("the empty spec of an issue made without one: %+v, want the document with an empty text", listed)
	}
	for kind, content := range map[string][]byte{"image": apitest.PngBytes("drawn"), "file": []byte("plain")} {
		made := apitest.DispatchRequest(t, world.handler, http.MethodPost, "/api/v2/issues", map[string]any{"project": "TEST", "title": "A spec that is an " + kind, "force": true}, "alice")
		apitest.RequireTaken(t, "an issue", made, http.StatusCreated)
		issue := apitest.DecodeBody[struct{ Key string }](t, made).Key
		apitest.SeedExec(t, world.database, "move the issue's empty spec away", `update artifacts set slug = 'notes', name = 'notes' where slug = 'spec' and issue_key = $1`, issue)
		if listed := world.list(t, spec(issue)); len(listed.Items) != 0 || listed.Total != 0 {
			t.Errorf("an issue with nothing at the slug of the spec: %+v, want the empty list", listed)
		}
		contentType := map[string]string{"image": "image/png", "file": "text/plain"}[kind]
		uploaded := apitest.MultipartRequest(t, world.handler, "/api/v2/issues/"+issue+"/artifacts", map[string]string{"name": "spec"}, "spec", contentType, content, "alice")
		apitest.RequireTaken(t, "the "+kind, uploaded, http.StatusCreated)
		if listed := world.list(t, spec(issue)); len(listed.Items) != 1 || listed.Items[0].Kind != kind || listed.Items[0].Slug != "spec" || listed.Items[0].Markdown != nil {
			t.Errorf("a %s at the slug of the spec: %+v, want its row, its kind and no markdown", kind, listed)
		}
	}
}

// Where the text of one document cannot be read, the list that asks for texts is refused whole: no row
// comes back as a document that has no text.
func TestAListThatAsksForATextThatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	for fault, corrupt := range map[string]func(context.Context, *store.Store, string) error{
		"outside the schema":     docs.OutsideSchemaCorruptionsForTest[0].Corrupt,
		"a broken block pointer": docs.AppendTaskWithNoRoleForTest,
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Settle: apitest.PastTheRun})
			issue := apitest.CreateArtifactIssue(t, handler)
			broken := testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, "broken.md", corrupt)
			for owner, total := range map[string]int{"issue=" + issue.Key: 2, "issue=" + issue.Key + "&slug=broken-md": 1, "project=TEST": 2, "ids=" + broken.ID: 1} {
				for _, include := range []string{"text", "blocks"} {
					requireTextRefused(t, handler, owner+"&include="+include)
				}
				answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts?"+owner, nil, "alice")
				listed := apitest.DecodeBody[artifactsListed](t, answer)
				if answer.Code != http.StatusOK || listed.Total != total || !slices.ContainsFunc(listed.Items, func(item listedArtifact) bool { return item.ID == broken.ID }) {
					t.Errorf("%s: answered %d %s, want the row of the document", owner, answer.Code, answer.Body.String())
				}
			}
		})
	}
}

// The blocks of a version that breaks a block's pointer rule are refused at a past time as they are now.
func TestAListOfBlocksAtAPastTimeRefusesABrokenBlockPointer(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	apitest.SeedExec(t, world.database, "a version whose task names no role", `update artifact_versions set markdown = $2 where artifact_id = $1`,
		world.guide, ":::plan_task{#t1 needs=\"dispatch://TEST-1\"}\nDo it.\n:::\n")
	cut := databaseTime(t, world.database)
	for _, owner := range []string{"project=TEST", "ids=" + world.guide} {
		requireTextRefused(t, world.handler, owner+"&include=blocks&as_of="+cut)
	}
}

func requireTextRefused(t *testing.T, handler http.Handler, query string) {
	t.Helper()
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts?"+query, nil, "alice")
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusConflict || code != "DOC_SCHEMA" {
		t.Errorf("%s: answered %d %s, want 409 DOC_SCHEMA", query, answer.Code, answer.Body.String())
	}
}

func databaseTime(t *testing.T, database *store.Store) string {
	t.Helper()
	var now string
	if err := database.Pool.QueryRow(t.Context(), `select to_char(clock_timestamp() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	return now
}

// At a past time the list answers what stood then, and refuses each form that it does not serve there.
func TestTheListOfArtifactsAtAPastTime(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	cut := databaseTime(t, world.database)
	apitest.UploadDocument(t, world.handler, "/api/v1/projects/TEST", "later.md", "# Later\n")
	for _, name := range []string{"log.txt", "later.txt"} {
		apitest.RequireTaken(t, "a later "+name, apitest.MultipartRequest(t, world.handler, "/api/v2/agents/"+artifactsSession+"/artifacts",
			map[string]string{"name": name}, name, "text/plain", []byte("later"), "alice"), http.StatusCreated)
	}
	laterIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, world.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "Filed after the cut", "force": true}, "alice")).Key
	apitest.CreateTestProject(t, world.handler, "LATER")
	for query, slugs := range map[string][]string{
		"issue=" + world.issue:                          {"spec", "plan-md", "photo-png"},
		"issue=" + world.issue + "&include=blocks":      {"spec", "plan-md", "photo-png"},
		"project=TEST":                                  {"spec", "spec", "plan-md", "guide-md", "photo-png"},
		"project=TEST&issue=none":                       {"guide-md"},
		"ids=" + world.guide + "," + world.spec:         {"spec", "guide-md"},
		"project=TEST&issue_specs=false&slug=guide.md":  {"guide-md"},
		"agent=" + artifactsSession + "&slug=log-txt":   {"log-txt"},
		"agent=" + artifactsSession + "&slug=later-txt": {},
	} {
		if listed := world.list(t, query+"&as_of="+cut); !slices.Equal(listed.slugs(), slugs) || listed.Total != len(slugs) {
			t.Errorf("%s at the cut: answered %q of %d, want %q", query, listed.slugs(), listed.Total, slugs)
		}
	}
	for query, missing := range map[string]string{"issue=" + laterIssue: "ISSUE_NOT_FOUND", "project=LATER": "PROJECT_NOT_FOUND"} {
		if listed := world.list(t, query); listed.Items == nil {
			t.Errorf("%s now: answered %+v, want a list", query, listed)
		}
		apitest.RequireRefused(t, apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+query+"&as_of="+cut, nil, "alice"), http.StatusNotFound, missing)
	}
	file := "agent=" + artifactsSession + "&slug=log-txt"
	if then, now := world.list(t, file+"&as_of="+cut).Items[0], world.list(t, file).Items[0]; then.VersionCount != 1 || now.VersionCount != 2 {
		t.Errorf("the conversation's file has %d versions at the cut and %d now, want 1 and 2", then.VersionCount, now.VersionCount)
	}
	for _, query := range []string{
		"issue=" + world.issue + "&include=text", "project=TEST&reference=guide.md", "ids=" + world.guide + "&include=text", "agent=" + artifactsSession,
		"source=artifact:" + world.guide, "source=artifact:" + world.guide + "&include=questions", "ids=" + world.guide + "&include=questions",
	} {
		answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+query+"&as_of="+cut, nil, "alice")
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "AS_OF_NOT_SERVED" {
			t.Errorf("%s at the cut: answered %d %s, want 400 AS_OF_NOT_SERVED", query, answer.Code, answer.Body.String())
		}
	}
}

const accessProject, accessIssue = "HUSH", "HUSH-1"

type artifactListAccess struct {
	reader, writer http.Handler
	database       *store.Store
	commits        *storetest.CommitBetweenReads
	deps           core.Deps
}

func newArtifactListAccess(t *testing.T, marker string) artifactListAccess {
	t.Helper()
	database, memory := storetest.Open(t), filestest.NewMemory()
	world := artifactListAccess{database: database, commits: storetest.NewCommitBetweenReads(marker)}
	world.reader, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Store: storetest.TracedStore(t, database, world.commits), Files: memory})
	world.writer, _, world.deps = testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, Store: database, Files: memory})
	apitest.CreateTestProject(t, world.writer, accessProject)
	if made := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, world.writer, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": accessProject, "title": "Release checklist"}, "alice")); made.Key != accessIssue {
		t.Fatalf("the project's first issue is %s, want %s", made.Key, accessIssue)
	}
	apitest.SeedSession(t, database, artifactsSession, accessProject)
	return world
}

func (world artifactListAccess) upload(t *testing.T, owner, name, mediaType, content string) string {
	t.Helper()
	stored := apitest.MultipartRequest(t, world.writer, "/api/v2/"+owner+"/artifacts", map[string]string{"name": name}, name, mediaType, []byte(content), "alice")
	apitest.RequireTaken(t, "the upload of "+name, stored, http.StatusCreated)
	return apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, stored).Artifact.ID
}

func (world artifactListAccess) during(t *testing.T, target string, change func()) (bob, owner *httptest.ResponseRecorder) {
	t.Helper()
	world.commits.Arm(func() {
		change()
		testserver.MakeProjectPrivate(t, world.database, world.deps, accessProject)
	})
	bob = apitest.DispatchRequest(t, world.reader, http.MethodGet, target, nil, "bob")
	if !world.commits.Fired() {
		t.Fatalf("GET %s ran none of the statements that the change waits for", target)
	}
	return bob, apitest.DispatchRequest(t, world.reader, http.MethodGet, target, nil, "alice")
}

func TestTheListOfArtifactsByWhoMaySeeThem(t *testing.T) {
	t.Parallel()
	const late = "late.txt"
	for _, list := range []struct{ target, owner, missing string }{
		{"/api/v2/artifacts?project=" + accessProject, "projects/" + accessProject, "PROJECT_NOT_FOUND"},
		{"/api/v2/artifacts?issue=" + accessIssue, "issues/" + accessIssue, "ISSUE_NOT_FOUND"},
		{"/api/v2/artifacts?agent=" + artifactsSession, "agents/" + artifactsSession, ""},
		{"/api/v2/artifacts?ids=", "", ""},
		{"/api/v2/projects/" + accessProject + "/artifacts", "projects/" + accessProject, "PROJECT_NOT_FOUND"},
		{"/api/v2/issues/" + accessIssue + "/artifacts", "issues/" + accessIssue, "ISSUE_NOT_FOUND"},
		{"/api/v2/agents/" + artifactsSession + "/artifacts", "agents/" + artifactsSession, ""},
	} {
		t.Run(list.target, func(t *testing.T) {
			t.Parallel()
			world := newArtifactListAccess(t, access.Marker+"VisibleProjectsSQL")
			target, change := list.target, func() { world.upload(t, list.owner, late, "text/plain", "log") }
			if list.owner == "" {
				held := world.upload(t, "projects/"+accessProject, "early.txt", "text/plain", "log")
				target += held
				change = func() {
					apitest.SeedExec(t, world.database, "a new name for the file", `update artifacts set name = $2 where id = $1`, held, late)
				}
			}
			bob, owner := world.during(t, target, change)
			if strings.Contains(bob.Body.String(), late) {
				t.Errorf("Bob is answered %d %s, want no row named late.txt", bob.Code, bob.Body.String())
			}
			if list.missing != "" {
				apitest.RequireRefused(t, bob, http.StatusNotFound, list.missing)
			} else {
				apitest.RequireTaken(t, "the list", bob, http.StatusOK)
			}
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), late) {
				t.Errorf("the project's owner is answered %d %s, want the new row", owner.Code, owner.Body.String())
			}
		})
	}
}

// A right that ends between two pages is gone on the second one, with the text that the page would hold.
func TestASecondPageIsReadByWhoMaySeeItThen(t *testing.T) {
	t.Parallel()
	const words = "The gate opens at nine."
	for _, list := range []struct{ owner, missing string }{
		{"project=" + accessProject, "PROJECT_NOT_FOUND"},
		{"issue=" + accessIssue, "ISSUE_NOT_FOUND"},
		{"ids=", ""},
	} {
		t.Run(list.owner, func(t *testing.T) {
			t.Parallel()
			world := newArtifactListAccess(t, "no statement")
			first := world.upload(t, "issues/"+accessIssue, "first.md", "text/markdown", "# First\n")
			second := world.upload(t, "issues/"+accessIssue, "second.md", "text/markdown", "# Second\n\n"+words+"\n")
			target := "/api/v2/artifacts?include=text,blocks&limit=1&" + list.owner
			if list.missing == "" {
				target += first + "," + second
			}
			var next string
			for page := apitest.DispatchRequest(t, world.reader, http.MethodGet, target, nil, "bob"); ; page = apitest.DispatchRequest(t, world.reader, http.MethodGet, next, nil, "bob") {
				apitest.RequireTaken(t, "a page while Bob may read it", page, http.StatusOK)
				listed := apitest.DecodeBody[artifactsListed](t, page)
				if listed.Next == nil {
					t.Fatalf("the list ended before the second document: %s", page.Body.String())
				}
				next = *listed.Next
				if listed.Items[0].ID == first {
					break
				}
			}
			testserver.MakeProjectPrivate(t, world.database, world.deps, accessProject)
			bob := apitest.DispatchRequest(t, world.reader, http.MethodGet, next, nil, "bob")
			if strings.Contains(bob.Body.String(), words) || strings.Contains(bob.Body.String(), "second") {
				t.Errorf("Bob is answered %d %s, want nothing of the second document", bob.Code, bob.Body.String())
			}
			if list.missing != "" {
				apitest.RequireRefused(t, bob, http.StatusNotFound, list.missing)
			} else if listed := apitest.DecodeBody[artifactsListed](t, bob); bob.Code != http.StatusOK || listed.Total != 0 || len(listed.Items) != 0 || listed.Next != nil {
				t.Errorf("Bob is answered %d %s, want the empty list", bob.Code, bob.Body.String())
			}
			if owner := apitest.DispatchRequest(t, world.reader, http.MethodGet, next, nil, "alice"); owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), words) {
				t.Errorf("the project's owner is answered %d %s, want the second document with its text", owner.Code, owner.Body.String())
			}
		})
	}
}
