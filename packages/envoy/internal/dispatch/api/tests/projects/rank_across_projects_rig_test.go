//go:build testhooks

package projects_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func crossRankContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithCancel(testwait.Context(t))
}

func requireCrossRank(t *testing.T, what string, answer <-chan *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := testwait.Receive(t, what+" to finish", answer)
	if response.Code != status {
		t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body, status)
	}
	return response
}
