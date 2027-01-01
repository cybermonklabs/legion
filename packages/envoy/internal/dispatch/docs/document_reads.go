package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *Service) Text(ctx context.Context, artifactID string) (string, error) {
	text, err := s.renderedRead(ctx, artifactID, readCommitted, func(tree *pmdoc.Node) (renderedDocument, error) {
		markdown, err := documentMarkdown(tree)
		return renderedDocument{markdown: markdown}, err
	})
	if text == nil {
		return "", err
	}
	return text.markdown, nil
}

func (s *Service) renderedRead(ctx context.Context, artifactID string, mode documentReadMode, render func(*pmdoc.Node) (renderedDocument, error)) (*renderedDocument, error) {
	return underOneSchema(ctx, func(ctx context.Context, _ pmdoc.Schema) (*renderedDocument, error) {
		read, tree, err := s.readDocumentMode(ctx, artifactID, mode)
		if err != nil {
			return nil, err
		}
		s.serviceSeams.runAfterDocumentRead(artifactID)
		switch {
		case read != nil:
			return &renderedDocument{markdown: read.markdown, token: read.token, blocks: read.blocks, unnamed: read.unnamed, loaded: read.stamp}, nil
		case tree == nil:
			return nil, nil
		}
		text, err := render(tree)
		if err != nil {
			return nil, err
		}
		return &text, nil
	})
}

func (s *Service) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	stored, token, err := s.latestText(ctx, artifactID, true)
	return stored.Text, token, err
}

func (s *Service) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	stored, _, err := s.latestText(ctx, artifactID, false)
	return stored, err
}

func (s *Service) latestText(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	type latestRead struct {
		stored versions.Stored
		token  string
	}
	read, err := underOneSchema(ctx, func(ctx context.Context, _ pmdoc.Schema) (latestRead, error) {
		stored, token, err := s.latestTextUnder(ctx, artifactID, withToken)
		return latestRead{stored: stored, token: token}, err
	})
	return read.stored, read.token, err
}

func (s *Service) latestTextUnder(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	stored, token, served, err := s.storedText(ctx, artifactID)
	if err != nil || served {
		return stored, token, err
	}
	text, err := s.renderedRead(ctx, artifactID, readCommitted, func(tree *pmdoc.Node) (rendered renderedDocument, err error) {
		if withToken {
			rendered.markdown, rendered.token, err = renderTokenTree(tree)
		} else {
			rendered.markdown, err = documentMarkdown(tree)
		}
		return rendered, err
	})
	if text == nil {
		return versions.Stored{}, "", err
	}
	return versions.Stored{Text: text.markdown}, text.token, nil
}

type documentReadMode uint8

const (
	readTreeOnly documentReadMode = iota
	readRendered
	readRenderedWithAsks
	readCommitted
)

func (mode documentReadMode) holdsCommittedWrites() bool {
	return mode == readCommitted || mode == readRenderedWithAsks
}

func (s *Service) readDocument(ctx context.Context, artifactID string) (*documentRead, *pmdoc.Node, error) {
	return s.readDocumentMode(ctx, artifactID, readRendered)
}

func (s *Service) readDocumentMode(ctx context.Context, artifactID string, mode documentReadMode) (*documentRead, *pmdoc.Node, error) {
	read, tree, held, err := s.heldDocument(ctx, artifactID, mode)
	if err != nil || held {
		return read, tree, err
	}
	return s.coldRead(ctx, artifactID)
}

func (s *Service) heldTree(ctx context.Context, artifactID string) (*pmdoc.Node, bool, error) {
	_, tree, held, err := s.heldDocument(ctx, artifactID, readTreeOnly)
	return tree, held, err
}

