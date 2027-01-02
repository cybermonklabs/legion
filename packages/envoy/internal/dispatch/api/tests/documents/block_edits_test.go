//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDocumentEditsAddressBlocksByID(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const ask = ":::ask{#decision urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich transport?\n:::\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Block edits", "# Title\n\n"+ask+"\nContext ends with no drift.\n\n1. only\n")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "decision", "Which transport?")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var listID string
	for _, block := range blocks {
		if block.Type == "ordered_list" {
			listID = block.ID
		}
	}
	if listID == "" {
		t.Fatalf("blocks = %#v, want an ordered_list", blocks)
	}

	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{
			{"op": "move", "block": "decision", "after": "no drift."},
			{"op": "delete", "block": listID},
		},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":2`) {
		t.Fatalf("block edits: status=%d body=%s", edited.Code, edited.Body.String())
	}
	const served = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"
	if text, want := apitest.AgentText(t, handler, issue.PrimaryArtifactID), "# Title\n\nContext ends with no drift.\n\n"+served+"\nasks:\n#decision state=\"open\"\n"; text != want {
		t.Fatalf("after block edits = %q, want %q", text, want)
	}

	for _, test := range []struct {
		name   string
		op     map[string]any
		status int
		code   string
		detail string
	}{
		{name: "anchor inside the moved block", op: map[string]any{"op": "move", "block": "decision", "after": "transport"}, status: http.StatusBadRequest, code: "INVALID_OP", detail: `field \"after\"`},
		{name: "unknown block", op: map[string]any{"op": "delete", "block": "missing"}, status: http.StatusNotFound, code: "TARGET_NOT_FOUND", detail: `block \"missing\"`},
		{name: "move without an anchor", op: map[string]any{"op": "move", "block": "decision"}, status: http.StatusBadRequest, code: "INVALID_OP", detail: "after or before"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops":          []map[string]any{test.op},
				"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
			}, "alice")
			body := response.Body.String()
			if response.Code != test.status || !strings.Contains(body, `"code":"`+test.code+`"`) || !strings.Contains(body, test.detail) {
				t.Fatalf("%s: status=%d body=%s", test.name, response.Code, body)
			}
		})
	}
}

func TestDocumentEditsReplaceBesideAnUnreadableBlockIsAccepted(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unreadable block", "Intro.\n\nfoo <div>x</div> bar\n\nOther text.\n\nqux <p>y</p> end\n")
	edit := func(op map[string]any) *httptest.ResponseRecorder {
		return apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{"ops": []map[string]any{op}})
	}
	refusedAsBlockHTML := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code == http.StatusOK {
			stored, readErr := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			_, _, _, uploadErr := pmdoc.ParseWritten(stored, nil)
			t.Fatalf("%s: edit stored %q (read error %v); an upload returns %v; want 400 INVALID_OP, got %s",
				what, stored, readErr, uploadErr, response.Body.String())
		}
		apitest.RequireRefusal(t, what, response, "INVALID_OP",
			"the markdown the document would be stored as cannot be read back: outside Proof schema: block HTML is not accepted by Proof")
	}
	refusedAsBlockHTML("delete leaving block HTML", edit(map[string]any{"op": "delete", "find": "foo "}))
	apitest.ReplaceTextAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "foo ", "")
	for _, op := range []map[string]any{
		{"op": "replace", "find": "Other text.", "with": "Changed."},
		{"op": "replace", "find": "bar", "with": "baz"},
	} {
		if replaced := edit(op); replaced.Code != http.StatusOK {
			t.Fatalf("replace %v: status=%d body=%s", op, replaced.Code, replaced.Body.String())
		}
	}
	refusedAsBlockHTML("delete leaving a second unreadable block", edit(map[string]any{"op": "delete", "find": "qux "}))
}

func TestADocumentWithManyCommentsOnAParagraphIsSentBackAndEdited(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const comments = 12
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Many comments", "Intro.\n\nThe *first* and the **second** word.\n")
	for index := range comments {
		apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": fmt.Sprintf("Comment %d.", index), "anchor": map[string]any{"artifact": "spec", "quote": "The first and the second word."},
		}, "alice")
	}
	marked := func(when string) {
		t.Helper()
		if listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/comments", nil, "alice"); strings.Count(listed.Body.String(), `"orphaned":false`) < comments {
			t.Errorf("%s: %s, want the %d comments on their words", when, listed.Body.String(), comments)
		}
	}
	marked("before the document is sent back")
	read := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	sent := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": read, "precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if sent.Code != http.StatusOK && sent.Code != http.StatusCreated {
		t.Fatalf("the document sent back as it was read: status=%d body=%s", sent.Code, sent.Body.String())
	}
	marked("after the document is sent back")
	edited := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{"ops": []map[string]any{{"op": "replace", "find": "second", "with": "last"}}})
	if edited.Code != http.StatusOK {
		t.Fatalf("an edit of the commented paragraph: status=%d body=%s", edited.Code, edited.Body.String())
	}
	if text, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), strings.Replace(read, "second", "last", 1); text != want {
		t.Errorf("after the edit the document reads %q, want %q", text, want)
	}
}

func TestDocumentEditsBesideAnUnstampedBrowserBlockAreAccepted(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		damage         func(*testing.T, *pmdoc.Node)
	}{
		{"block HTML", "foo <div>x</div> bar\n", func(t *testing.T, added *pmdoc.Node) {
			if !apitest.ReplaceInTextRun(added, "foo ", "") {
				t.Fatal("the browser's paragraph has no lead to remove")
			}
		}},
		{"stale spread", "- one\n- two\n", func(_ *testing.T, added *pmdoc.Node) {
			item := added.Children[0].Children[1]
			attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
			attrs.Spread = pmdoc.Some(true)
			item.Attrs.Core = attrs
		}},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				documentService, handler, _ := testserver.BrowserDocumentService(t)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unstamped browser block", "Intro.\n\nOther text.\n")
				added, err := pmdoc.Parse(test.markdown)
				if err != nil {
					t.Fatal(err)
				}
				test.damage(t, added)
				pmdoc.Walk(added, func(node *pmdoc.Node) bool {
					node.Attrs.BlockID = pmdoc.Attr[string]{}
					return true
				})
				peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
				testcleanup.Add(t, peer.Close)
				peer.Edit(t, func(tree *pmdoc.Node) error {
					tree.Children = append(tree.Children, added.Children...)
					return nil
				})
				peer.Barrier(t)
				browserTree, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
				if err != nil {
					t.Fatal(err)
				}
				if block := browserTree.Children[len(browserTree.Children)-1]; block.ID() != "" {
					t.Fatalf("the browser-added block already has id %q; the test must run before settlement", block.ID())
				}
				before, token, err := documentService.TextWithToken(context.Background(), issue.PrimaryArtifactID)
				if err != nil {
					t.Fatal(err)
				}
				if verdict, err := pmdoc.RefuseMisreadStored(nil, "", browserTree, before, nil); err != nil || verdict.Refusal == nil {
					t.Fatalf("the browser block has no stored-text mismatch to excuse: verdict=%+v error=%v", verdict, err)
				}
				body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Other text.", "with": "Changed."}}}
				if conditional {
					body["precondition"] = map[string]any{"document": token}
				}
				replaced := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, body)
				if replaced.Code != http.StatusOK {
					t.Fatalf("edit beside the id-less browser block: status=%d body=%s, want 200 before settlement", replaced.Code, replaced.Body.String())
				}
				if stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); stored != strings.Replace(before, "Other text.", "Changed.", 1) {
					t.Fatalf("the edit stored %q, want only the other block changed in %q", stored, before)
				}
			})
		}
	}
}

func TestDocumentEditsBesideOldBlockHTMLStillRefuseANewMisread(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%v", conditional), func(t *testing.T) {
			documentService, handler, _ := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Old refusal and new mismatch", "Intro.\n\nfoo <div>x</div> bar\n\n- [ ] Done\n")
			apitest.ReplaceTextAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "foo ", "")
			before, token, err := documentService.TextWithToken(context.Background(), issue.PrimaryArtifactID)
			if err != nil {
				t.Fatal(err)
			}
			body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Done", "with": ""}}}
			if conditional {
				body["precondition"] = map[string]any{"document": token}
			}
			emptied := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, body)
			apitest.RequireRefusal(t, "emptying a task beside old block HTML", emptied, "INVALID_OP",
				"the markdown the document would be stored as reads back otherwise (a task item reads back as a plain list item)")
			if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
				t.Fatalf("the refused edit left %q, want %q", after, before)
			}
		})
	}
}

