package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
)

// The opened hit: one row of search_opened_hits for each hit a person opens from a
// search's answer in the command bar, beside the search's own record (search_record.go), so a
// reader of the records can tell which of a search's results the person went on to read. The bar
// sends the search's id, which the answer carried as search_id, the hit's kind and id, and its
// rank: its 1-based place in the answer's results plus the answer's offset, not its place on
// screen, where the bar groups a person's hits by owner.
//
// A hit is stored only for the caller's own search, and only where the search's record holds that
// hit at that rank, so a row names a hit the person was shown and not one a client made up. A
// search stores its record once it has answered, on the server's background work, so a hit opened
// at once can arrive before its record: it is refused as an unknown search, which the bar sends
// once more a second later under a new Idempotency-Key, since the keyed layer keeps a 4xx under
// its key (request_keys.go) and would replay the refusal to the same key.

// searchOpenedHitInput is the body of POST /api/v1/search-records/{id}/opened-hits and its /api/v2
// path: the hit a person opened, by its kind and its id as the search's answer named them, and its
// rank, its place in the answer's results plus the answer's offset, the first result of a page read
// at offset 0 being rank 1.
type searchOpenedHitInput struct {
	Kind string `json:"kind" required:"true"`
	ID   string `json:"id" required:"true"`
	Rank int    `json:"rank" required:"true"`
}

// searchOpenedHit is one opened hit as search_opened_hits stores it, which the route answers once
// it is stored: the search it was opened from, its rank, its kind and id (each as the request named
// them, the names the read of the records lists an opened hit by), and when it was stored. The
// row's own id is the table's alone: nothing addresses one opened hit.
type searchOpenedHit struct {
	SearchID string    `json:"search_id"`
	Rank     int       `json:"rank"`
	Kind     string    `json:"kind"`
	ID       string    `json:"id"`
	OpenedAt time.Time `json:"opened_at"`
}

// createSearchOpenedHit answers POST /api/v1/search-records/{id}/opened-hits and its /api/v2 path:
// 201 the hit it stored (storeSearchOpenedHit), or its refusal. An {id} that is no uuid names no
// record, and is refused as one no record has, as a broadcast's read refuses one.
func (s *server) createSearchOpenedHit(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	search := r.PathValue("id")
	if _, err := uuid.Parse(search); err != nil {
		writeError(w, r, apicode.SearchRecordNotFound, "no search record has this id, which is no uuid")
		return
	}
	hit, err := s.storeSearchOpenedHit(r.Context(), search, v2Body[searchOpenedHitInput](r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, hit)
}

// storeSearchOpenedHit stores input as an opened hit of the search search names, for the caller
// ctx's request was resolved to, and answers the stored row. It refuses, storing nothing, a search
// no record has (SEARCH_RECORD_NOT_FOUND, which a search whose record is not stored yet gets too),
// a search of another caller (SEARCH_RECORD_NOT_YOURS) and a hit the record does not hold at
// input's rank (OPENED_HIT_NOT_AT_RANK).
//
// The caller is the one the authentication layer noted on the request's access-log line, as the
// search's origin names its own and so as its record keeps it (searchorigin.Caller): its id with
// each run of bytes that are not UTF-8, and each U+0000, replaced by U+FFFD, then cut as the line
// cuts it, so the two compare as they are. The rank is read
// against the record's page: the hit at rank r is the record's result r - page_offset, counted
// from 1.
//
// The read and the insert are one transaction of the shared pool (s.begin), so the keyed layer
// marks the request's Idempotency-Key committed with the row (markRequestKeyCommitted), and the
// read holds the record's key (for key share), so the sweep cannot delete the record between the
// two and fail the insert's reference to it.
func (s *server) storeSearchOpenedHit(ctx context.Context, search string, input searchOpenedHitInput) (searchOpenedHit, error) {
	callerKind, callerID := searchorigin.Caller(ctx)
	tx, err := s.begin(ctx)
	if err != nil {
		return searchOpenedHit{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var recordKind, recordID string
	var offset int
	var kinds, ids []string
	err = tx.QueryRow(ctx, `
		select caller_kind, caller_id, page_offset, result_kinds, result_ids
		  from search_records where id = $1::uuid for key share`, search).Scan(&recordKind, &recordID, &offset, &kinds, &ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return searchOpenedHit{}, errorf(apicode.SearchRecordNotFound,
			"no search record has the id %s: a search stores its record once it has answered, so a hit opened at once may be sent again a moment later", search)
	}
	if err != nil {
		return searchOpenedHit{}, fmt.Errorf("read search record %s: %w", search, err)
	}
	if recordKind != callerKind || recordID != callerID {
		return searchOpenedHit{}, errorf(apicode.SearchRecordNotYours,
			"search record %s is another caller's search: a hit is recorded only for the caller's own search", search)
	}
	if place := input.Rank - offset - 1; place < 0 || place >= len(kinds) || kinds[place] != input.Kind || ids[place] != input.ID {
		return searchOpenedHit{}, errorf(apicode.OpenedHitNotAtRank,
			"search record %s holds no result of that kind and id at rank %d, the place in its answer's results plus its offset %d",
			search, input.Rank, offset)
	}
	hit := searchOpenedHit{SearchID: search, Rank: input.Rank, Kind: input.Kind, ID: input.ID}
	if err := tx.QueryRow(ctx, `
		insert into search_opened_hits (search_id, rank, kind, item_id) values ($1::uuid, $2, $3, $4)
		returning opened_at`, search, input.Rank, input.Kind, input.ID).Scan(&hit.OpenedAt); err != nil {
		return searchOpenedHit{}, fmt.Errorf("store an opened hit of search record %s: %w", search, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return searchOpenedHit{}, fmt.Errorf("commit an opened hit of search record %s: %w", search, err)
	}
	return hit, nil
}
