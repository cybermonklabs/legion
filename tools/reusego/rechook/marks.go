package rechook

import (
	"encoding/base64"
	"encoding/binary"
	"sync/atomic"
)

// bitmap is a set of small integers that any number of goroutines add to at once.
type bitmap []atomic.Uint64

func newBitmap(n int) bitmap {
	return make(bitmap, words(n))
}

func words(n int) int {
	return (n + 63) / 64
}

// set adds i and reports whether it was not there. It looks before it writes, because most marks
// repeat one already made, and a write takes the cache line from every other processor that is
// marking.
func (b bitmap) set(i int) bool {
	word, bit := &b[i>>6], uint64(1)<<(i&63)
	if word.Load()&bit != 0 {
		return false
	}
	return word.Or(bit)&bit == 0
}

// record is the declarations one test ran, by their index in the process, and the test's place in
// the tree of the process's tests.
//
// marks are what the test itself ran, and below what the tests under it ran, which are kept apart
// because a subtest's line holds its ancestors' marks and must not hold its siblings'. The lock of
// raw guards below. up is the record of the test around this one. parts are the test's name, one
// for each test above it and its own last, and path is the package the test belongs to. name is
// the whole name the testing package gives the test, which tells a child's own part from its
// parent's name. created is how many goroutines the process had started as the record opened.
type record struct {
	marks   bitmap
	below   []uint64
	up      *record
	parts   []string
	path    string
	name    string
	created uint64
}

// mark marks the declaration of that index, and reports whether the record has room for it: it
// has none for a package that registered after the record started. No rewritten package does: each
// registers in a package variable's initializer, and Go runs those before any test.
func (r *record) mark(id int) bool {
	if id>>6 >= len(r.marks) {
		return false
	}
	r.marks.set(id)
	return true
}

// absorb adds what a test under this one ran, itself and through the tests under it, and returns
// the declarations this record has no room for, which belong to packages that registered after it
// started. A parent's line holds what its subtree ran because its result follows the subtree's:
// the testing package fails a test whose subtest failed.
func (r *record) absorb(child *record) []int {
	if r.below == nil {
		r.below = make([]uint64, len(r.marks))
	}
	var over []int
	for at := range child.marks {
		word := child.marks[at].Load()
		if child.below != nil {
			word |= child.below[at]
		}
		if at < len(r.below) {
			r.below[at] |= word
		} else {
			over = appendBits(over, at*64, word)
		}
	}
	return over
}

// own are the declarations the test itself ran.
func (r *record) own() []int {
	var ids []int
	for at := range r.marks {
		ids = appendBits(ids, at*64, r.marks[at].Load())
	}
	return ids
}

// ids are the declarations of the record's line: what the test ran, what the tests under it ran,
// and what each test above it ran itself. An ancestor's marks are the call that registered the
// test, the declaration its body is written in and the set-up it runs on. No ancestor is newer,
// so none has a word this record lacks.
func (r *record) ids() []int {
	var ids []int
	for at := range r.marks {
		word := r.marks[at].Load()
		if r.below != nil {
			word |= r.below[at]
		}
		for up := r.up; up != nil; up = up.up {
			if at < len(up.marks) {
				word |= up.marks[at].Load()
			}
		}
		ids = appendBits(ids, at*64, word)
	}
	return ids
}

// takeUnheld appends the package's declarations that ran where no record was held and that no
// earlier call appended.
func (p *Pkg) takeUnheld(ids []int) []int {
	for at := range p.unheld {
		word := p.unheld[at].Load()
		ids = appendBits(ids, p.base+at*64, word&^p.reported[at])
		p.reported[at] = word
	}
	return ids
}

// appendBits appends the number of each bit word sets, in rising order, its lowest bit being
// first.
func appendBits(ids []int, first int, word uint64) []int {
	for ; word != 0; word, first = word>>1, first+1 {
		if word&1 != 0 {
			ids = append(ids, first)
		}
	}
	return ids
}

// encodeIDs renders rising indices as base64 of unsigned varints, each the difference from the
// index before it and the first the index itself.
func encodeIDs(ids []int) string {
	var data []byte
	last := 0
	for _, id := range ids {
		data = binary.AppendUvarint(data, uint64(id-last))
		last = id
	}
	return base64.StdEncoding.EncodeToString(data)
}