func TestDocumentEditsInsideAListHoldingOldBlockHTMLAreJudged(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%v", conditional), func(t *testing.T) {
			documentService, handler, _ := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Old refusal inside a list", "Intro.\n\n- foo <div>x</div> bar\n- [ ] Done\n- baz <p>y</p> end\n")
			apitest.ReplaceTextAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "foo ", "")
			before, token, err := documentService.TextWithToken(context.Background(), issue.PrimaryArtifactID)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := pmdoc.ParseWritten(before, nil); err == nil {
				t.Fatalf("the browser's text %q has no refused block", before)
			}
			edit := func(op map[string]any) *httptest.ResponseRecorder {
				body := map[string]any{"ops": []map[string]any{op}}
				if conditional {
					body["precondition"] = map[string]any{"document": token}
				}
				return apitest.EditDocument(t, handler, issue.PrimaryArtifactID, body)
			}
			for _, refused := range []struct {
				what, message string
				op            map[string]any
			}{
				{"emptying a task in the list holding old block HTML",
					"the markdown the document would be stored as reads back otherwise (a task item reads back as a plain list item)",
					map[string]any{"op": "replace", "find": "Done", "with": ""}},
				{"block HTML in another item of that list",
					"the markdown the document would be stored as cannot be read back: outside Proof schema: block HTML is not accepted by Proof",
					map[string]any{"op": "delete", "find": "baz "}},
			} {
				apitest.RequireRefusal(t, refused.what, edit(refused.op), "INVALID_OP", refused.message)
				if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
					t.Fatalf("%s left %q, want %q", refused.what, after, before)
				}
			}
			if renamed := edit(map[string]any{"op": "replace", "find": "Done", "with": "Finished"}); renamed.Code != http.StatusOK {
				t.Fatalf("renaming the task in the list holding old block HTML: status=%d body=%s, want 200", renamed.Code, renamed.Body.String())
			}
			if stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); stored != strings.Replace(before, "Done", "Finished", 1) {
				t.Fatalf("the rename stored %q, want only the task renamed in %q", stored, before)
			}
		})
	}
}

func TestDocumentEditsBesideARefusedCodeLanguageStillJudgeTheTask(t *testing.T) {
	t.Parallel()
	for _, language := range []string{`a\*`, "a&#42;"} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", language, conditional), func(t *testing.T) {
				documentService, handler, _ := testserver.BrowserDocumentService(t)
				issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Refused code language", "Intro.\n\n- [ ] Done\n- Code:\n\n  ```go\n  value\n  ```\n")
				peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
				testcleanup.Add(t, peer.Close)
				peer.Edit(t, func(tree *pmdoc.Node) error {
					found := false
					pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
						if node.Type == "code_block" {
							node.Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some(language)}
							found = true
							return false
						}
						return true
					})
					if !found {
						return fmt.Errorf("the browser's list has no code block")
					}
					return nil
				})
				peer.Barrier(t)
				before, token, err := documentService.TextWithToken(context.Background(), issue.PrimaryArtifactID)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, _, err := pmdoc.ParseWritten(before, nil); err == nil || !strings.Contains(err.Error(), "a code block whose language holds a backslash escape or a character reference") {
					t.Fatalf("the browser's text %q returned %v, want its refused code language", before, err)
				}
				edit := func(with string) *httptest.ResponseRecorder {
					body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Done", "with": with}}}
					if conditional {
						body["precondition"] = map[string]any{"document": token}
					}
					return apitest.EditDocument(t, handler, issue.PrimaryArtifactID, body)
				}
				apitest.RequireRefusal(t, "emptying a task beside a refused code language", edit(""), "INVALID_OP",
					"the markdown the document would be stored as reads back otherwise (a task item reads back as a plain list item)")
				if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
					t.Fatalf("the refused task edit left %q, want %q", after, before)
				}
				if renamed := edit("Finished"); renamed.Code != http.StatusOK {
					t.Fatalf("renaming a task beside a refused code language: status=%d body=%s, want 200", renamed.Code, renamed.Body.String())
				}
				if stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); stored != strings.Replace(before, "Done", "Finished", 1) {
					t.Fatalf("the accepted edit stored %q, want only the task renamed", stored)
				}
			})
		}
	}
}

func TestDocumentEditsKeepTableCellHTMLBesideAnOldRefusedParagraph(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
	}{
		{"list", "Intro.\n\n- foo <div>x</div> bar\n\n  | Key | Value |\n  | --- | --- |\n  | A | Cell. |\n"},
		{"quote", "Intro.\n\n> foo <div>x</div> bar\n>\n> | Key | Value |\n> | --- | --- |\n> | A | Cell. |\n"},
	} {
		for _, target := range []string{"Key", "Cell."} {
			for _, conditional := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/conditional=%v", test.name, target, conditional), func(t *testing.T) {
					documentService, handler, _ := testserver.BrowserDocumentService(t)
					issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cell HTML beside an old refusal", test.markdown)
					apitest.ReplaceTextAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "foo ", "")
					before, token, err := documentService.TextWithToken(context.Background(), issue.PrimaryArtifactID)
					if err != nil {
						t.Fatal(err)
					}
					if _, _, _, err := pmdoc.ParseWritten(before, nil); err == nil || !strings.Contains(err.Error(), "block HTML") {
						t.Fatalf("the browser's text %q returned %v, want its old block-HTML refusal", before, err)
					}
					const with = "<div>x</div>"
					body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": target, "with": with}}}
					if conditional {
						body["precondition"] = map[string]any{"document": token}
					}
					replaced := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, body)
					if replaced.Code != http.StatusOK {
						t.Fatalf("inline HTML in a table cell beside old block HTML: status=%d body=%s, want 200", replaced.Code, replaced.Body.String())
					}
					if stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); stored != strings.Replace(before, target, with, 1) {
						t.Fatalf("the cell edit stored %q, want only %q replaced by %q", stored, target, with)
					}
				})
			}
		}
	}
}

func TestDocumentEditsRefuseBlockHTMLWithAdviceToKeepItInsideALine(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TA", "block HTML", "Intro.\n\nBody.\n")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "<div>x</div>"}},
	}, "alice")
	body := response.Body.String()
	if response.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) {
		t.Fatalf("replace: status=%d body=%s", response.Code, body)
	}
	for _, want := range []string{"HTML", "inside a line"} {
		if !strings.Contains(body, want) {
			t.Fatalf("refusal %s lacks %q", body, want)
		}
	}
	if strings.Contains(body, "*ast.") {
		t.Fatalf("refusal %s names a Go type", body)
	}
}

func TestAdjacentListsAnEditLeavesReadBackAsTwoLists(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for index, test := range []struct {
		name, spec, want string
		op               map[string]any
		accept           string
		items            int
	}{
		{name: "a delete of the paragraph between them", spec: "- a\n\nBetween.\n\n- b\n", want: "- a\n\n* b\n",
			op: map[string]any{"op": "delete", "find": "Between."}},
		{name: "a replace that empties the paragraph between them", spec: "- a\n\nBetween.\n\n- b\n", want: "- a\n\n\n\n* b\n",
			op: map[string]any{"op": "replace", "find": "Between.", "with": ""}},
		{name: "an insert of a list before one", spec: "Intro.\n\n- y\n", want: "Intro.\n\n- x\n\n* y\n",
			op: map[string]any{"op": "insert", "after": "Intro.", "markdown": "- x"}},
		{name: "an insert of an ordered list before one", spec: "Intro.\n\n1. y\n", want: "Intro.\n\n1. x\n\n1) y\n",
			op: map[string]any{"op": "insert", "after": "Intro.", "markdown": "1. x"}},
		{name: "an accepted list over the paragraph before one", spec: "Intro.\n\nBody.\n\n- y\n", want: "Intro.\n\n- x\n\n* y\n",
			accept: "- x\n"},
		{name: "a delete beside a list whose item opens with a rule", spec: "- a\n\nBetween.\n\n- ***\n", want: "- a\n\n* ---\n",
			op: map[string]any{"op": "delete", "find": "Between."}},
		{name: "a delete beside a list whose later item opens with a rule", spec: "- a\n\nBetween.\n\n- b\n- ***\n", want: "- a\n\n* b\n* ---\n",
			op: map[string]any{"op": "delete", "find": "Between."}, items: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "AL"+string(rune('A'+index)), test.name, test.spec)
			if test.accept != "" {
				created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": "Body."},
					"suggestion": map[string]string{"replace_with": test.accept}, "actor": apitest.SessionActor(),
				})
				if created.Code != http.StatusCreated {
					t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
				}
				comment := apitest.DecodeBody[model.Comment](t, created)
				if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
					t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
				}
			} else {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops":          []map[string]any{test.op},
					"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
				}, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("edit: status=%d body=%s", response.Code, response.Body.String())
				}
			}
			markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
			if markdown != test.want {
				t.Fatalf("stored %q, want %q", markdown, test.want)
			}
			back, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("stored %q does not read back: %v", markdown, err)
			}
			lists, items := 0, 0
			for _, block := range back.Children {
				if block.Type == "bullet_list" || block.Type == "ordered_list" {
					lists++
					items += len(block.Children)
				}
			}
			if lists != 2 {
				t.Fatalf("stored %q reads back holding %d lists, want 2", markdown, lists)
			}
			if want := max(test.items, 2); items != want {
				t.Fatalf("stored %q reads back holding %d items, want %d", markdown, items, want)
			}
		})
	}
}

