package api

import (
	"iter"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/plantranges"
)

// rangedKey is the key judgeCommentWrite hands on, read through ranges over values of iter.Seq, a
// type another module declares, each of which runs what its value holds: the iterator
// strings.SplitSeq answers, here and through plantranges.CountParts' parameter, which writes
// nothing, and removals' literal, an iterator of the module that removes a file, a write.
func rangedKey(key string) string {
	if plantranges.CountParts(strings.SplitSeq(key, ",")) > 1 {
		return key
	}
	for part := range strings.SplitSeq(key, "/") {
		key = part
	}
	for range removals(key) {
	}
	return key
}

func removals(names ...string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, name := range names {
			os.Remove(name)
			if !yield(name) {
				return
			}
		}
	}
}
