//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func requireRefusedAtCut(t *testing.T, what string, answer apitest.AsOfAnswer, status int, code string) {
	t.Helper()
	var refusal apitest.RefusalAnswer
	_ = json.Unmarshal(answer.Body, &refusal)
	if answer.Status != status || refusal.Code != code {
		t.Errorf("%s answers %d %s, want %d %s", what, answer.Status, apitest.AbbreviateAnswer(answer.Body), status, code)
	}
}

const notesAtTheCut = "# Notes\n\nThe notes as the cut finds them.\n\n" +
	":::requirement{#r1}\nThe notes hold a requirement.\n:::\n\n" +
	"To be decided.\n\nTo be decided.\n\n" +
	"| Name | Value |\n| --- | --- |\n| cut | before |\n"

const repeatedBlockText = "To be decided."

func TestADocumentReadAtACutIsTheVersionThen(t *testing.T) {
	t.Parallel()
	documentService, handler, database := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASDV", "Documents read at a cut", "# Spec\n\nThe spec.\n")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", notesAtTheCut).Artifact
	text := "/api/v1/artifacts/" + notes.ID + "/text"
	reads := []struct{ name, route, target, blocks string }{
		{name: "the document's text", route: "GET /api/v1/artifacts/{id}/text", target: text},
		{name: "the document's text with its blocks", route: "GET /api/v1/artifacts/{id}/text", target: text + "?blocks=true", blocks: "/blocks"},
		{name: "the document's blocks under its issue", route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", target: "/api/v1/issues/" + issue.Key + "/artifacts/" + notes.Slug + "/blocks"},
		{name: "the document itself", route: "GET /api/v1/artifacts/{id}", target: "/api/v1/artifacts/" + notes.ID},
		{name: "the document's first version", route: "GET /api/v1/artifacts/{id}/versions/{number}", target: "/api/v1/artifacts/" + notes.ID + "/versions/1"},
		{name: "the /api/v2 document", route: "GET /api/v2/artifacts/{id}", target: "/api/v2/artifacts/" + notes.ID},
		{name: "the /api/v2 document with its text", route: "GET /api/v2/artifacts/{id}", target: "/api/v2/artifacts/" + notes.ID + "?include=text"},
		{name: "the /api/v2 document with its blocks", route: "GET /api/v2/artifacts/{id}", target: "/api/v2/artifacts/" + notes.ID + "?include=blocks", blocks: "/blocks"},
		{name: "the /api/v2 document with its text and blocks", route: "GET /api/v2/artifacts/{id}", target: "/api/v2/artifacts/" + notes.ID + "?include=text,blocks", blocks: "/blocks"},
		{name: "the issue's /api/v2 documents with their blocks", route: "GET /api/v2/issues/{key}/artifacts", target: "/api/v2/issues/" + issue.Key + "/artifacts?include=blocks", blocks: "/items/*/blocks"},
		{name: "the project's /api/v2 documents with their blocks", route: "GET /api/v2/projects/{key}/artifacts", target: "/api/v2/projects/ASDV/artifacts?include=blocks", blocks: "/items/*/blocks"},
	}
	then := make([]apitest.AsOfAnswer, len(reads))
	for index, read := range reads {
		if then[index] = apitest.DocumentRead(t, handler, read.target); then[index].Status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", read.target, then[index].Status, then[index].Body)
		}
	}
	var thenText core.ArtifactTextForTest
	if err := json.Unmarshal(then[1].Body, &thenText); err != nil {
		t.Fatalf("decode the text read at the cut: %v", err)
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())

	testserver.EditIssueDocument(t, handler, issue.Key, notes.Slug, []map[string]any{{"op": "insert", "after": "end", "markdown": "A version made after the cut.\n"}})
	peer := apitest.ConnectBrowserPeer(t, documentService, notes.ID)
	testcleanup.Add(t, peer.Close)
	peer.AppendParagraph(t, "Typed after the cut and versioned by nobody.")
	apitest.WaitForLiveText(t, documentService, notes.ID, "versioned by nobody")
	var present core.ArtifactTextForTest
	if err := json.Unmarshal(apitest.DocumentRead(t, handler, text+"?blocks=true").Body, &present); err != nil {
		t.Fatalf("decode the present text: %v", err)
	}
	if !strings.Contains(present.Markdown, "A version made after the cut.") || !strings.Contains(present.Markdown, "versioned by nobody") ||
		present.Version == nil || *present.Version != 2 {
		t.Fatalf("the present text is version %v %q, want version 2 holding the version and the edit made after the cut", present.Version, present.Markdown)
	}

	for index, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			asOf := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, read.target, cut))
			comparison := testserver.AsOfComparison{Route: read.route, Cut: cut, World: &testserver.AsOfWorld{}}
			for _, problem := range comparison.Problems(then[index], asOf) {
				t.Errorf("%s: %s", read.target, problem)
			}
			if read.blocks == "" && !strings.HasSuffix(read.target, "/blocks") {
				return
			}
			doc, err := apitest.DecodeAsOfBody(asOf.Body)
			if err != nil {
				t.Fatalf("decode the answer at the cut: %v: %s", err, apitest.AbbreviateAnswer(asOf.Body))
			}
			blocks, markdown := doc, thenText.Markdown
			if read.blocks != "" {
				document, _ := doc.(map[string]any)
				if items, paged := document["items"].([]any); paged {
					held := slices.IndexFunc(items, func(item any) bool { return item.(map[string]any)["id"] == notes.ID })
					if held < 0 {
						t.Fatalf("the page at the cut lacks the document %s: %s", notes.ID, apitest.AbbreviateAnswer(asOf.Body))
					}
					document, _ = items[held].(map[string]any)
				}
				blocks = document["blocks"]
				if text, given := document["markdown"].(string); given {
					markdown = text
				}
			}
			listed, _ := blocks.([]any)
			if len(listed) == 0 {
				t.Fatalf("the answer at the cut lists no block: %s", apitest.AbbreviateAnswer(asOf.Body))
			}
			absent := apitest.AbsentPointers(asOf.Header.Get(contracts.DispatchAsOfAbsentHeader))
			for _, member := range []string{"token", "embedding", "references", "id", "table/rows/*/id", "table/rows/*/cells/*/id"} {
				if pointer := read.blocks + "/*/" + member; !slices.Contains(absent, pointer) {
					t.Errorf("the answer at the cut names %v absent, want %s", absent, pointer)
				}
			}
			repeated := 0
			for position, element := range listed {
				block := element.(map[string]any)
				from, _ := block["from"].(json.Number).Int64()
				to, _ := block["to"].(json.Number).Int64()
				if from < 0 || to < from || int(to) > len(markdown) {
					t.Fatalf("block %d spans %d to %d, outside the %d bytes of the markdown at the cut", position, from, to, len(markdown))
				}
				blockText := markdown[from:to]
				id, given := block["id"]
				switch {
				case blockText == repeatedBlockText:
					repeated++
					if given {
						t.Errorf("block %d (%q) gives the id %v at the cut: a version that holds its text twice records no id of either", position, blockText, id)
					}
				case !given || id == "":
					t.Errorf("block %d (%q) gives no id at the cut, which the version's block index records", position, blockText)
				}
				for _, member := range []string{"token", "embedding", "references"} {
					if value, ok := block[member]; ok {
						t.Errorf("block %d (%q) gives %s %v at the cut, which the version does not record", position, blockText, member, value)
					}
				}
				if table, ok := block["table"].(map[string]any); ok {
					for _, row := range table["rows"].([]any) {
						if _, ok := row.(map[string]any)["id"]; ok {
							t.Errorf("a row of table %v gives an id at the cut, which the block index does not record", id)
						}
						for _, cell := range row.(map[string]any)["cells"].([]any) {
							if _, ok := cell.(map[string]any)["id"]; ok {
								t.Errorf("a cell of table %v gives an id at the cut, which the block index does not record", id)
							}
						}
					}
				}
			}
			if repeated != 2 {
				t.Errorf("the answer at the cut lists %d blocks of the text %q, want the 2 the version holds", repeated, repeatedBlockText)
			}
		})
	}
}

