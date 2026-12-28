package graphcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// replayVersionsQuery reads the digest of a block's text once and names it for two versions: the one
// that wrote it, and the next one that changed the block.
func replayVersionsQuery(form versions.Form) string {
	return `
	with indexed as (
		select i.artifact_id, i.version, v.created_at > ` + sizingWindow + ` as inside,
		       coalesce(lead(v.created_at > ` + sizingWindow + `)
		                over (partition by i.artifact_id order by i.version), false) as followed_inside
		from document_indexed_versions i
		join artifact_versions v on v.artifact_id = i.artifact_id and v.number = i.version
	),
	replayed as (select artifact_id, version, inside from indexed where inside or followed_inside),
	changed as (
		select t.artifact_id, t.block_id, t.version, earlier.version as before
		from replayed r
		join document_block_history t on t.artifact_id = r.artifact_id and t.version = r.version
		left join lateral (
			select p.version from document_block_history p
			where p.artifact_id = t.artifact_id and p.block_id = t.block_id and p.version < t.version
			order by p.version desc limit 1
		) earlier on true
		where r.inside
	),
	digests as materialized (
		select h.artifact_id, h.block_id, h.version, h.text_sha256
		from (select artifact_id, block_id, version from changed
		      union select artifact_id, block_id, before from changed) named
		join document_block_history h using (artifact_id, block_id, version)
	)
	select r.artifact_id::text, r.version, 1, a.ref_key, ` + form.TextOf("v") + `, coalesce(` + form.SchemaVersionOf("v") + `, 0),
	       null::text, null::text, null::text
	from replayed r
	join artifact_versions v on v.artifact_id = r.artifact_id and v.number = r.version
	join artifacts a on a.id = r.artifact_id
	union all
	select c.artifact_id::text, c.version, 0, null, null, 0, c.block_id, now_held.text_sha256, was_held.text_sha256
	from changed c
	join digests now_held on now_held.artifact_id = c.artifact_id and now_held.block_id = c.block_id and now_held.version = c.version
	left join digests was_held on was_held.artifact_id = c.artifact_id and was_held.block_id = c.block_id and was_held.version = c.before
	order by 1, 2, 3, 7`
}

type replayedParents struct{ moved, read, unreadable int64 }

func replayParents(ctx context.Context, tx pgx.Tx, form versions.Form) (replayedParents, error) {
	rows, err := tx.Query(ctx, replayVersionsQuery(form))
	if err != nil {
		return replayedParents{}, fmt.Errorf("read the indexed versions of the window: %w", err)
	}
	defer rows.Close()
	var done replayedParents
	var document string
	var earlier *placedVersion
	var changes []blockTextChange
	for rows.Next() {
		var artifactID string
		var version, part, declared int
		var refKey, markdown, blockID, digest, before *string
		if err := rows.Scan(&artifactID, &version, &part, &refKey, &markdown, &declared, &blockID, &digest, &before); err != nil {
			return replayedParents{}, fmt.Errorf("read an indexed version of the window: %w", err)
		}
		if artifactID != document {
			document, earlier, changes = artifactID, nil, changes[:0]
		}
		if part == 0 {
			changes = append(changes, blockTextChange{id: *blockID, digest: digest, earlier: before})
			continue
		}
		done.read++
		later := placeVersion(*refKey, markdown, declared)
		if later == nil {
			done.unreadable++
		}
		if earlier != nil && later != nil {
			done.moved += movedBlocks(earlier, later, changes)
		}
		earlier, changes = later, changes[:0]
	}
	if err := rows.Err(); err != nil {
		return replayedParents{}, fmt.Errorf("read the indexed versions of the window: %w", err)
	}
	return done, nil
}

func installStoreBlockSchema(ctx context.Context, tx pgx.Tx) error {
	absent, err := storeAbsence(ctx, tx)
	if err != nil {
		return err
	}
	held := absent == ""
	if held {
		if err := tx.QueryRow(ctx, `select exists (select 1 from graph_nodes where kind = $1)`,
			schemanodes.KindSupertag).Scan(&held); err != nil {
			return fmt.Errorf("look up the store's type nodes: %w", err)
		}
	}
	if !held {
		return nil
	}
	value, err := schemanodes.Read(ctx, censusSnapshot{tx: tx})
	if err != nil {
		return fmt.Errorf("read the block schema the store's type nodes build: %w", err)
	}
	if err := pmdoc.Install(value); err != nil {
		return fmt.Errorf("install the block schema the store's type nodes build: %w", err)
	}
	return nil
}

type censusSnapshot struct{ tx pgx.Tx }

func (s censusSnapshot) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	return s.tx.Begin(ctx)
}

type blockTextChange struct {
	id              string
	digest, earlier *string
}

type placedVersion struct {
	markdown        string
	blocks          []model.ArtifactBlock
	placed, parents []int
}

func placeVersion(refKey string, markdown *string, declared int) *placedVersion {
	if markdown == nil {
		return nil
	}
	tree, err := versions.Stored{Text: *markdown, SchemaVersion: declared}.Tree()
	if err != nil {
		return nil
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	nodes, placed, parents := refs.PlaceBlocks(refKey, blocks)
	return &placedVersion{markdown: rendered, blocks: nodes, placed: placed, parents: parents}
}

type blockIdentity struct {
	id         string
	digest     string
	occurrence int
}

type blockPlacement struct {
	parent blockIdentity
	held   bool
}

func movedBlocks(earlier, later *placedVersion, changes []blockTextChange) int64 {
	wasNamed, nowNamed := map[string][]string{}, map[string][]string{}
	for _, change := range changes {
		if change.earlier != nil {
			wasNamed[*change.earlier] = append(wasNamed[*change.earlier], change.id)
		}
		if change.digest != nil {
			nowNamed[*change.digest] = append(nowNamed[*change.digest], change.id)
		}
	}
	was := blockIdentities(earlier, wasNamed)
	placedBefore := make(map[blockIdentity]blockPlacement, len(earlier.placed))
	for index, block := range earlier.placed {
		placedBefore[was[block]] = placementOf(was, earlier.parents[index])
	}
	now := blockIdentities(later, nowNamed)
	var moved int64
	for index, block := range later.placed {
		before, both := placedBefore[now[block]]
		if both && placementOf(now, later.parents[index]) != before {
			moved++
		}
	}
	return moved
}

func blockIdentities(version *placedVersion, named map[string][]string) []blockIdentity {
	identities := make([]blockIdentity, len(version.blocks))
	taken := map[string]int{}
	left := map[string]int{}
	for _, index := range version.placed {
		block := &version.blocks[index]
		digest := refs.BlockTextSum(version.markdown[block.From:block.To])
		if ids := named[digest]; taken[digest] < len(ids) {
			identities[index] = blockIdentity{id: ids[taken[digest]]}
			taken[digest]++
			continue
		}
		identities[index] = blockIdentity{digest: digest, occurrence: left[digest]}
		left[digest]++
	}
	return identities
}

func placementOf(identities []blockIdentity, parent int) blockPlacement {
	if parent < 0 {
		return blockPlacement{}
	}
	return blockPlacement{parent: identities[parent], held: true}
}
