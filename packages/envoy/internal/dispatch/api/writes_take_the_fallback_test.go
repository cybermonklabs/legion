package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes"
)

// Every write that carries the writer's text stores what an upload of the same text stores (R1 of
// INFRA-4848), through its route, as a caller sends it: a new document's upload, which every other
// row is held to, an upload over an existing document, a new issue's spec (the seed),
// POST /api/v1/markdown/round-trip with new_document and without it (the replacement's parse,
// `dispatch artifact --force` and its dry run), an edit's insert and its replace of a paragraph's
// text (inline where the text is one paragraph of text, as blocks otherwise), an accepted
// suggestion over that text, and a rebuild from markdown. The texts are those a write stores only
// through a tier of the write path's fallback: pmdoc's fallbackShapes table
// (reviewshapes.FallbackTexts) and the 10 shapes of the deep review whose upload takes the base
// reader's reading of the markdown (reviewshapes.UploadReadsAsBase). Main stores each, so a row
// that refuses one, or stores it otherwise than the upload does, fails.
//
// An ask's edit (PATCH /api/v1/asks/{id}) carries plain text, not markdown: its block holds the
// question as text (questionBlocks), and the live path's repair is what it takes. Each text is
// sent as a question, its line feeds as spaces: the stored question is that text, and the
// document's text differs from what an upload of that text stores in links alone; where the edit
// is refused, an upload of the question's own rendering is refused too. Its rows run on a server
// whose settlements run (blockAskHandler), since an ask block's row is written by its document's
// settlement; every other row runs on one whose settlements wait (newBrokenTestServer), whose
// rebuild finds the document's history undecodable as a rebuild needs it.
func TestEveryWriteThatCarriesTheWritersTextTakesTheFallback(t *testing.T) {
	t.Parallel()
	handler, _, broken := newBrokenTestServer(t)
	askHandler, _ := blockAskHandler(t)
	for _, server := range []http.Handler{handler, askHandler} {
		if response := dispatchRequest(t, server, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": "FALL", "name": "FALL project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	shapes := reviewshapes.Shapes()
	texts := append([]string(nil), reviewshapes.FallbackTexts...)
	for _, index := range reviewshapes.UploadReadsAsBase {
		texts = append(texts, shapes[index].Markdown)
	}
	for number, text := range texts {
		t.Run(fmt.Sprintf("text %d", number), func(t *testing.T) {
			issue := createFallbackIssue(t, handler, fmt.Sprintf("Fallback %d", number), "Start.\n")
			owner := "/api/v1/issues/" + issue.Key
			// stored is what a write answered by response stored in artifactID, or "" with the
			// refusal where the route refused it.
			stored := func(response int, body, artifactID string) (string, string) {
				if response >= http.StatusBadRequest {
					return "", fmt.Sprintf("status=%d body=%.400s", response, body)
				}
				return documentMarkdown(t, handler, artifactID), ""
			}
			// upload is what a new document's upload of markdown stores, the reference.
			upload := func(name, markdown string) (string, string) {
				created := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{"name": name, "content": markdown}, "alice")
				if created.Code != http.StatusCreated {
					return "", fmt.Sprintf("status=%d body=%.400s", created.Code, created.Body.String())
				}
				return stored(created.Code, "", decodeBody[uploadedArtifact](t, created).Artifact.ID)
			}
			// document is a new document holding `Start.`.
			document := func(name string) string {
				return uploadDocument(t, handler, owner, name, "Start.\n").Artifact.ID
			}
			want, refused := upload("upload.md", text)
			if refused != "" {
				t.Fatalf("an upload of %q, which main stores, is refused: %s", text, refused)
			}
			inserted, refused := upload("inserted.md", "Start.\n\n"+text)
			if refused != "" {
				t.Fatalf("an upload of %q, which main stores, is refused: %s", "Start.\n\n"+text, refused)
			}
			with := strings.TrimSuffix(text, "\n")
			for _, row := range []struct {
				route string
				want  string
				write func() (string, string)
			}{
				{"POST /api/v1/issues/{key}/artifacts, to an existing document", want, func() (string, string) {
					id := document("existing.md")
					response := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
						"name": "existing.md", "content": text, "precondition": uploadBase(t, handler, id),
					}, "alice")
					return stored(response.Code, response.Body.String(), id)
				}},
				{"POST /api/v1/issues, a new issue's spec", want, func() (string, string) {
					created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
						"project": "FALL", "title": fmt.Sprintf("Seed %d", number), "spec": text,
					}, "alice")
					if created.Code != http.StatusCreated {
						return stored(created.Code, created.Body.String(), "")
					}
					return stored(created.Code, "", decodeBody[fallbackIssue](t, created).PrimaryArtifactID)
				}},
				{"POST /api/v1/markdown/round-trip", want, func() (string, string) {
					return roundTripMarkdown(t, handler, text, false)
				}},
				{"POST /api/v1/markdown/round-trip with new_document", want, func() (string, string) {
					return roundTripMarkdown(t, handler, text, true)
				}},
				{"POST /api/v1/artifacts/{id}/edits, an insert", inserted, func() (string, string) {
					id := document("insert.md")
					response := applyOp(t, handler, id, map[string]any{"op": "insert", "after": "end", "markdown": text})
					return stored(response.Code, response.Body.String(), id)
				}},
				{"POST /api/v1/artifacts/{id}/edits, a replace", want, func() (string, string) {
					id := document("replace.md")
					response := applyOp(t, handler, id, map[string]any{"op": "replace", "find": "Start.", "with": with})
					return stored(response.Code, response.Body.String(), id)
				}},
				{"POST /api/v1/comments/{id}/accept", want, func() (string, string) {
					suggested := createFallbackIssue(t, handler, fmt.Sprintf("Suggestion %d", number), "Start.\n")
					created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+suggested.Key+"/comments", map[string]any{
						"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "Start."},
						"suggestion": map[string]string{"replace_with": with}, "actor": sessionActor(),
					})
					if created.Code != http.StatusCreated {
						t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
					}
					comment := decodeBody[model.Comment](t, created)
					accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
					return stored(accepted.Code, accepted.Body.String(), suggested.PrimaryArtifactID)
				}},
				{"POST /api/v1/artifacts/{id}/rebuild, from markdown", want, func() (string, string) {
					id := document("rebuild.md")
					broken.failNextLoad(id)
					response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild", map[string]any{"markdown": text}, "alice")
					return stored(response.Code, response.Body.String(), id)
				}},
			} {
				got, refused := row.write()
				switch {
				case refused != "":
					t.Errorf("%s of %q, which main stores, is refused: %s", row.route, text, refused)
				case got != row.want:
					t.Errorf("%s of %q stores %q, where an upload of the same text stores %q", row.route, text, got, row.want)
				}
			}
			askEditStoresWhatAnUploadStores(t, askHandler, number, strings.Join(strings.Fields(text), " "))
		})
	}
}

