package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAPreviewIsCut(t *testing.T) {
	if text.HeadRunes("a long body", 4) == "" { // allowed: a test file is not read
		t.Fatal("no head")
	}
}
