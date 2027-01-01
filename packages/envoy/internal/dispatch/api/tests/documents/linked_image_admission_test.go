//go:build testhooks

package documents_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An editor built before linked images drops the link from its copy of a document. So it is held
// read-only in a document that holds one, and writes in every other. One that creates more than this
// build, as that of the release right before linked images does, is read-only in both.
func TestAnEditorBuiltBeforeLinkedImagesWritesOnlyWhereItCanRemoveNoLink(t *testing.T) {
	t.Parallel()
	const linked, plain = `[![x](i.png "t")](https://u.com "lt")`, `![x](i.png "t")`
	version := strconv.Itoa(pmdoc.SchemaVersion())
	beforeToken := strconv.Itoa(pmdoctest.BeforeLinkedImagesSchemaVersion)
	before := "schema_version=" + beforeToken + "&schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable())
	createsMore := "schema_version=" + beforeToken + "&schema_creatable=" + strconv.Itoa(pmdoctest.BeforeLinkedImagesSchemaCreatable)
	for _, c := range []struct {
		name     string
		line     string
		query    string
		token    string
		writable bool
	}{
		{name: "an editor built before linked images, where the document holds one", line: linked, query: before, token: beforeToken},
		{name: "an editor built before linked images, where the document holds none", line: plain, query: before, token: beforeToken, writable: true},
		{name: "an editor built before linked images that creates what this build does not, where the document holds none", line: plain, query: createsMore, token: beforeToken},
		{name: "a page from before the manifest that fetched this build's version", line: linked, query: "schema_version=" + version, token: version},
		{name: "a page of this build", line: linked, query: schemapage.Query(), token: version, writable: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			spec := "Before.\n\n" + c.line + "\n"
			documentService, handler, _ := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A linked image", spec)
			artifactID := issue.PrimaryArtifactID
			if got := artifactMarkdown(t, handler, artifactID); got != spec {
				t.Fatalf("GET ?include=text of the written document = %q, want %q", got, spec)
			}
			server := httptest.NewServer(http.HandlerFunc(documentService.ServeHTTP))
			testcleanup.Add(t, server.Close)
			peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+artifactID+"?"+c.query,
				http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
			testwait.Receive(t, "the room's answer to the page's sync step 1", peer.Answers)
			scope, err := peer.AwaitAuthentication(t, c.token)
			if err != nil {
				t.Fatalf("authenticate the page with token %q: %v", c.token, err)
			}
			if want := map[bool]string{true: "read-write", false: "readonly"}[c.writable]; scope != want {
				t.Fatalf("a page presenting %s with token %q is admitted %q, want %q", c.query, c.token, scope, want)
			}

			want := spec
			if c.writable {
				want = "Before, edited.\n\n" + c.line + "\n"
			}
			if c.writable || c.line == plain {
				sendFromPeer(t, peer, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					tree, err := pmdoc.ReadInTransaction(txn, fragment)
					if err != nil {
						return err
					}
					tree.Children[0].Children[0].Text = "Before, edited."
					return pmdoc.Update(txn, fragment, tree)
				})
			} else {
				sendFromPeer(t, peer, removeImageLinks)
			}
			if err := peer.AskForDocument(); err != nil {
				t.Fatalf("ask the room for its document: %v", err)
			}
			room, err := docspeer.AnswerDoc(testwait.Receive(t, "the room's answer after the page's update", peer.Answers))
			if err != nil {
				t.Fatalf("decode the room's answer: %v", err)
			}
			if got := apitest.RenderDocument(t, room); got != want {
				t.Errorf("the room holds %q after the update of a page presenting %s, want %q", got, c.query, want)
			}
			if c.writable {
				apitest.WaitForLiveText(t, documentService, artifactID, "Before, edited.")
			}
			if got := artifactMarkdown(t, handler, artifactID); got != want {
				t.Errorf("GET ?include=text after the update of a page presenting %s = %q, want %q", c.query, got, want)
			}
		})
	}
}

func sendFromPeer(t *testing.T, peer *docstest.Peer, change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		changeErr = change(txn, fragment)
	}); err != nil || changeErr != nil {
		t.Fatalf("send the page's update: %v, %v", err, changeErr)
	}
}

func removeImageLinks(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
	removed := 0
	var walk func(*crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		for _, child := range parent.Children() {
			element, isElement := child.(*crdt.YXmlElement)
			if !isElement {
				continue
			}
			if element.NodeName == "image" {
				for _, key := range []string{"link", "linkTitle"} {
					if _, held := element.GetAttributeValue(key); held {
						element.DeleteAttribute(txn, key)
						removed++
					}
				}
			}
			walk(&element.YXmlFragment)
		}
	}
	walk(fragment)
	if removed != 2 {
		return errors.New("the page's copy holds no image link and link title to remove")
	}
	return nil
}

func artifactMarkdown(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"?include=text", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET ?include=text: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, response).Markdown
}
