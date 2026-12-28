package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestSavedVersionAddressTreeNegotiation(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "SVAT", "Saved block addresses", "First ledger.\n\nSecond ledger.\n")
	const legacyTree = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"First ledger."}]},{"type":"paragraph","content":[{"type":"text","text":"Second ledger."}]}]}`
	const addressedTree = `{"type":"doc","content":[{"type":"paragraph","attrs":{"blockId":"saved-block-1"},"content":[{"type":"text","text":"First ledger."}]},{"type":"paragraph","attrs":{"blockId":"saved-block-2"},"content":[{"type":"text","text":"Second ledger."}]}]}`
	var markdown string
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		target := prefix + "/artifacts/" + issue.PrimaryArtifactID + "/versions/1"
		read := func(header string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("X-Dispatch-User", "alice")
			req.Header.Set("Dispatch-Trees", header)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("%s (%s) returned %d: %s", target, header, response.Code, response.Body.String())
			}
			if vary := strings.Join(response.Header().Values("Vary"), ","); !strings.Contains(vary, "Dispatch-Trees") {
				t.Errorf("%s (%s) Vary=%q, want Dispatch-Trees", target, header, vary)
			}
			return response
		}
		legacy := read("1")
		addressed := read("version-blocks")
		for _, row := range []struct {
			label, want string
			response    *httptest.ResponseRecorder
		}{{"legacy", legacyTree, legacy}, {"addressed", addressedTree, addressed}} {
			got, held := valueAt(t, row.response, "markdown_tree")
			if !held || !bytes.Equal(got, sameShape(t, json.RawMessage(row.want))) {
				t.Errorf("%s %s markdown_tree = %s, want %s", target, row.label, got, row.want)
			}
		}
		if again := read("1"); !bytes.Equal(legacy.Body.Bytes(), again.Body.Bytes()) {
			t.Errorf("%s legacy payload changed after the addressed request", target)
		}
		if again := read("version-blocks"); !bytes.Equal(addressed.Body.Bytes(), again.Body.Bytes()) {
			t.Errorf("%s addressed payload changed after the legacy request", target)
		}
		legacyMarkdown, _ := valueAt(t, legacy, "markdown")
		addressedMarkdown, _ := valueAt(t, addressed, "markdown")
		if !bytes.Equal(legacyMarkdown, addressedMarkdown) {
			t.Errorf("%s changed Markdown from %s to %s", target, legacyMarkdown, addressedMarkdown)
		}
		if err := json.Unmarshal(legacyMarkdown, &markdown); err != nil {
			t.Fatalf("decode version Markdown: %v", err)
		}
	}
	awaitBackgroundWrites(t, served)
	for mode, want := range map[pmdoc.DisplayMode]string{
		pmdoc.DisplayVersion:          legacyTree,
		pmdoc.DisplayVersionAddresses: addressedTree,
	} {
		stored, held := storedTreeIn(t, database, mode, markdown)
		if !held || !bytes.Equal(sameShape(t, stored), sameShape(t, json.RawMessage(want))) {
			t.Errorf("cached version display mode %d = %s, want %s", mode, stored, want)
		}
	}
}

func TestSavedVersionBlockChecksVisibility(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	const source = "A saved ledger passage."
	issue := createInteractionIssue(t, handler, "SAVV", "Saved block visibility", source)
	var refKey string
	if err := database.Pool.QueryRow(t.Context(),
		`select ref_key from artifacts where id = $1::uuid`, issue.PrimaryArtifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the document's address: %v", err)
	}
	target := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+refKey+"#b-saved-block-1@v1")
	read := func(login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
	requireText := func(login string) {
		t.Helper()
		response := read(login)
		if response.Code != http.StatusOK {
			t.Fatalf("read as %s: status=%d body=%s, want the saved block", login, response.Code, response.Body.String())
		}
		pin := decodeBody[model.GraphReferences](t, response).Node.Pin
		if pin == nil || pin.Text != source {
			t.Fatalf("read as %s: pin=%#v, want %q", login, pin, source)
		}
	}
	requireText("bob")

	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: "block", ID: refKey + "#saved-block-1", Supertag: "block", State: graphstore.StateLive,
		MadeAt: time.Now(),
		MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("restrict the block to its author: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	hidden := read("bob")
	if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), source) {
		t.Errorf("read of the restricted block as bob: status=%d body=%s, want 404 without saved text", hidden.Code, hidden.Body.String())
	}
	requireText("alice")
}

func TestSavedBlockReferenceReadsTheRequestedVersion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const (
		project = "SVPN"
		first   = "The first ledger stays."
		initial = "The old ledger travels."
		chosen  = "The middle ledger travels."
		latest  = "The new ledger travels."
	)
	markdown := first + "\n\n" + initial + "\n"
	issue := createInteractionIssue(t, handler, project, "Saved block at a later pin", markdown)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		map[string]string{"name": "Ledger.md", "content": markdown}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	document := decodeBody[artifactUploadResponse](t, created).Artifact
	for _, owner := range []struct{ name, id, ref string }{
		{"issue", issue.PrimaryArtifactID, "dispatch://" + issue.Key + "/spec"},
		{"project", document.ID, "dispatch://" + project + "/artifact/" + document.Slug},
	} {
		editPath := "/api/v1/artifacts/" + owner.id + "/edits"
		for _, change := range []struct {
			find, replace string
			version       int
		}{{initial, chosen, 2}, {chosen, latest, 3}} {
			response := dispatchRequest(t, handler, http.MethodPost, editPath, map[string]any{
				"ops":     []map[string]string{{"op": "replace", "find": change.find, "with": change.replace}},
				"summary": "Save the revised ledger",
			}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("edit the %s document: status=%d body=%s", owner.name, response.Code, response.Body.String())
			}
			version := decodeBody[editArtifactResponse](t, response).Version
			if version == nil || version.Number != change.version {
				t.Fatalf("edit the %s document returned version %#v, want %d", owner.name, version, change.version)
			}
		}
		for _, api := range []string{"/api/v1", "/api/v2"} {
			for _, row := range []struct {
				version int
				text    string
			}{{2, chosen}, {1, initial}, {3, latest}} {
				ref := owner.ref + "#b-saved-block-2@v" + strconv.Itoa(row.version)
				target := api + "/references?to=" + url.QueryEscape(ref)
				response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
				}
				pin := decodeBody[model.GraphReferences](t, response).Node.Pin
				if pin == nil || pin.Version != row.version || pin.Text != row.text || pin.Ref != ref {
					t.Errorf("read %s: pin=%#v, want version %d and text %q", target, pin, row.version, row.text)
				}
			}
		}
	}
}