func TestAVersionThatNamesNoTypeIsRefusedAtACut(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name      string
		fileStore bool
		status    int
		code      string
		codeV2    string
	}{
		{name: "with a file store", fileStore: true, status: http.StatusInternalServerError, code: "FILE_MISSING", codeV2: "FILE_MISSING"},
		{name: "with no file store", status: http.StatusServiceUnavailable, code: "FILE_STORE_UNAVAILABLE", codeV2: "FILE_STORE_UNCONFIGURED"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			if variant.fileStore {
				options.Files = filestest.NewMemory()
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			type versionCase struct {
				stores, project, write string
				newer                  string
				typeless               bool
				issue                  string
				document               model.Artifact
				number                 int
				markdown               string
			}
			cases := []*versionCase{
				{stores: "no markdown, no bytes and no hash", project: "ASNT", typeless: true,
					write: `update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1`},
				{stores: "no markdown, no bytes and no hash, after a version that stores markdown", project: "ASNO", typeless: true,
					newer: apitest.TwoChecks + "\nThe second version, whose row the test then empties.\n",
					write: `update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1 and number = 2`},
				{stores: "the empty markdown", project: "ASNE", write: `update artifact_versions set markdown = '' where artifact_id = $1`},
				{stores: "markdown", project: "ASNM"},
			}
			for _, c := range cases {
				c.issue = apitest.CreateInteractionIssue(t, handler, c.project, "A version read at a cut", "The spec.\n").Key
				c.document = apitest.UploadDocument(t, handler, "/api/v1/issues/"+c.issue, "verification.md", apitest.TwoChecks).Artifact
				if c.newer != "" {
					apitest.UploadDocument(t, handler, "/api/v1/issues/"+c.issue, "verification.md", c.newer)
				}
			}
			testserver.SettlePendingDocuments(t, database, served)
			testserver.SettleServed(t, served)
			for _, c := range cases {
				if c.write != "" {
					if _, err := database.Pool.Exec(t.Context(), c.write, c.document.ID); err != nil {
						t.Fatalf("write the version that stores %s: %v", c.stores, err)
					}
				}
				var numbers []int
				var markdowns []*string
				var typeless []bool
				if err := database.Pool.QueryRow(t.Context(), `
					select array_agg(number order by number), array_agg(markdown order by number),
					       array_agg(markdown is null and content is null and sha256 is null order by number)
					from artifact_versions where artifact_id = $1`, c.document.ID).Scan(&numbers, &markdowns, &typeless); err != nil {
					t.Fatalf("read the versions of the document whose newest version stores %s: %v", c.stores, err)
				}
				storing := make([]bool, len(markdowns))
				for index, markdown := range markdowns {
					storing[index] = markdown != nil
				}
				want := []bool{!c.typeless}
				if c.newer != "" {
					want = []bool{true, !c.typeless}
				}
				newest := len(numbers) - 1
				if !slices.Equal(storing, want) || typeless[newest] != c.typeless {
					t.Fatalf("the document whose newest version stores %s holds the versions %v, storing markdown %v and naming no type %v; want %d versions, storing markdown %v, the newest naming no type %t",
						c.stores, numbers, storing, typeless, len(want), want, c.typeless)
				}
				c.number = numbers[newest]
				c.markdown = core.DerefForTest(markdowns[newest])
			}
			cut := apitest.DatabaseCut(t, database)

			refused := func(t *testing.T, what string, answer apitest.AsOfAnswer, code string) {
				t.Helper()
				requireRefusedAtCut(t, what, answer, variant.status, code)
				if named := answer.Header.Get(contracts.DispatchAsOfHeader); named != "" {
					t.Errorf("%s names the cut %s on a refusal", what, named)
				}
			}
			answered := func(t *testing.T, what string, answer apitest.AsOfAnswer, body any) {
				t.Helper()
				if named := answer.Header.Get(contracts.DispatchAsOfHeader); answer.Status != http.StatusOK || named != cut.String() {
					t.Fatalf("%s answers %d %s=%q %s, want 200 at the cut %s", what, answer.Status, contracts.DispatchAsOfHeader, named, apitest.AbbreviateAnswer(answer.Body), cut)
				}
				if err := json.Unmarshal(answer.Body, body); err != nil {
					t.Fatalf("decode %s: %v: %s", what, err, apitest.AbbreviateAnswer(answer.Body))
				}
			}
			for _, c := range cases {
				t.Run(c.stores, func(t *testing.T) {
					numbered := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", c.document.ID, c.number)
					text := "/api/v1/artifacts/" + c.document.ID + "/text"
					blocks := "/api/v1/issues/" + c.issue + "/artifacts/" + c.document.Slug + "/blocks"
					results := "/api/v1/issues/" + c.issue + "/results"
					document := "/api/v2/artifacts/" + c.document.ID
					read := func(target string) (string, apitest.AsOfAnswer) {
						asOf := testserver.WithAsOf(t, target, cut)
						return "GET " + asOf, apitest.DocumentRead(t, handler, asOf)
					}
					if c.typeless {
						refused(t, "GET "+numbered+" now", apitest.DocumentRead(t, handler, numbered), variant.code)
						for _, target := range []string{numbered, text, text + "?blocks=true", blocks, results} {
							what, answer := read(target)
							refused(t, what, answer, variant.code)
						}
						for _, target := range []string{
							fmt.Sprintf("%s/versions/%d", document, c.number), document + "?include=text", document + "?include=blocks", document + "?include=text,blocks",
							"/api/v2/issues/" + c.issue + "/artifacts?include=blocks", "/api/v2/projects/" + c.project + "/artifacts?include=blocks",
						} {
							what, answer := read(target)
							refused(t, what, answer, variant.codeV2)
						}
						return
					}

					var version core.ArtifactVersionTextForTest
					what, answer := read(numbered)
					answered(t, what, answer, &version)
					var plain, withBlocks core.ArtifactTextForTest
					what, answer = read(text)
					answered(t, what, answer, &plain)
					what, answer = read(text + "?blocks=true")
					answered(t, what, answer, &withBlocks)
					var both core.ArtifactV2
					what, answer = read(document + "?include=text,blocks")
					answered(t, what, answer, &both)
					if core.DerefForTest(both.Markdown) != c.markdown || both.Markdown == nil || both.Blocks == nil || len(*both.Blocks) != len(*withBlocks.Blocks) {
						t.Errorf("%s answers %s, want the stored %q with its blocks", what, apitest.AbbreviateAnswer(answer.Body), c.markdown)
					}
					var listed []json.RawMessage
					what, answer = read(blocks)
					answered(t, what, answer, &listed)
					var checked struct {
						Checks []struct {
							BlockID string `json:"block_id"`
						} `json:"checks"`
					}
					what, answer = read(results)
					answered(t, what, answer, &checked)

					if version.Markdown != c.markdown || plain.Markdown != c.markdown || withBlocks.Markdown != c.markdown {
						t.Errorf("at the cut the version route reads %q, the text route %q and %q with its blocks; want the stored %q",
							version.Markdown, plain.Markdown, withBlocks.Markdown, c.markdown)
					}
					switch {
					case withBlocks.Blocks == nil:
						t.Errorf("the text route with ?blocks=true at the cut lists no blocks member")
					case c.markdown == "" && (len(*withBlocks.Blocks) != 0 || len(listed) != 0):
						t.Errorf("at the cut the empty document lists %d blocks on the text route and %d on the block route, want none",
							len(*withBlocks.Blocks), len(listed))
					case c.markdown != "" && (len(*withBlocks.Blocks) == 0 || len(listed) == 0):
						t.Errorf("at the cut the document lists %d blocks on the text route and %d on the block route, want the blocks of %q",
							len(*withBlocks.Blocks), len(listed), c.markdown)
					}
					checks := []string{}
					for _, check := range checked.Checks {
						checks = append(checks, check.BlockID)
					}
					want := []string{}
					if c.markdown != "" {
						want = []string{"k1", "k2"}
					}
					if !slices.Equal(checks, want) {
						t.Errorf("at the cut the results route reads the checks %v, want %v", checks, want)
					}

					var now core.ArtifactVersionTextForTest
					if answer := apitest.DocumentRead(t, handler, numbered); answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &now) != nil || now.Markdown != c.markdown {
						t.Errorf("GET %s now answers %d %s, want 200 with the stored %q", numbered, answer.Status, apitest.AbbreviateAnswer(answer.Body), c.markdown)
					}
					if c.write == "" {
						var live core.ArtifactTextForTest
						if answer := apitest.DocumentRead(t, handler, text); answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &live) != nil || live.Markdown != c.markdown {
							t.Errorf("GET %s now answers %d %s, want 200 with the stored %q", text, answer.Status, apitest.AbbreviateAnswer(answer.Body), c.markdown)
						}
					}
				})
			}
		})
	}
}

