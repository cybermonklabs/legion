package invalid

import "github.com/sjawhar/envoy/internal/dispatch/text"

func valid() { _ = text.HeadRunes("diagnostic", 8) }

func stale() {}

func unlisted() {
	_ = text.HeadRunes("reader text", 8)
}

type first struct{}
type second struct{}

func (first) same() {
	_ = text.HeadRunes("first reader", 8)
}

func (second) same() {}
