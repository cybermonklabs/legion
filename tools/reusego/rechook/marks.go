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

// set adds i. It looks before it writes, because most marks repeat one already made, and a write
// takes the cache line from every other processor that is marking.
func (b bitmap) set(i int) {
	word, bit := &b[i>>6], uint64(1)<<(i&63)
	if word.Load()&bit == 0 {
		word.Or(bit)
	}
}

// record is the declarations one test ran, by their index in the process.
type record struct {
	marks bitmap
}

// mark marks the declaration of that index, and reports whether the record has room for it: it
// has none for a package that registered after the record started.
func (r *record) mark(id int) bool {
	if id>>6 >= len(r.marks) {
		return false
	}
	r.marks.set(id)
	return true
}

func (r *record) ids() []int {
	var ids []int
	for at := range r.marks {
		ids = appendBits(ids, at*64, r.marks[at].Load())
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
