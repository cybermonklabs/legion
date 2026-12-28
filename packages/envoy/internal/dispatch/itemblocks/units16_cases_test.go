package itemblocks

import (
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/units16cases"
)

func TestItemBlocksReadTheUTF16CasesAsAWriteRange(t *testing.T) {
	stored := []Stored{{ID: "b1", Position: 0}}
	counted := map[string]bool{}
	for _, c := range units16cases.Read(t, "../text/testdata/cases/units16.json") {
		value := c.Text
		carried, err := ReadCarried(stored, value, []Carried{{ID: "b1", From: c.Position}})
		if want, refused := units16cases.RefusedOr(t, c.Write); refused {
			var refusal *CarriedError
			if !errors.As(err, &refusal) || refusal.Field != "blocks[0].from" {
				t.Errorf("ReadCarried(%q, from %d) = %v, %v; want refused naming blocks[0].from (write refused)", value, c.Position, carried, err)
			}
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
