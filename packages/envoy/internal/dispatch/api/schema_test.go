package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// readBlockSchemaRoute reads GET /api/v1/schema/blocks as an anonymous caller, which the public
// route takes, and answers its body decoded both as the route declares it and as the bytes.
func readBlockSchemaRoute(t *testing.T, handler http.Handler) (blockSchemaRead, []byte) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/schema/blocks", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/schema/blocks status = %d, body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("schema content type = %q, want application/json", got)
	}
	var read blockSchemaRead
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the schema route's answer: %v", err)
	}
	return read, response.Body.Bytes()
}

// The schema route answers the block schema this process installed, member for member, so a
// reader of the block schema alone reads what it always read; and beside it the store's types
// that declare no block type, with their attributes in order, and the lens catalogue, read from
// the store.
func TestBlockSchemaRouteServesTheInstalledSchemaBesideTheStoresTypes(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	read, body := readBlockSchemaRoute(t, handler)

	var served, installed pmdoc.BlockSchema
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the schema route's answer as a block schema: %v", err)
	}
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
		t.Fatalf("decode the installed schema: %v", err)
	}
	servedText, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("encode the served schema: %v", err)
	}
	installedText, err := json.Marshal(installed)
	if err != nil {
		t.Fatalf("encode the installed schema: %v", err)
	}
	if string(servedText) != string(installedText) {
		t.Fatalf("the route's block schema differs from the installed one\nserved:    %s\ninstalled: %s", servedText, installedText)
	}
	names := make([]string, len(served.Types))
	for index, typ := range served.Types {
		names[index] = typ.Name
	}
	want := []string{"callout", "ask", "requirement", "plan_task", "check", "decision", "reading", "plan_role"}
	if served.Version != pmdoc.BuiltSchemaVersion() || !slices.Equal(names, want) {
		t.Fatalf("schema = version %d, types %v; want version %d, this build's, and %v", served.Version, names, pmdoc.BuiltSchemaVersion(), want)
	}
	if ciCheck, declared := served.Types[4].Attributes.Lookup("ci_check"); !declared || ciCheck.Kind != pmdoc.BlockAttributeString {
		t.Fatalf("check attribute ci_check = %+v (declared %v), want a string", ciCheck, declared)
	}
	// check's ci_repo is read from version 14 and created from 19.
	if ciRepo, declared := served.Types[4].Attributes.Lookup("ci_repo"); !declared || ciRepo.Kind != pmdoc.BlockAttributeString || ciRepo.Since != 14 || ciRepo.CreatableSince != 19 {
		t.Fatalf("check attribute ci_repo = %+v (declared %v), want a string read from version 14 and created from 19", ciRepo, declared)
	}
	if parents := served.Types[6].Parents; !slices.Equal(parents, []string{"decision", "ask"}) {
		t.Fatalf("reading parents = %v, want decision and ask", parents)
	}
	// decision and reading, every attribute of decision and ask's shaped are read from version 12
	// and created from version 15: a build of version 12, 13 or 14 reads a store a build of version
	// 15 or later wrote and refuses to create them (readers_first_test.go), and this build creates
	// them, as the build of version 15, the slice that gives them nodes, does.
	for _, typ := range served.Types[5:7] {
		if typ.Since != 12 || typ.CreatableSince != 15 {
			t.Fatalf("typed block %s = since %d, creatable_since %d; want it read from version 12 and created from version 15", typ.Name, typ.Since, typ.CreatableSince)
		}
	}
	for _, attribute := range served.Types[5].Attributes {
		if attribute.Since != 12 || attribute.CreatableSince != 15 {
			t.Fatalf("decision attribute %s = %+v, want it read from version 12 and created from version 15", attribute.Name, attribute.BlockAttributeSchema)
		}
	}
	if shaped, declared := served.Types[1].Attributes.Lookup("shaped"); !declared || shaped.Since != 12 || shaped.CreatableSince != 15 {
		t.Fatalf("ask attribute shaped = %+v (declared %v), want it read from version 12 and created from version 15", shaped, declared)
	}
	if steps, declared := served.Types[3].Attributes.Lookup("steps"); !declared || steps.Kind != pmdoc.BlockAttributeString || steps.Since != 5 || steps.CreatableSince != 5 {
		t.Fatalf("plan_task attribute steps = %+v (declared %v), want a string read and created from version 5", steps, declared)
	}
	// plan_role is read from version 13 and created from 19.
	role := served.Types[7]
	if role.Content != "block+" || role.Since != 13 || role.CreatableSince != 19 {
		t.Fatalf("plan_role = content %q since %d creatable_since %d, want block+ read from version 13 and created from 19", role.Content, role.Since, role.CreatableSince)
	}
	for _, name := range []string{"type", "model"} {
		if attribute, declared := role.Attributes.Lookup(name); !declared || attribute.Kind != pmdoc.BlockAttributeString {
			t.Fatalf("plan_role attribute %s = %+v (declared %v), want a string", name, attribute, declared)
		}
	}
	// check's subject and program are read from version 6 and created from version 7.
	if subject, declared := served.Types[4].Attributes.Lookup("subject"); !declared || subject.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(subject.Choices, []string{"code", "production", "graph"}) || subject.Since != 6 || subject.CreatableSince != 7 {
		t.Fatalf("check attribute subject = %+v (declared %v), want an enum of code, production and graph, read from version 6 and created from 7", subject, declared)
	}
	if program, declared := served.Types[4].Attributes.Lookup("program"); !declared || program.Kind != pmdoc.BlockAttributeString || program.Since != 6 || program.CreatableSince != 7 {
		t.Fatalf("check attribute program = %+v (declared %v), want a string read from version 6 and created from 7", program, declared)
	}
	if parent, declared := served.Types[3].Attributes.Lookup("parent"); !declared || parent.Kind != pmdoc.BlockAttributeBlockList || parent.Since != 7 || parent.CreatableSince != 8 {
		t.Fatalf("plan_task attribute parent = %+v (declared %v), want a block[] read from version 7 and created from version 8", parent, declared)
	}
	if owner, declared := served.Types[3].Attributes.Lookup("owner"); !declared || owner.Kind != pmdoc.BlockAttributeString || owner.Since != 8 || owner.CreatableSince != 9 {
		t.Fatalf("plan_task attribute owner = %+v (declared %v), want a string read from version 8 and created from 9", owner, declared)
	}
	if merges, declared := served.Types[3].Attributes.Lookup("merges"); !declared || merges.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(merges.Choices, []string{"true", "false"}) || merges.Since != 11 || merges.CreatableSince != 12 {
		t.Fatalf("plan_task attribute merges = %+v (declared %v), want an enum of true and false, read from version 11 and created from 12", merges, declared)
	}
	// check's branches is read from version 18 and created from 19.
	if branches, declared := served.Types[4].Attributes.Lookup("branches"); !declared || branches.Kind != pmdoc.BlockAttributeString ||
		branches.Since != 18 || branches.CreatableSince != 19 {
		t.Fatalf("check attribute branches = %+v (declared %v), want a string read from version 18 and created from 19", branches, declared)
	}
	// plan_task's skills and docs are read and created from 16; its size is read from 16 and
	// created from 19.
	for name, want := range map[string]pmdoc.BlockAttributeSchema{
		"size":   {Kind: pmdoc.BlockAttributeMinutes, Since: 16, CreatableSince: 19},
		"skills": {Kind: pmdoc.BlockAttributeStringList, Since: 16, CreatableSince: 16},
		"docs":   {Kind: pmdoc.BlockAttributeStringList, Since: 16, CreatableSince: 16},
	} {
		attribute, declared := served.Types[3].Attributes.Lookup(name)
		if !declared || attribute.Kind != want.Kind || attribute.Since != want.Since || attribute.CreatableSince != want.CreatableSince {
			t.Errorf("plan_task attribute %s = %+v (declared %v), want %s read from %d and created from %d", name, attribute, declared, want.Kind, want.Since, want.CreatableSince)
		}
	}
	// plan_task's issue is read from version 17 and created from 19.
	if issue, declared := served.Types[3].Attributes.Lookup("issue"); !declared || issue.Kind != pmdoc.BlockAttributeIssue || issue.Since != 17 || issue.CreatableSince != 19 {
		t.Fatalf("plan_task issue = %+v (declared %v), want the issue scalar read from 17 and created from 19", issue, declared)
	}
	// The four widened types keep their own content rule and carry a content_versions entry read and
	// created from this build's version, in the bytes of both schema routes: the decode above reads a
	// missing creatable_since as a null one.
	requireStagedContentShapes(t, "GET /api/v1/schema/blocks", body)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/block-schema", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/block-schema status = %d, body=%s", response.Code, response.Body.String())
	}
	requireStagedContentShapes(t, "GET /api/v2/block-schema", response.Body.Bytes())
	// plan_task's workspace, an enum of issue, worktree and pod, is read from version 22 and
	// created from 24, so this build reads a task that names one and refuses a write that adds one.
	if workspace, declared := served.Types[3].Attributes.Lookup("workspace"); !declared || workspace.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(workspace.Choices, []string{"issue", "worktree", "pod"}) || workspace.Default != nil || workspace.Since != 22 || workspace.CreatableSince != 24 {
		t.Fatalf("plan_task workspace = %+v (declared %v), want an enum of issue, worktree and pod with no default, read from 22 and created from 24", workspace, declared)
	}

	// plan_task's pull_request and attests are read from version 20 and created from the version
	// after this build's; its needs keep document scope, and needs into the issue tree are created
	// from that version too.
	next := served.Version + 1
	attrs := served.Types[3].Attributes
	needs, declared := attrs.Lookup("needs")
	if !declared || needs.Kind != pmdoc.BlockAttributeBlockList || needs.Scope != pmdoc.BlockAttributeScopeDocument ||
		!slices.Equal(needs.Targets, []string{"plan_task"}) || needs.IssueTreeCreatableSince != next {
		t.Errorf("plan_task.needs = %+v (declared %v), want task pointers with document scope and tree writes staged to %d", needs, declared, next)
	}
	pr, declared := attrs.Lookup("pull_request")
	if !declared || pr.Kind != pmdoc.BlockAttributeString || pr.Since != 20 || pr.CreatableSince != next {
		t.Errorf("plan_task.pull_request = %+v (declared %v), want a string read from 20 and created from %d", pr, declared, next)
	}
	attests, declared := attrs.Lookup("attests")
	if !declared || attests.Kind != pmdoc.BlockAttributeBlockList || attests.Scope != pmdoc.BlockAttributeScopeDocument ||
		!slices.Equal(attests.Targets, []string{"plan_task"}) || attests.Since != 20 || attests.CreatableSince != next {
		t.Errorf("plan_task.attests = %+v (declared %v), want same-document task pointers read from 20 and created from %d", attests, declared, next)
	}

	types := map[string][]storeAttributeRead{}
	for _, typ := range read.StoreTypes {
		types[typ.Name] = typ.Attributes
		if slices.Contains(names, typ.Name) {
			t.Errorf("store_types lists %s, which is a block type of the schema", typ.Name)
		}
	}
	for name, want := range map[string][]storeAttributeRead{
		graphstore.KindLensKind: {{Name: "words", Kind: "string"}},
		graphstore.KindLens:     {{Name: "verdict", Kind: "string"}, {Name: "artifact_id", Kind: "string"}},
		graphstore.KindRisk:     {{Name: "heading", Kind: "string"}, {Name: "early_warning", Kind: "string"}, {Name: "prevention", Kind: "string"}},
		graphstore.KindConstraint: {
			{Name: "standard", Kind: "string"}, {Name: "reference", Kind: "string"}, {Name: "measurement", Kind: "string"},
			{Name: "value", Kind: "string"}, {Name: "taken_where", Kind: "string"},
		},
		graphstore.KindInteraction: {{Name: "words", Kind: "string"}, {Name: "ends_at", Kind: "timestamp"}, {Name: "frame", Kind: "string"}, {Name: "source", Kind: "string"}},
		graphstore.KindComment:     {},
	} {
		held, listed := types[name]
		if !listed || !slices.Equal(held, want) {
			t.Errorf("store_types lists %s with %v (listed %t), want %v", name, held, listed, want)
		}
	}

	if len(read.LensKinds) < 10 {
		t.Fatalf("the route answers %d lens kinds, want the catalogue's", len(read.LensKinds))
	}
	for _, kind := range read.LensKinds {
		if kind.Ref != "dispatch://lens_kind/"+kind.ID || kind.Words == "" || len(kind.Sources) != 1 {
			t.Errorf("lens kind %+v, want its address, its words and one source", kind)
			continue
		}
		if source := kind.Sources[0]; source.Ref != "dispatch://constraint/"+source.ID || source.Standard == "" || source.Reference == "" {
			t.Errorf("lens kind %s's source %+v, want its address, a standard and a reference", kind.ID, source)
		}
	}
}

