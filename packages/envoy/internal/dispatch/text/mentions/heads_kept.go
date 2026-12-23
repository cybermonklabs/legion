package mentions

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const keptHeadsBytes = 16 << 20

const keptHeadEntryBytes = 256

var keptHeads = bytelru.New[headKey, string](keptHeadsBytes)

type headKey struct {
	window     string
	truncated  bool
	cut, floor int
	ellipsis   string
	origins    string
}

func keptHead(window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) string {
	key := headKey{window: window, truncated: truncated, cut: cut, floor: floor, ellipsis: ellipsis, origins: origins.Key()}
	if head, kept := keptHeads.Get(key); kept {
		headBytes.Add(uint64(len(window)))
		return head
	}
	head := headOf(window, truncated, cut, floor, ellipsis, origins)
	key.window, head = strings.Clone(window), strings.Clone(head)
	keptHeads.PutSize(key, head, int64(len(key.window)+len(head)+len(key.ellipsis)+len(key.origins)+keptHeadEntryBytes))
	return head
}
