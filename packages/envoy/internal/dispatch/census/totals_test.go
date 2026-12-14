package census

import (
	"encoding/binary"
	"errors"
	"slices"
	"testing"
)

// Totals read back from their encoding with every count, and DecodeTotals refuses bytes of
// another revision or size, and a count no Totals holds, rather than read them as counts.
//
// Failing control: a DecodeTotals that reads past the revision byte without checking it accepts
// the encoding of another revision.
func TestTotalsEncodingRoundTripsAndRefusesAnyOther(t *testing.T) {
	t.Parallel()
	totals := Totals{Documents: 7, Unknown: 2}
	for i := range totals.Groups {
		totals.Groups[i] = int64(3*i + 1)
	}
	encoded := totals.Encode()
	decoded, err := DecodeTotals(encoded)
	if err != nil || decoded != totals {
		t.Fatalf("DecodeTotals(Encode(%+v)) = %+v, %v; want them back", totals, decoded, err)
	}
	pastInt64 := slices.Clone(encoded)
	binary.BigEndian.PutUint64(pastInt64[1:], 1<<63)
	for name, b := range map[string][]byte{
		"nothing":            nil,
		"another revision":   append([]byte{totalsRevision + 1}, encoded[1:]...),
		"a byte short":       encoded[:len(encoded)-1],
		"a byte over":        append(slices.Clone(encoded), 0),
		"a count past int64": pastInt64,
	} {
		if got, err := DecodeTotals(b); !errors.Is(err, ErrTotalsEncoding) {
			t.Errorf("DecodeTotals of %s = %+v, %v; want ErrTotalsEncoding", name, got, err)
		}
	}
}
