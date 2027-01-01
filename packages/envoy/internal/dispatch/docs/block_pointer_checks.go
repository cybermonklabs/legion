package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type pointerCallerKey struct{}

type pointerCaller struct {
	actor  model.Actor
	reader func(context.Context) (model.Actor, error)
}

// Resolve the viewer only when an owed index could admit the pointer so malformed requests fail first.
func WithPointerCaller(ctx context.Context, caller model.Actor, reader func(context.Context) (model.Actor, error)) context.Context {
	return context.WithValue(ctx, pointerCallerKey{}, pointerCaller{actor: caller, reader: reader})
}

// BlockIndexOwedError refuses a new pointer that the block index does not admit, at a block of a
// document whose newest version is not indexed. That version can hold the block, or hold it with
// another type, so the same write can land later.
type BlockIndexOwedError struct {
	Document, Block string
	Version         int
}

func (e *BlockIndexOwedError) Error() string {
	return fmt.Sprintf("the server cannot check %s: version %d of %s is not in the block index", e.Block, e.Version, e.Document)
}

// refuseBlockPointers refuses each pointer that no index can make valid. owed is a pointer that an owed index can
// still make valid.
func refuseBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) (owed *BlockIndexOwedError, err error) {
	refused := pmdoc.CheckBlockPointers(tree, prior, func(pointers []pmdoc.BlockPointer) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(pointerCaller)
		writing, found, err := refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller.actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		indexed, err := markOwedTargets(ctx, tx, writing.Document, pointers, found, caller.reader)
		if err != nil || !indexed {
			return writing, found, err
		}
		// The pass can index a document between the read of its types and that of what it owes.
		_, again, err := refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller.actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		for nodeID, target := range found {
			if target.Unsettled != nil {
				again[nodeID] = target
			}
		}
		return writing, again, nil
	})
	if refused != nil && !errors.As(refused, &owed) {
		return nil, refused
	}
	if err := pmdoc.CheckRequirementNodes(tree, prior, func(ids []string) (string, map[string]bool, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil || address.IssueKey == "" {
			return "", nil, err
		}
		ancestors, err := refs.WritingAncestors(ctx, tx, address)
		if err != nil {
			return "", nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(pointerCaller)
		readable, err := refs.ReadableIssues(ctx, tx, caller.actor, ancestors)
		if err != nil {
			return "", nil, err
		}
		held, err := graphstore.RequirementsOfIssues(ctx, tx, append([]string{address.IssueKey}, readable...), ids)
		return address.IssueKey, held, err
	}); err != nil {
		return nil, err
	}
	if err := pmdoc.CheckIssueTies(tree, prior, func() (string, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return "", err
		}
		return address.IssueKey, nil
	}); err != nil {
		return nil, err
	}
	return owed, nil
}

// markOwedTargets marks each target that found does not admit and that an owed index can still give
// its type. indexed says that such a target stands in a document that owes no index.
func markOwedTargets(ctx context.Context, tx pgx.Tx, written string, pointers []pmdoc.BlockPointer, found map[string]pmdoc.BlockTarget, readerOf func(context.Context) (model.Actor, error)) (indexed bool, err error) {
	if readerOf == nil {
		// A write that the server makes for itself carries no caller, and nobody sends it again.
		return false, nil
	}
	documents := map[string]refs.OwedBlock{}
	for _, pointer := range pointers {
		nodeID := text.TargetID(pointer.Target)
		target, stands := found[nodeID]
		// The written document's blocks are the write's own, so a type found there is final.
		if !stands || target.Document == written || pointer.Admits(target) {
			continue
		}
		owed, asked := documents[target.Document]
		if !asked {
			reader, err := readerOf(ctx)
			if err != nil {
				return false, err
			}
			var owes bool
			if owed, owes, err = refs.OwedBlockNode(ctx, tx, reader, nodeID); err != nil {
				return false, err
			}
			documents[target.Document] = owed
			indexed = indexed || !owes
		}
		// A document that the caller may not see answers as one that does not exist. A retired one
		// gets no index, so a retry would be refused for ever.
		if owed.Seen && !owed.Retired {
			target.Unsettled = &BlockIndexOwedError{
				Document: owed.Node.Document, Block: refs.BlockRef(owed.Node.Document, pointer.Target.Block), Version: owed.Version,
			}
			found[nodeID] = target
		}
	}
	return indexed, nil
}

func addressOfDocument(ctx context.Context, tx pgx.Tx, artifactID string) (refs.DocumentAddress, error) {
	if address, pending := pendingArtifact(ctx, artifactID); pending {
		return address, nil
	}
	var address refs.DocumentAddress
	var issueKey *string
	if err := tx.QueryRow(ctx, `
		select coalesce(ref_key, ''), issue_key, coalesce(project_key, ''), coalesce(session_id, '')
		from artifacts where id = $1
	`, artifactID).Scan(&address.RefKey, &issueKey, &address.Project, &address.Session); err != nil {
		return refs.DocumentAddress{}, fmt.Errorf("read the address of document %s: %w", artifactID, err)
	}
	if issueKey != nil {
		address.IssueKey = *issueKey
	}
	return address, nil
}
