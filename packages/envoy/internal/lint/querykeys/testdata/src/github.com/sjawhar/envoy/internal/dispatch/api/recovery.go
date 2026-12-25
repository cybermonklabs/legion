package api

import "net/http"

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
