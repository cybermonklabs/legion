package dispatchdaemon

import "github.com/sjawhar/envoy/dispatchclient"

// Clock gives the time and the timers of every deadline, so tests move time themselves.
type Clock = dispatchclient.Clock

// Doer sends one HTTP exchange with the caller's own credential attached.
type Doer = dispatchclient.Doer
