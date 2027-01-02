package search

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

func (s *Server) createSearchOpenedHit(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	search := r.PathValue("id")
	if _, err := uuid.Parse(search); err != nil {
		core.WriteError(w, r, apicode.SearchRecordNotFound, "no search record has this id, which is no uuid")
		return
	}
	hit, err := s.storeSearchOpenedHit(core.WithRequestViewer(r.Context(), caller), caller, search, core.V2Body[searchOpenedHitInput](r),
		func(tx pgx.Tx, hit searchOpenedHit) error {
			return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusCreated, Body: hit})
		})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, hit)
}

func (s *Server) storeSearchOpenedHit(
	ctx context.Context, caller model.Actor, search string, input searchOpenedHitInput, last func(pgx.Tx, searchOpenedHit) error,
) (searchOpenedHit, error) {
	if err := s.requireOpenedHitAtRank(ctx, caller, search, input); err != nil {
		return searchOpenedHit{}, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return searchOpenedHit{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	hit := searchOpenedHit{SearchID: search, Rank: input.Rank, Kind: input.Kind, ID: input.ID}
	err = tx.QueryRow(ctx, `
		insert into search_opened_hits (search_id, rank, kind, item_id)
		select id, $2::bigint, $3::text, $4::text from search_records where id = $1::uuid for key share
		returning opened_at`, search, input.Rank, input.Kind, input.ID).Scan(&hit.OpenedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return searchOpenedHit{}, searchRecordMissing(search)
	}
	if err != nil {
		return searchOpenedHit{}, fmt.Errorf("store an opened hit of search record %s: %w", search, err)
	}
	if err := last(tx, hit); err != nil {
		return searchOpenedHit{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return searchOpenedHit{}, fmt.Errorf("commit an opened hit of search record %s: %w", search, err)
	}
	return hit, nil
}

func (s *Server) requireOpenedHitAtRank(ctx context.Context, caller model.Actor, search string, input searchOpenedHitInput) error {
	callerKind, callerID := searchorigin.Caller(ctx)
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("begin the read of search record %s: %w", search, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	readCtx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return fmt.Errorf("read what the caller may read: %w", err)
	}
	var recordKind, recordID string
	var offset int
	var kinds, ids []string
	stopRecord := core.AuthTimeOf(readCtx).Span()
	err = tx.QueryRow(readCtx, `
		select r.caller_kind, r.caller_id, r.page_offset, r.result_kinds, r.result_ids
		  from search_records r where r.id = $1::uuid and `+searchRecordOfItsMakerSeenSQL("r", "$2", "$3", "$4"),
		search, access.VisibilityArgument(viewer), callerKind, callerID).Scan(&recordKind, &recordID, &offset, &kinds, &ids)
	stopRecord()
	if errors.Is(err, pgx.ErrNoRows) {
		return searchRecordMissing(search)
	}
	if err != nil {
		return fmt.Errorf("read search record %s: %w", search, err)
	}
	if recordKind != callerKind || recordID != callerID {
		return core.Errorf(apicode.SearchRecordNotYours,
			"search record %s is another caller's search: a hit is recorded only for the caller's own search", search)
	}
	notAtRank := core.Errorf(apicode.OpenedHitNotAtRank,
		"search record %s holds no result of that kind and id that the caller may see now at rank %d, the place in its answer's results plus its offset %d",
		search, input.Rank, offset)
	place := input.Rank - offset - 1
	if place < 0 || place >= len(kinds) {
		return notAtRank
	}
	stored := searchRecordShown{Kind: kinds[place], ID: ids[place]}
	stop := core.AuthTimeOf(readCtx).Span()
	reading, err := s.readSearchRecordTargets(readCtx, tx, caller, viewer, []searchRecordShown{stored})
	stop()
	if err != nil {
		return err
	}
	if _, readable := reading.readable(stored); !readable || stored.Kind != input.Kind || stored.ID != input.ID {
		return notAtRank
	}
	return nil
}

func searchRecordMissing(search string) error {
	return core.Errorf(apicode.SearchRecordNotFound,
		"no search record has the id %s: a search stores its record once it has answered, so a hit opened at once may be sent again a moment later", search)
}
