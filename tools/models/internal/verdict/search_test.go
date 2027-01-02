package verdict

import (
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

func TestFaultRequiresCounterexampleOfNamedProperty(t *testing.T) {
	prop := manifest.Property{Name: "first", Kind: "hold"}
	for _, tc := range []struct{ name, text, want string }{
		{"unrelated", "Error: Invariant second is violated.\n", NoResult},
		{"named", "Error: Invariant first is violated.\n", Pass},
		{"combined alias", "Error: Invariant q_inv is violated.\n", Pass},
		{"queue not empty", "Model checking completed. No error has been found.\n5 distinct states found, 1 states left on queue.\n", NoResult},
		{"fetch", "Downloading Apalache\nError: Invariant first is violated.\n", NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Fault(QuintSearch(checker.Output{Text: tc.text}, prop, "", true, false)); got.Status != tc.want {
				t.Fatal(got)
			}
		})
	}
}
