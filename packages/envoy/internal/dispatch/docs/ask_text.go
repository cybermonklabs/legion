package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	Kept    string
	Token   string
	Blocks  []model.ArtifactBlock
	Asks    []model.TextAsk
	Sources TextSources
}

// TextSources describes the live children and anchor segments of the served Markdown. Its
// slices and mark attributes are read-only; a cached read can share them with other readers.
type TextSources struct {
	TopLevel []pmdoc.BlockOffset
	Anchors  []TextAnchorSegment
	// WrittenIDsOnly leaves intact only the typed IDs already present in the display tree.
	// No IDs from a read-back tree or anchor segments are proved by this fallback.
	WrittenIDsOnly bool
}

// TextAnchorSegment is an anchor mark's part in one textblock and its margin creation time.
type TextAnchorSegment struct {
	pmdoc.AnchorMarkSegment
	CreatedAt *string
}

// WithTextSources asks a current text read for its live source ranges.
func WithTextSources(ctx context.Context) context.Context {
	return context.WithValue(ctx, textSourcesKey{}, true)
}

type textSourcesKey struct{}

func wantsTextSources(ctx context.Context) bool {
	want, _ := ctx.Value(textSourcesKey{}).(bool)
	return want
}

// TextWithAsks is the document an agent of this build reads through the text routes (GET
// /api/v1/artifacts/{id}/text and its issue and project slug variants, and so `dispatch read` and
// `doc-read`), which a reader that reads the asks member asks for with `Dispatch-Asks: 1`
// (contracts.DispatchAsksHeader; every other reader is served KeptText): its canonical markdown and
// its whole-document token, with its blocks beside them
// when withBlocks, rendered from its tree with the server-owned attributes of every ask block
// (askServerAttributeNames) taken off first, whatever the tree holds: the roll window keeps them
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
// selection and invalid (keptTextTakesOff), so that reader still reads which asks are answered or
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

// keptTextTakesOff are the server-owned attributes of an ask block that KeptText takes off: the
// answer's selection and words (answerWords), and invalid, which no version stores.
//
// kept for one release: stored-ask-state
var keptTextTakesOff = []string{"selected", "answer", "invalid"}

// servedAskTree is tree as the text routes serve it, and whether an ask block of it held an
// attribute the read takes off: every server-owned attribute of each ask block taken off
// (withoutAskServerAttributes) for TextWithAsks, and only those KeptText takes off
// (keptTextTakesOff) where kept. The asks member is read off the tree it answers (textAsks).
func servedAskTree(tree *pmdoc.Node, kept bool) (*pmdoc.Node, bool) {
	// kept for one release: stored-ask-state
	if kept {
		return withoutAskAttributes(tree, keptTextTakesOff)
	}
	return withoutAskServerAttributes(tree)
}

// askedText is TextWithAsks, or KeptText where kept.
func (s *Service) askedText(ctx context.Context, artifactID string, withBlocks, kept bool) (AskedText, error) {
	withSources := wantsTextSources(ctx)
	var stored *storedTextRead
	if !withBlocks {
		var err error
		stored, err = s.storedText(ctx, artifactID, withSources)
		if err != nil {
			return AskedText{}, err
		}
		if stored != nil && !holdsAskOpener(stored.markdown) {
			answer := AskedText{Markdown: stored.markdown, Kept: stored.markdown, Token: stored.token}
			if !withSources {
				return answer, nil
			}
			if sources, proved := s.storedTextSources(ctx, artifactID, stored, true); proved {
				answer.Sources = sources
				return answer, nil
			}
			stored = nil
		}
	}
	var times anchorTimes
	var takeTimes *anchorTimes
	if withSources {
		takeTimes = &times
	}
	read, tree, err := s.readDocumentWithTimes(ctx, artifactID, takeTimes)
	if err != nil {
		if stored != nil && errors.Is(err, ErrDocumentUnloadable) {
			return s.storedAskedText(ctx, artifactID, stored, err, kept, withSources)
		}
		return AskedText{}, err
	}
	// text is the rendering of tree where the read holds one: the cache's, whose blocks are every
	// reader's.
	var text *renderedDocument
	switch {
	case read != nil:
		text = &renderedDocument{markdown: read.markdown, token: read.token, blocks: read.blocks, sources: read.sources}
		tree = read.tree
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
			if withSources && text != nil {
				times = text.sources.anchorTimes()
			}
			tree, text = served, nil
		}
	}
	switch {
	case text == nil && withBlocks:
		render := renderDocumentTree
		if withSources {
			render = renderDocumentTreeWithSources
		}
		rendered, err := render(tree)
		if err == nil {
			err = rendered.tokenErr
		}
		if err != nil {
			return AskedText{}, err
		}
		answer.Markdown, answer.Token, answer.Blocks = rendered.markdown, rendered.token, rendered.blocks
		answer.Sources = rendered.sources
		answer.Sources.setTimes(times)
	case text == nil && withSources:
		answer.Markdown, _, answer.Sources, err = documentMarkdownWithSources(tree)
		if err != nil {
			return AskedText{}, err
		}
		answer.Token, err = nodeToken(tree)
		if err != nil {
			return AskedText{}, err
		}
		answer.Sources.setTimes(times)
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
	if withSources && text != nil {
		answer.Sources = text.sources
	}
	// kept for one release: stored-ask-state
	if !keptRendered {
		answer.Kept = answer.Markdown
	}
	return answer, nil
}

