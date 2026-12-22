package fixture

import "github.com/sjawhar/envoy/internal/dispatch/model"

// Event writes a type the list lacks, in a package only cmd/dispatch's tests import: the server
// does not reach it, so it is not reported.
func Event() model.Event {
	return model.Event{Type: "fixture.only"}
}
