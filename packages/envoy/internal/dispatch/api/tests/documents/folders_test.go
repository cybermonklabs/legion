//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type folderRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	issue    model.Issue
}

func newFolderRig(t *testing.T) folderRig {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	return folderRig{t: t, handler: handler, database: database, issue: apitest.CreateArtifactIssue(t, handler)}
}

func (f folderRig) send(method, target string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	return apitest.DispatchRequest(f.t, f.handler, method, target, body, "alice")
}

func (f folderRig) make(issue, name string, parent *string) documents.FolderV2 {
	f.t.Helper()
	body := map[string]any{"issue": issue, "name": name}
	if parent != nil {
		body["parent_id"] = *parent
	}
	answer := f.send(http.MethodPost, "/api/v2/folders", body)
	if answer.Code != http.StatusCreated {
		f.t.Fatalf("make folder %q in %s: %d %s, want 201", name, issue, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[documents.FolderV2](f.t, answer)
}

func (f folderRig) patch(id string, body map[string]any) documents.FolderV2 {
	f.t.Helper()
	answer := f.send(http.MethodPatch, "/api/v2/folders/"+id, body)
	if answer.Code != http.StatusOK {
		f.t.Fatalf("PATCH folder %s with %v: %d %s, want 200", id, body, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[documents.FolderV2](f.t, answer)
}

func (f folderRig) remove(id string) documents.FolderRemovalV2 {
	f.t.Helper()
	answer := f.send(http.MethodDelete, "/api/v2/folders/"+id, nil)
	if answer.Code != http.StatusOK {
		f.t.Fatalf("DELETE folder %s: %d %s, want 200", id, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[documents.FolderRemovalV2](f.t, answer)
}

func (f folderRig) place(document string, folder *string) documents.ArtifactFolderV2 {
	f.t.Helper()
	answer := f.send(http.MethodPut, "/api/v2/artifacts/"+document+"/folder", map[string]any{"folder_id": folder})
	if answer.Code != http.StatusOK {
		f.t.Fatalf("file document %s in %v: %d %s, want 200", document, folder, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[documents.ArtifactFolderV2](f.t, answer)
}

func (f folderRig) list(issue string) map[string]documents.FolderV2 {
	f.t.Helper()
	answer := f.send(http.MethodGet, "/api/v2/folders?issue="+issue, nil)
	if answer.Code != http.StatusOK {
		f.t.Fatalf("GET the folders of %s: %d %s, want 200", issue, answer.Code, answer.Body.String())
	}
	page := apitest.DecodeBody[struct {
		Items []documents.FolderV2 `json:"items"`
		Total int                  `json:"total"`
	}](f.t, answer)
	if page.Total != len(page.Items) {
		f.t.Fatalf("GET the folders of %s: total %d beside %d items", issue, page.Total, len(page.Items))
	}
	listed := map[string]documents.FolderV2{}
	for _, folder := range page.Items {
		listed[folder.ID] = folder
	}
	return listed
}

func (f folderRig) folderOf(issue, document string) *string {
	f.t.Helper()
	for _, folder := range f.list(issue) {
		if slices.Contains(folder.Documents, document) {
			return &folder.ID
		}
	}
	return nil
}

func (f folderRig) upload(name, content string) model.Artifact {
	f.t.Helper()
	return apitest.UploadDocument(f.t, f.handler, "/api/v1/issues/"+f.issue.Key, name, content).Artifact
}

type folderEvent struct {
	Type    string
	Payload map[string]any
}

func (f folderRig) events(issue string) []folderEvent {
	f.t.Helper()
	rows, err := f.database.Pool.Query(f.t.Context(), `select type, payload from events
		where issue_key = $1 and (type like 'folder.%' or type = 'artifact.placed') order by seq`, issue)
	if err != nil {
		f.t.Fatalf("read the folder events of %s: %v", issue, err)
	}
	defer rows.Close()
	var read []folderEvent
	for rows.Next() {
		var event folderEvent
		var payload []byte
		if err := rows.Scan(&event.Type, &payload); err != nil {
			f.t.Fatalf("read a folder event of %s: %v", issue, err)
		}
		if err := json.Unmarshal(payload, &event.Payload); err != nil {
			f.t.Fatalf("decode a folder event of %s: %v", issue, err)
		}
		read = append(read, event)
	}
	return read
}

func (f folderRig) requireRefused(what string, answer *httptest.ResponseRecorder, status int, code apicode.Code, words ...string) {
	f.t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](f.t, answer)
	if answer.Code != status || refusal.Code != code.Name() {
		f.t.Errorf("%s: %d %s, want %d %s", what, answer.Code, answer.Body.String(), status, code.Name())
		return
	}
	for _, word := range words {
		if !strings.Contains(answer.Body.String(), word) {
			f.t.Errorf("%s: the refusal %s does not name %q", what, answer.Body.String(), word)
		}
	}
}

func parentOf(folder documents.FolderV2) string {
	if folder.ParentID == nil {
		return "the top"
	}
	return *folder.ParentID
}

func TestFoldersAreMadeRenamedNestedMovedAndDeletedThroughTheRoutes(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	key := f.issue.Key

	designs := f.make(key, "  Designs  ", nil)
	if designs.Name != "Designs" || designs.ParentID != nil || designs.IssueKey != key || designs.Project != "TEST" ||
		len(designs.Documents) != 0 || designs.CreatedBy.ID != "alice" || designs.CreatedAt.IsZero() {
		t.Fatalf("the made folder reads %+v, want Designs at the top of %s in TEST, made by alice, holding nothing", designs, key)
	}
	twin := f.make(key, "Designs", nil)
	if twin.ID == designs.ID {
		t.Fatalf("two folders named Designs share the id %s", twin.ID)
	}
	drafts := f.make(key, "Drafts", &designs.ID)
	if drafts.ParentID == nil || *drafts.ParentID != designs.ID {
		t.Fatalf("Drafts stands under %s, want Designs %s", parentOf(drafts), designs.ID)
	}

	renamed := f.patch(designs.ID, map[string]any{"name": "Design notes"})
	if renamed.Name != "Design notes" || renamed.ParentID != nil {
		t.Errorf("the renamed folder reads %+v, want Design notes at the top", renamed)
	}
	moved := f.patch(drafts.ID, map[string]any{"parent_id": twin.ID})
	if moved.ParentID == nil || *moved.ParentID != twin.ID || moved.Name != "Drafts" {
		t.Errorf("the moved folder reads %+v, want Drafts under %s", moved, twin.ID)
	}
	both := f.patch(drafts.ID, map[string]any{"name": "Old drafts", "parent_id": nil})
	if both.ParentID != nil || both.Name != "Old drafts" {
		t.Errorf("a rename and a move to the top read %+v, want Old drafts at the top", both)
	}
	before := len(f.events(key))
	for what, body := range map[string]map[string]any{
		"the same name":             {"name": "Old drafts"},
		"the same name, spaced out": {"name": " Old drafts "},
		"the same place":            {"parent_id": nil},
		"nothing":                   {},
	} {
		if same := f.patch(drafts.ID, body); same.Name != "Old drafts" || same.ParentID != nil {
			t.Errorf("a write of %s reads %+v, want the folder unchanged", what, same)
		}
	}
	if got := len(f.events(key)); got != before {
		t.Errorf("writes that changed nothing appended %d events, want none", got-before)
	}

	listed := f.list(key)
	if len(listed) != 3 || listed[designs.ID].Name != "Design notes" || listed[twin.ID].Name != "Designs" || listed[drafts.ID].Name != "Old drafts" {
		t.Errorf("GET /api/v2/folders?issue=%s lists %+v, want Design notes, Designs and Old drafts", key, listed)
	}
	if answer := f.send(http.MethodGet, "/api/v2/folders?issue="+key+"&limit=1&offset=1", nil); answer.Code != http.StatusOK ||
		!strings.Contains(answer.Body.String(), `"total":3`) || !strings.Contains(answer.Body.String(), twin.ID) {
		t.Errorf("the second page of one folder: %d %s, want the second folder made, %s, of a total of 3", answer.Code, answer.Body.String(), twin.ID)
	}

	removal := f.remove(twin.ID)
	if removal.Folder.ID != twin.ID || removal.ParentID != nil || len(removal.MovedFolders) != 0 || len(removal.MovedDocuments) != 0 {
		t.Errorf("the delete of an empty folder answers %+v, want the folder, no parent and nothing moved", removal)
	}
	if _, listed := f.list(key)[twin.ID]; listed {
		t.Errorf("the deleted folder %s is still listed", twin.ID)
	}
	f.requireRefused("a second delete of the folder", f.send(http.MethodDelete, "/api/v2/folders/"+twin.ID, nil),
		http.StatusNotFound, apicode.FolderNotFound)

	want := []string{"folder.created", "folder.created", "folder.created", "folder.renamed", "folder.moved",
		"folder.renamed", "folder.moved", "folder.removed"}
	got := f.events(key)
	types := make([]string, len(got))
	for index, event := range got {
		types[index] = event.Type
	}
	if !slices.Equal(types, want) {
		t.Fatalf("the issue's folder events are %v, want %v", types, want)
	}
	if folder, _ := got[3].Payload["folder"].(map[string]any); got[3].Payload["previous_name"] != "Designs" || folder["name"] != "Design notes" {
		t.Errorf("folder.renamed carries %v, want previous_name Designs and the folder named Design notes", got[3].Payload)
	}
	if got[4].Payload["previous_parent_id"] != designs.ID {
		t.Errorf("folder.moved carries %v, want previous_parent_id %s", got[4].Payload, designs.ID)
	}
	if got[6].Payload["previous_parent_id"] != twin.ID {
		t.Errorf("the move to the top carries %v, want previous_parent_id %s", got[6].Payload, twin.ID)
	}
	var notified int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type like 'folder.%' and notify`, key).Scan(&notified); err != nil {
		t.Fatal(err)
	}
	if notified != 0 {
		t.Errorf("%d folder events wake their readers, want none: each is quiet", notified)
	}
	var node struct {
		kind, state, visibility, name string
	}
	if err := f.database.Pool.QueryRow(t.Context(), `select kind, state, visibility, attributes ->> 'name' from graph_nodes where kind = 'folder' and id = $1`,
		designs.ID).Scan(&node.kind, &node.state, &node.visibility, &node.name); err != nil {
		t.Fatalf("read the node of folder %s: %v", designs.ID, err)
	}
	if node.state != graphstore.StateLive || node.visibility != graphstore.VisibilityProject || node.name != "Design notes" {
		t.Errorf("the node of folder %s reads %+v, want live, of the project, named Design notes", designs.ID, node)
	}
}

func TestAFolderNameIsTrimmedAndBounded(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	folder := f.make(f.issue.Key, strings.Repeat("é", 200), nil)
	before := len(f.events(f.issue.Key))
	for what, name := range map[string]string{
		"an empty name":              "",
		"a name of spaces":           "   ",
		"a name of 201 characters":   strings.Repeat("é", 201),
		"a name that holds a tab":    "Left\tRight",
		"a name that holds a return": "Left\nRight",
	} {
		f.requireRefused("a folder made with "+what, f.send(http.MethodPost, "/api/v2/folders", map[string]any{"issue": f.issue.Key, "name": name}),
			http.StatusBadRequest, apicode.InvalidFolder)
		f.requireRefused("a folder renamed to "+what, f.send(http.MethodPatch, "/api/v2/folders/"+folder.ID, map[string]any{"name": name}),
			http.StatusBadRequest, apicode.InvalidFolder)
	}
	if got := len(f.events(f.issue.Key)); got != before {
		t.Errorf("refused writes appended %d events, want none", got-before)
	}
	if listed := f.list(f.issue.Key); len(listed) != 1 || listed[folder.ID].Name != folder.Name {
		t.Errorf("after the refused writes the issue lists %+v, want the one folder unchanged", listed)
	}
}

func TestAFolderMovesIntoNoFolderBelowItAndStandsAtMostEightLevelsDown(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	key := f.issue.Key
	chain := []documents.FolderV2{f.make(key, "Level 1", nil)}
	for level := 2; level <= 8; level++ {
		chain = append(chain, f.make(key, "Level "+strconv.Itoa(level), &chain[len(chain)-1].ID))
	}
	before := len(f.events(key))
	f.requireRefused("a folder at level 9", f.send(http.MethodPost, "/api/v2/folders", map[string]any{
		"issue": key, "name": "Level 9", "parent_id": chain[7].ID,
	}), http.StatusConflict, apicode.FolderTooDeep, "8")

	for what, target := range map[string]string{
		"into itself":            chain[0].ID,
		"into a folder under it": chain[1].ID,
		"into its deepest":       chain[7].ID,
	} {
		f.requireRefused("a move of Level 1 "+what, f.send(http.MethodPatch, "/api/v2/folders/"+chain[0].ID, map[string]any{"parent_id": target}),
			http.StatusConflict, apicode.FolderCycle)
	}
	side := f.make(key, "Side", nil)
	leaf := f.make(key, "Leaf", &side.ID)
	f.requireRefused("a move of a two-level folder under level 7", f.send(http.MethodPatch, "/api/v2/folders/"+side.ID, map[string]any{"parent_id": chain[6].ID}),
		http.StatusConflict, apicode.FolderTooDeep)
	if fits := f.patch(side.ID, map[string]any{"parent_id": chain[5].ID}); fits.ParentID == nil || *fits.ParentID != chain[5].ID {
		t.Errorf("a move of a two-level folder under level 6 reads %+v, want it under %s", fits, chain[5].ID)
	}
	if got := f.events(key); len(got) != before+3 {
		t.Errorf("the refused writes and one move appended %d events, want 3: the two makes and the move", len(got)-before)
	}
	if listed := f.list(key); parentOf(listed[chain[0].ID]) != "the top" || parentOf(listed[leaf.ID]) != side.ID {
		t.Errorf("after the refusals Level 1 stands under %s and Leaf under %s, want the top and Side", parentOf(listed[chain[0].ID]), parentOf(listed[leaf.ID]))
	}
}

func TestAMovedDocumentKeepsItsIdentityVersionsAndLinks(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	key := f.issue.Key
	f.upload("notes.md", "# Notes\n\nVersion one.\n")
	document := f.upload("notes.md", "# Notes\n\nVersion two.\n")
	comment := apitest.CreateThreadComment(t, f.handler, key, map[string]any{"body": "See dispatch://" + key + "/artifact/" + document.Slug + "."}, "alice")
	alpha, beta := f.make(key, "Alpha", nil), f.make(key, "Beta", nil)

	for _, folder := range []documents.FolderV2{alpha, beta} {
		placed := f.place(document.ID, &folder.ID)
		if placed.ArtifactID != document.ID || placed.IssueKey != key || placed.FolderID == nil || *placed.FolderID != folder.ID {
			t.Fatalf("the filing of %s in %s answers %+v", document.ID, folder.Name, placed)
		}
		if at := f.folderOf(key, document.ID); at == nil || *at != folder.ID {
			t.Fatalf("after the filing in %s the document reads in %v", folder.Name, at)
		}
	}
	requireDocumentKept(t, f, document, comment.ID, "after two moves")
	before := len(f.events(key))
	f.place(document.ID, &beta.ID)
	if got := len(f.events(key)); got != before {
		t.Errorf("a filing in the folder that holds the document appended %d events, want none", got-before)
	}
	f.place(document.ID, nil)
	if at := f.folderOf(key, document.ID); at != nil {
		t.Errorf("after a filing at the top the document reads in %s", *at)
	}
	got := f.events(key)
	placed := got[len(got)-1]
	if placed.Type != "artifact.placed" || placed.Payload["artifact_id"] != document.ID || placed.Payload["slug"] != document.Slug ||
		placed.Payload["folder_id"] != nil || placed.Payload["previous_folder_id"] != beta.ID {
		t.Errorf("the last event is %+v, want artifact.placed of %s from %s to the top", placed, document.ID, beta.ID)
	}
	requireDocumentKept(t, f, document, comment.ID, "at the top again")
}

func requireDocumentKept(t *testing.T, f folderRig, document model.Artifact, comment, when string) {
	t.Helper()
	answer := f.send(http.MethodGet, "/api/v2/artifacts/"+document.ID, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("%s, GET /api/v2/artifacts/%s: %d %s", when, document.ID, answer.Code, answer.Body.String())
	}
	read := apitest.DecodeBody[model.Artifact](t, answer)
	if read.ID != document.ID || read.Slug != document.Slug || read.RefKey != document.RefKey || read.DeletedAt != nil {
		t.Errorf("%s the document reads id %s, slug %s, ref_key %s, deleted %v, want %s, %s, %s and live",
			when, read.ID, read.Slug, read.RefKey, read.DeletedAt, document.ID, document.Slug, document.RefKey)
	}
	versions := f.send(http.MethodGet, "/api/v2/artifacts/"+document.ID+"/versions", nil)
	if versions.Code != http.StatusOK || !strings.Contains(versions.Body.String(), `"total":2`) {
		t.Errorf("%s the versions of %s read %d %s, want 2", when, document.ID, versions.Code, versions.Body.String())
	}
	links := apitest.DispatchReferences(t, f.handler, "dispatch://"+f.issue.Key+"/artifact/"+document.Slug, "alice")
	if links.Code != http.StatusOK || !strings.Contains(links.Body.String(), comment) {
		t.Errorf("%s the links to %s read %d %s, want the comment %s", when, document.Slug, links.Code, links.Body.String(), comment)
	}
	var nodes int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from graph_nodes where kind = 'artifact' and id = $1 and state <> 'gone'`,
		document.RefKey).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from artifacts where id = $1 and ref_key = $2 and slug = $3`,
		document.ID, document.RefKey, document.Slug).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || nodes > 1 {
		t.Errorf("%s the document has %d rows and %d live nodes, want its one row unchanged", when, rows, nodes)
	}
}

func TestDeletingANestedFolderMovesWhatItHoldsUpAndDeletesNothing(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	key := f.issue.Key
	top := f.make(key, "Top", nil)
	middle := f.make(key, "Middle", &top.ID)
	lower := f.make(key, "Lower", &middle.ID)
	lowest := f.make(key, "Lowest", &lower.ID)
	f.upload("direct.md", "# Direct\n\nVersion one.\n")
	direct := f.upload("direct.md", "# Direct\n\nVersion two.\n")
	f.upload("deep.md", "# Deep\n\nVersion one.\n")
	deep := f.upload("deep.md", "# Deep\n\nVersion two.\n")
	image := apitest.DecodeBody[apitest.UploadedArtifact](t, apitest.MultipartRequest(t, f.handler, "/api/v1/issues/"+key+"/artifacts",
		map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes("folders"), "alice")).Artifact
	cites := apitest.CreateThreadComment(t, f.handler, key, map[string]any{
		"body": "See dispatch://" + key + "/artifact/" + direct.Slug + " and dispatch://" + key + "/artifact/" + deep.Slug + ".",
	}, "alice")
	f.place(direct.ID, &middle.ID)
	f.place(image.ID, &middle.ID)
	f.place(deep.ID, &lowest.ID)

	removal := f.remove(middle.ID)
	if removal.Folder.ID != middle.ID || removal.ParentID == nil || *removal.ParentID != top.ID ||
		!slices.Equal(removal.MovedFolders, []string{lower.ID}) || !slices.Equal(removal.MovedDocuments, []string{direct.ID, image.ID}) {
		t.Errorf("the delete of Middle answers %+v, want Lower, %s and %s moved to Top %s", removal, direct.ID, image.ID, top.ID)
	}
	for _, id := range []string{direct.ID, image.ID, deep.ID} {
		if answer := f.send(http.MethodGet, "/api/v2/artifacts/"+id, nil); answer.Code != http.StatusOK {
			t.Errorf("after the delete of folder Middle, document %s answers %d %s, want 200: a folder's delete deletes no document",
				id, answer.Code, answer.Body.String())
		}
	}
	listed := f.list(key)
	if _, held := listed[middle.ID]; held {
		t.Errorf("the deleted folder %s is still listed", middle.ID)
	}
	if parentOf(listed[lower.ID]) != top.ID || parentOf(listed[lowest.ID]) != lower.ID {
		t.Errorf("Lower stands under %s and Lowest under %s, want Top %s and Lower %s", parentOf(listed[lower.ID]), parentOf(listed[lowest.ID]), top.ID, lower.ID)
	}
	if !slices.Equal(listed[top.ID].Documents, []string{direct.ID, image.ID}) || !slices.Equal(listed[lowest.ID].Documents, []string{deep.ID}) {
		t.Errorf("Top holds %v and Lowest %v, want [%s %s] and [%s]", listed[top.ID].Documents, listed[lowest.ID].Documents, direct.ID, image.ID, deep.ID)
	}
	requireDocumentKept(t, f, direct, cites.ID, "after the delete of the folder that held it")
	requireDocumentKept(t, f, deep, cites.ID, "after the delete of a folder above it")
	got := f.events(key)
	if removed := got[len(got)-1]; removed.Type != "folder.removed" || removed.Payload["parent_id"] != top.ID {
		t.Errorf("the last event is %+v, want folder.removed naming the parent %s", removed, top.ID)
	}

	f.remove(top.ID)
	listed = f.list(key)
	if parentOf(listed[lower.ID]) != "the top" {
		t.Errorf("after the delete of Top, Lower stands under %s, want the top", parentOf(listed[lower.ID]))
	}
	for _, id := range []string{direct.ID, image.ID} {
		if at := f.folderOf(key, id); at != nil {
			t.Errorf("after the delete of Top, document %s reads in %s, want the top", id, *at)
		}
	}
	requireDocumentKept(t, f, direct, cites.ID, "after the delete of the top folder")
}

func TestAFilingPastTheAddressBoundIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	key := f.issue.Key
	folder := f.make(key, "Bounded", nil)
	seeded := func(length int) model.Artifact {
		t.Helper()
		slug := strings.Repeat("a", length-len(key)-1)
		var document model.Artifact
		if err := f.database.Pool.QueryRow(t.Context(), `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'TEST', $2, $2, 'doc', '{"kind":"user","id":"alice"}') returning id::text, ref_key, slug`,
			key, slug).Scan(&document.ID, &document.RefKey, &document.Slug); err != nil {
			t.Fatalf("store a document of an earlier build whose address is %d bytes: %v", length, err)
		}
		if len(document.RefKey) != length {
			t.Fatalf("the stored document's address is %d bytes, want %d", len(document.RefKey), length)
		}
		return document
	}
	atBound := seeded(graphstore.MaxAddressBytes)
	if placed := f.place(atBound.ID, &folder.ID); placed.FolderID == nil || *placed.FolderID != folder.ID {
		t.Errorf("a document whose address is %d bytes files as %+v, want in %s", graphstore.MaxAddressBytes, placed, folder.ID)
	}
	for _, length := range []int{graphstore.MaxAddressBytes + 1, 2692} {
		document := seeded(length)
		var tuples int
		count := func() int {
			t.Helper()
			var held int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'artifact' and from_id = $1`, document.RefKey).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		}
		tuples = count()
		before := len(f.events(key))
		f.requireRefused("the filing of a document whose address is "+strconv.Itoa(length)+" bytes",
			f.send(http.MethodPut, "/api/v2/artifacts/"+document.ID+"/folder", map[string]any{"folder_id": folder.ID}),
			http.StatusBadRequest, apicode.InvalidFolder, document.Slug, strconv.Itoa(length), strconv.Itoa(graphstore.MaxAddressBytes))
		if after := count(); after != tuples {
			t.Errorf("the refused filing of the %d-byte document wrote %d tuples", length, after-tuples)
		}
		if got := len(f.events(key)); got != before {
			t.Errorf("the refused filing of the %d-byte document appended %d events, want none", length, got-before)
		}
		if at := f.folderOf(key, document.ID); at != nil {
			t.Errorf("after the refused filing the %d-byte document reads in %s, want the top", length, *at)
		}
	}
}

func TestFilingWorksOnAnIssueConvertedOrNotAndRefusesAQueryView(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	unconverted := f.issue
	converted := apitest.TitleIssue(t, f.handler, "An issue whose spec is now nodes")
	for _, issue := range []model.Issue{unconverted, converted} {
		if issue.PrimaryArtifactID == "" {
			t.Fatalf("issue %s has no spec document", issue.Key)
		}
	}
	apitest.SeedExec(t, f.database, "convert the spec of "+converted.Key,
		`insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1::uuid, now(), now())`, converted.PrimaryArtifactID)

	plain := f.make(unconverted.Key, "Specs", nil)
	if placed := f.place(unconverted.PrimaryArtifactID, &plain.ID); placed.FolderID == nil || *placed.FolderID != plain.ID {
		t.Errorf("the spec of the unconverted issue files as %+v, want in %s", placed, plain.ID)
	}
	nodes := f.make(converted.Key, "Notes", nil)
	other := apitest.UploadDocument(t, f.handler, "/api/v1/issues/"+converted.Key, "notes.md", "# Notes\n").Artifact
	if placed := f.place(other.ID, &nodes.ID); placed.FolderID == nil || *placed.FolderID != nodes.ID {
		t.Errorf("a document of the converted issue files as %+v, want in %s", placed, nodes.ID)
	}
	before := len(f.events(converted.Key))
	f.requireRefused("the filing of the converted spec", f.send(http.MethodPut, "/api/v2/artifacts/"+converted.PrimaryArtifactID+"/folder",
		map[string]any{"folder_id": nodes.ID}), http.StatusBadRequest, apicode.InvalidFolder, "query view")
	if got := len(f.events(converted.Key)); got != before {
		t.Errorf("the refused filing appended %d events, want none", got-before)
	}
	if listed := f.list(converted.Key); !slices.Equal(listed[nodes.ID].Documents, []string{other.ID}) {
		t.Errorf("the converted issue's folder holds %v, want [%s]", listed[nodes.ID].Documents, other.ID)
	}
}

func TestARemovedDocumentLeavesItsFolderAndANewOneOfItsNameStartsAtTheTop(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	key := f.issue.Key
	folder := f.make(key, "Kept", nil)
	document := apitest.EmptyDocument(t, f.handler, key, "Notes")
	f.place(document.ID, &folder.ID)
	if answer := f.send(http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil); answer.Code != http.StatusNoContent {
		t.Fatalf("DELETE the document %s: %d %s, want 204", document.ID, answer.Code, answer.Body.String())
	}
	if held := f.list(key)[folder.ID].Documents; len(held) != 0 {
		t.Errorf("after its document's removal the folder holds %v, want nothing", held)
	}
	var filed int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from (`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.asserted`,
		`t.from_kind = 'artifact' and t.from_id = $1 and t.kind = 'filed_in'`)+`) newest where asserted`, document.RefKey).Scan(&filed); err != nil {
		t.Fatal(err)
	}
	if filed != 0 {
		t.Errorf("the removed document still holds %d filed_in tuples, want none", filed)
	}
	again := apitest.EmptyDocument(t, f.handler, key, "Notes")
	if at := f.folderOf(key, again.ID); at != nil {
		t.Errorf("a new document named as the removed one, %s, reads in %s, want the top", again.Slug, *at)
	}
}

func TestAFolderOfAnIssueItsCallerMayNotSeeReadsAsOneThatDoesNotExist(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	f := folderRig{t: t, handler: handler, database: database, issue: apitest.CreateArtifactIssue(t, handler)}
	folder := f.make(f.issue.Key, "Private", nil)
	document := f.upload("notes.md", "# Notes\n")
	testserver.HideProject(t, database, deps, "TEST")
	const nobodys = "TEST-404"
	missing := uuid.NewString()
	for _, route := range []struct {
		what         string
		method, path string
		body         map[string]any
		hidden, gone string
		code         apicode.Code
	}{
		{"the list", http.MethodGet, "/api/v2/folders?issue=", nil, f.issue.Key, nobodys, apicode.IssueNotFound},
		{"a make", http.MethodPost, "/api/v2/folders", map[string]any{"name": "Seen"}, f.issue.Key, nobodys, apicode.IssueNotFound},
		{"a rename", http.MethodPatch, "/api/v2/folders/", map[string]any{"name": "Seen"}, folder.ID, missing, apicode.FolderNotFound},
		{"a delete", http.MethodDelete, "/api/v2/folders/", nil, folder.ID, missing, apicode.FolderNotFound},
	} {
		send := func(target string) *httptest.ResponseRecorder {
			path, body := route.path+target, route.body
			if route.method == http.MethodPost {
				body = map[string]any{"issue": target, "name": "Seen"}
				path = route.path
			}
			return apitest.DispatchRequest(t, handler, route.method, path, body, "bob")
		}
		hidden, gone := send(route.hidden), send(route.gone)
		f.requireRefused("bob's "+route.what+" of nothing", gone, http.StatusNotFound, route.code)
		if want := strings.ReplaceAll(gone.Body.String(), route.gone, route.hidden); hidden.Code != gone.Code || hidden.Body.String() != want {
			t.Errorf("bob's %s on an issue he may not see: %d %s, want the answer to one that does not exist, %d %s",
				route.what, hidden.Code, hidden.Body.String(), gone.Code, want)
		}
	}
	if answer := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/artifacts/"+document.ID+"/folder",
		map[string]any{"folder_id": folder.ID}, "bob"); answer.Code != http.StatusNotFound {
		t.Errorf("bob's filing of a document he may not see: %d %s, want 404", answer.Code, answer.Body.String())
	}
	if listed := f.list(f.issue.Key); len(listed) != 1 || listed[folder.ID].Name != "Private" || len(listed[folder.ID].Documents) != 0 {
		t.Errorf("after bob's refused writes alice reads %+v, want Private unchanged and empty", listed)
	}
}

