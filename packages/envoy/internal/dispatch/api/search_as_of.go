package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var searchAskBlocksMovedStatement = `select k.id::text from ` + askrows.Judged(askrows.ID, askrows.BlockArtifactID, askrows.BlockID) + ` k
	where k.id = any($1::uuid[]) and k.block_artifact_id is not null and k.block_id is not null
	  and (select max(n.number) from artifact_versions n where n.artifact_id = k.block_artifact_id)
	      is distinct from (select max(p.number) from public.artifact_versions p where p.artifact_id = k.block_artifact_id)`

func (s *server) searchAsksAtTheCut(ctx context.Context, results []displaymodel.SearchResult, trees bool) error {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return nil
	}
	var asks []string
	for _, result := range results {
		if result.Kind == "ask" {
			asks = append(asks, result.ID)
		}
	}
	if len(asks) == 0 {
		return nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, searchAskBlocksMovedStatement, asks)
	if err != nil {
		return fmt.Errorf("read which asks' block documents changed after the cut: %w", err)
	}
	moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read which asks' block documents changed after the cut: %w", err)
	}
	wordingUnknown, err := asof.IDsAt(ctx, s.Deps.Store.Pool, asof.AsksWordingUnknownStatement, asks, cut)
	if err != nil {
		return fmt.Errorf("read which asks of a search have no wording at the cut: %w", err)
	}
	for index, result := range results {
		if result.Kind != "ask" {
			continue
		}
		place := "/results/" + strconv.Itoa(index)
		if slices.Contains(moved, result.ID) {
			asof.LeaveOut(ctx, place+"/href")
		}
		if wordingUnknown[result.ID] {
			asof.LeaveOut(ctx, place+"/snippet")
			if trees {
				asof.LeaveOut(ctx, place+"/snippet_tree")
				asof.LeaveOut(ctx, place+"/snippet_tree_task_comments")
			}
		}
	}
	return nil
}

func writeSearchNotFilled(w http.ResponseWriter, r *http.Request, cut asof.Cut, refusal *store.TextVersionsNotReachedError) {
	if !refusal.Reached {
		core.WriteError(w, r, apicode.AsOfSearchNotFilled,
			"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached no time yet; search again later")
		return
	}
	reach := asof.CutAt(refusal.Reach).String()
	w.Header().Set(contracts.DispatchAsOfFilledThroughHeader, reach)
	core.WriteError(w, r, apicode.AsOfSearchNotFilled,
		"as_of: a search at "+cut.String()+" reads the keyword index of past text, and its fill has reached "+reach+
			" only; search at "+reach+" or before, or search again later")
}
