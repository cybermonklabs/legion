package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type listedVersionBlock struct {
	model.ArtifactBlock
	Sum            string                    `json:"sum,omitempty"`
	AskWording     string                    `json:"ask_wording,omitempty"`
	MentionExcerpt *refs.BlockMentionExcerpt `json:"mention_excerpt,omitempty"`
}

func queueVersionListing(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, carried bool, blocks []model.ArtifactBlock, tree *pmdoc.Node, citations map[int]refs.BlockMentionExcerpt) error {
	listing := make([]listedVersionBlock, len(blocks))
	var wordings map[string]string
	if !carried {
		wordings = copyWordings(tree)
	}
	for at, block := range blocks {
		if block.From < 0 || block.To < block.From || block.To > len(markdown) {
			return fmt.Errorf("invalid block range in document %s version %d: [%d,%d) in %d bytes", artifactID, number, block.From, block.To, len(markdown))
		}
		listing[at].ArtifactBlock = block
		if !carried {
			listing[at].Sum = refs.BlockTextSum(markdown[block.From:block.To])
			listing[at].AskWording = wordings[block.ID]
			if excerpt, cited := citations[at]; cited {
				listing[at].MentionExcerpt = &excerpt
			}
		}
	}
	encoded, err := json.Marshal(listing)
	if err != nil {
		return fmt.Errorf("encode the block listing of %s version %d: %w", artifactID, number, err)
	}
	if ledger := queueFor(ctx, tx); ledger != nil && !carried {
		if ledger.firstDeferredIndex == nil {
			ledger.firstDeferredIndex = make(map[string]int)
		}
		if first, pending := ledger.firstDeferredIndex[artifactID]; !pending || number < first {
			ledger.firstDeferredIndex[artifactID] = number
		}
	}
	var sourceSum *string
	if !carried {
		sourceSum = new(refs.BlockTextSum(markdown))
	}
	if err := writeExec(ctx, tx, fmt.Sprintf("record the block listing of %s version %d", artifactID, number), `
		insert into document_version_listings (artifact_id, version, carried, blocks, markdown_sha256, schema_version)
		values ($1::uuid, $2, $3, $4, $5, case when $3 then null else coalesce((
			select `+versions.SchemaVersionOf("v")+` from artifact_versions v where v.artifact_id = $1 and v.number = $2
		), 0) end)
		on conflict (artifact_id, version) do update set carried = excluded.carried, blocks = excluded.blocks,
			markdown_sha256 = excluded.markdown_sha256, schema_version = excluded.schema_version`, artifactID, number, carried, encoded, sourceSum); err != nil {
		return err
	}
	if len(wordings) == 0 {
		return nil
	}
	return writeExec(ctx, tx, "carry validated copy claims through unchanged questions", `
		update document_block_copy_claims c set version = $2, block_sum = listed.sum
		from (
			select id, min(type) as type, min(sum) as sum, min(ask_wording) as ask_wording
			from jsonb_to_recordset($3::jsonb) as blocks(id text, type text, sum text, ask_wording text)
			group by id having count(*) = 1
		) listed
		where c.artifact_id = $1 and c.version = $2 - 1
		and c.block_id = listed.id and c.block_type = listed.type and c.ask_wording = listed.ask_wording`, artifactID, number, encoded)
}

func copyWordings(tree *pmdoc.Node) map[string]string {
	var wordings map[string]string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		block, err := parseAskBlock(node)
		if err != nil {
			return true
		}
		if wordings == nil {
			wordings = map[string]string{}
		}
		wordings[block.id] = askWordingDigest(block)
		return true
	})
	return wordings
}

func askWordingDigest(block askBlock) string {
	content, err := json.Marshal(model.AskEditPrevious{
		Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency,
	})
	if err != nil {
		return ""
	}
	return refs.BlockTextSum(string(content))
}

