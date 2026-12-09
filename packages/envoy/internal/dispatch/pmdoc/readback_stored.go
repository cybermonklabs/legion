package pmdoc

import "errors"

// storedReading records both the whole-document difference and its identified blocks.
type storedReading struct {
	read       WrittenReadBack
	difference string
	found      []misread
}

func (s storedReading) misread() misread {
	switch {
	case s.difference == "":
		return misread{}
	case len(s.found) > 0:
		return s.found[0]
	}
	return misread{kind: "doc", reason: s.difference}
}

// storedMisread compares the exact stored text with the tree it was written from.
// Uploads and edits use this same comparison, including text, marks and attributes.
func storedMisread(doc *Node, markdown string) (reading storedReading, refused error, err error) {
	read, err := readStored(doc, markdown)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return storedReading{}, err, nil
		}
		return storedReading{}, nil, err
	}
	written := asWritten(doc)
	reading = storedReading{read: read, difference: readDifference(written, read.Tree, skip{})}
	if reading.difference != "" {
		reading.found = misreads(written, read.Tree, skip{})
	}
	return reading, nil, nil
}

// StoredMisread identifies a stale difference without quoting the document.
type StoredMisread struct {
	Block, Kind string
}

// StoredVerdict is the upload-equivalent verdict on an edit's stored text.
// Block identifies the refused block, and Excused lists differences already present.
type StoredVerdict struct {
	Refusal error
	Block   string
	Excused []StoredMisread
}

// RefuseMisreadStored judges markdown, the text an edit will store as after, as an upload of it is
// judged. It excuses only the same difference under the same block id in previous, the text
// before held as, a stale spread kept on an unchanged item, or a parser refusal that blocks of the
// same ids and refusal classes explain before the edit; the blocks beside a parser refusal it
// excuses are judged still (refusedStoredVerdict). before's block ids are those after holds the
// same blocks under, so a caller that stamped ids on the blocks it found without one passes the
// tree it stamped. A nil before excuses nothing, and non-schema errors remain errors.
func RefuseMisreadStored(before *Node, previous string, after *Node, markdown string) (StoredVerdict, error) {
	reading, refused, err := storedMisread(after, markdown)
	switch {
	case err != nil:
		return StoredVerdict{}, err
	case refused != nil:
		return refusedStoredVerdict(before, previous, after, refused)
	case reading.difference == "":
		return StoredVerdict{}, nil
	}
	known, err := storedMisreadsOf(before, previous)
	if err != nil {
		return StoredVerdict{}, err
	}
	var verdict StoredVerdict
	for _, found := range reading.found {
		if found.id != "" && (known.same[sameMisread{found.id, found.differs}] || known.keptSpread(found, before, after)) {
			verdict.Excused = append(verdict.Excused, StoredMisread{Block: found.id, Kind: found.kind})
			continue
		}
		if verdict.Refusal == nil {
			verdict.Refusal, verdict.Block = refuseMisread(found.reason, nil, nil), found.id
		}
	}
	if len(reading.found) == 0 {
		verdict.Refusal = refuseMisread(reading.misread().reason, nil, nil)
	}
	return verdict, nil
}

// refusedStoredVerdict is RefuseMisreadStored's verdict on a stored text the parser refuses
// (refused). The refusal is excused only where blocks before already held under the same ids are
// refused alone for the same reasons and explain it (staleRefusal). The parser then reads nothing
// of the text, so every other block is judged as the rest of the document reads back without the
// excused blocks: the rest of after, rendered, judged as a stored text against the rest of before
// rendered the same way. The verdict is that judgement's, beside the blocks excused, so a block an
// edit leaves reading back otherwise is refused even where it stands beside an old unreadable one.
func refusedStoredVerdict(before *Node, previous string, after *Node, refused error) (StoredVerdict, error) {
	excused, err := staleRefusal(before, previous, after, refused)
	if err != nil {
		return StoredVerdict{}, err
	}
	if excused == nil {
		return StoredVerdict{Refusal: refuseMisread("", refused, nil)}, nil
	}
	ids := make(map[string]bool, len(excused))
	for _, block := range excused {
		ids[block.Block] = true
	}
	rest := withoutBlocks(after, ids)
	if len(rest.Children) == 0 {
		return StoredVerdict{Excused: excused}, nil
	}
	markdown, err := Render(rest)
	if err != nil {
		return StoredVerdict{}, err
	}
	// A before holding nothing but the excused blocks excuses nothing of the rest.
	var restBefore *Node
	var restPrevious string
	if held := withoutBlocks(before, ids); len(held.Children) > 0 {
		if restPrevious, err = Render(held); err != nil {
			return StoredVerdict{}, err
		}
		restBefore = held
	}
	verdict, err := RefuseMisreadStored(restBefore, restPrevious, rest, markdown)
	if err != nil {
		return StoredVerdict{}, err
	}
	verdict.Excused = append(excused, verdict.Excused...)
	return verdict, nil
}

