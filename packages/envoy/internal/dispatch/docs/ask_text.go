package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type AskedText struct {
	Markdown string
	// kept for one release: stored-ask-state
	Kept   string
	Token  string
	Blocks []model.ArtifactBlock
	Asks   []model.TextAsk
}

func (s *Service) TextWithAsks(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error) {
	return s.askedText(ctx, artifactID, withBlocks, false)
}

// kept for one release: stored-ask-state
func (s *Service) KeptText(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error) {
	return s.askedText(ctx, artifactID, withBlocks, true)
}

func (s *Service) TextsWithAsks(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error) {
	return s.askedTexts(ctx, artifactIDs, withBlocks, false)
}

// kept for one release: stored-ask-state
func (s *Service) KeptTexts(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error) {
	return s.askedTexts(ctx, artifactIDs, withBlocks, true)
}

func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) {
	// kept for one release: stored-ask-state
	if kept {
		return withBlocksOfTypeChanged(tree, pmdoc.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
			_, invalid := pmdoc.AskOf(node).Invalid()
			if !invalid && !holdsAnswerWords(node) {
				return node, false
			}
			shown := *node
			shown.Attrs.Block = maps.Clone(node.Attrs.Block)
			view := pmdoc.AskOf(&shown)
			view.ClearSelected()
			view.ClearAnswer()
			view.ClearInvalid()
			return &shown, true
		})
	}
	return withoutAskServerAttributes(tree)
}

func (s *Service) askedText(ctx context.Context, artifactID string, withBlocks, kept bool) (AskedText, error) {
	return underOneSchema(ctx, func(ctx context.Context, _ pmdoc.Schema) (AskedText, error) {
		held := s.heldAskedRead(ctx, artifactID, withBlocks)
		if held.cold {
			held.read, held.tree, held.err = s.coldRead(ctx, artifactID)
		}
		s.serviceSeams.runAfterDocumentRead(artifactID)
		return s.askedFrom(ctx, artifactID, withBlocks, kept, held)
	})
}

func (s *Service) askedTexts(ctx context.Context, artifactIDs []string, withBlocks, kept bool) ([]AskedText, error) {
	return underOneSchema(ctx, func(ctx context.Context, _ pmdoc.Schema) ([]AskedText, error) {
		held := make([]askedRead, 0, len(artifactIDs))
		var cold []string
		for _, artifactID := range artifactIDs {
			document := s.heldAskedRead(ctx, artifactID, withBlocks)
			held = append(held, document)
			if document.failed() {
				break
			}
			if document.cold {
				cold = append(cold, artifactID)
			}
		}
		var stamps []DocumentStamp
		var stampErr error
		if len(cold) > 0 {
			stampErr = whileLoading(ctx, func() error {
				return loadTimedOut(store.Within(ctx, s.log(), coldReadTimeout, "the heads of stored documents", func(ctx context.Context) (err error) {
					stamps, err = s.persistence.DocumentStamps(ctx, cold)
					return err
				}))
			})
		}
		texts := make([]AskedText, 0, len(held))
		for index := range held {
			artifactID := artifactIDs[index]
			if held[index].cold {
				var stamp DocumentStamp
				err := stampErr
				if len(stamps) > 0 {
					stamp, err, stamps = stamps[0], nil, stamps[1:]
				}
				held[index].read, held[index].tree, held[index].err = s.coldReadAt(ctx, artifactID, stamp, err)
			}
			text, err := s.askedFrom(ctx, artifactID, withBlocks, kept, held[index])
			if err != nil {
				return texts, err
			}
			texts = append(texts, text)
		}
		return texts, nil
	})
}

type askedRead struct {
	served *AskedText
	stored *versions.Stored
	token  string
	read   *documentRead
	tree   *pmdoc.Node
	err    error
	cold   bool
}

func (held askedRead) failed() bool {
	return held.err != nil && (held.stored == nil || !errors.Is(held.err, ErrDocumentUnloadable))
}

