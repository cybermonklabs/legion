package api

import "net/http"

// recoveryHandle, recoveryRoute and bindRecoveryRoute bind a route that keeps a recovery point,
// as the server's do: the route is served by what the writer factory returns.
type recoveryHandle[T any] struct{}

type recoveryRoute struct {
	handler http.HandlerFunc
	when    func(*http.Request) bool
}

func (route recoveryRoute) onlyWhen(when func(*http.Request) bool) recoveryRoute {
	route.when = when
	return route
}

func bindRecoveryRoute[T any](
	handle recoveryHandle[T], handler func(recoveryHandle[T]) http.HandlerFunc,
	replay func(http.ResponseWriter, *http.Request, T, []byte),
	refuse func(http.ResponseWriter, *http.Request, error, *T, error),
) recoveryRoute {
	return recoveryRoute{handler: handler(handle)}
}

type commentPoint struct{}

// createComment and createReply are writer factories whose literal serves the route.
func (s *server) createComment(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {}
}

func (s *server) createReply(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {}
}

// createNote returns a method of the server, which serves the route.
func (s *server) createNote(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	return s.listUsers
}

// createLate holds a statement before its return, a factory the reader does not know.
func (s *server) createLate(handle recoveryHandle[commentPoint]) http.HandlerFunc {
	handler := func(w http.ResponseWriter, r *http.Request) {}
	return handler
}

func (s *server) replayComment(w http.ResponseWriter, r *http.Request, point commentPoint, stored []byte) {
}

func hasBody(r *http.Request) bool { return r.ContentLength > 0 }

// heldBinding is a binding held in a variable, which the reader does not know.
var heldBinding recoveryRoute
