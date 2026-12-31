//go:build testhooks

package pmdoc

import (
	"bytes"
	"errors"
	"runtime"
	"strings"
	"testing"
)

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestAnAmbiguousQuoteReadsTheTextOnceForAllItsPlaces(t *testing.T) {
	const runes = 4_096
	doc, err := Parse(strings.Repeat("a", runes))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	before := findWork.Load()
	_, err = NewQuoteFinder(doc).Find("a", nil, nil)
	var ambiguous *ErrTargetAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != runes {
		t.Fatalf("a letter that the text holds %d times answers %v, want each place", runes, err)
	}
	if read := findWork.Load() - before; read != runes-41 {
		t.Errorf("the walk to the places' surroundings read %d bytes, want the %d before the last one's", read, runes-41)
	}
}

//nolint:paralleltest // it reads the process total of findWork, which a parallel test's quotes would add to.
func TestAMarkedQuoteInARepeatedTextIsNotCheckedRuneByRune(t *testing.T) {
	const runes = 4_096
	for _, row := range []struct {
		name          string
		marks, quoted []byte
		matches       int
		words         uint64
	}{
		{"a bold quote of a bold text", []byte{2}, []byte{2}, runes/2 + 1, 0},
		{"a quote with no mark", []byte{0}, nil, runes/2 + 1, 0},
		{"every second rune bold in both", []byte{2, 0}, []byte{2, 0}, runes/4 + 1, runes/2/64 + 2},
		{"a bold quote of a text that is bold up to its last rune", append(bytes.Repeat([]byte{2}, runes-1), 0), []byte{2}, runes / 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			flat, quote := markedText(strings.Repeat("a", runes), row.marks), markedText(strings.Repeat("a", runes/2), row.quoted)
			before := findWork.Load()
			if matches := len(normalizedMarkdownQuoteMatches(flat, &quote)); matches != row.matches {
				t.Fatalf("the quote matches %d times, want %d", matches, row.matches)
			}
			if words, most := findWork.Load()-before, (runes/2+1)*row.words; words > most {
				t.Errorf("the marks took %d words of the text, want at most %d for each of %d places", words, row.words, runes/2+1)
			}
		})
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestAQuoteWithALongSpaceIsReadOnceForAllItsPlaces(t *testing.T) {
	const paragraphs, spaces = 1_024, 16_384
	doc := parseFixture(t, strings.Repeat("x y\n\n", paragraphs))
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatal(err)
	}
	valid = valid.ForEdits()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err = valid.QuoteFinder().Find("x"+strings.Repeat(" ", spaces)+"y", nil, nil)
	runtime.ReadMemStats(&after)
	var ambiguous *ErrTargetAmbiguous
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != paragraphs {
		t.Fatalf("a quote that %d paragraphs hold answers %v, want each place", paragraphs, err)
	}
	if allocated, most := after.TotalAlloc-before.TotalAlloc, uint64(paragraphs*spaces); allocated > most {
		t.Errorf("the search allocated %d bytes, want at most %d: a byte for each space of the quote at each place", allocated, most)
	}
}
