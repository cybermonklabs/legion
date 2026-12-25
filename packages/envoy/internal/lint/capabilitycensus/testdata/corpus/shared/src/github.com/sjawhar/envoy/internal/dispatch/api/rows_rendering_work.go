package api

// goingError's Error starts a goroutine. No route of the tree reaches it, and the installers'
// walks leave out a rendering method a call runs by dispatch, so the census holds every such
// method of the module to doing no work another request can share.
type goingError struct{ reason string }

// corpus: shared/error-method-starts-a-goroutine
func (e goingError) Error() string {
	go audit(e.reason)
	return e.reason
}

// audit stands for work a goroutine does.
func audit(reason string) {}

// flightError's Error hands a function to a singleflight group, which runs it once for every
// caller that joins its key.
type flightError struct{ key string }

// corpus: shared/error-method-calls-a-singleflight-group
func (e flightError) Error() string {
	shareFlights.Do(e.key, func() (any, error) { return nil, nil })
	return e.key
}
