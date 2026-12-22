package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listedInclude is an include= value a list of documents reads its rows' text with, and whether it
// names their blocks too.
type listedInclude struct {
	include string
	blocks  bool
}

// A list of documents with include=text reads its page's documents at once (documentTexts): the
// stamps of the documents no room holds in one batch, then each document's block references, its
// blocks' embedding states and its version in a second. Each row it answers is, byte for byte, the
// row GET /api/v2/artifacts/{id} answers for the same document with the same include= and
// Dispatch-Asks header, which reads its one document a statement at a time through documentText;
// and the row's text, its token, version, unsettled, asks and blocks are what
// GET /api/v1/artifacts/{id}/text answers, which reads through documentText too.
//
// The documents hold what each batched statement reads: blocks, a comment anchored to a paragraph
// and an ask anchored to a table's cell, an ask block, windows whose vectors are embedded, windows
// waiting for theirs and a document no window covers, and text that a version stores beside text
// that no version stores (unsettled). The project's list and the issue's are each read with and
// without the blocks, as a reader of asks and as a reader of a release before, on the server that
// wrote the documents, where some are in rooms, and on two servers holding no room, where every
// document's read is cold and its stamp is read in the batch: one reads each list first, so the
// list's cold reads fold the documents, and the other each document first, so they find the read
// cache's entries.
func TestAListOfDocumentsAnswersEachRowAsItsOwnReadDoes(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	// No settlement runs during the test, so no version is written and no ask is opened between a
	// list's read and the reads it is held to.
	writer, database, deps := newTestServer(t, testServerOptions{embedder: embedder, settle: time.Hour})
	issue := createInteractionIssue(t, writer, "LIST", "Listed documents", "# Spec\n\nThe documents a list reads.\n")
	plan := createIssueDocument(t, writer, issue.Key, "plan.md",
		"# Plan\n\nFirst step.\n\n| # | Step | Due |\n| --- | --- | --- |\n| 1 | Draft | Today |\n| 2 | Review | Friday |\n\n"+readAsk)
	drift := createIssueDocument(t, writer, issue.Key, "drift.md", "# Drift\n\nThe text its history holds.\n")
	notes := createProjectDocument(t, writer, "LIST", "notes.md", "# Notes\n\nOne note.\n\nAnother note.\n")
	for path, body := range map[string]map[string]any{
		"/api/v1/issues/" + issue.Key + "/comments": {
			"body": "Which step comes first?", "anchor": map[string]string{"artifact": plan.Slug, "quote": "First step."},
		},
		"/api/v1/issues/" + issue.Key + "/asks": {
			"question": "Which day is meant?", "anchor": map[string]string{"artifact": plan.Slug, "quote": "Today"},
		},
	} {
		if created := dispatchRequest(t, writer, http.MethodPost, path, body, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, created.Code, created.Body.String())
		}
	}
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)
	later := createProjectDocument(t, writer, "LIST", "later.md", "# Later\n\nWritten once the vectors were.\n")
	windowOwedOwners(t, deps)
	last := createProjectDocument(t, writer, "LIST", "last.md", "# Last\n\nNo window covers it yet.\n")
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`,
		drift.ID, "# Drift\n\nWhat an older build stored.\n"); err != nil {
		t.Fatalf("store other text as the drifting document's version: %v", err)
	}
	documents := []string{issue.PrimaryArtifactID, plan.ID, drift.ID, notes.ID, later.ID, last.ID}

	for _, server := range []struct {
		name      string
		handler   http.Handler
		eachFirst bool
	}{
		{name: "the server that wrote the documents", handler: writer},
		{name: "a server holding no room, reading each list first", handler: readingServer(t, database, docs.NewPgVersioned(database), nil)},
		{name: "a server holding no room, reading each document first", handler: readingServer(t, database, docs.NewPgVersioned(database), nil), eachFirst: true},
	} {
		t.Run(server.name, func(t *testing.T) {
			if server.eachFirst {
				for _, id := range documents {
					if alone := textRead(t, server.handler, "/api/v2/artifacts/"+id+"?include=text,blocks", false); alone.Code != http.StatusOK {
						t.Fatalf("read document %s alone: status=%d body=%s", id, alone.Code, alone.Body.String())
					}
				}
			}
			for _, list := range []string{"/api/v2/projects/LIST/artifacts", "/api/v2/issues/" + issue.Key + "/artifacts"} {
				for _, include := range []listedInclude{{include: "text,blocks", blocks: true}, {include: "text"}} {
					for _, readsAsks := range []bool{false, true} {
						rows := listedAsAlone(t, server.handler, list, include, readsAsks)
						if include.blocks && !readsAsks && list == "/api/v2/projects/LIST/artifacts" {
							requireWhatTheRowsRead(t, rows)
						}
					}
				}
			}
		})
	}
}

// listedAsAlone reads list with include and in the form readsAsks names (textRead), holds each row
// it answers to the row GET /api/v2/artifacts/{id} answers for the same document in the same form,
// byte for byte, and the row's text to GET /api/v1/artifacts/{id}/text's answer, member by member,
// and answers the rows.
func listedAsAlone(t *testing.T, handler http.Handler, list string, include listedInclude, readsAsks bool) []map[string]json.RawMessage {
	t.Helper()
	target := list + "?include=" + include.include + "&limit=20"
	listed := textRead(t, handler, target, readsAsks)
	if listed.Code != http.StatusOK {
		t.Fatalf("GET %s (Dispatch-Asks %t): status=%d body=%s", target, readsAsks, listed.Code, listed.Body.String())
	}
	items := decodeBody[page[json.RawMessage]](t, listed).Items
	if len(items) < 2 {
		t.Fatalf("GET %s lists %d documents, want at least two, whose texts it reads at once", target, len(items))
	}
	rows := make([]map[string]json.RawMessage, 0, len(items))
	for _, item := range items {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(item, &row); err != nil {
			t.Fatalf("GET %s: decode a row: %v", target, err)
		}
		var id string
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatalf("GET %s: decode a row's id: %v", target, err)
		}
		aloneTarget := "/api/v2/artifacts/" + id + "?include=" + include.include
		alone := textRead(t, handler, aloneTarget, readsAsks)
		if alone.Code != http.StatusOK {
			t.Fatalf("GET %s (Dispatch-Asks %t): status=%d body=%s", aloneTarget, readsAsks, alone.Code, alone.Body.String())
		}
		if answered := bytes.TrimSpace(alone.Body.Bytes()); !bytes.Equal(item, answered) {
			t.Errorf("GET %s (Dispatch-Asks %t) answers document %s as\n%s\nwhere GET %s answers\n%s", target, readsAsks, id, item, aloneTarget, answered)
		}
		textTarget := "/api/v1/artifacts/" + id + "/text"
		if include.blocks {
			textTarget += "?blocks=true"
		}
		textResponse := textRead(t, handler, textTarget, readsAsks)
		if textResponse.Code != http.StatusOK {
			t.Fatalf("GET %s (Dispatch-Asks %t): status=%d body=%s", textTarget, readsAsks, textResponse.Code, textResponse.Body.String())
		}
		text := decodeBody[map[string]json.RawMessage](t, textResponse)
		for _, member := range []string{"asks", "markdown", "token", "unsettled", "version", "blocks"} {
			listedMember, inRow := row[member]
			textMember, inText := text[member]
			if inRow != inText || !bytes.Equal(listedMember, textMember) {
				t.Errorf("GET %s (Dispatch-Asks %t) answers document %s's %s as %s (present %t), where GET %s answers %s (present %t)",
					target, readsAsks, id, member, listedMember, inRow, textTarget, textMember, inText)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// requireWhatTheRowsRead fails unless rows, a list's rows with their text and blocks, hold what
// each statement a page's documents are read with reads, so no comparison of them passes on rows
// that leave one out: a text no version stores (unsettled) and one a version stores, a block that
// counts an anchored comment and one that counts an anchored ask, an ask block's entry, and blocks
// whose windows are embedded, pending and absent.
func requireWhatTheRowsRead(t *testing.T, rows []map[string]json.RawMessage) {
	t.Helper()
	unsettled := map[bool]bool{}
	embedding := map[string]bool{}
	var comments, asks, askBlocks int
	for _, row := range rows {
		var isUnsettled bool
		var blocks []model.ArtifactBlock
		if err := json.Unmarshal(row["unsettled"], &isUnsettled); err != nil {
			t.Fatalf("decode a row's unsettled %s: %v", row["unsettled"], err)
		}
		if err := json.Unmarshal(row["blocks"], &blocks); err != nil {
			t.Fatalf("decode a row's blocks: %v", err)
		}
		unsettled[isUnsettled] = true
		if len(row["asks"]) > 0 {
			askBlocks++
		}
		for _, block := range blocks {
			comments += block.References.Comments
			asks += block.References.Asks
			embedding[block.Embedding] = true
		}
	}
	if !unsettled[true] || !unsettled[false] {
		t.Errorf("the rows read unsettled %v, want a text no version stores and one a version stores", unsettled)
	}
	if comments == 0 || asks == 0 || askBlocks == 0 {
		t.Errorf("the rows' blocks count %d anchored comments and %d anchored asks, and %d rows hold an ask block, want each", comments, asks, askBlocks)
	}
	for _, state := range []string{model.BlockEmbedded, model.BlockEmbeddingPending, model.BlockNotEmbedded} {
		if !embedding[state] {
			t.Errorf("no block of the rows reads embedding %q (the rows read %v)", state, embedding)
		}
	}
}

// A list of documents with include=blocks and no text reads its page's blocks at once
// (documentBlockLists), and answers each row as include=blocks answered it when it read each
// document's blocks one document after another: byte for byte, every member of the row the same
// page answers with no include=, and on each document's row the blocks that the read of that
// document's blocks alone answers (documentBlocks, GET /api/v1/artifacts/{id}/blocks), the empty
// list where it answers none (textBlocks). The project holds more than a page of documents, and
// they hold what each read of a document's blocks reads: a comment anchored to a paragraph, an ask
// anchored to a table's cell, ask blocks, windows whose vectors are embedded, windows waiting for
// theirs, documents no window covers, and an ask block whose live tree holds the answer's
// attributes, which the roll window wrote into it and which a text read takes off before it renders
// the blocks (docs.TextWithAsks, docs.KeptText), so a text read's blocks are not the live
// document's. Both pages are read on the server that wrote the documents, which holds them in
// rooms, and on two servers holding no room: one reads each page first, so its cold reads fold
// the documents, and the other each document's blocks first. A control holds the comparison to
// finding one changed byte of one document's blocks.
func TestAListOfDocumentsAnswersEachRowsBlocksAsItsBlocksReadDoes(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	// No settlement runs but the ones the test runs, so no version is written and no ask opened
	// between a list's read and the reads it is held to.
	writer, database, deps := newTestServer(t, testServerOptions{embedder: embedder, settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, writer, "BLKS", "Listed blocks", "# Spec\n\nThe blocks a list reads.\n")
	plan := createIssueDocument(t, writer, issue.Key, "plan.md",
		"# Plan\n\nFirst step.\n\n| # | Step | Due |\n| --- | --- | --- |\n| 1 | Draft | Today |\n| 2 | Review | Friday |\n\n"+readAsk)
	uploadAs(t, writer, issue.Key, "asks.md",
		":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\nA note.\n", "alice")
	createProjectDocument(t, writer, "BLKS", "notes.md", "# Notes\n\nOne note.\n\nAnother note.\n")
	for path, body := range map[string]map[string]any{
		"/api/v1/issues/" + issue.Key + "/comments": {
			"body": "Which step comes first?", "anchor": map[string]string{"artifact": plan.Slug, "quote": "First step."},
		},
		"/api/v1/issues/" + issue.Key + "/asks": {
			"question": "Which day is meant?", "anchor": map[string]string{"artifact": plan.Slug, "quote": "Today"},
		},
	} {
		if created := dispatchRequest(t, writer, http.MethodPost, path, body, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, created.Code, created.Body.String())
		}
	}
	settleIssue(t, documents, issue.Key)
	answered := blockAskID(t, writer, issue.Key, "a1")
	whileTheReleaseBeforeServes(t, database, func() {
		answerDecisionBlock(t, writer, answered, "bob", []string{"REST"}, "Plain HTTP until a client streams.", nil)
		settleIssue(t, documents, issue.Key)
	})
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)
	createProjectDocument(t, writer, "BLKS", "later.md", "# Later\n\nWritten once the vectors were.\n")
	windowOwedOwners(t, deps)
	for n := range 18 {
		createProjectDocument(t, writer, "BLKS", fmt.Sprintf("page-%02d.md", n), fmt.Sprintf("# Page %d\n\nNo window covers it yet.\n", n))
	}

	controlled := false
	for _, server := range []struct {
		name      string
		handler   http.Handler
		eachFirst bool
	}{
		{name: "the server that wrote the documents", handler: writer},
		{name: "a server holding no room, reading each page first", handler: readingServer(t, database, docs.NewPgVersioned(database), nil)},
		{name: "a server holding no room, reading each document's blocks first", handler: readingServer(t, database, docs.NewPgVersioned(database), nil), eachFirst: true},
	} {
		t.Run(server.name, func(t *testing.T) {
			var rows []map[string]json.RawMessage
			for _, offset := range []int{0, 20} {
				target := fmt.Sprintf("/api/v2/projects/BLKS/artifacts?limit=20&offset=%d", offset)
				plain := listedRows(t, server.handler, target)
				alone := map[string]json.RawMessage{}
				if server.eachFirst {
					readBlocksAlone(t, server.handler, plain, alone)
				}
				listed := listedRows(t, server.handler, target+"&include=blocks")
				if !server.eachFirst {
					readBlocksAlone(t, server.handler, plain, alone)
				}
				if differences := listedBlocksDifferences(listed, plain, alone); len(differences) > 0 {
					t.Errorf("GET %s&include=blocks answers rows other than the read of each document's blocks alone gives:\n%s",
						target, strings.Join(differences, "\n"))
				}
				if !controlled {
					controlled = true
					requireOneChangedByteFound(t, listed, plain, alone)
				}
				rows = append(rows, listed...)
			}
			if len(rows) <= 20 {
				t.Fatalf("the project's list holds %d rows, want more than a page of 20", len(rows))
			}
			requireWhatTheBlocksRead(t, rows)
			requireATextReadRendersOtherBlocks(t, server.handler, rows, "asks.md")
		})
	}
}

// listedRows is each row of the page GET target answers, as alice, member by member.
func listedRows(t *testing.T, handler http.Handler, target string) []map[string]json.RawMessage {
	t.Helper()
	response := textRead(t, handler, target, false)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	items := decodeBody[page[json.RawMessage]](t, response).Items
	rows := make([]map[string]json.RawMessage, 0, len(items))
	for _, item := range items {
		var row map[string]json.RawMessage
		if err := json.Unmarshal(item, &row); err != nil {
			t.Fatalf("GET %s: decode a row: %v", target, err)
		}
		rows = append(rows, row)
	}
	return rows
}

// readBlocksAlone writes into alone, by id, what GET /api/v1/artifacts/{id}/blocks answers for the
// document of each row of rows that the list carries blocks on: a document with no delete mark.
func readBlocksAlone(t *testing.T, handler http.Handler, rows []map[string]json.RawMessage, alone map[string]json.RawMessage) {
	t.Helper()
	for _, row := range rows {
		id, document := listedDocument(t, row)
		if !document {
			continue
		}
		target := "/api/v1/artifacts/" + id + "/blocks"
		response := textRead(t, handler, target, false)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		alone[id] = bytes.TrimSpace(response.Body.Bytes())
	}
}

// listedDocument is the id of row, a row of a list of artifacts, and whether include=blocks
// carries blocks on it: whether it is a document with no delete mark (artifactRowsV2).
func listedDocument(t *testing.T, row map[string]json.RawMessage) (string, bool) {
	t.Helper()
	var id, kind string
	if err := json.Unmarshal(row["id"], &id); err != nil {
		t.Fatalf("decode a row's id %s: %v", row["id"], err)
	}
	if err := json.Unmarshal(row["kind"], &kind); err != nil {
		t.Fatalf("decode a row's kind %s: %v", row["kind"], err)
	}
	_, deleted := row["deleted_at"]
	return id, kind == "doc" && !deleted
}

// listedBlocksDifferences is each way listed, a page of a list read with include=blocks, differs
// from that page as include=blocks answered it when it read each document's blocks alone: plain,
// the same page read with no include=, with, on the row of each document with no delete mark, a
// blocks member of what that read answers, alone[id] (GET /api/v1/artifacts/{id}/blocks), null
// answered as the empty list (textBlocks). Each member is compared byte for byte.
func listedBlocksDifferences(listed, plain []map[string]json.RawMessage, alone map[string]json.RawMessage) []string {
	if len(listed) != len(plain) {
		return []string{fmt.Sprintf("it lists %d rows, where the page with no include= lists %d", len(listed), len(plain))}
	}
	var differences []string
	for index, row := range listed {
		want := maps.Clone(plain[index])
		var id, kind string
		_ = json.Unmarshal(want["id"], &id)
		_ = json.Unmarshal(want["kind"], &kind)
		if _, deleted := want["deleted_at"]; kind == "doc" && !deleted {
			blocks, read := alone[id]
			if !read {
				differences = append(differences, fmt.Sprintf("row %d, document %s: its blocks were not read alone", index, id))
				continue
			}
			if string(blocks) == "null" {
				blocks = json.RawMessage("[]")
			}
			want["blocks"] = blocks
		}
		members := slices.Sorted(maps.Keys(row))
		for member := range want {
			if _, inRow := row[member]; !inRow {
				members = append(members, member)
			}
		}
		for _, member := range members {
			got, inRow := row[member]
			wanted, inWant := want[member]
			if inRow != inWant || !bytes.Equal(got, wanted) {
				differences = append(differences, fmt.Sprintf("row %d, %s %s: %s is %s (present %t), want %s (present %t)",
					index, kind, id, member, got, inRow, wanted, inWant))
			}
		}
	}
	return differences
}

// requireOneChangedByteFound is the control of listedBlocksDifferences: with one byte of the first
// document's blocks read alone changed, a digit of its first block's end, it must find that one
// difference, on that document, in listed, a page that it found none in against plain and alone.
func requireOneChangedByteFound(t *testing.T, listed, plain []map[string]json.RawMessage, alone map[string]json.RawMessage) {
	t.Helper()
	var changed string
	for _, row := range plain {
		if id, document := listedDocument(t, row); document && bytes.Contains(alone[id], []byte(`"to":`)) {
			changed = id
			break
		}
	}
	if changed == "" {
		t.Fatal("no document of the page has a block whose blocks the control could change")
	}
	blocks := bytes.Clone(alone[changed])
	digit := bytes.Index(blocks, []byte(`"to":`)) + len(`"to":`)
	if blocks[digit] == '9' {
		blocks[digit] = '8'
	} else {
		blocks[digit]++
	}
	control := maps.Clone(alone)
	control[changed] = blocks
	differences := listedBlocksDifferences(listed, plain, control)
	if len(differences) != 1 || !strings.Contains(differences[0], changed+": blocks is ") {
		t.Errorf("with one byte of document %s's blocks changed, the comparison finds %d differences, want that one:\n%s",
			changed, len(differences), strings.Join(differences, "\n"))
		return
	}
	t.Logf("the control: with one byte of document %s's blocks changed, the comparison finds %s", changed, differences[0])
}

// requireWhatTheBlocksRead fails unless rows, a list's rows with their blocks, hold what each
// statement the blocks of a page's documents are read with reads, so no comparison of them passes
// on rows that leave one out: a block that counts an anchored comment and one that counts an
// anchored ask, and blocks whose windows are embedded, pending and absent.
func requireWhatTheBlocksRead(t *testing.T, rows []map[string]json.RawMessage) {
	t.Helper()
	embedding := map[string]bool{}
	var comments, asks int
	for _, row := range rows {
		if _, document := listedDocument(t, row); !document {
			continue
		}
		var blocks []model.ArtifactBlock
		if err := json.Unmarshal(row["blocks"], &blocks); err != nil {
			t.Fatalf("decode a row's blocks %s: %v", row["blocks"], err)
		}
		for _, block := range blocks {
			comments += block.References.Comments
			asks += block.References.Asks
			embedding[block.Embedding] = true
		}
	}
	if comments == 0 || asks == 0 {
		t.Errorf("the rows' blocks count %d anchored comments and %d anchored asks, want each", comments, asks)
	}
	for _, state := range []string{model.BlockEmbedded, model.BlockEmbeddingPending, model.BlockNotEmbedded} {
		if !embedding[state] {
			t.Errorf("no block of the rows reads embedding %q (the rows read %v)", state, embedding)
		}
	}
}

// requireATextReadRendersOtherBlocks fails unless the text read of the document named name among
// rows, with ?blocks=true, answers other blocks than the row carries in each of its two forms
// (textRead): its live tree holds an ask block's server-owned attributes, which a text read takes
// off before it renders the blocks, so a list that read its blocks through a text read would
// answer that row otherwise.
func requireATextReadRendersOtherBlocks(t *testing.T, handler http.Handler, rows []map[string]json.RawMessage, name string) {
	t.Helper()
	for _, row := range rows {
		var listedName string
		if err := json.Unmarshal(row["name"], &listedName); err != nil || listedName != name {
			continue
		}
		id, _ := listedDocument(t, row)
		target := "/api/v1/artifacts/" + id + "/text?blocks=true"
		for _, readsAsks := range []bool{false, true} {
			text := decodeBody[struct {
				Blocks json.RawMessage `json:"blocks"`
			}](t, textRead(t, handler, target, readsAsks))
			if bytes.Equal(text.Blocks, row["blocks"]) {
				t.Errorf("GET %s (Dispatch-Asks %t) answers the blocks the list carries on %s, want others: its live tree holds no ask block's server-owned attribute",
					target, readsAsks, name)
			}
		}
		return
	}
	t.Fatalf("the rows hold no document named %s", name)
}

// A page of documents read with include=blocks and no text reads their blocks in a number of round
// trips that does not grow with the page (documentBlockLists): on a server that holds no room and
// whose read cache holds each document, the stamps of all of the page's documents go in one batch,
// and their block references and embedding states in a second, and no statement that binds one of
// the documents goes alone.
func TestAListOfDocumentsReadsItsPagesBlocksInTwoBatches(t *testing.T) {
	t.Parallel()
	writer, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createTestProject(t, writer, "BTCH")
	ids := map[string]bool{}
	for n := range 20 {
		document := createProjectDocument(t, writer, "BTCH", fmt.Sprintf("page-%02d.md", n), fmt.Sprintf("# Page %d\n\nIts paragraph.\n", n))
		ids[document.ID] = true
	}
	trips := &roundTripTrace{}
	traced := storetest.TracedStore(t, database, trips)
	reader := readingServer(t, traced, docs.NewPgVersioned(traced), nil)
	target := "/api/v2/projects/BTCH/artifacts?include=blocks&limit=20"
	read := func() {
		t.Helper()
		request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
		response := httptest.NewRecorder()
		reader.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), roundTripMark{}, true)))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		if listed := decodeBody[page[json.RawMessage]](t, response).Items; len(listed) != len(ids) {
			t.Fatalf("GET %s lists %d documents, want the project's %d", target, len(listed), len(ids))
		}
	}
	// The first read folds each document into the reading server's read cache, from which the
	// second reads each document's rendering with no statement of its own.
	read()
	since := trips.mark()
	read()
	var alone, batches int
	for _, trip := range trips.since(since) {
		switch {
		case !trip.binds(ids):
		case trip.batch:
			batches++
		default:
			alone++
		}
	}
	if alone != 0 || batches != 2 {
		t.Errorf("GET %s, a page of %d documents, sent %d statements that bind one of them alone and %d batches that bind them, want none alone and two batches",
			target, len(ids), alone, batches)
	}
}

// roundTripTrace records each round trip to the database of a request whose context carries
// roundTripMark: a statement sent alone, or a batch with every statement it holds.
type roundTripTrace struct {
	mu    sync.Mutex
	trips []roundTrip
}

// roundTripMark marks a request whose round trips roundTripTrace records.
type roundTripMark struct{}

// roundTrip is one round trip roundTripTrace recorded: the arguments each statement it sent bound,
// and whether it sent them as a batch.
type roundTrip struct {
	batch     bool
	arguments [][]any
}

// binds reports whether a statement of trip binds one of ids.
func (trip roundTrip) binds(ids map[string]bool) bool {
	for _, arguments := range trip.arguments {
		for _, argument := range arguments {
			if id, ok := argument.(string); ok && ids[id] {
				return true
			}
		}
	}
	return false
}

func (r *roundTripTrace) record(ctx context.Context, trip roundTrip) {
	if ctx.Value(roundTripMark{}) == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trips = append(r.trips, trip)
}

// mark is where the round trips recorded from now on start (since).
func (r *roundTripTrace) mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.trips)
}

// since is every round trip recorded from mark on, in order.
func (r *roundTripTrace) since(mark int) []roundTrip {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.trips[mark:])
}

func (r *roundTripTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(ctx, roundTrip{arguments: [][]any{data.Args}})
	return ctx
}

func (r *roundTripTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roundTripTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	trip := roundTrip{batch: true}
	for _, queued := range data.Batch.QueuedQueries {
		trip.arguments = append(trip.arguments, queued.Arguments)
	}
	r.record(ctx, trip)
	return ctx
}

func (r *roundTripTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *roundTripTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
