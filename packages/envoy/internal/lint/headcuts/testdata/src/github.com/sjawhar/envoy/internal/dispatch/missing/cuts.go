package missing

import "github.com/sjawhar/envoy/internal/dispatch/text"

//headcuts:exempt ["cuts.go", "unlisted", "Directives outside the table do not count."]
func unlisted() {
	_ = text.HeadWords("reader text", 1) // want "headcuts: missing/cuts.go unlisted cuts Dispatch text with text.HeadWords"
}