func TestDocumentEditsEmptyingAContainersParagraphIsTaken(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for index, test := range []struct{ name, spec string }{
		{"a list item", "- Body.\n- two\n"},
		{"a blockquote", "Intro.\n\n> Body.\n"},
		{"a typed block", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n"},
		{"a list item holding more", "- Body.\n\n  ```\n  code\n  ```\n"},
		{"a list, a callout's only block", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- Body.\n:::\n"},
		{"a blockquote, a callout's only block", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n> Body.\n:::\n"},
		{"a list item's first paragraph of two", "- Body.\n\n  more\n- two\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "T"+string(rune('A'+index)), test.name, test.spec)
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": ""}},
			}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("replace: status=%d body=%s", response.Code, response.Body.String())
			}
			markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
			back, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("stored %q does not read back: %v", markdown, err)
			}
			if strings.Contains(markdown, "Body.") {
				t.Fatalf("stored %q still holds the emptied text", markdown)
			}
			again, err := pmdoc.Render(back)
			if err != nil || again != markdown {
				t.Fatalf("stored %q reads back as %q (%v)", markdown, again, err)
			}
		})
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TZ", "an ask's only option", "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- Body.\n:::\n")
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": ""}},
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_ASK_BLOCK"`) {
		t.Fatalf("emptying an ask's only option: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestDocumentEditsEmptyingAListItemsFirstParagraphKeepsTheItem(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	for index, test := range []struct {
		name, spec, with, want string
		items                  []string
	}{
		{"a rule after it", "- Body.\n\n  ***\n- two\n", "", "- ***\n- two\n", []string{"", "two"}},
		{"a rule an edit does not touch", "- ***\n\nBody.\n", "x", "- ***\n\nx\n", []string{""}},
		{"a task over a sublist", "- [ ] Body.\n  - sub\n", "", "- - sub\n", []string{"", "sub"}},
		{"a task over a code block", "- [ ] Body.\n\n  ```\n  code\n  ```\n", "", "- ```\n  code\n  ```\n", []string{""}},
		{"a checked task over a sublist", "- [x] Body.\n  - [ ] sub\n", "", "- - [ ] sub\n", []string{"", "[ ] sub"}},
		{"a task over a checked sublist beside a checked task", "- [ ] Body.\n  - [x] sub\n- [x] Sibling\n", "", "- - [x] sub\n- [x] Sibling\n",
			[]string{"", "[x] sub", "[x] Sibling"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "L"+string(rune('A'+index)), test.name, test.spec)
			peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
			testcleanup.Add(t, peer.Close)
			response := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": test.with}},
			})
			if response.Code != http.StatusOK {
				t.Fatalf("replace: status=%d body=%s", response.Code, response.Body.String())
			}
			markdown := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
			if markdown != test.want {
				t.Fatalf("stored %q, want %q", markdown, test.want)
			}
			stored, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("stored %q does not read back: %v", markdown, err)
			}
			peer.Barrier(t)
			live, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatalf("read the browser peer's tree: %v", err)
			}
			for name, tree := range map[string]*pmdoc.Node{"the stored text": stored, "the live tree": live} {
				if items := listItemBoxes(tree); !slices.Equal(items, test.items) {
					t.Errorf("%s holds the list items %q, want %q", name, items, test.items)
				}
			}
			storedRendering, storedErr := pmdoc.Render(stored)
			liveRendering, liveErr := pmdoc.Render(live)
			if storedErr != nil || liveErr != nil || liveRendering != storedRendering {
				t.Errorf("the live tree renders as %q (%v), the stored text's tree as %q (%v)", liveRendering, liveErr, storedRendering, storedErr)
			}
		})
	}
	issue := apitest.CreateInteractionIssue(t, handler, "LZ", "a task holding no other block", "- [ ] Body.\n- [x] two\n")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	emptied := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": ""}},
	})
	apitest.RequireRefusal(t, "emptying a task holding no other block", emptied, "INVALID_OP",
		"the markdown the document would be stored as reads back otherwise (a task item reads back as a plain list item)")
	if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("the refused edit left %q, want %q", after, before)
	}
}

func TestDocumentEditsOfAnItemBesideAnEmptiedTaskKeepItsBox(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "LS", "a sibling of an emptied task", "- [ ] Task\n  - sub\n- [x] Body.\n")
	peer := apitest.ConnectBrowserPeer(t, documentService, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	const emptiedWords = "Task"
	peer.Edit(t, func(tree *pmdoc.Node) error {
		if !apitest.ReplaceInTextRun(tree, emptiedWords, "") {
			return fmt.Errorf("no text run of the browser peer's document holds %q", emptiedWords)
		}
		return nil
	})
	peer.Barrier(t)
	const emptied = "- - sub\n"
	if stored, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), emptied+"- [x] Body.\n"; stored != want {
		t.Fatalf("after the browser emptied the task the document reads %q, want %q", stored, want)
	}
	response := apitest.EditDocument(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "Changed."}},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("replace beside the emptied task: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	if stored, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), emptied+"- [x] Changed.\n"; stored != want {
		t.Fatalf("the edit stored %q, want %q", stored, want)
	}
	peer.Barrier(t)
	live, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser peer's tree: %v", err)
	}
	if items, want := listItemBoxes(live), []string{"[ ] ", "sub", "[x] Changed."}; !slices.Equal(items, want) {
		t.Errorf("the live tree holds the list items %q, want %q", items, want)
	}
}

func listItemBoxes(tree *pmdoc.Node) []string {
	var items []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "list_item" {
			return true
		}
		item := pmdoc.TextContent(node.Children[0])
		attrs, _ := node.Attrs.Core.(pmdoc.ListItemAttrs)
		if checked, task := attrs.Checked.Get(); task {
			box := "[ ] "
			if checked {
				box = "[x] "
			}
			item = box + item
		}
		items = append(items, item)
		return true
	})
	return items
}

func TestDocumentEditsWriteAColonLineIntoCodeInsideATypedBlock(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now()), MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	const (
		direct         = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n```\nBody.\n```\n:::\n\nAfter.\n"
		listItem       = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- item\n  ```\n  Body.\n  ```\n:::\n\nAfter.\n"
		quoted         = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n> ```\n> Body.\n> ```\n:::\n\nAfter.\n"
		outside        = "Intro.\n\n```\nBody.\n```\n\nAfter.\n"
		calloutInQuote = "Intro.\n\n> :::callout{#c1 kind=\"note\" title=\"T\"}\n> ```\n> Body.\n> ```\n> :::\n\nAfter.\n"
		calloutInItem  = "Intro.\n\n- item\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  ```\n  Body.\n  ```\n  :::\n\nAfter.\n"
	)
	text := func(artifactID string) string {
		markdown, err := documentService.Text(context.Background(), artifactID)
		if err != nil {
			t.Fatal(err)
		}
		return markdown
	}
	readsBack := func(markdown, code, fence string) {
		t.Helper()
		back, err := pmdoc.Parse(markdown)
		if err != nil || len(back.Children) != 3 {
			t.Fatalf("%q does not read back as three blocks (%v)", markdown, err)
		}
		var got string
		pmdoc.Walk(back, func(node *pmdoc.Node) bool {
			if node.Type == "code_block" && got == "" {
				got = node.Children[0].Text
			}
			return true
		})
		if got != code {
			t.Fatalf("%q reads back holding the code %q, want %q", markdown, got, code)
		}
		if fence != "" && !strings.Contains(markdown, "\n"+fence+"callout{") && !strings.Contains(markdown, " "+fence+"callout{") {
			t.Fatalf("%q does not open the callout with %s", markdown, fence)
		}
	}
	for index, test := range []struct{ name, spec, with, fence string }{
		{"a closing line", direct, "a\n:::\nb", "::::"},
		{"with a trailing space", direct, "a\n::: \nb", "::::"},
		{"opening the code", direct, ":::\nb", "::::"},
		{"ending the code", direct, "a\n:::", "::::"},
		{"indented two spaces", direct, "a\n  :::\nb", "::::"},
		{"indented three spaces", direct, "a\n   :::\nb", "::::"},
		{"four colons", direct, "a\n::::\nb", ":::::"},
		{"in a list item's code", listItem, "a\n:::\nb", "::::"},
		{"indented one space in a list item's code", listItem, "a\n :::\nb", "::::"},
		{"a tab in code in a callout in a blockquote", calloutInQuote, "a\n\t:::\nb", "::::"},
		{"a tab in code in a callout in a list item", calloutInItem, "a\n\t:::\nb", "::::"},
		{"a space and a tab in code in a callout in a list item", calloutInItem, "a\n \t:::\nb", "::::"},
		{"a line of four colons ending in CR LF", direct, "a\r\n::::\r\nb", ":::::"},
		{"a line ending in CR LF in a callout in a list item", calloutInItem, "a\r\n :::\r\nb", "::::"},
		{"indented four spaces", direct, "a\n    :::\nb", ":::"},
		{"indented a tab", direct, "a\n\t:::\nb", ":::"},
		{"a no-break space after the colons in a list item's code", listItem, "a\n:::\u00a0\nb", ":::"},
		{"indented two spaces in a list item's code", listItem, "a\n  :::\nb", ":::"},
		{"in a blockquote's code", quoted, "a\n:::\nb", ":::"},
		{"in code outside a typed block", outside, "a\n:::\nb", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "E"+string(rune('A'+index)), "colons in code", test.spec)
			edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": test.with}},
			}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("replace: status=%d body=%s", edited.Code, edited.Body.String())
			}
			readsBack(text(issue.PrimaryArtifactID), lineending.ToLF(test.with), test.fence)
			suggested := apitest.CreateInteractionIssue(t, handler, "S"+string(rune('A'+index)), "colons in code", test.spec)
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+suggested.Key+"/comments", map[string]any{
				"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": "Body."},
				"suggestion": map[string]string{"replace_with": test.with}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)
			if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			readsBack(text(suggested.PrimaryArtifactID), lineending.ToLF(test.with), test.fence)
		})
	}
}

