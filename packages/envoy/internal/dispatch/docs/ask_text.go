package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// AskedText is a document as the text routes serve it (TextWithAsks, KeptText): its canonical
// markdown, which holds no server-owned attribute on any ask block, or for a reader of a release
// before this one the kept form of them (KeptText); that markdown in the kept form, the form a
// version stores an ask block in, by which a text read names the version of its text (api's
// versionOfText); its whole-document token; its blocks, whose byte ranges index that markdown, for
// a read that asked for them; and its asks, one entry per ask block of that markdown, in document
// order, nil where the markdown holds no ask block, so the text routes answer such a document with
// no asks member, as the release before answered it.
type AskedText struct {
	Markdown string
	// kept for one release: stored-ask-state
	Kept   string
	Token  string
	Blocks []model.ArtifactBlock
	Asks   []model.TextAsk
}

// TextWithAsks is the document an agent of this build reads through the text routes (GET
// /api/v1/artifacts/{id}/text and its issue and project slug variants, and so `dispatch read` and
// `doc-read`), which a reader that reads the asks member asks for with `Dispatch-Asks: 1`
// (contracts.DispatchAsksHeader; every other reader is served KeptText): its canonical markdown and
// its whole-document token, with its blocks beside them
// when withBlocks, rendered from its tree with the server-owned attributes of every ask block
// taken off first, whatever the tree holds: the roll window keeps them
// in step with the asks rows while another build serves (rollWindowAskAttributes), and a document
// no write has touched since the release before holds them as that release wrote them. So the text
// an agent reads uploads back unchanged, and a ?blocks=true read's byte ranges index the markdown
// it serves. The token is the document's own, since no token weighs a server-owned attribute. A
// person's answer is held once, on the ask's node, and the text routes
// answer it beside the markdown, one entry per ask block (textAsks). A version's text, which the
// versions route serves, is the stored bytes a person approved, and none of this reads it.
//
// The tree is the read's (readDocument): the calling transaction's fork's or the resident room's,
// or the tree a cold read folded, which the read cache keeps beside its rendering for a document
// holding an ask block (documentRead.tree), so a read of a stored state the cache holds decodes
// nothing, and the cached rendering is served as it is where no ask block of it holds a
// server-owned attribute. A document a room of this process holds at its latest version is served
// that version's text without a rendering (storedText) where that text holds no ask block's
// opener (pmdoc.HoldsWaitingOpener); any other is read through the room, and where the history the room
// stands behind does not decode, the version's text is read back into a tree and served from it
// (storedAskedText) rather than failing the read.
func (s *Service) TextWithAsks(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error) {
	return s.askedText(ctx, artifactID, withBlocks, false)
}

// KeptText is TextWithAsks for a reader that reads no asks member, which is every reader of a
// release before this one (R5): its markdown keeps on each ask block the state, the answerer, the
// time and a copy's provenance as the document holds them, and takes off the answer's words, its
// selection and invalid reason, so that reader still reads which asks are answered or
// resolved, and by whom, and no answer's words, which R3 holds on the ask's node alone. Its token
// is TextWithAsks's, since no token weighs a server-owned attribute, so a precondition holds
// whichever of the two its reader read; and its asks are TextWithAsks's, since the asks member
// reads none of an ask block's server-owned attributes (textAsks), off whichever of the two trees
// the read serves (servedAskTree).
//
// kept for one release: stored-ask-state
func (s *Service) KeptText(ctx context.Context, artifactID string, withBlocks bool) (AskedText, error) {
	return s.askedText(ctx, artifactID, withBlocks, true)
}

// TextsWithAsks is TextWithAsks of each document artifactIDs names, in their order, for a read of
// many documents' text at once (api's documentTexts, which reads a list's page): each is read as
// TextWithAsks reads it, but the stamp of each document that neither a transaction's fork nor a
// room of this process holds is read beside the others' in one batch
// (VersionedStore.DocumentStamps), and each such document's cold read looks it up in the read
// cache from there (coldReadAt). It answers the texts of the documents before the first whose
// read fails, and that read's error.
func (s *Service) TextsWithAsks(ctx context.Context, artifactIDs []string, withBlocks bool) ([]AskedText, error) {
	return s.askedTexts(ctx, artifactIDs, withBlocks, false)
}