func queueDeferredCopies(b *store.WriteBatch, artifactID string, version int, pending map[string]validatedBlockCopy, at time.Time, who model.Actor, cause int64) error {
	var ids, sources, types, wordings, cleared []string
	for _, id := range slices.Sorted(maps.Keys(pending)) {
		copy := pending[id]
		if copy.source == "" {
			cleared = append(cleared, id)
			continue
		}
		ids = append(ids, id)
		sources = append(sources, copy.source)
		types = append(types, copy.blockType)
		wordings = append(wordings, copy.wording)
	}
	if len(cleared) > 0 {
		b.Queue("discard deferred copy claims cleared by settlement", `
			delete from document_block_copy_claims
			where artifact_id = $1 and version <= $2 and block_id = any($3::text[])`, artifactID, version, cleared)
	}
	if len(ids) == 0 {
		return nil
	}
	actor, err := json.Marshal(who.Recorded())
	if err != nil {
		return err
	}
	const continued = `c.version >= excluded.version - 1 and c.ask_id = excluded.ask_id
		and c.block_type = excluded.block_type and c.ask_wording = excluded.ask_wording`
	b.Queue("keep validated copy claims for the deferred index", `
		with placements as materialized (
			select b.id, min(b.type) as type, min(b.sum) as sum, min(b.ask_wording) as ask_wording
			from document_version_listings v
			cross join lateral jsonb_to_recordset(v.blocks) as b(id text, type text, sum text, ask_wording text)
			where v.artifact_id = $1 and v.version = $2 and not v.carried and b.id = any($3::text[])
			group by b.id having count(*) = 1
		)
		insert into document_block_copy_claims as c
		    (artifact_id, block_id, version, ask_id, block_type, block_sum, ask_wording, at, who, source_event)
		select a.id, p.id, $2, copies.ask_id::uuid, p.type, p.sum, p.ask_wording, $7, $8,
		       case when $9::bigint = $10::bigint then `+store.LatestEventID+` else $9 end
		from artifacts a
		cross join unnest($3::text[], $4::text[], $5::text[], $6::text[]) as copies(id, ask_id, type, wording)
		join placements p on p.id = copies.id and p.type = copies.type and p.ask_wording = copies.wording
		where a.id = $1 and octet_length(a.ref_key) + 1 + octet_length(p.id) <= $11
		on conflict (artifact_id, block_id) do update
		set version = excluded.version, ask_id = excluded.ask_id, block_type = excluded.block_type,
		    block_sum = excluded.block_sum, ask_wording = excluded.ask_wording,
		    at = case when `+continued+` then c.at else excluded.at end,
		    who = case when `+continued+` then c.who else excluded.who end,
		    source_event = case when `+continued+` then c.source_event else excluded.source_event end
		where c.version <= excluded.version`,
		artifactID, version, ids, sources, types, wordings, at, actor, cause, graphstore.LatestEvent, refs.MaxBlockNodeBytes)
	return nil
}

func deferredCopyClaims(ctx context.Context, tx pgx.Tx, artifactID string, version int) ([]graphstore.Claim, error) {
	var claims []graphstore.Claim
	batch := &pgx.Batch{}
	restore := func() {}
	if !underWholeVersionBound(ctx) {
		restore = store.QueueStatementTimeout(batch, wholeVersionStatementTimeout)
	}
	batch.Queue(`
		select c.ask_id::text, c.at, c.who, c.source_event, d.node_address, a.state, a.resolution
		from document_block_copy_claims c
		join document_blocks d on d.artifact_id = c.artifact_id and d.block_id = c.block_id
			and d.type = c.block_type and d.text_sha256 = c.block_sum
		join document_indexed_versions i on i.artifact_id = c.artifact_id and i.version = c.version
		join document_block_versions f on f.artifact_id = c.artifact_id and f.version = c.version and f.store_version = c.version
		join graph_nodes n on n.kind = d.node_kind and n.id = d.node_address and n.state <> $3
		join artifacts target on target.id = c.artifact_id
		join asks a on a.id = c.ask_id
		join artifacts source on source.id = a.block_artifact_id and source.id <> target.id
		where c.artifact_id = $1 and c.version = $2 and d.node_kind = $4
		and (source.issue_key = target.issue_key
		  or source.issue_key is null and target.issue_key is null
		     and source.session_id is null and target.session_id is null
		     and source.project_key = target.project_key)
		order by c.block_id`, artifactID, version, graphstore.StateGone, refs.BlockNodeKind).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var source model.Ask
			claim := graphstore.Claim{FromKind: refs.BlockNodeKind, Kind: graphstore.TupleCopiedFrom, ToKind: graphstore.KindAsk}
			if err := rows.Scan(&claim.ToID, &claim.At, &claim.Who, &claim.SourceEvent, &claim.FromID, &source.State, &source.Resolution); err != nil {
				return err
			}
			if !settlementRetracted(source) && !deleteWithdrawn(source) {
				claims = append(claims, claim)
			}
		}
		return rows.Err()
	})
	restore()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return claims, nil
}

