package pmdoc

import "errors"

// Every parse a write makes mints an id for each block its markdown names none for, and so does
// each stamp of block ids (EnsureBlockIDs): made again, the same markdown gives a tree that differs
// in those ids, which a spelling and a search are keyed on, block ids included. So a write's
// Spellings keeps each parse and each stamp the write makes through it: a repeat with equal
// arguments, a live document compared with its block ids, answers a copy of the tree the first one
// made, or that tree itself where no caller writes in it (parseKind.shared), the same ids in it,
// and leaves a WriteBudget where the first one left it. A parse searches nothing, so a lookup-only
// view (LookupOnly) still makes one it lacks, and keeps it.

// parseKind is which parse a writeParse is.
type parseKind uint8

const (
	parsePlain parseKind = iota
	parseRendering
	parseWritten
	parseReplacement
	parseFragment
	parseFragmentHolding
	parseFragmentInto
	parseFragmentRefusingBlockHTML
)

// writeParse is one parse a write's Spellings keeps: its kind and arguments (the markdown, whether
// it opens the document, its parent's type, a copy of its live document, and the state of its
// WriteBudget before it), and its answer (a copy of the tree, or its refusal, whether it took a link
// reference definition out (ParseFragmentRefusingBlockHTML), and its budget's state after it), with,
// for a parse that reads its rendering back (ParseWritten), that read-back once made.
type writeParse struct {
	kind          parseKind
	markdown      string
	opens         bool
	parent        string
	live          *Node
	budgeted      bool
	before, after writeBudgetState
	doc           *Node
	definitions   bool
	err           error
	read          *writtenAnswer
}

// writtenAnswer is a kept parse's read-back (withWrittenReadBack): a copy of its tree, or its
// refusal.
type writtenAnswer struct {
	read WrittenReadBack
	err  error
}

func (p *writeParse) sameArguments(o *writeParse) bool {
	return p.kind == o.kind && p.markdown == o.markdown && p.opens == o.opens && p.parent == o.parent &&
		p.budgeted == o.budgeted && p.before == o.before && p.live.EqualWithBlockIDs(o.live)
}

// parsed is the parse key names, which parse makes on budget, from s's memo: the kept parse with the
// same arguments, whose tree it answers a copy of and whose budget state it puts back on budget, or
// the parse made now and kept, whose own tree it answers. A parse whose tree no caller writes in
// (parseKind.shared) answers the tree it keeps, and keeps the tree it made.
func (s *Spellings) parsed(key writeParse, budget *WriteBudget, parse func() (*Node, error)) (*writeParse, *Node) {
	m := s.shared()
	if budget != nil {
		key.budgeted, key.before = true, budget.state()
	}
	for _, kept := range m.parses {
		if kept.sameArguments(&key) {
			if budget != nil {
				budget.setState(kept.after)
			}
			if kept.kind.shared() {
				return kept, kept.doc
			}
			return kept, cloneNode(kept.doc)
		}
	}
	doc, err := parse()
	kept := &key
	kept.live, kept.doc, kept.err = cloneNode(key.live), doc, err
	if !kept.kind.shared() {
		kept.doc = cloneNode(doc)
	}
	if budget != nil {
		kept.after = budget.state()
	}
	m.parses = append(m.parses, kept)
	return kept, doc
}

// shared reports whether no caller writes in the tree of a parse of kind k, so a write's Spellings
// answers every call the one tree it keeps: a write's parse of the whole text it uploads
// (ParseWritten, ParseWrittenAsReplacement), which the documents service reads and copies before
// it writes in it (docs' asUploaded).
func (k parseKind) shared() bool {
	return k == parseWritten || k == parseReplacement
}

// Parse is Parse of markdown, kept in s.
func (s *Spellings) Parse(markdown string) (*Node, error) {
	kept, doc := s.parsed(writeParse{kind: parsePlain, markdown: markdown}, nil, func() (*Node, error) { return Parse(markdown) })
	return doc, kept.err
}

// ParseRendering is ParseRendering of markdown, kept in s.
func (s *Spellings) ParseRendering(markdown string) (*Node, error) {
	kept, doc := s.parsed(writeParse{kind: parseRendering, markdown: markdown}, nil, func() (*Node, error) { return ParseRendering(markdown) })
	return doc, kept.err
}

// ParseFragment is ParseFragment of markdown, kept in s.
func (s *Spellings) ParseFragment(markdown string, opensDocument bool, budget *WriteBudget) (*Node, error) {
	kept, doc := s.parsed(writeParse{kind: parseFragment, markdown: markdown, opens: opensDocument}, budget, func() (*Node, error) {
		return ParseFragment(markdown, opensDocument, budget)
	})
	return doc, kept.err
}

