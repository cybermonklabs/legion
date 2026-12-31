//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAWriteRepeatingAHeldBlockIDIsRefused(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#decision}\nA note.\n:::\n"
	insert := func(markdown string) func(*testing.T, http.Handler, string, string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, _, artifactID string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "start", "markdown": markdown}},
			}, "alice")
		}
	}
	for _, test := range []struct {
		name, code string
		write      func(t *testing.T, handler http.Handler, issueKey, artifactID string) *httptest.ResponseRecorder
	}{
		{name: "an inserted ask", code: "INVALID_OP",
			write: insert(":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich protocol?\n:::\n")},
		{name: "an inserted callout", code: "INVALID_OP", write: insert(callout)},
		{name: "an accepted suggestion", code: "INVALID_MARKDOWN",
			write: func(t *testing.T, handler http.Handler, issueKey, _ string) *httptest.ResponseRecorder {
				created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
					"body": "a note first", "anchor": map[string]any{"artifact": "spec", "quote": "Context"},
					"suggestion": map[string]string{"replace_with": callout}, "actor": apitest.SessionActor(),
				})
				if created.Code != http.StatusCreated {
					t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
				}
				comment := apitest.DecodeBody[model.Comment](t, created)
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
			}},
		{name: "an accepted rewording of the question alone", code: "INVALID_MARKDOWN",
			write: func(t *testing.T, handler http.Handler, issueKey, _ string) *httptest.ResponseRecorder {
				created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
					"body": "reword it", "anchor": map[string]any{"artifact": "spec", "quote": "Which transport?"},
					"suggestion": map[string]string{"replace_with": strings.Replace(apitest.TransportAsk, "Which transport?", "Which transport, first?", 1)},
					"actor":      apitest.SessionActor(),
				})
				if created.Code != http.StatusCreated {
					t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
				}
				comment := apitest.DecodeBody[model.Comment](t, created)
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
			}},
		{name: "an uploaded version", code: "INVALID_MARKDOWN",
			write: func(t *testing.T, handler http.Handler, issueKey, artifactID string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
					"name": "spec.md", "content": callout + "\n" + testserver.DocumentMarkdown(t, handler, artifactID),
					"precondition": apitest.UploadBase(t, handler, artifactID),
				}, "alice")
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, _ := testserver.BlockAskHandler(t)
			issue, askID := apitest.SeedBlockAsk(t, handler, "Held block id", "decision", apitest.TransportAsk, "Which transport?")
			read := testserver.ReadBlockAsk(t, handler, askID)
			if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
				"selected": []string{"REST"}, "text": "REST first.", "expected_edited_at": read.EditedAt,
			}, "alice"); answered.Code != http.StatusOK {
				t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
			}
			before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)

			written := test.write(t, handler, issue.Key, issue.PrimaryArtifactID)

			if written.Code != http.StatusBadRequest || !strings.Contains(written.Body.String(), `"code":"`+test.code+`"`) ||
				!strings.Contains(written.Body.String(), `block id \"decision\" would name two blocks`) {
				t.Fatalf("%s repeating a held id: status=%d body=%s", test.name, written.Code, written.Body.String())
			}
			if after := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); after != before {
				t.Fatalf("document after the refusal = %q, want it unchanged: %q", after, before)
			}
			apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-refusal")
			if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Question != "Which transport?" || ask.State != "answered" {
				t.Fatalf("the answered ask after the refusal: question=%q state=%q", ask.Question, ask.State)
			}
			apitest.BlockAskID(t, handler, issue.Key, "decision")
		})
	}
}

func TestAnAcceptRewritingATypedBlockUnderItsOwnIDIsTaken(t *testing.T) {
	t.Parallel()
	const freeText = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport?\n:::\n"
	const reworded = ":::ask{#decision urgency=\"high\" multiple=\"false\"}\nWhich transport, first?\n:::\n"
	for _, test := range []struct{ name, quote string }{
		{name: "the ask's whole text", quote: "Which transport?"},
		{name: "a span across the ask", quote: "Context Which transport?"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, _ := testserver.BlockAskHandler(t)
			issue, askID := apitest.SeedBlockAsk(t, handler, "Rewritten in place", "decision", freeText, "Which transport?")
			read := testserver.ReadBlockAsk(t, handler, askID)
			if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
				"selected": []string{}, "text": "REST first.", "expected_edited_at": read.EditedAt,
			}, "alice"); answered.Code != http.StatusOK {
				t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
			}
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "reword it", "anchor": map[string]any{"artifact": "spec", "quote": test.quote},
				"suggestion": map[string]string{"replace_with": reworded}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept rewriting the ask under its own id: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-accept")
			if got := strings.Count(testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "{#decision "); got != 1 {
				t.Fatalf("the document holds %d blocks under decision, want 1", got)
			}
			if held := apitest.BlockAskID(t, handler, issue.Key, "decision"); held != askID {
				t.Fatalf("block decision holds ask %s, want %s", held, askID)
			}
			if ask := testserver.ReadBlockAsk(t, handler, askID); ask.Question != "Which transport?" || ask.State != "answered" ||
				ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != "REST first." {
				t.Fatalf("the answered ask after the accept: question=%q state=%q answer=%+v", ask.Question, ask.State, ask.Answer)
			}
			if text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, "\nWhich transport?\n") {
				t.Fatalf("the document after the accept holds no decided question written back:\n%s", text)
			}
		})
	}
}

