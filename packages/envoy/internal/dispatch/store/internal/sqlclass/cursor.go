package sqlclass

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func (r *reader) declareCursor(depth int) {
	if !r.takeIdentifier() {
		r.wrote = true
		return
	}
	for r.takeCursorOption() {
	}
	if !r.take("cursor") {
		r.wrote = true
		return
	}
	if r.word(r.t, "without") && r.word(r.next, "hold") {
		r.advance()
		r.advance()
	}
	if !r.take("for") || r.t.Kind != pgmigrate.TokenOpen && !r.word(r.t, "select") && !r.word(r.t, "with") && !r.word(r.t, "values") {
		r.wrote = true
		return
	}
	r.statement(depth)
}

func (r *reader) takeCursorOption() bool {
	if r.word(r.t, "no") && r.word(r.next, "scroll") {
		r.advance()
	}
	return r.take("binary") || r.take("insensitive") || r.take("asensitive") || r.take("scroll")
}

func (r *reader) fetchCursor(depth int) {
	switch {
	case r.take("absolute"), r.take("relative"):
		if !r.takeCount() {
			r.wrote = true
			return
		}
	case r.take("forward"), r.take("backward"):
		if !r.take("all") {
			r.takeCount()
		}
	case r.take("next"), r.take("prior"), r.take("first"), r.take("last"), r.take("all"):
	default:
		r.takeCount()
	}
	if !r.take("from") {
		r.take("in")
	}
	if !r.takeIdentifier() || !r.atEnd(depth) {
		r.wrote = true
	}
}

func (r *reader) closeCursor(depth int) {
	if !r.takeIdentifier() || !r.atEnd(depth) {
		r.wrote = true
	}
}

func (r *reader) takeIdentifier() bool {
	if !identifier(r.t) {
		return false
	}
	r.advance()
	return true
}

func (r *reader) takeCount() bool {
	signed := r.text(r.t) == "-" || r.text(r.t) == "+"
	if signed {
		r.advance()
	}
	if count := r.text(r.t); count == "" || strings.Trim(count, "0123456789") != "" {
		r.wrote = r.wrote || signed
		return false
	}
	r.advance()
	return true
}
