package api

import "github.com/sjawhar/envoy/internal/dispatch/text"

func goingItemText(snippet string) string {
	return text.HeadRunes(snippet, 16) // allowed: the snippet goes to the model, not a reader
}
