package api

import "github.com/sjawhar/envoy/internal/dispatch/text"

// reading is a check result's reading.
type reading struct{}

// cut is a listed site, a method named by its own name.
func (reading) cut(kept string) string {
	head, _ := text.HeadWords(kept, 120) // allowed: a listed site, a method by its own name
	return head
}
