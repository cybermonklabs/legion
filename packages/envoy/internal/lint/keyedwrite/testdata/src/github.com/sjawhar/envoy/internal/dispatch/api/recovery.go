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

type replyPoint struct{}

// createReply is the writer factory of a keyed route's binding: the literal it returns serves the
// route.
func (s *server) createReply(handle recoveryHandle[replyPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = s.pool.Exec(r.Context(), "insert into replies (id) values ($1)")
	}
}

// createReplyV2 is the factory of a row whose binding ends in onlyWhen, and its literal hands the
// write on to storeReply.
func (s *server) createReplyV2(handle recoveryHandle[replyPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.storeReply(r) }
}

func (s *server) storeReply(r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update replies set body = $2 where id = $1")
}

func (s *server) replayReply(w http.ResponseWriter, r *http.Request, point replyPoint, stored []byte) {
}

func hasReply(r *http.Request) bool { return r.ContentLength > 0 }

type notePoint struct{}

// createNoteV2 is a writer factory that returns a method of the package, which serves the route.
func (s *server) createNoteV2(handle recoveryHandle[notePoint]) http.HandlerFunc {
	return s.storeNote
}

func (s *server) storeNote(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into notes (id) values ($1)")
}

func (s *server) replayNote(w http.ResponseWriter, r *http.Request, point notePoint, stored []byte) {
}

type pinPoint struct{}

// createPin is the factory of a binding that instantiates bindRecoveryRoute explicitly.
func (s *server) createPin(handle recoveryHandle[pinPoint]) http.HandlerFunc {
	return s.storePin
}

func (s *server) storePin(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "insert into pins (id) values ($1)")
}

func (s *server) replayPin(w http.ResponseWriter, r *http.Request, point pinPoint, stored []byte) {
}