func TestAFolderWriteNamesOnlyTheIssuesOwnFoldersAndRefusesAClosedIssue(t *testing.T) {
	t.Parallel()
	f := newFolderRig(t)
	other := apitest.TitleIssue(t, f.handler, "Another issue")
	mine, theirs := f.make(f.issue.Key, "Mine", nil), f.make(other.Key, "Theirs", nil)
	document := f.upload("notes.md", "# Notes\n")
	f.requireRefused("a filing in another issue's folder", f.send(http.MethodPut, "/api/v2/artifacts/"+document.ID+"/folder",
		map[string]any{"folder_id": theirs.ID}), http.StatusNotFound, apicode.FolderNotFound, theirs.ID)
	f.requireRefused("a make under another issue's folder", f.send(http.MethodPost, "/api/v2/folders",
		map[string]any{"issue": f.issue.Key, "name": "Across", "parent_id": theirs.ID}), http.StatusNotFound, apicode.FolderNotFound)
	f.requireRefused("a move under another issue's folder", f.send(http.MethodPatch, "/api/v2/folders/"+mine.ID,
		map[string]any{"parent_id": theirs.ID}), http.StatusNotFound, apicode.FolderNotFound)
	f.requireRefused("a make under a folder that is no uuid", f.send(http.MethodPost, "/api/v2/folders",
		map[string]any{"issue": f.issue.Key, "name": "Odd", "parent_id": "not-a-folder"}), http.StatusNotFound, apicode.FolderNotFound)
	f.requireRefused("a make on an issue that does not exist", f.send(http.MethodPost, "/api/v2/folders",
		map[string]any{"issue": "TEST-404", "name": "Nowhere"}), http.StatusNotFound, apicode.IssueNotFound)
	project := apitest.UploadDocument(t, f.handler, "/api/v1/projects/TEST", "charter.md", "# Charter\n").Artifact
	f.requireRefused("the filing of a project's document", f.send(http.MethodPut, "/api/v2/artifacts/"+project.ID+"/folder",
		map[string]any{"folder_id": mine.ID}), http.StatusBadRequest, apicode.InvalidFolder)

	apitest.CloseIssue(t, f.handler, f.issue.Key)
	before := len(f.events(f.issue.Key))
	for what, answer := range map[string]*httptest.ResponseRecorder{
		"a make":   f.send(http.MethodPost, "/api/v2/folders", map[string]any{"issue": f.issue.Key, "name": "Late"}),
		"a rename": f.send(http.MethodPatch, "/api/v2/folders/"+mine.ID, map[string]any{"name": "Late"}),
		"a delete": f.send(http.MethodDelete, "/api/v2/folders/"+mine.ID, nil),
		"a filing": f.send(http.MethodPut, "/api/v2/artifacts/"+document.ID+"/folder", map[string]any{"folder_id": mine.ID}),
	} {
		f.requireRefused(what+" on a closed issue", answer, http.StatusConflict, apicode.IssueClosed)
	}
	if got := len(f.events(f.issue.Key)); got != before {
		t.Errorf("the refused writes on the closed issue appended %d events, want none", got-before)
	}
	if listed := f.list(f.issue.Key); len(listed) != 1 || listed[mine.ID].Name != "Mine" {
		t.Errorf("the closed issue lists %+v, want Mine alone", listed)
	}
}
