//go:build testhooks

package documents_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	blockEditsBefore = "Harbour access.\n\nNorth gate opens at eight.\n\nSee the old ferry map.\n\nKeep the tide notice here.\n"
	blockEditsAfter  = "Harbour access.\n\nNorth gate opens at nine.\n\nKeep the tide notice here.\n"
	blockEditsLater  = "Harbour access.\n\nNorth gate opens at nine.\n\nKeep the tide notice at the end.\n"
)

type blockEditsDocument struct {
	w        testserver.CommandWitness
	issue    string
	artifact string
	blocks   []apitest.DocumentPreconditionBlock
}

func newBlockEditsDocument(t *testing.T) blockEditsDocument {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", blockEditsBefore)
	d := blockEditsDocument{w: w, issue: issue.Key, artifact: issue.PrimaryArtifactID}
	d.blocks = apitest.ReadDocumentPreconditionBlocks(t, w.Alice, d.artifact)
	if len(d.blocks) != 4 {
		t.Fatalf("the seed has %d blocks, want 4: %+v", len(d.blocks), d.blocks)
	}
	d.require(t, "seed", blockEditsBefore, 1)
	return d
}

func (d blockEditsDocument) Path() string { return "/api/v2/artifacts/" + d.artifact + "/block-edits" }

func (d blockEditsDocument) Read(t *testing.T) (string, int) {
	t.Helper()
	res := apitest.DispatchRequest(t, d.w.Alice, http.MethodGet, "/api/v2/artifacts/"+d.artifact+"?include=text", nil, "")
	apitest.RequireCommandStatus(t, "read the document", res, http.StatusOK)
	got := apitest.DecodeBody[documentkit.ArtifactV2ForTest](t, res)
	if got.Markdown == nil {
		t.Fatalf("the read held no text: %s", res.Body)
	}
	return *got.Markdown, got.VersionCount
}

func (d blockEditsDocument) require(t *testing.T, stage, markdown string, versions int) {
	t.Helper()
	if got, count := d.Read(t); got != markdown || count != versions {
		t.Fatalf("%s: the document holds %q in %d versions, want %q in %d", stage, got, count, markdown, versions)
	}
}

func (d blockEditsDocument) Edit(t *testing.T, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, d.w.Alice, http.MethodPost, d.Path(), body, "")
}

func (d blockEditsDocument) writeLater(t *testing.T, version int) {
	t.Helper()
	blocks := apitest.ReadDocumentPreconditionBlocks(t, d.w.Alice, d.artifact)
	res := d.Edit(t, map[string]any{"version": version, "edits": []map[string]string{{"block": blocks[2].ID, "markdown": "Keep the tide notice at the end."}}})
	apitest.RequireCommandStatus(t, "a later block edit", res, http.StatusOK)
}

func requireRefusalCode(t *testing.T, name string, res *httptest.ResponseRecorder, status int, code, words string) {
	t.Helper()
	var told struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &told); err != nil || res.Code != status || told.Code != code || !strings.Contains(told.Error, words) {
		t.Fatalf("%s answered %d %s, want %d %s saying %q", name, res.Code, res.Body, status, code, words)
	}
}

func TestBlockEditsWriteTheBlocksAndAnswerTheBodyThatPutsThemBack(t *testing.T) {
	t.Parallel()
	d := newBlockEditsDocument(t)
	res := d.Edit(t, map[string]any{"version": 1, "edits": []map[string]string{
		{"block": d.blocks[2].ID, "markdown": ""},
		{"block": d.blocks[1].ID, "markdown": "North gate opens at nine."},
	}})
	apitest.RequireCommandStatus(t, "the block edit", res, http.StatusOK)
	answer := apitest.DecodeBody[apiMoveDocuments.BlockEditsResponseForTest](t, res)
	want := []apiMoveDocuments.EditedBlockForTest{
		{Block: d.blocks[1].ID, Before: "North gate opens at eight.", After: "North gate opens at nine."},
		{Block: d.blocks[2].ID, Before: "See the old ferry map."},
	}
	if answer.Version.Number != 2 || len(answer.Edits) != len(want) || answer.Edits[0] != want[0] || answer.Edits[1] != want[1] {
		t.Fatalf("the block edit answered version %d and edits %+v, want version 2 and %+v", answer.Version.Number, answer.Edits, want)
	}
	if answer.Undo.Version != 2 || len(answer.Undo.Edits) != 1 ||
		answer.Undo.Edits[0].Markdown != "North gate opens at eight.\n\nSee the old ferry map." {
		t.Fatalf("the block edit answered the undo %+v, want version 2 and one edit that gives both blocks back", answer.Undo)
	}
	d.require(t, "after the block edit", blockEditsAfter, 2)
	apitest.RequireCommandStatus(t, "the answer's undo", d.Edit(t, answer.Undo), http.StatusOK)
	d.require(t, "after the undo", blockEditsBefore, 3)
	requireRefusalCode(t, "the undo sent again", d.Edit(t, answer.Undo), http.StatusConflict, "PRECONDITION_FAILED", "stands at version 3")
	d.require(t, "after the refused undo", blockEditsBefore, 3)
}

