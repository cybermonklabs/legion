package api

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// searchSnippetPiecesMissEvent reports a block ask hit whose snippet tree is the one read of its
// cut, because the cut could not be drawn from the ask's pieces.
const searchSnippetPiecesMissEvent = "dispatch: a block ask's search snippet could not be drawn from its pieces"

// blockAskSnippets is the block ask hits whose snippet trees a route search draws once their
// pieces are read (drawBlockAskSnippets), each kept by the result its scan filled. Two scans of one
// search can run beside each other (runHedgedMeaningSearch), so each keeps its hits under mu, and
// only the hits of the answer the search gives are drawn.
type blockAskSnippets struct {
	mu   sync.Mutex
	hits map[*displaymodel.SearchResult]searchSnippetRead
}

// newBlockAskSnippets is where a search that draws trees keeps its block ask hits, nil for one
// that draws none.
func newBlockAskSnippets(trees bool) *blockAskSnippets {
	if !trees {
		return nil
	}
	return &blockAskSnippets{hits: map[*displaymodel.SearchResult]searchSnippetRead{}}
}

// keep keeps the snippet read of each block ask hit of results that pending names by its index.
func (snippets *blockAskSnippets) keep(results []displaymodel.SearchResult, pending map[int]searchSnippetRead) {
	if snippets == nil || len(pending) == 0 {
		return
	}
	snippets.mu.Lock()
	defer snippets.mu.Unlock()
	for index, read := range pending {
		snippets.hits[&results[index]] = read
	}
}

// blockAskPiecesStatement reads, of the asks whose ids $1 holds (uuid[]) that are block asks, the
// row, the answer its node holds, the pieces of its search text with the field each is
// (askSearchPieceFieldsOf), whether the newest version of its block's document reads math by its
// stamp (blockDocumentReadsMathSQL), and whether a stored rendering of a label one of its answers
// chose reads math (drawBlockAskSnippets). At a cut the asks are the asks shadow at the cut, as
// the statement that cut their snippets read them, and the newest version is the newest at the
// cut.
var blockAskPiecesStatement = fmt.Sprintf(`select %s, %s,
	p.pieces, p.sections, p.ordinals, p.parts,
	%s,
	exists (select 1 from ask_chosen_label_sources s where s.ask_id = a.id and s.sources @> '[{"math": true}]')
	from asks a cross join %s p
	where a.id = any($1::uuid[]) and a.block_id is not null`,
	docs.AskColumns, asks.NodeAnswerColumn("a"), blockDocumentReadsMathSQL("a"), askSearchPieceFieldsOf("a"))

// blockAskPieces is a block ask hit's ask, the pieces of its search text, each with its field, and
// whether its document's newest version and its stored chosen-label renderings read math.
type blockAskPieces struct {
	ask                      model.Ask
	pieces                   []string
	sections                 []int32
	ordinals                 []int64
	parts                    []int32
	mathDocument, mathLabels bool
}

