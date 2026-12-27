package refs

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ErrNoViewer refuses a placed-node read whose actor carries no viewer.
var ErrNoViewer = errors.New("refs: the read's actor carries no viewer: pass the request's viewer on it, or model.ServerReader for the server's own read")

func readerAccess(who model.Actor) (*model.Viewer, error) {
	if who.Viewer == nil {
		return nil, ErrNoViewer
	}
	return who.Viewer, nil
}