func TestAcceptingASuggestionStoresBlocksTheDocumentReadsBack(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now()), MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	const (
		paragraph  = "Intro.\n\nBody.\n\nAfter.\n"
		listItem   = "Intro.\n\n- Body.\n- two\n"
		longItem   = "Intro.\n\n- Body.\n\n  more\n- two\n"
		ordered    = "Intro.\n\n1. Body.\n2. two\n"
		nestedItem = "Intro.\n\n- Body.\n  - nested\n- two\n"
		blockquote = "Intro.\n\n> Body.\n"
		callout    = "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n"
		footnote   = "x[^1]\n\n[^1]: Body.\n"
		code       = "Intro.\n\n```\nBody.\n```\n"
	)
	text := func(artifactID string) string {
		markdown, err := documentService.Text(context.Background(), artifactID)
		if err != nil {
			t.Fatal(err)
		}
		return markdown
	}
	suggest := func(t *testing.T, key, spec, with string) (issueKey, artifactID string, comment model.Comment) {
		t.Helper()
		issue := apitest.CreateInteractionIssue(t, handler, key, "accept "+with, spec)
		created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": "Body."},
			"suggestion": map[string]string{"replace_with": with}, "actor": apitest.SessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
		}
		return issue.Key, issue.PrimaryArtifactID, apitest.DecodeBody[model.Comment](t, created)
	}
	for index, test := range []struct{ name, spec, with, want string }{
		{"text", paragraph, "Changed.", "Intro.\n\nChanged.\n\nAfter.\n"},
		{"a rule over a paragraph", paragraph, "***", "Intro.\n\n---\n\nAfter.\n"},
		{"dashes over a paragraph", paragraph, "---", "Intro.\n\n---\n\nAfter.\n"},
		{"dashes inside a paragraph", "Intro.\n\nSay Body. now.\n\nAfter.\n", "---", "Intro.\n\nSay&#32;\n\n---\n\n&#32;now.\n\nAfter.\n"},
		{"a list over a paragraph", paragraph, "- a", "Intro.\n\n- a\n\nAfter.\n"},
		{"two paragraphs over one", paragraph, "a\n\nb", "Intro.\n\na\n\nb\n\nAfter.\n"},
		{"dashes inside a line", paragraph, "--- a note", "Intro.\n\n--- a note\n\nAfter.\n"},
		{"text in a list item", listItem, "Changed.", "Intro.\n\n- Changed.\n- two\n"},
		{"two paragraphs in a list item", listItem, "a\n\nb", "Intro.\n\n- a\n\n  b\n- two\n"},
		{"a rule in a list item", listItem, "***", "Intro.\n\n- ***\n- two\n"},
		{"a list in a list item", listItem, "- a", "Intro.\n\n- - a\n- two\n"},
		{"code in a list item", listItem, "```\nc\n```", "Intro.\n\n- ```\n  c\n  ```\n- two\n"},
		{"a list in a list item holding two paragraphs", longItem, "- a", "Intro.\n\n- - a\n\n  more\n- two\n"},
		{"a list in an ordered item", ordered, "- a", "Intro.\n\n1. - a\n2. two\n"},
		{"nothing in a list item", listItem, "", "Intro.\n\n- \n- two\n"},
		{"nothing in a list item holding two paragraphs", longItem, "", "Intro.\n\n- more\n- two\n"},
		{"nothing in a list item holding a nested list", nestedItem, "", "Intro.\n\n- - nested\n- two\n"},
		{"a heading in a list item holding a nested list", nestedItem, "# H", "Intro.\n\n- # H\n  - nested\n- two\n"},
		{"code in a list item holding a nested list", nestedItem, "```\nc\n```", "Intro.\n\n- ```\n  c\n  ```\n  - nested\n- two\n"},
		{"code text ending in a backslash and a line break", code, "x\\\n", "Intro.\n\n```\nx\\\n```\n"},
		{"code text ending in spaces and a line break", code, "x  \n", "Intro.\n\n```\nx  \n```\n"},
		{"a whitespace line in a list item's code", "- ```\n  Body.\n  ```\n", " ", "- ```\n   \n  ```\n"},
		{"a form-feed line in a list item's code", "- ```\n  a\n  Body.\n  b\n  ```\n", "\f", "- ```\n  a\n  \f\n  b\n  ```\n"},
		{"a no-break space line in a list item's code", "- ```\n  a\n  Body.\n  b\n  ```\n", "\u00a0", "- ```\n  a\n  \u00a0\n  b\n  ```\n"},
		{"a vertical tab line in a list item's code", "- ```\n  a\n  Body.\n  b\n  ```\n", "\v", "- ```\n  a\n  \v\n  b\n  ```\n"},
		{"an ideographic space line in a list item's code", "- ```\n  a\n  Body.\n  b\n  ```\n", "\u3000", "- ```\n  a\n  \u3000\n  b\n  ```\n"},
		{"nothing between no-break spaces on a line of a list item's code", "- ```\n  \u00a0Body.\u00a0\n  ```\n", "", "- ```\n  \u00a0\u00a0\n  ```\n"},
		{"text ending in a whitespace line at the end of a list item's code", "- ```\n  Body.\n  ```\n", "x\n  ", "- ```\n  x\n    \n  ```\n"},
		{"nothing over an indented line of a list item's code", "- item\n\n  ```\n    Body.\n  ```\n", "", "- item\n\n  ```\n    \n  ```\n"},
		{"two paragraphs beside an item holding a nested list", "- Body.\n- two\n  - nested\n", "x\n\ny", "- x\n\n  y\n- two\n  - nested\n"},
		{"two paragraphs beside an item holding a quote, in an ordered list", "1. Body.\n2. two\n   > q\n", "x\n\ny", "1. x\n\n   y\n2. two\n   > q\n"},
		{"nothing in a footnote definition", footnote, "", "x[^1]\n\n[^1]: \n"},
		{"a rule in a footnote definition", footnote, "***", "x[^1]\n\n[^1]: ---\n"},
		{"a list in a footnote definition", footnote, "- a", "x[^1]\n\n[^1]: - a\n"},
		{"front matter over an opening heading", "# Body.\n\nText.\n", "---\nstatus: draft\n---\n\n# Body.", "---\nstatus: draft\n---\n\n# Body.\n\nText.\n"},
		{"front matter over an opening paragraph", "Body.\n\nAfter.\n", "---\ntitle: x\n---\n\nBody.", "---\ntitle: x\n---\n\nBody.\n\nAfter.\n"},
		{"colons in a paragraph", paragraph, ":::\nb", "Intro.\n\n\\::: b\n\nAfter.\n"},
		{"colons in a blockquote", blockquote, ":::\nb", "Intro.\n\n> \\::: b\n"},
		{"colons in a callout", callout, ":::", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n\\:::\n:::\n"},
		{"nothing over a document's only paragraph", "Body.\n", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			issueKey, artifactID, comment := suggest(t, "K"+string(rune('A'+index/26))+string(rune('A'+index%26)), test.spec, test.with)
			if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			if after := text(artifactID); after != test.want {
				t.Fatalf("after accepting = %q, want %q", after, test.want)
			}
			if test.with == "" {
				return
			}
			_, token, err := documentService.TextWithToken(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			seeded := testserver.SeedUploadedDocument(t, handler, issueKey, "seeded.md", test.want)
			if _, readBack, err := documentService.TextWithToken(context.Background(), seeded); err != nil || readBack != token {
				t.Fatalf("the accepted document's token = %s, but its markdown reads back as %s (%v)", token, readBack, err)
			}
		})
	}
	opening := map[string]string{}
	for index, with := range []string{"---", "***"} {
		_, artifactID, comment := suggest(t, "H"+string(rune('A'+index)), "# Body.\n\nText.\n", with)
		if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
			t.Fatalf("accept %q: status=%d body=%s", with, accepted.Code, accepted.Body.String())
		}
		opening[with] = text(artifactID)
	}
	if opening["---"] != opening["***"] {
		t.Fatalf("accepting `---` over an opening heading = %q, want what `***` writes, %q", opening["---"], opening["***"])
	}
}

