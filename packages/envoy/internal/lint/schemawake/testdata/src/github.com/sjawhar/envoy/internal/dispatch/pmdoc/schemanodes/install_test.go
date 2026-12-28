package schemanodes

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

func TestAHandlerIsNoWake(t *testing.T) {
	var hub pglisten.Hub
	hub.Handle(Channel, func(string) {}) // allowed: a test file is outside the rule
	hub.Wake(Channel)                    // allowed: a test file is outside the rule
}