func (s *Service) heldDocument(ctx context.Context, artifactID string, mode documentReadMode) (*documentRead, *pmdoc.Node, bool, error) {
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, nil, false, err
	}
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	if fork != nil {
		tree, err := s.readForkTree(fork)
		return nil, tree.Node(), true, err
	}
	if s.srv.GetDoc(artifactID) == nil {
		return nil, nil, false, nil
	}
	stored, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return nil, nil, false, nil
	}
	if !s.roomHoldsHead(live, stored) || mode.holdsCommittedWrites() && s.cursorOf(live).lacksPublish() {
		tree, err := s.treeBehindHead(ctx, artifactID, live)
		return nil, tree, true, err
	}
	if mode != readTreeOnly {
		if rendering := s.renderingOf(live); rendering != nil {
			read, tree, err := rendering.residentRead(ctx, live, mode == readRenderedWithAsks)
			return read, tree, true, err
		}
	}
	tree, err := s.liveTree(live)
	return nil, tree, true, err
}

func (s *Service) loadTree(ctx context.Context, artifactID string) (*pmdoc.Node, *guardedLoadResult, error) {
	tree, held, err := s.heldTree(ctx, artifactID)
	if err != nil || held {
		return tree, nil, err
	}
	var loaded guardedLoadResult
	err = whileLoading(ctx, func() (err error) {
		loaded, err = loadRoomHistory(ctx, s.persistence, artifactID)
		return err
	})
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, nil, clientEndedLoad(ctx, err)
		}
		if !blamesDocument(err) {
			return nil, nil, err
		}
		s.failRoomOf(store.RoomAttemptFrom(ctx), artifactID, err)
		return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if len(loaded.Update) == 0 && len(loaded.guarded) == 0 {
		return nil, &loaded, nil
	}
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		s.failRoomOf(store.RoomAttemptFrom(ctx), artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	if err := joinGuardedPart(doc, loaded.guarded); err != nil {
		return nil, nil, err
	}
	tree, err = treeOf(doc)
	return tree, &loaded, err
}

func renderTokenTree(tree *pmdoc.Node) (string, string, error) {
	markdown, err := documentMarkdown(tree)
	if err != nil {
		return "", "", err
	}
	token, err := nodeToken(tree)
	if err != nil {
		return "", "", err
	}
	return markdown, token, nil
}

func (s *Service) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	_, blocks, err := s.TextWithBlocks(ctx, artifactID)
	return blocks, err
}

func (s *Service) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, renderDocumentTree)
	if text == nil {
		return "", nil, err
	}
	return text.markdown, slices.Clone(text.blocks), nil
}

func (s *Service) indexedRead(ctx context.Context, artifactID string) (markdown string, blocks []pmdoc.BlockOffset, hasState bool, err error) {
	rendered, hasState, err := s.indexedDocument(ctx, artifactID)
	return rendered.markdown, rendered.offsets, hasState, err
}

func (s *Service) indexedDocument(ctx context.Context, artifactID string) (rendered renderedDocument, hasState bool, err error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, renderDocumentTree)
	if text == nil {
		return renderedDocument{}, false, err
	}
	text.offsets = artifactBlockOffsets(text.blocks)
	return *text, true, nil
}

func artifactBlockOffsets(blocks []model.ArtifactBlock) []pmdoc.BlockOffset {
	if blocks == nil {
		return nil
	}
	offsets := make([]pmdoc.BlockOffset, len(blocks))
	for index, block := range blocks {
		offsets[index] = pmdoc.BlockOffset{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
	}
	return offsets
}

func (s *Service) TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, func(tree *pmdoc.Node) (renderedDocument, error) {
		rendered, err := renderDocumentTree(tree)
		if err == nil {
			err = rendered.tokenErr
		}
		return rendered, err
	})
	if text == nil {
		return "", "", nil, err
	}
	return text.markdown, text.token, slices.Clone(text.blocks), nil
}

func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	rendered, err := renderDocumentTree(tree)
	if err != nil {
		return "", nil, err
	}
	return rendered.markdown, rendered.blocks, nil
}

func renderDocumentTree(tree *pmdoc.Node) (renderedDocument, error) {
	valid, err := pmdoc.ValidateDocument(tree, "TableRows")
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	rows, err := valid.TableRows()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	return assembleRenderedBlocks(valid, rows, nil)
}

type renderedDocument struct {
	markdown string
	offsets  []pmdoc.BlockOffset
	blocks   []model.ArtifactBlock
	unnamed  bool
	token    string
	tokenErr error
	loaded   DocumentStamp
}