func TestAnAPIV2DocumentListRefusesAtACutWhatNoRecordAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ASDF", "Documents listed at a cut", "The spec.\n").Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nThe notes.\n")
	handbook := apitest.UploadDocument(t, rig.Handler, "/api/v1/projects/ASDF", "handbook.md", "# Handbook\n").Artifact.ID
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	reader, token := rig.Callers(t)[1], rig.CutCaller(t, cut)
	ofIssue, ofProject := "/api/v2/issues/"+issue+"/artifacts", "/api/v2/projects/ASDF/artifacts"
	asks, ofAgent := "/api/v2/artifacts/"+handbook+"/asks", "/api/v2/agents/"+apitest.AsOfAgentSession+"/artifacts"
	for _, form := range []struct{ target, named string }{
		{ofIssue + "?include=text", "include=text"},
		{ofIssue + "?include=text,blocks", "include=text"},
		{ofIssue + "?slug=notes.md&include=blocks&include=text", "include=text"},
		{ofProject + "?include=text", "include=text"},
		{ofProject + "?issue=" + issue, "issue=<key>"},
		{ofProject + "?reference=notes.md", "reference"},
		{asks + "?include=mark", "include=mark"},
		{asks + "?include=thread,mark", "include=mark"},
		{ofAgent, "a list with no slug"},
		{ofAgent + "?slug=&limit=1", "a list with no slug"},
	} {
		if now := rig.Read(t, reader, form.target, false); now.Status != http.StatusOK {
			t.Errorf("GET %s now answers %d %s, want 200", form.target, now.Status, apitest.AbbreviateAnswer(now.Body))
		}
		for what, answer := range map[string]apitest.AsOfAnswer{
			"with as_of":       rig.Read(t, reader, testserver.WithAsOf(t, form.target, cut), false),
			"with a cut token": rig.Read(t, token, form.target, false),
		} {
			what = "GET " + form.target + " " + what
			requireRefusedAtCut(t, what, answer, http.StatusBadRequest, contracts.DispatchAsOfNotServed)
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(answer.Body, &refusal)
			if !strings.HasPrefix(refusal.Error, form.named+": ") {
				t.Errorf("%s is refused with %q, want a refusal that names %s", what, refusal.Error, form.named)
			}
		}
	}
}

func TestAPrivateProjectsDocumentsAreMissingAtEveryCutToAPersonItDoesNotList(t *testing.T) {
	t.Parallel()
	rig := &testserver.PrivateDocumentRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})}
	rig.Private = rig.Place(t, apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	whilePublic := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePublic.Time())
	rig.MakePrivate(t)
	whilePrivate := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePrivate.Time())
	for when, cut := range map[string]asof.Cut{"while the project was public": whilePublic, "while the project was private": whilePrivate} {
		for _, pattern := range []string{
			"/api/v2/artifacts/{id}", "/api/v2/issues/{key}/artifacts", "/api/v2/projects/{key}/artifacts",
			"/api/v2/artifacts/{id}/asks", "/api/v2/artifacts/{id}/comments", "/api/v2/artifacts/{id}/events",
			"/api/v2/artifacts/{id}/versions", "/api/v2/artifacts/{id}/versions/{number}",
		} {
			target := testserver.WithAsOf(t, rig.Private.Path(pattern), cut)
			for person, want := range map[string]int{apitest.BrokerTestPerson: http.StatusOK, apitest.UnlistedPerson: http.StatusNotFound} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person)
				if answer.Code != want {
					t.Errorf("GET %s by %s at a cut %s answers %d %s, want %d", target, person, when, answer.Code, apitest.AbbreviateAnswer(answer.Body.Bytes()), want)
				}
			}
		}
	}
}

func onlyMembersOf(old, held any) {
	switch held := held.(type) {
	case map[string]any:
		members, _ := old.(map[string]any)
		maps.DeleteFunc(held, func(key string, _ any) bool { _, kept := members[key]; return !kept })
		for key, member := range held {
			onlyMembersOf(members[key], member)
		}
	case []any:
		elements, _ := old.([]any)
		for index := range min(len(elements), len(held)) {
			onlyMembersOf(elements[index], held[index])
		}
	}
}