func readVersionListing(ctx context.Context, tx pgx.Tx, artifactID string, number int, carried bool) ([]model.ArtifactBlock, bool, error) {
	var encoded []byte
	err := tx.QueryRow(ctx, `
		select l.blocks from document_version_listings l
		join artifact_versions v on v.artifact_id = l.artifact_id and v.number = l.version
		where l.artifact_id = $1::uuid and l.version = $2 and l.carried = $3
		  and (l.carried or (
		    l.markdown_sha256 = artifact_version_text_sha256(l.artifact_id, l.version)
		    and l.schema_version = coalesce(`+versions.SchemaVersionOf("v")+`, 0)))`,
		artifactID, number, carried).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read the block listing of %s version %d: %w", artifactID, number, err)
	}
	var rows []listedVersionBlock
	if err := json.Unmarshal(encoded, &rows); err != nil {
		return nil, false, fmt.Errorf("decode the block listing of %s version %d: %w", artifactID, number, err)
	}
	blocks := make([]model.ArtifactBlock, len(rows))
	for at, row := range rows {
		blocks[at] = row.ArtifactBlock
	}
	return blocks, true, nil
}

func blockReplayStart(ctx context.Context, tx pgx.Tx, artifactID string) (base, first int, err error) {
	err = tx.QueryRow(ctx, `
		select coalesce((select max(version) from document_indexed_versions where artifact_id = $1), 0),
		       coalesce((select min(v.number) from artifact_versions v
		                 where v.artifact_id = $1 and `+versions.IsDocument("v")+`), 0)`,
		artifactID).Scan(&base, &first)
	if err != nil {
		return 0, 0, fmt.Errorf("read the versions owed by %s: %w", artifactID, err)
	}
	if base != 0 {
		first = base + 1
	}
	return base, first, nil
}

// advanceBlockReplay writes at most one old version. Its caller commits before taking the
// owner lock for the next step, and decides whether the latest version is still owed then.
func advanceBlockReplay(ctx context.Context, tx pgx.Tx, artifactID string, latest int) (bool, error) {
	base, next, err := blockReplayStart(ctx, tx, artifactID)
	if err != nil || next == 0 || next >= latest {
		return false, err
	}
	previous, err := refs.ReadBlockReplay(ctx, tx, artifactID, base, latest)
	if err != nil {
		return false, err
	}
	if previous != nil {
		next = previous.Version + 1
		if next >= latest {
			return false, nil
		}
	}
	listing, listed, err := readVersionListing(ctx, tx, artifactID, next, false)
	if err != nil {
		return false, err
	}
	metadata, stored, err := versions.Version(ctx, tx, artifactID, next)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, next)
	if err != nil {
		return false, err
	}
	var index refs.BlockIndex
	if previous == nil {
		index, err = heldBlockIndex(ctx, tx, artifactID)
		if err != nil {
			return false, err
		}
	}
	queue, err := refs.QueueBlockReplay(ctx, tx, index, previous, base, record, artifactID, next, metadata.CreatedAt, stored, listing, listed)
	if err != nil {
		return false, err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queue(b)
		return nil
	}); err != nil {
		return false, err
	}
	return true, nil
}
