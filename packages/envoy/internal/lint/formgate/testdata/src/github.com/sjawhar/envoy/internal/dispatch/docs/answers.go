package docs

import "github.com/sjawhar/envoy/internal/dispatch/asks"

// answer answers an ask, which leaves it closed.
func answer() asks.Change {
	return asks.Answered() // allowed: a change that cannot leave the ask open
}
