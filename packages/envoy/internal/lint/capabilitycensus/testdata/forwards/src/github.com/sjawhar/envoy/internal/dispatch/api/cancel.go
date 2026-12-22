package api

import (
	"context"
	"net/http"
	"time"
)

// answeringContext is a context of the module whose Value answers the request 409: the cancel
// function a context.WithTimeout call given a context answers can run it, so the route's
// handler, which defers that cancel, reaches the refusal its judge does not.
type answeringContext struct {
	context.Context
	w http.ResponseWriter
}

func (c answeringContext) Value(key any) any {
	c.w.WriteHeader(http.StatusConflict)
	return c.Context.Value(key)
}

func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	_, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) judgeCancel(input string) (*ruleAtCall, error) { return nil, nil }
