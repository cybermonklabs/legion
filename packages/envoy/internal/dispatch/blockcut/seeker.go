package blockcut

import "strings"

// seeker looks for letters in one text. Once many were looked for, it keeps an index of the text, so
// that it does not read the whole text for each of them.
type seeker struct {
	text  string
	asked int
	index *grams
}

const (
	plainly = 16
	gram    = shortest
	buckets = 14
	rarest  = 48
)

// grams is the index of a text: for each bucket of a gram its first place and how many it has, and for
// each place the next one of its bucket. Places count from one.
type grams struct {
	first, count [1 << buckets]int32
	next         []int32
}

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

func (s *seeker) once(letters string) (int, bool) {
	if s.asked++; s.asked <= plainly || len(letters) < gram {
		at := strings.Index(s.text, letters)
		return at, at >= 0 && !strings.Contains(s.text[at+1:], letters)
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
