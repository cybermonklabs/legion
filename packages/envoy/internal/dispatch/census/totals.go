package census

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Totals is what a walk of the census has counted so far: the documents it read, the documents it
// could not read, and the units of each group. It is fixed in size, so the log runner keeps a
// walk's totals in its one state row however many documents the walk passes.
type Totals struct {
	Documents int64
	// Unknown is the documents whose read was cut (ReadCut): their units are unknown, never zero.
	Unknown int64
	Groups  [groupCount]int64
}

// Add adds page's grouped counts to t.
func (t *Totals) Add(page ReportPage) {
	t.Documents += page.Deltas.Documents
	t.Unknown += page.Deltas.Unknown
	for g, n := range page.Deltas.Groups {
		t.Groups[g] += n
	}
}

// MarkdownVersions is the Markdown versions t counted, every group's that divides them, file
// versions left out.
func (t Totals) MarkdownVersions() int64 {
	var n int64
	for _, g := range Groups() {
		if g.markdownVersion() {
			n += t.Groups[g]
		}
	}
	return n
}

// totalsRevision is the revision Encode writes in an encoding's first byte. A revision that adds a
// group is another revision, with another size.
const totalsRevision = 1

// encodedTotalsSize is the size of an encoding of revision totalsRevision: the revision byte, then
// Documents, Unknown and each group's count in Groups' order, each eight bytes big-endian.
const encodedTotalsSize = 1 + 8*(2+int(groupCount))

// ErrTotalsEncoding is wrapped by DecodeTotals' refusal of bytes that are no encoding of this
// census's totals.
var ErrTotalsEncoding = errors.New("no encoding of the version census's totals")

// Encode is t in its fixed-size encoding, which DecodeTotals reads back.
func (t Totals) Encode() []byte {
	b := make([]byte, 1, encodedTotalsSize)
	b[0] = totalsRevision
	b = binary.BigEndian.AppendUint64(b, uint64(t.Documents))
	b = binary.BigEndian.AppendUint64(b, uint64(t.Unknown))
	for _, n := range t.Groups {
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	return b
}

// DecodeTotals reads back Encode's encoding. It refuses another revision, another size and a
// count past what a Totals holds, rather than read them as counts.
func DecodeTotals(b []byte) (Totals, error) {
	if len(b) == 0 || b[0] != totalsRevision {
		return Totals{}, fmt.Errorf("%w: its revision is not %d", ErrTotalsEncoding, totalsRevision)
	}
	if len(b) != encodedTotalsSize {
		return Totals{}, fmt.Errorf("%w: it holds %d bytes, not %d", ErrTotalsEncoding, len(b), encodedTotalsSize)
	}
	counts := make([]int64, 0, 2+groupCount)
	for rest := b[1:]; len(rest) > 0; rest = rest[8:] {
		n := binary.BigEndian.Uint64(rest)
		if n > math.MaxInt64 {
			return Totals{}, fmt.Errorf("%w: it holds a count of %d", ErrTotalsEncoding, n)
		}
		counts = append(counts, int64(n))
	}
	t := Totals{Documents: counts[0], Unknown: counts[1]}
	copy(t.Groups[:], counts[2:])
	return t, nil
}
