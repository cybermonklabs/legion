//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestTheV2PersonNodesAreACrossProjectListInTheEnvelope(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	first := apitest.CreateInteractionIssue(t, handler, "PAGE", "A person's page", "# Spec\n\nA passage.\n")
	second := apitest.CreateInteractionIssue(t, handler, "OTHER", "Another project's issue", "# Spec\n\nA passage.\n")
	for _, issue := range []string{first.Key, second.Key} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Bob's remark on " + issue}, "bob"); response.Code != http.StatusCreated {
			t.Fatalf("bob's comment on %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
	}
	type pageV2 struct {
		Items  []core.PersonNodeForTest `json:"items"`
		Total  int                      `json:"total"`
		Limit  int                      `json:"limit"`
		Offset int                      `json:"offset"`
	}
	read := func(target string) pageV2 {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
		for _, member := range []string{`"rows"`, `"person"`} {
			if strings.Contains(response.Body.String(), member+":") {
				t.Fatalf("GET %s answers %s beside the envelope: %s", target, member, response.Body.String())
			}
		}
		return apitest.DecodeBody[pageV2](t, response)
	}

	every := read("/api/v2/nodes?person=bob")
	if every.Total != 2 || len(every.Items) != 2 || every.Limit != 50 || every.Offset != 0 {
		t.Fatalf("bob's nodes = %+v, want his two comments in the envelope at limit 50, offset 0", every)
	}
	if paged := read("/api/v2/nodes?person=bob&limit=1&offset=1"); paged.Total != 2 || len(paged.Items) != 1 ||
		paged.Items[0].ID != every.Items[1].ID || paged.Limit != 1 || paged.Offset != 1 {
		t.Fatalf("bob's nodes at limit 1, offset 1 = %+v, want the second of %+v", paged, every.Items)
	}
	if read("/api/v2/nodes?person=bob&limit=200").Limit != 200 {
		t.Fatal("a limit of 200, the bound, is not taken")
	}
	past := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person=bob&limit=201", nil, "alice")
	if past.Code != http.StatusBadRequest || apitest.ResponseCode(t, past) != "INVALID_LIMIT" {
		t.Fatalf("a limit of 201: status=%d body=%s, want 400 INVALID_LIMIT", past.Code, past.Body.String())
	}

	if one := read("/api/v2/nodes?person=bob&project=PAGE"); one.Total != 1 || len(one.Items) != 1 ||
		!strings.HasPrefix(one.Items[0].Href, "/issues/"+first.Key+"/") {
		t.Fatalf("bob's nodes of PAGE = %+v, want his one comment on %s", one, first.Key)
	}
	if both := read("/api/v2/nodes?person=bob&project=PAGE&project=OTHER"); both.Total != 2 {
		t.Fatalf("bob's nodes of PAGE and OTHER = %+v, want both comments", both)
	}
	if none := read("/api/v2/nodes?person=bob&project=NONE"); none.Total != 0 || len(none.Items) != 0 {
		t.Fatalf("bob's nodes of a project he wrote nothing in = %+v, want no row", none)
	}
	bad := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person=bob&project=not+a+key", nil, "alice")
	if bad.Code != http.StatusBadRequest || apitest.ResponseCode(t, bad) != "INVALID_PROJECT" {
		t.Fatalf("a project that is no key: status=%d body=%s, want 400 INVALID_PROJECT", bad.Code, bad.Body.String())
	}

	for _, target := range []string{"/api/v2/nodes", "/api/v2/nodes?person=", "/api/v2/nodes?person=+"} {
		unnamed := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if unnamed.Code != http.StatusBadRequest || apitest.ResponseCode(t, unnamed) != "INVALID_QUERY" {
			t.Fatalf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, unnamed.Code, unnamed.Body.String())
		}
	}
	if nobody := read("/api/v2/nodes?person=nobody-at-all"); nobody.Total != 0 || len(nobody.Items) != 0 {
		t.Fatalf("a login nobody holds on /api/v2 = %+v, want the empty page", nobody)
	}
	missingV1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/people/nobody-at-all/nodes", nil, "alice")
	if missingV1.Code != http.StatusNotFound || apitest.ResponseCode(t, missingV1) != "NOT_FOUND" {
		t.Fatalf("a login nobody holds on /api/v1: status=%d body=%s, want 404 NOT_FOUND", missingV1.Code, missingV1.Body.String())
	}
	v1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/people/bob/nodes", nil, "alice")
	if v1.Code != http.StatusOK || !strings.Contains(v1.Body.String(), `"rows"`) || strings.Contains(v1.Body.String(), `"items"`) {
		t.Fatalf("bob's page on /api/v1: status=%d body=%s, want main's answer under rows", v1.Code, v1.Body.String())
	}
	if answer := apitest.DecodeBody[core.PersonNodesForTest](t, v1); answer.Person != "bob" || answer.Total != 2 || len(answer.Rows) != 2 {
		t.Fatalf("bob's page on /api/v1 = %+v, want his two comments", answer)
	}
}
