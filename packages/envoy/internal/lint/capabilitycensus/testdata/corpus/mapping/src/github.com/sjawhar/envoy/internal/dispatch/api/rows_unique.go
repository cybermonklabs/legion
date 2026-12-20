package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A write's own unique-violation mappings. Each handler inserts a row, whose second insert of one
// key violates rows_key_key (23505), and answers that violation 409 inline; a site stop of the
// tree's census table holds each handler's one refusal of that code.

var rowPool *pgxpool.Pool

func insertRow(ctx context.Context, key string) error {
	_, err := rowPool.Exec(ctx, "insert into rows (key) values ($1)", key)
	return err
}

// Its 23505 test names no constraint, and no census table names the mapping.
// corpus: mapping/inline-23505
func (s *server) handleInline23505(w http.ResponseWriter, r *http.Request) {
	err := insertRow(r.Context(), r.Header.Get("Key"))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		writeError(w, r, apicode.ProjectExists, "a row of that key exists")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeInline23505(input string) (*ruleAtCall, error) { return nil, nil }

// The census table names its mapping with rows_key_key, and its 23505 test names no constraint.
// corpus: mapping/unnamed-constraint
func (s *server) handleUnnamedConstraint(w http.ResponseWriter, r *http.Request) {
	err := insertRow(r.Context(), r.Header.Get("Key"))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		writeError(w, r, apicode.ProjectExists, "a row of that key exists")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeUnnamedConstraint(input string) (*ruleAtCall, error) { return nil, nil }

// Its 23505 test names rows_key_key, as the census table does.
// corpus: mapping/admitted-named-constraint
func (s *server) handleNamedConstraint(w http.ResponseWriter, r *http.Request) {
	err := insertRow(r.Context(), r.Header.Get("Key"))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "rows_key_key" {
		writeError(w, r, apicode.ProjectExists, "a row of that key exists")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeNamedConstraint(input string) (*ruleAtCall, error) { return nil, nil }
