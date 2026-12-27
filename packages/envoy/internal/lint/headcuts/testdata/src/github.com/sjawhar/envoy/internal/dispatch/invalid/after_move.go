package invalid

import "github.com/sjawhar/envoy/internal/dispatch/text"

func moved() {
	_ = text.HeadRunes("reader text", 8)
}