// askEditStoresWhatAnUploadStores holds PATCH /api/v1/asks/{id}, which carries plain text, to an
// upload: question, sent as an ask block's question, is the question stored, and the document then
// differs from what an upload of its own text stores in links alone. The edit refuses a question
// whose rendering does not read back as its text (ASK_BLOCK_TEXT), the ask's own rule; it may
// refuse one only where the base reader too reads the question's rendering, a paragraph holding it
// as text, as other text, so that the base's edit refuses it as well: nothing in the email rule
// refuses a text the base stores.
func askEditStoresWhatAnUploadStores(t *testing.T, handler http.Handler, number int, question string) {
	t.Helper()
	issue := createFallbackIssue(t, handler, fmt.Sprintf("Ask %d", number), "Context\n")
	owner := "/api/v1/issues/" + issue.Key
	blockID := fmt.Sprintf("q%d", number)
	if written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + blockID + "}\nWhich one?\n:::\n"}},
	}); written.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%s", written.Code, written.Body.String())
	}
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, blockID, "Which one?")
	askID := blockAskID(t, handler, issue.Key, blockID)
	edited := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{"question": question, "actor": sessionActor()})
	if edited.Code != http.StatusOK {
		rendering, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: question}}}}})
		if err != nil {
			t.Fatalf("render the question %q: %v", question, err)
		}
		base, err := pmdoc.ParseFragmentAsBase(rendering, false)
		var read strings.Builder
		pmdoc.Walk(base, func(node *pmdoc.Node) bool {
			read.WriteString(node.Text)
			return true
		})
		if err == nil && read.String() == question {
			t.Errorf("PATCH /api/v1/asks/{id} of the question %q is refused (status=%d body=%.400s), where the base reader reads its rendering %q back as that text", question, edited.Code, edited.Body.String(), rendering)
		}
		return
	}
	if got := readBlockAsk(t, handler, askID).Question; got != question {
		t.Errorf("PATCH /api/v1/asks/{id} of the question %q stores the question %q", question, got)
	}
	text := documentMarkdown(t, handler, issue.PrimaryArtifactID)
	created := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{"name": "ask-text.md", "content": text}, "alice")
	if created.Code != http.StatusCreated {
		t.Errorf("PATCH /api/v1/asks/{id} of the question %q stores %q, where an upload of that text is refused: status=%d body=%.400s", question, text, created.Code, created.Body.String())
		return
	}
	uploaded := documentMarkdown(t, handler, decodeBody[uploadedArtifact](t, created).Artifact.ID)
	if !sameButLinks(t, text, uploaded) {
		t.Errorf("PATCH /api/v1/asks/{id} of the question %q stores %q, where an upload of that text stores %q, which differs in more than its links", question, text, uploaded)
	}
}

// sameButLinks reports whether a and b, two stored texts, read as one tree but for their links and
// their block ids: each is read, its links taken off, and written and read again, so the texts a
// link split are one text, as the parser joins them.
func sameButLinks(t *testing.T, a, b string) bool {
	t.Helper()
	read := func(markdown string) *pmdoc.Node {
		tree := mustParse(t, markdown)
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			kept := node.Marks[:0]
			for _, mark := range node.Marks {
				if mark.Type != "link" {
					kept = append(kept, mark)
				}
			}
			node.Marks = kept
			return true
		})
		rendered, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render %q without its links: %v", markdown, err)
		}
		return mustParse(t, rendered)
	}
	return read(a).Equal(read(b))
}

// mustParse is markdown's tree, failing t where the parser refuses it.
func mustParse(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree
}

// roundTripMarkdown is what POST /api/v1/markdown/round-trip answers for markdown, as a new
// document's text where newDocument says so, or "" with the refusal where it refuses it.
func roundTripMarkdown(t *testing.T, handler http.Handler, markdown string, newDocument bool) (string, string) {
	t.Helper()
	body := map[string]any{"markdown": markdown}
	if newDocument {
		body["new_document"] = true
	}
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", body, "alice")
	if answered.Code != http.StatusOK {
		return "", fmt.Sprintf("status=%d body=%.400s", answered.Code, answered.Body.String())
	}
	return decodeBody[markdownRoundTripResponse](t, answered).Markdown, ""
}

// fallbackIssue is the key and spec of an issue a test made.
type fallbackIssue struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// createFallbackIssue makes an issue of the project FALL whose spec is spec.
func createFallbackIssue(t *testing.T, handler http.Handler, title, spec string) fallbackIssue {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "FALL", "title": title, "spec": spec,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, created.Code, created.Body.String())
	}
	return decodeBody[fallbackIssue](t, created)
}
