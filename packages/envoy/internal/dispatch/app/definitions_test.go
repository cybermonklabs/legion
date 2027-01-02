//go:build testhooks

package app_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/definitions"
	wire "github.com/sjawhar/envoy/dispatchwire/definitions"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachOperationOfTheDefinitionsIsCalledWithItsOwnTypes calls the operations of the definitions on a
// composed server that has no model, each with the input and the output that its operation declares.
func TestEachOperationOfTheDefinitionsIsCalledWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	served := apptest.New(t, apptest.WithDatabase(database)).Mux
	refusedWith := func(err error) string {
		if problem := (*routing.Problem)(nil); errors.As(err, &problem) {
			return problem.Code()
		}
		return fmt.Sprint(err)
	}
	apitest.CreateTestProject(t, served, "WORDS")
	document := apitest.UploadDocument(t, served, "/api/v1/projects/WORDS", "brief.md", "# Brief\n\nThe handbook holds the rules.\n").Artifact.ID
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into definitions (id, person, artifact_id, project, words, definitions)
		values (gen_random_uuid(), 'alice', $1, 'WORDS', array['handbook'], '[{"words":"handbook","meaning":"The rules of the team.","links":[]}]')
		returning id::text`, document).Scan(&id); err != nil {
		t.Fatal(err)
	}
	client, address := calledAs(t, "alice", served)
	holds := func(read wire.Definition) bool {
		return read.ID == id && read.State == "defined" && len(read.Definitions) == 1 && read.Definitions[0].Meaning == "The rules of the team."
	}

	listed, err := apptest.Call(t.Context(), definitions.List, client, address, definitions.ListInput{Limit: 1})
	if err != nil || listed.Status != http.StatusOK || listed.Output.Body.Total != 1 || len(listed.Output.Body.Items) != 1 || !holds(listed.Output.Body.Items[0]) {
		t.Errorf("the list answered %d %+v, %v, want 200 and the one definition", listed.Status, listed.Output, err)
	}

	read, err := apptest.Call(t.Context(), definitions.Get, client, address, definitions.GetInput{ID: id})
	if err != nil || read.Status != http.StatusOK || !holds(read.Output.Value()) {
		t.Errorf("the read answered %d %+v, %v, want 200 and the definition", read.Status, read.Output.Value(), err)
	}

	stream, err := apptest.Call(t.Context(), definitions.Stream, client, address, definitions.GetInput{ID: id})
	if want := fmt.Sprintf("%q", []string{"event: end\ndata: {}\n\n"}); err != nil || stream.Status != http.StatusOK || fmt.Sprintf("%q", stream.Frames) != want {
		t.Errorf("the stream of a finished definition answered %d %q, %v, want 200 and %s", stream.Status, stream.Frames, err, want)
	}

	if _, err := apptest.Call(t.Context(), definitions.Create, client, address, definitions.CreateInput{
		Body: wire.DefineInput{Document: document, Words: []string{"handbook"}},
	}); refusedWith(err) != "DEFINE_NO_MODEL" {
		t.Errorf("the create answered %v, want DEFINE_NO_MODEL", err)
	}

	stranger, address := calledAs(t, "bob", served)
	if _, err := apptest.Call(t.Context(), definitions.Get, stranger, address, definitions.GetInput{ID: id}); refusedWith(err) != "DEFINITION_NOT_FOUND" {
		t.Errorf("the read of another person's definition answered %v, want DEFINITION_NOT_FOUND", err)
	}
}
