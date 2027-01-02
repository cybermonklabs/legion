//go:build testhooks

package graph_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnUploadKeepsAReferenceStyleLink(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	const (
		content = "See [text][ref].\n\n[TODO]: fix\n\n[old]: https://example.com/b\n\n[ref]: https://example.com/a\n"
		stored  = "See [text](https://example.com/a).\n\n\\[TODO]: fix\n\n\\[old]: https://example.com/b\n"
		address = "https://example.com/a"
	)
	type markdownAnswer struct {
		Markdown string `json:"markdown"`
	}
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"

	upload := apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]string{"name": "links.md", "content": content}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("the upload answers %d %s, want 201", upload.Code, upload.Body)
	}
	if compared, err := graphkit.StoredMarkdownForTest(t.Context(), doctext.Go(), content); err != nil || compared != stored {
		t.Errorf("the search for duplicates compares %q (%v), want the text the upload stores", compared, err)
	}
	id := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, upload).Artifact.ID
	text := apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+id+"?include=text", true)
	if got := apitest.DecodeBody[markdownAnswer](t, text).Markdown; got != stored {
		t.Fatalf("the document stores %q, want %q", got, stored)
	}
	requireLinkInTree(t, text, "markdown_tree", "text", address)

	comment := apitest.PostTrees(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": content}, true, http.StatusCreated)
	requireLinkInTree(t, comment, "body_tree", "text", address)

	roundTrip := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": content}, "alice")
	if roundTrip.Code != http.StatusOK || apitest.DecodeBody[markdownAnswer](t, roundTrip).Markdown != stored {
		t.Fatalf("the round-trip route answers %d %s, want 200 and %q", roundTrip.Code, roundTrip.Body, stored)
	}

	replacement := apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]any{
		"name": "links.md", "content": content, "precondition": apitest.UploadBaseNamed(t, handler, artifacts, "links.md"),
	}, "alice")
	if replacement.Code != http.StatusCreated {
		t.Fatalf("the replacement upload answers %d %s, want 201", replacement.Code, replacement.Body)
	}
	if got := apitest.DecodeBody[markdownAnswer](t, apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+id+"?include=text", false)).Markdown; got != stored {
		t.Fatalf("the document stores %q after the replacement upload, want %q", got, stored)
	}

	const aroundALine = "[a]: /u\n(one (two\n[b]: /v\n[c]: /w"
	for name, content := range map[string]string{"line.md": aroundALine, "part.md": "[a]: /u\n\"words\" [b]: /v\n"} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]string{"name": name, "content": content}, "alice")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "line 2 ") {
			t.Errorf("the upload of %q answers %d %s, want 400 naming line 2", content, refused.Code, refused.Body)
		}
	}
	kept := ""
	for _, test := range []struct{ name, content, stored string }{
		{"text.md", "text\n[a]: /u\n", "text \\[a]: /u\n"},
		{"address.md", "[https://a.test]: https://b.test\n", "\\[https://a.test]: https://b.test\n"},
		{"label.md", "[see https://x.test/1]: /u\n", "\\[see https://x.test/1]: /u\n"},
		{
			"beside.md", "See [x][a].\n\n[https://a.test]: https://b.test\n[see https://x.test/1]: /u\n[a]: /v\n",
			"See [x](/v).\n\n\\[https://a.test]: https://b.test\n\n\\[see https://x.test/1]: /u\n",
		},
		{"title.md", "# [x][r]\n\nText.\n\n[r]: /u \"one\ntwo\"\n", "# [x](/u \"one&#10;two\")\n\nText.\n"},
		{"image.md", "![x][img]\n\n[img]: /i.png\n", "![x](/i.png)\n"},
		{"linked.md", "# [![x](/i.png)][r]\n\n[r]: /u \"one\ntwo\"\n", "# [![x](/i.png)](/u \"one&#10;two\")\n"},
		{"kept.md", "See [x][a].\n\n[a]: /u\nThis line stays.\n", "See [x](/u).\n\nThis line stays.\n"},
	} {
		taken := apitest.DispatchRequest(t, handler, http.MethodPost, artifacts, map[string]string{"name": test.name, "content": test.content}, "alice")
		if taken.Code != http.StatusCreated {
			t.Fatalf("the upload of %q answers %d %s, want 201", test.content, taken.Code, taken.Body)
		}
		kept = apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, taken).Artifact.ID
		if got := apitest.DecodeBody[markdownAnswer](t, apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+kept+"?include=text", false)).Markdown; got != test.stored {
			t.Errorf("the upload of %q stores %q, want %q", test.content, got, test.stored)
		}
	}

	refused := testserver.RefuseEdit(t, handler, kept, map[string]any{"ops": []map[string]any{{"op": "replace", "find": "This line stays.", "with": aroundALine}}})
	if !strings.Contains(refused.Error, "line 2 ") {
		t.Errorf("the edit that would lose a line answers %q, want it refused naming line 2", refused.Error)
	}
	edit := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+kept+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "This line stays.", "with": "[TODO]: fix"}},
	}, "alice")
	if edit.Code != http.StatusOK {
		t.Fatalf("the edit to a definition that no link uses answers %d %s, want 200", edit.Code, edit.Body)
	}
	const want = "See [x](/u).\n\n\\[TODO]: fix\n"
	if got := apitest.DecodeBody[markdownAnswer](t, apitest.TreesRequest(t, handler, "/api/v2/artifacts/"+kept+"?include=text", false)).Markdown; got != want {
		t.Errorf("the document stores %q after the edit, want %q", got, want)
	}
}

func requireLinkInTree(t *testing.T, response *httptest.ResponseRecorder, field, text, address string) {
	t.Helper()
	raw, held := apitest.ValueAt(t, response, field)
	if !held {
		t.Fatalf("the answer carries no %s: %s", field, response.Body)
	}
	type node struct {
		Text  string `json:"text"`
		Marks []struct {
			Type  string         `json:"type"`
			Attrs map[string]any `json:"attrs"`
		} `json:"marks"`
		Content []json.RawMessage `json:"content"`
	}
	for unread := []json.RawMessage{raw}; len(unread) > 0; unread = unread[1:] {
		var read node
		if err := json.Unmarshal(unread[0], &read); err != nil {
			t.Fatalf("read %s: %v", unread[0], err)
		}
		for _, mark := range read.Marks {
			if read.Text == text && mark.Type == "link" && mark.Attrs["href"] == address {
				return
			}
		}
		unread = append(unread, read.Content...)
	}
	t.Fatalf("%s holds no link from %q to %s: %s", field, text, address, raw)
}