// KeptTexts is TextsWithAsks for a reader that reads no asks member: each document as KeptText
// serves it.
//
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
	held := s.heldAskedRead(ctx, artifactID, withBlocks)
	if held.cold {
		held.read, held.tree, held.err = s.coldRead(ctx, artifactID)
	}
	return s.askedFrom(ctx, artifactID, withBlocks, kept, held)
}

func (s *Service) askedTexts(ctx context.Context, artifactIDs []string, withBlocks, kept bool) ([]AskedText, error) {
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
	stamps, stampErr := s.persistence.DocumentStamps(ctx, cold)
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
				if answer.Kept, err = s.keptMarkdown(ctx, artifactID, tree, text); err != nil {
					return AskedText{}, err
				}
				// kept for one release: stored-ask-state
				keptRendered = true
			}
			tree, text = served, nil
		}
	}
	switch {
	case text == nil && withBlocks:
		rendered, err := s.readDocumentTree(ctx, artifactID, tree)
		if err == nil {
			err = rendered.tokenErr
		}
		if err != nil {
			return AskedText{}, err
		}
		answer.Markdown, answer.Token, answer.Blocks = rendered.markdown, rendered.token, rendered.blocks
	case text == nil:
		if answer.Markdown, answer.Token, err = s.readTokenTree(ctx, artifactID, tree); err != nil {
			return AskedText{}, err
		}
	case withBlocks:
		answer.Markdown, answer.Token, answer.Blocks = text.markdown, text.token, slices.Clone(text.blocks)
	default:
		answer.Markdown, answer.Token = text.markdown, text.token
	}
	// kept for one release: stored-ask-state
	if !keptRendered {
		answer.Kept = answer.Markdown
	}
	return answer, nil
}

// kept for one release: stored-ask-state
func (s *Service) keptMarkdown(ctx context.Context, artifactID string, tree *pmdoc.Node, rendered *renderedDocument) (string, error) {
	keptTree, took := servedAskTree(tree, true)
	if !took && rendered != nil {
		return rendered.markdown, nil
	}
	return s.readMarkdown(ctx, artifactID, keptTree)
}

func (s *Service) storedAskedText(ctx context.Context, artifactID string, stored versions.Stored, token string, unloadable error, kept bool) (AskedText, error) {
	tree, err := ReadStoredVersion(stored)
	if errors.Is(err, ErrDocNewerContent) {
		return AskedText{}, err
	}
	if err != nil {
		return AskedText{}, unloadable
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: stored.Text, Token: token}, tree, false, kept)
}

