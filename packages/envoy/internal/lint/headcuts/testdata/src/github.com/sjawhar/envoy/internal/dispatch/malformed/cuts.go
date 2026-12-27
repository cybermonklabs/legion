package malformed

import "github.com/sjawhar/envoy/internal/dispatch/text"

func unlisted() {
	_ = text.HeadRunes("reader text", 8)
}
