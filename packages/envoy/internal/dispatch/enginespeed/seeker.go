package main

import "strings"

// seeker looks for letters in one text. Once many were looked for, it keeps an index of the text, so
// that it does not read the whole text for each of them.
type seeker struct {
	text  string
	asked int
	index *grams
}

const (
	// plainly is how many letters are looked for before the index is made.
	plainly = 16
	// gram is how many bytes the index knows a place by.
	gram = shortest
	// buckets is the number of bits of a bucket's number.
	buckets = 14
	// rarest is how many bytes of the letters are tried for the gram with the fewest places.
	rarest = 48
)

// grams is the index of a text: for each bucket of a gram its first place and how many it has, and for
// each place the next one of its bucket. Places count from one.
type grams struct {
	first, count [1 << buckets]int32
	next         []int32
}

func seekerOf(text string) *seeker { return &seeker{text: text} }

func bucketOf(text string, at int) uint64 {
	key := uint64(text[at]) | uint64(text[at+1])<<8 | uint64(text[at+2])<<16 | uint64(text[at+3])<<24 | uint64(text[at+4])<<32
	return key * 0x9e3779b97f4a7c15 >> (64 - buckets)
}

func gramsOf(text string) *grams {
	out := &grams{next: make([]int32, len(text))}
	for at := len(text) - gram; at >= 0; at-- {
		bucket := bucketOf(text, at)
		out.next[at] = out.first[bucket]
		out.first[bucket] = int32(at + 1)
		out.count[bucket]++
	}
	return out
}

// once gives the first place of the letters, and whether they stand in the text only there.
func (s *seeker) once(letters string) (int, bool) {
	if s.asked++; s.asked <= plainly || len(letters) < gram {
		return once(s.text, letters)
	}
	if s.index == nil {
		s.index = gramsOf(s.text)
	}
	by, bucket := 0, bucketOf(letters, 0)
	for at := 1; at <= min(len(letters)-gram, rarest); at++ {
		if next := bucketOf(letters, at); s.index.count[next] < s.index.count[bucket] {
			by, bucket = at, next
		}
	}
	found := -1
	for place := s.index.first[bucket]; place > 0; place = s.index.next[place-1] {
		at := int(place) - 1 - by
		if at < 0 || !strings.HasPrefix(s.text[at:], letters) {
			continue
		}
		if found >= 0 {
			return found, false
		}
		found = at
	}
	return found, found >= 0
}

func (s *seeker) holds(letters string) bool {
	at, _ := s.once(letters)
	return at >= 0
}

// places turns places of a text from units of UTF-16 into bytes and back. Places that come in their
// order are counted from the last one.
type places struct {
	text     string
	ascii    bool
	at, unit int
}

func placesOf(text string) *places { return &places{text: text, ascii: isASCII(text)} }

func (p *places) byteOf(unit int) int {
	if p.ascii {
		return unit
	}
	if unit < p.unit {
		p.at, p.unit = 0, 0
	}
	p.unitAt(p.at + byteOf(p.text[p.at:], unit-p.unit))
	return p.at
}

func (p *places) unitAt(at int) int {
	if p.ascii {
		return at
	}
	if at < p.at {
		p.at, p.unit = 0, 0
	}
	p.at, p.unit = at, p.unit+units(p.text[p.at:at])
	return p.unit
}