// TestAPIV2GivesAtACutEachFactOfAnOldDocumentRead: a program that reads an old document route at a
// past time finds each member of that answer on /api/v2 at the same time, with the same value, and
// each member that the old answer names absent is named absent there too.
func TestAPIV2GivesAtACutEachFactOfAnOldDocumentRead(t *testing.T) {
	t.Parallel()
	const project = "ASDO"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	issue, inProject := "/api/v1/issues/"+world.Issue, "/api/v1/projects/"+project
	apitest.AsOfUpload(t, handler, issue, "notes.md", notesAtTheCut)
	notes := apitest.AsOfUpload(t, handler, issue, "notes.md", notesAtTheCut+"\nThe second version.\n")
	handbook := apitest.AsOfUpload(t, handler, inProject, "handbook.md", "# Handbook\n\n"+apitest.WaveAsk)
	apitest.AwaitIndexedAskBlock(t, handler, handbook.ID, "wave", "How many regions take the first wave?")
	agent := "/api/v1/agents/" + apitest.AsOfAgentSession + "/artifacts"
	sendBrief := func(content string) model.Artifact {
		t.Helper()
		sent := apitest.MultipartRequest(t, handler, agent, map[string]string{"name": "brief.txt"}, "brief.txt", "text/plain", []byte(content), "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send the agent's brief: status=%d body=%s", sent.Code, sent.Body.String())
		}
		return apitest.DecodeBody[apitest.UploadedArtifact](t, sent).Artifact
	}
	sendBrief("The brief as first sent.")
	brief := sendBrief("The brief as sent again before the cut.")
	remark := func(body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/comments", body, "alice")).ID
	}
	ask := func(question string) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/asks",
			map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}})).ID
	}
	answer := func(id string) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	}
	stands := remark(map[string]any{"body": "A remark that stands."})
	remark(map[string]any{"body": "An answer to it.", "reply_to": stands})
	withdrawn := remark(map[string]any{"body": "A remark its author withdraws later: walrus."})
	open, answered := ask("Is the handbook current?"), ask("Does the handbook name the cut?")
	remark(map[string]any{"body": "It is, on one of its parts.", "ask_id": open, "reply_to_block": "b1"})
	withdrawnReply := remark(map[string]any{"body": "A reply its author withdraws later: ocelot.", "ask_id": open})
	answer(answered)
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())

	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+stands, map[string]any{"body": "A remark corrected after the cut."}, "alice")
	for _, id := range []string{withdrawn, withdrawnReply} {
		apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	}
	remark(map[string]any{"body": "A remark made after the cut."})
	answer(open)
	ask("Is an ask made after the cut seen at it?")
	apitest.AsOfUpload(t, handler, issue, "notes.md", "# Notes\n\nThe notes after the cut.\n")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "The handbook after the cut.\n"}},
	}, "alice")
	sendBrief("The brief as sent after the cut.")
	world.Settle(t)

	words := testserver.AsOfComparison{World: &testserver.AsOfWorld{Deleted: map[string]string{withdrawn: "walrus", withdrawnReply: "ocelot"}}}
	read := func(t *testing.T, target string) (any, []string) {
		t.Helper()
		doc, absent := world.ReadAt(t, target, cut)
		for _, problem := range slices.Concat(words.DeletedBodies(doc), apitest.AbsentButGiven(doc, absent)) {
			t.Errorf("GET %s as of the cut: %s", target, problem)
		}
		return doc, absent
	}
	items := func(t *testing.T, target string) ([]any, []string) {
		t.Helper()
		doc, absent := read(t, target)
		page, _ := doc.(map[string]any)
		listed, _ := page["items"].([]any)
		if len(listed) == 0 || page["total"] != json.Number(fmt.Sprint(len(listed))) {
			t.Fatalf("GET %s as of the cut answers %s, want a whole page and the count of it", target, apitest.AbbreviateValue(doc))
		}
		return listed, absent
	}
	list := func(target string) func(t *testing.T) (any, []string) {
		return func(t *testing.T) (any, []string) { return items(t, target) }
	}
	one := func(t *testing.T, target string) (map[string]any, []string) {
		t.Helper()
		listed, absent := items(t, target)
		if len(listed) != 1 {
			t.Fatalf("GET %s as of the cut lists %d documents, want the one of that slug", target, len(listed))
		}
		return listed[0].(map[string]any), absent
	}
	withVersions := func(target string) func(t *testing.T) (any, []string) {
		return func(t *testing.T) (any, []string) {
			document, absent := one(t, target)
			versions, _ := items(t, fmt.Sprintf("/api/v2/artifacts/%s/versions", document["id"]))
			document["versions"] = versions
			return document, absent
		}
	}
	blocks := func(target string) func(t *testing.T) (any, []string) {
		return func(t *testing.T) (any, []string) {
			document, absent := one(t, target)
			return document["blocks"], absent
		}
	}
	v2 := func(path string) string { return strings.Replace(path, "/api/v1/", "/api/v2/", 1) }
	of := func(document model.Artifact) string { return "/api/v2/artifacts/" + document.ID }
	for _, old := range []struct {
		target string
		under  string
		facts  func(t *testing.T) (any, []string)
	}{
		{"/api/v1/artifacts/" + handbook.ID + "/asks", "/items", list(of(handbook) + "/asks")},
		{"/api/v1/artifacts/" + handbook.ID + "/asks?state=open", "/items", list(of(handbook) + "/asks?state=open")},
		{"/api/v1/artifacts/" + handbook.ID + "/comments", "/items", list(of(handbook) + "/comments")},
		{"/api/v1/artifacts/" + handbook.ID + "/events", "/items", list(of(handbook) + "/events")},
		{"/api/v1/artifacts/" + handbook.ID + "/events?after=2", "/items", list(of(handbook) + "/events?after=2")},
		{"/api/v1/artifacts/" + handbook.ID + "/events?before=5", "/items", list(of(handbook) + "/events?before=5&sort=-seq")},
		{"/api/v1/artifacts/" + handbook.ID + "/text?blocks=true", "", func(t *testing.T) (any, []string) { return read(t, of(handbook)+"?include=text,blocks") }},
		{"/api/v1/artifacts/" + notes.ID + "/versions/2?blocks=true", "", func(t *testing.T) (any, []string) { return read(t, of(notes)+"/versions/2?include=blocks") }},
		{agent + "/" + brief.Slug, "/items/*", withVersions(v2(agent) + "?slug=" + brief.Slug)},
		{issue + "/artifacts/" + notes.Slug, "/items/*", withVersions(v2(issue) + "/artifacts?slug=" + notes.Slug)},
		{inProject + "/artifacts/" + handbook.Slug, "/items/*", withVersions(v2(inProject) + "/artifacts?slug=" + handbook.Slug)},
		{issue + "/artifacts/" + notes.Slug + "/blocks", "/items/*/blocks", blocks(v2(issue) + "/artifacts?include=blocks&slug=" + notes.Slug)},
		{inProject + "/artifacts/" + handbook.Slug + "/blocks", "/items/*/blocks", blocks(v2(inProject) + "/artifacts?include=blocks&slug=" + handbook.Slug)},
	} {
		t.Run(old.target, func(t *testing.T) {
			then, thenAbsent := world.ReadAt(t, old.target, cut)
			if listed, isList := then.([]any); isList && len(listed) == 0 {
				t.Fatalf("GET %s as of the cut lists nothing, so this row proves nothing", old.target)
			}
			held, absent := old.facts(t)
			onlyMembersOf(then, held)
			if difference, found := apitest.FirstDifference("", then, held); found {
				t.Errorf("/api/v2 at the cut lacks a fact of GET %s: %s", old.target, difference)
			}
			for _, pointer := range thenAbsent {
				if !slices.Contains(absent, old.under+pointer) {
					t.Errorf("GET %s at the cut names %s absent, and /api/v2 names %v, want %s among them", old.target, pointer, absent, old.under+pointer)
				}
			}
		})
	}
	t.Run("the threads of the document's asks", func(t *testing.T) {
		listed, absent := items(t, of(handbook)+"/asks?include=thread")
		threads := 0
		for index, element := range listed {
			item := element.(map[string]any)
			then, thenAbsent := world.ReadAt(t, fmt.Sprintf("/api/v1/asks/%s", item["id"]), cut)
			held, _ := item["thread"].(map[string]any)
			if held == nil {
				t.Fatalf("/items/%d of the asks with their threads at the cut holds no thread: %s", index, apitest.AbbreviateValue(item))
			}
			if replies, _ := held["replies"].([]any); len(replies) > 0 {
				threads++
			}
			held = maps.Clone(held)
			held["ask"] = item
			onlyMembersOf(then, held)
			if difference, found := apitest.FirstDifference("", then, any(held)); found {
				t.Errorf("/items/%d of the asks with their threads at the cut lacks a fact of the ask's own read: %s", index, difference)
			}
			for _, pointer := range thenAbsent {
				under := "/items/*/thread" + pointer
				if of, isAsk := strings.CutPrefix(pointer, "/ask"); isAsk {
					under = "/items/*" + of
				}
				if !slices.Contains(absent, under) {
					t.Errorf("the ask's own read at the cut names %s absent, and the list with the threads names %v, want %s among them", pointer, absent, under)
				}
			}
		}
		if threads == 0 {
			t.Error("no thread at the cut holds a reply, so this test proves nothing of one")
		}
	})
}