// TestAWriteKeepsTheIDsOfHeadingsThatTheEditorNamed writes over a document whose headings the
// browser's editor named, as it does once a page shows the document: it sets each heading's own id
// to the heading's words. Markdown cannot hold that name, so a write of the text must not take it
// for a change of the heading.
func TestAWriteKeepsTheIDsOfHeadingsThatTheEditorNamed(t *testing.T) {
	t.Parallel()
	const (
		name   = "tide-tables.md"
		before = "# Tide tables\n\nThe tables list high water for each day.\n\n## Copies\n\nAsk the harbour office for paper copies.\n"
		both   = "The tables list high and low water for each day."
	)
	for writer, test := range map[string]struct {
		write func(t *testing.T, handler http.Handler, issue, artifact string, blocks []apitest.DocumentPreconditionBlock)
		kept  []int
	}{
		"a block edit": {func(t *testing.T, handler http.Handler, _, artifact string, blocks []apitest.DocumentPreconditionBlock) {
			res := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact+"/block-edits",
				map[string]any{"version": 1, "edits": []map[string]string{{"block": blocks[1].ID, "markdown": both}}}, "alice")
			apitest.RequireCommandStatus(t, "the block edit", res, http.StatusOK)
		}, []int{0, 1, 2, 3}},
		"an upload of the whole text": {func(t *testing.T, handler http.Handler, issue, _ string, _ []apitest.DocumentPreconditionBlock) {
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, name, strings.Replace(before, "The tables list high water for each day.", both, 1))
		}, []int{0, 2, 3}},
	} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			documentService, handler, _ := testserver.BrowserDocumentService(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Tide tables", "Tide tables.\n")
			artifact := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, name, before).Artifact.ID
			peer := apitest.ConnectBrowserPeer(t, documentService, artifact)
			testcleanup.Add(t, peer.Close)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				for _, block := range tree.Children {
					if attrs, heading := block.Attrs.Core.(pmdoc.HeadingAttrs); heading {
						var words strings.Builder
						for _, child := range block.Children {
							words.WriteString(child.Text)
						}
						attrs.ID = pmdoc.Some(strings.ReplaceAll(strings.ToLower(words.String()), " ", "-"))
						block.Attrs.Core = attrs
					}
				}
				return nil
			})
			peer.Barrier(t)
			blocks := apitest.ReadDocumentPreconditionBlocks(t, handler, artifact)
			if len(blocks) != 4 {
				t.Fatalf("the document has %d blocks, want 4: %+v", len(blocks), blocks)
			}
			test.write(t, handler, issue.Key, artifact, blocks)
			after := apitest.ReadDocumentPreconditionBlocks(t, handler, artifact)
			if len(after) != len(blocks) {
				t.Fatalf("%s left %d blocks, want %d: %+v", writer, len(after), len(blocks), after)
			}
			for _, index := range test.kept {
				if after[index].ID != blocks[index].ID {
					t.Errorf("%s gave block %d the id %s, want it to keep %s", writer, index, after[index].ID, blocks[index].ID)
				}
			}
		})
	}
}

type settlementGate struct {
	docs.API
	held    chan struct{}
	release chan struct{}
	taken   atomic.Bool
}

