package searchkit

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchCallerSeesSQL = `select k.at from unnest($1::text[], $2::text[]) with ordinality as k(kind, id, at)
 where case k.kind
         when 'issue' then exists (select from public.issues seen where seen.key = k.id)
         when 'document' then exists (select from public.artifacts seen where seen.id = case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end)
         when 'comment' then exists (select from public.comments seen where seen.id = case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end)
         when 'ask' then exists (select from public.asks seen where seen.id = case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end)
         when 'message' then exists (select from public.messages seen where seen.id = case when pg_input_is_valid(k.id, 'uuid') then k.id::uuid end)
         else false end`

type searchDropped struct {
	kinds, ids []string
}

func (d searchDropped) after(arguments []any, more ...any) []any {
	return slices.Concat(arguments, []any{d.kinds, d.ids}, more)
}

func (d *searchDropped) add(gone searchDropped) {
	d.kinds, d.ids = append(d.kinds, gone.kinds...), append(d.ids, gone.ids...)
}

func callerScreens(tx pgx.Tx) bool {
	return store.RunsAsRequest(tx)
}

func callerSeesKeys(ctx context.Context, tx pgx.Tx, kinds, ids []string) ([]bool, error) {
	seen := make([]bool, len(ids))
	if !callerScreens(tx) {
		for at := range seen {
			seen[at] = true
		}
		return seen, nil
	}
	if len(ids) == 0 {
		return seen, nil
	}
	batch := &pgx.Batch{}
	restore := store.QueuePlanCacheMode(batch, "force_generic_plan")
	batch.Queue(searchCallerSeesSQL, kinds, ids).Query(func(rows pgx.Rows) error {
		var at int64
		_, err := pgx.ForEachRow(rows, []any{&at}, func() error {
			seen[at-1] = true
			return nil
		})
		return err
	})
	restore()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return seen, nil
}

func callerReadsCandidates(ctx context.Context, tx pgx.Tx, read searchBM25Read) (searchBM25Read, searchDropped, error) {
	seen, err := callerSeesKeys(ctx, tx, read.kinds, read.ids)
	if err != nil {
		return read, searchDropped{}, err
	}
	left, gone := read, searchDropped{}
	left.lists, left.kinds, left.ids, left.written = nil, nil, nil, nil
	for place, kind := range read.kinds {
		if !seen[place] {
			gone.kinds, gone.ids = append(gone.kinds, kind), append(gone.ids, read.ids[place])
			continue
		}
		left.lists, left.kinds = append(left.lists, read.lists[place]), append(left.kinds, kind)
		left.ids, left.written = append(left.ids, read.ids[place]), append(left.written, read.written[place])
	}
	if len(gone.ids) == 0 {
		return read, searchDropped{}, nil
	}
	return left, gone, nil
}

func keepCallerCandidates(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, again searchPick, deadline time.Time) (searchBM25Read, error) {
	if again == nil || !callerScreens(tx) {
		return read, nil
	}
	var dropped searchDropped
	for rounds := 1; ; rounds++ {
		kept, gone, err := callerReadsCandidates(ctx, tx, read)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		if len(gone.ids) == 0 {
			noteCallerScreen(ctx, "pick", rounds, len(dropped.ids))
			return kept, nil
		}
		dropped.add(gone)
		if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
			return searchBM25Read{path: read.path}, err
		}
		path := read.path
		if err := store.AsOwner(ctx, tx, store.OwnerPicksSearchCandidates, func(tx pgx.Tx) error {
			read, err = again(ctx, tx, dropped)
			return err
		}); err != nil {
			return searchBM25Read{path: path}, err
		}
	}
}

func noteCallerScreen(ctx context.Context, what string, rounds, dropped int) {
	SearchTraceOf(ctx).noteCallerScreen(what, rounds, dropped)
	if rounds > 1 {
		slog.InfoContext(ctx, "search read its candidates again without the keys that the caller's role does not read",
			"step", what, "rounds", rounds, "dropped", dropped)
	}
}