func TestABlockReplacementInsideAParagraphIsTaken(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, replaceWith, want string }{
		{name: "two paragraphs", replaceWith: "one\n\ntwo\n", want: "Alpha&#32;\n\none\n\ntwo\n\n&#32;gamma.\n"},
		{name: "a callout", replaceWith: ":::callout{kind=\"note\"}\nA note.\n:::\n",
			want: "Alpha&#32;\n\n:::callout{#<minted> kind=\"note\" title=\"\"}\nA note.\n:::\n\n&#32;gamma.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, _ := testserver.BlockAskHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Split paragraph", "Alpha beta gamma.\n")
			created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "split it", "anchor": map[string]any{"artifact": "spec", "quote": "beta"},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": apitest.SessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := apitest.DecodeBody[model.Comment](t, created)

			accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept a block replacement inside a paragraph: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			minted := regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
			if got := minted.ReplaceAllString(testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), "#<minted>"); got != test.want {
				t.Fatalf("document after the accept = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAnAcceptOverAHeadingsWholeTextGivesItsIDToNoWrittenBlock(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewInteractionHandler(t, nil)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Blocks over a heading", "# T\n\n## Summary\n\nText.\n")
	before := apitest.ReadVersionBlocks(t, handler, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text?blocks=true")
	heading := blockWriting(t, before, "## Summary")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "an introduction first", "anchor": map[string]any{"artifact": "spec", "quote": "Summary"},
		"suggestion": map[string]string{"replace_with": "New introduction.\n\n## Summary"}, "actor": apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)

	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

	if accepted.Code != http.StatusOK {
		t.Fatalf("accept the blocks over the heading's text: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	after := apitest.ReadVersionBlocks(t, handler, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text?blocks=true")
	written := []model.ArtifactBlock{blockWriting(t, after, "New introduction."), blockWriting(t, after, "## Summary")}
	for _, block := range written {
		if block.ID == "" {
			t.Fatalf("the block %q the accept wrote holds no id: %+v", after.Markdown[block.From:block.To], *after.Blocks)
		}
		if block.ID == heading.ID {
			t.Fatalf("the block %q the accept wrote holds %q, the id of the heading it wrote over",
				after.Markdown[block.From:block.To], heading.ID)
		}
	}
	held := map[string]string{}
	for _, block := range *after.Blocks {
		text := after.Markdown[block.From:block.To]
		if first, repeated := held[block.ID]; repeated {
			t.Fatalf("the blocks %q and %q both hold the id %q", first, text, block.ID)
		}
		held[block.ID] = text
	}
	if text, taken := held[heading.ID]; taken {
		t.Fatalf("the block %q holds %q, the id of the heading the accept wrote over, which went with the heading", text, heading.ID)
	}
}

func blockWriting(t *testing.T, answer apitest.VersionBlocksAnswer, text string) model.ArtifactBlock {
	t.Helper()
	var found []model.ArtifactBlock
	for _, block := range *answer.Blocks {
		if block.From < 0 || block.To > len(answer.Markdown) || block.To < block.From {
			t.Fatalf("block %+v does not index the markdown it came with (%q)", block, answer.Markdown)
		}
		if strings.HasPrefix(answer.Markdown[block.From:block.To], text) {
			found = append(found, block)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d blocks of %+v write %q (markdown %q), want one", len(found), *answer.Blocks, text, answer.Markdown)
	}
	return found[0]
}

func TestASeededSpecRepeatingABlockIDIsRefused(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "TEST project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}

	seeded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Repeated id", "spec": ":::callout{#decision}\nA note.\n:::\n\n" + apitest.TransportAsk,
	}, "alice")

	if seeded.Code != http.StatusBadRequest || !strings.Contains(seeded.Body.String(), `"code":"INVALID_MARKDOWN"`) ||
		!strings.Contains(seeded.Body.String(), `block id \"decision\" would name two blocks`) {
		t.Fatalf("seed a spec repeating an id: status=%d body=%s", seeded.Code, seeded.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestAWriteNamingEachBlockIDOnceIsStoredAsBefore(t *testing.T) {
	t.Parallel()
	minted := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	for _, test := range []struct{ name, markdown string }{
		{name: "no explicit ids", markdown: "# Plan\n\nSome text.\n\n:::callout{kind=\"note\"}\nA note.\n:::\n\n" +
			":::ask{urgency=\"med\" multiple=\"false\"}\nWhich one?\n\n- A\n- B\n:::\n\n- one\n- two\n"},
		{name: "distinct explicit ids", markdown: "# Plan\n\n:::callout{#note-1}\nA note.\n:::\n\n" +
			":::ask{#q-1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n\n:::callout{#note-2 kind=\"warning\"}\nCareful.\n:::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := pmdoc.Parse(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			want, err := pmdoc.Render(parsed)
			if err != nil {
				t.Fatal(err)
			}
			handler, _ := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
				documentService := docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				return documentService
			})

			seeded := apitest.CreateInteractionIssue(t, handler, "TEST", "Seeded once", test.markdown)
			if got := testserver.DocumentMarkdown(t, handler, seeded.PrimaryArtifactID); minted.ReplaceAllString(got, "<minted>") != minted.ReplaceAllString(want, "<minted>") {
				t.Fatalf("seeded spec = %q, want %q", got, want)
			}
			uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+seeded.Key+"/artifacts", map[string]any{
				"name": "notes.md", "content": test.markdown,
			}, "alice")
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("upload: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			artifact := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, uploaded).Artifact
			if got := testserver.DocumentMarkdown(t, handler, artifact.ID); minted.ReplaceAllString(got, "<minted>") != minted.ReplaceAllString(want, "<minted>") {
				t.Fatalf("uploaded document = %q, want %q", got, want)
			}
		})
	}
}
