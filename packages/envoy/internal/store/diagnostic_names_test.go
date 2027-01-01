package store

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
)

func TestDiagnosticName(t *testing.T) {
	t.Parallel()
	block := "0123456789abcdef"
	for _, row := range []struct {
		name  string
		input string
		kept  string
	}{
		{name: "empty"},
		{name: "127 bytes remain complete", input: strings.Repeat(block, 7) + block[:15], kept: strings.Repeat(block, 7) + block[:15]},
		{name: "128 bytes remain complete", input: strings.Repeat(block, 8), kept: strings.Repeat(block, 8)},
		{name: "129 bytes keep 128", input: strings.Repeat(block, 8) + "x", kept: strings.Repeat(block, 8)},
		{name: "a rune cut at byte 128 is left out", input: strings.Repeat(block, 7) + block[:15] + "éz", kept: strings.Repeat(block, 7) + block[:15]},
		{name: "a rune ending at byte 128 is kept", input: strings.Repeat(block, 7) + block[:14] + "éz", kept: strings.Repeat(block, 7) + block[:14] + "é"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := DiagnosticName(row.input)
			if !utf8.ValidString(got) {
				t.Errorf("the diagnostic is not valid UTF-8: %q", got)
			}
			if row.kept == row.input {
				if got != row.input {
					t.Errorf("DiagnosticName(%d bytes) = %q, want the name whole", len(row.input), got)
				}
				return
			}
			if !strings.HasPrefix(got, row.kept) || strings.HasPrefix(got, row.input[:len(row.kept)+1]) {
				t.Errorf("DiagnosticName(%d bytes) = %q, want exactly its first %d bytes of the name", len(row.input), got, len(row.kept))
			}
			if rest := got[len(row.kept):]; !strings.Contains(rest, strconv.Itoa(len(row.input))) {
				t.Errorf("DiagnosticName(%d bytes) = %q, want the original byte count after the kept text", len(row.input), got)
			}
		})
	}
}

func TestADiagnosticNameIsMaskedBeforeItIsCut(t *testing.T) {
	t.Parallel()
	upToTheMark := strings.Repeat("a", diagnosticNameBytes-len(" "+credentialform.Mark)) + " "
	if got, want := DiagnosticName(upToTheMark+credentialformtest.Planteds(t)[0].Text), upToTheMark+credentialform.Mark; got != want {
		t.Errorf("DiagnosticName of a credential across the cut = %q, want %q", got, want)
	}
}

func TestDiagnosticNames(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("0123456789abcdef", 8)
	for _, row := range []struct {
		name          string
		input         []string
		listed        []string
		omitted       int
		absent        []string
		originalBytes []int
	}{
		{name: "empty"},
		{name: "complete UTF-8 names", input: []string{"alpha", "βeta"}, listed: []string{"alpha", "βeta"}},
		{
			name:          "an oversized element is bounded before joining",
			input:         []string{long + "x", "tail"},
			listed:        []string{long, "tail"},
			absent:        []string{long + "x"},
			originalBytes: []int{129},
		},
		{
			name:   "511 aggregate bytes keep every name",
			input:  []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128), strings.Repeat("d", 121)},
			listed: []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128), strings.Repeat("d", 121)},
		},
		{
			name:   "512 aggregate bytes keep every name",
			input:  []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128), strings.Repeat("d", 122)},
			listed: []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128), strings.Repeat("d", 122)},
		},
		{
			name:    "513 aggregate bytes leave out the last name",
			input:   []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128), strings.Repeat("d", 123)},
			listed:  []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128)},
			omitted: 1,
			absent:  []string{strings.Repeat("d", 123)},
		},
		{
			name:    "every omitted name is counted",
			input:   []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128), strings.Repeat("d", 128), "tail", "last"},
			listed:  []string{strings.Repeat("a", 128), strings.Repeat("b", 128), strings.Repeat("c", 128)},
			omitted: 3,
			absent:  []string{strings.Repeat("d", 128), "tail", "last"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := DiagnosticNames(row.input)
			if !utf8.ValidString(got) {
				t.Errorf("the diagnostic list is not valid UTF-8: %q", got)
			}
			if len(row.listed) == 0 {
				if got != "" {
					t.Errorf("DiagnosticNames(%q) = %q, want nothing", row.input, got)
				}
				return
			}
			end := 0
			for _, listed := range row.listed {
				at := strings.Index(got[end:], listed)
				if at < 0 {
					t.Fatalf("DiagnosticNames() = %q, want %q after byte %d", got, listed, end)
				}
				end += at + len(listed)
			}
			if end > 512 {
				t.Errorf("the listed names end at byte %d of %q, want at most 512", end, got)
			}
			for _, absent := range row.absent {
				if strings.Contains(got, absent) {
					t.Errorf("DiagnosticNames() = %q, want %q left out", got, absent)
				}
			}
			for _, count := range row.originalBytes {
				if !strings.Contains(got, strconv.Itoa(count)) {
					t.Errorf("DiagnosticNames() = %q, want the cut name's original %d bytes", got, count)
				}
			}
			rest := got[end:]
			if row.omitted == 0 && strings.ContainsAny(rest, "0123456789") {
				t.Errorf("DiagnosticNames() = %q, want no omitted count after the last name", got)
			}
			if row.omitted > 0 && !strings.Contains(rest, strconv.Itoa(row.omitted)) {
				t.Errorf("DiagnosticNames() = %q, want %d omitted names counted after the last name", got, row.omitted)
			}
		})
	}
}
