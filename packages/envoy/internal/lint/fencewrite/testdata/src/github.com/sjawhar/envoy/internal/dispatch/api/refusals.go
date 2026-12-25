package api

import "net/http"

// postClaim writes in a transaction on the request's context.
func (s *server) postClaim(w http.ResponseWriter, r *http.Request) {
	s.writeComment(r.Context())
}

// refuseClaimKey answers a refusal the keyed layer decides itself, the RefuseKey its declaration
// names, with a bare write.
func (s *server) refuseClaimKey(w http.ResponseWriter, r *http.Request, err error) {
	_ = s.pool.Exec(r.Context(), "update claims set refused = true")
}

// patchIssue writes in a transaction on the request's context.
func (s *server) patchIssue(w http.ResponseWriter, r *http.Request) {
	s.writeComment(r.Context())
}

// patchIssueKeyedRoute picks the keyed route of a request, the KeyedFor its declaration names,
// with a bare write.
func (s *server) patchIssueKeyedRoute(r *http.Request) (keyedRoute, bool) {
	_ = s.pool.Exec(r.Context(), "update issues set keyed = true")
	return keyedRoute{}, false
}

// statusKeyedRoute builds a keyed route that no call reaches, whose refuse only its field holds.
func (s *server) statusKeyedRoute() keyedRoute {
	return keyedRoute{refuse: s.refuseStatusKey}
}

// refuseStatusKey answers a refusal of a status change's key with a bare write.
func (s *server) refuseStatusKey(w http.ResponseWriter, r *http.Request, err error) {
	_ = s.pool.Exec(r.Context(), "update issues set refused = true")
}

// authorizeClaimKey judges a request's key before the keyed layer reads it, the
// AuthorizeRequestKey its declaration names, with a bare write.
func (s *server) authorizeClaimKey(w http.ResponseWriter, r *http.Request) bool {
	_ = s.pool.Exec(r.Context(), "update claims set authorized = true")
	return true
}

// authorizeStoredIssue judges a kept answer before the keyed layer sends it again, the
// AuthorizeStoredSuccess its declaration names, with a bare write.
func (s *server) authorizeStoredIssue(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	_ = s.pool.Exec(r.Context(), "update issues set released = true")
	return true
}

func (s *server) authorizeFencedClaim(w http.ResponseWriter, r *http.Request) bool {
	s.writeComment(r.Context())
	return true
}

func (s *server) authorizeFencedStoredIssue(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	s.writeComment(r.Context())
	return true
}