func assembleRenderedBlocks(tree pmdoc.ValidDocument, rows map[string][]pmdoc.TableRow, rendered *layoutRendering) (renderedDocument, error) {
	tableDescendants, err := tree.TableDescendantIDs()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	tokens := documentTokens(tree)
	if tokens.blocksErr != nil {
		return renderedDocument{}, documentSchemaError(tokens.blocksErr)
	}
	var markdown string
	var offsets []pmdoc.BlockOffset
	if rendered != nil {
		markdown, offsets = rendered.markdown, rendered.offsets
	} else {
		markdown, offsets, err = documentMarkdownValidWithOffsets(tree)
		if err != nil {
			return renderedDocument{}, err
		}
	}
	tables := make(map[string]*model.BlockTable, len(rows))
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{
			ID:            offset.ID,
			Type:          offset.Type,
			From:          offset.From,
			To:            offset.To,
			Token:         tokens.blocks[offset.ID],
			Attributes:    offset.Attributes,
			DescendantIDs: tableDescendants[offset.ID],
		}
		if offset.Type != "table" {
			continue
		}
		table, listed := tables[offset.ID]
		if !listed {
			table = blockTable(rows[offset.ID])
			tables[offset.ID] = table
		}
		blocks[index].Table = table
	}
	return renderedDocument{markdown: markdown, offsets: offsets, blocks: blocks, unnamed: pmdoc.BlockIDRepairCount(tree.Node()) > 0,
		token: tokens.document, tokenErr: tokens.documentErr}, nil
}

func blockTable(rows []pmdoc.TableRow) *model.BlockTable {
	table := &model.BlockTable{Rows: make([]model.BlockTableRow, len(rows))}
	for index, row := range rows {
		cells := make([]model.BlockTableCell, len(row.Cells))
		for column, cell := range row.Cells {
			cells[column] = model.BlockTableCell(cell)
		}
		table.Rows[index] = model.BlockTableRow{ID: row.ID, Index: row.Index, Cells: cells}
	}
	return table
}

func (s *Service) BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	if err != nil {
		return model.BlockPath{}, err
	}
	if read != nil {
		path, ok := read.paths[blockID]
		if !ok {
			return model.BlockPath{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
		}
		return modelBlockPath(path), nil
	}
	if tree == nil {
		return model.BlockPath{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
	}
	s.renderPaths.blockPathWalks.Add(1)
	path, err := pmdoc.BlockPathOf(tree, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}

func modelBlockPath(path pmdoc.BlockPath) model.BlockPath {
	out := model.BlockPath{ID: path.ID, Type: path.Type, Path: make([]model.BlockPathEntry, len(path.Path))}
	for index, entry := range path.Path {
		out.Path[index] = model.BlockPathEntry(entry)
	}
	if path.Table != nil {
		table := model.TablePosition(*path.Table)
		out.Table = &table
	}
	return out
}

func (s *Service) currentToken(ctx context.Context, artifactID string) (string, error) {
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	return nodeToken(tree)
}

func (s *Service) storedTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	return s.storedWithUpdates(ctx, artifactID, nil)
}

func (s *Service) loadStored(ctx context.Context, artifactID string) (loaded LoadedDocument, err error) {
	defer accesslog.EditOf(ctx).Load()()
	err = whileLoading(ctx, func() (err error) {
		loaded, err = s.persistence.LoadDocument(ctx, artifactID)
		return err
	})
	return loaded, err
}

func (s *Service) storedWithUpdates(ctx context.Context, artifactID string, unstored []byte) (*pmdoc.Node, error) {
	loaded, err := s.loadStored(ctx, artifactID)
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, clientEndedLoad(ctx, err)
		}
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, errWaitingTransaction) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	s.requestOlderRoomCatchUp(artifactID, loaded.Generation)
	doc := loaded.Doc
	if doc == nil {
		doc = newDocumentCopy()
	}
	if len(unstored) > 0 {
		if err := crdt.ApplyUpdateV1(doc, unstored, nil); err != nil {
			return nil, fmt.Errorf("%w: merge a room's not-yet-stored updates into the stored document: %w", ErrServiceUnavailable, err)
		}
	}
	return treeOf(doc)
}
