package api

import "net/http"

func loneCRInterruptTurnIDRefusal(turnID string) error { return nil }

// postBase refuses a field, and the package declares none of the shared boundaries the walk reads
// bearerSessionActor, actingPerson and actSessionFromBody by.
func (s *server) postBase(w http.ResponseWriter, r *http.Request) {
	_ = loneCRInterruptTurnIDRefusal("")
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/base", Handler: (*server).postBase})
