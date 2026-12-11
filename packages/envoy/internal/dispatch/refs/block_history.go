package refs

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CanReadBlockHistory checks the owning document's project or conversation access and both
// the document's and the block's visibility before any history is given to who. VisibleKind
// admits a gone row only to the readers its visibility admits, including its reserved author.
// A version belongs to the same document and has the same project access as that document.
func CanReadBlockHistory(ctx context.Context, q store.Queryer, who model.Actor, documentID, nodeID string) (bool, error) {
	viewer, err := access.Resolve(ctx, q, who)
	if err != nil {
		return false, err
	}
	var readable bool
	if err := q.QueryRow(ctx, `
		select exists (
			select 1 from artifacts history_document where history_document.id = $1::uuid
			and `+access.DocumentClause("history_document", "$3")+`
			and `+VisibleKind("artifact", "history_document.ref_key", "$4")+`
			and `+VisibleKind(BlockNodeKind, "$2", "$4")+`
		)
	`, documentID, nodeID, access.VisibilityArgument(viewer), VisibilityArg(who)).Scan(&readable); err != nil {
		return false, fmt.Errorf("authorize block history of %s: %w", nodeID, err)
	}
	return readable, nil
}

// LastHeldBlockVersion is the newest existing indexed version below the block's removal
// that actually held it. It returns zero, without reading history, when who may not read the
// owning document or see the block. A current block and a block with no readable indexed text
// also return zero. Document versions written by a build that did not index blocks are skipped.
func LastHeldBlockVersion(ctx context.Context, q store.Queryer, who model.Actor, documentID, nodeID, blockID string) (int, error) {
	readable, err := CanReadBlockHistory(ctx, q, who, documentID, nodeID)
	if err != nil || !readable {
		return 0, err
	}
	var version *int
	if err := q.QueryRow(ctx, `
		select max(held.version) from document_indexed_versions held
		join artifact_versions recorded on recorded.artifact_id = held.artifact_id and recorded.number = held.version
		where held.artifact_id = $1::uuid
		and held.version <= `+indexedBelowSQL("$1", removedAtSQL("$1", "$2"))+`
		and not exists (select 1 from document_blocks current_block where current_block.artifact_id = $1 and current_block.block_id = $2)
		and (select text from document_block_texts held_text
			where held_text.artifact_id = $1 and held_text.block_id = $2 and held_text.version <= held.version
			order by held_text.version desc limit 1) is not null
	`, documentID, blockID).Scan(&version); err != nil {
		return 0, fmt.Errorf("read the last indexed version holding block %s: %w", nodeID, err)
	}
	if version == nil {
		return 0, nil
	}
	at, err := BlockTextAt(ctx, q, documentID, blockID, *version)
	if err != nil || !at.Exists || !at.Indexed || at.Text == nil {
		return 0, err
	}
	return *version, nil
}
