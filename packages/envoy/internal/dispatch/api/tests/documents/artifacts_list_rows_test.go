//go:build testhooks

package documents_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const rowsOfAPage = "order by (artifacts.created_at) asc, (artifacts.id) asc limit"

func (world artifactListAccess) edit(t *testing.T, id, markdown, token string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, world.writer, http.MethodPost, "/api/v2/artifacts/"+id+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": markdown}}, "precondition": map[string]string{"document": token},
	}, "alice")
}

// An edit that lands after the rows of the page are read is in the row whole or not at all: the text, its
// blocks, its token and its version are those of one text, and the token is taken for an edit of it.
func TestAListedTextItsBlocksItsTokenAndItsVersionAreOfOneText(t *testing.T) {
	t.Parallel()
	const words = "The gate opens at nine."
	for _, owner := range []string{"project=" + accessProject + "&slug=notes-md", "issue=" + accessIssue, "ids="} {
		for _, asks := range []string{"0", "1"} {
			t.Run(owner+" "+asks, func(t *testing.T) {
				t.Parallel()
				world := newArtifactListAccess(t, rowsOfAPage)
				notes := world.upload(t, "issues/"+accessIssue, "notes.md", "text/markdown", "# Notes\n")
				target := "/api/v2/artifacts?include=text,blocks&" + owner
				if strings.HasSuffix(target, "ids=") {
					target += notes
				}
				read := func(address string) *httptest.ResponseRecorder {
					request := apitest.NewDispatchRequest(t, http.MethodGet, address, nil, "alice")
					request.Header.Set("Dispatch-Asks", asks)
					answer := httptest.NewRecorder()
					world.reader.ServeHTTP(answer, request)
					apitest.RequireTaken(t, "GET "+address, answer, http.StatusOK)
					return answer
				}
				var token string
				world.commits.Arm(func() {
					was := apitest.ReadDocumentPrecondition(t, world.writer, notes)
					apitest.RequireTaken(t, "the edit in between", world.edit(t, notes, words, was.Token), http.StatusOK)
				})
				listed := apitest.DecodeBody[artifactsListed](t, read(target))
				if !world.commits.Fired() {
					t.Fatalf("GET %s ran no statement that holds %q", target, rowsOfAPage)
				}
				at := slices.IndexFunc(listed.Items, func(item listedArtifact) bool { return item.ID == notes })
				if at < 0 {
					t.Fatalf("GET %s: answered %+v, want the notes", target, listed)
				}
				row, alone := listed.Items[at], apitest.DecodeBody[listedArtifact](t, read("/api/v2/artifacts/"+notes+"?include=text,blocks"))
				if row.Markdown == nil || !strings.Contains(*row.Markdown, words) || *row.Markdown != *alone.Markdown || *row.Token != *alone.Token ||
					*row.Unsettled != *alone.Unsettled || *row.Version != *alone.Version || string(*row.Blocks) != string(*alone.Blocks) {
					t.Errorf("GET %s: the row is %+v, want the text, the blocks, the token and the version of the one document: %+v", target, row, alone)
				}
				token = *row.Token
				apitest.RequireTaken(t, "an edit with the row's token", world.edit(t, notes, "One more.", token), http.StatusOK)
				apitest.RequireRefused(t, world.edit(t, notes, "Too late.", token), http.StatusConflict, "PRECONDITION_FAILED")
			})
		}
	}
}