// drawBlockAskSnippets draws, in place, the snippet tree of each block ask hit of results that
// snippets kept: from the pieces of the ask's text (pmdoc.DisplaySearchPiecesJSON), where a piece
// reads otherwise than the one read of the cut, and else by that one read (searchSnippetRead).
// Each piece is drawn as the ask draws it: its question, and each option's label and description,
// as the flat text of its document's block, or from the document's own text where that text holds
// a formula and the block is the row's (docs.AskBlockRendering.Matching); each chosen label from
// the rendering its answer stored, or as its flat text where the answer stored none or one that
// does not match its chosen slots (readChosenSources); the answer's own words in this build's
// input grammar, the base grammar on an ordinary build; and each space between them as itself.
//
// A document can hold a formula a row's text matches only where its newest version (at a cut, its
// newest then) reads math by its stamp, since settlement writes that version beside the row, and
// a stored rendering draws a formula only where it reads math. So a hit's document is read only
// where the first holds, each such document once for every hit on it (readAskRenderings), and its
// answer's stored renderings only where the second holds, in one query (readChosenSources). A hit
// of neither, whose answer's words read alike in either grammar, reads as the one read of its cut,
// as every hit of main's data does. A hit whose cut cannot be drawn from its pieces, as where the
// ask changed after the statement read it, keeps the one read, and is logged. So does every hit
// where the read of the pieces fails, also logged; a failed read of a document or of the label
// renderings draws those pieces from the row, as every read does (readAskRenderings,
// readChosenSources). Only a read whose request has ended fails the search.
func (s *server) drawBlockAskSnippets(ctx context.Context, results []displaymodel.SearchResult, snippets *blockAskSnippets) error {
	if snippets == nil {
		return nil
	}
	kept := map[int]searchSnippetRead{}
	var ids []string
	snippets.mu.Lock()
	for index := range results {
		if read, found := snippets.hits[&results[index]]; found {
			kept[index] = read
			ids = append(ids, results[index].ID)
		}
	}
	snippets.mu.Unlock()
	if len(ids) == 0 {
		return nil
	}
	sources := &displayTreeReader{sources: s, ctx: ctx}
	read, err := s.readBlockAskPieces(ctx, ids)
	if err != nil {
		if !sources.drawsFromRows() {
			return err
		}
		slog.Warn("dispatch: read the pieces of a search's block asks failed; each keeps the one read of its cut",
			"hits", len(ids), "error", err)
		read = nil
	}
	for _, hit := range read {
		if hit.mathDocument {
			sources.nativeAsks = append(sources.nativeAsks, nativeAskRead{artifactID: *hit.ask.BlockArtifactID, blockID: *hit.ask.BlockID, mathDocument: true})
		}
		if hit.mathLabels && hit.ask.Answer != nil && len(hit.ask.Answer.Selected) > 0 {
			sources.chosen = append(sources.chosen, chosenLabelRead{askID: hit.ask.ID, block: true, answer: *hit.ask.Answer})
		}
	}
	renderings, err := sources.readAskRenderings()
	if err != nil {
		return err
	}
	labels, err := sources.readChosenSources()
	if err != nil {
		return err
	}
	for index, snippet := range kept {
		result := &results[index]
		hit, found := read[result.ID]
		result.SnippetTree, result.SnippetTreeTaskComments = blockAskSnippetTree(result.ID, snippet, hit, found, renderings, labels)
	}
	return nil
}

// blockAskSnippetTree is the snippet tree of the block ask hit id, whose snippet read is snippet,
// and whose pieces are hit where found: drawn from them where one reads otherwise than snippet's
// one read draws it, and else by that one read.
func blockAskSnippetTree(id string, snippet searchSnippetRead, hit blockAskPieces, found bool,
	renderings map[string]map[string]docs.AskBlockRendering, labels map[chosenAnswerKey][]chosenLabelSource) (displaymodel.DisplayTree, []int) {
	if found {
		if reads := hit.reads(renderings[*hit.ask.BlockArtifactID], labels); readsApart(hit.pieces, reads) {
			tree, eligible, composed, err := pmdoc.DisplaySearchPiecesJSON(snippet.cut, snippet.source, snippet.start, snippet.stop, snippet.mode,
				snippet.grammar, pmdoc.SearchSource{Text: strings.Join(hit.pieces, ""), WindowStart: snippet.windowStart, Pieces: hit.pieces}, reads)
			switch {
			case err != nil:
				slog.Warn(searchSnippetPiecesMissEvent, "id", id, "error", err)
			case composed:
				return displaymodel.DisplayTree(tree), eligible
			}
		}
	}
	return snippet.tree("ask", id)
}

// readsApart reports whether a piece of pieces reads, as reads says, otherwise than the flat-text
// grammar reads its bytes: one drawn from a rendering, or one read in another grammar whose bytes
// hold a `$` or the word math, which no two grammars read apart without.
func readsApart(pieces []string, reads []pmdoc.SearchPieceRead) bool {
	flat := pmdoc.FlatText("").Grammar()
	for index, read := range reads {
		if read.Native != "" || !read.Literal && read.Grammar != flat &&
			(!pmdoc.ReadsAlikeInEitherGrammar(pieces[index]) || strings.Contains(pieces[index], "math")) {
			return true
		}
	}
	return false
}