// ParseFragmentHolding is ParseFragmentHolding of markdown into live, kept in s.
func (s *Spellings) ParseFragmentHolding(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, error) {
	kept, doc := s.parsed(writeParse{kind: parseFragmentHolding, markdown: markdown, opens: opensDocument, live: live}, budget, func() (*Node, error) {
		return ParseFragmentHolding(markdown, opensDocument, budget, live)
	})
	return doc, kept.err
}

// ParseFragmentRefusingBlockHTML is ParseFragmentRefusingBlockHTML of markdown into live, kept in s
// with whether it took a link reference definition out.
func (s *Spellings) ParseFragmentRefusingBlockHTML(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, bool, error) {
	var made, definitions bool
	kept, doc := s.parsed(writeParse{kind: parseFragmentRefusingBlockHTML, markdown: markdown, opens: opensDocument, live: live}, budget, func() (doc *Node, err error) {
		made = true
		doc, definitions, err = ParseFragmentRefusingBlockHTML(markdown, opensDocument, budget, live)
		return doc, err
	})
	if made {
		kept.definitions = definitions
	}
	return doc, kept.definitions, kept.err
}

// ParseFragmentInto is ParseFragmentInto of markdown into a block of type parent of live, kept in s.
func (s *Spellings) ParseFragmentInto(markdown, parent string, budget *WriteBudget, live *Node) (*Node, error) {
	kept, doc := s.parsed(writeParse{kind: parseFragmentInto, markdown: markdown, parent: parent, live: live}, budget, func() (*Node, error) {
		return ParseFragmentInto(markdown, parent, budget, live)
	})
	return doc, kept.err
}

// ParseForWrite is ParseForWrite of markdown over live, kept in s, its read-back's search made
// through s within form's place (ParseWritten). Its tree is the one s keeps, which the caller
// copies before it writes in it.
func (s *Spellings) ParseForWrite(form Form, markdown string, live *Node) (*Node, error) {
	doc, _, err := s.ParseWritten(form, markdown, live)
	return doc, err
}

// ParseWritten is ParseWritten of markdown over live, kept in s with its read-back, whose search is
// made through s within form's place: a block a stop at that search's work bound or deadline left
// in its nearest spelling is not judged (searcher.cut). A lookup-only view's *NeedsSpelling is the
// error, and the parse is kept without a read-back, so the call after Fill reads back the same tree.
// Its parse of markdown is shared with every other read of the same bytes through s (read), and its
// tree is the one s keeps, which the caller copies before it writes in it.
func (s *Spellings) ParseWritten(form Form, markdown string, live *Node) (*Node, WrittenReadBack, error) {
	kept, doc := s.parsed(writeParse{kind: parseWritten, markdown: markdown, live: live}, nil, func() (*Node, error) {
		return parseForWriteIn(s.shared(), markdown, live)
	})
	if kept.err != nil {
		return nil, WrittenReadBack{}, kept.err
	}
	return s.writtenReadBack(form, kept, doc)
}

// ParseWrittenAsReplacement is ParseWrittenAsReplacement of markdown, kept in s with its read-back,
// as ParseWritten keeps its own, and its tree the one s keeps, as ParseWritten's.
func (s *Spellings) ParseWrittenAsReplacement(form Form, markdown string) (*Node, WrittenReadBack, error) {
	kept, doc := s.parsed(writeParse{kind: parseReplacement, markdown: markdown}, nil, func() (*Node, error) {
		return parseAsReplacement(markdown)
	})
	if kept.err != nil {
		return nil, WrittenReadBack{}, kept.err
	}
	return s.writtenReadBack(form, kept, doc)
}

// writtenReadBack is doc, kept's tree, with its read-back (withWrittenReadBack): the one kept
// holds, a copy of its tree, or the one made now through s within form's place and kept unless it is
// a lookup-only view's *NeedsSpelling.
func (s *Spellings) writtenReadBack(form Form, kept *writeParse, doc *Node) (*Node, WrittenReadBack, error) {
	if kept.read != nil {
		if kept.read.err != nil {
			return nil, WrittenReadBack{}, kept.read.err
		}
		return doc, WrittenReadBack{Markdown: kept.read.read.Markdown, Tree: cloneNode(kept.read.read.Tree)}, nil
	}
	_, read, err := withWrittenReadBackIn(doc, s.searcher(form))
	if need := (*NeedsSpelling)(nil); errors.As(err, &need) {
		return nil, WrittenReadBack{}, err
	}
	kept.read = &writtenAnswer{read: WrittenReadBack{Markdown: read.Markdown, Tree: cloneNode(read.Tree)}, err: err}
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	return doc, read, nil
}