// TestAnAPIV2ListAtACutPagesAtOneInstant: the pages of a document's list at a cut, each read after
// more of what it lists was written, make up the list as one page answers it at that cut, each with
// the same total.
func TestAnAPIV2ListAtACutPagesAtOneInstant(t *testing.T) {
	t.Parallel()
	const project = "ASDG"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	handbook := "/artifacts/" + apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID
	written := 0
	write := func() {
		t.Helper()
		written++
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1"+handbook+"/comments", map[string]any{"body": fmt.Sprintf("Remark %d.", written)}, "alice")
		apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1"+handbook+"/asks", map[string]any{"question": fmt.Sprintf("Question %d?", written)})
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1"+handbook+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": fmt.Sprintf("Paragraph %d.\n", written)}},
		}, "alice")
	}
	for range 3 {
		write()
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	type pageAt struct {
		Items  []json.RawMessage `json:"items"`
		Total  int               `json:"total"`
		Limit  int               `json:"limit"`
		Offset int               `json:"offset"`
	}
	page := func(target string) pageAt {
		t.Helper()
		answer := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		var read pageAt
		if err := json.Unmarshal(answer.Body, &read); err != nil || answer.Status != http.StatusOK {
			t.Fatalf("GET %s as of the cut answers %d %s (%v), want 200 with a page", target, answer.Status, apitest.AbbreviateAnswer(answer.Body), err)
		}
		return read
	}
	lists := []string{"/asks?", "/asks?include=thread&", "/comments?", "/events?", "/events?sort=-seq&", "/versions?", "/versions?sort=-number&"}
	whole := map[string]pageAt{}
	for _, list := range lists {
		whole[list] = page("/api/v2" + handbook + strings.TrimRight(list, "?&"))
		if held := whole[list]; len(held.Items) < 3 || held.Total != len(held.Items) {
			t.Fatalf("GET %s as of the cut holds %d of %d elements, want all of three or more", list, len(held.Items), held.Total)
		}
	}
	const limit = 2
	for offset, longest := 0, len(whole["/events?"].Items); offset <= longest; offset += limit {
		write()
		for _, list := range lists {
			held := whole[list]
			got := page(fmt.Sprintf("/api/v2%s%slimit=%d&offset=%d", handbook, list, limit, offset))
			want := held.Items[min(offset, len(held.Items)):min(offset+limit, len(held.Items))]
			if got.Total != held.Total || got.Limit != limit || got.Offset != offset || !slices.EqualFunc(got.Items, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
				t.Errorf("GET %s limit=%d&offset=%d as of the cut holds %d of %d elements at limit %d and offset %d; want the %d that stand there in the whole list of %d",
					list, limit, offset, len(got.Items), got.Total, got.Limit, got.Offset, len(want), held.Total)
			}
		}
	}
	last := len(whole["/events?"].Items)
	after := fmt.Sprintf("/api/v2%s/events?after=%d", handbook, last+1)
	if now := apitest.DocumentRead(t, handler, after); now.Status != http.StatusOK {
		t.Errorf("GET %s now answers %d %s, want 200", after, now.Status, apitest.AbbreviateAnswer(now.Body))
	}
	requireRefusedAtCut(t, "GET "+after+", past the last event at the cut,", apitest.DocumentRead(t, handler, testserver.WithAsOf(t, after, cut)),
		http.StatusBadRequest, "POSITION_INVALID")
}

func TestADocumentsCommentsAtACutGoOutUnderAnETagOfTheirOwn(t *testing.T) {
	t.Parallel()
	const project = "ASDE"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	target := "/api/v2/artifacts/" + apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n").ID + "/comments"
	withdrawn := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, target, map[string]any{"body": "A remark its author withdraws later: walrus."}, "alice")).ID
	present := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
	presentETag := apitest.ListETagOf(t, present, "the document's comments before the cut")
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	past := testserver.WithAsOf(t, target, cut)

	then := testserver.ListRead(t, handler, past, apitest.ListReadOptions{Etag: presentETag})
	pastETag := then.Header().Get("ETag")
	if then.Code != http.StatusOK || !strings.Contains(then.Body.String(), "walrus") || pastETag == "" || pastETag == presentETag {
		t.Fatalf("the comments as of the cut, holding the present's ETag %q: status=%d ETag=%q body=%s, want 200 with the comment under an ETag of its own",
			presentETag, then.Code, pastETag, apitest.AbbreviateAnswer(then.Body.Bytes()))
	}
	if again := testserver.ListRead(t, handler, past, apitest.ListReadOptions{Etag: pastETag}); again.Code != http.StatusNotModified {
		t.Errorf("the comments as of the cut, holding their own ETag: status=%d, want 304", again.Code)
	}

	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+withdrawn, nil, "alice")
	after := testserver.ListRead(t, handler, past, apitest.ListReadOptions{Etag: pastETag})
	if after.Code != http.StatusOK || strings.Contains(after.Body.String(), "walrus") {
		t.Errorf("the comments as of the cut, holding the ETag from before their withdrawal: status=%d body=%s, want 200 without the withdrawn words",
			after.Code, apitest.AbbreviateAnswer(after.Body.Bytes()))
	}
}

// TestACopiedAskAtACutNamesItsSource: the text at a cut of a document that holds an ask block, on an
// issue or on a project alone, shows its ask, open as it was then, though the ask was answered since.
// The text of a document that copies the block names the ask it copies.
func TestACopiedAskAtACutNamesItsSource(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clock.Real(), Settle: 20 * time.Millisecond})
	issue := apitest.CreateInteractionIssue(t, handler, "COPY", "The documents of an issue", "").Key
	for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/projects/COPY"} {
		source := apitest.UploadDocument(t, handler, owner, "source.md", "Context\n\n"+apitest.WaveAsk).Artifact.ID
		apitest.AwaitIndexedAskBlock(t, handler, source, "wave", "How many regions take the first wave?")
		var wave string
		if err := database.Pool.QueryRow(t.Context(), `select id::text from asks where block_artifact_id = $1`, source).Scan(&wave); err != nil {
			t.Fatalf("read the ask of the source on %s: %v", owner, err)
		}
		copied := apitest.UploadDocument(t, handler, owner, "copy.md", testserver.DocumentMarkdown(t, handler, source)).Artifact.ID
		apitest.AwaitTextShows(t, handler, copied, "its open source", apitest.Contains(`state="open" copied_from="`+wave+`"`), nil)
		testserver.SettleServed(t, served)
		cut := apitest.DatabaseCut(t, database)
		apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
		apitest.AnswerDecisionBlock(t, handler, wave, "alice", []string{"Two"}, "", nil)
		apitest.AwaitTextShows(t, handler, copied, "its answered source", apitest.Contains(`state="answered"`, `copied_from="`+wave+`"`), nil)
		for document, want := range map[string]string{source: `#wave state="open"`, copied: `#wave state="open" copied_from="` + wave + `"`} {
			then := apitest.TextRead(t, handler, testserver.WithAsOf(t, "/api/v1/artifacts/"+document+"/text", cut), true)
			asks := apitest.AskLines(apitest.DecodeBody[struct {
				Asks []model.TextAsk `json:"asks"`
			}](t, then).Asks)
			if then.Code != http.StatusOK || !strings.Contains(asks, want) {
				t.Errorf("the text on %s as of the cut: status=%d with these asks, want %s:\n%s", owner, then.Code, want, asks)
			}
		}
	}
}

