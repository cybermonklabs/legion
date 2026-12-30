package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

type searchOpenedHitInput struct {
	Kind string `json:"kind" required:"true"`
	ID   string `json:"id" required:"true"`
	Rank int    `json:"rank" required:"true"`
}

type searchOpenedHit struct {
	SearchID string    `json:"search_id"`
	Rank     int       `json:"rank"`
	Kind     string    `json:"kind"`
	ID       string    `json:"id"`
	OpenedAt time.Time `json:"opened_at"`
}

func (s *server) createSearchOpenedHit(w http.ResponseWriter, r *http.Request) {
	search := r.PathValue("id")
	if _, err := uuid.Parse(search); err != nil {
		core.WriteError(w, r, apicode.SearchRecordNotFound, "no search record has this id, which is no uuid")
		return
	}
	hit, err := s.storeSearchOpenedHit(r.Context(), search, core.V2Body[searchOpenedHitInput](r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, hit)
}

func searchRecordNotFound(id string) *apicode.Refused {
	return core.Errorf(apicode.SearchRecordNotFound,
		"no search record has the id %s: a search stores its record once it has answered, so a hit opened at once may be sent again a moment later", id)
}

func (s *server) storeSearchOpenedHit(ctx context.Context, search string, input searchOpenedHitInput) (searchOpenedHit, error) {
	callerKind, callerID := searchorigin.Caller(ctx)
	tx, err := s.Begin(ctx)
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
		return searchOpenedHit{}, searchRecordNotFound(search)
	}
	if err != nil {
		return searchOpenedHit{}, fmt.Errorf("read search record %s: %w", search, err)
	}
	if recordKind != callerKind || recordID != callerID {
		return searchOpenedHit{}, core.Errorf(apicode.SearchRecordNotYours,
			"search record %s is another caller's search: a hit is recorded only for the caller's own search", search)
	}
	if place := input.Rank - offset - 1; place < 0 || place >= len(kinds) || kinds[place] != input.Kind || ids[place] != input.ID {
		return searchOpenedHit{}, core.Errorf(apicode.OpenedHitNotAtRank,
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
