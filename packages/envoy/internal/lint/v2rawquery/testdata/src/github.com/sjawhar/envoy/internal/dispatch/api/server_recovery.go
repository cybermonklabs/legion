package api

import "net/http"

// recoveryHandle, recoveryRoute and bindRecoveryRoute bind a route that keeps a recovery point,
// as the server's do: the route is served by what the writer factory returns.
type recoveryHandle[T any] struct{}

type recoveryRoute struct{ handler http.HandlerFunc }

func bindRecoveryRoute[T any](
	handle recoveryHandle[T], handler func(recoveryHandle[T]) http.HandlerFunc,
	replay func(http.ResponseWriter, *http.Request, T, []byte),
	refuse func(http.ResponseWriter, *http.Request, error, *T, error),
) recoveryRoute {
	return recoveryRoute{handler: handler(handle)}
}

type uploadPoint struct{}

// createUploadV2 is the writer factory of a /api/v2 row's binding: the literal it returns serves
// the route, so its read is a /api/v2 handler's.
func (s *server) createUploadV2(handle recoveryHandle[uploadPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.FormValue("name")
	}
}

// createUploadV1 is the factory of a /api/v1 route's binding, whose literal is a /api/v1 handler.
func (s *server) createUploadV1(handle recoveryHandle[uploadPoint]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.FormValue("name") // allowed: a /api/v1 handler reads the raw query
	}
}

func (s *server) replayUpload(w http.ResponseWriter, r *http.Request, point uploadPoint, stored []byte) {
}