func (s *Service) heldAskedRead(ctx context.Context, artifactID string, withBlocks bool) askedRead {
	var held askedRead
	if !withBlocks {
		version, versionToken, served, err := s.storedText(ctx, artifactID)
		if err != nil {
			return askedRead{err: err}
		}
		if served {
			if !pmdoc.HoldsWaitingOpener(version.Text) {
				// kept for one release: stored-ask-state
				return askedRead{served: &AskedText{Markdown: version.Text, Kept: version.Text, Token: versionToken}}
			}
			held.stored, held.token = &version, versionToken
		}
	}
	read, tree, isHeld, err := s.heldDocument(ctx, artifactID, readRenderedWithAsks)
	held.read, held.tree, held.err, held.cold = read, tree, err, err == nil && !isHeld
	return held
}

func (s *Service) askedFrom(ctx context.Context, artifactID string, withBlocks, kept bool, held askedRead) (AskedText, error) {
	if held.served != nil {
		return *held.served, nil
	}
	if held.failed() {
		return AskedText{}, held.err
	}
	read, tree, err := held.read, held.tree, held.err
	if err != nil {
		return s.storedAskedText(ctx, artifactID, *held.stored, held.token, err, kept)
	}
	var text *renderedDocument
	switch {
	case read != nil:
		text = &renderedDocument{markdown: read.markdown, token: read.token, blocks: read.blocks}
		if tree == nil {
			tree = read.tree
		}
	case tree == nil:
		return AskedText{}, nil
	}
	document := tree
	at := sync.OnceValues(func() (textPoint, error) { return s.textBeside(ctx, s.queryFrom(ctx), artifactID, document) })
	var answer AskedText
	// kept for one release: stored-ask-state
	keptRendered := false
	if pmdoc.HoldsAskBlock(tree) {
		served, took := servedAskTree(tree, kept)
		if answer.Asks, err = s.textAsks(ctx, artifactID, served); err != nil {
			return AskedText{}, err
		}
		if took {
			// kept for one release: stored-ask-state
			if !kept {
				if answer.Kept, err = keptMarkdown(ctx, at, tree, text); err != nil {
					return AskedText{}, err
				}
				// kept for one release: stored-ask-state
				keptRendered = true
			}
			tree, text = served, nil
		}
	}
	if text == nil {
		if text, err = listAt(ctx, at, tree, withBlocks); err != nil {
			return AskedText{}, err
		}
	}
	answer.Markdown, answer.Token = text.markdown, text.token
	if withBlocks {
		answer.Blocks = slices.Clone(text.blocks)
	}
	// kept for one release: stored-ask-state
	if !keptRendered {
		answer.Kept = answer.Markdown
	}
	return answer, nil
}

func listAt(ctx context.Context, at func() (textPoint, error), tree *pmdoc.Node, withBlocks bool) (*renderedDocument, error) {
	start, err := at()
	if err != nil {
		return nil, err
	}
	rendered, err := start.document(ctx, tree)
	if err != nil {
		return nil, err
	}
	if withBlocks {
		listed, err := listWithToken(rendered)
		return &listed, err
	}
	token, err := nodeToken(tree)
	return &renderedDocument{markdown: rendered.Markdown, token: token}, err
}

// kept for one release: stored-ask-state
func keptMarkdown(ctx context.Context, at func() (textPoint, error), tree *pmdoc.Node, rendered *renderedDocument) (string, error) {
	keptTree, took := servedAskTree(tree, true)
	if !took && rendered != nil {
		return rendered.markdown, nil
	}
	start, err := at()
	if err != nil {
		return "", err
	}
	text, err := start.document(ctx, keptTree)
	if err != nil {
		return "", err
	}
	return text.Markdown, nil
}

func (s *Service) storedAskedText(ctx context.Context, artifactID string, stored versions.Stored, token string, unloadable error, kept bool) (AskedText, error) {
	tree, err := ReadStoredVersion(ctx, s.codec, artifactID, stored)
	if errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrServiceUnavailable) {
		return AskedText{}, err
	}
	if err != nil {
		return AskedText{}, cmp.Or(ctx.Err(), unloadable)
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: stored.Text, Token: token}, stored, tree, nil, kept)
}

