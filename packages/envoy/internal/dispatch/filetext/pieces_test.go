package filetext_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/filetext"
)

const kib = 1 << 10

// TestPiecesHoldEveryCharacterOfALongTextWithinTheirBounds: whatever the characters of a text and wherever they fall at
// the limits, its pieces are whole characters of at most 32 KiB, each repeats 1 to 2 KiB of the one before it, and the
// pieces of the first part are exactly its first 64 KiB, cut back to a whole character.
func TestPiecesHoldEveryCharacterOfALongTextWithinTheirBounds(t *testing.T) {
	t.Parallel()
	texts := map[string]string{
		"a log":             strings.Repeat("2027-01-02T04:16:00Z error disk full on /dev/sda1\n", 1<<20/50),
		"minified JSON":     "[" + strings.Repeat(`{"key":"value","n":1234},`, 8000) + "0]",
		"one word":          strings.Repeat("x", 200*kib),
		"one byte too many": strings.Repeat("ab ", 1<<16/3) + "ab",
	}
	for shift := range 4 {
		texts[fmt.Sprintf("2-byte characters, shifted by %d", shift)] = strings.Repeat("x", shift) + strings.Repeat("é", 100*kib)
		texts[fmt.Sprintf("3-byte characters, shifted by %d", shift)] = strings.Repeat("x", shift) + strings.Repeat("東", 70*kib)
		texts[fmt.Sprintf("4-byte characters, shifted by %d", shift)] = strings.Repeat("x", shift) + strings.Repeat("🙂", 50*kib)
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			characters := []rune(text)
			pieces := filetext.Pieces(text)
			if len(pieces) < 2 {
				t.Fatalf("a text of %d bytes has %d pieces", len(text), len(pieces))
			}
			var firstPart strings.Builder
			next := 1
			for i, piece := range pieces {
				if len(piece.Text) > 32*kib || !utf8.ValidString(piece.Text) {
					t.Fatalf("piece %d holds %d bytes, valid UTF-8 %v", i, len(piece.Text), utf8.ValidString(piece.Text))
				}
				if got := string(characters[piece.First-1 : piece.First-1+piece.Characters]); got != piece.Text {
					t.Fatalf("piece %d is not the %d characters of the text from %d on", i, piece.Characters, piece.First)
				}
				repeated := string(characters[piece.First-1 : next-1])
				if i == 0 && piece.First != 1 {
					t.Fatalf("the first piece starts at character %d", piece.First)
				}
				if i > 0 && (len(repeated) < kib || len(repeated) > 2*kib+utf8.UTFMax) {
					t.Fatalf("piece %d repeats %d bytes of the one before it", i, len(repeated))
				}
				if piece.InFirstPart {
					if i > 0 && !pieces[i-1].InFirstPart {
						t.Fatalf("piece %d of the first part stands behind a later one", i)
					}
					firstPart.WriteString(piece.Text[len(repeated):])
				}
				next = piece.First + piece.Characters
			}
			if next != len(characters)+1 {
				t.Fatalf("the pieces end before character %d of %d", next, len(characters))
			}
			if got := firstPart.String(); !strings.HasPrefix(text, got) || len(got) > filetext.FirstPart || len(got) <= filetext.FirstPart-utf8.UTFMax {
				t.Fatalf("the pieces of the first part hold %d bytes, want the first %d cut back to a whole character", len(got), filetext.FirstPart)
			}
			if pieces[len(pieces)-1].InFirstPart {
				t.Fatal("no piece stands behind the first part")
			}
		})
	}
}

// TestATextOfOneFirstPartHasNoPieces: the results read such a text whole.
func TestATextOfOneFirstPartHasNoPieces(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "short", strings.Repeat("words ", filetext.FirstPart/6), strings.Repeat("x", filetext.FirstPart)} {
		if pieces := filetext.Pieces(text); len(pieces) != 0 {
			t.Errorf("a text of %d bytes has %d pieces", len(text), len(pieces))
		}
	}
}

// TestAPhraseAcrossACutStandsWholeInAPiece: three words in a row stand in one piece wherever the text is cut, also at the
// end of the first part, which cuts a word in two. Every other cut and every start stand between words.
func TestAPhraseAcrossACutStandsWholeInAPiece(t *testing.T) {
	t.Parallel()
	words := make([]string, 30_000)
	for i := range words {
		words[i] = fmt.Sprintf("word%05d", i)
	}
	text := strings.Join(words, " ")
	pieces := filetext.Pieces(text)
	whole := map[string]bool{}
	for i, piece := range pieces {
		endsFirstPart := piece.InFirstPart && !pieces[i+1].InFirstPart
		if !strings.HasPrefix(piece.Text, "word") || !endsFirstPart && i < len(pieces)-1 && !strings.HasSuffix(piece.Text, " ") {
			t.Errorf("piece %d is %q to %q, want it to start and end between words", i, piece.Text[:12], tail(piece.Text))
		}
		held := strings.Fields(piece.Text)
		for j := range len(held) - 2 {
			whole[strings.Join(held[j:j+3], " ")] = true
		}
	}
	for i := range len(words) - 2 {
		if phrase := strings.Join(words[i:i+3], " "); !whole[phrase] {
			t.Errorf("%q stands whole in no piece", phrase)
		}
	}
	cut := text[:filetext.FirstPart]
	split := words[filetext.FirstPart/len("word00000 ")]
	if strings.HasSuffix(cut, " ") || strings.HasSuffix(cut, split) {
		t.Fatalf("the first part ends with %q, so no word crosses its end", tail(cut))
	}
	for i, piece := range pieces {
		if piece.InFirstPart && strings.Contains(piece.Text, split) {
			t.Errorf("piece %d of the first part holds %s, which the first part cuts in two", i, split)
		}
	}
}

// TestPiecesAreCutBetweenWords: a piece ends, and the next one starts, behind white space, else behind a character that
// stands in no word, path or address, else at any character. White space further back than 2 KiB does not end a piece, so
// no piece is short.
func TestPiecesAreCutBetweenWords(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mark string
		at, want   int
	}{
		{"white space", " ", 10, 9},
		{"white space before a nearer sign", ` a,"`, 10, 9},
		{"signs", `"a":1,b`, 10, 4},
		{"a path and an address", "/a.b_c-d@e:f", 14, 0},
		{"3-byte letters", "東東東東", 10, 1},
	} {
		end := strings.Repeat("x", 32*kib-row.at) + row.mark + strings.Repeat("x", 100*kib)
		if got := len(filetext.Pieces(end)[0].Text); got != 32*kib-row.want {
			t.Errorf("%s: the first piece ends at byte %d, want %d", row.name, got, 32*kib-row.want)
		}
		start := strings.Repeat("x", 31*kib-row.at) + row.mark + strings.Repeat("x", kib-1+row.at-len(row.mark)) + " " + strings.Repeat("x", 100*kib)
		if got := len(string([]rune(start)[:filetext.Pieces(start)[1].First-1])); got != 31*kib-row.want {
			t.Errorf("%s: the second piece starts at byte %d, want %d", row.name, got, 31*kib-row.want)
		}
	}
	for before, want := range map[int]int{30*kib + 10: 30*kib + 11, 30*kib - 10: 32 * kib} {
		text := strings.Repeat("x", before) + " " + strings.Repeat("x", 100*kib)
		if got := len(filetext.Pieces(text)[0].Text); got != want {
			t.Errorf("with white space behind %d bytes the first piece holds %d, want %d", before, got, want)
		}
	}
}