type acceptCase struct{ name, spec, quote, with, emptied, refill, says, want string }

func checkAccept(t *testing.T, handler http.Handler, documentService *docs.Service, key string, test acceptCase) {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, key, test.name, test.spec)
	if test.emptied != "" {
		apitest.ReplaceTextAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, test.emptied, test.refill)
	}
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": test.quote},
		"suggestion": map[string]string{"replace_with": test.with}, "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	before, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	stored, token, err := documentService.TextWithToken(context.Background(), issue.PrimaryArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	if test.says != "" {
		if accepted.Code != http.StatusBadRequest || !strings.Contains(accepted.Body.String(), `"code":"INVALID_OP"`) || !strings.Contains(accepted.Body.String(), test.says) {
			t.Fatalf("accept: status=%d body=%s, want 400 INVALID_OP saying %q", accepted.Code, accepted.Body.String(), test.says)
		}
		if stored != before {
			t.Fatalf("after refused accept = %q, want unchanged %q", stored, before)
		}
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
		if read.Code != http.StatusOK || apitest.DecodeBody[model.Comment](t, read).Resolved {
			t.Fatalf("suggestion after refusal: status=%d body=%s, want it open", read.Code, read.Body.String())
		}
		return
	}
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if stored != test.want {
		t.Fatalf("after accepting = %q, want %q", stored, test.want)
	}
	if test.with == "" || test.emptied != "" {
		return
	}
	seeded := testserver.SeedUploadedDocument(t, handler, issue.Key, "seeded.md", stored)
	if _, readBack, err := documentService.TextWithToken(context.Background(), seeded); err != nil || readBack != token {
		t.Fatalf("the accepted document's token = %s, but its markdown reads back as %s (%v)", token, readBack, err)
	}
}

