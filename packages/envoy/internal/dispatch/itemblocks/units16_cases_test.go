package itemblocks

import (
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// TestItemBlocksReadTheUTF16CasesAsAWriteRange reads the shared UTF-16 cases
// (packages/envoy/internal/dispatch/text/testdata/cases/units16.json, whose text is written as the
// inside of a Go string literal) as itemblocks reads a position: as a write range, which refuses.
// ReadCarried, reading an edit's carried block at the row's position in its text, refuses it
// naming blocks[0].from exactly where the row's write column says refused, and otherwise carries
// it at that column's byte offset. Check counts each text as the row's units column says: the
// text after enough of "a" to bring its one block to contracts.DispatchBlockUnits passes, and one
// "a" more is refused as that block one unit over.
func TestItemBlocksReadTheUTF16CasesAsAWriteRange(t *testing.T) {
	raw, err := os.ReadFile("../text/testdata/cases/units16.json")
	if err != nil {
		t.Fatalf("read the UTF-16 cases: %v", err)
	}
	var cases []struct {
		Text     string          `json:"text"`
		Position int             `json:"position"`
		Write    json.RawMessage `json:"write"`
		Units    int             `json:"units"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d UTF-16 cases: %v", len(cases), err)
	}
	stored := []Stored{{ID: "b1", Position: 0}}
	counted := map[string]bool{}
	for _, c := range cases {
		value, err := strconv.Unquote(`"` + c.Text + `"`)
		if err != nil {
			t.Fatalf("the text %q is not the inside of a Go string literal: %v", c.Text, err)
		}
		carried, err := ReadCarried(stored, value, []Carried{{ID: "b1", From: c.Position}})
		if string(c.Write) == `"refused"` {
			var refusal *CarriedError
			if !errors.As(err, &refusal) || refusal.Field != "blocks[0].from" {
				t.Errorf("ReadCarried(%q, from %d) = %v, %v; want refused naming blocks[0].from (write refused)", value, c.Position, carried, err)
			}
		} else if want, convErr := strconv.Atoi(string(c.Write)); convErr != nil {
			t.Fatalf("the write column %s of %q at %d is neither a number nor \"refused\"", c.Write, value, c.Position)
		} else if err != nil || len(carried) != 1 || carried[0].From != want {
			t.Errorf("ReadCarried(%q, from %d) = %v, %v; want b1 from byte %d (write)", value, c.Position, carried, err, want)
		}

		if counted[value] {
			continue
		}
		counted[value] = true
		atTheBound := strings.Repeat("a", contracts.DispatchBlockUnits-c.Units) + value
		if err := Check("body", atTheBound); err != nil {
			t.Errorf("Check(%q after %d of a) = %v; want nil, one block of %d units (units %d)", value, contracts.DispatchBlockUnits-c.Units, err, contracts.DispatchBlockUnits, c.Units)
		}
		var over *CapExceeded
		if err := Check("body", "a"+atTheBound); !errors.As(err, &over) || over.Position != 1 || over.Units != contracts.DispatchBlockUnits+1 {
			t.Errorf("Check(%q after %d of a) = %v; want block 1 refused at %d units (units %d)", value, contracts.DispatchBlockUnits-c.Units+1, err, contracts.DispatchBlockUnits+1, c.Units)
		}
	}
}
