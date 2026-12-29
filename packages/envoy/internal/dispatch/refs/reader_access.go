package refs

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// ErrNoViewer refuses a read that resolves nodes for an actor that carries no viewer
// (model.Actor.Viewer). What such a read answers is its reader's to decide, so a missing viewer is
// an error and never every row: a route passes its request's viewer on the actor, and a read whose
// answer stays in the server passes model.ServerReader.
var ErrNoViewer = errors.New("refs: the read's actor carries no viewer: pass the request's viewer on it, or model.ServerReader for the server's own read")

// ViewerArg is the argument a statement binds for the viewer parameter of StandingIssueSQL and
// GoneStandingIssueSQL, or ErrNoViewer for an actor that carries none.
func ViewerArg(who model.Actor) ([]byte, error) {
	if who.Viewer == nil {
		return nil, ErrNoViewer
	}
	return access.VisibilityArgument(*who.Viewer), nil
}

func readerAccess(who model.Actor) (argument []byte, err error) {
	if who.Viewer == nil {
		return nil, ErrNoViewer
	}
	if access.SeesEveryRow(*who.Viewer) {
		return nil, nil
	}
	return access.VisibilityArgument(*who.Viewer), nil
}
