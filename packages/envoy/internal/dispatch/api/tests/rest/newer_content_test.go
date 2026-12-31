//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestEveryRouteAnswersADocumentHoldingNewerContentAlike(t *testing.T) {
	t.Parallel()
	for _, resident := range []bool{true, false} {
		name := "stored"
		if resident {
			name = "resident"
		}
		t.Run(name, func(t *testing.T) {
			logs := &logtest.Recorder{}
			handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: slog.New(logs)})
			issue := apitest.CreateArtifactIssue(t, handler)
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": "newer.md", "content": "before\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
			}
			artifact := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			service := deps.Docs.(*docs.Service)
			if err := service.InjectUnknownElementForTest(context.Background(), artifact.ID); err != nil {
				t.Fatalf("write an element this build does not know: %v", err)
			}
			if !resident {
				if err := service.Evict(context.Background(), artifact.ID); err != nil {
					t.Fatalf("evict the document: %v", err)
				}
			}
			base := "/api/v1/artifacts/" + artifact.ID
			messages := map[string]string{}
			for _, route := range []struct {
				name, method, path string
				body               any
			}{
				{"text", http.MethodGet, base + "/text", nil},
				{"blocks", http.MethodGet, base + "/blocks", nil},
				{"edits", http.MethodPost, base + "/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "More.\n"}},
				}},
				{"versions", http.MethodPost, base + "/versions", map[string]string{"summary": "checkpoint"}},
			} {
				response := apitest.DispatchRequest(t, handler, route.method, route.path, route.body, "alice")
				answer := apitest.DecodeBody[struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}](t, response)
				if response.Code != http.StatusConflict || answer.Code != "DOC_NEWER_CONTENT" || !strings.Contains(answer.Error, "Try again in one minute. Do not replace or rebuild the document") || strings.Contains(answer.Error, "If you replace") || !strings.Contains(answer.Error, docs.UnknownElementForTest) {
					t.Fatalf("%s %s: status=%d body=%s, want 409 DOC_NEWER_CONTENT naming the element, the retry and that no replacement or rebuild may follow", route.method, route.name, response.Code, response.Body.String())
				}
				messages[route.name] = answer.Error
			}
			for name, message := range messages {
				if message != messages["text"] {
					t.Fatalf("%s answered %q, /text %q: want one message on every route", name, message, messages["text"])
				}
			}

			upload := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "newer.md"}, "newer.md", "text/markdown", []byte("replaced\n"), "alice")
			if upload.Code != http.StatusConflict || !strings.Contains(upload.Body.String(), `"code":"DOC_NEWER_CONTENT"`) {
				t.Fatalf("upload over newer content: status=%d body=%s, want 409 DOC_NEWER_CONTENT", upload.Code, upload.Body.String())
			}
			text := apitest.DispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
			if text.Code != http.StatusConflict || !strings.Contains(text.Body.String(), `"code":"DOC_NEWER_CONTENT"`) {
				t.Fatalf("read after the refused upload: status=%d body=%s, want the element still there (409 DOC_NEWER_CONTENT)", text.Code, text.Body.String())
			}
			requireNewerContentWarnings(t, logs, len(messages))
		})
	}
	t.Run("declared", func(t *testing.T) {
		logs := &logtest.Recorder{}
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(logs), Settle: time.Hour})
		apitest.AddVersionFormTable(t, database)
		issue := apitest.CreateInteractionIssue(t, handler, "NEWER", "A version a newer build wrote", "The spec.\n")
		owner := "/api/v1/issues/" + issue.Key
		apitest.UploadDocument(t, handler, owner, "newer.md", "# Notes\n\nThe first text.\n")
		document := apitest.UploadDocument(t, handler, owner, "newer.md", "# Notes\n\nThe second text.\n").Artifact
		testserver.SettleServed(t, served)
		reads := pmdoc.SchemaVersion()
		apitest.StoreDeclaredVersion(t, database, document.ID, 2, apitest.DeclaredVariant{Name: "an unknown element declaring a newer schema version", Unknown: true, Declares: reads + 1, Newer: true})
		cut := apitest.DatabaseCut(t, database)
		declares := fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", reads+1, reads)
		base := "/api/v1/artifacts/" + document.ID
		messages := map[string]string{}
		for target, response := range map[string]*httptest.ResponseRecorder{
			"changes":                   apitest.DispatchRequest(t, handler, http.MethodGet, base+"/changes?from=1&to=2", nil, "alice"),
			"version blocks":            apitest.DispatchRequest(t, handler, http.MethodGet, base+"/versions/2?blocks=true", nil, "alice"),
			"v2 version blocks":         apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document.ID+"/versions/2?include=blocks", nil, "alice"),
			"blocks at a cut":           apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, owner+"/artifacts/"+document.Slug+"/blocks", cut), nil, "alice"),
			"text with blocks at a cut": apitest.TextRead(t, handler, testserver.WithAsOf(t, base+"/text?blocks=true", cut), false),
		} {
			answer := apitest.DecodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			element, versions := strings.Index(answer.Error, docs.UnknownElementForTest), strings.Index(answer.Error, declares)
			if response.Code != http.StatusConflict || answer.Code != "DOC_NEWER_CONTENT" || !strings.Contains(answer.Error, "Try again in one minute. Do not replace or rebuild the document") || element < 0 || versions < element {
				t.Errorf("GET %s of a version declaring schema version %d: status=%d body=%s, want 409 DOC_NEWER_CONTENT naming %q and then %q", target, reads+1, response.Code, response.Body.String(), docs.UnknownElementForTest, declares)
			}
			messages[target] = answer.Error
		}
		first := messages["changes"]
		for target, message := range messages {
			if message != first {
				t.Errorf("%s answered %q, the changes %q: want one message on every route", target, message, first)
			}
		}
		requireNewerContentWarnings(t, logs, len(messages))
	})
}

