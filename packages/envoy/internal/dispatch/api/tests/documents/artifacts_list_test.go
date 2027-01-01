//go:build testhooks

package documents_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type listedArtifact struct {
	ID, Slug, Kind, Name string
	IssueKey             string           `json:"issue_key"`
	Primary              bool             `json:"primary"`
	VersionCount         int              `json:"version_count"`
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
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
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
		{"ids=no-id," + world.guide, []string{"guide-md"}, 1},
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

// The next address of each list names its owner, its filters and its order, so a reader that sends each
// one as it stands reads the whole list. A page_token is refused at the list of another owner.
func TestTheListOfEachOwnerIsReadWholeByItsNextAddresses(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	tokens := map[string]string{}
	for _, owner := range []string{"issue=" + world.issue, "project=TEST", "ids=" + strings.Join([]string{world.plan, world.guide, world.photo}, ",")} {
		for _, form := range []string{"", "&sort=-created_at", "&include=text", "&include_deleted=true"} {
			whole := world.list(t, owner+form)
			if whole.Next != nil || len(whole.Items) < 3 {
				t.Fatalf("%s: one page holds %q and names the next one %v, want three rows or more and no next", owner+form, whole.slugs(), whole.Next)
			}
			var read []string
			target := "/api/v2/artifacts?" + owner + form + "&limit=1"
			for range whole.Items {
				answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
				apitest.RequireTaken(t, target, answer, http.StatusOK)
				page := apitest.DecodeBody[artifactsListed](t, answer)
				read = append(read, page.slugs()...)
				if page.Total != whole.Total || (page.Next == nil) != (len(read) == len(whole.Items)) {
					t.Fatalf("%s: answered %q of %d and the next page %v after %d of %d rows", target, page.slugs(), page.Total, page.Next, len(read), len(whole.Items))
				}
				if page.Next != nil {
					target = *page.Next
				}
			}
			if !slices.Equal(read, whole.slugs()) {
				t.Errorf("%s: the pages hold %q, want %q", owner+form, read, whole.slugs())
			}
			if form == "" {
				_, tokens[owner], _ = strings.Cut(target, "page_token=")
			}
		}
	}
	for owner, token := range tokens {
		for other := range tokens {
			if other == owner {
				continue
			}
			answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+other+"&page_token="+token, nil, "alice")
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "PAGE_TOKEN_FILTERS" {
				t.Errorf("%s with the page_token of %s: answered %d %s, want 400 PAGE_TOKEN_FILTERS", other, owner, answer.Code, answer.Body.String())
			}
		}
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
		{"", http.StatusBadRequest, "INVALID_QUERY", []string{"issue", "project", "agent", "ids"}},
		{"issue=" + world.issue + "&project=TEST", http.StatusBadRequest, "INVALID_QUERY", []string{"issue and project"}},
		{"issue=none", http.StatusBadRequest, "INVALID_QUERY", []string{"issue=none", "project"}},
		{"issue=none&project=TEST&ids=" + world.guide, http.StatusBadRequest, "INVALID_QUERY", []string{"issue=none"}},
		{"issue=", http.StatusBadRequest, "INVALID_QUERY", []string{"issue"}},
		{"ids=", http.StatusBadRequest, "INVALID_QUERY", []string{"ids"}},
		{"ids=" + world.guide + ",", http.StatusBadRequest, "INVALID_QUERY", []string{"empty id"}},
		{"ids=" + world.guide + "&slug=guide-md", http.StatusBadRequest, "INVALID_QUERY", []string{"slug", "ids"}},
		{"agent=" + artifactsSession + "&include=text", http.StatusBadRequest, "INVALID_QUERY", []string{"include", "agent"}},
		{"issue=" + world.issue + "&reference=plan.md", http.StatusBadRequest, "INVALID_QUERY", []string{"reference", "project"}},
		{"issue=" + world.issue + "&issue_specs=false", http.StatusBadRequest, "INVALID_QUERY", []string{"issue_specs", "project"}},
		{"project=TEST&offset=1", http.StatusBadRequest, "QUERY_KEY_UNKNOWN", []string{"offset"}},
		{"project=TEST&limit=201", http.StatusBadRequest, "INVALID_LIMIT", []string{"200"}},
		{"project=TEST&limit=21&include=text", http.StatusBadRequest, "INVALID_LIMIT", []string{"20"}},
		{"project=TEST&limit=-1", http.StatusBadRequest, "INVALID_LIMIT", nil},
		{"issue=TEST-9999", http.StatusNotFound, "ISSUE_NOT_FOUND", nil},
		{"project=NOSUCH", http.StatusNotFound, "PROJECT_NOT_FOUND", nil},
		{"project=TEST&sort=name", http.StatusBadRequest, "INVALID_QUERY", []string{"sort", "created_at"}},
		{"project=TEST&page_token=no-token", http.StatusBadRequest, "PAGE_TOKEN_INVALID", []string{"page_token"}},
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateArtifactIssue(t, handler)
	broken := testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, "broken.md", docs.OutsideSchemaCorruptionsForTest[0].Corrupt)
	for owner, total := range map[string]int{"issue=" + issue.Key: 2, "issue=" + issue.Key + "&slug=broken-md": 1, "project=TEST": 2, "ids=" + broken.ID: 1} {
		for _, include := range []string{"text", "blocks"} {
			query := owner + "&include=" + include
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts?"+query, nil, "alice")
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusConflict || code != "DOC_SCHEMA" {
				t.Errorf("%s: answered %d %s, want 409 DOC_SCHEMA", query, answer.Code, answer.Body.String())
			}
		}
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts?"+owner, nil, "alice")
		listed := apitest.DecodeBody[artifactsListed](t, answer)
		if answer.Code != http.StatusOK || listed.Total != total || !slices.ContainsFunc(listed.Items, func(item listedArtifact) bool { return item.ID == broken.ID }) {
			t.Errorf("%s: answered %d %s, want the row of the document", owner, answer.Code, answer.Body.String())
		}
	}
}

