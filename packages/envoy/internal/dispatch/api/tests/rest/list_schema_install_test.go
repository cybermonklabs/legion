//go:build testhooks

package rest_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// A schema install changes the ETag of an unchanged comment list, so neither a kept list answer
// nor a client's copy answers a list drawn under the previous schema.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestACommentListAfterASchemaInstallAnswersANewETag(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "A list after an install", "Spec.\n")
	target := "/api/v1/issues/" + issue.Key + "/comments"
	if response := apitest.SessionRequest(t, handler, http.MethodPost, target, map[string]any{"body": ":::callout{#c1}\nInside the callout.\n:::\n", "actor": apitest.SessionActor()}); response.Code >= http.StatusMultipleChoices {
		t.Fatalf("post the comment: status=%d body=%s, want it written", response.Code, response.Body.String())
	}
	before := apitest.ListETagOf(t, apitest.SessionRequest(t, handler, http.MethodGet, target, nil), "the comment list before the install")
	if again := apitest.ListETagOf(t, apitest.SessionRequest(t, handler, http.MethodGet, target, nil), "the comment list read again"); again != before {
		t.Fatalf("an unchanged comment list answered ETag %s, then %s, want the same", before, again)
	}
	formatted := func() string {
		return testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}).Body.String()
	}
	if held := formatted(); !strings.Contains(held, `"callout"`) || strings.Contains(held, `"kind":"note"`) {
		t.Fatalf("the formatted comment list before the install reads %s, want the callout with no kind", held)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes a callout's kind creatable: %v", err)
	}
	if after := apitest.ListETagOf(t, apitest.SessionRequest(t, handler, http.MethodGet, target, nil), "the comment list after the install"); after == before {
		t.Errorf("the comment list after the install answered the ETag %s it answered before it", after)
	}
	if after := formatted(); !strings.Contains(after, `"kind":"note"`) {
		t.Errorf("the formatted comment list after the install reads %s, want the callout with the kind of the installed schema", after)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTheInboxAfterASchemaInstallDrawsItsAsksUnderTheInstalledSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "An Inbox after an install", "Spec.\n")
	if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": ":::callout{#c1}\nInside the callout?\n:::\n", "asked_of": "alice", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("ask the question: status=%d body=%s", response.Code, response.Body.String())
	}
	targets := []string{"/api/v1/inbox", "/api/v2/me/inbox"}
	for _, target := range targets {
		if held := apitest.TreesRequest(t, handler, target, true).Body.String(); !strings.Contains(held, `"type":"callout"`) || strings.Contains(held, `"kind":"note"`) {
			t.Fatalf("%s before the install reads %s, want the callout with no kind", target, held)
		}
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes a callout's kind creatable: %v", err)
	}
	for _, target := range targets {
		if after := apitest.TreesRequest(t, handler, target, true).Body.String(); !strings.Contains(after, `"kind":"note"`) {
			t.Errorf("%s after the install reads %s, want the callout with the kind of the installed schema", target, after)
		}
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAPriorityDescriptionAfterASchemaInstallIsJudgedUnderTheInstalledSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentBlocks))
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{
		"id": "hosts", "title": "Hosts", "description": ":::callout{#c1}\n- first host\n:::\n",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the priority: status=%d body=%s", response.Code, response.Body.String())
	}
	requireExact := func(when string, want bool) {
		t.Helper()
		rows := apitest.DecodeBody[displaymodel.Priorities](t, apitest.TreesRequest(t, handler, "/api/v1/priorities", true)).Priorities
		if len(rows) != 1 || rows[0].DescriptionTreeExact == nil {
			t.Fatalf("%s the list answers %+v, want the one priority and whether its description is read exactly", when, rows)
		}
		if got := *rows[0].DescriptionTreeExact; got != want {
			t.Errorf("%s the description is read exactly: %t, want %t", when, got, want)
		}
	}
	requireExact("before the install", true)
	if err := pmdoc.Install(pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)); err != nil {
		t.Fatalf("install the schema whose callout holds paragraphs alone: %v", err)
	}
	requireExact("after the install", false)
}
