package docs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func decodeExactly(encoded []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more stands after the value")
	}
	again, err := json.Marshal(into)
	if err != nil {
		return err
	}
	var given, held any
	if err := errors.Join(json.Unmarshal(encoded, &given), json.Unmarshal(again, &held)); err != nil {
		return err
	}
	if !reflect.DeepEqual(given, held) {
		return fmt.Errorf("the value lacks a field that belongs to it: %.300s", encoded)
	}
	return nil
}

type editorRefusal interface {
	refusal(at refusedPlace) (refusal, broken error)
}

type refusedPlace struct {
	tree  *pmdoc.Node
	retry func(answer *editorAnswer) (*editorEdit, error)
}

var editorRefusals = map[string]func() editorRefusal{
	"error":               func() editorRefusal { return new(editorCauseRefusal) },
	"invalid op":          func() editorRefusal { return new(editorInvalidOp) },
	"block not found":     func() editorRefusal { return new(editorBlockNotFound) },
	"heading not found":   func() editorRefusal { return new(editorHeadingNotFound) },
	"quote not found":     func() editorRefusal { return new(editorQuoteNotFound) },
	"anchor ambiguous":    func() editorRefusal { return new(editorAnchorAmbiguous) },
	"quote spans blocks":  func() editorRefusal { return new(editorQuoteSpansBlocks) },
	"find crosses span":   func() editorRefusal { return new(editorFindCrossesSpan) },
	"insert does not fit": func() editorRefusal { return new(editorInsertDoesNotFit) },
}

func refusalOf(encoded json.RawMessage, at refusedPlace) (refusal, broken error) {
	var named editorKind
	if err := json.Unmarshal(encoded, &named); err != nil {
		return nil, err
	}
	made, known := editorRefusals[named.Kind]
	if !known {
		return nil, fmt.Errorf("a refusal has the kind %q", named.Kind)
	}
	held := made()
	if err := decodeExactly(encoded, held); err != nil {
		return nil, err
	}
	return held.refusal(at)
}

type editorKind struct {
	Kind string `json:"kind"`
}

type editorCause struct {
	Wraps   string `json:"wraps"`
	Message string `json:"message"`
}

var editorCauses = []error{
	pmdoc.ErrTargetNotFound, pmdoc.ErrTargetSpansBlocks, pmdoc.ErrTableWidth, ErrDocumentTooLarge, ErrInvalidMarkdown, pmdoc.ErrSchema,
}

func (c editorCause) wrapped() (refusal, broken error) {
	at := slices.IndexFunc(editorCauses, func(cause error) bool { return cause.Error() == c.Wraps })
	if at < 0 {
		return nil, fmt.Errorf("a refusal wraps %q", c.Wraps)
	}
	before, after, holds := strings.Cut(c.Message, c.Wraps)
	if !holds {
		return nil, fmt.Errorf("the refusal %q does not name %q", c.Message, c.Wraps)
	}
	return fmt.Errorf("%s%w%s", before, editorCauses[at], after), nil
}

type editorCauseRefusal struct {
	editorKind
	editorCause
}

func (r *editorCauseRefusal) refusal(refusedPlace) (refusal, broken error) { return r.wrapped() }

type editorInvalidOp struct {
	editorKind
	Field  string       `json:"field"`
	Reason string       `json:"reason"`
	Cause  *editorCause `json:"cause,omitempty"`
}

func (r *editorInvalidOp) refusal(refusedPlace) (refusal, broken error) {
	invalid := &ErrInvalidOp{Field: r.Field, Reason: r.Reason}
	if r.Cause != nil {
		if invalid.Err, broken = r.Cause.wrapped(); broken != nil {
			return nil, broken
		}
	}
	return invalid, nil
}

type editorBlockNotFound struct {
	editorKind
	Block   string `json:"block"`
	Op      string `json:"op"`
	Field   string `json:"field"`
	Quote   string `json:"quote"`
	Current string `json:"current"`
}

func (r *editorBlockNotFound) refusal(refusedPlace) (refusal, broken error) {
	return &ErrBlockNotFound{Block: r.Block, Op: r.Op, Field: r.Field, Quote: r.Quote, Current: r.Current}, nil
}

type editorHeadingNotFound struct {
	editorKind
	Title   string   `json:"title"`
	Nearest []string `json:"nearest"`
}

func (r *editorHeadingNotFound) refusal(refusedPlace) (refusal, broken error) {
	return &pmdoc.ErrHeadingNotFound{Title: r.Title, Nearest: nilIfEmpty(r.Nearest)}, nil
}

