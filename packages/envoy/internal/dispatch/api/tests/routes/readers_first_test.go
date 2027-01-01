//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/newerversion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const readersFirstVersion = 12

func useReadersFirstSchema(t *testing.T) {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(apitest.ManifestAsOf(t, readersFirstVersion), &schema); err != nil {
		t.Fatalf("decode the block schema as of version %d: %v", readersFirstVersion, err)
	}
	pmdoctest.UseBlockSchema(t, schema)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it installs the readers-first manifest for the whole process (useReadersFirstSchema), which every test beside it would read and write by.
func TestTheNewTypesAreReadButNotWrittenBeforeTheirNodePass(t *testing.T) {
	useReadersFirstSchema(t)
	handler, database, documents := testserver.SettlingCarryDocuments(t, apitest.PastTheRun)
	const intro = "Introductory prose.\n\n"
	const requirement = ":::requirement{#target}\nA requirement.\n:::\n\n"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Read before writing", intro+requirement)
	id := issue.PrimaryArtifactID
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	path := "/api/v1/artifacts/" + id
	upload := func(markdown string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost, owner, map[string]any{
			"actor": apitest.SessionActor(), "name": "spec.md", "content": markdown,
			"precondition": apitest.UploadBaseNamed(t, handler, owner, "spec.md"),
		})
	}
	edit := func(op map[string]string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost, path+"/edits", map[string]any{
			"actor": apitest.SessionActor(), "ops": []map[string]string{op},
		})
	}
	suggest := func(key, quote, with string) string {
		t.Helper()
		created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": quote},
			"suggestion": map[string]string{"replace_with": with}, "actor": apitest.SessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest %q over %q on %s: %d %s", with, quote, key, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, created).ID
	}
	accept := func(comment string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/accept", map[string]any{}, "alice")
	}
	const initialAsk = ":::ask{#read-it}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	apitest.InsertDecisionMarkdown(t, handler, id, initialAsk, 2)
	asks := apitest.SettledDecisionBlocks(t, handler, documents, issue.Key, id, map[string]string{"read-it": "Which day?"})
	apitest.AnswerDecisionBlock(t, handler, asks["read-it"], "alice", []string{"Friday"}, "", nil)
	apitest.SettledVersion(t, handler, documents, id, 3)
	before := apitest.LatestVersion(t, database, id).Number
	const decision = ":::decision{#decide uncertainty=\"low\"}\nWe chose Friday.\n:::\n"
	bareDecision := strings.Replace(decision, ` uncertainty="low"`, "", 1)
	const reading = ":::reading{#reading}\nThe agent reads it as Friday.\n:::\n"
	askWithReading := "::::ask{#read-it}\nWhich day?\n\n- Friday\n- Monday\n\n" + reading + "::::\n"
	target := "dispatch://" + issue.Key + "/spec#b-target"
	shaped := `shaped="` + target + `"`
	askWithShaped := ":::ask{#read-it " + shaped + "}\nWhich day?\n\n- Friday\n- Monday\n:::\n"
	for index, tc := range []struct{ element, markdown, insert string }{
		{`typed block "decision"`, intro + requirement + initialAsk + "\n" + bareDecision, bareDecision},
		{`typed block "reading"`, intro + requirement + askWithReading, strings.Replace(askWithReading, "#read-it", "#other-ask", 1)},
		{`attribute "shaped" of typed block "ask"`, intro + requirement + askWithShaped, strings.Replace(askWithShaped, "#read-it", "#other-ask", 1)},
	} {
		want := "this Dispatch build reads " + tc.element + " but cannot write it yet"
		for _, write := range []struct {
			name string
			run  func() *httptest.ResponseRecorder
		}{
			{"upload", func() *httptest.ResponseRecorder { return upload(tc.markdown) }},
			{"doc-edit insert", func() *httptest.ResponseRecorder {
				return edit(map[string]string{"op": "insert", "after": "end", "markdown": tc.insert})
			}},
			{"doc-edit replace", func() *httptest.ResponseRecorder {
				return edit(map[string]string{"op": "replace", "find": "Introductory prose.", "with": "Introductory prose.\n\n" + tc.insert})
			}},
		} {
			response := write.run()
			refusal := apitest.DecodeBody[struct {
				Error string `json:"error"`
			}](t, response)
			if response.Code != http.StatusBadRequest || !strings.Contains(refusal.Error, want) {
				t.Fatalf("%s of %s = %d %s, want refusal %q", write.name, tc.element, response.Code, response.Body.String(), want)
			}
			if got := apitest.LatestVersion(t, database, id).Number; got != before {
				t.Fatalf("%s of %s changed version from %d to %d", write.name, tc.element, before, got)
			}
		}
		plain := apitest.CreateInteractionIssue(t, handler, "SUG"+string(rune('A'+index)), "Suggest "+tc.element, intro+requirement)
		suggestion := suggest(plain.Key, "Introductory prose.", "Introductory prose.\n\n"+tc.insert)
		unaccepted := apitest.LatestVersion(t, database, plain.PrimaryArtifactID).Number
		response := accept(suggestion)
		refusal := apitest.DecodeBody[struct {
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusBadRequest || !strings.Contains(refusal.Error, want) {
			t.Fatalf("accepted suggestion of %s = %d %s, want refusal %q", tc.element, response.Code, response.Body.String(), want)
		}
		if got := apitest.LatestVersion(t, database, plain.PrimaryArtifactID).Number; got != unaccepted {
			t.Fatalf("accepted suggestion of %s changed version from %d to %d", tc.element, unaccepted, got)
		}
	}

	oldOpener := apitest.AskDirective(t, testserver.VersionMarkdown(t, handler, id, before), "read-it")
	seedAsk := strings.Replace(askWithReading, "::::ask{#read-it}", ":"+strings.TrimSuffix(oldOpener, "}")+" "+shaped+"}", 1)
	if !strings.Contains(seedAsk, shaped) {
		t.Fatalf("fixture has no shaped ask: %s", seedAsk)
	}
	seed := intro + requirement + decision + "\n" + seedAsk
	stored := newerversion.StoreNewerVersion(t, database.Pool, id, seed)
	requireRead := func(prose string, version int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path+"/text", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(texttrees.Header, "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("read version %d's live text: %d %s", version, response.Code, response.Body.String())
		}
		text := apitest.DecodeBody[documentkit.ArtifactTextForTest](t, response)
		if text.Version == nil || *text.Version != version || !apitest.Contains(prose, ":::decision{#decide", ":::reading{#reading", shaped)(text.Markdown) {
			t.Fatalf("version %d's live text lost stored content: %s", version, response.Body.String())
		}
		if !apitest.Contains(`"type":"decision"`, `"type":"reading"`, `"shaped"`, target)(string(text.MarkdownTree)) {
			t.Fatalf("version %d's display tree lost stored content: %s", version, text.MarkdownTree)
		}
	}
	requirePointer := func() {
		t.Helper()
		var projections, blockTuples, askTuples int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from block_refs where artifact_id = $1 and block_id = 'read-it' and kind = 'shaped'),
			       (select count(*) from graph_tuples where from_kind = 'block' and from_id = a.ref_key || '#read-it' and kind = 'shaped'),
			       (select count(*) from graph_tuples where from_kind = 'ask' and from_id = $2 and kind = 'shaped' and asserted)
			from artifacts a where a.id = $1
		`, id, asks["read-it"]).Scan(&projections, &blockTuples, &askTuples); err != nil || projections != 1 || blockTuples != 0 || askTuples != 1 {
			t.Fatalf("shaped projection / block tuple / ask tuple = %d/%d/%d (%v), want 1/0/1", projections, blockTuples, askTuples, err)
		}
	}
	requireRead("Introductory prose.", stored)
	if response := edit(map[string]string{"op": "replace", "find": "Introductory prose.", "with": "Edited prose."}); response.Code != http.StatusOK {
		t.Fatalf("edit beside the stored decision: %d %s", response.Code, response.Body.String())
	}
	requireRead("Edited prose.", stored+1)
	requirePointer()
	live, _ := testserver.DocumentTexts(t, handler, id)
	if response := upload(strings.Replace(live, "Edited prose.", "Uploaded prose.", 1)); response.Code != http.StatusCreated {
		t.Fatalf("upload beside the stored decision: %d %s", response.Code, response.Body.String())
	}
	requireRead("Uploaded prose.", stored+2)
	requirePointer()
	second := strings.Replace(decision, "#decide", "#another", 1)
	if response := edit(map[string]string{"op": "insert", "after": "end", "markdown": second}); response.Code != http.StatusOK {
		t.Fatalf("insert a second decision into the document already holding one: %d %s", response.Code, response.Body.String())
	}
	requireRead("Uploaded prose.", stored+3)
	requirePointer()
	var address string
	if err := database.Pool.QueryRow(t.Context(), `select node_id from document_blocks where artifact_id = $1 and block_id = 'another'`, id).Scan(&address); err != nil {
		t.Fatalf("read the second decision's block address: %v", err)
	}
	node, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, "block", address)
	if err != nil || !found || node.Supertag != "decision" {
		t.Fatalf("the second decision's node = %+v (found %t, %v), want a decision node", node, found, err)
	}
	var typed int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'block' and from_id = $1 and kind = 'uncertainty' and asserted`, address).Scan(&typed); err != nil || typed == 0 {
		t.Fatalf("the second decision states %d uncertainty tuples (%v), want its uncertainty stated", typed, err)
	}
	replaced := strings.Replace(decision, "#decide", "#replaced", 1)
	if response := edit(map[string]string{"op": "replace", "find": "Uploaded prose.", "with": "Replaced prose.\n\n" + replaced}); response.Code != http.StatusOK {
		t.Fatalf("replace with a decision beside the stored decision: %d %s", response.Code, response.Body.String())
	}
	requireRead("Replaced prose.", stored+4)
	requirePointer()
	suggested := strings.Replace(decision, "#decide", "#suggested", 1)
	if response := accept(suggest(issue.Key, "Replaced prose.", "Suggested prose.\n\n"+suggested)); response.Code != http.StatusOK {
		t.Fatalf("accept a suggestion of a decision beside the stored decision: %d %s", response.Code, response.Body.String())
	}
	requireRead("Suggested prose.", apitest.LatestVersion(t, database, id).Number)
	requirePointer()
	if live, _ := testserver.DocumentTexts(t, handler, id); !strings.Contains(live, ":::decision{#replaced") || !strings.Contains(live, ":::decision{#suggested") {
		t.Fatalf("the live text after the replace and the accept lacks a decision either wrote, want both:\n%s", live)
	}
}
