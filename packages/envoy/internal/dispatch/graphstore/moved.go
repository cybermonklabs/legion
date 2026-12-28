package graphstore

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const TupleMovedTo = "moved_to"

const MovedToHops = 8

type Moved struct {
	Address, Ask, Lens string
}

func MovedTo(ctx context.Context, q store.Queryer, address string) (Moved, bool, error) {
	if !strings.Contains(address, "#") {
		var lens *string
		if err := q.QueryRow(ctx, `select block_moved_to($1)`, address).Scan(&lens); err != nil {
			return Moved{}, false, fmt.Errorf("follow the moves of %s: %w", address, err)
		}
		if lens == nil {
			return Moved{}, false, nil
		}
		return Moved{Address: "dispatch://" + KindLens + "/" + *lens, Lens: *lens}, true, nil
	}
	var kind, id, issue, project, slug *string
	if err := q.QueryRow(ctx, `
		select reach.kind, reach.id, k.issue_key, a.project_key, a.slug
		from (
			select moved.kind, moved.id, case when moved.kind = '`+KindAsk+`' then moved.id::uuid end as ask_id
			from moved_to_reach($1) moved offset 0
		) reach
		left join asks k on k.id = reach.ask_id
		left join artifacts a on a.id = k.block_artifact_id
	`, address).Scan(&kind, &id, &issue, &project, &slug); err != nil {
		return Moved{}, false, fmt.Errorf("follow the moves of %s: %w", address, err)
	}
	switch {
	case kind == nil || id == nil:
		return Moved{}, false, nil
	case *kind != KindAsk:
		return Moved{Address: *id}, true, nil
	case issue != nil:
		return Moved{Address: "dispatch://" + *issue + "/ask/" + *id, Ask: *id}, true, nil
	case project != nil && slug != nil && *project != "" && *slug != "":
		return Moved{Address: "dispatch://" + *project + "/artifact/" + *slug + "/ask/" + *id, Ask: *id}, true, nil
	}
	return Moved{Ask: *id}, true, nil
}