// TestAMovedAskBlockStandsAtACutWhereItStoodThen: the decisions step moves an ask's block to another
// document of its issue and leaves no event. The text at a cut before the move shows the ask in the
// document that its newest event names, and in a copy of that document.
func TestAMovedAskBlockStandsAtACutWhereItStoodThen(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Clock: clock.Real(), Settle: 20 * time.Millisecond})
	issue := apitest.CreateInteractionIssue(t, handler, "MOVE", "A block that moves", "")
	owner := "/api/v1/issues/" + issue.Key
	source := apitest.UploadDocument(t, handler, owner, "source.md", "Context\n\n"+apitest.WaveAsk).Artifact.ID
	wave := apitest.IndexedDecisionBlocks(t, handler, issue.Key, source, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	copied := apitest.UploadDocument(t, handler, owner, "copy.md", testserver.DocumentMarkdown(t, handler, source)).Artifact.ID
	apitest.AwaitTextShows(t, handler, copied, "its open source", apitest.Contains(`state="open" copied_from="`+wave+`"`), nil)
	apitest.AnswerDecisionBlock(t, handler, wave, "alice", []string{"Two"}, "", nil)
	apitest.AwaitTextShows(t, handler, copied, "its answered source", apitest.Contains(`state="answered"`, `copied_from="`+wave+`"`), nil)
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	if tag, err := database.Pool.Exec(t.Context(), `update asks set block_artifact_id = $2, block_id = 'moved' where id = $1`, wave, issue.PrimaryArtifactID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the ask's block: %v, %v", tag, err)
	}
	shows := func(document, want string) {
		t.Helper()
		then := apitest.TextRead(t, handler, testserver.WithAsOf(t, "/api/v1/artifacts/"+document+"/text", cut), true)
		asks := apitest.AskLines(apitest.DecodeBody[struct {
			Asks []model.TextAsk `json:"asks"`
		}](t, then).Asks)
		if then.Code != http.StatusOK || !strings.Contains(asks, want) {
			t.Errorf("the text at the cut: status=%d with these asks, want %s:\n%s", then.Code, want, asks)
		}
	}
	shows(source, `#wave state="answered"`)
	shows(copied, `#wave state="answered"`)
	shows(copied, `copied_from="`+wave+`"`)
}

// TestADocumentsTextAtACutBuildsNoAskOfAnotherIssue: the text of a document that holds an ask block,
// and the text of a copy of that document on the same issue, read at a cut no more rows of any table
// once another project has more asks, issues and documents, some of each before the cut and some
// after it, and write no temporary file. The issue has 300 asks of its own that no document holds.
// The first count is of a database that already holds as many of each as are added. A count may rise
// by less than half a group: the planner can look a document up by its issue in place of its id,
// which reads the issue's other document too.
func TestADocumentsTextAtACutBuildsNoAskOfAnotherIssue(t *testing.T) {
	t.Parallel()
	recorder := &testserver.EventReads{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder, Clock: clock.Real(), Settle: 20 * time.Millisecond})
	issue := apitest.CreateInteractionIssue(t, handler, "TEXT", "A text with an ask", "Context\n\n"+apitest.WaveAsk)
	wave := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	copied := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "copy.md", testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)).Artifact.ID
	apitest.AwaitTextShows(t, handler, copied, "its open source", apitest.Contains(`copied_from="`+wave+`"`), nil)
	apitest.CreateInteractionIssue(t, handler, "OTHER", "Another project's first issue", "")
	testserver.SettleServed(t, served)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(askedQuestions, issue.Key, 300, apitest.DatabaseClock(t, database).Add(-time.Hour), "asks-here", false)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	want := map[string]string{
		"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text?blocks=true": `"asks":[{"block_id":"wave","state":"open"}]`,
		"/api/v1/artifacts/" + copied + "/text?blocks=true":                  `"asks":[{"block_id":"wave","state":"open","copied_from":"` + wave + `"`,
	}
	read := func(target string) apitest.RowsRead {
		t.Helper()
		took := recorder.ReadAtTheCut(t, handler, database, target, cut)
		if !strings.Contains(took.Answer, want[target]) {
			t.Fatalf("GET %s as of the cut answers other asks than %s: %s", target, want[target], took.Answer)
		}
		if took.Temporary > 0 {
			t.Errorf("GET %s as of the cut wrote %.0f blocks to temporary files, want none", target, took.Temporary)
		}
		return took
	}
	const added = 1000
	newest := 1
	apitest.RequireNoMoreWork(t, slices.Sorted(maps.Keys(want)), added/2, read, func() {
		t.Helper()
		for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
			first, last := newest+1, newest+added
			newest = last
			keys := fmt.Sprintf(`array(select 'OTHER-' || n from generate_series(%d, %d) n)`, first, last)
			apitest.RunCutBulk(t, database, fmt.Sprintf("write the issues OTHER-%d to OTHER-%d, their documents and asks", first, last), slices.Concat(
				[]apitest.CutBulkStatement{{Text: `alter table artifacts disable trigger artifacts_scope_marks`, Arguments: nil}},
				apitest.CutBulkInsert(apitest.CutBulkStatement{Text: unaskedOwners, Arguments: []any{"OTHER", first, last, from}}, keys),
				[]apitest.CutBulkStatement{
					{Text: `alter table artifacts enable always trigger artifacts_scope_marks`, Arguments: nil},
					{Text: `select issue_resolved_recompute(` + keys + `, false)`, Arguments: nil},
					{Text: askedOnEachIssue, Arguments: []any{"OTHER", from}},
				}))
		}
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

func TestARemovedDocumentIsAbsentAtACutBeforeItsRemoval(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "ASDR", "A document removed after the cut", "The spec.\n")
	scratch := apitest.EmptyDocument(t, handler, issue.Key, "Scratch")
	lists := []struct{ route, target string }{
		{"GET /api/v1/issues/{key}/artifacts", "/api/v1/issues/" + issue.Key + "/artifacts"},
		{"GET /api/v1/issues/{key}", "/api/v1/issues/" + issue.Key},
	}
	reads := []string{
		"/api/v1/artifacts/" + scratch.ID,
		"/api/v1/artifacts/" + scratch.ID + "/text",
		"/api/v1/artifacts/" + scratch.ID + "/versions/1",
		"/api/v1/issues/" + issue.Key + "/artifacts/" + scratch.Slug,
		"/api/v1/issues/" + issue.Key + "/artifacts/" + scratch.Slug + "/blocks",
		"/api/v2/artifacts/" + scratch.ID + "?include=text,blocks",
		"/api/v2/artifacts/" + scratch.ID + "/versions",
		"/api/v2/artifacts/" + scratch.ID + "/versions/1",
	}
	testserver.SettleServed(t, served)
	then := make([]apitest.AsOfAnswer, len(lists))
	for index, list := range lists {
		then[index] = apitest.DocumentRead(t, handler, list.target)
		doc, err := apitest.DecodeAsOfBody(then[index].Body)
		if err != nil || then[index].Status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", list.target, then[index].Status, then[index].Body)
		}
		if _, held := apitest.WithoutElement(doc, scratch.ID); held != 1 {
			t.Fatalf("GET %s at the cut lists the document %d times, want once: %s", list.target, held, apitest.AbbreviateAnswer(then[index].Body))
		}
	}
	for _, target := range reads {
		if answer := apitest.DocumentRead(t, handler, target); answer.Status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", target, answer.Status, answer.Body)
		}
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.RemovedDocument(t, handler, scratch.ID)
	testserver.SettleServed(t, served)

	for _, target := range reads {
		code := "ARTIFACT_NOT_FOUND"
		if target == "/api/v1/artifacts/"+scratch.ID+"/text" {
			code = "ARTIFACT_TEXT_NOT_FOUND"
		}
		requireRefusedAtCut(t, "GET "+target+" now", apitest.DocumentRead(t, handler, target), http.StatusNotFound, code)
		requireRefusedAtCut(t, "GET "+target+" as of the cut", apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut)), http.StatusNotFound, code)
	}
	for index, list := range lists {
		asOf := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, list.target, cut))
		comparison := testserver.AsOfComparison{Route: list.route, Cut: cut, World: &testserver.AsOfWorld{Removed: scratch.ID}}
		for _, problem := range comparison.Problems(then[index], asOf) {
			t.Errorf("GET %s as of the cut: %s", list.target, problem)
		}
	}
}

