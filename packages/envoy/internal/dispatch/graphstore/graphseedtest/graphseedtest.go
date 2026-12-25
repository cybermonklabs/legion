package graphseedtest

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SeedAuthorOnly(ctx context.Context, tx pgx.Tx, nodes ...graphstore.Node) error {
	attributes := graphstore.BaseAttributeValues([...]string{`node.visibility`, `node.state`, `node.project_key`, `node.parties_value`})
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, node := range nodes {
			args, err := authorOnlyParams(node)
			if err != nil {
				return err
			}
			b.Queue(fmt.Sprintf("seed %s %s reserved for its author", node.Kind, node.ID), `
				with node as (
					select $1::text as kind, $2::text as id, $3::text as supertag, $4::text as visibility, $5::text as state,
					       $6::jsonb as attributes, $7::timestamptz as made_at, $8::jsonb as made_by, $9::bigint as source_event,
					       $10::text as project_key, $11::text[] as parties, $12::text as parties_value
				),
				reserved as (
					update graph_nodes set visibility = node.visibility
					from node
					where graph_nodes.kind = node.kind and graph_nodes.id = node.id and graph_nodes.visibility <> node.visibility
					returning graph_nodes.kind
				),
				made as (
					insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
					select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties
					from node
					on conflict (kind, id) do nothing
					returning kind
				)
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
				select node.kind, node.id, attribute.kind, $13::text, attribute.value, node.made_at, node.made_by, node.source_event, null, true
				from node
				cross join lateral (values
					`+attributes+`
				) as attribute(bit, ordinal, kind, value)
				where attribute.value is not null
				  and (exists (select 1 from made) or (attribute.ordinal = 0 and exists (select 1 from reserved)))
				order by attribute.ordinal
			`, args...)
		}
		return nil
	})
}

// SeedNodes writes each node the store does not hold yet, with the value tuples of its base
// attributes, as graphstore's writer states a node it makes; a node the store holds stays as it is.
func SeedNodes(ctx context.Context, tx pgx.Tx, nodes ...graphstore.Node) error {
	attributes := graphstore.BaseAttributeValues([...]string{`node.visibility`, `node.state`, `node.project_key`, `node.parties_value`})
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, node := range nodes {
			args, err := nodeParams(node)
			if err != nil {
				return err
			}
			b.Queue(fmt.Sprintf("seed %s %s", node.Kind, node.ID), `
				with node as (
					select $1::text as kind, $2::text as id, $3::text as supertag, $4::text as visibility, $5::text as state,
					       $6::jsonb as attributes, $7::timestamptz as made_at, $8::jsonb as made_by, $9::bigint as source_event,
					       $10::text as project_key, $11::text[] as parties, $12::text as parties_value
				),
				made as (
					insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
					select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties
					from node
					on conflict (kind, id) do nothing
					returning kind
				)
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
				select node.kind, node.id, attribute.kind, $13::text, attribute.value, node.made_at, node.made_by, node.source_event, null, true
				from node
				cross join lateral (values
					`+attributes+`
				) as attribute(bit, ordinal, kind, value)
				where attribute.value is not null and exists (select 1 from made)
				order by attribute.ordinal
			`, args...)
		}
		return nil
	})
}

// SeedTuples appends each tuple as its test states it.
func SeedTuples(ctx context.Context, tx pgx.Tx, tuples ...graphstore.Tuple) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, tuple := range tuples {
			who, err := json.Marshal(tuple.Who.Recorded())
			if err != nil {
				return fmt.Errorf("encode the writer of %s %s %s: %w", tuple.FromKind, tuple.FromID, tuple.Kind, err)
			}
			b.Queue(fmt.Sprintf("seed %s %s %s %s %s", tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID), `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
				values ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10)
			`, tuple.FromKind, tuple.FromID, tuple.Kind, tuple.ToKind, tuple.ToID, tuple.At, who, tuple.SourceEvent,
				tuple.LegacySourceSeq, tuple.Asserted)
		}
		return nil
	})
}

func authorOnlyParams(node graphstore.Node) ([]any, error) {
	node.Visibility = graphstore.VisibilityAuthor
	return nodeParams(node)
}

func nodeParams(node graphstore.Node) ([]any, error) {
	madeBy, err := json.Marshal(node.MadeBy.Recorded())
	if err != nil {
		return nil, fmt.Errorf("encode the writer of %s %s: %w", node.Kind, node.ID, err)
	}
	attributes := []byte("{}")
	if node.Attributes != nil {
		if attributes, err = json.Marshal(node.Attributes); err != nil {
			return nil, fmt.Errorf("encode the attributes of %s %s: %w", node.Kind, node.ID, err)
		}
	}
	var project, partiesValue *string
	if node.Project != "" {
		project = &node.Project
	}
	var parties []string
	if len(node.Parties) > 0 {
		parties = node.Parties
		value, err := graphstore.PartiesValue(node.Parties)
		if err != nil {
			return nil, fmt.Errorf("the parties of %s %s: %w", node.Kind, node.ID, err)
		}
		partiesValue = &value
	}
	return []any{node.Kind, node.ID, node.Supertag, node.Visibility, node.State, attributes, node.MadeAt, madeBy,
		node.SourceEvent, project, parties, partiesValue, graphstore.KindValue}, nil
}

func AuthoredFacts(node graphstore.Node, tuples []graphstore.Tuple) ([]graphstore.Node, []graphstore.Tuple, error) {
	authors, facts, named := graphstore.AuthorFacts(node.Kind, node.ID, node.MadeBy, node.MadeAt, node.SourceEvent)
	if !named {
		return nil, nil, fmt.Errorf("the writer %+v of %s %s names nobody", node.MadeBy, node.Kind, node.ID)
	}
	for index := range authors {
		authors[index].Restates = true
	}
	stated := make([]graphstore.Tuple, 0, len(tuples)+len(facts))
	for _, tuple := range tuples {
		tuple.FromKind, tuple.FromID = node.Kind, node.ID
		tuple.At, tuple.Who, tuple.SourceEvent, tuple.Asserted = node.MadeAt, node.MadeBy, node.SourceEvent, true
		stated = append(stated, tuple)
	}
	return authors, append(stated, facts...), nil
}

func SeedSupertags(ctx context.Context, tx pgx.Tx, names ...string) error {
	if _, err := tx.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'supertag', named.id, 'supertag', 'project', 'live', '{}', now(), '{"kind": "system", "id": "graphstore-test"}', 0
		from unnest($1::text[]) as named(id)
		on conflict (kind, id) do nothing`, names); err != nil {
		return fmt.Errorf("seed the supertags %v: %w", names, err)
	}
	return nil
}