// sharedRead is one read of the bytes of a rendering or of a write's markdown a write's Spellings
// keeps for a later reader of the same bytes in the write (writeMemo.read): the reader, the bytes,
// the block schema installed when it read them, the state of the read's WriteBudget before and
// after it, and what parseMarkdown answered, before any block id is minted, carried or checked in
// it, with where each top-level block starts, and what the read counted (parseTally).
type sharedRead struct {
	reader        markdownReader
	source        string
	manifest      *compiledManifest
	before, after writeBudgetState
	doc           *Node
	starts        []int
	err           error
	tally         parseTally
}

// sharedReads is how many reads a write's Spellings keeps, the newest: a later reader of the same
// bytes takes one of the write's last two reads (a search's read-back, then the spelling's whole
// reading of the same rendering and of the upload's markdown), so a write of many operations, each
// reading a rendering of its own, keeps two renderings and not one per operation. A read evicted
// is only parsed again, which counts and answers as the kept read did.
const sharedReads = 2

// read is source read whole with reader on budget (readBlockSource), shared through m: the read m
// keeps of the same bytes by the same reader under the same block schema on a budget in the same
// state, which so admits and refuses them alike and is left in the same state, put back on budget,
// with what that read counted counted again into budget's spelling and the process's counters
// (parseTally.charge); or the read made now and kept in place of the oldest of sharedReads. Its
// tree is the one m keeps, which no reader writes: a reader that mints, carries or stamps block ids
// in it takes a copy (owned). A nil m keeps nothing.
func (m *writeMemo) read(reader markdownReader, source string, budget *WriteBudget) (*Node, []int, error) {
	if m == nil {
		return readBlockSource(reader, source, budget)
	}
	before, manifest := budget.state(), active.Load()
	for _, kept := range m.reads {
		if kept.reader == reader && kept.manifest == manifest && kept.before == before && kept.source == source {
			budget.setState(kept.after)
			kept.tally.charge(budget.spelling)
			parseReuses.Add(1)
			return kept.doc, kept.starts, kept.err
		}
	}
	kept := &sharedRead{reader: reader, source: source, manifest: manifest, before: before}
	budget.tally = &kept.tally
	kept.doc, kept.starts, kept.err = readBlockSource(reader, source, budget)
	budget.tally = nil
	kept.after = budget.state()
	if len(m.reads) == sharedReads {
		copy(m.reads, m.reads[1:])
		m.reads[len(m.reads)-1] = kept
	} else {
		m.reads = append(m.reads, kept)
	}
	return kept.doc, kept.starts, kept.err
}

// owned is doc, a tree read answered, as a tree its reader may write in: a copy where m keeps it.
func (m *writeMemo) owned(doc *Node) *Node {
	if m == nil {
		return doc
	}
	return cloneNode(doc)
}

// parseRendering is ParseRendering of markdown, read through m (read).
func (m *writeMemo) parseRendering(markdown string) (*Node, error) {
	if m == nil {
		return ParseRendering(markdown)
	}
	doc, _, err := m.read(renderingReader, markdown, readBackBudget())
	if err != nil {
		return nil, err
	}
	doc = cloneNode(doc)
	ensureBlockIDs(doc, mintBlockID)
	return doc, nil
}

// stampedIDs is one stamp of block ids a write's Spellings keeps: a copy of the tree before it, ids
// included, and every id the stamp minted, in the order it asked for them.
type stampedIDs struct {
	tree   *Node
	minted []string
}

// EnsureBlockIDs is EnsureBlockIDs of tree, kept in s (EnsureBlockIDsCount).
func (s *Spellings) EnsureBlockIDs(tree *Node) bool {
	return s.EnsureBlockIDsCount(tree) > 0
}

// EnsureBlockIDsCount is EnsureBlockIDsCount of tree, kept in s: a tree equal to one s stamped
// before, ids included, is stamped with the same ids again.
func (s *Spellings) EnsureBlockIDsCount(tree *Node) int {
	m := s.shared()
	for _, stamp := range m.stamps {
		if stamp.tree.EqualWithBlockIDs(tree) {
			next := 0
			return ensureBlockIDs(tree, func() string {
				id := stamp.minted[next]
				next++
				return id
			})
		}
	}
	before := cloneNode(tree)
	var minted []string
	stamped := ensureBlockIDs(tree, func() string {
		id := mintBlockID()
		minted = append(minted, id)
		return id
	})
	if len(minted) > 0 {
		m.stamps = append(m.stamps, stampedIDs{tree: before, minted: minted})
	}
	return stamped
}