func (g *settlementGate) ScheduleSettlement(artifactID string) {
	if g.taken.CompareAndSwap(false, true) {
		close(g.held)
		<-g.release
	}
	g.API.ScheduleSettlement(artifactID)
}

// TestABlockEditPublishesItsVersionBeforeTheNextWriteOfItsDocument holds a block edit after its commit,
// where the route asks for the document's settlement, and lets the next block edit of the document
// go through meanwhile. Each version's event goes out in the order of the versions.
func TestABlockEditPublishesItsVersionBeforeTheNextWriteOfItsDocument(t *testing.T) {
	t.Parallel()
	d := newBlockEditsDocument(t)
	deps := api.ServerDepsForTest(d.w.Server)
	events, unsubscribe := deps.Events.Subscribe()
	testcleanup.Add(t, unsubscribe)
	gate := &settlementGate{API: deps.Docs, held: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.release) })
	testcleanup.Add(t, release)
	deps.Docs = gate

	first := apitest.StartJSONRequest(t, testwait.Context(t), d.w.Alice, http.MethodPost, d.Path(), map[string]any{
		"version": 1, "edits": []map[string]any{{"block": d.blocks[1].ID, "markdown": "North gate opens at nine."}},
	})
	testwait.Receive(t, "the first block edit to commit and ask for the settlement", gate.held)
	d.writeLater(t, 2)
	release()
	apitest.RequireCommandStatus(t, "the first block edit", testwait.Receive(t, "the first block edit to answer", first), http.StatusOK)

	var published []int
	for len(published) < 2 {
		event := testwait.Receive(t, "the events of both versions", events)
		if event.Type != "artifact.version" {
			continue
		}
		added, err := model.ArtifactVersion.Payload(event)
		if err != nil {
			t.Fatalf("read the artifact.version event: %v", err)
		}
		if added.ArtifactID == d.artifact {
			published = append(published, added.Version.Number)
		}
	}
	if published[0] != 2 || published[1] != 3 {
		t.Fatalf("the events of the versions went out in the order %v, want [2 3]: the first edit published its version after the next edit of the document", published)
	}
}

