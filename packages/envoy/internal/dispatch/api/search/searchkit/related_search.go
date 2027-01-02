package searchkit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) relatedKeywordSearch(
	ctx context.Context, project, text, title string, exclusion RelatedExclusion, excluded []string, trees bool,
	pick *RelatedPick,
) (displaymodel.SearchResponse, error) {
	tx, err := s.StoreOf(ctx).Pool.Snapshot(ctx)
	if err != nil {
		pick.chose(RelatedTerms{}, err)
		return displaymodel.SearchResponse{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		pick.chose(RelatedTerms{}, err)
		return displaymodel.SearchResponse{}, err
	}
	picked, err := s.PickRelatedTerms(ctx, tx, project, text, title, exclusion, viewer, dropUnheldTerms)
	pick.chose(picked, err)
	switch {
	case err != nil:
		return displaymodel.SearchResponse{}, err
	case len(picked.Terms) == 0:
		return displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Limit: suggestionSearchDepth}, nil
	}
	matches, err := relatedMatchKeywords(ctx, tx, project, viewer, picked)
	pick.found(matches, err)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return s.RelatedSearch(ctx, tx, relatedKeywordStatement, project, viewer, picked, matches, excluded, trees, nil)
}

type RelatedMatches struct {
	viewer    []byte
	kinds     []string
	ids       []string
	writtenAt []time.Time
	ranks     []float64
}

func (m RelatedMatches) arguments() []any {
	return []any{m.kinds, m.ids, m.writtenAt, m.ranks}
}

func relatedMatchKeywords(
	ctx context.Context, tx pgx.Tx, project string, viewer model.Viewer, picked RelatedTerms,
) (matches RelatedMatches, err error) {
	if err := requireSearchViewer(viewer); err != nil {
		return RelatedMatches{}, err
	}
	err = store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, relatedKeywordMatchesQuery,
			append([]any{pgx.QueryExecModeCacheDescribe}, relatedMatchArguments(project, viewer, picked)...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		matches = RelatedMatches{viewer: access.VisibilityArgument(viewer)}
		for rows.Next() {
			var (
				kind, id string
				written  time.Time
				rank     float64
			)
			if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
				return err
			}
			matches.kinds, matches.ids = append(matches.kinds, kind), append(matches.ids, id)
			matches.writtenAt, matches.ranks = append(matches.writtenAt, written), append(matches.ranks, rank)
		}
		return rows.Err()
	})
	if err != nil {
		return RelatedMatches{}, err
	}
	return matches, nil
}

func relatedMatchArguments(project string, viewer model.Viewer, picked RelatedTerms) []any {
	lexemes := make([]string, len(picked.Terms))
	weights := make([]float64, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index], weights[index] = term.Lexeme, term.IDF
	}
	return []any{picked.TSQuery, project, lexemes, weights, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
}

func (s *Server) relatedMeaningSearch(
	ctx context.Context, project string, picked RelatedTerms, matches RelatedMatches,
	vector []float32, excluded []string, trees bool,
) (displaymodel.SearchResponse, model.Viewer, error) {
	fill := s.meaningVectorArmsFill(ctx, s.Deps.Store.Pool, core.MeaningVectorArmsOff)
	tx, err := s.BeginMeaningScan(ctx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return displaymodel.SearchResponse{}, model.Viewer{}, err
	}
	switch {
	case !viewer.Reads(project):
		matches = RelatedMatches{}
	case len(matches.ids) > 0 && !bytes.Equal(matches.viewer, access.VisibilityArgument(viewer)):
		// A status comment matches by the lines its reader sees, so a match made for another view of
		// the projects can rest on a line that is hidden now.
		if matches, err = relatedMatchKeywords(ctx, tx, project, viewer, picked); err != nil {
			return displaymodel.SearchResponse{}, model.Viewer{}, err
		}
	}
	identity := s.Deps.Embedder.Identity()
	meaning := []any{embed.Literal(vector), searchMeaningFloor, identity}
	if fill != core.FillNotDone {
		scope := SearchParameters{Project: project, Viewer: viewer, Clock: s.Clock()}.withStatementArms()
		queue, err := s.runRelatedMeaningQueue(ctx, tx, fill, scope, searchMeaningVectorArms, meaningVectorReadProjects(scope), vector, identity)
		if err != nil {
			return displaymodel.SearchResponse{}, model.Viewer{}, err
		}
		vectors := append(append(meaningVectorBindings(queue.reach()), true), queue.answers(searchMeaningVectorArms)...)
		response, err := s.RelatedSearch(ctx, tx, relatedMeaningBoundStatement, project, viewer, picked, matches, excluded, trees, vectors, meaning...)
		return response, viewer, err
	}
	response, err := s.RelatedSearch(ctx, tx, relatedMeaningScopedStatement, project, viewer, picked, matches, excluded, trees, nil, meaning...)
	return response, viewer, err
}

func (s *Server) runRelatedMeaningQueue(
	ctx context.Context, tx pgx.Tx, fill core.FillState, parameters SearchParameters, arms []*meaningVectorArmKind, projects []string, vector []float32, identity string,
) (*meaningQueue, error) {
	bound, _ := s.SearchBounds(ctx)
	clock := parameters.boundClock()
	deadline := clock.Now().Add(bound)
	queue, err := s.openMeaningQueue(ctx, tx, parameters, arms, projects, deadline, identity)
	if err != nil {
		return nil, err
	}
	queue.fillUnread = fill == core.FillUnread
	if err := queue.join(ctx, tx, vector); err != nil {
		return nil, err
	}
	if causes := queue.degraded(); len(causes) > 0 {
		return nil, fmt.Errorf("the meaning half left slices out: %s", strings.Join(causes, ", "))
	}
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(deadline.Sub(clock.Now()))); err != nil {
		return nil, err
	}
	return queue, nil
}