func TestAVersionMadeAfterTheCutIsNotFound(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "ASDN", "Versions read at a cut", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThe first version.\n")
	notes := apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThe second version.\n").Artifact
	uploadFile := func(content string) model.Artifact {
		t.Helper()
		response := apitest.MultipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": "data.txt"}, "data.txt", "text/plain", []byte(content), "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload data.txt: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.UploadedArtifact](t, response).Artifact
	}
	data := uploadFile("The data as first sent.")
	type versionRead struct {
		name    string
		route   string
		target  string
		missing bool
	}
	var reads []versionRead
	for _, version := range []string{"/api/v1", "/api/v2"} {
		route := "GET " + version + "/artifacts/{id}/versions/{number}"
		versions, files := version+"/artifacts/"+notes.ID+"/versions/", version+"/artifacts/"+data.ID+"/versions/"
		for _, read := range []versionRead{
			{name: "the document's newest version", target: versions + "2"},
			{name: "the document's newest version downloaded", target: versions + "2?download=true"},
			{name: "the file's version", target: files + "1"},
			{name: "a document version made after the cut", target: versions + "3", missing: true},
			{name: "a document version made after the cut, downloaded", target: versions + "3?download=true", missing: true},
			{name: "a file version made after the cut", target: files + "2", missing: true},
		} {
			read.name, read.route = read.name+" on "+version, route
			reads = append(reads, read)
		}
	}
	testserver.SettleServed(t, served)
	then := make([]apitest.AsOfAnswer, len(reads))
	for index, read := range reads {
		want := http.StatusOK
		if read.missing {
			want = http.StatusNotFound
		}
		if then[index] = apitest.DocumentRead(t, handler, read.target); then[index].Status != want {
			t.Fatalf("GET %s at the cut: status=%d body=%s, want %d", read.target, then[index].Status, then[index].Body, want)
		}
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.UploadDocument(t, handler, owner, "notes.md", "# Notes\n\nThe third version, made after the cut.\n")
	uploadFile("The data as sent again after the cut.")
	testserver.SettleServed(t, served)

	for index, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			now := apitest.DocumentRead(t, handler, read.target)
			if now.Status != http.StatusOK {
				t.Fatalf("GET %s now: status=%d body=%s", read.target, now.Status, now.Body)
			}
			asOf := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, read.target, cut))
			comparison := testserver.AsOfComparison{Route: read.route, Cut: cut, World: &testserver.AsOfWorld{}}
			for _, problem := range comparison.Problems(then[index], asOf) {
				t.Errorf("%s: %s", read.target, problem)
			}
			if named := then[index].Header.Get("Content-Disposition"); named != "" {
				if disposition := asOf.Header.Get("Content-Disposition"); disposition != named || disposition == now.Header.Get("Content-Disposition") {
					t.Errorf("the download as of the cut is named %q; at the cut it was named %q and now %q", disposition, named, now.Header.Get("Content-Disposition"))
				}
			}
		})
	}
}

func TestADocumentAtACutAwaitsAnApprovalRequestWrittenBeforeItsDocuments(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASDA")
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ASDA", "title": "An approval from before its documents", "spec": "# Spec\n\nApprove this.\n",
	})
	requested := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"summary": "Approve the spec."})).Ask.ID
	world.Settle(t)
	if _, err := api.ServerDepsForTest(world.Served).Store.Pool.Exec(context.Background(), `
		update events set payload = payload #- '{approval,documents}'
		where payload->>'id' = $1 and type like 'ask.%'`, requested); err != nil {
		t.Fatalf("write the request's events as an older build wrote them: %v", err)
	}
	cut := takeCut()
	for _, read := range []struct{ name, target, list, absent string }{
		{name: "the document's own read", target: "/api/v1/artifacts/" + issue.PrimaryArtifactID, absent: "/approval/documents"},
		{name: "the issue's documents", target: "/api/v1/issues/" + issue.Key + "/artifacts", absent: "/*/approval/documents"},
		{name: "the document's own /api/v2 read", target: "/api/v2/artifacts/" + issue.PrimaryArtifactID, absent: "/approval/documents"},
		{name: "the issue's /api/v2 documents", target: "/api/v2/issues/" + issue.Key + "/artifacts", list: "items", absent: "/items/*/approval/documents"},
		{name: "the issue with its documents", target: "/api/v1/issues/" + issue.Key, list: "artifacts", absent: "/artifacts/*/approval/documents"},
		{name: "the issue's approval gate", target: "/api/v1/issues/" + issue.Key, list: "approval_gate", absent: "/approval_gate/*/approval/documents"},
		{name: "the Inbox's approval gate", target: "/api/v1/inbox?project=ASDA", list: "approval_gate", absent: "/*/approval_gate/*/approval/documents"},
	} {
		t.Run(read.name, func(t *testing.T) {
			approval := func(doc any) map[string]any {
				t.Helper()
				for _, candidate := range approvalDocumentsInAnswer(t, doc, read.list) {
					if document, _ := candidate.(map[string]any); approvalDocumentID(document, read.list) == issue.PrimaryArtifactID {
						found, _ := document["approval"].(map[string]any)
						return found
					}
				}
				t.Fatalf("the answer holds no approval of the spec %s: %s", issue.PrimaryArtifactID, apitest.AbbreviateValue(doc))
				return nil
			}
			if now := approval(world.ReadNow(t, read.target)); now["state"] != "awaiting" {
				t.Fatalf("the spec's approval now is %s, want awaiting the request", apitest.AbbreviateValue(now))
			}
			doc, absent := world.ReadAt(t, read.target, cut)
			atCut := approval(doc)
			if atCut["state"] != "awaiting" || atCut["ask_id"] != requested {
				t.Errorf("the spec's approval at the cut is %s, want awaiting the request %s", apitest.AbbreviateValue(atCut), requested)
			}
			if value, given := atCut["documents"]; given {
				t.Errorf("approval/documents at the cut is %s, which no event at the cut gives: the answer leaves it out", apitest.AbbreviateValue(value))
			}
			if !slices.Contains(absent, read.absent) {
				t.Errorf("the answer at the cut names %v absent, want %s", absent, read.absent)
			}
		})
	}
}

func approvalDocumentsInAnswer(t *testing.T, answer any, list string) []any {
	t.Helper()
	if listed, ok := answer.([]any); ok {
		if list == "" {
			return listed
		}
		if len(listed) != 1 {
			t.Fatalf("Inbox answered %d rows, want one", len(listed))
		}
		answer = listed[0]
	}
	if list == "" {
		return []any{answer}
	}
	documents, _ := answer.(map[string]any)[list].([]any)
	return documents
}

func approvalDocumentID(document map[string]any, list string) any {
	if list == "approval_gate" {
		return document["artifact_id"]
	}
	return document["id"]
}

