package flags_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

func TestTheFlagsFromGOFLAGSStillCount(t *testing.T) {
	own := []*analysis.Package{{Path: "example.com/m", Own: true}, {Path: "example.com/m_test", Own: true}, {Path: "fmt"}}
	ours := []string{"-ldflags=-w", "-gcflags=all=-dwarf=false", "-gcflags=example.com/m=-dwarf=false -m"}
	for given, more := range map[string][]string{
		"":                              nil,
		"-mod=mod -pgo=off":             nil,
		"-ldflags=-s":                   {"-ldflags=-s -w"},
		"-a '-ldflags=-X m.a=b' -v":     {"-ldflags=-X m.a=b -w"},
		"--gcflags=all=-N\t-gcflags=-l": {"-gcflags=all=-N -dwarf=false -m", "-gcflags=-l -dwarf=false -m"},
		"-gcflags=":                     {"-gcflags= -dwarf=false -m"},
		`"-gcflags=m=-N`:                {"-gcflags=m=-N -dwarf=false -m"},
	} {
		if got, want := flags.Compile(&analysis.Binary{Packages: own}, given), slices.Concat(ours, more); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", given, got, want)
		}
	}
}