func nilIfEmpty[Item any](items []Item) []Item {
	if len(items) == 0 {
		return nil
	}
	return items
}

type editorQuoteNotFound struct {
	editorKind
	Quote   string   `json:"quote"`
	Nearest []string `json:"nearest"`
	Matches int      `json:"matches"`
	Cells   []string `json:"cells"`
	Field   string   `json:"field"`
}

func (r *editorQuoteNotFound) refusal(refusedPlace) (refusal, broken error) {
	return &ErrQuoteNotFound{Quote: r.Quote, Nearest: nilIfEmpty(r.Nearest), Matches: r.Matches, Cells: nilIfEmpty(r.Cells), Field: r.Field}, nil
}

type editorQuoteSpansBlocks struct {
	editorKind
	Quote string   `json:"quote"`
	Cells []string `json:"cells"`
	Field string   `json:"field"`
}

func (r *editorQuoteSpansBlocks) refusal(refusedPlace) (refusal, broken error) {
	return &ErrQuoteSpansBlocks{Quote: r.Quote, Cells: nilIfEmpty(r.Cells), Field: r.Field}, nil
}

type editorPlace struct {
	Block  []int `json:"block"`
	Offset int   `json:"offset"`
}

func (p editorPlace) positionIn(tree *pmdoc.Node) (int, error) {
	at, node := 0, tree
	for depth, index := range p.Block {
		if index < 0 || index >= len(node.Children) {
			return 0, fmt.Errorf("the document has no block at %v", p.Block)
		}
		if depth > 0 {
			at++
		}
		for _, before := range node.Children[:index] {
			at += pmdoc.Size(before)
		}
		node = node.Children[index]
	}
	if at += p.Offset; len(p.Block) == 0 || p.Offset < 0 || at > pmdoc.Size(tree) {
		return 0, fmt.Errorf("the document has no place %d of the block at %v", p.Offset, p.Block)
	}
	return at, nil
}

type editorSpan struct {
	From editorPlace `json:"from"`
	To   editorPlace `json:"to"`
}

func (s editorSpan) rangeIn(tree *pmdoc.Node) (pmdoc.Range, error) {
	from, err := s.From.positionIn(tree)
	if err != nil {
		return pmdoc.Range{}, err
	}
	to, err := s.To.positionIn(tree)
	if err == nil && to < from {
		err = fmt.Errorf("a span ends at %d, before its start at %d", to, from)
	}
	return pmdoc.Range{From: from, To: to}, err
}

type editorAnchorAmbiguous struct {
	editorKind
	Names      string            `json:"names"`
	Target     string            `json:"target"`
	Candidates []editorCandidate `json:"candidates"`
}

type editorCandidate struct {
	editorSpan
	Context string `json:"context"`
}

func (r *editorAnchorAmbiguous) refusal(at refusedPlace) (refusal, broken error) {
	ambiguous := &ErrAnchorAmbiguous{Kind: r.Names, Target: r.Target}
	for _, candidate := range r.Candidates {
		place, err := candidate.rangeIn(at.tree)
		if err != nil {
			return nil, err
		}
		ambiguous.Candidates = append(ambiguous.Candidates, pmdoc.Candidate{Range: place, Context: candidate.Context})
	}
	return ambiguous, nil
}

var editorCrossings = map[string]pmdoc.Crossing{
	"edge": pmdoc.CrossesEdge, "edge on space": pmdoc.LeavesEdgeOnSpace, "split on space": pmdoc.SplitsOnSpace,
	"another link": pmdoc.SpellsAnotherLink, "another link alone": pmdoc.SpellsAnotherLinkAlone,
	"removed link": pmdoc.RemovesAnotherLink, "link written as its text": pmdoc.CutsLinkWrittenAsItsText,
}

type editorFindCrossesSpan struct {
	editorKind
	Quote           string           `json:"quote"`
	Span            editorCutSpan    `json:"span"`
	Crossing        string           `json:"crossing"`
	Cut             []editorCutSpan  `json:"cut"`
	Own             *editorNamedFind `json:"own,omitempty"`
	OwnSpellsMarkup bool             `json:"ownSpellsMarkup"`
	Another         *editorCutSpan   `json:"another,omitempty"`
	Blocked         *editorCutSpan   `json:"blocked,omitempty"`
	Blocking        string           `json:"blocking,omitempty"`
	Kept            []string         `json:"kept"`
	Writes          bool             `json:"writes"`
}

type editorNamedFind struct {
	Quote      string `json:"quote"`
	Occurrence *int   `json:"occurrence,omitempty"`
}

