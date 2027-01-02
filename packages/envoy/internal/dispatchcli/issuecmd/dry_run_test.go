package issuecmd

import (
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

var writeLeafDryRuns = map[string][]string{
	"issue create":         {"issue", "create", "--project", "DSP", "--title", "T"},
	"issue claim":          {"issue", "claim", "DSP-1"},
	"issue release":        {"issue", "release", "DSP-1"},
	"issue update":         {"issue", "update", "DSP-1", "--title", "New title"},
	"issue update --needs": {"issue", "update", "DSP-1", "--needs", "DSP-2"},
	"milestone set":        {"milestone", "set", "first-eval", "--issue", "DSP-1", "--name", "First evaluation"},
	"milestone close":      {"milestone", "close", "first-eval", "--issue", "DSP-1"},
	"milestone reopen":     {"milestone", "reopen", "first-eval", "--issue", "DSP-1"},
	"milestone update":     {"milestone", "update", "first-eval", "--issue", "DSP-1", "--clear-due-date"},
	"milestone delete":     {"milestone", "delete", "first-eval", "--issue", "DSP-1"},
}

func TestWriteLeafDryRunRefusesAnUnknownHostWithNoRequest(t *testing.T) {
	unknownHost := clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Detail: `DISPATCH_HOST is "bogus". Choose omp, claude, or codex.`})
	for name, words := range writeLeafDryRuns {
		t.Run(name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Dry: true}
			err := runLeafFrom(t, x, unknownHost, words...)
			requireFailure(t, err, "UNKNOWN_DISPATCH_HOST", "bogus")
			if len(x.Calls)+len(x.RawCalls)+len(x.Printed) != 0 {
				t.Fatalf("the refused dry run sent %+v and printed %+v", x.Calls, x.Printed)
			}
		})
	}
}

func TestWriteLeafDryRunPrintsItsInputWithNoRequest(t *testing.T) {
	for name, words := range writeLeafDryRuns {
		t.Run(name, func(t *testing.T) {
			x := &cmdtest.Exec{Place: place, Dry: true}
			if err := runLeaf(t, x, words...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls)+len(x.RawCalls) != 0 || len(x.Printed) != 1 {
				t.Fatalf("dry run sent %+v and printed %+v, want no request and one print", x.Calls, x.Printed)
			}
		})
	}
}