func (s *Service) VersionAskedText(ctx context.Context, artifactID string, stored versions.Stored, withBlocks, kept bool) (AskedText, error) {
	markdown := stored.Text
	if !withBlocks && !pmdoc.HoldsWaitingOpener(markdown) {
		// kept for one release: stored-ask-state
		return AskedText{Markdown: markdown, Kept: markdown}, nil
	}
	lineFed := stored
	lineFed.Text = lineending.ToLF(markdown)
	tree, source, err := readVersionAndPlaces(ctx, s.codec, artifactID, lineFed)
	if err != nil {
		return AskedText{}, fmt.Errorf("read a version of document %s back into a tree: %w", artifactID, documentSchemaError(err))
	}
	if !withBlocks {
		return s.servedText(ctx, artifactID, AskedText{Markdown: markdown}, lineFed, tree, nil, kept)
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: lineFed.Text, Kept: markdown}, lineFed, tree, func() ([]pmdoc.BlockOffset, error) { return pmdoc.StoredOffsets(tree, source) }, kept)
}

func (s *Service) servedText(ctx context.Context, artifactID string, text AskedText, stored versions.Stored, tree *pmdoc.Node, places func() ([]pmdoc.BlockOffset, error), kept bool) (AskedText, error) {
	// kept for one release: stored-ask-state
	text.Kept = cmp.Or(text.Kept, text.Markdown)
	served, took := servedAskTree(tree, kept)
	var err error
	switch {
	case took:
		var rendered *pmdoc.RenderedDocument
		if rendered, err = s.textOfVersion(artifactID, stored, tree, true).document(ctx, served); err != nil {
			return AskedText{}, err
		}
		text.Markdown = rendered.Markdown
		if places != nil {
			var listed renderedDocument
			listed, err = listDocument(rendered)
			text.Blocks = listed.blocks
		}
	case places != nil:
		text.Blocks, err = blocksInPlace(tree, text.Markdown, places)
	}
	if err != nil {
		return AskedText{}, err
	}
	if text.Asks, err = s.textAsks(ctx, artifactID, served); err != nil {
		return AskedText{}, err
	}
	return text, nil
}

func blocksInPlace(tree *pmdoc.Node, markdown string, places func() ([]pmdoc.BlockOffset, error)) ([]model.ArtifactBlock, error) {
	offsets, err := places()
	if err != nil {
		return nil, documentSchemaError(err)
	}
	document, err := listDocument(&pmdoc.RenderedDocument{Tree: tree, Markdown: markdown, Offsets: offsets})
	return document.blocks, err
}