// keptMarkdown is tree, a document's tree from which TextWithAsks took a server-owned attribute
// off, in the kept form KeptText serves and a version stores (keptTextTakesOff): rendered, the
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

// askOpenerMark is what the opening line of every ask block holds and that of no other typed block
// does: the last colon of its fence, the block's type and the brace of its attributes. The
// renderer writes the opening line of every typed block as a fence of three colons or more, the
// block's type and the brace of its attributes, with nothing between them (pmdoc's
// renderer.block), and the parser opens a typed block on that spelling alone
// (pmdoc.ParseTypedDirectiveOpen), whose type holds no colon. Whatever stands before the fence - a
// list item's marker or indentation, a blockquote's `>`, the indentation of a block the ask block
// is nested in - and however many colons the fence takes where it nests, the colon right before
// `ask{` is the fence's last. `ask{` alone would also match the opener of every other typed block
// whose type ends in ask, `:::plan_task{` among them. The test of a stored text for an ask block
// (holdsAskOpener) and the search of an owner's documents for the copies of an ask (copiesOf,
// through copyOpenerArgs) both look for it.
const askOpenerMark = ":ask{"

// holdsAskOpener reports whether markdown holds the opening line of an ask block, as far as one
// search of it can tell: whether it holds askOpenerMark. A markdown that holds the mark outside an
// opener, in a code block or a sentence, is read back into a tree all the same, as one that holds
// an ask block is.
func holdsAskOpener(markdown string) bool {
	return strings.Contains(markdown, askOpenerMark)
}

// storedAskedText is askedText for stored, the markdown and the token of the document's latest
// version, which a room of this process holds, where the history the room stands behind does not
// decode (unloadable, the read's error): the version's markdown read back into a tree
// (pmdoc.ParseRendering), rendered again only where an ask block of it held an attribute the
// read takes off (servedAskTree), with the version's own token, and the asks of the tree it
// serves. A markdown that does not read back answers unloadable.
func (s *Service) storedAskedText(ctx context.Context, artifactID string, stored *storedTextRead, unloadable error, kept, withSources bool) (AskedText, error) {
	s.hooks.countStoredAskedText(artifactID)
	tree, err := pmdoc.ParseRendering(stored.markdown)
	if err != nil {
		return AskedText{}, unloadable
	}
	answer := AskedText{Markdown: stored.markdown, Token: stored.token}
	served, took := servedAskTree(tree, kept)
	if withSources && took {
		// ParseRendering mints missing IDs. Retain only typed IDs the stored Markdown
		// actually writes before rendering the stripped form.
		removeUnwrittenTypedIDs(served, stored.markdown)
	}
	answer, err = s.renderServedText(ctx, artifactID, answer, served, false, took)
	if err != nil || !withSources {
		return answer, err
	}
	if answer.Markdown == stored.markdown {
		if sources, proved := s.storedTextSources(ctx, artifactID, stored, false); proved {
			answer.Sources = sources
			return answer, nil
		}
	}
	s.log().Warn("dispatch: cannot prove live block IDs or anchor marks from an unloadable document", "artifact", artifactID)
	answer.Sources.WrittenIDsOnly = true
	return answer, nil
}

func removeUnwrittenTypedIDs(tree *pmdoc.Node, markdown string) {
	type identity struct{ kind, id string }
	written := make(map[identity]bool)
	pmdoc.Walk(pmdoc.ReadForDisplay(markdown, pmdoc.DisplayLatest), func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) {
			written[identity{node.Type, blockID(node)}] = true
		}
		return true
	})
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) && !written[identity{node.Type, blockID(node)}] {
			delete(node.Attrs, pmdoc.BlockIDAttr)
		}
		return true
	})
}

