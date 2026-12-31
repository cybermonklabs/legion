//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs the process-wide block schema during typed-block selection.
func TestCoverageRetriesTypedSelectionAndTreesTogether(t *testing.T) {
	texts := []string{
		"The issue page lists every open ask.",
		"The issue page lists every ask that waits for a person.",
		"The issue page lists each ask once.",
	}
	requirement := func(reads int) string { return ":::requirement{#r}\n" + texts[reads] + "\n:::\n" }
	for _, moves := range []int{0, 1, 2} {
		t.Run(string(rune('0'+moves))+"-moves", func(t *testing.T) {
			withoutKind := coverageRequirementKindSchema(t, nil)
			withKind := coverageRequirementKindSchema(t, "behavior")
			withOtherKind := coverageRequirementKindSchema(t, "structure")
			pmdoctest.UseBlockSchema(t, withoutKind)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			issue := apitest.CreateInteractionIssue(t, handler, "COVSCHEMA", "Coverage under one schema", requirement(0))
			target := "/api/v1/issues/" + issue.Key + "/coverage"
			before := apitest.SchemaPageRequest(t, handler, target)
			if before.Code != http.StatusOK || !bytes.Contains(before.Body.Bytes(), []byte(`"text_tree"`)) {
				t.Fatalf("coverage fixture: %d %s", before.Code, before.Body.Bytes())
			}
			reads := 0
			wrapped := &apitest.TypedSchemaInstallDocs{API: api.ServerDepsForTest(served).Docs, Artifact: issue.PrimaryArtifactID}
			api.ServerDepsForTest(served).Docs = wrapped
			wrapped.After = func() {
				reads++
				if reads > moves {
					return
				}
				next := withKind
				if reads == 2 {
					next = withOtherKind
				}
				if err := pmdoc.Install(next); err != nil {
					t.Error(err)
				}
				if _, err := apitest.ReplaceDocumentText(database, wrapped.API, issue.PrimaryArtifactID, requirement(reads), model.Actor{Kind: "user", ID: "alice"}); err != nil {
					t.Errorf("reword the requirement beside the read: %v", err)
				}
			}
			response := apitest.SchemaPageRequest(t, handler, target)
			wrapped.After = nil
			if reads != moves+1 {
				t.Fatalf("typed selection read %d times, want %d", reads, moves+1)
			}
			stable := apitest.SchemaPageRequest(t, handler, target)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), stable.Body.Bytes()) {
				t.Fatalf("coverage mixed attempts: %d %s; stable %d %s", response.Code, response.Body.Bytes(), stable.Code, stable.Body.Bytes())
			}
			coverage := apitest.DecodeBody[displaymodel.IssueCoverage](t, stable)
			if len(coverage.Requirements) != 1 || coverage.Requirements[0].BlockID != "r" || coverage.Requirements[0].Text != texts[moves] || len(coverage.Requirements[0].TextTree) == 0 {
				t.Fatalf("the accepted coverage must keep requirement r and its paragraph tree: %+v", coverage.Requirements)
			}
		})
	}
}

func coverageRequirementKindSchema(t *testing.T, kind any) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the coverage fixture's schema: %v", err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name != "requirement" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			attribute := &schema.Types[index].Attributes[attr]
			if attribute.Name == "kind" {
				attribute.Default = kind
				return schema
			}
		}
	}
	t.Fatal("the coverage fixture's schema declares no requirement kind attribute")
	return schema
}
