package rechook

import (
	"encoding/base64"
	"encoding/binary"
	"sync/atomic"
)

type bitmap []atomic.Uint64

func newBitmap(n int) bitmap {
	return make(bitmap, words(n))
}

func words(n int) int {
	return (n + 63) / 64
}

func (b bitmap) set(i int) bool {
	word, bit := &b[i>>6], uint64(1)<<(i&63)
	if word.Load()&bit != 0 {
		return false
	}
	return word.Or(bit)&bit == 0
}

type record struct {
	marks   bitmap
	below   []uint64
	up      *record
	parts   []string
	path    string
	name    string
	created uint64

	seen      seenSet
	seenBelow []Seen
}

func (r *record) mark(id int) bool {
	if id>>6 >= len(r.marks) {
		return false
	}
	r.marks.set(id)
	return true
}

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

func (r *record) own() []int {
	var ids []int
	for at := range r.marks {
		ids = appendBits(ids, at*64, r.marks[at].Load())
	}
	return ids
}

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

func (p *Pkg) takeUnheld(ids []int) []int {
	for at := range p.unheld {
		word := p.unheld[at].Load()
		ids = appendBits(ids, p.base+at*64, word&^p.reported[at])
		p.reported[at] = word
	}
	return ids
}

func appendBits(ids []int, first int, word uint64) []int {
	for ; word != 0; word, first = word>>1, first+1 {
		if word&1 != 0 {
			ids = append(ids, first)
		}
	}
	return ids
}

func encodeIDs(ids []int) string {
	var data []byte
	last := 0
	for _, id := range ids {
		data = binary.AppendUvarint(data, uint64(id-last))
		last = id
	}
	return base64.StdEncoding.EncodeToString(data)
}