// VersionAskedText is markdown, the text of a version of document artifactID, as the text routes
// serve a document (TextWithAsks, or KeptText where kept), with its blocks beside it when
// withBlocks. A markdown that holds no ask block's opener (holdsAskOpener) is served without
// blocks as it is stored, with no parse, as askedText serves such a document. Every other read
// reads the markdown back into a tree (pmdoc.ParseRendering) once and serves it from that tree
// (servedText): rendered again where withBlocks, with its blocks, which for a version that holds
// no ask block are the version's rendering and its blocks as VersionRenderingBlocks gives them but
// for the id of a block whose stored text names none, which this parse mints from the process's
// generator rather than from the version's text, or where an ask block of it held an attribute
// the read takes off (servedAskTree), and with the asks of the tree it serves (textAsks). A
// version that this read cannot read back is refused as its blocks
// are (documentSchemaError): a NewerContentError for an element this build does not know, an
// OutsideSchemaError for any other schema refusal. A version that holds an ask block is never
// served its stored bytes in place of that refusal, since they can hold an answer's words and
// selection, which the text routes take off. The token is the caller's. The text route reads a
// version so at a cut (api's artifactTextAtTheCut), where every statement reads the asks as the
// shadows give them at the cut, so each ask reads its answer as the ask's newest state event at
// the cut carries it.
func (s *Service) VersionAskedText(ctx context.Context, artifactID, markdown string, withBlocks, kept bool) (AskedText, error) {
	if !withBlocks && !holdsAskOpener(markdown) {
		// kept for one release: stored-ask-state
		return AskedText{Markdown: markdown, Kept: markdown}, nil
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return AskedText{}, fmt.Errorf("read a version of document %s back into a tree: %w", artifactID, documentSchemaError(err))
	}
	return s.servedText(ctx, artifactID, AskedText{Markdown: markdown}, tree, withBlocks, kept)
}

// servedText is text, whose markdown tree was read back from, as the text routes serve it, from
// the tree the read serves (servedAskTree): where withBlocks, that tree's rendering and its
// blocks; else its markdown, rendered from that tree again only where an ask block of it held an
// attribute the read takes off; and the asks of that tree (textAsks). The token is text's, and its
// kept form is the markdown tree was read back from, a version's stored text.
func (s *Service) servedText(ctx context.Context, artifactID string, text AskedText, tree *pmdoc.Node, withBlocks, kept bool) (AskedText, error) {
	served, took := servedAskTree(tree, kept)
	return s.renderServedText(ctx, artifactID, text, served, withBlocks, took)
}

func (s *Service) renderServedText(ctx context.Context, artifactID string, text AskedText, served *pmdoc.Node, withBlocks, took bool) (AskedText, error) {
	// kept for one release: stored-ask-state
	text.Kept = text.Markdown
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
		if node.Type == "ask" {
			blocks = append(blocks, node)
		}
		return true
	})
	if len(blocks) == 0 {
		return nil, nil
	}
	entries := make([]model.TextAsk, len(blocks))
	for index, node := range blocks {
		id, _ := node.Attrs[pmdoc.BlockIDAttr].(string)
		entries[index] = model.TextAsk{BlockID: id}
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
// reads them (api's askNodeAnswerColumn). An ask whose row names no node - one a process of the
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
	next, _ := withBlocksOfTypeChanged(tree, "ask", show)
	return next
}

// withBlocksOfTypeChanged is a copy of tree in which each block of blockType is the node show
// answers for it, where show says it changed one, and whether it did. Each container on the way to
// such a block is a fresh node, and every other node is the tree's own. A tree none of whose blocks
// of the type show changes is answered as it is. show answers a shallow copy whose attributes
// changed and mutates neither the block it is given nor its children: the walk goes on into the
// block's own children and sets them on the copy.
func withBlocksOfTypeChanged(tree *pmdoc.Node, blockType string, show func(*pmdoc.Node) (*pmdoc.Node, bool)) (*pmdoc.Node, bool) {
	node, changed := tree, false
	if tree.Type == blockType {
		node, changed = show(tree)
	}
	if tree.Type == "text" || len(tree.Children) == 0 {
		return node, changed
	}
	var children []*pmdoc.Node
	for index, child := range tree.Children {
		next, took := withBlocksOfTypeChanged(child, blockType, show)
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
