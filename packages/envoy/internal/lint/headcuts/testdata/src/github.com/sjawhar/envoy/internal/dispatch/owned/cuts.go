//line relocated.go:1
package owned

import "github.com/sjawhar/envoy/internal/dispatch/text"

type writer struct{}

func (writer) kept() {
	_ = text.HeadRunes("diagnostic", 8)
	_ = text.HeadWords("diagnostic", 1)
}
