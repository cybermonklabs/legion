// Package compare holds the rules by which two copies of the code that reads and writes Markdown give
// the same answer. It takes two values of doctext.Codec and names neither.
package compare

import (
	"html"
	"iter"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SameWords reports whether a and b hold the same words in the same order, once each backslash and
// each character reference is resolved. A word ends at ASCII punctuation and at ASCII space. So a line
// that no reader makes a block of, such as a link definition that nothing uses, cannot get lost.
func SameWords(a, b string) bool { return slices.Equal(words(a), words(b)) }

// AddsAMark reports whether editor has a punctuation mark with no counterpart in pmdoc, in order. Both
// hold the same words. One mark is free: the backslash before a character that pmdoc writes as a
// character reference.
func AddsAMark(pmdoc, editor string) bool {
	next, stop := iter.Pull(signs(pmdoc))
	defer stop()
	for written := range signs(editor) {
		for {
			counterpart, ok := next()
			if !ok {
				return true
			}
			if counterpart.character == written.character && counterpart.form >= written.form {
				break
			}
		}
	}
	return false
}

type form uint8

const (
	plain form = iota
	escaped
	reference
)

type sign struct {
	character rune
	form      form
}

func words(text string) []string {
	return strings.FieldsFunc(resolved(text), func(character rune) bool {
		return isPunctuation(character) || isSpace(character)
	})
}

func resolved(text string) string {
	var out strings.Builder
	for at := 0; at < len(text); {
		characters, _, width := readSign(text[at:])
		out.WriteString(characters)
		at += width
	}
	return out.String()
}

func signs(text string) iter.Seq[sign] {
	return func(yield func(sign) bool) {
		for at := 0; at < len(text); {
			characters, form, width := readSign(text[at:])
			at += width
			for _, character := range characters {
				if form == plain && isSpace(character) {
					continue
				}
				if !yield(sign{character, form}) {
					return
				}
			}
		}
	}
}

var characterReference = regexp.MustCompile(`^&(?:#([0-9]{1,7})|#[xX]([0-9a-fA-F]{1,6})|[a-zA-Z][a-zA-Z0-9]*);`)

func readSign(text string) (characters string, form form, width int) {
	if text[0] == '\\' && len(text) > 1 && isPunctuation(rune(text[1])) {
		return text[1:2], escaped, 2
	}
	if text[0] == '&' {
		if found := characterReference.FindStringSubmatch(text); found != nil {
			if characters, ok := referredTo(found[0], found[1], found[2]); ok {
				return characters, reference, len(found[0])
			}
		}
	}
	_, width = utf8.DecodeRuneInString(text)
	return text[:width], plain, width
}

func referredTo(whole, decimal, hexadecimal string) (string, bool) {
	digits, base := decimal, 10
	if hexadecimal != "" {
		digits, base = hexadecimal, 16
	}
	if digits != "" {
		code, err := strconv.ParseInt(digits, base, 32)
		if err != nil || code == 0 || !utf8.ValidRune(rune(code)) {
			return string(utf8.RuneError), true
		}
		return string(rune(code)), true
	}
	characters := html.UnescapeString(whole)
	if strings.HasSuffix(characters, ";") && whole != "&semi;" {
		return "", false
	}
	return characters, true
}

func isPunctuation(character rune) bool {
	return character < utf8.RuneSelf && (unicode.IsPunct(character) || unicode.IsSymbol(character))
}

func isSpace(character rune) bool {
	return character < utf8.RuneSelf && unicode.IsSpace(character)
}