// withoutBlocks is doc without the document-level blocks whose ids ids holds, sharing the others.
func withoutBlocks(doc *Node, ids map[string]bool) *Node {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: make([]*Node, 0, len(doc.Children))}
	for _, block := range doc.Children {
		if !ids[block.ID()] {
			out.Children = append(out.Children, block)
		}
	}
	return out
}

// storedRefusalClass distinguishes parser refusals for staleRefusal.
// Its result is fixed package wording, not text supplied by a document.
func storedRefusalClass(err error) string {
	for _, class := range [...]error{ErrTablePadding, ErrBlockHTML, ErrMarkNotAllowed, ErrUnknownElement, ErrBlockPointer, ErrMisreadRendering, ErrRenderingRefused, ErrSchema} {
		if errors.Is(err, class) {
			return class.Error()
		}
	}
	return ""
}

// staleRefusal excuses a parser refusal only when every refused top-level block
// was refused alone under the same id and class before, and one explains the whole.
// It answers the blocks it excused, or nil where it excuses nothing.
func staleRefusal(before *Node, previous string, after *Node, refused error) ([]StoredMisread, error) {
	if before == nil {
		return nil, nil
	}
	if _, previousRefused, err := storedMisread(before, previous); err != nil || previousRefused == nil {
		return nil, err
	}
	whole := storedRefusalClass(refused)
	var held map[string]*Node
	var excused []StoredMisread
	explained := false
	for _, block := range after.Children {
		alone := ReadBackBlock(block).Read
		if alone == nil {
			continue
		}
		if !errors.Is(alone, ErrSchema) {
			return nil, alone
		}
		id := block.ID()
		if id == "" {
			return nil, nil
		}
		if held == nil {
			held = blocksByID(before.Children)
		}
		stale, ok := held[id]
		if !ok {
			return nil, nil
		}
		staleAlone := ReadBackBlock(stale).Read
		if staleAlone != nil && !errors.Is(staleAlone, ErrSchema) {
			return nil, staleAlone
		}
		class := storedRefusalClass(alone)
		if staleAlone == nil || storedRefusalClass(staleAlone) != class {
			return nil, nil
		}
		explained = explained || class == whole
		excused = append(excused, StoredMisread{Block: id, Kind: class})
	}
	if !explained {
		return nil, nil
	}
	return excused, nil
}

type storedMisreads struct {
	same          map[sameMisread]bool
	spreads       map[string]bool
	before, after map[string]*Node
}

func storedMisreadsOf(before *Node, previous string) (*storedMisreads, error) {
	known := &storedMisreads{}
	if before == nil {
		return known, nil
	}
	reading, refused, err := storedMisread(before, previous)
	if err != nil || refused != nil {
		return known, err
	}
	known.same = make(map[sameMisread]bool, len(reading.found))
	for _, stale := range reading.found {
		known.same[sameMisread{stale.id, stale.differs}] = true
	}
	known.spreads = spreadIDs(before, reading.read.Tree)
	return known, nil
}

func (m *storedMisreads) keptSpread(found misread, before, after *Node) bool {
	if !found.spreadAlone || !m.spreads[found.id] {
		return false
	}
	if m.before == nil {
		m.before, m.after = derivedByID(before), derivedByID(after)
	}
	previous, held := m.before[found.id]
	return held && previous.Equal(m.after[found.id])
}
