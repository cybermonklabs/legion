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

type commentPoint struct{}
