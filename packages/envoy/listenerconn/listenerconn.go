// Package listenerconn holds how long the two ends of an HTTP connection to the Envoy listener keep it.
package listenerconn

import "time"

const (
	// FirstRequestLimit is how long a listener keeps a connection that has carried no request.
	FirstRequestLimit = 10 * time.Second
	// ClientIdleLimit is how long a client keeps an idle connection to a listener. It is below
	// FirstRequestLimit because Go does not send a POST again once bytes of it are written to a
	// connection that the listener closes, so the call would fail.
	ClientIdleLimit = FirstRequestLimit / 2
)
