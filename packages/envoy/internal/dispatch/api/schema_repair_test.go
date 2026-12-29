//go:build testhooks

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func loadStoredDocument(t *testing.T, database *store.Store, artifactID string) *crdt.Doc {
	t.Helper()
	loaded, err := docs.NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load stored document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode stored document: %v", err)
	}
	return doc
}

func appendStringEmbed(ctx context.Context, database *store.Store, artifactID string) error {
	return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		text := crafted.FirstText(fragment)
		if text == nil {
			return errors.New("document holds no paragraph text to embed into")
		}
		text.InsertEmbed(transaction, 0, "embedded ", nil)
		return nil
	})
}

func appendDeepChain(textLevel int) func(context.Context, *store.Store, string) error {
	return func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			crafted.WriteDeepChain(transaction, fragment, textLevel, "deep")
			return nil
		})
	}
}

func storedBlockID(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	for _, child := range loadStoredDocument(t, database, artifactID).GetXmlFragment("prosemirror").Children() {
		if element, ok := child.(*crdt.YXmlElement); ok {
			if id, ok := element.GetAttribute(pmdoc.BlockIDAttr); ok && id != "" {
				return id
			}
		}
	}
	t.Fatal("stored document holds no block with an id")
	return ""
}

func createCorruptedDocument(t *testing.T, handler http.Handler, database *store.Store, deps Deps, issueKey, name string, corrupt func(context.Context, *store.Store, string) error) model.Artifact {
	t.Helper()
	artifact := createBeforeDocument(t, handler, issueKey, name)
	corruptDocument(t, database, deps, artifact.ID, corrupt)
	return artifact
}

func createBeforeDocument(t *testing.T, handler http.Handler, issueKey, name string) model.Artifact {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": name, "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document %q: status=%d body=%s", name, created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func corruptDocument(t *testing.T, database *store.Store, deps Deps, artifactID string, corrupt func(context.Context, *store.Store, string) error) {
	t.Helper()
	documents, ok := documentServiceOf(deps.Docs)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	if err := documents.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict document before crafted update: %v", err)
	}
	if err := corrupt(context.Background(), database, artifactID); err != nil {
		t.Fatal(err)
	}
}

func createAnchoredComment(t *testing.T, handler http.Handler, issueKey, artifactID, body string) model.Comment {
	t.Helper()
	return createThreadComment(t, handler, issueKey, map[string]any{
		"body": body, "anchor": map[string]any{"artifact": artifactID, "quote": "before"},
	}, "alice")
}

var outsideSchemaCorruptions = slices.Concat(docs.OutsideSchemaCorruptionsForTest, []docs.OutsideSchemaCorruptionForTest{
	{Name: "a tree one level past the depth bound", Corrupt: appendDeepChain(pmdoc.MaxTreeDepth + 1),
		Refusal: "a node 1001 levels deep; a document nests at most 1000 levels"},
	{Name: "a mark nested past the bound on text at the depth bound", Corrupt: func(ctx context.Context, database *store.Store, artifactID string) error {
		if err := appendDeepChain(pmdoc.MaxTreeDepth)(ctx, database, artifactID); err != nil {
			return err
		}
		return docs.AppendNestedLinkForTest(ctx, database, artifactID)
	}, Refusal: `mark "link" attribute "nested" nests more than 99 arrays and objects`},
})

