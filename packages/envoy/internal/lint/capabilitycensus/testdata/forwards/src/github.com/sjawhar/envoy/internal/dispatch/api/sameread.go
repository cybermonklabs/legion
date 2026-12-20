package api

import (
	"context"
	"net/http"
)

// earlierTitle is the read a judge runs first, which refuses a missing row.
func earlierTitle(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

// laterName reads the row earlierTitle reads again, by the same key; a same-read stop that leans
// on earlierTitle holds it.
func laterName(ctx context.Context, key string) error {
	var name string
	return rowPool.QueryRow(ctx, "select name from rows where key = $1", key).Scan(&name)
}

func (s *server) handleReread(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, laterName(r.Context(), r.Header.Get("Key")))
}

// The judge runs the earlier read, so the stop holds on this route.
func (s *server) judgeReread(input string) (*ruleAtCall, error) {
	return nil, earlierTitle(context.Background(), input)
}

func (s *server) handleRereadUnjudged(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, laterName(r.Context(), r.Header.Get("Key")))
}

// This judge runs no earlier read, so the stop does not hold on this route.
func (s *server) judgeRereadUnjudged(input string) (*ruleAtCall, error) { return nil, nil }

// The read's error reaches no writer on this route, so the stop needs no earlier read here.
func (s *server) handleRereadDropped(w http.ResponseWriter, r *http.Request) {
	_ = laterName(r.Context(), r.Header.Get("Key"))
}

func (s *server) judgeRereadDropped(input string) (*ruleAtCall, error) { return nil, nil }

// laterClaim updates, by the same key, the row earlierTitle reads, and returns it: a same-read
// stop that leans on earlierTitle holds it, as it holds a SELECT.
func laterClaim(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "update rows set claimed = true where key = $1 returning title", key).Scan(&title)
}

func (s *server) handleRereadUpdate(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, laterClaim(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeRereadUpdate(input string) (*ruleAtCall, error) {
	return nil, earlierTitle(context.Background(), input)
}

// stepRead is the read judgeStep makes of a step's target, which the handler makes again: a
// same-read stop that names it holds the handler's read, though the route's judge reads nothing.
func stepRead(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

func (s *server) handleStepRead(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, stepRead(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeStepRead(input string) (*ruleAtCall, error) { return nil, nil }

// stepOther reads the row by another statement than judgeStep's read, so that read is no earlier
// read of it, and its stop is a fault.
func stepOther(ctx context.Context, key string) error {
	var name string
	return rowPool.QueryRow(ctx, "select name from rows where key = $1", key).Scan(&name)
}

func (s *server) handleStepOther(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, stepOther(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeStepOther(input string) (*ruleAtCall, error) { return nil, nil }