// A document that leaves after the rows of the page are read does not fail the page. One whose row is gone
// has an empty text, and one that is marked deleted keeps its text.
func TestADocumentThatLeavesWhileAPageIsReadDoesNotFailThePage(t *testing.T) {
	t.Parallel()
	for _, gone := range []struct {
		name string
		text string
		make func(t *testing.T, world artifactListAccess) string
		end  func(t *testing.T, world artifactListAccess, id string)
	}{
		{"removed", "", func(t *testing.T, world artifactListAccess) string {
			return apitest.EmptyDocument(t, world.writer, accessIssue, "leaves.md").ID
		}, func(t *testing.T, world artifactListAccess, id string) { apitest.RemovedDocument(t, world.writer, id) }},
		{"marked deleted", "# Leaves\n", func(t *testing.T, world artifactListAccess) string {
			return world.upload(t, "issues/"+accessIssue, "leaves.md", "text/markdown", "# Leaves\n")
		}, func(t *testing.T, world artifactListAccess, id string) { apitest.MarkDeleted(t, world.database, id, 1) }},
	} {
		for _, form := range []struct {
			include string
			past    bool
		}{{"text", false}, {"text,blocks", false}, {"blocks", false}, {"blocks", true}} {
			include := form.include
			t.Run(fmt.Sprintf("%s %s past %t", gone.name, include, form.past), func(t *testing.T) {
				t.Parallel()
				world := newArtifactListAccess(t, rowsOfAPage)
				leaves := gone.make(t, world)
				stays := world.upload(t, "issues/"+accessIssue, "stays.md", "text/markdown", "# Stays\n")
				target := "/api/v2/artifacts?ids=" + leaves + "," + stays + "&include=" + include
				if form.past {
					target += "&as_of=" + databaseTime(t, world.database)
				}
				world.commits.Arm(func() { gone.end(t, world, leaves) })
				answer := apitest.DispatchRequest(t, world.reader, http.MethodGet, target, nil, "alice")
				apitest.RequireTaken(t, "the page", answer, http.StatusOK)
				listed := apitest.DecodeBody[artifactsListed](t, answer)
				if !world.commits.Fired() || listed.Total != 2 || !slices.Equal(listed.slugs(), []string{"leaves-md", "stays-md"}) {
					t.Fatalf("GET %s: answered %s, want both rows", target, answer.Body.String())
				}
				if include == "blocks" {
					if listed.Items[0].Blocks == nil || listed.Items[1].Blocks == nil || !strings.Contains(string(*listed.Items[1].Blocks), `"heading"`) {
						t.Errorf("GET %s: answered %s, want the blocks of each", target, answer.Body.String())
					}
				} else if listed.Items[0].Markdown == nil || *listed.Items[0].Markdown != gone.text || listed.Items[1].Markdown == nil || *listed.Items[1].Markdown != "# Stays\n" {
					t.Errorf("GET %s: answered %s, want the texts %q and %q", target, answer.Body.String(), gone.text, "# Stays\n")
				}
			})
		}
	}
}

// An id that is shortened, malformed or empty, that no artifact has, or whose artifact the caller may not
// see is left out, and nothing in the answer says which of these it was.
func TestAnIDThatNamesNothingToReadIsLeftOutOfTheList(t *testing.T) {
	t.Parallel()
	const open = "OPEN"
	world := newArtifactListAccess(t, "no statement")
	apitest.CreateTestProject(t, world.writer, open)
	good := world.upload(t, "projects/"+open, "good.md", "text/markdown", "# Good\n")
	other := world.upload(t, "projects/"+open, "other.md", "text/markdown", "# Other\n")
	hidden := world.upload(t, "projects/"+accessProject, "hidden.md", "text/markdown", "# Hidden\n")
	testserver.MakeProjectPrivate(t, world.database, world.deps, accessProject)
	read := func(ids ...string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, world.reader, http.MethodGet, "/api/v2/artifacts?include=text&ids="+strings.Join(ids, ","), nil, "bob")
	}
	alone := read(good)
	apitest.RequireTaken(t, "the good id alone", alone, http.StatusOK)
	if listed := apitest.DecodeBody[artifactsListed](t, alone); listed.Total != 1 || !slices.Equal(listed.slugs(), []string{"good-md"}) {
		t.Fatalf("the good id alone answered %s, want its one row", alone.Body.String())
	}
	for name, left := range map[string][]string{
		"shortened": {other[:8]}, "malformed": {"no-id"}, "in another form": {"{" + other + "}", "urn:uuid:" + other, strings.ReplaceAll(other, "-", "")}, "empty": {""}, "missing": {uuid.NewString()}, "hidden": {hidden},
		"each of them": {other[:8], "no-id", "", uuid.NewString(), hidden},
	} {
		answer := read(append([]string{good}, left...)...)
		if answer.Code != http.StatusOK || answer.Body.String() != alone.Body.String() || answer.Header().Get("ETag") != alone.Header().Get("ETag") ||
			!slices.Equal(slices.Sorted(maps.Keys(answer.Header())), slices.Sorted(maps.Keys(alone.Header()))) {
			t.Errorf("the good id beside one that is %s answered %d %v %s, want the answer of the good id alone: %v %s",
				name, answer.Code, answer.Header(), answer.Body.String(), alone.Header(), alone.Body.String())
		}
	}
}