// At a past time the list answers what stood then, and refuses each form that it does not serve there.
func TestTheListOfArtifactsAtAPastTime(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	var cut string
	if err := world.database.Pool.QueryRow(t.Context(), `select to_char(clock_timestamp() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&cut); err != nil {
		t.Fatalf("read the time of the cut: %v", err)
	}
	apitest.UploadDocument(t, world.handler, "/api/v1/projects/TEST", "later.md", "# Later\n")
	for _, name := range []string{"log.txt", "later.txt"} {
		apitest.RequireTaken(t, "a later "+name, apitest.MultipartRequest(t, world.handler, "/api/v2/agents/"+artifactsSession+"/artifacts",
			map[string]string{"name": name}, name, "text/plain", []byte("later"), "alice"), http.StatusCreated)
	}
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
	file := "agent=" + artifactsSession + "&slug=log-txt"
	if then, now := world.list(t, file+"&as_of="+cut).Items[0], world.list(t, file).Items[0]; then.VersionCount != 1 || now.VersionCount != 2 {
		t.Errorf("the conversation's file has %d versions at the cut and %d now, want 1 and 2", then.VersionCount, now.VersionCount)
	}
	for _, query := range []string{
		"issue=" + world.issue + "&include=text", "project=TEST&reference=guide.md", "ids=" + world.guide + "&include=text", "agent=" + artifactsSession,
	} {
		answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, "/api/v2/artifacts?"+query+"&as_of="+cut, nil, "alice")
		if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "AS_OF_NOT_SERVED" {
			t.Errorf("%s at the cut: answered %d %s, want 400 AS_OF_NOT_SERVED", query, answer.Code, answer.Body.String())
		}
	}
}

const turningProject, turningIssue = "HUSH", "HUSH-1"

// turningPrivate is a public project that an armed request of reader finds private after the first
// statement which holds the marker.
type turningPrivate struct {
	reader, writer http.Handler
	database       *store.Store
	commits        *storetest.CommitBetweenReads
	deps           core.Deps
}

func newTurningPrivate(t *testing.T, marker string) turningPrivate {
	t.Helper()
	database, memory := storetest.Open(t), filestest.NewMemory()
	world := turningPrivate{database: database, commits: storetest.NewCommitBetweenReads(marker)}
	world.reader, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, world.commits), Files: memory})
	world.writer, _, world.deps = testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Files: memory})
	apitest.CreateTestProject(t, world.writer, turningProject)
	if made := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, world.writer, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": turningProject, "title": "Release checklist"}, "alice")); made.Key != turningIssue {
		t.Fatalf("the project's first issue is %s, want %s", made.Key, turningIssue)
	}
	apitest.SeedSession(t, database, artifactsSession, turningProject)
	return world
}

func (world turningPrivate) upload(t *testing.T, owner, name, mediaType, content string) string {
	t.Helper()
	stored := apitest.MultipartRequest(t, world.writer, "/api/v2/"+owner+"/artifacts", map[string]string{"name": name}, name, mediaType, []byte(content), "alice")
	apitest.RequireTaken(t, "the upload of "+name, stored, http.StatusCreated)
	return apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, stored).Artifact.ID
}

// readAsItTurns is the answer to Bob, who loses the project while change and the project's new
// visibility land, and then the one to its owner.
func (world turningPrivate) readAsItTurns(t *testing.T, target string, change func()) (bob, owner *httptest.ResponseRecorder) {
	t.Helper()
	world.commits.Arm(func() {
		change()
		testserver.MakeProjectPrivate(t, world.database, world.deps, turningProject)
	})
	bob = apitest.DispatchRequest(t, world.reader, http.MethodGet, target, nil, "bob")
	if !world.commits.Fired() {
		t.Fatal("the project did not turn private during the request")
	}
	return bob, apitest.DispatchRequest(t, world.reader, http.MethodGet, target, nil, "alice")
}

func TestTheListOfArtifactsDoesNotMixOldAccessWithNewArtifacts(t *testing.T) {
	t.Parallel()
	const late = "late.txt"
	for _, list := range []struct{ target, owner, missing string }{
		{"/api/v2/artifacts?project=" + turningProject, "projects/" + turningProject, "PROJECT_NOT_FOUND"},
		{"/api/v2/artifacts?issue=" + turningIssue, "issues/" + turningIssue, "ISSUE_NOT_FOUND"},
		{"/api/v2/artifacts?agent=" + artifactsSession, "agents/" + artifactsSession, ""},
		{"/api/v2/artifacts?ids=", "", ""},
		{"/api/v2/projects/" + turningProject + "/artifacts", "projects/" + turningProject, "PROJECT_NOT_FOUND"},
		{"/api/v2/issues/" + turningIssue + "/artifacts", "issues/" + turningIssue, "ISSUE_NOT_FOUND"},
		{"/api/v2/agents/" + artifactsSession + "/artifacts", "agents/" + artifactsSession, ""},
	} {
		t.Run(list.target, func(t *testing.T) {
			t.Parallel()
			world := newTurningPrivate(t, access.Marker+"VisibleProjectsSQL")
			target, change := list.target, func() { world.upload(t, list.owner, late, "text/plain", "log") }
			if list.owner == "" {
				held := world.upload(t, "projects/"+turningProject, "early.txt", "text/plain", "log")
				target += held
				change = func() {
					apitest.SeedExec(t, world.database, "a new name for the file", `update artifacts set name = $2 where id = $1`, held, late)
				}
			}
			bob, owner := world.readAsItTurns(t, target, change)
			if strings.Contains(bob.Body.String(), late) {
				t.Errorf("Bob reads what came as the project turned private: %d %s", bob.Code, bob.Body.String())
			}
			if list.missing != "" {
				apitest.RequireRefused(t, bob, http.StatusNotFound, list.missing)
			} else {
				apitest.RequireTaken(t, "the list", bob, http.StatusOK)
			}
			if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), late) {
				t.Errorf("the project's owner does not read the new row: %d %s", owner.Code, owner.Body.String())
			}
		})
	}
}

func TestADocumentWhoseTextIsReadAfterItsProjectTurnedPrivateLeavesTheList(t *testing.T) {
	t.Parallel()
	const words = "The gate opens at nine."
	for _, target := range []string{
		"/api/v2/artifacts?include=text&project=" + turningProject,
		"/api/v2/artifacts?include=blocks&project=" + turningProject,
		"/api/v2/artifacts?include=text,blocks&issue=" + turningIssue,
		"/api/v2/artifacts?include=text&ids=",
		"/api/v2/projects/" + turningProject + "/artifacts?include=text",
		"/api/v2/issues/" + turningIssue + "/artifacts?include=text",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			world := newTurningPrivate(t, "order by created_at, id limit")
			notes := world.upload(t, "issues/"+turningIssue, "notes.md", "text/markdown", "# Notes\n")
			if strings.HasSuffix(target, "ids=") {
				target += notes
			}
			bob, owner := world.readAsItTurns(t, target, func() {
				apitest.RequireTaken(t, "the new words", apitest.DispatchRequest(t, world.writer, http.MethodPost, "/api/v2/artifacts/"+notes+"/edits",
					map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": words}}}, "alice"), http.StatusOK)
			})
			apitest.RequireTaken(t, "the list", bob, http.StatusOK)
			if listed := apitest.DecodeBody[artifactsListed](t, bob); listed.Total != 0 || len(listed.Items) != 0 || strings.Contains(bob.Body.String(), words) {
				t.Errorf("Bob reads a document whose text was read after its project turned private: %s", bob.Body.String())
			}
			listed := apitest.DecodeBody[artifactsListed](t, owner)
			if listed.Total == 0 || len(listed.Items) != listed.Total || strings.Contains(target, "text") != strings.Contains(owner.Body.String(), words) {
				t.Errorf("the project's owner reads %d %s, want the document with its new words", owner.Code, owner.Body.String())
			}
		})
	}
}
