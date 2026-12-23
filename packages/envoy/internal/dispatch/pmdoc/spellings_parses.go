package pmdoc

import "errors"

// Every parse a write makes mints an id for each block its markdown names none for, and so does
// each stamp of block ids (EnsureBlockIDs): made again, the same markdown gives a tree that differs
// in those ids, which a spelling and a search are keyed on, block ids included. So a write's
// Spellings keeps each parse and each stamp the write makes through it: a repeat with equal
// arguments, a live document compared with its block ids, answers a copy of the tree the first one
// made, the same ids in it, and leaves a WriteBudget where the first one left it. A parse searches
// nothing, so a lookup-only view (LookupOnly) still makes one it lacks, and keeps it.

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
// the parse made now and kept, whose own tree it answers.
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
			return kept, cloneNode(kept.doc)
		}
	}
	doc, err := parse()
	kept := &key
	kept.live, kept.doc, kept.err = cloneNode(key.live), cloneNode(doc), err
	if budget != nil {
		kept.after = budget.state()
	}
	m.parses = append(m.parses, kept)
	return kept, doc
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
// through s within form's place (ParseWritten).
func (s *Spellings) ParseForWrite(form Form, markdown string, live *Node) (*Node, error) {
	doc, _, err := s.ParseWritten(form, markdown, live)
	return doc, err
}

// ParseWritten is ParseWritten of markdown over live, kept in s with its read-back, whose search is
// made through s within form's place: a block a stop at that search's work bound or deadline left
// in its nearest spelling is not judged (searcher.cut). A lookup-only view's *NeedsSpelling is the
// error, and the parse is kept without a read-back, so the call after Fill reads back the same tree.
func (s *Spellings) ParseWritten(form Form, markdown string, live *Node) (*Node, WrittenReadBack, error) {
	kept, doc := s.parsed(writeParse{kind: parseWritten, markdown: markdown, live: live}, nil, func() (*Node, error) {
		return parseForWrite(markdown, live, NewWriteBudget())
	})
	if kept.err != nil {
		return nil, WrittenReadBack{}, kept.err
	}
	return s.writtenReadBack(form, kept, doc)
}

// ParseWrittenAsReplacement is ParseWrittenAsReplacement of markdown, kept in s with its read-back,
// as ParseWritten keeps its own.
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