const newerContentWarning = "dispatch: API document holds an element this build cannot read"

func requireNewerContentWarnings(t *testing.T, logs *logtest.Recorder, least int) {
	t.Helper()
	warned := 0
	for _, record := range logs.Records() {
		if record.Message != newerContentWarning {
			continue
		}
		warned++
		attributes := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			attributes[attr.Key] = attr.Value.String()
			return true
		})
		if !strings.Contains(attributes["elements"], docs.UnknownElementForTest) {
			t.Errorf("the warn line's elements are %q, want the element %q among them", attributes["elements"], docs.UnknownElementForTest)
		}
		if len(attributes) != 1 {
			t.Errorf("the warn line carries %v, want the elements alone: every other reading of the refusal carries what the route wrapped it in", attributes)
		}
		for key, value := range attributes {
			if strings.Contains(value, docs.ErrDocNewerContent.Error()) {
				t.Errorf("the warn line's %s carries the refusal's own message, which no log of ours writes: %q", key, value)
			}
		}
	}
	if warned < least {
		t.Errorf("warn lines %q = %d, want at least one per route the document refused (%d)", newerContentWarning, warned, least)
	}
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestAnEnumValueThisBuildDoesNotListIsLoggedByItsAttributeAlone(t *testing.T) {
	const address = "person-7@example.com"
	const footnoteWarning = "dispatch: parse a document's footnote definitions for its blocks' trees"
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	artifact := testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, "kind.md", func(ctx context.Context, database *store.Store, artifactID string) error {
		return docs.AppendStoredChangeForTest(ctx, database, artifactID, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
			callout := crdt.NewYXmlElement("callout")
			fragment.InsertElement(transaction, len(fragment.Children()), callout)
			callout.SetAttributeValue(transaction, "kind", address)
			paragraph := crdt.NewYXmlElement("paragraph")
			callout.InsertElement(transaction, 0, paragraph)
			body := crdt.NewYXmlText()
			paragraph.InsertText(transaction, 0, body)
			body.Insert(transaction, 0, "Registered.", nil)
			return nil
		})
	})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
	answer := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusConflict || answer.Code != "DOC_NEWER_CONTENT" || !strings.Contains(answer.Error, address) {
		t.Fatalf("/text: status=%d body=%s, want 409 DOC_NEWER_CONTENT quoting the callout's kind", response.Code, response.Body.String())
	}

	footnotes, declaredStore, declaredDeps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	apitest.CreateReferenceAPIProject(t, footnotes, "ENL")
	declared := apitest.DeclaredIssue(t, footnotes, "ENL", ":::requirement{#r1}\n"+apitest.CallsDefinedFootnote+"\n:::\n\n"+apitest.FootnoteDefinedOutside)
	requirement := refs.BlockRef("dispatch://"+declared.Key+"/spec", "r1")
	if proposed := apitest.WriteStateAs(t, footnotes, declared.Key, requirement, graphstore.StateProposed, "alice"); proposed.Code != http.StatusOK {
		t.Fatalf("propose %s: status=%d body=%s", requirement, proposed.Code, proposed.Body.String())
	}
	peer := apitest.ConnectBrowserPeer(t, declaredDeps.Docs.(*docs.Service), declared.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	if _, err := declaredStore.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = markdown || $2 where artifact_id = $1::uuid and number = 1`,
		declared.PrimaryArtifactID, "\n:::callout{kind=\""+address+"\"}\nRegistered.\n:::\n"); err != nil {
		t.Fatalf("store the callout in version 1 of %s's spec: %v", declared.Key, err)
	}
	apitest.StoreDeclaredVersion(t, declaredStore, declared.PrimaryArtifactID, 1,
		apitest.DeclaredVariant{Name: "a callout kind declaring a newer schema version", Declares: pmdoc.SchemaVersion() + 1, Newer: true})
	apitest.TreeAt(t, footnotes, "/api/v1/references?"+url.Values{"to": {requirement}}.Encode(), "node.text_tree")

	warned, footnoteRefusals := 0, 0
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("a log message holds the callout's kind: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("the line %q holds the callout's kind in %s: %q", record.Message, attribute.Key, attribute.Value.String())
			}
			if record.Message == newerContentWarning && attribute.Key == "elements" {
				warned++
				elements, _ := attribute.Value.Any().([]string)
				if want := []string{"callout kind value"}; !slices.Equal(elements, want) {
					t.Errorf("the warning's elements are %q, want %q", attribute.Value.String(), want)
				}
			}
			return true
		})
		if record.Message == footnoteWarning {
			footnoteRefusals++
		}
	}
	if warned == 0 {
		t.Errorf("the log has no line %q naming the elements", newerContentWarning)
	}
	if footnoteRefusals == 0 {
		t.Errorf("the log has no line %q: the read of the declared version's footnote definitions did not refuse it", footnoteWarning)
	}
}
