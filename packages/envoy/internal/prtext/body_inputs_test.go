package prtext

import (
	"slices"
	"testing"
)

func TestBodyInputsParseOnlyAtTheirOwnVersion(t *testing.T) {
	t.Parallel()
	read := ReadBody("acme/widgets", "Fixes ACME-7, see #12.\n\nDispatch: ACME-9\n")
	parsed, ok := ParseBodyInputs(read.Encode())
	if !ok || parsed.Version != 1 || !slices.Equal(parsed.Keys, []string{"ACME-7", "ACME-9"}) ||
		!slices.Equal(parsed.Cites, []string{"https://github.com/acme/widgets/issues/12"}) || !slices.Equal(parsed.Trailers, []string{"Dispatch: ACME-9"}) {
		t.Errorf("ParseBodyInputs(%s) = %+v, %v; want version 1, [ACME-7 ACME-9], the cite of #12 and the trailer line", read.Encode(), parsed, ok)
	}
	for _, text := range []string{
		`{"version":2,"keys":["ACME-7"],"cites":[],"trailers":[]}`,
		`{"keys":["ACME-7"],"cites":[],"trailers":[]}`,
		`{"version":1,"keys":["ACME-7"],"cites":[]}`,
	} {
		if got, ok := ParseBodyInputs(text); ok {
			t.Errorf("ParseBodyInputs(%s) = %+v, want none: another version, no version, or a list missing", text, got)
		}
	}
}
