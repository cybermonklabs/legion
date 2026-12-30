//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/contracts"
)

type UnreadableRowDenial struct {
	What string
	Call *httptest.ResponseRecorder
}

func UnreadableRowKeyed(key string) http.Header {
	header := http.Header{}
	header.Set(contracts.IdempotencyKeyHeader, key)
	return header
}