func TestEveryRouteAnswersAStoredTreeOutsideTheSchemaAlike(t *testing.T) {
	t.Parallel()
	for _, test := range outsideSchemaCorruptions {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createArtifactIssue(t, handler)
			artifact := createBeforeDocument(t, handler, issue.Key, "routes.md")
			open := createAnchoredComment(t, handler, issue.Key, artifact.ID, "open thread")
			resolved := createAnchoredComment(t, handler, issue.Key, artifact.ID, "resolved thread")
			if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+resolved.ID+"/resolve", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("resolve before corruption: status=%d body=%s", response.Code, response.Body.String())
			}
			corruptDocument(t, database, deps, artifact.ID, test.Corrupt)
			base := "/api/v1/artifacts/" + artifact.ID
			blockID := storedBlockID(t, database, artifact.ID)
			for _, route := range []struct {
				name, method, path string
				body               any
			}{
				{"text", http.MethodGet, base + "/text", nil},
				{"blocks", http.MethodGet, base + "/blocks", nil},
				{"block path", http.MethodGet, base + "/blocks/" + blockID, nil},
				{"versions", http.MethodPost, base + "/versions", map[string]string{"summary": "checkpoint"}},
				{"comment reply", http.MethodPost, "/api/v1/issues/" + issue.Key + "/comments", map[string]any{
					"body": "a reply", "reply_to": open.ID,
				}},
				{"comment resolve", http.MethodPost, "/api/v1/comments/" + open.ID + "/resolve", nil},
				{"comment reopen", http.MethodPost, "/api/v1/comments/" + resolved.ID + "/reopen", nil},
				{"comment edit", http.MethodPatch, "/api/v1/comments/" + open.ID, map[string]string{"body": "edited thread"}},
				{"edits", http.MethodPost, base + "/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "More.\n"}},
				}},
			} {
				response := dispatchRequest(t, handler, route.method, route.path, route.body, "alice")
				if route.name == "block path" && test.RenderOnly {
					path := decodeBody[model.BlockPath](t, response)
					if response.Code != http.StatusOK || path.ID != blockID || path.Type != "paragraph" || len(path.Path) != 1 || path.Path[0].ID != blockID || path.Path[0].Type != "paragraph" {
						t.Fatalf("%s %s: status=%d body=%s, want 200 and the top-level paragraph %s", route.method, route.name, response.Code, response.Body.String(), blockID)
					}
					continue
				}
				if route.name == "edits" && test.RenderOnly {
					if response.Code != http.StatusOK {
						t.Fatalf("%s %s: status=%d body=%s, want 200: the edit writes the block id the typed block lacks", route.method, route.name, response.Code, response.Body.String())
					}
					if text := dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice"); text.Code != http.StatusOK {
						t.Fatalf("GET text after the edit: status=%d body=%s, want 200", text.Code, text.Body.String())
					}
					continue
				}
				answer := decodeBody[struct {
					Code string `json:"code"`
				}](t, response)
				if response.Code != http.StatusConflict || answer.Code != "DOC_SCHEMA" {
					t.Fatalf("%s %s: status=%d body=%s, want 409 DOC_SCHEMA", route.method, route.name, response.Code, response.Body.String())
				}
			}
		})
	}

	t.Run("a paragraph whose text holds a string embed", func(t *testing.T) {
		t.Parallel()
		handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
		issue := createArtifactIssue(t, handler)
		artifact := createCorruptedDocument(t, handler, database, deps, issue.Key, "routes.md", appendStringEmbed)
		base := "/api/v1/artifacts/" + artifact.ID
		text := dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
		blocks := dispatchRequest(t, handler, http.MethodGet, base+"/blocks", nil, "alice")
		if text.Code != http.StatusOK || blocks.Code != http.StatusOK {
			t.Fatalf("read a text holding a string embed: /text %d %s, /blocks %d %s, want 200 each", text.Code, text.Body.String(), blocks.Code, blocks.Body.String())
		}
		document := decodeBody[struct {
			Markdown string `json:"markdown"`
			Version  int    `json:"version"`
		}](t, text)
		if document.Markdown != "embedded before\n" || document.Version != 1 {
			t.Fatalf("GET /text of a text holding a string embed: %s, want the embed's string before the text, version 1", text.Body.String())
		}
		read := decodeBody[[]model.ArtifactBlock](t, blocks)
		if len(read) != 1 || read[0].ID != storedBlockID(t, database, artifact.ID) || read[0].Type != "paragraph" || read[0].From != 0 || read[0].To != len("embedded before") {
			t.Fatalf("GET /blocks of a text holding a string embed: %s, want its one paragraph over the embed and the text", blocks.Body.String())
		}
	})
}

func TestOutsideSchemaArtifactIsRepairableThroughUpload(t *testing.T) {
	t.Parallel()
	for _, test := range outsideSchemaCorruptions {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun, metrics: registry})
			issue := createArtifactIssue(t, handler)
			artifact := createCorruptedDocument(t, handler, database, deps, issue.Key, "repair.md", test.Corrupt)

			text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
			if text.Code != http.StatusConflict || !strings.Contains(text.Body.String(), `"code":"DOC_SCHEMA"`) {
				t.Fatalf("read outside-schema document: status=%d body=%s, want 409 DOC_SCHEMA", text.Code, text.Body.String())
			}
			repaired := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "repair.md"}, "repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if repaired.Code != http.StatusCreated {
				t.Fatalf("repair document upload: status=%d body=%s", repaired.Code, repaired.Body.String())
			}
			for _, counter := range []struct {
				name string
				want int
			}{{documentRepairsMetric, 1}, {unguardedReplacementsMetric, 0}} {
				if sample, want := counterSampleLine(t, registry, counter.name), fmt.Sprintf("%s %d", counter.name, counter.want); sample != want {
					t.Errorf("after the repair the counter reads %q, want %q", sample, want)
				}
			}
			text = dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
			if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"repaired\n"`) {
				t.Fatalf("read repaired document: status=%d body=%s", text.Code, text.Body.String())
			}
		})
	}
}
