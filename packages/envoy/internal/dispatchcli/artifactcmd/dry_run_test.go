package artifactcmd

import (
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

var dryRunLeaves = map[string][]string{
	"upload":  {"artifact", "upload", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-", "--force"},
	"edit":    {"artifact", "edit", "DSP-1/artifact/spec", "--ops-json", `[{"op":"replace","find":"a","with":"b"}]`},
	"delete":  {"artifact", "delete", "DSP-1/artifact/spec"},
	"restore": {"artifact", "restore", "DSP-1/artifact/spec"},
	"update":  {"artifact", "update", "DSP-1/artifact/spec", "--name", "Spec"},
}

func TestWriteLeafDryRunRefusesAnUnknownHostWithNoRequest(t *testing.T) {
	unknownHost := clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Detail: `DISPATCH_HOST is "bogus". Choose omp, claude, or codex.`})
	for name, words := range dryRunLeaves {
		t.Run(name, func(t *testing.T) {
			x := &cmdtest.Exec{Dry: true, Files: map[string][]byte{"-": []byte("# Notes\n")}}
			err := runLeafFrom(t, x, unknownHost, words...)
			requireExit(t, err, 1, "UNKNOWN_DISPATCH_HOST")
			requireNothingSent(t, x)
		})
	}
}

func TestWriteLeafDryRunPrintsItsInputWithNoRequest(t *testing.T) {
	for name, words := range dryRunLeaves {
		t.Run(name, func(t *testing.T) {
			x := &cmdtest.Exec{Dry: true, Files: map[string][]byte{"-": []byte("# Notes\n")}}
			if err := runLeaf(t, x, words...); err != nil {
				t.Fatal(err)
			}
			if len(x.Calls)+len(x.RawCalls) != 0 || len(x.Printed) != 1 {
				t.Fatalf("dry run sent %+v and printed %+v, want no request and one print", x.Calls, x.Printed)
			}
		})
	}
}
