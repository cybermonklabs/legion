package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)

// The rows the census follows to their QueryRow: one handed straight from a QueryRow into a helper
// of another package, one scanned into a slice the helper builds of local addresses and of its
// variadic parameter, one scanned into the fields a method lists, and one local row a QueryRow
// gives on each of two paths.

func (s *server) handleHandedTitle(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, indexer.HandedTitle(r.Context(), rowPool, r.Header.Get("Key")))
}

func (s *server) judgeHandedTitle(input string) (*ruleAtCall, error) { return nil, nil }

// scanInto scans the row its caller hands it into a local and into each destination the caller
// gives.
func scanInto(row pgx.Row, extra ...any) (string, error) {
	var title string
	destinations := []any{&title}
	destinations = append(destinations, extra...)
	err := row.Scan(destinations...)
	return title, err
}

// spreadRow hands scanInto a row and an inert destination: the read is its QueryRow's.
func spreadRow(ctx context.Context, key string) error {
	var name string
	_, err := scanInto(rowPool.QueryRow(ctx, "select title, name from rows where key = $1", key), &name)
	return err
}

func (s *server) handleSpreadRow(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, spreadRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeSpreadRow(input string) (*ruleAtCall, error) { return nil, nil }

// noted is a destination whose own Scan answers an error of the module.
type noted struct{ text string }

func (n *noted) Scan(src any) error { return errNoted }

var errNoted = errors.New("noted")

// spreadNoted hands scanInto a destination that is not inert, so the Scan's error is unread.
func spreadNoted(ctx context.Context, key string) error {
	var note noted
	_, err := scanInto(rowPool.QueryRow(ctx, "select title, name from rows where key = $1", key), &note)
	return err
}

func (s *server) handleSpreadNoted(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, spreadNoted(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeSpreadNoted(input string) (*ruleAtCall, error) { return nil, nil }

// titleScan holds the columns of a row of rows.
type titleScan struct{ title, name string }

// targets is where a Scan puts the columns.
func (t *titleScan) targets() []any { return []any{&t.title, &t.name} }

// methodRow scans into the fields a method of the package lists, on a local.
func methodRow(ctx context.Context, key string) error {
	var scanned titleScan
	return rowPool.QueryRow(ctx, "select title, name from rows where key = $1", key).Scan(scanned.targets()...)
}

func (s *server) handleMethodRow(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, methodRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeMethodRow(input string) (*ruleAtCall, error) { return nil, nil }

// twoPaths scans one local row that a QueryRow gives on each of two paths, of which a same-read
// stop pins one statement: the other path's read still answers not found.
func twoPaths(ctx context.Context, key string, byName bool) error {
	var title string
	var row pgx.Row
	if byName {
		row = rowPool.QueryRow(ctx, "select title from rows where name = $1", key)
	} else {
		row = rowPool.QueryRow(ctx, "select title from rows where key = $1", key)
	}
	return row.Scan(&title)
}

func (s *server) handleTwoPaths(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, twoPaths(r.Context(), r.Header.Get("Key"), r.Header.Get("Name") != ""))
}

func (s *server) judgeTwoPaths(input string) (*ruleAtCall, error) {
	return nil, earlierTitle(context.Background(), input)
}

// twoPathsPinned is twoPaths with both statements pinned: each read is held on its own.
func twoPathsPinned(ctx context.Context, key string, byName bool) error {
	var title string
	var row pgx.Row
	if byName {
		row = rowPool.QueryRow(ctx, "select title from rows where name = $1", key)
	} else {
		row = rowPool.QueryRow(ctx, "select title from rows where key = $1", key)
	}
	return row.Scan(&title)
}

func (s *server) handleTwoPathsPinned(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, twoPathsPinned(r.Context(), r.Header.Get("Key"), r.Header.Get("Name") != ""))
}

func (s *server) judgeTwoPathsPinned(input string) (*ruleAtCall, error) {
	return nil, earlierTitle(context.Background(), input)
}

// scanWrapped hands scanInto the row its caller hands it and each destination that caller gives.
func scanWrapped(row pgx.Row, extra ...any) (string, error) {
	return scanInto(row, extra...)
}

// wrappedRow hands scanWrapped a row and an inert destination, which scanWrapped spreads on to
// scanInto: the read is its QueryRow's.
func wrappedRow(ctx context.Context, key string) error {
	var name string
	_, err := scanWrapped(rowPool.QueryRow(ctx, "select title, name from rows where key = $1", key), &name)
	return err
}

func (s *server) handleWrappedRow(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, wrappedRow(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeWrappedRow(input string) (*ruleAtCall, error) { return nil, nil }

// wrappedNoted is wrappedRow with a destination that is not inert, so the Scan's error is unread.
func wrappedNoted(ctx context.Context, key string) error {
	var note noted
	_, err := scanWrapped(rowPool.QueryRow(ctx, "select title, name from rows where key = $1", key), &note)
	return err
}

func (s *server) handleWrappedNoted(w http.ResponseWriter, r *http.Request) {
	s.writeHandlerError(w, r, wrappedNoted(r.Context(), r.Header.Get("Key")))
}

func (s *server) judgeWrappedNoted(input string) (*ruleAtCall, error) { return nil, nil }