// readBlockAskPieces reads the block asks ids names (blockAskPiecesStatement), by id, their
// answers as their nodes hold them (asks.NodeAnswer.ApplyTo), as the search text's answer is
// (askSearchTextOf). An id that names no block ask any longer reads nothing.
func (s *server) readBlockAskPieces(ctx context.Context, ids []string) (map[string]blockAskPieces, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, blockAskPiecesStatement, ids)
	if err != nil {
		return nil, fmt.Errorf("read the pieces of the search's block asks: %w", err)
	}
	defer rows.Close()
	read := map[string]blockAskPieces{}
	for rows.Next() {
		var hit blockAskPieces
		var nodeAnswer []byte
		hit.ask, err = docs.ScanAsk(rows, &nodeAnswer, &hit.pieces, &hit.sections, &hit.ordinals, &hit.parts, &hit.mathDocument, &hit.mathLabels)
		if err != nil {
			return nil, fmt.Errorf("scan the pieces of a search's block ask: %w", err)
		}
		node, err := asks.ReadNodeAnswer(nodeAnswer)
		if err != nil {
			return nil, fmt.Errorf("read search ask %s: %w", hit.ask.ID, err)
		}
		node.ApplyTo(&hit.ask)
		if hit.ask.BlockArtifactID == nil || hit.ask.BlockID == nil || len(hit.sections) != len(hit.pieces) ||
			len(hit.ordinals) != len(hit.pieces) || len(hit.parts) != len(hit.pieces) {
			continue
		}
		read[hit.ask.ID] = hit
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the pieces of the search's block asks: %w", err)
	}
	return read, nil
}

// reads is how the snippet draws each piece of the hit's text, given the renderings of the
// blocks of the ask's document (readAskRenderings) and the stored renderings of answers' chosen
// labels (readChosenSources), one for each of an answer's chosen slots where it has any.
func (hit blockAskPieces) reads(blocks map[string]docs.AskBlockRendering, labels map[chosenAnswerKey][]chosenLabelSource) []pmdoc.SearchPieceRead {
	var question docs.AskTextRendering
	var options []docs.AskOptionRendering
	if block, held := blocks[*hit.ask.BlockID]; held {
		question, options = block.Matching(hit.ask.Question, hit.ask.Options)
	}
	var chosen []chosenLabelSource
	if answer := hit.ask.Answer; answer != nil {
		chosen = labels[chosenKey(hit.ask.ID, *answer)]
	}
	flat := pmdoc.SearchPieceRead{Grammar: pmdoc.FlatText("").Grammar()}
	reads := make([]pmdoc.SearchPieceRead, len(hit.pieces))
	for index := range hit.pieces {
		read := flat
		at := int(hit.ordinals[index]) - 1
		switch section, part := hit.sections[index], hit.parts[index]; {
		case section == 0:
			read = nativeSearchPiece(question, flat)
		case section == 2 && part == 1 && at < len(options):
			read = nativeSearchPiece(options[at].Label, flat)
		case section == 2 && part == 3 && at < len(options):
			read = nativeSearchPiece(options[at].Description, flat)
		case section == 4:
			read = pmdoc.SearchPieceRead{Grammar: pmdoc.InputText(hit.pieces[index]).Grammar()}
		case section == 6 && part == 1 && at < len(chosen):
			read = pmdoc.SearchPieceRead{Grammar: pmdoc.RenderedText(chosen[at].Markdown, *chosen[at].Math).Grammar()}
			if chosen[at].Markdown != hit.pieces[index] {
				read.Native = chosen[at].Markdown
			}
		case section%2 == 1 || part%2 == 0:
			read = pmdoc.SearchPieceRead{Literal: true}
		}
		reads[index] = read
	}
	return reads
}

// nativeSearchPiece is how a snippet draws a text of a block ask's block: from the document's
// text where that text holds a formula, in the grammar its render wrote, and else as flat draws
// the row's flat text.
func nativeSearchPiece(native docs.AskTextRendering, flat pmdoc.SearchPieceRead) pmdoc.SearchPieceRead {
	if !native.Formula {
		return flat
	}
	return pmdoc.SearchPieceRead{Grammar: pmdoc.RenderedText(native.Markdown, native.Read.Math).Grammar(), Native: native.Markdown}
}
