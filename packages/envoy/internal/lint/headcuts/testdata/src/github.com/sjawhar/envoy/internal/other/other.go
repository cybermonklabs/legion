// Package other is outside internal/dispatch.
package other

import "github.com/sjawhar/envoy/internal/dispatch/text"

// Head cuts text outside internal/dispatch.
func Head(body string) string {
	return text.HeadRunes(body, 10) // allowed: a package outside internal/dispatch is not read
}
