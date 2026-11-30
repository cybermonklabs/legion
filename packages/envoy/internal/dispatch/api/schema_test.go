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
	if schema.Version != 12 || !slices.Equal(names, []string{"callout", "ask", "requirement", "plan_task", "check", "component", "conclusion"}) {
		t.Fatalf("schema = version %d, types %v; want version 12 and callout, ask, requirement, plan_task, check, component, conclusion", schema.Version, names)
	}
	if ciCheck, declared := schema.Types[4].Attributes.Lookup("ci_check"); !declared || ciCheck.Kind != pmdoc.BlockAttributeString {
		t.Fatalf("check attribute ci_check = %+v (declared %v), want a string", ciCheck, declared)
	}
	if steps, declared := schema.Types[3].Attributes.Lookup("steps"); !declared || steps.Kind != pmdoc.BlockAttributeString || steps.Since != 5 || steps.CreatableSince != 5 {
		t.Fatalf("plan_task attribute steps = %+v (declared %v), want a string read and created from version 5", steps, declared)
	}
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
	// The fields of a change request of The Spec, each read from version 12 and created from
	// version 13: a statement's kind, a check's statement, and a conclusion, what a change found,
	// with the approved statement it concludes about, which of the four kinds of difference it
	// found, and whether it names no statement.
	if kind, declared := schema.Types[2].Attributes.Lookup("kind"); !declared || kind.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(kind.Choices, []string{"behavior", "structure", "property"}) || kind.Since != 12 || kind.CreatableSince != 13 {
		t.Fatalf("requirement attribute kind = %+v (declared %v), want an enum of behavior, structure and property, read from version 12 and created from 13", kind, declared)
	}
	if statement, declared := schema.Types[4].Attributes.Lookup("statement"); !declared || statement.Kind != pmdoc.BlockAttributeString || statement.Since != 12 || statement.CreatableSince != 13 {
		t.Fatalf("check attribute statement = %+v (declared %v), want a string read from version 12 and created from 13", statement, declared)
	}
	conclusion := schema.Types[6]
	if difference, declared := conclusion.Attributes.Lookup("difference"); !declared || difference.Kind != pmdoc.BlockAttributeEnum ||
		!slices.Equal(difference.Choices, []string{"files_differ", "code_breaks", "check_wrong", "statement_wrong"}) {
		t.Fatalf("conclusion attribute difference = %+v (declared %v), want an enum of the four kinds of difference", difference, declared)
	}
	if statement, declared := conclusion.Attributes.Lookup("statement"); !declared || statement.Kind != pmdoc.BlockAttributeString {
		t.Fatalf("conclusion attribute statement = %+v (declared %v), want a string", statement, declared)
	}
	if none, declared := conclusion.Attributes.Lookup("no_statement"); !declared || none.Kind != pmdoc.BlockAttributeBool {
		t.Fatalf("conclusion attribute no_statement = %+v (declared %v), want a bool", none, declared)
	}
}