func TestAcceptingASuggestionIsJudgedByTheDocumentItStores(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	const (
		callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::"
		task    = "leaves blocks the document reads back otherwise (a task item reads back as a plain list item); reject the suggestion"
	)
	unchecked := apitest.CreateInteractionIssue(t, handler, "LR", "an edit emptying a task item", "- [ ] Done\n\nBody.\n")
	emptied := apitest.EditDocument(t, handler, unchecked.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Done", "with": ""}},
	})
	apitest.RequireRefusal(t, "empty Done", emptied, "INVALID_OP",
		"the markdown the document would be stored as reads back otherwise (a task item reads back as a plain list item)")
	for index, test := range []acceptCase{
		{name: "a list before a list", spec: "Intro.\n\nBody.\n\n- y\n", quote: "Body.", with: "- x", want: "Intro.\n\n- x\n\n* y\n"},
		{name: "a list after a list", spec: "Intro.\n\n- y\n\nBody.\n", quote: "Body.", with: "- x", want: "Intro.\n\n- y\n\n* x\n"},
		{name: "an ordered list before an ordered list", spec: "Intro.\n\nBody.\n\n1. y\n", quote: "Body.", with: "1. x", want: "Intro.\n\n1. x\n\n1) y\n"},
		{name: "two bullet lists", spec: "Intro.\n\nBody.\n\nAfter.\n", quote: "Body.", with: "- a\n\n* b", want: "Intro.\n\n- a\n\n* b\n\nAfter.\n"},
		{name: "nothing between two lists", spec: "- a\n\nBody.\n\n- b\n", quote: "Body.", want: "- a\n\n\n\n* b\n"},
		{name: "text joining a list item to the paragraph before a list", spec: "- y\n- Body.\n\nAfter here.\n\n- z\n", quote: "Body. After", with: "x", want: "- y\n- x here.\n\n* z\n"},
		{name: "a list beside a callout's rewrite, before a list", spec: "- y\n\n" + callout + "\n", quote: "Body.", with: "- x\n\n" + callout, want: "- y\n\n* x\n\n" + callout + "\n"},
		{name: "a list consuming a callout beside a list", spec: "Intro.\n\n" + callout + "\n\n- After here.\n", quote: "Body. After", with: "- a", want: "Intro.\n\n- a\n\n* &#32;here.\n"},
		{name: "nothing in a task item", spec: "- [ ] Body.\n- [x] two\n", quote: "Body.", says: task},
		{name: "nothing in a task item, in a document already reading another back as a plain item", spec: "- [ ] Done\n\nIntro.\n\n- [ ] Body.\n", quote: "Body.", emptied: "Done", says: task},
		{name: "text in a document already reading a task item back as a plain item", spec: "- [ ] Done\n\nBody.\n", quote: "Body.", emptied: "Done", with: "Changed.", want: "- \n\nChanged.\n"},
		{name: "text beside a task item already read back as plain, in its list", spec: "- [ ] Gone.\n- [x] Body.\n\nAfter.\n", quote: "Body.", emptied: "Gone.", with: "Changed.", want: "- \n- [x] Changed.\n\nAfter.\n"},
		{name: "nothing in a task item, in a list already reading another back as plain", spec: "- [ ] Gone.\n- [x] Body.\n", quote: "Body.", emptied: "Gone.", says: task},
		{name: "two paragraphs in a task item, in a list already reading another back as plain", spec: "- [ ] Gone.\n- [x] Body.\n\nAfter.\n", quote: "Body.", emptied: "Gone.", with: "two\n\nparas", want: "- \n- [x] two\n\n  paras\n\nAfter.\n"},
		{name: "text from code into the paragraph after it", spec: "Intro.\n\n```\nabc\n```\n\nNext here.\n", quote: "abc Next", with: "x", want: "Intro.\n\n```\nx here.\n```\n"},
		{name: "text from a list item's code into the next item", spec: "- ```\n  abc\n  ```\n- Next\n", quote: "abc Next", with: "x", want: "- ```\n  x\n  ```\n"},
		{name: "text ending in a break from code through the whole next paragraph", spec: "Intro.\n\n```\nabc\n```\n\nNext here.\n", quote: "abc Next here.", with: "x\n", want: "Intro.\n\n```\nx\n```\n"},
		{name: "text ending in a break from a list item's code through the whole next item", spec: "- ```\n  abc\n  ```\n- Next\n", quote: "abc Next", with: "x\n", want: "- ```\n  x\n  ```\n"},
		{name: "text ending in breaks from a list item's code through a whole nested item", spec: "- ```\n  abc\n  ```\n  - Next\n", quote: "abc Next", with: "x\n\n", want: "- ```\n  x\n  ```\n"},
		{name: "text ending in a break from a list item's code through the item's whole paragraph", spec: "- ```\n  abc\n  ```\n\n  Next\n", quote: "abc Next", with: "x\n", want: "- ```\n  x\n  ```\n"},
		{name: "text ending in a line of spaces from a list item's code through the whole next item, which keeps them", spec: "- ```\n  abc\n  ```\n- Next\n", quote: "abc Next", with: "x\n  ", want: "- ```\n  x\n    \n  ```\n"},
		{name: "a table with an unaligned column over a paragraph", spec: "Intro.\n\nBody.\n", quote: "Body.", with: "| a | b |\n| --- | :---: |\n| c | d |", want: "Intro.\n\n| a | b |\n| --- | :---: |\n| c | d |\n"},
		{name: "text from code into a table cell", spec: "Intro.\n\n```\nabc\n```\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "X", want: "Intro.\n\n```\nX\n```\n\n|  | b |\n| :--- | :--- |\n| c | d |\n"},
		{name: "text from a paragraph into a table cell", spec: "Intro abc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "x", want: "Intro x\n\n|  | b |\n| :--- | :--- |\n| c | d |\n"},
		{name: "text from code in a callout into a table after the callout", spec: ":::callout{#c1 kind=\"note\" title=\"T\"}\n```\nabc\n```\n:::\n\n| Next | b |\n| :--- | :--- |\n| x | y |\n", quote: "abc Next", with: "x", want: ":::callout{#c1 kind=\"note\" title=\"T\"}\n```\nx\n```\n:::\n\n|  | b |\n| :--- | :--- |\n| x | y |\n"},
		{name: "text from code emptying the next task item ahead of its nested list", spec: "```\nabc\n```\n\n- [ ] Next\n  - child\n", quote: "abc Next", with: "x", says: task},
		{name: "text from one table through the next table's header row", spec: "| AAA | BBB |\n| :--- | :--- |\n| CCC | DDD |\n\n| EEE | FFF |\n| :--- | :--- |\n| GGG | HHH |\n", quote: "DDD EEE FFF", with: "x", says: "leaves text the document reads back as another block where it lands"},
		{name: "text from one table's cell into the next table's body", spec: "| AAA | BBB |\n| :--- | :--- |\n| CCC | DDD |\n\n| EEE | FFF |\n| :--- | :--- |\n| GGG | HHH |\n", quote: "DD EEE FFF GG", with: "x", says: "leaves text the document reads back as another block where it lands"},
		{name: "text from one one-column table into the next", spec: "| AA |\n| :--- |\n| BB |\n\n| CC |\n| :--- |\n| DD |\n", quote: "BB CC", with: "x", says: "leaves text the document reads back as another block where it lands"},
		{name: "a list from a whole list item into a table cell", spec: "- abc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "- a", says: "writes a bullet list in this list item, which the document cannot read back there"},
		{name: "a list over three whole textblocks into a table cell", spec: "abc\n\nMid\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Mid Next", with: "- a", says: "writes a bullet list in this document, which the document cannot read back there"},
		{name: "a list from a whole heading into a table cell", spec: "# abc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "- a", want: "- a\n\n|  | b |\n| :--- | :--- |\n| c | d |\n"},
		{name: "a list from one character into a paragraph into a table cell", spec: "Xabc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "- a", says: "writes a bullet list in this document, which the document cannot read back there"},
		{name: "two paragraphs from one character into a paragraph into a table cell", spec: "Xabc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "a\n\nb", says: "writes two paragraphs in this document, which the document cannot read back there"},
		{name: "a heading from one character into a paragraph into a table cell", spec: "Xabc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "# H", says: "writes a heading in this document, which the document cannot read back there"},
		{name: "a list from one character into a heading into a table cell", spec: "# Xabc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "- a", says: "writes a bullet list in this document, which the document cannot read back there"},
		{name: "a list from part of a paragraph into a table cell", spec: "Intro abc\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "- a", says: "writes a bullet list in this document, which the document cannot read back there"},
		{name: "a list from a callout's paragraph into a table cell", spec: ":::callout{#c1 kind=\"note\" title=\"T\"}\nabc\n:::\n\n| Next | b |\n| :--- | :--- |\n| c | d |\n", quote: "abc Next", with: "- a", says: "writes a bullet list in this callout, which the document cannot read back there"},
		{name: "a list from two characters into a heading into a table's first cell", spec: "# PPP\n\n| AAA | BBB |\n| :--- | :--- |\n| CCC | DDD |\n", quote: "PP AAA", with: "- a", says: "writes a bullet list in this document, which the document cannot read back there"},
		{name: "text from a body row's last cell into the next body row's first cell", spec: "| AAA | BBB |\n| :--- | :--- |\n| CCC | DDD |\n| EEE | FFF |\n", quote: "DD EE", with: "x", says: "leaves text the document reads back as another block where it lands (the table row's end reads back as a table cell)"},
		{name: "text from the header row's last cell into the first body row's first cell", spec: "| AAA | BBB |\n| :--- | :--- |\n| CCC | DDD |\n", quote: "BB CC", with: "x", want: "| AAA | BxC |\n| :--- | :--- |\n| DDD |  |\n"},
		{name: "a list from a body cell into the next row's cell", spec: "| H | I |\n| :--- | :--- |\n| c | aa |\n| bb e | f |\n", quote: "aa bb", with: "- a", says: "writes a bullet list in this table cell, which the document cannot read back there (the table row's end reads back as a table cell)"},
		{name: "a list over a table's first header cell", spec: "| Body. | b |\n| :---: | --- |\n| x | y |\n", quote: "Body.", with: "- a", says: "writes a bullet list in this table header, which the document cannot read back there"},
		{name: "quotes landing in a quote 60 deep, past 100 blocks", spec: strings.Repeat("> ", 60) + "Body.\n", quote: "Body.", with: strings.Repeat("> ", 50) + "x", says: "writes a blockquote in this blockquote, which the document cannot read back there (outside Proof schema: the result nests 110 blocks inside one another; a document nests at most 100 blocks"},
		{name: "text ending in a break over code that already ends in one", spec: "Intro.\n\n```\nabc\n```\n", quote: "abc", emptied: "abc", refill: "abc\n", with: "xyz\n", want: "Intro.\n\n```\nxyz\n\n```\n"},
		{name: "text beside code the document already writes with ending breaks", spec: "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n\n```\nc\n```\n:::\n", quote: "Body.", emptied: "c", refill: "c\n\n", with: "Changed.", want: "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nChanged.\n\n```\nc\n\n\n```\n:::\n"},
		{name: "text in a paragraph whose last line break the document leaves out", spec: "Body. more\\\nxyz\n\nAfter.\n", quote: "Body.", emptied: "xyz", with: "Changed.", want: "Changed. more\n\nAfter.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkAccept(t, handler, documentService, "L"+string(rune('A'+index/26))+string(rune('A'+index%26)), test)
		})
	}
}

func TestASuggestionsBlocksOverAHeadingsTextStandInItsPlace(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now()), MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	const (
		spec     = "# Back-links in issue specs\n\n## Summary\n\nEach spec shows a link back.\n\n## Back-link\n\nPart of DEMO-3. Parent: none.\n"
		backLink = "## Back-link\n\nPart of DEMO-3. Parent: none.\n\n"
		rest     = "\n\nEach spec shows a link back.\n\n## Back-link\n\nPart of DEMO-3. Parent: none.\n"
	)
	for index, test := range []acceptCase{
		{name: "a section above a heading, each heading written with its #s", spec: spec, quote: "Summary", with: backLink + "## Summary",
			want: "# Back-links in issue specs\n\n" + backLink + "## Summary" + rest},
		{name: "the heading's text written without its #s, as a paragraph", spec: spec, quote: "Summary", with: backLink + "Summary",
			want: "# Back-links in issue specs\n\n" + backLink + "Summary" + rest},
		{name: "the moved heading emptied where it stood, which stays as its #s alone", spec: spec, quote: "## Back-link", with: "",
			want: "# Back-links in issue specs\n\n## Summary\n\nEach spec shows a link back.\n\n## \n\nPart of DEMO-3. Parent: none.\n"},
		{name: "the moved paragraph emptied where it stood", spec: spec, quote: "Part of DEMO-3. Parent: none.", with: "",
			want: "# Back-links in issue specs\n\n## Summary\n\nEach spec shows a link back.\n\n## Back-link\n\n\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkAccept(t, handler, documentService, "M"+string(rune('A'+index)), test)
		})
	}
}

func TestAcceptingAnEmptySuggestionInATypedBlock(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now()), MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	for index, test := range []struct {
		name, spec, code, want string
	}{
		{"a top-level callout", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nBody.\n:::\n", "", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n\n:::\n"},
		{"a nested callout", "::::callout{#outer kind=\"note\" title=\"T\"}\n:::callout{#inner kind=\"note\" title=\"T\"}\nBody.\n:::\n::::\n", "", "::::callout{#outer kind=\"note\" title=\"T\"}\n:::callout{#inner kind=\"note\" title=\"T\"}\n\n:::\n::::\n"},
		{"a callout in a blockquote", "> :::callout{#c1 kind=\"note\" title=\"T\"}\n> Body.\n> :::\n", "", "> :::callout{#c1 kind=\"note\" title=\"T\"}\n> \n> :::\n"},
		{"a callout in a list item", "- Lead.\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  Body.\n  :::\n", "", "- Lead.\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  :::\n"},
		{"an ask", ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nBody.\n:::\n", "INVALID_ASK_BLOCK", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "T"+string(rune('A'+index)), "empty typed block", test.spec)
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": "Body."},
				"suggestion": map[string]string{"replace_with": ""}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)
			before, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if err != nil {
				t.Fatal(err)
			}
			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
			if test.code == "" {
				if accepted.Code != http.StatusOK {
					t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
				}
				if after, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || after != test.want {
					t.Fatalf("after accepting = %q (%v), want %q", after, err, test.want)
				}
				return
			}
			if accepted.Code != http.StatusBadRequest || !strings.Contains(accepted.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("accept: status=%d body=%s, want 400 %s", accepted.Code, accepted.Body.String(), test.code)
			}
			after, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if err != nil || after != before {
				t.Fatalf("after refused accept = %q (%v), want unchanged %q", after, err, before)
			}
			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
			if read.Code != http.StatusOK || apitest.DecodeBody[model.Comment](t, read).Resolved {
				t.Fatalf("suggestion after refusal: status=%d body=%s, want it open", read.Code, read.Body.String())
			}
		})
	}
}

func TestAcceptingASuggestionAroundATypedBlock(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now()), MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	const (
		callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\n"
		rewrite = callout + "Body2.\n:::\n\n- x\n"
	)
	for index, test := range []acceptCase{
		{name: "a list beside a list in a callout", spec: "Intro.\n\n" + callout + "Body.\n\n- y\n:::\n", quote: "Body.", with: "- x", want: "Intro.\n\n" + callout + "- x\n\n* y\n:::\n"},
		{name: "a list beside a list in a blockquote inside a callout", spec: callout + "> Body.\n>\n> - y\n:::\n", quote: "Body.", with: "- x", want: callout + "> - x\n> * y\n:::\n"},
		{name: "a callout rewritten beside a list in a blockquote", spec: "Intro.\n\n> " + callout + "> Body.\n> :::\n>\n> - y\n", quote: "Body.", with: rewrite,
			want: "Intro.\n\n> " + callout + "> Body2.\n> :::\n>\n> - x\n> * y\n"},
		{name: "an empty callout beside a callout rewritten in a list item", spec: "- Lead.\n\n  " + callout + "  Body.\n  :::\n", quote: "Body.",
			with: callout + "Re.\n:::\n\n:::callout{#c2 kind=\"note\" title=\"T\"}\n:::",
			want: "- Lead.\n\n  " + callout + "  Re.\n  :::\n\n  :::callout{#c2 kind=\"note\" title=\"T\"}\n  :::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkAccept(t, handler, documentService, "N"+string(rune('A'+index)), test)
		})
	}
}