func (s *Server) RelatedSearch(
	ctx context.Context, tx pgx.Tx, statement RelatedStatement, project string, viewer model.Viewer, picked RelatedTerms,
	matches RelatedMatches, excluded []string, trees bool, vectors []any, meaning ...any,
) (displaymodel.SearchResponse, error) {
	if err := requireSearchViewer(viewer); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	snippetTerm := ""
	if len(picked.Terms) > 0 {
		snippetTerm = cmp.Or(picked.Terms[0].Surface, picked.Terms[0].Lexeme)
	}
	args := []any{picked.TSQuery, project, suggestionSearchDepth, snippetTerm, headlineOptions,
		0, contracts.SearchKindDepth, searchFusionK}
	args = append(append(args, meaning...), matches.arguments()...)
	rank := statement.rank
	if len(excluded) > 0 {
		rank, args = statement.rankExcluding, append(args, excluded)
	}
	args = append(args, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
	args = appendSearchOrigins(ctx, args, false)
	args = append(args, vectors...)
	ranked, err := relatedRankSeen(ctx, tx, rank, args)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	response, err := relatedPage(ctx, tx, ranked, picked, project, snippetTerm, viewer, trees)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	states, err := relatedAskStates(ctx, tx, response.Results)
	if err != nil && ctx.Err() == nil {
		s.Log().Warn("dispatch: related items carry no ask state", "error", err)
	}
	for index := range response.Results {
		if state, held := states[response.Results[index].ID]; held {
			response.Results[index].Ask = &displaymodel.SearchAsk{State: state}
		}
	}
	return response, nil
}

type relatedRanked struct {
	kinds, ids []string
	scores     []*float64
	ownLeads   []*bool
	places     []*int64
	covers     [][]string
}

func (r relatedRanked) placed() (kinds, ids []string) {
	for at, place := range r.places {
		if place != nil {
			kinds, ids = append(kinds, r.kinds[at]), append(ids, r.ids[at])
		}
	}
	return kinds, ids
}

func relatedRankSeen(ctx context.Context, tx pgx.Tx, rank relatedRank, args []any) (relatedRanked, error) {
	if len(args) != rank.without-1 {
		return relatedRanked{}, fmt.Errorf("searchkit: the related rank takes %d arguments before the keys it leaves out, not %d", rank.without-1, len(args))
	}
	var dropped searchDropped
	for rounds := 1; ; rounds++ {
		var ranked relatedRanked
		if err := store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
			var err error
			ranked, err = relatedRankRows(ctx, tx, rank.query, dropped.after(args))
			return err
		}); err != nil {
			return relatedRanked{}, err
		}
		if !callerScreens(tx) {
			return ranked, nil
		}
		kinds, ids := ranked.placed()
		seen, err := callerSeesKeys(ctx, tx, kinds, ids)
		if err != nil {
			return relatedRanked{}, err
		}
		var gone searchDropped
		for at, held := range seen {
			if !held {
				gone.kinds, gone.ids = append(gone.kinds, kinds[at]), append(gone.ids, ids[at])
			}
		}
		if len(gone.ids) == 0 {
			noteRelatedScreen(ctx, rounds, len(dropped.ids))
			return ranked, nil
		}
		dropped.add(gone)
	}
}

var relatedScreenNotes sync.Mutex

func noteRelatedScreen(ctx context.Context, rounds, dropped int) {
	relatedScreenNotes.Lock()
	defer relatedScreenNotes.Unlock()
	noteCallerScreen(ctx, "related", rounds, dropped)
}

func relatedRankRows(ctx context.Context, tx pgx.Tx, query string, args []any) (relatedRanked, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return relatedRanked{}, err
	}
	defer rows.Close()
	var ranked relatedRanked
	for rows.Next() {
		var (
			kind, id string
			score    *float64
			ownLead  *bool
			covers   []string
			place    *int64
		)
		if err := rows.Scan(&kind, &id, &score, &ownLead, &covers, &place); err != nil {
			return relatedRanked{}, err
		}
		ranked.kinds, ranked.ids = append(ranked.kinds, kind), append(ranked.ids, id)
		ranked.scores, ranked.ownLeads, ranked.places = append(ranked.scores, score), append(ranked.ownLeads, ownLead), append(ranked.places, place)
		ranked.covers = append(ranked.covers, covers)
	}
	return ranked, rows.Err()
}

func relatedPage(
	ctx context.Context, tx pgx.Tx, ranked relatedRanked, picked RelatedTerms, project, snippetTerm string, viewer model.Viewer, trees bool,
) (displaymodel.SearchResponse, error) {
	covers, err := json.Marshal(ranked.covers)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	args := []any{picked.TSQuery, project, suggestionSearchDepth, snippetTerm, headlineOptions, 0,
		ranked.kinds, ranked.ids, ranked.scores, ranked.ownLeads, ranked.places, json.RawMessage(covers),
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)}
	var response displaymodel.SearchResponse
	batch := &pgx.Batch{}
	restore := store.QueuePlanCacheMode(batch, "force_generic_plan")
	batch.Queue(relatedPageQuery, args...).Query(func(rows pgx.Rows) error {
		var err error
		response, err = scanSearchRows(rows, relatedSearchQuery(picked.Terms), suggestionSearchDepth, 0, trees)
		return err
	})
	restore()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return displaymodel.SearchResponse{}, err
	}
	return response, nil
}

func relatedSearchQuery(terms []relatedTerm) string {
	words := make([]string, 0, relatedSearchQueryTerms)
	for _, term := range terms[:min(len(terms), relatedSearchQueryTerms)] {
		words = append(words, cmp.Or(term.Surface, term.Lexeme))
	}
	return strings.Join(words, " ")
}
