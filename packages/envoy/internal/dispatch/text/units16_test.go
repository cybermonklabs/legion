package text

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/dispatch/text/units16cases"
)

// Each function of units16.go answers every row of the shared UTF-16 cases by its meaning: the
// counts (RuneUnits16 over each character, RunesUnits16, Units16) and the encoding (Encode16)
// answer the row's units, the display position (DisplayByte16) and the cut at it (HeadUnits16)
// answer its display column, and the two directions of a write range answer its write column
// (WriteByte16, from the position) and its write_units column (WriteOffset16, from the offset).
func TestEveryUTF16CaseHasOneAnswerForEachMeaning(t *testing.T) {
	for _, c := range units16cases.Read(t, "testdata/cases/units16.json") {
		name := strconv.Quote(c.Text) + " at " + strconv.Itoa(c.Position) + " and byte " + strconv.Itoa(c.Offset)
		t.Run(name, func(t *testing.T) {
			if got := Units16(c.Text); got != c.Units {
				t.Errorf("Units16 = %d, want units %d", got, c.Units)
			}
			if got := RunesUnits16([]rune(c.Text)); got != c.Units {
				t.Errorf("RunesUnits16 = %d, want units %d", got, c.Units)
			}
			each := 0
			for _, r := range c.Text {
				each += RuneUnits16(r)
			}
			if each != c.Units {
				t.Errorf("RuneUnits16 over each character sums to %d, want units %d", each, c.Units)
			}
			if got, want := Encode16(c.Text), utf16.Encode([]rune(c.Text)); !slices.Equal(got, want) || len(got) != c.Units {
				t.Errorf("Encode16 = %x, want utf16.Encode's %x, units %d", got, want, c.Units)
			}

			if offset, inside := DisplayByte16(c.Text, c.Position); offset != c.Display.Offset || inside != c.Display.Inside {
				t.Errorf("DisplayByte16 = %d, %t, want display %d, %t", offset, inside, c.Display.Offset, c.Display.Inside)
			}
			head, cut := HeadUnits16(c.Text, c.Position)
			if wantHead := c.Text[:c.Display.Offset]; head != wantHead || cut != (len(wantHead) < len(c.Text)) {
				t.Errorf("HeadUnits16 = %q, %t, want the text before the display offset, %q, cut %t", head, cut, wantHead, len(wantHead) < len(c.Text))
			}

			want, refused := units16cases.RefusedOr(t, c.Write)
			if got, err := WriteByte16(c.Text, c.Position); refused != (err != nil) || !refused && got != want {
				t.Errorf("WriteByte16 = %d, %v, want write %s", got, err, c.Write)
			}
			want, refused = units16cases.RefusedOr(t, c.WriteUnits)
			if got, err := WriteOffset16(c.Text, c.Offset); refused != (err != nil) || !refused && got != want {
				t.Errorf("WriteOffset16 = %d, %v, want write_units %s", got, err, c.WriteUnits)
			}
		})
	}
}

// Units16, RunesUnits16 and Encode16 agree with utf16.Encode on any string, valid UTF-8 or not,
// invalid bytes (one U+FFFD each) included. Plain go test runs the seeds, every one of
// units16cases.Seeds and of the shared cases' texts.
func FuzzUnits16(f *testing.F) {
	for _, value := range append(slices.Clone(units16cases.Seeds), units16cases.Texts...) {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		reference := utf16.Encode([]rune(value))
		if got := Units16(value); got != len(reference) {
			t.Errorf("Units16(%q) = %d, want %d", value, got, len(reference))
		}
		if got := RunesUnits16([]rune(value)); got != len(reference) {
			t.Errorf("RunesUnits16(%q) = %d, want %d", value, got, len(reference))
		}
		if got := Encode16(value); !slices.Equal(got, reference) {
			t.Errorf("Encode16(%q) = %x, want %x", value, got, reference)
		}
	})
}

// units16Sink keeps Units16's result alive so the compiler cannot drop the call being measured.
var units16Sink int

// Units16 runs on every text a walk passes, so it must count without building a slice to count.
func TestUnits16DoesNotAllocate(t *testing.T) {
	for _, value := range []string{"plain ascii text", "a\u00e9\u26A1\U0001F4CA", "a\xff\xed\xa0\x80b"} {
		if allocs := testing.AllocsPerRun(100, func() { units16Sink = Units16(value) }); allocs != 0 {
			t.Errorf("Units16(%q) allocates %v times per call, want 0", value, allocs)
		}
	}
}

// BenchmarkUnits16 counts a mebibyte of prose with accented and astral characters in it, the
// length of a long document's paragraph. A CPU profile of it names the frame the load test's
// codepaths reads the UTF-16 count by (codepaths.go, the write-path row len16).
func BenchmarkUnits16(b *testing.B) {
	const sentence = "The reader writes a comment between blocks: naïve café 𝔸lpha 😀 quote. "
	value := strings.Repeat(sentence, (1<<20)/len(sentence)+1)
	b.SetBytes(int64(len(value)))
	for b.Loop() {
		units16Sink = Units16(value)
	}
}

func TestOffsetsCountUTF16Units(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		bytes []int // byte offsets between characters
		units []int // the same offsets in UTF-16 units
	}{
		// The emoji is outside the Basic Multilingual Plane: four bytes, two units.
		{"an astral character", "a😀b", []int{0, 1, 5, 6}, []int{0, 1, 3, 4}},
		{"a two-byte character", "é.", []int{0, 2, 3}, []int{0, 1, 2}},
		// A CR LF is two bytes and two units: the offsets are into the body as stored.
		{"a CR LF body", "a\r\n\r\nb", []int{0, 1, 2, 3, 5, 6}, []int{0, 1, 2, 3, 5, 6}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for index, byteOffset := range tc.bytes {
				units, err := WriteOffset16(tc.body, byteOffset)
				if err != nil || units != tc.units[index] {
					t.Errorf("WriteOffset16(%q, %d) = %d, %v; want %d", tc.body, byteOffset, units, err, tc.units[index])
				}
				back, err := WriteByte16(tc.body, tc.units[index])
				if err != nil || back != byteOffset {
					t.Errorf("WriteByte16(%q, %d) = %d, %v; want %d", tc.body, tc.units[index], back, err, byteOffset)
				}
			}
		})
	}

	// An offset inside a character, or past either end, is refused.
	body := "a😀é"
	for _, byteOffset := range []int{2, 3, 4, 6, -1, 8} {
		if units, err := WriteOffset16(body, byteOffset); err == nil {
			t.Errorf("WriteOffset16(%q, %d) = %d, want refused", body, byteOffset, units)
		}
	}
	// Unit 2 falls between the two halves of the emoji's surrogate pair.
	for _, units := range []int{2, -1, 5} {
		if byteOffset, err := WriteByte16(body, units); err == nil {
			t.Errorf("WriteByte16(%q, %d) = %d, want refused", body, units, byteOffset)
		}
	}
	if byteOffset, err := WriteByte16(body, 4); err != nil || byteOffset != len(body) {
		t.Errorf("WriteByte16(%q, 4) = %d, %v; want the body's end, %d", body, byteOffset, err, len(body))
	}
}