func TestDocumentEditsReplaceInACodeBlockWritesWithAsSent(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now()), MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	for index, test := range []struct {
		name, spec, find, with, want string
	}{
		{"a yaml item's indentation", "Intro.\n\n```yaml\n  - name: a\n  - name: b\n```\n", "  - name: a", "  - name: c", "Intro.\n\n```yaml\n  - name: c\n  - name: b\n```\n"},
		{"indentation added to the whole block", "Intro.\n\n```\nfoo\n```\n", "foo", "  foo", "Intro.\n\n```\n  foo\n```\n"},
		{"a tab", "Intro.\n\n```\nfoo\n```\n", "foo", "\tfoo", "Intro.\n\n```\n\tfoo\n```\n"},
		{"four spaces", "Intro.\n\n```\nfoo\n```\n", "foo", "    foo", "Intro.\n\n```\n    foo\n```\n"},
		{"emphasis syntax", "Intro.\n\n```\nfoo\n```\n", "foo", "**x** and `y`", "Intro.\n\n```\n**x** and `y`\n```\n"},
		{"a reference and an escape", "Intro.\n\n```\nfoo\n```\n", "foo", "a &amp; b\\*c", "Intro.\n\n```\na &amp; b\\*c\n```\n"},
		{"HTML", "Intro.\n\n```\nfoo\n```\n", "foo", "<div>x</div>", "Intro.\n\n```\n<div>x</div>\n```\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, "C"+string(rune('A'+index)), test.name, test.spec)
			edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": test.find, "with": test.with}},
			}, "alice")
			if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"changed":true`) {
				t.Fatalf("replace: status=%d body=%s", edited.Code, edited.Body.String())
			}
			if markdown, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || markdown != test.want {
				t.Fatalf("after replace = %q (%v), want %q", markdown, err, test.want)
			}
		})
	}
	issue := apitest.CreateInteractionIssue(t, handler, "CS", "Suggestion in a code block", "Intro.\n\n```\nfoo\n```\n")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "indent it", "anchor": map[string]any{"artifact": "spec", "quote": "foo"},
		"suggestion": map[string]string{"replace_with": "  foo &amp; **x**"}, "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	if accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"); accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if markdown, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || markdown != "Intro.\n\n```\n  foo &amp; **x**\n```\n" {
		t.Fatalf("after accepting = %q (%v), want the replacement as sent", markdown, err)
	}
}

func TestDocumentEditsDeleteTableHeaderRowInPlace(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Table row edit", "| Key | Value |\n| --- | --- |\n| A10 | old |\n| A11 | new |\n")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var tableID string
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
			break
		}
	}
	if tableID == "" {
		t.Fatalf("blocks = %#v, want a table", blocks)
	}

	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete_row", "block": tableID, "index": 0}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":1`) {
		t.Fatalf("delete table header row: status=%d body=%s", edited.Code, edited.Body.String())
	}
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	const want = "| A10 | old |\n| --- | --- |\n| A11 | new |\n"
	if text.Markdown != want {
		t.Fatalf("after header-row deletion = %q, want %q", text.Markdown, want)
	}
	blocks = apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	for _, block := range blocks {
		if block.Type == "table" {
			if block.ID != tableID {
				t.Fatalf("table block id after row deletion = %q, want %q", block.ID, tableID)
			}
			return
		}
	}
	t.Fatalf("blocks after row deletion = %#v, want table %q", blocks, tableID)
}

func TestDocumentEditsRejectInvalidTableIndicesWithoutChangingDocument(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const markdown = "| Key | Value |\n| --- | --- |\n| A10 | old |\n| A11 | new |\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Table index edit", markdown)
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var tableID string
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
			break
		}
	}
	if tableID == "" {
		t.Fatalf("blocks = %#v, want a table", blocks)
	}
	const want = "| Key | Value |\n| --- | --- |\n| A10 | old |\n| A11 | new |\n"
	for _, test := range []struct {
		name     string
		hasIndex bool
		index    any
		detail   string
	}{
		{name: "missing", detail: "index is required"},
		{name: "negative", hasIndex: true, index: -1, detail: "index -1"},
		{name: "negative zero", hasIndex: true, index: json.RawMessage("-0"), detail: "index -0"},
		{name: "fractional", hasIndex: true, index: 1.5, detail: "index 1.5"},
		{name: "numeric string", hasIndex: true, index: "1", detail: `index "1"`},
		{name: "non-numeric string", hasIndex: true, index: "one", detail: `index "one"`},
		{name: "overflow", hasIndex: true, index: json.RawMessage("999999999999999999999999999999"), detail: "index 999999999999999999999999999999"},
		{name: "out of range", hasIndex: true, index: 3, detail: "row index 3"},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := map[string]any{"op": "delete_row", "block": tableID}
			if test.hasIndex {
				op["index"] = test.index
			}
			rejected := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops":          []map[string]any{op},
				"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
			}, "alice")
			body := rejected.Body.String()
			message := apitest.DecodeBody[struct {
				Error string `json:"error"`
			}](t, rejected)
			if rejected.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) ||
				!strings.Contains(message.Error, `field "index"`) || !strings.Contains(message.Error, test.detail) ||
				!strings.Contains(message.Error, "3 rows") || !strings.Contains(message.Error, "2 columns") {
				t.Fatalf("invalid %s table index: status=%d body=%s", test.name, rejected.Code, body)
			}
			text := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
			if text.Markdown != want {
				t.Fatalf("invalid %s table index changed document = %q, want %q", test.name, text.Markdown, want)
			}
		})
	}
}

func TestDocumentEditsDeleteTableColumnInPlace(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Table column edit", "| Key | Value | Notes |\n| --- | --- | --- |\n| A10 | old | first |\n| A11 | new | second |\n")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var tableID string
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
			break
		}
	}
	if tableID == "" {
		t.Fatalf("blocks = %#v, want a table", blocks)
	}

	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete_column", "block": tableID, "index": 1}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":1`) {
		t.Fatalf("delete table column: status=%d body=%s", edited.Code, edited.Body.String())
	}
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	const want = "| Key | Notes |\n| --- | --- |\n| A10 | first |\n| A11 | second |\n"
	if text.Markdown != want {
		t.Fatalf("after column deletion = %q, want %q", text.Markdown, want)
	}
	blocks = apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	for _, block := range blocks {
		if block.Type == "table" {
			if block.ID != tableID {
				t.Fatalf("table block id after column deletion = %q, want %q", block.ID, tableID)
			}
			return
		}
	}
	t.Fatalf("blocks after column deletion = %#v, want table %q", blocks, tableID)
}

func TestDocumentEditsCanonicalizeRaggedTableBeforeColumnDeletion(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ragged table column edit", "| One | Two | Three |\n| --- | --- | --- |\n| first | second | third |\n| only |\n")
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var tableID string
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
			break
		}
	}
	if tableID == "" {
		t.Fatalf("blocks = %#v, want a table", blocks)
	}

	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete_column", "block": tableID, "index": 1}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK || !strings.Contains(edited.Body.String(), `"applied":1`) {
		t.Fatalf("delete ragged table column: status=%d body=%s", edited.Code, edited.Body.String())
	}
	after := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	const want = "| One | Three |\n| --- | --- |\n| first | third |\n| only |  |\n"
	if after.Markdown != want {
		t.Fatalf("ragged column deletion = %q, want %q", after.Markdown, want)
	}
}

func TestDocumentEditsRejectDeletionOfLastTableRowOrColumn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, test := range []struct {
		name    string
		project string
		op      string
		index   int
	}{
		{name: "row", project: "TR", op: "delete_row", index: 1},
		{name: "column", project: "TC", op: "delete_column", index: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := apitest.CreateInteractionIssue(t, handler, test.project, "Last table "+test.name+" edit", "| Key |\n| --- |\n| A10 |\n")
			blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
			var tableID string
			for _, block := range blocks {
				if block.Type == "table" {
					tableID = block.ID
					break
				}
			}
			if tableID == "" {
				t.Fatalf("blocks = %#v, want a table", blocks)
			}
			before := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))

			rejected := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": test.op, "block": tableID, "index": test.index}},
			}, "alice")
			body := rejected.Body.String()
			if rejected.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) ||
				!strings.Contains(body, `field \"index\"`) || !strings.Contains(body, "last remaining") ||
				!strings.Contains(body, "2 rows") || !strings.Contains(body, "1 column") {
				t.Fatalf("last table %s: status=%d body=%s", test.name, rejected.Code, body)
			}
			after := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
			if after.Markdown != before.Markdown {
				t.Fatalf("last %s deletion changed document = %q, want %q", test.name, after.Markdown, before.Markdown)
			}
		})
	}
}

