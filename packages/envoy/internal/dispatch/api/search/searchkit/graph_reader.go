package searchkit

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var errSearchWithoutViewer = errors.New("search: caller's viewer was not resolved")

func requireSearchViewer(viewer model.Viewer) error {
	if viewer.Open == viewer.Restricted {
		return errSearchWithoutViewer
	}
	return nil
}