type editorCutSpan struct {
	Mark json.RawMessage `json:"mark"`
	Text string          `json:"text"`
	At   editorSpan      `json:"at"`
}

func (s editorCutSpan) spanIn(tree *pmdoc.Node) (pmdoc.Span, error) {
	place, err := s.At.rangeIn(tree)
	if err != nil {
		return pmdoc.Span{}, err
	}
	marked, err := doctext.EditorBlock(slices.Concat([]byte(`{"type":"paragraph","content":[{"type":"text","text":"x","marks":[`), s.Mark, []byte(`]}]}`)))
	if err != nil {
		return pmdoc.Span{}, err
	}
	if len(marked.Children) != 1 || len(marked.Children[0].Marks) != 1 {
		return pmdoc.Span{}, fmt.Errorf("%.100s is no mark", s.Mark)
	}
	return pmdoc.Span{Mark: marked.Children[0].Marks[0], Text: s.Text, Range: place}, nil
}

func (r *editorFindCrossesSpan) refusal(at refusedPlace) (refusal, broken error) {
	crossing, known := editorCrossings[r.Crossing]
	blocking, blocks := editorCrossings[r.Blocking]
	if !known || blocks != (r.Blocking != "") {
		return nil, fmt.Errorf("a find crosses a span as %q, blocked as %q", r.Crossing, r.Blocking)
	}
	crosses := &ErrFindCrossesSpan{
		Quote: r.Quote, Crossing: crossing, OwnSpellsMarkup: r.OwnSpellsMarkup, Blocking: blocking, Kept: nilIfEmpty(r.Kept), Writes: r.Writes,
	}
	if r.Own != nil {
		crosses.Own = NamedFind(*r.Own)
	}
	if crosses.Span, broken = r.Span.spanIn(at.tree); broken != nil {
		return nil, broken
	}
	for _, cut := range r.Cut {
		span, err := cut.spanIn(at.tree)
		if err != nil {
			return nil, err
		}
		crosses.Cut = append(crosses.Cut, span)
	}
	for _, other := range []struct {
		given *editorCutSpan
		held  *pmdoc.Span
	}{{r.Another, &crosses.Another}, {r.Blocked, &crosses.Blocked}} {
		if other.given == nil {
			continue
		}
		if *other.held, broken = other.given.spanIn(at.tree); broken != nil {
			return nil, broken
		}
	}
	return crosses, nil
}

type editorNamedBlock struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type editorInsertDoesNotFit struct {
	editorKind
	Op           string            `json:"op"`
	Field        string            `json:"field"`
	Anchor       string            `json:"anchor"`
	Holder       editorNamedBlock  `json:"holder"`
	Rule         string            `json:"rule"`
	Broken       string            `json:"broken"`
	Reading      *editorNamedBlock `json:"reading,omitempty"`
	Outer        *editorNamedBlock `json:"outer,omitempty"`
	StandsInside string            `json:"standsInside,omitempty"`
	Ahead        *editorAnswer     `json:"ahead,omitempty"`
	Outside      *editorAnswer     `json:"outside,omitempty"`
}

func (r *editorInsertDoesNotFit) refusal(at refusedPlace) (refusal, broken error) {
	misfit := &ErrInsertDoesNotFit{
		Op: r.Op, Field: r.Field, Anchor: r.Anchor, StandsInside: r.StandsInside,
		RuleBreak: pmdoc.RuleBreak{HolderType: r.Holder.Type, HolderID: r.Holder.ID, Rule: pmdoc.BlockContentRule(r.Rule), Broken: r.Broken},
	}
	if r.Reading != nil {
		misfit.ReadingType, misfit.ReadingID = r.Reading.Type, r.Reading.ID
	}
	if r.Outer != nil {
		misfit.OuterType, misfit.OuterID = r.Outer.Type, r.Outer.ID
	}
	if at.retry == nil {
		return misfit, nil
	}
	_, outside := misfit.outsideAnchor()
	if (r.Ahead != nil) != (misfit.ReadingID != "") || (r.Outside != nil) != (outside != "") {
		return nil, errors.New("an insert that does not fit lacks an answer for another place, or has one for no place")
	}
	if r.Ahead != nil {
		if misfit.aheadEdit, broken = at.retry(r.Ahead); broken != nil {
			return nil, broken
		}
	}
	if r.Outside != nil {
		if misfit.outsideEdit, broken = at.retry(r.Outside); broken != nil {
			return nil, broken
		}
	}
	return misfit, nil
}
