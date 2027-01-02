package rolestore

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox/jsstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

// SendBytes is what the role service needs of its server's limit for one message to take ask: it stores the copy as
// one message, and hands it out in one answer. It refuses ask for its size where the limit is lower.
func SendBytes(by rolelease.Caller, ask roleservice.SendRequest, public rolelease.Public) (int, error) {
	stored, err := roleservice.CopyOf(by, ask, public)
	if err != nil {
		return 0, err
	}
	return max(roleservice.PageBytes(stored), jsstore.CopyBytes(stored.Meta, stored.Body)), nil
}
