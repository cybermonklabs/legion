// Package dispatchwire sits beside internal/dispatch, not under it.
package dispatchwire

import "github.com/sjawhar/envoy/listenerwire"

// Silent is no server path.
var Silent = listenerwire.ExpectsReplyNone // allowed: a package whose path only starts like the server's tree