func TestAReviewHashTheBootFillPinnedIsAbsentAtEveryCut(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASDH")
	ctx := context.Background()
	pool := api.ServerDepsForTest(world.Served).Store.Pool
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ASDH", "title": "A review the boot fill pinned", "spec": "# Spec\n\nApprove this.\n",
	})
	spec, owner := issue.PrimaryArtifactID, "/api/v1/issues/"+issue.Key
	apitest.PublishGatedSteps(t, world.Handler, "ASDH", []string{model.GatedStepCriteria, model.GatedStepSpec})
	apitest.CreateIssueAsk(t, world.Handler, issue.Key, "Which version did you review?")
	apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Notes\n\nThe notes as approved.\n")
	uploaded := apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Notes\n\nThe notes as changed since.\n").Artifact
	notes := uploaded.ID
	apitest.ReviewDocument(t, world.Handler, spec, "alice", "approved", "")
	world.Settle(t)

	legacy, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the older build's review: %v", err)
	}
	defer legacy.Rollback(ctx)
	write := func(statement string, args ...any) {
		t.Helper()
		if _, err := legacy.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write the notes' review as an older build wrote it: %s: %v", statement, err)
		}
	}
	write(`alter table artifact_reviews disable trigger artifact_reviews_content_sha256_insert`)
	write(`insert into artifact_reviews (artifact_id, version, state, actor) values ($1, 1, 'approved', '{"kind":"user","id":"alice"}')`, notes)
	write(`set constraints all immediate`)
	write(`alter table artifact_reviews enable trigger artifact_reviews_content_sha256_insert`)
	if err := legacy.Commit(ctx); err != nil {
		t.Fatalf("commit the older build's review: %v", err)
	}

	specHash := apitest.ContentHash(testserver.VersionMarkdown(t, world.Handler, spec, 1))
	notesHash := apitest.ContentHash(testserver.VersionMarkdown(t, world.Handler, notes, 1))
	if notesHash == apitest.ContentHash(testserver.VersionMarkdown(t, world.Handler, notes, 2)) {
		t.Fatal("the two versions of the notes have one hash: the fixture cannot tell which version the fill pinned")
	}
	type pin struct{ hash, source string }
	pins := func(t *testing.T) map[string]pin {
		t.Helper()
		rows, err := pool.Query(ctx, `
			select artifact_id::text, coalesce(content_sha256, ''), coalesce(content_sha256_source, '')
			from artifact_reviews where artifact_id::text = any($1)`, []string{spec, notes})
		if err != nil {
			t.Fatalf("read the reviews' pins: %v", err)
		}
		defer rows.Close()
		held := map[string]pin{}
		for rows.Next() {
			var id string
			var row pin
			if err := rows.Scan(&id, &row.hash, &row.source); err != nil {
				t.Fatalf("read the reviews' pins: %v", err)
			}
			if _, twice := held[id]; twice {
				t.Fatalf("document %s holds two reviews, want one", id)
			}
			held[id] = row
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the reviews' pins: %v", err)
		}
		return held
	}
	inserted := pin{hash: specHash, source: "insert"}
	if held := pins(t); !maps.Equal(held, map[string]pin{spec: inserted, notes: {}}) {
		t.Fatalf("the reviews hold the pins %+v, want the spec's pinned by its insert and the notes' with none", held)
	}

	named := map[string]string{spec: "the spec", notes: "verification.md"}
	states := map[string]string{spec: "approved", notes: "stale"}
	latest := map[string]json.Number{spec: "1", notes: "2"}
	reads := []struct {
		name, target, list, prefix string
		holds                      []string
	}{
		{name: "the spec's own read", target: "/api/v1/artifacts/" + spec, holds: []string{spec}},
		{name: "the notes' own read", target: "/api/v1/artifacts/" + notes, holds: []string{notes}},
		{name: "the notes by their slug", target: owner + "/artifacts/" + uploaded.Slug, holds: []string{notes}},
		{name: "the issue's documents", target: owner + "/artifacts", prefix: "/*", holds: []string{spec, notes}},
		{name: "the notes' own /api/v2 read", target: "/api/v2/artifacts/" + notes, holds: []string{notes}},
		{name: "the issue's /api/v2 documents", target: "/api/v2/issues/" + issue.Key + "/artifacts", list: "items", prefix: "/items/*", holds: []string{spec, notes}},
		{name: "the project's /api/v2 documents", target: "/api/v2/projects/ASDH/artifacts", list: "items", prefix: "/items/*", holds: []string{notes}},
		{name: "the issue with its documents", target: owner, list: "artifacts", prefix: "/artifacts/*", holds: []string{spec, notes}},
		{name: "the issue's approval gate", target: owner, list: "approval_gate", prefix: "/approval_gate/*", holds: []string{spec, notes}},
		{name: "the Inbox's approval gate", target: "/api/v1/inbox?project=ASDH", list: "approval_gate", prefix: "/*/approval_gate/*", holds: []string{spec, notes}},
	}
	approvalsIn := func(t *testing.T, doc any, list string) map[string]map[string]any {
		t.Helper()
		documents := approvalDocumentsInAnswer(t, doc, list)
		approvals := map[string]map[string]any{}
		for _, candidate := range documents {
			document, _ := candidate.(map[string]any)
			if id, _ := approvalDocumentID(document, list).(string); id == spec || id == notes {
				approval, ok := document["approval"].(map[string]any)
				if !ok {
					t.Fatalf("%s in the answer holds no approval: %s", named[id], apitest.AbbreviateValue(document))
				}
				approvals[id] = approval
			}
		}
		return approvals
	}
	readAll := func(t *testing.T, cut asof.Cut, notesPin pin) {
		t.Helper()
		filled := notesPin.source == "backfill"
		want := map[string]pin{spec: inserted, notes: notesPin}
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				now := approvalsIn(t, world.ReadNow(t, read.target), read.list)
				doc, absent := world.ReadAt(t, read.target, cut)
				atCut := approvalsIn(t, doc, read.list)
				if len(now) != len(read.holds) || len(atCut) != len(read.holds) {
					t.Fatalf("the answer holds the approvals of %d documents now and %d at the cut, want %d", len(now), len(atCut), len(read.holds))
				}
				for _, id := range read.holds {
					present, then := now[id], atCut[id]
					hash, _ := present["content_sha256"].(string)
					source, _ := present["content_sha256_source"].(string)
					if got := (pin{hash: hash, source: source}); got != want[id] {
						t.Errorf("the approval of %s now gives the pin %+v, want %+v", named[id], got, want[id])
					}
					if present["state"] != states[id] || present["version"] != json.Number("1") || present["latest_version"] != latest[id] {
						t.Errorf("the approval of %s now is %s, want %s at version 1 of %s", named[id], apitest.AbbreviateValue(present), states[id], latest[id])
					}
					expected := maps.Clone(present)
					if id == notes && filled {
						for _, member := range []string{"content_sha256", "content_sha256_source"} {
							if value, given := then[member]; given {
								t.Errorf("approval/%s of %s at the cut is %s, which no record at the cut gives: the answer leaves it out", member, named[id], apitest.AbbreviateValue(value))
							}
							delete(expected, member)
						}
					}
					if !reflect.DeepEqual(then, expected) {
						t.Errorf("the approval of %s at the cut is %s, want %s", named[id], apitest.AbbreviateValue(then), apitest.AbbreviateValue(expected))
					}
				}
				leftOut := filled && slices.Contains(read.holds, notes)
				for _, member := range []string{"/approval/content_sha256", "/approval/content_sha256_source"} {
					if pointer := read.prefix + member; slices.Contains(absent, pointer) != leftOut {
						t.Errorf("the answer at the cut names %v absent; naming %s is %t, want %t", absent, pointer, !leftOut, leftOut)
					}
				}
			})
		}
	}

	beforeFill := takeCut()
	t.Run("before the fill", func(t *testing.T) { readAll(t, beforeFill, pin{}) })

	world.Settle(t)
	newest := apitest.LastEventID(t, api.ServerDepsForTest(world.Served).Store)
	if filled, err := docs.FillReviewContentHashes(ctx, pool); err != nil || filled != (docs.ReviewHashFill{Filled: 1, Unhashable: 0}) {
		t.Fatalf("the fill = %+v, %v; want the notes' review alone filled and none left unhashable", filled, err)
	}
	if after := apitest.LastEventID(t, api.ServerDepsForTest(world.Served).Store); after != newest {
		t.Fatalf("the newest event was %d before the fill and is %d after it, want the fill to append none", newest, after)
	}
	backfilled := pin{hash: notesHash, source: "backfill"}
	if held := pins(t); !maps.Equal(held, map[string]pin{spec: inserted, notes: backfilled}) {
		t.Fatalf("after the fill the reviews hold the pins %+v, want the spec's as its insert pinned it and the notes' version 1 filled as backfill", held)
	}

	t.Run("after the fill, at the cut before it", func(t *testing.T) { readAll(t, beforeFill, backfilled) })
	afterFill := takeCut()
	t.Run("at a cut after the fill", func(t *testing.T) { readAll(t, afterFill, backfilled) })
}
