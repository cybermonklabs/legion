package verdict

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// The messages quint 0.35.0 gives a bounded Apalache check that ends at a trace: a counterexample
// to the invariants it checked, and a state with no enabled step (quint/src/apalache.ts,
// handleVerificationFailure). Only the first decides an invariant.
const (
	apalacheCounterexample = "found a counterexample"
	apalacheDeadlock       = "reached a deadlock"
)

// Apalache reads a property's bounded Apalache check, `quint verify --backend=apalache --out`,
// within steps steps. Its JSON result is the stage quint reached, the invariants it checked, its
// status, the states of the trace it ended at and, where it did not pass, quint's message
// (quint/src/cliMain.ts writes the stage through pickOutputStage). A completed run is a bounded
// result: no behaviour of up to steps steps from the check's initializer violates the property,
// which says nothing past the bound. A counterexample decides the property only where it is one
// to the property alone, within the bound; a deadlock, another invariant, no invariant, a stage
// before verifying, a result cut short, a timeout and a failed command decide nothing.
func Apalache(out checker.Output, result []byte, prop manifest.Property, steps string) Verdict {
	if v := quintProblem(out); v.Status != "" {
		return v
	}
	name := prop.Name
	var r struct {
		Stage, Status, Message string
		Invariants             []string
		Trace                  []json.RawMessage
	}
	if len(result) == 0 || !utf8.Valid(result) || json.Unmarshal(result, &r) != nil {
		return Unavailable(out, fmt.Sprintf("Quint did not verify %s: no complete result (exit %d)", name, out.Code))
	}
	states := make([]string, 0, len(r.Trace))
	for _, state := range r.Trace {
		states = append(states, string(state))
	}
	trace := strings.Join(states, "\n")
	switch {
	case r.Stage != "verifying":
		return Unavailable(out, fmt.Sprintf("Quint did not verify %s: %s (stage %s)", name, cmp.Or(r.Message, "no message"), cmp.Or(r.Stage, "unknown")))
	case !slices.Equal(r.Invariants, []string{name}):
		checked := "no invariant"
		if len(r.Invariants) != 0 {
			checked = strings.Join(r.Invariants, ", ")
		}
		return Verdict{Status: NoResult, Detail: fmt.Sprintf("Quint checked %s, not %s", checked, name), Trace: trace}
	case r.Status == "ok" && out.Code == 0:
		status := Pass
		if prop.Kind == "violate" {
			status = Fail
		}
		return Verdict{Status: status, Detail: fmt.Sprintf("no violation of %s found within %s steps", name, steps)}
	case r.Status == "violation" && r.Message == apalacheDeadlock:
		return Verdict{Status: NoResult, Detail: fmt.Sprintf("Apalache reported a deadlock within %s steps, which decides no invariant", steps), Trace: trace}
	case r.Status == "violation" && r.Message == apalacheCounterexample && out.Code != 0 && len(r.Trace) != 0:
		if bound, err := strconv.Atoi(steps); err != nil || len(r.Trace)-1 > bound {
			return Verdict{Status: NoResult, Detail: fmt.Sprintf("Apalache gave a counterexample of %d steps to %s, past its bound of %s steps", len(r.Trace)-1, name, steps), Trace: trace}
		}
		status := Fail
		if prop.Kind == "violate" {
			status = Pass
		}
		return Verdict{Status: status, Detail: fmt.Sprintf("%s was violated within %s steps", name, steps), Trace: trace, Counterexample: true}
	}
	detail := fmt.Sprintf("no checker result for %s (exit %d)", name, out.Code)
	if r.Message != "" {
		detail += ": " + strconv.Quote(r.Message)
	}
	return Unavailable(out, detail)
}
