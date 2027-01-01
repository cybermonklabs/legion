package graphstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Scope struct {
	Kind, ID string
	Project  string
	Parties  []string
}

func FillScopes(ctx context.Context, tx pgx.Tx, scopes []Scope) (int64, error) {
	if len(scopes) == 0 {
		return 0, nil
	}
	kinds := make([]string, len(scopes))
	ids := make([]string, len(scopes))
	projects := make([]*string, len(scopes))
	parties := make([]*string, len(scopes))
	for index, scope := range scopes {
		kinds[index], ids[index] = scope.Kind, scope.ID
		var err error
		if projects[index], parties[index], err = scopeColumns(&scopes[index].Project, scope.Parties); err != nil {
			return 0, fmt.Errorf("fill the scope of node %s/%s: %w", scope.Kind, scope.ID, err)
		}
	}
	inputs := store.GraphSourceLockInputs{NodeKinds: kinds, NodeIDs: ids, NodeProjects: projects}
	for index, scope := range scopes {
		attribute, value := AttributeProject, scope.Project
		if projects[index] == nil {
			attribute, value = AttributeParties, ""
		}
		appendSourceTuple(&inputs, scope.Kind, scope.ID, attribute, KindValue, value)
	}
	var filled int64
	err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		store.QueueGraphSourceLocks(b, inputs)
		lockScopeNodes(b, kinds, ids)
		b.Queue("fill the scope of graph nodes", `
			with filled as (
				update graph_nodes set
					project_key = scope.project,
					parties = string_to_array(scope.parties, ' ')
				from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as scope(kind, id, project, parties)
				where graph_nodes.kind = scope.kind and graph_nodes.id = scope.id
				  and graph_nodes.project_key is null and graph_nodes.parties is null
				  and (scope.project is not null or scope.parties is not null)
				returning graph_nodes.kind, graph_nodes.id, graph_nodes.project_key, graph_nodes.parties,
					graph_nodes.made_at, graph_nodes.made_by, graph_nodes.source_event
			),
			stated as (
				insert into graph_tuples (`+tupleWriteColumns+`)
				select `+storedTupleColumns+` from `+storedTuples(`select filled.kind as from_kind, filled.id as from_id,
			       case when filled.project_key is not null then '`+AttributeProject+`' else '`+AttributeParties+`' end as kind,
			       '`+KindValue+`' as to_kind, coalesce(filled.project_key, array_to_string(filled.parties, ' ')) as to_id,
			       filled.made_at as at, filled.made_by as who, filled.source_event, null::bigint as legacy_source_seq, true as asserted,
			       filled.project_key as project
			from filled`, projectInRow)+`
				order by from_kind, from_id
				on conflict do nothing
			)
			select count(*) from filled
		`, kinds, ids, projects, parties).QueryRow(func(row pgx.Row) error { return row.Scan(&filled) })
		return nil
	})
	if err != nil {
		return 0, err
	}
	return filled, nil
}

func lockScopeNodes(b *store.WriteBatch, kinds, ids []string) {
	b.QueueLockWait("lock the nodes whose scope the write fills", `
		select 1 from graph_nodes held
		join unnest($1::text[], $2::text[]) as named(kind, id) on named.kind = held.kind and named.id = held.id
		order by held.kind, held.id
		for no key update of held
	`, kinds, ids)
}
