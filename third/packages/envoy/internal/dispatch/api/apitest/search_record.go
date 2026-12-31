//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func SearchAs(target, login, agent string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", login)
	if agent != "" {
		request.Header.Set("User-Agent", agent)
	}
	return request
}

func ServeSearch(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func SearchIDOf(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200", what, response.Code, response.Body.String())
	}
	return DecodeBody[struct {
		SearchID string `json:"search_id"`
	}](t, response).SearchID
}

type HeldDeadline struct {
	context.Context
	Passed chan struct{}
	once   sync.Once
}

func (d *HeldDeadline) Done() <-chan struct{} { return d.Passed }

func (d *HeldDeadline) Err() error {
	select {
	case <-d.Passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (d *HeldDeadline) Pass() { d.once.Do(func() { close(d.Passed) }) }
