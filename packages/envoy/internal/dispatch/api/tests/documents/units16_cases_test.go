//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/units16cases"
)

func TestTheBlocksReadAndTheBodyCapCountTheUTF16Cases(t *testing.T) {
	t.Parallel()
	cases := units16cases.Read(t, "../../../text/testdata/cases/units16.json")
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "UTF", "UTF-16 cases", "A spec")

	read := 0
	for _, c := range cases {
		value := c.Text
		units, refused := units16cases.RefusedOr(t, c.WriteUnits)
		if refused {
			continue
		}
		cut := value[:c.Offset]
		if !utf8.ValidString(cut) {
			continue
		}
		read++
		body := "x\n\n" + cut + "\n\ny"
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID+"/blocks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the blocks of %q: status=%d body=%s", body, response.Code, response.Body.String())
		}
		blocks := apitest.DecodeBody[displaymodel.ItemBlocks](t, response)
		want := 3
		if cut == "" {
			want = 2
		}
		if !blocks.Indexed || len(blocks.Blocks) != want {
			t.Fatalf("the blocks of %q = %s (indexed %t), want %d blocks", body, apitest.DescribeItemBlocks(blocks.Blocks), blocks.Indexed, want)
		}
		last := blocks.Blocks[len(blocks.Blocks)-1]
		if last.From != 5+units || last.To != 6+units {
			t.Errorf("the blocks of %q (%q to byte %d) = %s; want y at %d-%d (write_units %d)",
				body, value, c.Offset, apitest.DescribeItemBlocks(blocks.Blocks), 5+units, 6+units, units)
		}
		if middle := blocks.Blocks[1]; cut != "" && (middle.From != 3 || middle.To != 3+units) {
			t.Errorf("the blocks of %q (%q to byte %d) = %s; want the cut at 3-%d (write_units %d)",
				body, value, c.Offset, apitest.DescribeItemBlocks(blocks.Blocks), 3+units, units)
		}
	}
	if read == 0 {
		t.Fatal("no row of the UTF-16 cases is a body the comment route stores")
	}

	const pair = "\U0001F600"
	overByAPair := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": strings.Repeat("a", contracts.DispatchBlockUnits-1) + pair,
	}, "alice")
	testserver.AssertBlockCapExceeded(t, "a paragraph one unit over by a surrogate pair", overByAPair, "body", 1, "paragraph", contracts.DispatchBlockUnits+1)

	opened := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Answer?", "actor": apitest.SessionActor(),
	})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open an ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, opened)
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"text": strings.Repeat("a", contracts.DispatchEventBodyMax-1) + pair, "expected_edited_at": nil,
	}, "alice")
	testserver.AssertCapExceeded(t, "an answer's text one unit over by a surrogate pair", answered, "text",
		contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax, "")
}
