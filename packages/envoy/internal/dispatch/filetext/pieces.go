package filetext

import (
	"cmp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FirstPart is the most bytes of the first part of a file text, which is text[:FirstPart], cut back to the end of the
// last whole character. The results of a search read that part, and the list of long files finds a file by what stands
// behind it.
const FirstPart = SearchLimit

const (
	pieceBytes  = 32 << 10
	pieceRepeat = 1 << 10
	cutRoom     = 2 << 10
)

// Piece is one part of a file text. First is the number of its first character in the text, from 1 on, and Characters
// how many it holds, as PostgreSQL's substr counts them.
type Piece struct {
	First, Characters int
	InFirstPart       bool
	Text              string
}

// Pieces cuts text, which is valid UTF-8, into pieces of at most 32 KiB, and answers none for a text that its first part
// holds whole. The pieces of the first part (InFirstPart) end where it ends, also inside a word. Each other piece ends
// behind white space where its last 2 KiB have some, else behind a character there that is no letter, no digit and none
// of _-./@:, else at a whole character. Each piece but the first repeats the last 1 to 2 KiB of the one before it, from
// behind such a place on, so a phrase of up to 1 KiB that a cut divides, or a word, stands whole in one of the two.
// PostgreSQL's words of a longer text would lose their places, which it counts up to 16,383.
func Pieces(text string) []Piece {
	if len(text) <= FirstPart {
		return nil
	}
	var pieces []Piece
	first, counted := 1, 0
	add := func(spans []span, inFirstPart bool) {
		for _, s := range spans {
			first += utf8.RuneCountInString(text[counted:s.from])
			counted = s.from
			pieces = append(pieces, Piece{
				First: first, Characters: utf8.RuneCountInString(text[s.from:s.to]),
				InFirstPart: inFirstPart, Text: text[s.from:s.to],
			})
		}
	}
	firstPart := wholeCharacter(text, FirstPart)
	add(cut(text[:firstPart], 0), true)
	add(cut(text, repeatFrom(text, firstPart)), false)
	return pieces
}

type span struct{ from, to int }

func cut(text string, from int) []span {
	var spans []span
	for len(text)-from > pieceBytes {
		to := cutBehind(text, from+pieceBytes-cutRoom, from+pieceBytes)
		spans = append(spans, span{from, to})
		from = repeatFrom(text, to)
	}
	return append(spans, span{from, len(text)})
}

func repeatFrom(text string, to int) int {
	return cutBehind(text, to-2*pieceRepeat, to-pieceRepeat)
}

func cutBehind(text string, least, most int) int {
	end := wholeCharacter(text, most)
	behindSign := 0
	for at := end; at > least; {
		r, size := utf8.DecodeLastRuneInString(text[:at])
		if unicode.IsSpace(r) {
			return at
		}
		if behindSign == 0 && !inWord(r) {
			behindSign = at
		}
		at -= size
	}
	return cmp.Or(behindSign, end)
}

func inWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-./@:", r)
}

func wholeCharacter(text string, end int) int {
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return end
}
