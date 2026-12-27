package omitted // want "headcuts: headcuts_exemptions.go is outside the typed Go build"

import "github.com/sjawhar/envoy/internal/dispatch/text"

func unlisted() {
	_ = text.HeadRunes("reader text", 8) // want "headcuts: omitted/cuts.go unlisted cuts Dispatch text with text.HeadRunes"
}
