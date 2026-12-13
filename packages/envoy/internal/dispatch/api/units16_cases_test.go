package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestTheBlocksReadAndTheBodyCapCountTheUTF16Cases reads the shared UTF-16 cases
// (packages/envoy/internal/dispatch/text/testdata/cases/units16.json, whose text is written as the
// inside of a Go string literal) as the API counts a text: a block's offsets as a write range, and
// a body's bounds in units.
//
// GET /api/v1/comments/{id}/blocks answers each block's offsets in UTF-16 units, counted from the
// stored body's bytes. For each row whose write_units column is a count, a comment of three
// paragraphs, "x", the row's text up to its byte offset, and "y", is read back with the paragraph
// of that cut ending at 3 plus write_units units and "y" starting at 5 plus write_units, the units
// of "x" and of the two blank lines added. A row whose write_units column says refused has a byte
// offset inside a character or outside the text, which no block of a stored body starts or ends
// at, since every block is cut between characters; and a cut that holds a byte that is not UTF-8
// is no body the comment route stores (unstorableText). The text package's own test holds those
// rows.
//
// A body is bounded in units on each of its blocks, and an ask's answer text on the whole of it:
// a comment of one paragraph, contracts.DispatchBlockUnits-1 of "a" and a character whose UTF-16
// form is a surrogate pair, is refused as that block one unit over (itemblocks.Check), and so is
// an answer of contracts.DispatchEventBodyMax-1 of "a" and the same character.
func TestTheBlocksReadAndTheBodyCapCountTheUTF16Cases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../text/testdata/cases/units16.json")
	if err != nil {
		t.Fatalf("read the UTF-16 cases: %v", err)
	}
	var cases []struct {
		Text       string          `json:"text"`
		Offset     int             `json:"offset"`
		WriteUnits json.RawMessage `json:"write_units"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d UTF-16 cases: %v", len(cases), err)
	}
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "UTF", "UTF-16 cases", "A spec")

	read := 0
	for _, c := range cases {
		value, err := strconv.Unquote(`"` + c.Text + `"`)
		if err != nil {
			t.Fatalf("the text %q is not the inside of a Go string literal: %v", c.Text, err)
		}
		if string(c.WriteUnits) == `"refused"` {
			continue
		}
		units, err := strconv.Atoi(string(c.WriteUnits))
		if err != nil {
			t.Fatalf("the write_units column %s of %q at byte %d is neither a number nor \"refused\"", c.WriteUnits, value, c.Offset)
		}
		cut := value[:c.Offset]
		if !utf8.ValidString(cut) {
			continue
		}
		read++
		body := "x\n\n" + cut + "\n\ny"
		comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID+"/blocks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the blocks of %q: status=%d body=%s", body, response.Code, response.Body.String())
		}
		blocks := decodeBody[displaymodel.ItemBlocks](t, response)
		want := 3
		if cut == "" {
			want = 2
		}
		if !blocks.Indexed || len(blocks.Blocks) != want {
			t.Fatalf("the blocks of %q = %s (indexed %t), want %d blocks", body, describeItemBlocks(blocks.Blocks), blocks.Indexed, want)
		}
		last := blocks.Blocks[len(blocks.Blocks)-1]
		if last.From != 5+units || last.To != 6+units {
			t.Errorf("the blocks of %q (%q to byte %d) = %s; want y at %d-%d (write_units %d)",
				body, value, c.Offset, describeItemBlocks(blocks.Blocks), 5+units, 6+units, units)
		}
		if middle := blocks.Blocks[1]; cut != "" && (middle.From != 3 || middle.To != 3+units) {
			t.Errorf("the blocks of %q (%q to byte %d) = %s; want the cut at 3-%d (write_units %d)",
				body, value, c.Offset, describeItemBlocks(blocks.Blocks), 3+units, units)
		}
	}
	if read == 0 {
		t.Fatal("no row of the UTF-16 cases is a body the comment route stores")
	}

	const pair = "\U0001F600"
	overByAPair := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": strings.Repeat("a", contracts.DispatchBlockUnits-1) + pair,
	}, "alice")
	assertBlockCapExceeded(t, "a paragraph one unit over by a surrogate pair", overByAPair, "body", 1, "paragraph", contracts.DispatchBlockUnits+1)

	opened := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Answer?", "actor": sessionActor(),
	})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open an ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, opened)
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"text": strings.Repeat("a", contracts.DispatchEventBodyMax-1) + pair, "expected_edited_at": nil,
	}, "alice")
	assertCapExceeded(t, "an answer's text one unit over by a surrogate pair", answered, "text",
		contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")
}
