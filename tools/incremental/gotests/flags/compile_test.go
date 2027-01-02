package flags_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
)

func TestTheFlagsFromGOFLAGSStillCount(t *testing.T) {
	ours := []string{"-ldflags=-w", "-gcflags=all=-dwarf=false"}
	for given, more := range map[string][]string{
		"":                              nil,
		"-mod=mod -pgo=off":             nil,
		"-ldflags=-s":                   {"-ldflags=-s -w"},
		"-a '-ldflags=-X m.a=b' -v":     {"-ldflags=-X m.a=b -w"},
		"--gcflags=all=-N\t-gcflags=-l": {"-gcflags=all=-N -dwarf=false", "-gcflags=-l -dwarf=false"},
		"-gcflags=":                     {"-gcflags= -dwarf=false"},
		`"-gcflags=m=-N`:                {"-gcflags=m=-N -dwarf=false"},
	} {
		if got, want := (&flags.Tables{}).Compile(given, ""), slices.Concat(ours, more); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", given, got, want)
		}
	}
}