// A read by name that asks for deleted documents tells a deleted or a retired document from none, now and
// at a past time.
func TestAListByNameTellsADeletedAndARetiredDocument(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	before := databaseTime(t, world.database)
	apitest.MarkDeleted(t, world.database, world.guide, 1)
	apitest.SeedExec(t, world.database, "retire the plan",
		`insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1, clock_timestamp(), clock_timestamp())`, world.plan)
	after := databaseTime(t, world.database)
	guide, plan := "project=TEST&issue=none&include_deleted=true&slug=", "issue="+world.issue+"&include_deleted=true&slug="
	for _, at := range []struct {
		as               string
		deleted, retired bool
	}{{"", true, true}, {"&as_of=" + after, true, true}, {"&as_of=" + before, false, false}} {
		for _, name := range []string{"guide-md", "guide.md"} {
			listed := world.list(t, guide+name+at.as)
			if len(listed.Items) != 1 || listed.Items[0].ID != world.guide || (listed.Items[0].DeletedAt != nil) != at.deleted ||
				at.deleted && (listed.Items[0].DeletedBy == nil || listed.Items[0].DeletedBy.Kind != "user" || listed.Items[0].DeletedBy.ID != "alice") {
				t.Errorf("%s%s: answered %+v, want the guide, deleted: %t", name, at.as, listed, at.deleted)
			}
		}
		if listed := world.list(t, plan+"plan-md"+at.as); len(listed.Items) != 1 || listed.Items[0].ID != world.plan || listed.Items[0].Retired != at.retired {
			t.Errorf("plan-md%s: answered %+v, want the plan, retired: %t", at.as, listed, at.retired)
		}
	}
	if listed := world.list(t, plan+"plan.md"); len(listed.Items) != 0 {
		t.Errorf("the file name of the retired plan: answered %+v, want none", listed)
	}
	if listed := world.list(t, "project=TEST&issue=none&slug=guide-md"); len(listed.Items) != 0 {
		t.Errorf("the deleted guide without include_deleted: answered %+v, want none", listed)
	}
}

// Each page at a past time names that time, a page that next names too. A page that holds a document names
// what the past does not show of its blocks, and the page of an image alone leaves nothing out.
func TestEachPageOfAListAtAPastTimeNamesTheTime(t *testing.T) {
	t.Parallel()
	world := newArtifactsWorld(t)
	cut := databaseTime(t, world.database)
	target, pages := "/api/v2/artifacts?project=TEST&include=blocks&limit=2&as_of="+url.QueryEscape(cut), 0
	for target != "" {
		answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, "the page "+target, answer, http.StatusOK)
		pages++
		listed := apitest.DecodeBody[artifactsListed](t, answer)
		holdsText := slices.ContainsFunc(listed.Items, func(row listedArtifact) bool { return row.Blocks != nil })
		if answer.Header().Get("Dispatch-As-Of") == "" || strings.Contains(answer.Header().Get("Dispatch-As-Of-Absent"), "/items/") != holdsText {
			t.Errorf("GET %s: the page of %q has the headers %v, want Dispatch-As-Of, and the pointers that it leaves out: %t", target, listed.slugs(), answer.Header(), holdsText)
		}
		target = ""
		if next := listed.Next; next != nil {
			if target = *next; !strings.HasPrefix(target, "/api/v2/artifacts?") {
				t.Fatalf("next is %q, want a path from the root", target)
			}
		}
	}
	if pages != 3 {
		t.Errorf("five documents, two to a page, came on %d pages, want 3", pages)
	}
}