func TestDocumentEditsExplainCascadedBlockInAtomicBatch(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const markdown = "- Parent\n  - Child\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cascaded block edit", markdown)
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var parentID, childID string
	for _, block := range blocks {
		if block.Type != "bullet_list" {
			continue
		}
		if block.From == 0 {
			parentID = block.ID
		} else {
			childID = block.ID
		}
	}
	if parentID == "" || childID == "" {
		t.Fatalf("blocks = %#v, want nested bullet lists", blocks)
	}
	before := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))

	rejected := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{
			{"op": "delete", "block": parentID},
			{"op": "delete", "block": childID},
		},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	body := rejected.Body.String()
	if rejected.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) ||
		!strings.Contains(body, `field \"block\"`) || !strings.Contains(body, "operation 0") ||
		!strings.Contains(body, "cascade") || !strings.Contains(body, parentID) {
		t.Fatalf("cascaded block batch: status=%d body=%s", rejected.Code, body)
	}
	after := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	if after.Markdown != before.Markdown {
		t.Fatalf("cascaded block batch changed document = %q, want %q", after.Markdown, before.Markdown)
	}
}

func TestDocumentEditsProtectLiveCellAnchorsAndListThemOnTheirTable(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const markdown = "| Key | Status | Keep |\n| --- | --- | --- |\n| A10 | blocked | first |\n| A11 | later | second |\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Table anchors", markdown)
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var tableID string
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
			break
		}
	}
	if tableID == "" {
		t.Fatalf("blocks = %#v, want a table", blocks)
	}
	askResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Can this ship?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "blocked"},
	}, "alice")
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create table ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, askResponse)
	commentResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "Investigate this status.",
		"anchor": map[string]any{"artifact": "spec", "quote": "blocked"},
	}, "alice")
	if commentResponse.Code != http.StatusCreated {
		t.Fatalf("create table comment: status=%d body=%s", commentResponse.Code, commentResponse.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, commentResponse)

	blocks = apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	foundTable := false
	for _, block := range blocks {
		if block.Type == "table" {
			foundTable = true
			if block.References.Asks != 1 || block.References.Comments != 1 {
				t.Fatalf("table references = %#v, want one ask and one comment", block.References)
			}
			break
		}
	}
	if !foundTable {
		t.Fatalf("blocks after anchors = %#v, want a table", blocks)
	}
	before := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	for _, test := range []struct {
		name    string
		axis    string
		op      string
		guarded bool
	}{
		{name: "row", axis: "row", op: "delete_row"},
		{name: "column", axis: "column", op: "delete_column"},
		{name: "guarded row", axis: "row", op: "delete_row", guarded: true},
		{name: "guarded column", axis: "column", op: "delete_column", guarded: true},
	} {
		t.Run("open anchors block "+test.name+" deletion", func(t *testing.T) {
			edit := map[string]any{"ops": []map[string]any{{"op": test.op, "block": tableID, "index": 1}}}
			if test.guarded {
				edit["precondition"] = apitest.UploadBase(t, handler, issue.PrimaryArtifactID)
			}
			rejected := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", edit, "alice")
			body := rejected.Body.String()
			if rejected.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) ||
				!strings.Contains(body, `field \"index\"`) || !strings.Contains(body, test.axis+" index") ||
				!strings.Contains(body, ask.ID) || !strings.Contains(body, comment.ID) {
				t.Fatalf("delete table %s with live anchors: status=%d body=%s", test.name, rejected.Code, body)
			}
			after := apitest.DecodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
			if after.Markdown != before.Markdown {
				t.Fatalf("live anchors did not block %s deletion: %q, want %q", test.name, after.Markdown, before.Markdown)
			}
		})
	}
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]string{"text": "Yes."}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer table ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve table comment: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]any{{"op": "delete_column", "block": tableID, "index": 1}},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("delete table column with historical anchors: status=%d body=%s", edited.Code, edited.Body.String())
	}
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	const want = "| Key | Keep |\n| --- | --- |\n| A10 | first |\n| A11 | second |\n"
	if text.Markdown != want {
		t.Fatalf("table after deleting historical anchors = %q, want %q", text.Markdown, want)
	}
}

func TestDocumentEditsExplainCascadedTableInAtomicBatch(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const markdown = "| Key |\n| --- |\n| A10 |\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cascaded table edit", markdown)
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	var tableID string
	for _, block := range blocks {
		if block.Type == "table" {
			tableID = block.ID
			break
		}
	}
	if tableID == "" {
		t.Fatalf("blocks = %#v, want a table", blocks)
	}
	rejected := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{
			{"op": "delete", "block": tableID},
			{"op": "delete_row", "block": tableID, "index": 0},
		},
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	body := rejected.Body.String()
	if rejected.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) ||
		!strings.Contains(body, `field \"block\"`) || !strings.Contains(body, "operation 0") ||
		!strings.Contains(body, tableID) {
		t.Fatalf("cascaded table batch: status=%d body=%s", rejected.Code, body)
	}
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice"))
	const want = "| Key |\n| --- |\n| A10 |\n"
	if text.Markdown != want {
		t.Fatalf("cascaded table batch changed document = %q, want %q", text.Markdown, want)
	}
}

func TestDocumentEditsRefuseCumulativeTablePadding(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Cumulative table padding", "Before.\n")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	ops := make([]map[string]string, 12)
	for index := range ops {
		ops[index] = map[string]string{"op": "insert", "after": "end", "markdown": tablePaddingInsert(100)}
	}

	rejected := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": ops,
	}, "alice")
	body := rejected.Body.String()
	if rejected.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) ||
		!strings.Contains(body, `field \"markdown\"`) || !strings.Contains(body, "table ") || !strings.Contains(body, "limit 10000") {
		t.Fatalf("cumulative table padding edit: status=%d body=%s", rejected.Code, body)
	}
	if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("refused edit changed document = %q, want %q", after, before)
	}
}

func TestDocumentEditsChargeAConditionalBatchItsPaddingOnce(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Conditional table padding", "| Key | Value |\n| --- | --- |\n| A10 | old |\n| A11 | new |\n")
	var tableID string
	for _, block := range apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")) {
		if block.Type == "table" {
			tableID = block.ID
		}
	}
	edit := func(width int) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]any{
				{"op": "delete_row", "block": tableID, "index": 2},
				{"op": "insert", "after": "end", "markdown": tablePaddingInsert(width)},
			},
			"precondition": map[string]string{"document": apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID).Token},
		}, "alice")
	}
	if refused := edit(101); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "table 1 writes 202 cells") || !strings.Contains(refused.Body.String(), "would add 10100 cells (limit 10000)") {
		t.Fatalf("conditional batch padding 10,100 cells: status=%d body=%s, want table 1 refused at 10,100 cells", refused.Code, refused.Body.String())
	}
	if stored := edit(59); stored.Code != http.StatusOK {
		t.Fatalf("conditional batch padding 3,422 cells: status=%d body=%s, want it stored", stored.Code, stored.Body.String())
	}
}

func TestDocumentEditsRefuseAPaddedTableBeforeItsCells(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Table padding", "Before.\n")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	markdown := tablePaddingInsert(500)

	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	}, "alice")
	body := refused.Body.String()
	if refused.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_OP"`) || !strings.Contains(body, `field \"markdown\"`) || !strings.Contains(body, "limit 10000") {
		t.Fatalf("narrow header insert: status=%d body=%s, want 400 INVALID_OP on markdown naming the limit", refused.Code, body)
	}
	if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
		t.Fatalf("refused edit changed document = %q, want %q", after, before)
	}
}

func tablePaddingInsert(width int) string {
	return strings.Repeat("| header ", width) + "|\n" +
		strings.Repeat("| --- ", width) + "|\n" +
		strings.Repeat("| body |\n", width)
}
