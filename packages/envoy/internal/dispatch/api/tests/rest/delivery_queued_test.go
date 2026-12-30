//go:build testhooks

package rest_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func newSendHold() *apitest.SendHold {
	return &apitest.SendHold{Arrived: make(chan struct{}), Release: make(chan struct{})}
}
