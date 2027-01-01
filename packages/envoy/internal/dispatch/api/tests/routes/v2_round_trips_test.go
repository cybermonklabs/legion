//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

var mintedBlockID = regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// TestMarkdownRoundTripRefusesWhatAnUploadRefusesForItsText (tests/documents) sends every text of the
// table to /api/v1. The /api/v2 routes run the same check, so each is sent the table's first text of
// each code, and a text that only a new document refuses goes both ways: its two answers differ, so a
// route that does not pass new_document on fails.
// If this test fails because it is brittle, delete it.
func TestTheV2RoundTripsRefuseEachTextAsTheirV1RoutesDo(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	v2Code := map[string]string{}
	for _, code := range apicode.All() {
		if code.InV1() && code.InV2() {
			v2Code[fmt.Sprintf("%d %s", code.V1Status(), code.V1Name())] = code.Name()
		}
	}
	roundTripV2 := func(t *testing.T, kind, text string, newDocument bool) *httptest.ResponseRecorder {
		t.Helper()
		pattern, body := "/api/v2/markdown-round-trips", map[string]any{"markdown": text}
		if kind == "file" {
			pattern, body = "/api/v2/markdown-file-round-trips", map[string]any{"file": []byte(text)}
		}
		if newDocument {
			body["new_document"] = true
		}
		return apitest.DispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
	}
	sent, bothWays := map[string]bool{}, map[string]bool{}
	for _, test := range testserver.RoundTripRefusals(t) {
		for _, kind := range test.Sent {
			if sent[kind+" "+test.Code] {
				continue
			}
			sent[kind+" "+test.Code] = true
			ways := []bool{true}
			if test.Scope == apitest.NewDocumentScope {
				ways, bothWays[kind] = []bool{true, false}, true
			}
			for _, newDocument := range ways {
				t.Run(fmt.Sprintf("%s, %s, new_document %v", test.Name, kind, newDocument), func(t *testing.T) {
					t.Parallel()
					v1 := apitest.RoundTripOf(t, handler, kind, test.Text, newDocument)
					v2 := roundTripV2(t, kind, test.Text, newDocument)
					if v1.Code == http.StatusOK {
						minted := func(answered *httptest.ResponseRecorder) string {
							return mintedBlockID.ReplaceAllString(apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, answered).Markdown, "#minted")
						}
						if v2.Code != http.StatusOK || minted(v2) != minted(v1) {
							t.Fatalf("the v2 round trip of the %s, new_document %v: status=%d body=%.300s, want /api/v1's 200 %.300s",
								kind, newDocument, v2.Code, v2.Body.String(), v1.Body.String())
						}
						return
					}
					v1Code, _ := testserver.RefusalOf(t, v1)
					code, _ := testserver.RefusalOf(t, v2)
					want, known := v2Code[fmt.Sprintf("%d %s", v1.Code, v1Code)]
					if !known || v2.Code != v1.Code || code != want {
						t.Fatalf("the v2 round trip of the %s, new_document %v: %d %s, want /api/v1's %d %s as /api/v2 names it",
							kind, newDocument, v2.Code, code, v1.Code, v1Code)
					}
					if mark, v1Mark := v2.Header().Get(contracts.TextRefusalHeader), v1.Header().Get(contracts.TextRefusalHeader); mark != v1Mark {
						t.Fatalf("the v2 round trip's refusal of the %s, new_document %v, carries %s %q, want /api/v1's %q",
							kind, newDocument, contracts.TextRefusalHeader, mark, v1Mark)
					}
				})
			}
		}
	}
	for _, kind := range []string{"inline", "file"} {
		if !bothWays[kind] {
			t.Errorf("no text was sent as %s with and without new_document", kind)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestEachRoundTripIgnoresAU0000InAMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const text = "# Plan\n\nShip the **parser**.\n"
	var first string
	for _, route := range []struct {
		pattern, member string
		text            any
	}{
		{apitest.MarkdownRoundTripPattern, "markdown", text},
		{"/api/v2/markdown-round-trips", "markdown", text},
		{apitest.FileRoundTripPattern, "file", []byte(text)},
		{"/api/v2/markdown-file-round-trips", "file", []byte(text)},
	} {
		answered := apitest.DispatchRequest(t, handler, http.MethodPost, route.pattern,
			map[string]any{route.member: route.text, "note": "a\x00b"}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("POST %s with a U+0000 in an undeclared member answered %d %s, want 200",
				route.pattern, answered.Code, answered.Body.String())
		}
		markdown := apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, answered).Markdown
		if first == "" {
			if markdown == "" {
				t.Fatalf("POST %s answered the empty markdown for %q", route.pattern, text)
			}
			first = markdown
		}
		if markdown != first {
			t.Errorf("POST %s answered the markdown %q, want %q, the answer of POST %s", route.pattern, markdown, first, apitest.MarkdownRoundTripPattern)
		}
	}
}