func (s *Service) textAsks(ctx context.Context, artifactID string, tree *pmdoc.Node) ([]model.TextAsk, error) {
	var blocks []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			blocks = append(blocks, node)
		}
		return true
	})
	if len(blocks) == 0 {
		return nil, nil
	}
	entries := make([]model.TextAsk, len(blocks))
	for index, node := range blocks {
		entries[index] = model.TextAsk{BlockID: node.ID()}
	}
	nodes, readable := askNodes(tree)
	if !readable || len(nodes) == 0 {
		return entries, nil
	}
	err := pgx.BeginTxFunc(ctx, s.store.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		parsedBlocks := make([]askBlock, 0, len(nodes))
		parsed := make(map[string]bool, len(nodes))
		for id, node := range nodes {
			if block, err := parseAskBlock(node); err == nil {
				parsedBlocks, parsed[id] = append(parsedBlocks, block), true
			}
		}
		read, err := readBlockAsks(ctx, tx, artifactID, nil, parsedBlocks, readCopiedAskSources)
		if err != nil {
			return err
		}
		indexed, sources := read.rows, read.sources
		closed := false
		if read.owner != nil {
			if closed, err = ownerIssueClosed(ctx, tx, *read.owner); err != nil {
				return err
			}
		}
		answers, err := askNodeAnswers(ctx, tx, read.askIDs())
		if err != nil {
			return err
		}
		shown := func(ask asks.Ask) asks.Ask {
			answers[ask.ID].ApplyTo(&ask)
			return ask
		}
		for index := range entries {
			id := entries[index].BlockID
			if ask, held := indexed[id]; held {
				entries[index] = textAskOf(id, shown(ask), "")
			} else if source, copied := sources[id]; copied {
				entries[index] = textAskOf(id, shown(source.ask), source.document)
			} else if closed && parsed[id] {
				entries[index].State = asks.StateResolved
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

type askNodeAnswer struct {
	asks.NodeAnswer
	// kept for one release: stored-ask-state
	planned bool
}

func askNodeAnswers(ctx context.Context, tx pgx.Tx, ids []string) (map[string]askNodeAnswer, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	held, err := asks.NodeAnswersUnchecked(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	answers := make(map[string]askNodeAnswer, len(held))
	for id, answer := range held {
		answers[id] = askNodeAnswer{NodeAnswer: answer}
	}
	unsent := unsentAsks(ctx, tx)
	for _, id := range ids {
		if settled, planned := unsent.Settled(id); planned {
			answers[id] = plannedAskNodeAnswer(settled)
		}
	}
	return answers, nil
}

func plannedAskNodeAnswer(ask asks.Ask) askNodeAnswer {
	held := askNodeAnswer{NodeAnswer: asks.NodeAnswer{Named: true, State: ask.State}}
	// kept for one release: stored-ask-state
	held.planned = true
	if answer := ask.Answer; answer != nil {
		at := answer.At
		held.AnsweredBy = asks.AnswererOf(*answer)
		held.AnsweredAt = &at
		held.Selected = append([]string{}, answer.Selected...)
		held.Answer = answer.Text
	}
	return held
}

func textAskOf(blockID string, ask asks.Ask, copied string) model.TextAsk {
	entry := model.TextAsk{BlockID: blockID, State: ask.State}
	if copied != "" {
		entry.CopiedFrom, entry.CopiedFromDocument = ask.ID, copied
	}
	if answer := ask.Answer; entry.State == asks.StateAnswered && answer != nil {
		selected := append([]string{}, answer.Selected...)
		entry.AnsweredBy = answer.User
		if !answer.At.IsZero() {
			entry.AnsweredAt = asks.AnsweredAtValue(answer.At)
		}
		entry.Selected, entry.Answer = &selected, answer.Text
	}
	return entry
}

func ownerIssueClosed(ctx context.Context, tx pgx.Tx, owner artifactOwner) (bool, error) {
	if owner.IssueKey == nil {
		return false, nil
	}
	var closed bool
	if err := tx.QueryRow(ctx, `select closed_at is not null from issues where key = $1`, *owner.IssueKey).Scan(&closed); err != nil {
		return false, fmt.Errorf("read whether the document's issue is closed: %w", err)
	}
	return closed, nil
}

func withAskBlocks(tree *pmdoc.Node, show func(*pmdoc.Node) (*pmdoc.Node, bool)) *pmdoc.Node {
	next, _ := withBlocksOfTypeChanged(tree, pmdoc.TypeWaitsOnPerson, show)
	return next
}

func withBlocksOfTypeChanged(tree *pmdoc.Node, matches func(string) bool, show func(*pmdoc.Node) (*pmdoc.Node, bool)) (*pmdoc.Node, bool) {
	node, changed := tree, false
	if matches(tree.Type) {
		node, changed = show(tree)
	}
	if tree.Type == "text" || len(tree.Children) == 0 {
		return node, changed
	}
	var children []*pmdoc.Node
	for index, child := range tree.Children {
		next, took := withBlocksOfTypeChanged(child, matches, show)
		if !took {
			continue
		}
		if children == nil {
			children = append([]*pmdoc.Node(nil), tree.Children...)
		}
		children[index] = next
	}
	if children == nil {
		return node, changed
	}
	if !changed {
		copied := *tree
		node = &copied
	}
	node.Children = children
	return node, true
}
