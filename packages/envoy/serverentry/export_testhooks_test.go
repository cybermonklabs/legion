//go:build testhooks

package serverentry

func MarkerResult() (int32, error) {
	if err := markerErr.Load(); err != nil {
		return markerCalls.Load(), *err
	}
	return markerCalls.Load(), nil
}
