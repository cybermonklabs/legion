package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheFalseReplyIsRefused(t *testing.T) {
	if contracts.ExpectsReplyNone == "" { // allowed: a test file is outside the rule
		t.Fatal("no value")
	}
}