func TestBlockEditsRefuseWhatTheyCannotWrite(t *testing.T) {
	t.Parallel()
	d := newBlockEditsDocument(t)
	ask := ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich gate opens first?\n\n- North: at eight\n- South: at nine\n:::"
	for _, tc := range []struct {
		name, code, words string
		status            int
		body              map[string]any
	}{
		{"a version the document moved past", "PRECONDITION_FAILED", "stands at version 1, and the edit was read at version 4", http.StatusConflict,
			map[string]any{"version": 4, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": "North gate opens at nine."}}}},
		{"a block the document does not hold", "TARGET_NOT_FOUND", `block "missing-block" is not in the document`, http.StatusNotFound,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": "missing-block", "markdown": "Words."}}}},
		{"an edit that takes every block out", "INVALID_INPUT", "would have no text, because the edit takes all its text out", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{
				{"block": d.blocks[0].ID, "markdown": ""}, {"block": d.blocks[1].ID, "markdown": ""},
				{"block": d.blocks[2].ID, "markdown": ""}, {"block": d.blocks[3].ID, "markdown": ""},
			}}},
		{"an ask block in the markdown", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": ask}}}},
		{"an ask block after four spaces", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": "    " + ask}}}},
		{"an ask block after a tab", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": "\t" + ask}}}},
		{"an ask block over two adjacent edits", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{
				{"block": d.blocks[1].ID, "markdown": strings.TrimSuffix(ask, "\n:::")}, {"block": d.blocks[2].ID, "markdown": ":::"},
			}}},
		{"an ask block in a list item", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": "- Gates.\n\n  " + strings.ReplaceAll(ask, "\n", "\n  ")}}}},
		{"an ask block in a quote", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": "> " + strings.ReplaceAll(ask, "\n", "\n> ")}}}},
		{"an ask block with four colons", "INVALID_INPUT", "an ask block there opens an ask to people", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": strings.ReplaceAll(ask, ":::", "::::")}}}},
		{"an edit that changes nothing", "INVALID_INPUT", "the edits change no block", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{{"block": d.blocks[1].ID, "markdown": "North gate opens at eight."}}}},
		{"a block named twice", "INVALID_INPUT", "is named twice: give each block one edit", http.StatusBadRequest,
			map[string]any{"version": 1, "edits": []map[string]string{
				{"block": d.blocks[1].ID, "markdown": "North gate opens at nine."}, {"block": d.blocks[1].ID, "markdown": "North gate opens at ten."},
			}}},
	} {
		t.Run(tc.name, func(t *testing.T) { requireRefusalCode(t, tc.name, d.Edit(t, tc.body), tc.status, tc.code, tc.words) })
	}
	d.require(t, "after every refusal", blockEditsBefore, 1)
}

const gateAsk = ":::ask{#gate urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich gate opens first?\n:::"

func newAskBesideDocument(t *testing.T) blockEditsDocument {
	t.Helper()
	w := testserver.NewCommandWitness(t)
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour gates",
		"Harbour access.\n\n"+gateAsk+"\n\nNorth gate opens at eight.\n\nKeep the tide notice here.\n")
	d := blockEditsDocument{w: w, issue: issue.Key, artifact: issue.PrimaryArtifactID}
	d.blocks = d.topLevelBlocks(t)
	if len(d.blocks) != 4 || d.blocks[1].ID != "gate" {
		t.Fatalf("the seed has the top-level blocks %+v, want four with the ask block gate second", d.blocks)
	}
	return d
}

func (d blockEditsDocument) topLevelBlocks(t *testing.T) []apitest.DocumentPreconditionBlock {
	t.Helper()
	res := apitest.DispatchRequest(t, d.w.Alice, http.MethodGet, "/api/v1/artifacts/"+d.artifact+"/blocks", nil, "alice")
	apitest.RequireCommandStatus(t, "read the blocks", res, http.StatusOK)
	var tops []apitest.DocumentPreconditionBlock
	end := -1
	for _, block := range apitest.DecodeBody[[]model.ArtifactBlock](t, res) {
		if block.From >= end {
			tops, end = append(tops, apitest.DocumentPreconditionBlock{ID: block.ID, Token: block.Token}), block.To
		}
	}
	return tops
}

func TestABlockEditBesideAnAskBlockOpensNoAskAndChangesNoneThatStands(t *testing.T) {
	t.Parallel()
	d := newAskBesideDocument(t)
	seeded, version := d.Read(t)
	for _, tc := range []struct {
		name  string
		edits []map[string]string
	}{
		{"an opening line whose closing line stands in the ask block after it",
			[]map[string]string{{"block": d.blocks[0].ID, "markdown": ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich ferry leaves first?"}}},
		{"new words in the ask block that stands", []map[string]string{{"block": d.blocks[1].ID, "markdown": strings.Replace(gateAsk, "opens", "closes", 1)}}},
		{"the ask block taken out", []map[string]string{{"block": d.blocks[1].ID, "markdown": ""}}},
		{"the blocks taken out after which only the ask block stands",
			[]map[string]string{{"block": d.blocks[2].ID, "markdown": ""}, {"block": d.blocks[3].ID, "markdown": ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := d.Edit(t, map[string]any{"version": version, "edits": tc.edits})
			requireRefusalCode(t, tc.name, res, http.StatusBadRequest, "INVALID_INPUT", "ask block")
		})
	}
	d.require(t, "after every refusal", seeded, version)
}

func TestTheUndoOfABlockTakenOutAfterAnAskBlockPutsItBack(t *testing.T) {
	t.Parallel()
	d := newAskBesideDocument(t)
	seeded, version := d.Read(t)
	res := d.Edit(t, map[string]any{"version": version, "edits": []map[string]string{{"block": d.blocks[2].ID, "markdown": ""}}})
	apitest.RequireCommandStatus(t, "take out the block after the ask block", res, http.StatusOK)
	edited := apitest.DecodeBody[apiMoveDocuments.BlockEditsResponseForTest](t, res)
	undone := d.Edit(t, edited.Undo)
	apitest.RequireCommandStatus(t, "send the Undo the edit answered", undone, http.StatusOK)
	if got, _ := d.Read(t); got != seeded {
		t.Fatalf("after the Undo the document holds %q, want %q as before the edit", got, seeded)
	}
	if blocks := d.topLevelBlocks(t); len(blocks) != 4 || blocks[1].ID != d.blocks[1].ID {
		t.Fatalf("after the Undo the document has the blocks %+v, want four with the ask block %s as it was", blocks, d.blocks[1].ID)
	}
}

// TestABlockEditRefusesAFileAndAnEditMadeBeforeADeleteAndARestore sends a block edit to an artifact
// that stores a file, refused 400 NOT_DOCUMENT, and edits of a document that a delete and a restore
// (the safe delete's hook) raised to one delete, each storing nothing: one made at 0 is refused 409
// PRECONDITION_FAILED with the words that say the document was deleted since the read, and 409
// EARLIER_PAGE_REFUSED from an earlier page; one naming a count above the document's, which no read
// printed, is refused 400 INVALID_INPUT naming both counts. The same edit made at 1 is stored.
func TestABlockEditRefusesAFileAndAnEditMadeBeforeADeleteAndARestore(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newBrokenTestHookServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Block edits of a file and of a restored document", "Context\n")
	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "log.txt"},
		"log.txt", "text/plain", []byte("A log line.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload a file: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	file := apitest.DecodeBody[apiMoveDocuments.ArtifactUploadResponseForTest](t, uploaded).Artifact.ID
	edit := func(artifact, block string, deletes int64, build string) *httptest.ResponseRecorder {
		return pageRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact+"/block-edits", map[string]any{
			"version": 1, "delete_count": deletes, "edits": []map[string]string{{"block": block, "markdown": "Context, edited."}},
		}, build, false)
	}
	requireRefusalCode(t, "a block edit of a file", edit(file, "b1", 0, ""), http.StatusBadRequest, "NOT_DOCUMENT", "artifact is not a document")

	spec := issue.PrimaryArtifactID
	block := apitest.ReadDocumentPreconditionBlocks(t, handler, spec)[0].ID
	markDeletedAndRestored(t, handler, database, spec, 1)
	before := apitest.ReadPageWriteState(t, database, spec)
	for _, refused := range []struct {
		name, build, code, words string
		deletes                  int64
		status                   int
	}{
		{"a block edit made before the delete and the restore", "", "PRECONDITION_FAILED", docs.DocumentDeletedSinceReadMessage, 0, http.StatusConflict},
		{"an earlier page's block edit made before the delete and the restore", apitest.EarlierPageBuild, "EARLIER_PAGE_REFUSED", docs.EarlierPageRefusedMessage, 0, http.StatusConflict},
		{"a block edit naming a count of deletes no read printed", "", "INVALID_INPUT", "names delete_count 5, but the document's count of deletes is 1", 5, http.StatusBadRequest},
	} {
		requireRefusalCode(t, refused.name, edit(spec, block, refused.deletes, refused.build), refused.status, refused.code, refused.words)
		if after := apitest.ReadPageWriteState(t, database, spec); after != before {
			t.Fatalf("%s left the document's history at %+v, want %+v as it stood", refused.name, after, before)
		}
	}
	apitest.RequireCommandStatus(t, "a block edit made at the count the restore left", edit(spec, block, 1, ""), http.StatusOK)
}

func startBlockEditsCall(t *testing.T) (blockEditsDocument, testserver.CommandCallRun) {
	t.Helper()
	d := newBlockEditsDocument(t)
	change := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: apitest.CommandJSON(t, map[string]any{
		"method": http.MethodPost, "path": d.Path(), "body": map[string]any{"version": 1, "edits": []map[string]string{
			{"block": d.blocks[1].ID, "markdown": "North gate opens at nine."}, {"block": d.blocks[2].ID, "markdown": ""},
		}},
	})}
	path, client := d.w.Propose(t, "Change the gate time and take the map out", change)
	plan := d.w.ReadPlan(t, path)
	if row := plan.Rows[0]; row.Class != "call" || !row.Undoable {
		t.Fatalf("the block edit row shows class %q and undoable %t, want an undoable call", row.Class, row.Undoable)
	}
	apitest.RequireCommandStatus(t, "approve the block edit row", d.w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	id := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
	run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
	c := testserver.CommandCallRun{W: d.w, Issue: d.issue, Id: id, Path: path, Client: client, Run: run, Step: step}
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusOK {
		t.Fatalf("the approved block edit answered %d %s", answer.Status, answer.Body)
	}
	d.require(t, "after the approved block edit", blockEditsAfter, 2)
	landings, err := goingplan.Landings(t.Context(), d.w.Db.Pool, c.Id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Undo == nil ||
		landings[0].Effect.Undo.Path != d.Path() || landings[0].Effect.Undo.Body["version"] != float64(2) {
		t.Fatalf("the block edit kept %+v (%v), want one landing whose Undo sends the answer's undo back to the route", landings, err)
	}
	if err := c.Client.End(t.Context(), agentwire.EndRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	return d, c
}

func TestABlockEditCallRowIsUndoneByTheBodyItsAnswerHeld(t *testing.T) {
	t.Parallel()
	d, c := startBlockEditsCall(t)
	res := apitest.ReverseCommand(c.W.Alice, c.Path)
	apitest.RequireCommandStatus(t, "Undo the run", res, http.StatusOK)
	outcome := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 {
		t.Fatalf("the Undo answered %s, want the row's one line", res.Body)
	}
	for _, field := range outcome.Lines[0].Fields {
		if !field.OK {
			t.Fatalf("the Undo answered %s, want the row reversed", res.Body)
		}
	}
	d.require(t, "after the Undo", blockEditsBefore, 3)
}

func TestABlockEditCallRowIsKeptWhenTheDocumentChangedAfterIt(t *testing.T) {
	t.Parallel()
	d, c := startBlockEditsCall(t)
	d.writeLater(t, 2)
	d.require(t, "after the later edit", blockEditsLater, 3)
	res := apitest.ReverseCommand(c.W.Alice, c.Path)
	apitest.RequireCommandStatus(t, "Undo the run", res, http.StatusOK)
	outcome := apitest.DecodeBody[goingplan.Undo](t, res)
	if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 {
		t.Fatalf("the Undo answered %s, want the row's one line", res.Body)
	}
	for _, field := range outcome.Lines[0].Fields {
		if field.OK || !strings.Contains(field.Message, "stands at version 3") {
			t.Fatalf("the Undo answered %s, want the row kept because the document moved", res.Body)
		}
	}
	d.require(t, "after the kept Undo", blockEditsLater, 3)
}

func TestABlockEditUndoThatItsClosedIssueRefusedRunsOnceTheIssueOpensAgain(t *testing.T) {
	t.Parallel()
	d, c := startBlockEditsCall(t)
	status := func(doing, status string) {
		t.Helper()
		apitest.RequireCommandStatus(t, doing, apitest.DispatchRequest(t, d.w.Alice, http.MethodPatch, "/api/v2/issues/"+d.issue,
			map[string]any{"status": status}, ""), http.StatusOK)
	}
	undo := func(doing string) goingplan.Undo {
		t.Helper()
		res := apitest.ReverseCommand(c.W.Alice, c.Path)
		apitest.RequireCommandStatus(t, doing, res, http.StatusOK)
		outcome := apitest.DecodeBody[goingplan.Undo](t, res)
		if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 {
			t.Fatalf("%s answered %s, want the row's one line", doing, res.Body)
		}
		return outcome
	}
	status("close the issue", "done")
	for _, field := range undo("the Undo while the issue is closed").Lines[0].Fields {
		if field.OK || !strings.HasPrefix(field.Message, "kept; Dispatch refused to reverse it: ") {
			t.Fatalf("the Undo while the issue is closed answered %+v, want the route's refusal", field)
		}
	}
	d.require(t, "after the refused Undo", blockEditsAfter, 2)
	var kept int
	if err := d.w.Db.Pool.QueryRow(t.Context(), `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`,
		c.Id).Scan(&kept); err != nil || kept != 0 {
		t.Fatalf("the refusal of a closed issue is kept as the row's reversal %d times (%v), want never: the issue can be opened again", kept, err)
	}
	status("open the issue again", "todo")
	for _, field := range undo("the Undo once the issue is open").Lines[0].Fields {
		if !field.OK {
			t.Fatalf("the Undo once the issue is open again answered %+v, want the row reversed", field)
		}
	}
	d.require(t, "after the Undo once the issue opened again", blockEditsBefore, 3)
}