// stagedContentShape is the content_versions entry each widened type carries, compacted: block+,
// read and created from this build's version.
func stagedContentShape() string {
	return fmt.Sprintf(`{"block+":{"since":%[1]d,"creatable_since":%[1]d}}`, pmdoc.BuiltSchemaVersion())
}

// requireStagedContentShapes holds body, the bytes route answered, to giving requirement, plan_task,
// check and reading their own content rule, paragraph+, and the content_versions entry
// stagedContentShape, its bytes compacted, so a creatable_since left out differs from a null one,
// and no other type a content_versions member. The routes serve the installed manifest's own bytes,
// with whatever spacing it holds.
func requireStagedContentShapes(t *testing.T, route string, body []byte) {
	t.Helper()
	var schema struct {
		Types []map[string]json.RawMessage `json:"types"`
	}
	if err := json.Unmarshal(body, &schema); err != nil {
		t.Fatalf("decode %s's answer: %v", route, err)
	}
	widened := []string{"requirement", "plan_task", "check", "reading"}
	var held []string
	for _, typ := range schema.Types {
		var name string
		if err := json.Unmarshal(typ["name"], &name); err != nil {
			t.Fatalf("read a type's name in %s's answer: %v", route, err)
		}
		entry, carries := typ["content_versions"]
		var compact bytes.Buffer
		if carries {
			if err := json.Compact(&compact, entry); err != nil {
				t.Fatalf("compact %s's content_versions in %s's answer: %v", name, route, err)
			}
		}
		switch {
		case !slices.Contains(widened, name):
			if carries {
				t.Errorf("%s gives %s the content_versions %s, which only %v carry", route, name, entry, widened)
			}
		case compact.String() != stagedContentShape() || string(typ["content"]) != `"paragraph+"`:
			t.Errorf("%s gives %s the content %s and the content_versions %s, want \"paragraph+\" and %s", route, name, typ["content"], compact.String(), stagedContentShape())
		default:
			held = append(held, name)
		}
	}
	if !slices.Equal(held, widened) {
		t.Errorf("%s gives the staged content_versions entry to %v, want %v", route, held, widened)
	}
}
