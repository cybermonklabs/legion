package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var rowPool *pgxpool.Pool

// readTitle answers pgx.ErrNoRows where no row is found.
func readTitle(ctx context.Context, key string) error {
	var title string
	return rowPool.QueryRow(ctx, "select title from rows where key = $1", key).Scan(&title)
}

// answerUnlessMissing tests and leaves pgx.ErrNoRows, and hands any other error to the writer.
func (s *server) answerUnlessMissing(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	s.writeHandlerError(w, r, err)
}

// answerAll hands every error to the writer.
func (s *server) answerAll(w http.ResponseWriter, r *http.Request, err error) {
	s.writeHandlerError(w, r, err)
}

// The read's not-found reaches no writer on this route: the helper it is handed to leaves it.
func (s *server) handleTested(w http.ResponseWriter, r *http.Request) {
	s.answerUnlessMissing(w, r, readTitle(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeTested(input string) (*ruleAtCall, error) { return nil, nil }

// The same read's not-found reaches the writer on this route, which answers it 404.
func (s *server) handleAnswered(w http.ResponseWriter, r *http.Request) {
	s.answerAll(w, r, readTitle(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeAnswered(input string) (*ruleAtCall, error) { return nil, nil }

// readCount answers pgx.ErrNoRows where no row is found.
func readCount(ctx context.Context, key string) error {
	var count int
	return rowPool.QueryRow(ctx, "select count from rows where key = $1", key).Scan(&count)
}

// keep returns the error it is given; POST /api/v2/forwards/cut stops at it.
func keep(err error) error { return err }

// answerKept hands the writer the error keep returns.
func (s *server) answerKept(w http.ResponseWriter, r *http.Request, err error) {
	s.writeHandlerError(w, r, keep(err))
}

// The read's not-found reaches the writer through keep, whose route stop holds it on this route.
func (s *server) handleCut(w http.ResponseWriter, r *http.Request) {
	s.answerKept(w, r, readCount(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeCut(input string) (*ruleAtCall, error) { return nil, nil }

// The same path on a route with no stop: the read's not-found is a 404.
func (s *server) handleUncut(w http.ResponseWriter, r *http.Request) {
	s.answerKept(w, r, readCount(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeUncut(input string) (*ruleAtCall, error) { return nil, nil }

// peek is a walk stop that reads the title and the count of key and returns the count's error
// alone: the title's not-found reaches a writer only through handleAnswered, never through peek.
func peek(ctx context.Context, key string) error {
	_ = readTitle(ctx, key)
	return readCount(ctx, key)
}
