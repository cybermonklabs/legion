package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrSeedOvertaken answers a write of a prepared seed (SeedPrepared) that an install of another
// block schema overtook: the seed's text was parsed, checked and rendered under a schema the server
// no longer serves. The write stored nothing, so its caller prepares the text again.
var ErrSeedOvertaken = errors.New("an install changed the block schema that the seed's text was prepared under")

// PreparedSeed is the text of a new document, parsed, rendered, held to every rule that the text
// alone decides, and encoded as the update the document's history starts from. Service.PrepareSeed
// makes it under one block schema (Schema), with no lock, and Service.SeedPrepared writes it.
type PreparedSeed struct {
	schema        pmdoc.Schema
	rendered      renderedTree
	read          pmdoc.WrittenReadBack
	update        []byte
	askBlocks     map[string]struct{}
	schemaVersion int
}

// Schema is the block schema that the text was prepared under.
func (p PreparedSeed) Schema() pmdoc.Schema { return p.schema }

// PrepareSeed does the part of a seed that needs neither the document's address nor the store: it
// parses and renders markdown, holds it to every rule that the text alone decides, and encodes it.
// A write that creates a document calls it before the transaction that locks the document's owner,
// so a long text is worked on while no other write waits. A call on a joined context keeps that
// write's session from ending as idle.
func (s *Service) PrepareSeed(ctx context.Context, markdown string) (PreparedSeed, error) {
	working := s.stillWorkingIn(ctx)
	prepared, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (PreparedSeed, error) {
		seeded, read, err := seedRendering(markdown, working)
		if err != nil {
			return PreparedSeed{}, err
		}
		seeded.token, _ = nodeToken(seeded.tree)
		update, err := encodeDocumentTree(seeded.tree)
		if err != nil {
			return PreparedSeed{}, fmt.Errorf("seed live document tree: %w", err)
		}
		return PreparedSeed{
			schema: schema, rendered: seeded, read: read, update: update,
			askBlocks: askBlockIDs(seeded.tree), schemaVersion: pmdoc.DocumentSince(seeded.tree),
		}, nil
	})
	return prepared, err
}

// SeedPrepared writes prepared as the whole text of the new document artifactID, in the transaction
// joined on ctx: it holds the text's blocks to what the store holds, such as the targets of their
// pointers, and appends the encoded update. Where the server serves another block schema than the
// one the text was prepared under, it answers ErrSeedOvertaken and stores nothing.
func (s *Service) SeedPrepared(ctx context.Context, artifactID string, prepared PreparedSeed, actor model.Actor) (Stored, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	ledger.tookSchema(artifactID, prepared.schema)
	seeded := prepared.rendered
	if _, err := repeatUnderDocumentSchema(ctx, artifactID, func(overtaken bool) (struct{}, error) {
		if overtaken {
			return struct{}{}, ErrSeedOvertaken
		}
		return struct{}{}, refuseBlocksOfStore(ctx, tx, artifactID, seeded.tree, nil, seeded.offsets, introducedCIChecks(checkBlockNodes(seeded.tree), nil))
	}); err != nil {
		return Stored{}, err
	}
	if _, err := s.persistence.AppendUpdateTx(ctx, tx, artifactID, prepared.update, true); err != nil {
		return Stored{}, fmt.Errorf("seed live document: %w", err)
	}
	s.logDroppedImageLinks(artifactID, seeded.droppedLinks)
	ledger.seeded(artifactID, seeded, prepared.askBlocks, actor)
	ledger.wroteReadBack(artifactID, prepared.read)
	whole := wholeText{
		markdown: seeded.markdown, layout: seeded.layout, schemaVersion: prepared.schemaVersion,
		stamp: renderStampOf(s.logger, artifactID, seeded, prepared.schema),
	}
	if err := ledger.wroteWholeText(ctx, tx, artifactID, whole, seeded.tree); err != nil {
		return Stored{}, err
	}
	return Stored{Markdown: seeded.markdown, Tree: seeded.tree}, nil
}

// SeedText prepares markdown (PrepareSeed) and writes it as the whole text of the new document
// artifactID (SeedPrepared), in the transaction joined on ctx, as often as an install of another
// block schema overtakes it. A write that can prepare its text before its transaction calls the two
// itself.
func (s *Service) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	for {
		prepared, err := s.PrepareSeed(ctx, markdown)
		if err != nil {
			return Stored{}, err
		}
		stored, err := s.SeedPrepared(ctx, artifactID, prepared, actor)
		if !errors.Is(err, ErrSeedOvertaken) {
			return stored, err
		}
	}
}
