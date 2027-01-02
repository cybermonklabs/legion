package searchkit

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const searchCallerCandidatesSQL = `select 'comment', seen.id::text from public.comments seen where seen.id = any($1::uuid[])
union all
select 'ask', seen.id::text from public.asks seen where seen.id = any($2::uuid[])`

type searchDropped struct {
	kinds, ids []string
}

func (d searchDropped) after(arguments []any) []any {
	return slices.Concat(arguments, []any{d.kinds, d.ids})
}

func callerReadsCandidates(ctx context.Context, tx pgx.Tx, read searchBM25Read) (searchBM25Read, searchDropped, error) {
	asked := map[string][]string{}
	for place, loose := range read.loose {
		if loose {
			asked[read.kinds[place]] = append(asked[read.kinds[place]], read.ids[place])
		}
	}
	if len(asked) == 0 {
		return read, searchDropped{}, nil
	}
	rows, err := tx.Query(ctx, searchCallerCandidatesSQL, asked["comment"], asked["ask"])
	if err != nil {
		return read, searchDropped{}, err
	}
	kept := map[[2]string]bool{}
	var kind, id string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
		kept[[2]string{kind, id}] = true
		return nil
	}); err != nil {
		return read, searchDropped{}, err
	}
	left, gone := read, searchDropped{}
	left.lists, left.kinds, left.ids, left.written, left.loose = nil, nil, nil, nil, nil
	for place := range read.ids {
		if read.loose[place] && !kept[[2]string{read.kinds[place], read.ids[place]}] {
			gone.kinds, gone.ids = append(gone.kinds, read.kinds[place]), append(gone.ids, read.ids[place])
			continue
		}
		left.lists, left.kinds = append(left.lists, read.lists[place]), append(left.kinds, read.kinds[place])
		left.ids, left.written = append(left.ids, read.ids[place]), append(left.written, read.written[place])
		left.loose = append(left.loose, read.loose[place])
	}
	if len(gone.ids) == 0 {
		return read, searchDropped{}, nil
	}
	return left, gone, nil
}

func keepCallerCandidates(ctx context.Context, tx pgx.Tx, parameters SearchParameters, read searchBM25Read, again searchPick, deadline time.Time) (searchBM25Read, error) {
	if !store.RunsAsRequest(tx) {
		return read, nil
	}
	var dropped searchDropped
	for {
		kept, gone, err := callerReadsCandidates(ctx, tx, read)
		if err != nil {
			return searchBM25Read{path: read.path}, err
		}
		if len(gone.ids) == 0 {
			return kept, nil
		}
		dropped.kinds, dropped.ids = append(dropped.kinds, gone.kinds...), append(dropped.ids, gone.ids...)
		if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
			return searchBM25Read{path: read.path}, err
		}
		if read, err = again(ctx, tx, dropped); err != nil {
			return read, err
		}
	}
}
