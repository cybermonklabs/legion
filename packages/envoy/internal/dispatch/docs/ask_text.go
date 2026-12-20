package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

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
	// Kept is Markdown in the kept form: Markdown itself for KeptText, for a version's own text,
	// and wherever the read took no attribute off; else the kept form rendered (keptMarkdown).
	//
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
// opener (holdsAskOpener); any other is read through the room, and where the history the room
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

// servedAskTree is tree as the text routes serve it, and whether an ask block of it held an
// attribute the read takes off: every server-owned attribute of each ask block taken off
// (withoutAskServerAttributes) for TextWithAsks, and only those KeptText takes off
// where kept. The asks member is read off the tree it answers (textAsks).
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

// askedText is TextWithAsks, or KeptText where kept: its read of the document (heldAskedRead, and
// coldRead where neither a fork nor a room holds it) and the answer of that read (askedFrom).
func (s *Service) askedText(ctx context.Context, artifactID string, withBlocks, kept bool) (AskedText, error) {
	held := s.heldAskedRead(ctx, artifactID, withBlocks)
	if held.cold {
		held.read, held.tree, held.err = s.coldRead(ctx, artifactID)
	}
	return s.askedFrom(ctx, artifactID, withBlocks, kept, held)
}

// askedTexts is TextsWithAsks, or KeptTexts where kept: askedText of each document in turn, made
// in three steps so the stamps the cold reads look up are read together. First each document's
// read up to its cold read (heldAskedRead), in order, up to the first that askedFrom answers with
// its error (askedRead.failed); a read whose error askedFrom answers from the latest version's
// stored text instead (storedAskedText) fails no askedText, so it stops nothing. Then, in one
// batch, the stamps of the documents whose read is cold (VersionedStore.DocumentStamps); then, in
// order, each such document's cold read from its stamp (coldReadAt) and each document's answer
// (askedFrom), up to the first that fails. So a document's stamp is read after its fork, its room
// and its room's recovery are weighed, as coldRead reads it, and only the cold read of a document
// whose stamp the batch could not read meets that failure.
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

// askedRead is what askedText has read of a document before it answers (askedFrom): served, the
// answer itself, where the latest version's stored text, holding no ask block's opener, is the
// document's own (storedText); else stored, that version where its text holds an opener, with
// token, the token it stored, and the document's read as readDocument answers it - read and tree,
// or err - or, where cold, none of them yet: neither a transaction's fork nor a room of this
// process holds the document, so its read is the cold read of the stamp the store answers
// (coldRead, coldReadAt).
type askedRead struct {
	served *AskedText
	stored *versions.Stored
	token  string
	read   *documentRead
	tree   *pmdoc.Node
	err    error
	cold   bool
}

// failed reports whether askedFrom answers held with the error its read met: it does for every
// such error but a history that does not decode (ErrDocumentUnloadable) where the latest
// version's stored text holds an ask block's opener (stored), which askedFrom serves from that
// text instead (storedAskedText).
func (held askedRead) failed() bool {
	return held.err != nil && (held.stored == nil || !errors.Is(held.err, ErrDocumentUnloadable))
}

