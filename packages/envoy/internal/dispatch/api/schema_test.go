package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestBlockSchemaRouteServesEmbeddedSchema(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{})

	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/schema/blocks", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/schema/blocks status = %d, body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("schema content type = %q, want application/json", got)
	}
	if response.Body.String() != string(pmdoc.SchemaJSON()) {
		t.Fatalf("schema response differs from embedded schema\nresponse: %s\nembedded: %s", response.Body.String(), pmdoc.SchemaJSON())
	}
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(response.Body.Bytes(), &schema); err != nil {
		t.Fatalf("decode schema response: %v", err)
	}
	names := make([]string, len(schema.Types))
	for index, typ := range schema.Types {
		names[index] = typ.Name
	}
	want := []string{"callout", "ask", "requirement", "plan_task", "check", "decision", "reading", "plan_role"}
	if schema.Version != pmdoc.BuiltSchemaVersion() || !slices.Equal(names, want) {
		t.Fatalf("schema = version %d, types %v; want version %d, this build's, and %v", schema.Version, names, pmdoc.BuiltSchemaVersion(), want)
	}
	if ciCheck, declared := schema.Types[4].Attributes.Lookup("ci_check"); !declared || ciCheck.Kind != pmdoc.BlockAttributeString {
		t.Fatalf("check attribute ci_check = %+v (declared %v), want a string", ciCheck, declared)
	}
	// check's ci_repo is read from version 14 and created only from the version after this
	// build's: this build writes no ci_repo, so it reads a check that names its repository and
	// refuses a write that adds one to a document that holds none.
	if ciRepo, declared := schema.Types[4].Attributes.Lookup("ci_repo"); !declared || ciRepo.Kind != pmdoc.BlockAttributeString || ciRepo.Since != 14 || ciRepo.CreatableSince != schema.Version+1 {
		t.Fatalf("check attribute ci_repo = %+v (declared %v), want a string read from version 14 and created from %d", ciRepo, declared, schema.Version+1)
	}
	if parents := schema.Types[6].Parents; !slices.Equal(parents, []string{"decision", "ask"}) {
		t.Fatalf("reading parents = %v, want decision and ask", parents)
	}
	// decision and reading, every attribute of decision and ask's shaped are read from version 12
	// and created from version 15: a build of version 12, 13 or 14 reads a store a build of version
	// 15 or later wrote and refuses to create them (readers_first_test.go), and this build creates
	// them, as the build of version 15, the slice that gives them nodes, does.
	for _, typ := range schema.Types[5:7] {
		if typ.Since != 12 || typ.CreatableSince != 15 {
			t.Fatalf("typed block %s = since %d, creatable_since %d; want it read from version 12 and created from version 15", typ.Name, typ.Since, typ.CreatableSince)
		}
	}
	for _, attribute := range schema.Types[5].Attributes {
		if attribute.Since != 12 || attribute.CreatableSince != 15 {
			t.Fatalf("decision attribute %s = %+v, want it read from version 12 and created from version 15", attribute.Name, attribute.BlockAttributeSchema)
		}
	}
	if shaped, declared := schema.Types[1].Attributes.Lookup("shaped"); !declared || shaped.Since != 12 || shaped.CreatableSince != 15 {
		t.Fatalf("ask attribute shaped = %+v (declared %v), want it read from version 12 and created from version 15", shaped, declared)
	}
	if steps, declared := schema.Types[3].Attributes.Lookup("steps"); !declared || steps.Kind != pmdoc.BlockAttributeString || steps.Since != 5 || steps.CreatableSince != 5 {
		t.Fatalf("plan_task attribute steps = %+v (declared %v), want a string read and created from version 5", steps, declared)
	}
	// plan_role is read from version 13 and created only from the version after this build's: this
	// build writes no plan_role, so it reads the block and refuses to create it.
	role := schema.Types[7]
	if role.Content != "block+" || role.Since != 13 || role.CreatableSince != schema.Version+1 {
		t.Fatalf("plan_role = content %q since %d creatable_since %d, want block+ read from version 13 and created from %d", role.Content, role.Since, role.CreatableSince, schema.Version+1)
	}
	for _, name := range []string{"type", "model"} {
		if attribute, declared := role.Attributes.Lookup(name); !declared || attribute.Kind != pmdoc.BlockAttributeString {
			t.Fatalf("plan_role attribute %s = %+v (declared %v), want a string", name, attribute, declared)
		}
	}
	// check's subject and program are read from version 6 and created from version 7.
	if subject, declared := schema.Types[4].Attributes.Lookup("subject"); !declared || subject.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(subject.Choices, []string{"code", "production", "graph"}) || subject.Since != 6 || subject.CreatableSince != 7 {
		t.Fatalf("check attribute subject = %+v (declared %v), want an enum of code, production and graph, read from version 6 and created from 7", subject, declared)
	}
	if program, declared := schema.Types[4].Attributes.Lookup("program"); !declared || program.Kind != pmdoc.BlockAttributeString || program.Since != 6 || program.CreatableSince != 7 {
		t.Fatalf("check attribute program = %+v (declared %v), want a string read from version 6 and created from 7", program, declared)
	}
	if parent, declared := schema.Types[3].Attributes.Lookup("parent"); !declared || parent.Kind != pmdoc.BlockAttributeBlockList || parent.Since != 7 || parent.CreatableSince != 8 {
		t.Fatalf("plan_task attribute parent = %+v (declared %v), want a block[] read from version 7 and created from version 8", parent, declared)
	}
	if owner, declared := schema.Types[3].Attributes.Lookup("owner"); !declared || owner.Kind != pmdoc.BlockAttributeString || owner.Since != 8 || owner.CreatableSince != 9 {
		t.Fatalf("plan_task attribute owner = %+v (declared %v), want a string read from version 8 and created from 9", owner, declared)
	}
	if merges, declared := schema.Types[3].Attributes.Lookup("merges"); !declared || merges.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(merges.Choices, []string{"true", "false"}) || merges.Since != 11 || merges.CreatableSince != 12 {
		t.Fatalf("plan_task attribute merges = %+v (declared %v), want an enum of true and false, read from version 11 and created from 12", merges, declared)
	}
	// check's branches is read from version 16 and created only from the version after this
	// build's: this build reads a check that names its branches and refuses a write that adds them
	// to a document that holds none.
	if branches, declared := schema.Types[4].Attributes.Lookup("branches"); !declared || branches.Kind != pmdoc.BlockAttributeString ||
		branches.Since != 16 || branches.CreatableSince != schema.Version+1 {
		t.Fatalf("check attribute branches = %+v (declared %v), want a string read from version 16 and created from %d", branches, declared, schema.Version+1)
	}
}
