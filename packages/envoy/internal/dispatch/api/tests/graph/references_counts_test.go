//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func referenceSectionsForTest(t *testing.T) (http.Handler, string, string) {
	t.Helper()
	handler := testserver.NewTestHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Independent source for inbound links",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create source issue: %d %s", response.Code, response.Body)
	}
	other := apitest.DecodeBody[model.Issue](t, response)
	both := apitest.CreateReferenceAPIComment(t, handler, other.Key, "A link back to dispatch://"+issue.Key)
	apitest.CreateReferenceAPIComment(t, handler, other.Key, "Incoming only: dispatch://"+issue.Key)
	out := apitest.CreateReferenceAPIComment(t, handler, other.Key, "Outgoing only")
	apitest.CreateReferenceAPIComment(t, handler, issue.Key,
		"dispatch://"+other.Key+"/comment/"+both.ID+" dispatch://"+other.Key+"/comment/"+out.ID)
	return handler, issue.Key, both.ID
}

func TestReferencesCountsOnlyEqualSectionsOfWholeAnswer(t *testing.T) {
	t.Parallel()
	type counts struct {
		Outgoing  int  `json:"references_count"`
		Incoming  int  `json:"referenced_by_count"`
		Truncated bool `json:"truncated"`
	}
	raw, err := os.ReadFile("../../../../../../contracts/fixtures/references-sections.json")
	if err != nil {
		t.Fatal(err)
	}
	var want counts
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	handler, key, _ := referenceSectionsForTest(t)
	whole := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest", "")
	if whole.Code != http.StatusOK {
		t.Fatalf("whole references: %d %s", whole.Code, whole.Body)
	}
	full := apitest.DecodeBody[model.IssueReferences](t, whole)
	if len(full.Links) != 2 || len(full.LinkedFrom) != 2 {
		t.Fatalf("seeded %d outgoing and %d incoming links; want two each", len(full.Links), len(full.LinkedFrom))
	}
	read := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest&counts=only", "")
	if read.Code != http.StatusOK {
		t.Fatalf("reference counts: %d %s", read.Code, read.Body)
	}
	if got := apitest.DecodeBody[counts](t, read); got != want {
		t.Fatalf("disclosure counts = %+v, want %+v", got, want)
	}
	if fields := apitest.DecodeBody[map[string]any](t, read); len(fields) != 3 {
		t.Fatalf("counts answer carried more than the three fields: %v", fields)
	}
}

func TestReferencesDirectionPages(t *testing.T) {
	t.Parallel()
	type item struct {
		Row            model.ReferenceLink `json:"row"`
		AlsoReferences bool                `json:"also_references"`
	}
	handler, key, both := referenceSectionsForTest(t)
	whole := apitest.DecodeBody[model.IssueReferences](t, apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest", ""))
	if len(whole.Links) != 2 || len(whole.LinkedFrom) != 2 {
		t.Fatalf("seeded %d outgoing and %d incoming links; want two each", len(whole.Links), len(whole.LinkedFrom))
	}
	for _, query := range []struct {
		params string
		id     string
		total  int
		offset int
	}{
		{"direction=out&limit=1&offset=0", whole.Links[0].Node.ID, 2, 0},
		{"direction=out&limit=1&offset=1", whole.Links[1].Node.ID, 2, 1},
	} {
		read := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest&"+query.params, "")
		got := apitest.DecodeBody[core.PageForTest[item]](t, read)
		if read.Code != http.StatusOK || len(got.Items) != 1 || got.Total != query.total || got.Offset != query.offset || got.Limit != 1 {
			t.Fatalf("%s answered %d %+v; want one row at %d of %d", query.params, read.Code, got, query.offset, query.total)
		}
		if got.Items[0].Row.Node.ID != query.id || got.Items[0].AlsoReferences != (query.id == both) {
			t.Fatalf("%s answered the wrong row: %+v", query.params, got.Items[0])
		}
	}
	read := apitest.IssueReferencesQueryRequest(t, handler, key, "versions=latest&direction=in&limit=1", "")
	got := apitest.DecodeBody[core.PageForTest[item]](t, read)
	if read.Code != http.StatusOK || len(got.Items) != 1 || got.Total != 1 || got.Items[0].Row.Node.ID == both {
		t.Fatalf("incoming page must exclude the row already shown under References: %d %+v", read.Code, got)
	}
}