// heldAskedRead is askedText's read of artifactID up to its cold read: the latest version's stored
// text where withBlocks asks for no blocks (storedText), then the document as a transaction's fork
// or a room of this process holds it, with an owned ask tree (heldDocument, readRenderedWithAsks).
func (s *Service) heldAskedRead(ctx context.Context, artifactID string, withBlocks bool) askedRead {
	var held askedRead
	if !withBlocks {
		version, versionToken, served, err := s.storedText(ctx, artifactID)
		if err != nil {
			return askedRead{err: err}
		}
		if served {
			if !holdsAskOpener(version.Text) {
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

// askedFrom is askedText's answer of artifactID from held, its read of the document: the stored
// text served from a tree of its own where the read found the document's history unloadable
// (storedAskedText), and else the read's rendering, or its tree rendered, as the text routes
// serve it.
func (s *Service) askedFrom(ctx context.Context, artifactID string, withBlocks, kept bool, held askedRead) (AskedText, error) {
	if held.served != nil {
		return *held.served, nil
	}
	if held.failed() {
		return AskedText{}, held.err
	}
	read, tree, err := held.read, held.tree, held.err
	if err != nil {
		// The one error failed lets through: a history that does not decode, under a stored text.
		return s.storedAskedText(ctx, artifactID, *held.stored, held.token, err, kept)
	}
	// text is the rendering of tree where the read holds one: the cache's, whose blocks are every
	// reader's. For a resident room, heldAskedRead supplies the owned tree alongside read
	// and read.tree is nil; for a cold cache hit, read.tree holds the cached tree.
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
				if answer.Kept, err = keptMarkdown(tree, text); err != nil {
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
		rendered, err := renderDocumentTree(tree)
		if err == nil {
			err = rendered.tokenErr
		}
		if err != nil {
			return AskedText{}, err
		}
		answer.Markdown, answer.Token, answer.Blocks = rendered.markdown, rendered.token, rendered.blocks
	case text == nil:
		if answer.Markdown, answer.Token, err = renderTokenTree(tree); err != nil {
			return AskedText{}, err
		}
	case withBlocks:
		// The cached rendering's blocks are every reader's; the caller writes into its own.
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

// keptMarkdown is tree, a document's tree from which TextWithAsks took a server-owned attribute
// off, in the kept form KeptText serves and a version stores: rendered, the
// read's own rendering of tree where no ask block of it holds an attribute KeptText takes off, and
// else that form rendered. A reader that reads asks is served the markdown with the kept
// attributes taken off too, which no version stores, so its read names its version by this.
//
// kept for one release: stored-ask-state
func keptMarkdown(tree *pmdoc.Node, rendered *renderedDocument) (string, error) {
	keptTree, took := servedAskTree(tree, true)
	if !took && rendered != nil {
		return rendered.markdown, nil
	}
	return documentMarkdown(keptTree)
}

// askOpenerMark is the last colon of a typed block's fence, its type name, and the opening
// brace of its attributes. The colon keeps a name from matching the suffix of another name.
func askOpenerMark(typeName string) string { return ":" + typeName + "{" }

// holdsAskOpener reports whether markdown might hold a waiting type's opening line. A match
// elsewhere, such as in a code block or a sentence, also sends the text through the parser.
func holdsAskOpener(markdown string) bool {
	return slices.ContainsFunc(pmdoc.WaitingTypes(), func(name string) bool {
		return strings.Contains(markdown, askOpenerMark(name))
	})
}

// storedAskedText is askedText for stored, the document's latest version, and token, the token it
// stored, which a room of this process holds, where the history the room stands behind does not
// decode (unloadable, the read's error): the version's markdown read back into a tree, admitted
// first by the schema version that version declares (ReadStoredVersion), rendered again only where
// an ask block of it held an attribute the read takes off (servedAskTree), with the version's own
// token, and the asks of the tree it serves. A version that declares a schema version this build
// does not read, or holds an element it does not know, is newer content (NewerContentError), as
// every other read of the document answers it; any other markdown that does not read back answers
// unloadable.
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
// markdown that holds no ask block's opener (holdsAskOpener) is served without blocks as it is
// stored, with no parse, as askedText serves such a document. Every other read reads the markdown
// back into a tree once (ReadStoredVersion, which admits it by the schema version it declares
// before the parse), with each CR LF and each lone carriage return read as a line feed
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
	if !withBlocks && !holdsAskOpener(markdown) {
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

// servedText is text, whose markdown, or its line-feed copy (pmdoc.LineFeeds), tree was read back
// from, as the text routes serve it, from the tree the read serves (servedAskTree): where
// withBlocks, that tree's rendering and its blocks; else its markdown as text holds it, rendered
// from that tree again only where an ask block of it held an attribute the read takes off; and the
// asks of that tree (textAsks). The token is text's, and its kept form is text's markdown as its
// caller gave it, a version's stored text, line endings and all.
func (s *Service) servedText(ctx context.Context, artifactID string, text AskedText, tree *pmdoc.Node, withBlocks, kept bool) (AskedText, error) {
	// kept for one release: stored-ask-state
	text.Kept = text.Markdown
	served, took := servedAskTree(tree, kept)
	var err error
	switch {
	case withBlocks:
		text.Markdown, text.Blocks, err = documentBlocks(served)
	case took:
		text.Markdown, err = documentMarkdown(served)
	}
	if err != nil {
		return AskedText{}, err
	}
	if text.Asks, err = s.textAsks(ctx, artifactID, served); err != nil {
		return AskedText{}, err
	}
	return text, nil
}

// textAsks is the asks member of tree, a tree of document artifactID as the text routes serve it
// (servedAskTree), of whose ask blocks it reads no server-owned attribute (askNodes,
// parseAskBlock): one entry per ask block, in document order, its answer as every read of an ask
// shows it (asks.NodeAnswer.ApplyTo) - off the node of the ask that answers for it
// (askNodeAnswers), or off that ask's row where the row names no node, its answer's only record
// (textAskOf). A block an ask of the document indexes reads that ask; a copy of an ask of another
// document of its owner (readBlockAsks) reads its source, and names it and its document; on a
// closed issue's document, a readable block that neither has an ask nor copies one - a block no
// settlement has indexed yet, which opens no ask while the issue is closed - reads resolved,
// since the close withdrew every ask of its issue; and every other block reads no state, a
// question nobody has opened yet, which the text routes showed with no state before they took the
// attributes off, and so does every block of a tree that repeats an ask block's id, which
// settlement reads no block under (askNodes). The asks rows say which ask indexes which block, and
// the node holds the answer (R3): while a process of the release before answers an ask whose node
// the decisions step's catch-up has not stated that answer on yet, the asks member reads the ask as
// its node holds it. Everything is read in a transaction of the read's own that writes nothing and
// locks no row.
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
				// A readable block no ask indexes on a closed issue's document opens no ask until
				// the issue reopens (reconcileAskBlocks), and the close withdrew every ask of the
				// issue, so it reads resolved, as the close's sweep writes such a block while
				// another build serves (unindexedAskResolution).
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

// askNodeAnswer is what an ask's node holds of its answer, as the one decoder of the node's
// answer reads it (asks.NodeAnswer): whether the ask's row names the node, its answer state, and
// for an answer who gave it, when, the options chosen and the words, each "" or nil where the node
// holds none. planned is whether it is what a change the reading transaction plans leaves on the
// node (plannedAskNodeAnswer), which the transaction may not have written to the node or the row
// yet.
type askNodeAnswer struct {
	asks.NodeAnswer
	// kept for one release: catch-up
	planned bool
}

// askNodeAnswersQuery reads what the node of each ask $1 lists holds of its answer, for each ask
// whose row names its node (asks.node_kind): each fact of its answer that stands on the node, as
// every statement that reads the answer off the node reads them (asks.NodeAnswerTuples), one row
// each, and one row with no fact for a node that holds none.
var askNodeAnswersQuery = `
	select a.id::text, f.kind, f.to_id
	from asks a
	left join lateral (` + asks.NodeAnswerTuples(`a.id::text`) + `) f on f.asserted
	where a.id = any($1::uuid[]) and a.node_kind is not null`

// askNodeAnswers reads, in tx, what the node of each ask ids names holds of its answer, by ask
// id, from the node's tuples as they stand now (askNodeAnswersQuery), as a read of an ask's row
// reads them (asks.NodeAnswerColumn). An ask whose row names no node - one a process of the
// release before wrote, until the boot step's backfill marks it, or one whose relations are past
// the store's bound (graphstore.AskFacts) - is absent, and reads as its row holds it, its answer's
// only record (asks.NodeAnswer.ApplyTo, onItsNode); an ask whose node holds no answer_state
// - one this build opened, or one a process of the release before answered, before the decisions
// step states it - reads open (asks.NodeAnswer.ApplyTo). An ask whose answer state the ledger
// that queues tx's writes has planned a change of (Ledger.PlanSettle) - a reopen's restore,
// planned before the reopen writes its asks' blocks (WriteRestoredAsks, WriteIssueAskStates) -
// reads as that change leaves its node (plannedAskNodeAnswer): a block written in the same
// transaction shows the node as the commit leaves it.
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

// plannedAskNodeAnswer is what the node of an ask holds of its answer once a planned change of its
// answer state is written, from ask, the ask as that change leaves it (asks.Settled.Ask): the
// state, and for an answer the person, the time, the options and the words it states on the node
// (asks' answerFacts). It reads as a node its row names (asks.NodeAnswer.Named) whether or not the
// row names one yet: what the change leaves is the ask's answer, on its node or, for a row that
// names none, on its row alone (asks.Settle).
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

// textAskOf is the entry of the ask block blockID whose ask is ask, or, for a copy, whose source,
// the ask on the document whose address is copied, is ask, as every read of an ask shows it
// (asks.NodeAnswer.ApplyTo): under the names the roll window writes into the block while another
// build serves (rollWindowAskWrite) - the state; who answered, when, the options chosen (never a
// nil list) and the words, for an answered ask; and for a copy, ask's id and its document.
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

// ownerIssueClosed reports whether owner is an issue whose row reads closed, read in tx without a
// lock; a project document's owner is never closed.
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

// withAskBlocks is a copy of tree in which each ask block is the node show answers for it, where
// show says it changed one: each container on the way to such a block is a fresh node, and every
// other node is the tree's own. A tree none of whose ask blocks show changes is answered as it is.
func withAskBlocks(tree *pmdoc.Node, show func(*pmdoc.Node) (*pmdoc.Node, bool)) *pmdoc.Node {
	next, _ := withBlocksOfTypeChanged(tree, pmdoc.TypeWaitsOnPerson, show)
	return next
}

// withBlocksOfTypeChanged replaces each block whose type matches with what show returns if it
// reports a change. It copies only the changed blocks and their ancestors. show returns a shallow
// copy with changed attributes and leaves the original children alone: the walk visits them next.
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