// VersionAskedText is stored, a version of document artifactID, as the text routes serve a
// document (TextWithAsks, or KeptText where kept), with its blocks beside it when withBlocks. A
// markdown that holds no ask block's opener (pmdoc.HoldsWaitingOpener) is served without blocks as
// it is stored, with no parse, as askedText serves such a document. Every other read reads the
// markdown back into a tree once (ReadStoredVersion, which admits it by the schema version it
// declares before the parse), with each CR LF and each lone carriage return read as a line feed
// (pmdoc.LineFeeds), as VersionRenderingBlocks reads a version, and serves it from that tree
// (servedText): rendered again where withBlocks, with its blocks, which for a version that holds
// no ask block are the version's rendering and its blocks as VersionRenderingBlocks gives them but
// for the id of a block whose stored text names none, which this parse mints from the process's
// generator rather than from the version's text, or where an ask block of it held an attribute
// the read takes off (servedAskTree), and else as it is stored; with the asks of the tree it
// serves (textAsks); and with the markdown as it is stored, line endings and all, as its kept
// text (AskedText.Kept). A version that this read cannot read back is refused as its blocks are
// (documentSchemaError): a NewerContentError for a version that declares a schema version this
// build does not read or holds an element it does not know, an OutsideSchemaError for any other
// schema refusal. A version that holds an ask block is never served its stored bytes in place of
// that refusal, since they can hold an answer's words and selection, which the text routes take
// off. The token is the caller's. The text route reads a version so at a cut (api's
// artifactTextAtTheCut), where every statement reads the asks as the shadows give them at the
// cut, so each ask reads its answer as the ask's newest state event at the cut carries it.
func (s *Service) VersionAskedText(ctx context.Context, artifactID string, stored versions.Stored, withBlocks, kept bool) (AskedText, error) {
	markdown := stored.Text
	if !withBlocks && !pmdoc.HoldsWaitingOpener(markdown) {
		// kept for one release: stored-ask-state
		return AskedText{Markdown: markdown, Kept: markdown}, nil
	}
	lineFed := stored
	lineFed.Text = pmdoc.LineFeeds(markdown)
	tree, err := ReadStoredVersion(lineFed)
	if err != nil {
		return AskedText{}, fmt.Errorf("read a version of document %s back into a tree: %w", artifactID, documentSchemaError(err))
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: markdown}, tree, withBlocks, kept)
}

func (s *Service) servedText(ctx context.Context, artifactID string, text AskedText, tree *pmdoc.Node, withBlocks, kept bool) (AskedText, error) {
	// kept for one release: stored-ask-state
	text.Kept = text.Markdown
	served, took := servedAskTree(tree, kept)
	var err error
	switch {
	case withBlocks:
		text.Markdown, text.Blocks, err = documentBlocks(served)
	case took:
		text.Markdown, err = versionTreeMarkdown(served)
	}
	if err != nil {
		return AskedText{}, err
	}
	if text.Asks, err = s.textAsks(ctx, artifactID, served); err != nil {
		return AskedText{}, err
	}
	return text, nil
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
		shown := func(ask model.Ask) model.Ask {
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
	// kept for one release: catch-up
	planned bool
}

var askNodeAnswersQuery = `
	select a.id::text, f.kind, f.to_id
	from asks a
	left join lateral (` + asks.NodeAnswerTuples(`a.id::text`) + `) f on f.asserted
	where a.id = any($1::uuid[]) and a.node_kind is not null`

func askNodeAnswers(ctx context.Context, tx pgx.Tx, ids []string) (map[string]askNodeAnswer, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, askNodeAnswersQuery, ids)
	if err != nil {
		return nil, fmt.Errorf("read the answers of the document's asks off their nodes: %w", err)
	}
	defer rows.Close()
	held := map[string]*askNodeAnswer{}
	for rows.Next() {
		var id string
		var kind, value *string
		if err := rows.Scan(&id, &kind, &value); err != nil {
			return nil, fmt.Errorf("read an answer of the document's asks off its node: %w", err)
		}
		answer := held[id]
		if answer == nil {
			answer = &askNodeAnswer{NodeAnswer: asks.NodeAnswer{Named: true}}
			held[id] = answer
		}
		if kind == nil {
			continue
		}
		if err := answer.Read(*kind, *value); err != nil {
			return nil, fmt.Errorf("read the answer of ask %s off its node: %w", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the answers of the document's asks off their nodes: %w", err)
	}
	answers := make(map[string]askNodeAnswer, len(held))
	for id, answer := range held {
		answers[id] = *answer
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		for _, id := range ids {
			if settled, planned := ledger.settledAsks[id]; planned {
				answers[id] = plannedAskNodeAnswer(settled.Ask)
			}
		}
	}
	return answers, nil
}

func plannedAskNodeAnswer(ask model.Ask) askNodeAnswer {
	held := askNodeAnswer{NodeAnswer: asks.NodeAnswer{Named: true, State: ask.State}}
	// kept for one release: catch-up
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

func textAskOf(blockID string, ask model.Ask, copied string) model.TextAsk {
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
