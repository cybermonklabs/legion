package owned_test

import "github.com/sjawhar/envoy/internal/dispatch/text"

func independent() {
	_ = text.HeadRunes("test text", 8)
}
