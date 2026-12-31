package docs

import (
	"context"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func typedSources(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, settled *askBlockSources) refs.TypedSources {
	return refs.TypedSources{
		Authors: func(ids []string) (map[string]model.Actor, error) {
			return blockAuthors(ctx, tx, artifactID, ids, settled)
		},
		Shown: func(ids []string) (map[string]refs.ShownAsk, error) {
			return readingShownAsks(ctx, tx, artifactID, tree, ids)
		},
	}
}

func blockAuthors(ctx context.Context, tx pgx.Tx, artifactID string, ids []string, settled *askBlockSources) (map[string]model.Actor, error) {
	authors := make(map[string]model.Actor, len(ids))
	ledger := ledgerFrom(ctx)
	if ledger != nil {
		if seed, seeded := ledger.seeds[artifactID]; seeded {
			for _, id := range ids {
				authors[id] = seed.actor
			}
			return authors, nil
		}
	}
	var written map[string]model.Actor
	if write := ledger.liveWriteFor(artifactID); write != nil && write.actor != nil {
		written = writtenAskAuthors(write)
	}
	var rest []string
	for _, id := range ids {
		if actor, own := written[id]; own {
			authors[id] = actor
		} else {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return authors, nil
	}
	sources := settled
	if sources == nil {
		recorded, err := readRecordedAskAuthors(ctx, tx, artifactID)
		if err != nil {
			return nil, err
		}
		sources = &askBlockSources{recorded: recorded}
	}
	var unnamed []string
	for _, id := range rest {
		if actor, named := sources.author(id, model.Actor{}); named && (actor.Kind != "" || actor.ID != "") {
			authors[id] = actor
		} else {
			unnamed = append(unnamed, id)
		}
	}
	if len(unnamed) == 0 {
		return authors, nil
	}
	first, err := firstVersionAuthors(ctx, tx, artifactID, unnamed)
	if err != nil {
		return nil, err
	}
	maps.Copy(authors, first)
	return authors, nil
}

func firstVersionAuthors(ctx context.Context, tx pgx.Tx, artifactID string, ids []string) (map[string]model.Actor, error) {
	rows, err := tx.Query(ctx, `
		select first.block_id, v.authors
		from (
			select t.block_id, min(t.version) as version from document_block_history t
			where t.artifact_id = $1::uuid and t.block_id = any($2::text[])
			group by t.block_id
		) first
		join artifact_versions v on v.artifact_id = $1::uuid and v.number = first.version
		where case when jsonb_typeof(v.authors) = 'array' then jsonb_array_length(v.authors) end = 1
	`, artifactID, ids)
	if err != nil {
		return nil, fmt.Errorf("read the first versions of the blocks of %s: %w", artifactID, err)
	}
	defer rows.Close()
	authors := make(map[string]model.Actor, len(ids))
	for rows.Next() {
		var id string
		var written []model.Actor
		if err := rows.Scan(&id, &written); err != nil {
			return nil, fmt.Errorf("scan the first version of a block of %s: %w", artifactID, err)
		}
		if kind, _, proved := graphstore.AuthorOf(written[0]); proved && kind == graphstore.KindSession {
			authors[id] = written[0]
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the first versions of the blocks of %s: %w", artifactID, err)
	}
	return authors, nil
}
