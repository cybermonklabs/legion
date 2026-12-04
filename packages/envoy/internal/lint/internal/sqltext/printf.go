package sqltext

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Printf reads the directives of one printf format in order, as package fmt reads them, so the
// rules that read a statement a formatting function of fmt builds agree on the argument each verb
// takes: arguments are counted from 0 after the format, each verb takes the next one, an explicit
// [n] makes the next star or verb take argument n, and a * width or precision takes an argument
// of its own. Its zero value reads a format from its start; one Printf reads the pieces of one
// format in their order.
type Printf struct {
	// next is the argument the next star or verb takes.
	next int
}

// Directive reads the directive of the format that starts at text[at], a '%', and moves the
// reading past it: the verb that ends it, where the text after it starts, and the argument the
// verb takes; -1 for %%, which takes none. Where text ends before a verb, verb is 0 and it takes
// an argument as a verb would.
func (p *Printf) Directive(text string, at int) (verb rune, end, argument int) {
	i := at + 1
	index := func() {
		if i < len(text) && text[i] == '[' {
			if closing := strings.IndexByte(text[i:], ']'); closing > 0 {
				if n, err := strconv.Atoi(text[i+1 : i+closing]); err == nil {
					p.next = n - 1
				}
				i += closing + 1
			}
		}
	}
	number := func() {
		if i < len(text) && text[i] == '*' {
			p.next++
			i++
			return
		}
		for i < len(text) && '0' <= text[i] && text[i] <= '9' {
			i++
		}
	}
	for i < len(text) && strings.IndexByte("+-# 0", text[i]) >= 0 {
		i++
	}
	index()
	number()
	if i < len(text) && text[i] == '.' {
		i++
		index()
		number()
	}
	index()
	verb, size := rune(0), 0
	if i < len(text) {
		verb, size = utf8.DecodeRuneInString(text[i:])
	}
	if verb == '%' {
		return verb, i + size, -1
	}
	argument = p.next
	p.next++
	return verb, i + size, argument
}
