package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// errRowRetired is a mapped sentinel: writeHandlerError answers it 409.
var errRowRetired = errors.New("the row is retired")

// titleOf reads a row's title, and refuses a retired row with the mapped sentinel.
func titleOf(row pgx.CollectableRow) (string, error) {
	var title string
	if err := row.Scan(&title); err != nil {
		return "", err
	}
	if title == "" {
		return "", errRowRetired
	}
	return title, nil
}

// CollectRows answers the error its callback returns: the module's titleOf, followed into its
// returns.
// corpus: mapping/collect-rows-module-callback
func (s *server) handleCollected(w http.ResponseWriter, r *http.Request) {
	rows, err := rowPool.Query(r.Context(), "select title from rows")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	titles, err := pgx.CollectRows(rows, titleOf)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, titles)
}

func (s *server) judgeCollected(input string) (*ruleAtCall, error) { return nil, nil }

// A read through a batch, whose pgx.ErrNoRows reaches writeHandlerError as 404, and which the
// judge does not read.
// corpus: mapping/errnorows-batch-row
func readBatchTitle(ctx context.Context, key string) (string, error) {
	batch := &pgx.Batch{}
	batch.Queue("select title from rows where key = $1", key)
	results := rowPool.SendBatch(ctx, batch)
	defer results.Close()
	var title string
	err := results.QueryRow().Scan(&title)
	return title, err
}

func (s *server) handleBatchTitle(w http.ResponseWriter, r *http.Request) {
	title, err := readBatchTitle(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeBatchTitle(input string) (*ruleAtCall, error) { return nil, nil }

// scanTitle reads a row's title and returns only Scan's own error, into an inert destination.
func scanTitle(row pgx.CollectableRow) (string, error) {
	var title string
	err := row.Scan(&title)
	return title, err
}

// The same collector with a callback that returns only pgx's own error: no mapping matches it.
// corpus: mapping/admitted-collect-rows-inert-callback
func (s *server) handleCollectedTitles(w http.ResponseWriter, r *http.Request) {
	rows, err := rowPool.Query(r.Context(), "select title from rows")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	titles, err := pgx.CollectRows(rows, scanTitle)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, titles)
}

func (s *server) judgeCollectedTitles(input string) (*ruleAtCall, error) { return nil, nil }

// The same batch read, which the judge reads too.
// corpus: mapping/admitted-errnorows-batch-judged-read
func readJudgedBatchTitle(ctx context.Context, key string) (string, error) {
	batch := &pgx.Batch{}
	batch.Queue("select title from rows where key = $1", key)
	results := rowPool.SendBatch(ctx, batch)
	defer results.Close()
	var title string
	err := results.QueryRow().Scan(&title)
	return title, err
}

func (s *server) handleJudgedBatchTitle(w http.ResponseWriter, r *http.Request) {
	title, err := readJudgedBatchTitle(r.Context(), r.Header.Get("Key"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeJudgedBatchTitle(input string) (*ruleAtCall, error) {
	if _, err := readJudgedBatchTitle(context.Background(), input); err != nil {
		return nil, err
	}
	return nil, nil
}

// readBatchTitleOrNot reads a row's title through a batch, which may be absent.
// corpus+: mapping/admitted-errnorows-batch-tested-and-dropped
func readBatchTitleOrNot(ctx context.Context, key string) (string, error) {
	batch := &pgx.Batch{}
	batch.Queue("select title from rows where key = $1", key)
	results := rowPool.SendBatch(ctx, batch)
	defer results.Close()
	var title string
	err := results.QueryRow().Scan(&title)
	return title, err
}

// The caller tests the batch read's not-found and drops it, so the read makes no 404 and the rest
// of its error is the database's own.
// corpus: mapping/admitted-errnorows-batch-tested-and-dropped
func (s *server) handleBatchTitleOrNot(w http.ResponseWriter, r *http.Request) {
	title, err := readBatchTitleOrNot(r.Context(), r.Header.Get("Key"))
	if errors.Is(err, pgx.ErrNoRows) {
		title = ""
	} else if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, title)
}

func (s *server) judgeBatchTitleOrNot(input string) (*ruleAtCall, error) { return nil, nil }
