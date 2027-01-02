package searchkit

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchCallerCandidatesSQL = `select a.place::int
  from unnest($1::text[], $2::text[]) with ordinality as a(kind, id, place)
 where case a.kind
         when 'comment' then exists (select from public.comments seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
         when 'ask' then exists (select from public.asks seen where seen.id = case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
         else true end`

func readCallerBM25(ctx context.Context, tx pgx.Tx, parameters SearchParameters, deadline time.Time, reset string) (searchBM25Read, error) {
	read, err := readBM25By(ctx, tx, parameters, deadline, reset)
	if err != nil {
		return read, err
	}
	return keepCallerCandidates(ctx, tx, read)
}

func callerReadsCandidates(ctx context.Context, tx pgx.Tx, read searchBM25Read) (searchBM25Read, int, error) {
	var places []int
	var kinds, ids []string
	for place, kind := range read.kinds {
		if kind == "comment" || kind == "ask" {
			places, kinds, ids = append(places, place), append(kinds, kind), append(ids, read.ids[place])
		}
	}
	if len(places) == 0 {
		return read, 0, nil
	}
	rows, err := tx.Query(ctx, searchCallerCandidatesSQL, kinds, ids)
	if err != nil {
		return read, 0, err
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return read, 0, err
	}
	if len(kept) == len(places) {
		return read, 0, nil
	}
	dropped := make(map[int]bool, len(places))
	for _, place := range places {
		dropped[place] = true
	}
	for _, place := range kept {
		delete(dropped, places[place-1])
	}
	left := read
	left.lists, left.kinds, left.ids, left.written = nil, nil, nil, nil
	for place := range read.ids {
		if dropped[place] {
			continue
		}
		left.lists, left.kinds = append(left.lists, read.lists[place]), append(left.kinds, read.kinds[place])
		left.ids, left.written = append(left.ids, read.ids[place]), append(left.written, read.written[place])
	}
	return left, len(dropped), nil
}

func keepCallerCandidates(ctx context.Context, tx pgx.Tx, read searchBM25Read) (searchBM25Read, error) {
	if !store.RunsAsRequest(tx) {
		return read, nil
	}
	kept, _, err := callerReadsCandidates(ctx, tx, read)
	return kept, err
}
