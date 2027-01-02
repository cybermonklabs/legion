// Package corecmd holds the first commands of the Go dispatch: read, search, related, api, auth
// login, auth view and route check. It gives no migration rows.
package corecmd

import "github.com/sjawhar/envoy/internal/dispatchcli"

// Add registers the commands of this group with the frame.
func Add(r dispatchcli.Registrar) {
	addRead(r)
	addSearch(r)
	addRelated(r)
	addAPI(r)
	addAuthLogin(r)
	addAuthView(r)
	addRouteCheck(r)
}
