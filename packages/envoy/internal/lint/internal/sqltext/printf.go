package sqltext

import (
	"strings"
	"unicode/utf8"
)

// Printf reads the directives of one printf format in order, as package fmt reads them, so the
// rules that read a statement a formatting function of fmt builds agree on the argument each verb
// takes: arguments are counted from 0 after the format, each verb takes the next one, an explicit
// [n] makes the next star or verb take the nth argument, and a * width or precision takes an
// argument of its own. An index fmt marks BADINDEX makes the directive bad: one that is not a
// number in fmt's range ([x], [-1], [+1], [], [0], or past fmt's bound), a [ with no ] after it,
// one past the argument count when the count is known, and an index before a width in digits or
// before a precision (%[3]2d, %[3].2d). The reading moves past an index as fmt's does, through the
// first ] after the [, or past the [ alone where no ] follows it or fewer than three bytes remain.
// An index that is not a good number, or with the count known is past the last argument, leaves the
// next argument where it was; a good index in range before a width in digits or a precision still
// moves the next argument to it, as fmt does. A bad directive's verb takes no argument (-1).
//
// Its zero value reads a format from its start with the argument count unknown: no index is refused
// for exceeding an argument count, and a star or a verb always takes the next argument. NewPrintf
// starts a Printf with a known argument count, where an index past the last argument is bad, a star
// takes an argument only while one remains, and a verb with no argument remaining takes none. One
// Printf reads the pieces of one format in their order.
type Printf struct {
	// next is the argument the next star or verb takes.
	next int
	// known is whether arguments holds the number of arguments the call passes after the format.
	known bool
	// arguments is the number of arguments after the format when known is true.
	arguments int
}

// NewPrintf starts a Printf for a call that passes arguments after the format, as distinct from a
// spread call (args...) whose count is unknown. A negative count is read as zero.
func NewPrintf(arguments int) Printf {
	return Printf{known: true, arguments: max(arguments, 0)}
}

// Directive reads the directive of the format that starts at text[at], a '%', and moves the
// reading past it: the verb that ends it, where the text after it starts, and the argument the
// verb takes: -1 for %%, which takes none, and for the verb of a bad directive; when the argument
// count is known and no argument remains for a good directive (fmt's MISSING), the count itself,
// which names no argument, and the next argument stays there. Where text ends before a verb
// (fmt's NOVERB), verb is 0, end is the text's length, and the directive takes no argument (-1),
// though a star in it has taken one.
func (p *Printf) Directive(text string, at int) (verb rune, end, argument int) {
	i := at + 1
	// good is fmt's goodArgNum: whether the directive's verb takes an argument.
	good := true
	// index reads an explicit index [n] at i as fmt's argNumber does: it moves the reading past
	// it, makes argument n-1 the next where n is digits and in range (at least 1, and at most the
	// argument count when known), marks the directive bad where it is not, and answers whether n
	// is digits, which fmt takes as an index read.
	index := func() bool {
		if i >= len(text) || text[i] != '[' {
			return false
		}
		n, size, ok := argumentIndex(text[i:])
		i += size
		if ok && n >= 0 && (!p.known || n < p.arguments) {
			p.next = n
		} else {
			good = false
		}
		return ok
	}
	// star reads a * width or precision at i, which takes the next argument while one remains
	// (fmt's intFromArg), and answers whether there is one.
	star := func() bool {
		if i >= len(text) || text[i] != '*' {
			return false
		}
		i++
		if !p.known || p.next < p.arguments {
			p.next++
		}
		return true
	}
	for i < len(text) && strings.IndexByte("#0+- ", text[i]) >= 0 {
		i++
	}
	afterIndex := index()
	if star() {
		afterIndex = false
	} else {
		var width bool
		_, width, i = number(text, i, len(text))
		if afterIndex && width { // %[3]2d
			good = false
		}
	}
	// fmt reads a dot as a precision only where a byte follows it; a dot that ends the text is the verb.
	if i+1 < len(text) && text[i] == '.' {
		i++
		if afterIndex { // %[3].2d
			good = false
		}
		afterIndex = index()
		if star() {
			afterIndex = false
		} else {
			_, _, i = number(text, i, len(text))
		}
	}
	if !afterIndex {
		index()
	}
	if i >= len(text) {
		return 0, i, -1
	}
	verb, size := utf8.DecodeRuneInString(text[i:])
	if verb == '%' || !good {
		return verb, i + size, -1
	}
	argument = p.next
	if !p.known || p.next < p.arguments {
		p.next++
	}
	return verb, i + size, argument
}

// argumentIndex reads the explicit index [n] that starts text as fmt's parseArgNumber does: the
// argument n names, counted from 0, so -1 for [0]; how far the reading moves, through the first ]
// where there is one, and past the [ alone where there is none or text is shorter than [n]; and
// whether n is digits.
func argumentIndex(text string) (index, size int, ok bool) {
	closing := strings.IndexByte(text, ']')
	if len(text) < 3 || closing < 0 {
		return 0, 1, false
	}
	n, ok, after := number(text, 1, closing)
	if !ok || after != closing {
		return 0, closing + 1, false
	}
	return n - 1, closing + 1, true
}

// number reads the decimal digits of text[start:end] from start as fmt's parsenum does: their
// value, whether there is a digit, and where the digits end. A number past fmt's bound, a
// million, reads as no number that ends at end.
func number(text string, start, end int) (n int, isNumber bool, after int) {
	if start >= end {
		return 0, false, end
	}
	for after = start; after < end && '0' <= text[after] && text[after] <= '9'; after++ {
		if n > 1_000_000 {
			return 0, false, end
		}
		n = n*10 + int(text[after]-'0')
		isNumber = true
	}
	return n, isNumber, after
}
