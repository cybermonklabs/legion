package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// listedInclude is an include= value a list of documents reads its rows' text with, and whether it
// names their blocks too.
type listedInclude struct {
	include string
	blocks  bool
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
