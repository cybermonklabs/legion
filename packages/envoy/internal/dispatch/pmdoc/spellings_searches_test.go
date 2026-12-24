package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/sjawhar/envoy/internal/alonetest"
)

func farPlace() *testPlace { return &testPlace{deadline: time.Now().Add(time.Hour)} }

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// writeCalls is each function a write path calls under its owner's lock that searches or mints ids,
// as the package's functions answer it or as a write's Spellings does.
type writeCalls struct {
	render                         func(ValidDocument) (string, []BlockOffset, *Layout, error)
	nearestLosses                  func(*Node) ([]Loss, error)
	lossyAsBaseBytes               func(*Node) (string, error)
	readBackBlock                  func(*Node) BlockReadBack
	refuseMisreadWrite             func(before, after *Node) error
	newMisread                     func(before, after *Node) (string, error)
	agreeWithReadBack              func(before, doc *Node, first, last int, halves bool) (*Node, error)
	parseWritten                   func(markdown string, live *Node) (*Node, WrittenReadBack, error)
	parseForWrite                  func(markdown string, live *Node) (*Node, error)
	parseAsReplacement             func(markdown string) (*Node, WrittenReadBack, error)
	parse                          func(markdown string) (*Node, error)
	parseRendering                 func(markdown string) (*Node, error)
	parseFragment                  func(markdown string, opensDocument bool, budget *WriteBudget) (*Node, error)
	parseFragmentHolding           func(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, error)
	parseFragmentInto              func(markdown, parent string, budget *WriteBudget, live *Node) (*Node, error)
	parseFragmentRefusingBlockHTML func(markdown string, opensDocument bool, budget *WriteBudget, live *Node) (*Node, bool, error)
}

func functionCalls() writeCalls {
	return writeCalls{
		render:             func(d ValidDocument) (string, []BlockOffset, *Layout, error) { return d.RenderWithLayout() },
		nearestLosses:      func(doc *Node) ([]Loss, error) { return NearestLosses(doc), nil },
		lossyAsBaseBytes:   LossyAsBaseBytes,
		readBackBlock:      ReadBackBlock,
		refuseMisreadWrite: RefuseMisreadWrite,
		newMisread:         NewMisread,
		agreeWithReadBack: func(before, doc *Node, first, last int, halves bool) (*Node, error) {
			return AgreeWithReadBack(before, doc, first, last, halves), nil
		},
		parseWritten:                   ParseWritten,
		parseForWrite:                  ParseForWrite,
		parseAsReplacement:             ParseWrittenAsReplacement,
		parse:                          Parse,
		parseRendering:                 ParseRendering,
		parseFragment:                  ParseFragment,
		parseFragmentHolding:           ParseFragmentHolding,
		parseFragmentInto:              ParseFragmentInto,
		parseFragmentRefusingBlockHTML: ParseFragmentRefusingBlockHTML,
	}
}

func spellingsCalls(s *Spellings, form Form) writeCalls {
	return writeCalls{
		render:             func(d ValidDocument) (string, []BlockOffset, *Layout, error) { return s.Render(form, d) },
		nearestLosses:      func(doc *Node) ([]Loss, error) { return s.NearestLosses(form, doc) },
		lossyAsBaseBytes:   func(tree *Node) (string, error) { return s.LossyAsBaseBytes(form, tree) },
		readBackBlock:      func(block *Node) BlockReadBack { return s.ReadBackBlock(form, block) },
		refuseMisreadWrite: func(before, after *Node) error { return s.RefuseMisreadWrite(form, before, after) },
		newMisread:         func(before, after *Node) (string, error) { return s.NewMisread(form, before, after) },
		agreeWithReadBack: func(before, doc *Node, first, last int, halves bool) (*Node, error) {
			return s.AgreeWithReadBack(form, before, doc, first, last, halves)
		},
		parseWritten: func(markdown string, live *Node) (*Node, WrittenReadBack, error) {
			return s.ParseWritten(form, markdown, live)
		},
		parseForWrite: func(markdown string, live *Node) (*Node, error) { return s.ParseForWrite(form, markdown, live) },
		parseAsReplacement: func(markdown string) (*Node, WrittenReadBack, error) {
			return s.ParseWrittenAsReplacement(form, markdown)
		},
		parse:                          s.Parse,
		parseRendering:                 s.ParseRendering,
		parseFragment:                  s.ParseFragment,
		parseFragmentHolding:           s.ParseFragmentHolding,
		parseFragmentInto:              s.ParseFragmentInto,
		parseFragmentRefusingBlockHTML: s.ParseFragmentRefusingBlockHTML,
	}
}

// writeAnswer is one call's answer: its bytes, verdicts and errors (values), and the trees a parse
// made (trees), whose minted ids a fresh parse makes again otherwise.
type writeAnswer struct {
	call   string
	values []any
	trees  []*Node
}

// answers is every call of c of tree, written over before where a call takes two documents, and of
// tree's rendering where it parses.
func (c writeCalls) answers(t *testing.T, before, tree *Node) []writeAnswer {
	t.Helper()
	markdown, offsets, layout, err := c.render(mustValid(t, tree))
	answers := []writeAnswer{{call: "Render", values: []any{markdown, offsets, layout, errText(err)}}}
	losses, err := c.nearestLosses(tree)
	answers = append(answers, writeAnswer{call: "NearestLosses", values: []any{losses, errText(err)}})
	lossy, err := c.lossyAsBaseBytes(tree)
	answers = append(answers, writeAnswer{call: "LossyAsBaseBytes", values: []any{lossy, errText(err)}})
	for index, block := range tree.Children {
		read := c.readBackBlock(block)
		answers = append(answers, writeAnswer{call: fmt.Sprintf("ReadBackBlock(%d)", index), values: []any{errText(read.Read), errText(read.Shape)}, trees: []*Node{read.Block}})
	}
	answers = append(answers, writeAnswer{call: "RefuseMisreadWrite", values: []any{errText(c.refuseMisreadWrite(before, tree))}})
	reason, err := c.newMisread(before, tree)
	answers = append(answers, writeAnswer{call: "NewMisread", values: []any{reason, errText(err)}})
	agreed, err := c.agreeWithReadBack(before, tree, 0, len(tree.Children)-1, true)
	answers = append(answers, writeAnswer{call: "AgreeWithReadBack", values: []any{errText(err)}, trees: []*Node{agreed}})
	doc, read, err := c.parseWritten(markdown, nil)
	answers = append(answers, writeAnswer{call: "ParseWritten", values: []any{read.Markdown, errText(err)}, trees: []*Node{doc, read.Tree}})
	doc, err = c.parseForWrite(markdown, tree)
	answers = append(answers, writeAnswer{call: "ParseForWrite", values: []any{errText(err)}, trees: []*Node{doc}})
	doc, read, err = c.parseAsReplacement(markdown)
	answers = append(answers, writeAnswer{call: "ParseWrittenAsReplacement", values: []any{read.Markdown, errText(err)}, trees: []*Node{doc, read.Tree}})
	doc, err = c.parse(markdown)
	answers = append(answers, writeAnswer{call: "Parse", values: []any{errText(err)}, trees: []*Node{doc}})
	doc, err = c.parseRendering(markdown)
	answers = append(answers, writeAnswer{call: "ParseRendering", values: []any{errText(err)}, trees: []*Node{doc}})
	budget := NewWriteBudget()
	doc, err = c.parseFragment(markdown, true, budget)
	answers = append(answers, writeAnswer{call: "ParseFragment", values: []any{budget.state(), errText(err)}, trees: []*Node{doc}})
	budget = NewWriteBudget()
	doc, err = c.parseFragmentHolding(markdown, false, budget, tree)
	answers = append(answers, writeAnswer{call: "ParseFragmentHolding", values: []any{budget.state(), errText(err)}, trees: []*Node{doc}})
	budget = NewWriteBudget()
	doc, err = c.parseFragmentInto(markdown, "blockquote", budget, tree)
	answers = append(answers, writeAnswer{call: "ParseFragmentInto", values: []any{budget.state(), errText(err)}, trees: []*Node{doc}})
	budget = NewWriteBudget()
	doc, definitions, err := c.parseFragmentRefusingBlockHTML(markdown, false, budget, tree)
	answers = append(answers, writeAnswer{call: "ParseFragmentRefusingBlockHTML", values: []any{budget.state(), definitions, errText(err)}, trees: []*Node{doc}})
	return answers
}

// requireSameAnswers fails unless got and want answer alike, their trees compared as equal holds
// them (Node.Equal or Node.EqualWithBlockIDs).
func requireSameAnswers(t *testing.T, name string, got, want []writeAnswer, equal func(a, b *Node) bool) {
	t.Helper()
	for index := range want {
		if !reflect.DeepEqual(got[index].values, want[index].values) {
			t.Fatalf("%s: %s answers %#v, want %#v", name, want[index].call, got[index].values, want[index].values)
		}
		for tree := range want[index].trees {
			if !equal(got[index].trees[tree], want[index].trees[tree]) {
				t.Fatalf("%s: %s's tree %d differs", name, want[index].call, tree)
			}
		}
	}
}

// spellingsRows is the trees a write's Spellings is held to the package's functions on: each
// generated tree holding a candidate, and the crafted paragraph as a write of its stored bytes reads
// it (every title and code span seeded) and as a room holds it (no node seeded), whose render
// searches within its bound.
func spellingsRows(t *testing.T) []seededTree {
	t.Helper()
	var rows []seededTree
	for _, row := range seededTrees(t) {
		if HoldsCandidate(row.tree) {
			EnsureBlockIDs(row.tree)
			rows = append(rows, row)
		}
	}
	stored, _, _ := spelledWith(t, craftedDocument(), 0)
	written, err := ParseForWrite(stored.Markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	return append(rows, seededTree{name: "the crafted paragraph as written", tree: written}, seededTree{name: "the crafted paragraph in a room", tree: roomTreeOf(t, stored.Markdown)})
}

// Each call a write path makes under its owner's lock answers through a write's Spellings as the
// package's function answers it, bytes and verdicts alike, where no stop cuts its search; made again
// it searches nothing, telling its place of no search, and answers the same, each parse's tree with
// the same ids.
func TestEachSpellingsCallAnswersAsItsFunction(t *testing.T) {
	t.Parallel()
	var before *Node
	for _, row := range spellingsRows(t) {
		name := row.group + "/" + row.name
		want := functionCalls().answers(t, before, row.tree)
		place := farPlace()
		var s Spellings
		calls := spellingsCalls(&s, Form{}.In(place))
		got := calls.answers(t, before, row.tree)
		requireSameAnswers(t, name, got, want, (*Node).Equal)
		for _, searched := range s.memo.searched {
			if searched.cut != nil {
				t.Fatalf("%s: a stop cut the search of a tree within its bound", name)
			}
		}
		searches := place.searches
		requireSameAnswers(t, name+" again", calls.answers(t, before, row.tree), got, (*Node).EqualWithBlockIDs)
		if place.searches != searches {
			t.Fatalf("%s: made again, the calls told their place of %d more searches, want none", name, place.searches-searches)
		}
		before = row.tree
	}
}

// lookupCall is one call through a write's Spellings, its answer as text, and a lookup-only view's
// *NeedsSpelling as its error.
type lookupCall struct {
	name   string
	parses bool
	call   func(s *Spellings, form Form) (string, error)
}

// needsSpelling is err where it is a lookup-only view's *NeedsSpelling, and nil otherwise: the
// answer of a call that searched is its text.
func needsSpelling(err error) (*NeedsSpelling, error) {
	need := (*NeedsSpelling)(nil)
	if errors.As(err, &need) {
		return need, err
	}
	return nil, nil
}

func lookupCalls(t *testing.T, before, tree *Node, markdown string) []lookupCall {
	valid := mustValid(t, tree)
	return []lookupCall{
		{name: "Render", call: func(s *Spellings, form Form) (string, error) {
			markdown, offsets, _, err := s.Render(form, valid)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return fmt.Sprint(markdown, offsets, errText(err)), nil
		}},
		{name: "NearestLosses", call: func(s *Spellings, form Form) (string, error) {
			losses, err := s.NearestLosses(form, tree)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return fmt.Sprint(losses, errText(err)), nil
		}},
		{name: "LossyAsBaseBytes", call: func(s *Spellings, form Form) (string, error) {
			lossy, err := s.LossyAsBaseBytes(form, tree)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return lossy + errText(err), nil
		}},
		{name: "ReadBackBlock", call: func(s *Spellings, form Form) (string, error) {
			read := s.ReadBackBlock(form, tree.Children[0])
			if need, err := needsSpelling(read.Read); need != nil {
				return "", err
			}
			return errText(read.Read) + "|" + errText(read.Shape), nil
		}},
		{name: "RefuseMisreadWrite", call: func(s *Spellings, form Form) (string, error) {
			err := s.RefuseMisreadWrite(form, before, tree)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return errText(err), nil
		}},
		{name: "NewMisread", call: func(s *Spellings, form Form) (string, error) {
			reason, err := s.NewMisread(form, before, tree)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return reason + errText(err), nil
		}},
		{name: "ParseWritten", parses: true, call: func(s *Spellings, form Form) (string, error) {
			_, read, err := s.ParseWritten(form, markdown, nil)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return read.Markdown + errText(err), nil
		}},
		{name: "ParseForWrite", parses: true, call: func(s *Spellings, form Form) (string, error) {
			_, err := s.ParseForWrite(form, markdown, tree)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return errText(err), nil
		}},
		{name: "ParseWrittenAsReplacement", parses: true, call: func(s *Spellings, form Form) (string, error) {
			_, read, err := s.ParseWrittenAsReplacement(form, markdown)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return read.Markdown + errText(err), nil
		}},
		{name: "Spell", call: func(s *Spellings, form Form) (string, error) {
			spelling, err := s.Spell(form, tree)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			return spelling.Markdown + errText(err), nil
		}},
		{name: "AgreeWithReadBack", call: func(s *Spellings, form Form) (string, error) {
			agreed, err := s.AgreeWithReadBack(form, before, tree, 0, len(tree.Children)-1, true)
			if need, err := needsSpelling(err); need != nil {
				return "", err
			}
			markdown, _, err := RenderUnsearched(agreed)
			return markdown + errText(err), nil
		}},
	}
}

// A lookup-only view searches nothing: each call whose search its memo lacks answers *NeedsSpelling,
// telling its place of no search and rendering nothing, and parsing nothing but the write's own
// markdown; Fill makes the search within the place it is given, and the call after it answers from
// the memo as the call through a full Spellings answers, telling its place of no search.
//
//nolint:paralleltest // it reads the process's work counters (spellWorkSnapshot).
func TestALookupOnlyViewSearchesNothingAndFillMakesTheNextCallAHit(t *testing.T) {
	tree := manyCandidateTrees()[0].tree
	EnsureBlockIDs(tree)
	before := roundTripDoc(seededParagraph(seededText("before")))
	EnsureBlockIDs(before)
	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range lookupCalls(t, before, tree, markdown) {
		var full Spellings
		want, err := row.call(&full, Form{}.In(farPlace()))
		if err != nil {
			t.Fatalf("%s through a full Spellings: %v", row.name, err)
		}
		var s Spellings
		view := s.LookupOnly()
		place := farPlace()
		form := Form{}.In(place)
		work := spellWorkSnapshot()
		_, err = row.call(view, form)
		spent := spellWorkSnapshot().minus(work)
		need, _ := needsSpelling(err)
		switch {
		case need == nil:
			t.Fatalf("%s through a lookup-only view answered %v, want *NeedsSpelling", row.name, err)
		case place.searches != 0 || spent.rendered != 0 || !row.parses && spent.parsed != 0:
			t.Fatalf("%s's miss told its place of %d searches, rendered %d bytes and parsed %d, want none", row.name, place.searches, spent.rendered, spent.parsed)
		}
		filled := 0
		for need != nil {
			if filled++; filled > 3 {
				t.Fatalf("%s still answers %v after 3 fills", row.name, need)
			}
			fill := farPlace()
			kept := len(s.memo.searched) + len(s.memo.spelled)
			if err := s.Fill(need, Form{}.In(fill)); err != nil {
				t.Fatal(err)
			}
			// The write parse seeds each node at the rung its markdown wrote it at, so its read-back
			// reads each block once; the tree as given misreads at its first reading.
			if len(s.memo.searched)+len(s.memo.spelled) != kept+1 || !row.parses && fill.searches == 0 {
				t.Fatalf("%s: Fill kept %d searches and told its place of %d, want one kept, searching where the tree misreads", row.name, len(s.memo.searched)+len(s.memo.spelled)-kept, fill.searches)
			}
			var got string
			got, err = row.call(view, form)
			if need, _ = needsSpelling(err); need == nil && got != want {
				t.Fatalf("%s after Fill answers %q, want %q", row.name, got, want)
			}
		}
		searched := len(s.memo.searched)
		if got, err := row.call(view, form); err != nil || got != want || place.searches != 0 || len(s.memo.searched) != searched {
			t.Fatalf("%s's hit answers %q (%v) and told its place of %d searches, want %q and none", row.name, got, err, place.searches, want)
		}
	}
}

// A stored text's judgement through a write's Spellings answers as RefuseMisreadStored answers and
// reads back the parts the parser refuses within the write's place: a write beside an old paragraph
// that opens with a div tag whose name a tab follows, which only the browser editor's parser reads
// as opening a block of HTML, is excused by both, the read-back telling the place of its search,
// and a lookup-only view answers *NeedsSpelling, searching nothing, until Fill has made each search
// it lacks.
func TestAStoredTextsJudgementSearchesWithinItsPlace(t *testing.T) {
	t.Parallel()
	before := roundTripDoc(seededParagraph(seededHTML("<div\tclass=\"note\">"), seededText("x")), seededParagraph(seededText("kept")))
	EnsureBlockIDs(before)
	after := cloneNode(before)
	after.Children = append(after.Children, seededParagraph(seededText("new")))
	EnsureBlockIDs(after)
	previous, err := LossyAsBaseBytes(before)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := LossyAsBaseBytes(after)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRendering(markdown); err == nil {
		t.Fatalf("the stored text %q has no part the parser refuses", markdown)
	}
	want, err := RefuseMisreadStored(before, previous, after, markdown)
	if err != nil || want.Refusal != nil || len(want.Excused) == 0 {
		t.Fatalf("RefuseMisreadStored answers %+v, %v: want the old paragraph excused", want, err)
	}
	place := farPlace()
	var full Spellings
	if got, err := full.RefuseMisreadStored(Form{}.In(place), before, previous, after, markdown); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("through a write's Spellings: %+v, %v, want %+v", got, err, want)
	}
	if place.searches == 0 {
		t.Fatal("the judgement told its place of no search, want the read-back of the old paragraph")
	}
	var s Spellings
	view := s.LookupOnly()
	lookup := farPlace()
	for fills := 0; ; fills++ {
		got, err := view.RefuseMisreadStored(Form{}.In(lookup), before, previous, after, markdown)
		need, _ := needsSpelling(err)
		if need == nil {
			if err != nil || !reflect.DeepEqual(got, want) || fills == 0 {
				t.Fatalf("after %d fills the lookup-only view answers %+v, %v, want *NeedsSpelling first and then %+v", fills, got, err, want)
			}
			break
		}
		if fills == 10 {
			t.Fatalf("the lookup-only view still answers %v after 10 fills", need)
		}
		if err := s.Fill(need, Form{}.In(farPlace())); err != nil {
			t.Fatal(err)
		}
	}
	if lookup.searches != 0 {
		t.Fatalf("the lookup-only view told its place of %d searches, want none", lookup.searches)
	}
}

// A write's search stops at its work bound: the crafted paragraph's nearest losses through a write's
// Spellings stop at the first check past the bound of the document's first choice, after telling
// the place of each search, and name the nodes the stop left in their nearest spelling with cause
// work-bound, which the function, running no bound, names none of; a write's read-back judges
// nothing in the block the stop cut, which the function refuses.
func TestAWritesSearchStopsAtItsWorkBound(t *testing.T) {
	t.Parallel()
	doc := craftedDocument()
	first := firstChoiceSize(t, doc)
	place := farPlace()
	var s Spellings
	losses, err := s.NearestLosses(Form{}.In(place), doc)
	if err != nil {
		t.Fatal(err)
	}
	budget := s.memo.searched[0].speller.budget
	if !budget.stopped || budget.bound != WorkBound(first) || budget.under > budget.bound || budget.atStop <= budget.bound || budget.atStop-budget.under > workBoundSlack(first) {
		t.Fatalf("Stopped=%v Bound=%d last checked within it at %d, stopped at %d, want stopped at the first check past %d by a step within %d",
			budget.stopped, budget.bound, budget.under, budget.atStop, WorkBound(first), workBoundSlack(first))
	}
	if place.searches == 0 || place.searches != budget.searches {
		t.Fatalf("the place was told of %d searches, want the search's %d", place.searches, budget.searches)
	}
	cut := 0
	for _, loss := range losses {
		if loss.Cause == CauseWorkBound {
			cut++
		}
	}
	for _, loss := range NearestLosses(doc) {
		if loss.Cause == CauseWorkBound {
			t.Fatalf("the function names %v, a loss of a bound it does not run", loss)
		}
	}
	if cut == 0 {
		t.Fatalf("the stopped search names %v, want losses with cause work-bound", losses)
	}
	before := roundTripDoc(doc.Children[1])
	if err := RefuseMisreadWrite(before, doc); err == nil {
		t.Fatal("RefuseMisreadWrite of the crafted paragraph refuses nothing, want the refusal the stop sets aside")
	}
	if err := s.RefuseMisreadWrite(Form{}.In(farPlace()), before, doc); err != nil {
		t.Fatalf("a write's read-back of the crafted paragraph its stop cut refuses it: %v", err)
	}
}

// In a search a stop cut short, a block holding a node at its nearest spelling is the stop's though
// the stop did not cut it: a paragraph whose code span no markdown spells, searched to its end
// ahead of the crafted paragraph the stop cuts, is set aside by a write's read-back as the cut
// paragraph is, and its loss is named work-bound.
func TestAStoppedSearchTakesEveryBlockHoldingANearestSpelling(t *testing.T) {
	t.Parallel()
	lossy := func() *Node { return seededParagraph(seededText("x "), seededCodeSpan("a\n~~~")) }
	alone := roundTripDoc(lossy())
	EnsureBlockIDs(alone)
	if spelling, _, _ := spelledWith(t, alone, 0); spelling.Stopped || len(spelling.Losses) == 0 {
		t.Fatalf("the code span's paragraph alone: Stopped=%v losses %v, want a loss and no stop", spelling.Stopped, spelling.Losses)
	}
	doc := roundTripDoc(lossy(), craftedParagraph(), seededParagraph(seededText("after")))
	EnsureBlockIDs(doc)
	before := roundTripDoc(doc.Children[2])
	var s Spellings
	form := Form{}.In(farPlace())
	if err := s.RefuseMisreadWrite(form, before, doc); err != nil {
		t.Fatalf("a write's read-back of a search the stop cut short refuses it: %v", err)
	}
	searched := s.memo.searched[0]
	if first := searched.speller.blocks[0]; !searched.speller.budget.stopped || first.cut || !searched.cut[doc.Children[0].ID()] {
		t.Fatalf("Stopped=%v, the code span's paragraph cut %v and the stop's %v: want a stopped search that did not cut it and takes it",
			searched.speller.budget.stopped, first.cut, searched.cut[doc.Children[0].ID()])
	}
	losses, err := s.NearestLosses(form, doc)
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, loss := range losses {
		if loss.BlockID == doc.Children[0].ID() {
			if named++; loss.Cause != CauseWorkBound {
				t.Fatalf("the code span's paragraph names %+v, want cause work-bound", loss)
			}
		}
	}
	if named == 0 {
		t.Fatalf("the code span's paragraph names no loss among %v", losses)
	}
}

// A write's search stops at its place's deadline as at its work bound, and the write parse it reads
// back takes the block the stop cut: the crafted paragraph's stored bytes, each title's line feed
// written as a hexadecimal reference, which no title's seed reaches, read back within a place whose
// deadline has passed stop at the first check, and within one whose deadline is far do not.
func TestAWritesSearchStopsAtItsPlacesDeadline(t *testing.T) {
	t.Parallel()
	stored, _, _ := spelledWith(t, craftedDocument(), 0)
	markdown := strings.NewReplacer("&#10;", "&#xA;", "&#13;", "&#xD;").Replace(stored.Markdown)
	for _, row := range []struct {
		name     string
		deadline time.Duration
		stopped  bool
	}{{"far", time.Hour, false}, {"passed", -time.Second, true}} {
		place := &testPlace{deadline: time.Now().Add(row.deadline)}
		var s Spellings
		if _, _, err := s.ParseWritten(Form{}.In(place), markdown, nil); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		budget := s.memo.searched[0].speller.budget
		if budget.stopped != row.stopped || row.stopped && place.searches > budget.searches {
			t.Fatalf("%s: Stopped=%v after %d searches, want %v", row.name, budget.stopped, place.searches, row.stopped)
		}
		if !row.stopped && place.searches == 0 {
			t.Fatalf("%s: the read-back told its place of no search, want the searches its unseeded titles make", row.name)
		}
	}
}

// settleCount is what a budget counted settling a tree, which a settle that stands for it counts
// the same (spellBudget.countedAs, spellBudget.leaveSettle).
type settleCount struct {
	bound, work, excluded, atStop, under, prefix               uint64
	stopped, stopsAtDeadline, inexact, firstPassDone, measured bool
	readings, searches, blocks, seen                           int
}

func settleCountOf(u *spellBudget) settleCount {
	return settleCount{
		bound: u.bound, work: u.work, excluded: u.excluded, atStop: u.atStop, under: u.under, prefix: u.prefix,
		stopped: u.stopped, stopsAtDeadline: u.stopsAtDeadline, inexact: u.inexact, firstPassDone: u.firstPassDone, measured: u.measured,
		readings: u.readings, searches: u.searches, blocks: u.blocks, seen: len(u.seen),
	}
}

// requireSameCount fails unless got, a spelling of written, is want in its tree, losses, rendering,
// offsets, fit and read-back, and in its work, bound, stop and hold. The trees are compared with the
// ids written holds, since a block the spelling takes from its whole reading holds the ids that
// reading's parse minted, which each parse mints afresh.
func requireSameCount(t *testing.T, name string, written *Node, got, want DocumentSpelling) {
	t.Helper()
	differ := spellingDifferences(got, want)
	if len(differ) > 0 && differ[0] == "tree" && mintedIDsCleared(got.Tree, written).EqualWithBlockIDs(mintedIDsCleared(want.Tree, written)) {
		differ = differ[1:]
	}
	if len(differ) > 0 {
		t.Fatalf("%s: the spelling differs in %v", name, differ)
	}
	if got.Work != want.Work || got.Bound != want.Bound || got.Stopped != want.Stopped || !reflect.DeepEqual(got.Held, want.Held) {
		t.Fatalf("%s: Work=%d Bound=%d Stopped=%v Held=%v, want Work=%d Bound=%d Stopped=%v Held=%v",
			name, got.Work, got.Bound, got.Stopped, got.Held, want.Work, want.Bound, want.Stopped, want.Held)
	}
}

// mintedIDsCleared is a copy of tree with each block id that written does not hold cleared.
func mintedIDsCleared(tree, written *Node) *Node {
	held := map[string]bool{}
	Walk(written, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = true
		}
		return true
	})
	cleared := cloneNode(tree)
	Walk(cleared, func(node *Node) bool {
		if id := node.ID(); id != "" && !held[id] {
			node.Attrs.BlockID = Attr[string]{}
		}
		return true
	})
	return cleared
}

// A spelling beside a write's Spellings takes the settle the write's search of the same tree made
// within the same place, rather than settling the tree again, and spells as a spelling that settles
// anew: the same tree, losses, rendering, offsets, fit and read-back, and the same work, bound and
// stop, since its budget takes the whole count of the settle it takes. It settles anew where the
// search was made within another place, and where the search's rendering passes the spelling's
// room, which the fit writes into.
//
//nolint:paralleltest // it reads the process's reuse counter (SettleReuses), which a test beside it would add to.
func TestASpellingBesideAWriteTakesTheSettleOfItsSearch(t *testing.T) {
	took := 0
	for _, row := range spellingsRows(t) {
		name := row.group + "/" + row.name
		place := farPlace()
		form := Form{}.In(place)
		var write Spellings
		if _, err := write.NearestLosses(form, row.tree); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		stopped := write.memo.searched[0].speller.budget.stopped
		want, err := form.Spell(row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		room := len(want.Markdown) - 1
		for _, try := range []struct {
			name  string
			form  Form
			takes bool
		}{
			{name: "within the search's place", form: form, takes: !stopped},
			{name: "within another place", form: Form{}.In(farPlace())},
			{name: "within a room its rendering passes", form: form.Within(room)},
		} {
			want, err := try.form.Spell(row.tree)
			if err != nil {
				t.Fatalf("%s %s: %v", name, try.name, err)
			}
			var own Spellings
			reuses := SettleReuses()
			got, err := own.SpellBeside(&write, try.form, row.tree)
			if err != nil {
				t.Fatalf("%s %s: %v", name, try.name, err)
			}
			if taken := SettleReuses() - reuses; taken != map[bool]uint64{true: 1}[try.takes] {
				t.Fatalf("%s %s: the spelling took %d settles of the write's search, want it to take one: %v", name, try.name, taken, try.takes)
			}
			requireSameCount(t, name+" "+try.name, row.tree, got, want)
			if try.takes {
				took++
			}
		}
	}
	if took == 0 {
		t.Fatal("no spelling took the settle of a search: the rows hold no search the work bound did not stop")
	}
}

// A spelling beside a write's Spellings leaves there the settle it made, and a search of the same
// tree within the same place takes it, telling its place of no search, rather than settling the
// tree again: it answers as a search that settles anew, a render with its offsets and layout, the
// nearest losses and the bytes as given alike, and the settle it takes counts what that search's
// own settle counts, so nothing the spelling counted after its settle stands in it. A lookup-only
// view takes no settle no search took yet, and answers *NeedsSpelling as before the spelling. A
// spelling beside the same write takes no settle another spelling left, whose blocks still read
// that spelling's tree, and spells alike settling anew. A spelling whose rendering passes its room
// leaves none.
//
//nolint:paralleltest // it reads the process's reuse counters (LeftSettleReuses, SettleReuses), which a test beside it would add to.
func TestASearchTakesTheSettleASpellingBesideItsWriteLeft(t *testing.T) {
	took := 0
	for _, row := range spellingsRows(t) {
		name := row.group + "/" + row.name
		place := farPlace()
		form := Form{}.In(place)
		valid := mustValid(t, row.tree)
		var fresh Spellings
		wantMarkdown, wantOffsets, wantLayout, err := fresh.Render(form, valid)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wantCount := settleCountOf(fresh.memo.searched[0].speller.budget)
		wantLosses, err := fresh.NearestLosses(form, row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wantLossy, err := fresh.LossyAsBaseBytes(form, row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wantSpelling, err := form.Spell(row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		leaves := !wantCount.stopped

		var write, own Spellings
		if _, err := own.SpellBeside(&write, form, row.tree); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_, err = write.LookupOnly().NearestLosses(form, row.tree)
		if need, _ := needsSpelling(err); need == nil {
			t.Fatalf("%s: a lookup-only view answers %v, want *NeedsSpelling", name, err)
		}
		searches, left := place.searches, LeftSettleReuses()
		gotLosses, err := write.NearestLosses(form, row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if taken := LeftSettleReuses() - left; taken != map[bool]uint64{true: 1}[leaves] || leaves && place.searches != searches {
			t.Fatalf("%s: the search took %d settles a spelling left, telling its place of %d searches, want it to take one: %v", name, taken, place.searches-searches, leaves)
		}
		if leaves {
			took++
		}
		gotMarkdown, gotOffsets, gotLayout, err := write.Render(form, valid)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		gotLossy, err := write.LossyAsBaseBytes(form, row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if gotMarkdown != wantMarkdown || !reflect.DeepEqual(gotOffsets, wantOffsets) || !reflect.DeepEqual(gotLayout, wantLayout) ||
			!reflect.DeepEqual(gotLosses, wantLosses) || gotLossy != wantLossy {
			t.Fatalf("%s: the search answers %q losing %v, as given %q, want %q losing %v, as given %q", name, gotMarkdown, gotLosses, gotLossy, wantMarkdown, wantLosses, wantLossy)
		}
		if got := settleCountOf(write.memo.searched[0].speller.budget); got != wantCount {
			t.Fatalf("%s: the settle the search took counted %+v, want the search's own %+v", name, got, wantCount)
		}
		var again Spellings
		reuses := SettleReuses()
		spelling, err := again.SpellBeside(&write, form, row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if taken := SettleReuses() - reuses; taken != 0 {
			t.Fatalf("%s: a second spelling took %d settles, want none of the one another spelling left", name, taken)
		}
		requireSameCount(t, name+" spelled again", row.tree, spelling, wantSpelling)

		var bounded, roomy Spellings
		if _, err := roomy.SpellBeside(&bounded, form.Within(len(wantMarkdown)-1), row.tree); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if bounded.memo != nil && len(bounded.memo.searched) > 0 {
			t.Fatalf("%s: a spelling whose rendering passes its room left %d settles", name, len(bounded.memo.searched))
		}
	}
	if took == 0 {
		t.Fatal("no search took a settle a spelling left: the rows hold no tree the work bound did not stop")
	}
}

// The reads of one write share one parse of the same bytes by the same reader: a spelling beside a
// write that parsed and read back its upload's markdown takes, for its whole reading, the read-back's
// parse of the same rendering and, where the rendering is the markdown, the upload's parse, rather
// than parsing them again, and spells as a spelling that parses them: the same tree, losses,
// rendering, read-back, work, bound and stop, since each parse it takes counts into its budget what
// that parse counted.
//
//nolint:paralleltest // it reads the process's reuse counter (ParseReuses), which a test beside it would add to.
func TestAWritesReadsShareOneParseOfTheSameBytes(t *testing.T) {
	both := 0
	for _, row := range spellingsRows(t) {
		name := row.group + "/" + row.name
		form := Form{}.In(farPlace())
		stored, err := form.Spell(row.tree)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var write, own Spellings
		doc, _, err := write.ParseWritten(form, stored.Markdown, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want, err := form.Spell(doc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reuses := ParseReuses()
		got, err := own.SpellBeside(&write, form, doc)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		requireSameCount(t, name, doc, got, want)
		shared := uint64(0)
		if want.Rendered {
			shared = 1
			if LineFeeds(want.Markdown) == LineFeeds(stored.Markdown) {
				shared, both = 2, both+1
			}
		}
		if taken := ParseReuses() - reuses; taken != shared {
			t.Fatalf("%s: the spelling took %d parses, want %d", name, taken, shared)
		}
	}
	if both == 0 {
		t.Fatal("no spelling took the upload's parse: no row's rendering is its markdown")
	}
}

// A write's reads share a parse only on a budget in the same state, so a read its own budget
// refuses is refused: a table whose short row pads a cell past what a budget has left is refused
// on it, though the same bytes read on a fresh budget were not, in the words a parse of its own
// refuses them in. A read the write shares counts into its spelling what the parse counted.
func TestAReadSharedThroughAWriteIsAdmittedByItsOwnBudget(t *testing.T) {
	t.Parallel()
	const markdown = "| a | b |\n| - | - |\n| x |\n"
	m := &writeMemo{}
	first := &spellBudget{}
	firstBudget := first.reading(NewWriteBudget())
	doc, starts, err := m.read(writtenReader, markdown, firstBudget)
	if err != nil {
		t.Fatal(err)
	}
	again := &spellBudget{}
	budget := again.reading(NewWriteBudget())
	shared, sharedStarts, err := m.read(writtenReader, markdown, budget)
	if err != nil || shared != doc || !reflect.DeepEqual(sharedStarts, starts) || budget.state() != firstBudget.state() || again.work != first.work || first.work == 0 {
		t.Fatalf("the second read answers %v, its starts %v (want %v), its budget %+v (want %+v), counting %d (want %d)",
			err, sharedStarts, starts, budget.state(), firstBudget.state(), again.work, first.work)
	}
	if firstBudget.cells == 0 {
		t.Fatal("control: the table pads no cell")
	}
	full := NewWriteBudget()
	full.cells = full.limit
	own := NewWriteBudget()
	own.cells = own.limit
	_, _, want := readBlockSource(writtenReader, markdown, own)
	if _, _, err := m.read(writtenReader, markdown, full); !errors.Is(err, ErrTablePadding) || errText(err) != errText(want) {
		t.Fatalf("a read on a budget the table's padding passes answers %v, want %v", err, want)
	}
	if len(m.reads) != 2 {
		t.Fatalf("the write kept %d reads, want the fresh budget's and the full one's", len(m.reads))
	}
}

// A write's reads keep each parse as parseMarkdown made it: a reader that mints, carries or stamps
// block ids in its tree writes in a copy, so a later reader of the same bytes takes the parse a
// parse of its own gives, with no id minted in it. The upload's parse carries and stamps the
// write's ids, and the read-back's parse of the rendering mints ids of its own; the whole reading
// that takes either reads each as made.
func TestAWritesReadsKeepEachParseAsItWasMade(t *testing.T) {
	t.Parallel()
	for _, row := range manyCandidateTrees() {
		EnsureBlockIDs(row.tree)
		markdown, err := Render(row.tree)
		if err != nil {
			t.Fatal(err)
		}
		form := Form{}.In(farPlace())
		var s Spellings
		doc, _, err := s.ParseWritten(form, markdown, nil)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		rendering, _, _, err := s.Render(form, mustValid(t, doc))
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		kept := len(s.memo.reads)
		for _, read := range []struct {
			name   string
			reader markdownReader
			source string
			budget func() *WriteBudget
		}{
			{"the upload's parse", writtenReader, LineFeeds(markdown), NewWriteBudget},
			{"the read-back's parse", renderingReader, rendering, readBackBudget},
		} {
			got, _, err := s.memo.read(read.reader, read.source, read.budget())
			want, _, wantErr := readBlockSource(read.reader, read.source, read.budget())
			if errText(err) != errText(wantErr) || !got.EqualWithBlockIDs(want) || len(s.memo.reads) != kept {
				t.Fatalf("%s: %s taken again answers %v and a tree as made: %v (the write keeps %d reads, %d before), want the parse's own, %v",
					row.name, read.name, err, got.EqualWithBlockIDs(want), len(s.memo.reads), kept, wantErr)
			}
		}
	}
}

// processCounters is every work counter of the process.
func processCounters() [8]uint64 {
	return [8]uint64{spellRenderWork.Load(), spellParseWork.Load(), spellScanWork.Load(), spellCopyWork.Load(), ParseWork(), RenderWork(), ScanWork(), UpdateWork()}
}

func countersSince(before [8]uint64) [8]uint64 {
	after := processCounters()
	for index := range after {
		after[index] -= before[index]
	}
	return after
}

// A read a write's Spellings shares counts into the process's counters, each time it is taken, what
// its parse counted when it was made, and into the spelling it is made for: the rendering of every
// generated tree and of the crafted paragraph, and markdown whose inline HTML a walk reads to its
// end, whose tildes a scan reads and whose lines a tab indents, read by both readers of a whole
// document, each count the same bytes in every counter, in a run of their own, since the counters
// are the process's.
//
//nolint:paralleltest // its run alone reads the process's counters, which a test beside it would add to.
func TestASharedReadCountsWhatItsParseCounted(t *testing.T) {
	const child = "PMDOC_SHARED_READ_COUNTS_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 1)
		return
	}
	sources := []string{"x <!-- a comment no line closes\nstill open\n", "a ~~b~~ c ~~~d~~~ e\n", "\tcode\n\n- item\n\tmore\n"}
	for _, row := range spellingsRows(t) {
		markdown, err := Render(row.tree)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, markdown)
	}
	reads, parsed := 0, uint64(0)
	for _, source := range sources {
		for _, reading := range []struct {
			reader markdownReader
			budget func() *WriteBudget
		}{{renderingReader, readBackBudget}, {writtenReader, NewWriteBudget}} {
			m := &writeMemo{}
			made, taken := &spellBudget{}, &spellBudget{}
			before := processCounters()
			_, _, madeErr := m.read(reading.reader, source, made.reading(reading.budget()))
			counted := countersSince(before)
			reuses := ParseReuses()
			before = processCounters()
			_, _, takenErr := m.read(reading.reader, source, taken.reading(reading.budget()))
			again := countersSince(before)
			if ParseReuses()-reuses != 1 || again != counted || taken.work != made.work || errText(takenErr) != errText(madeErr) {
				t.Fatalf("%q: the read taken counted %v and %d into its spelling, answering %v, want what its parse counted, %v and %d, answering %v",
					source, again, taken.work, takenErr, counted, made.work, madeErr)
			}
			reads, parsed = reads+1, parsed+made.work
		}
	}
	if parsed == 0 {
		t.Fatal("no read parsed a byte")
	}
	alonetest.Measured(t, "%d shared reads counted what their parses counted", reads)
}

// changeFirstText changes, in place, the first text block holds, and reports whether it held one.
func changeFirstText(block *Node) bool {
	changed := false
	Walk(block, func(node *Node) bool {
		if !changed && node.Text != "" {
			node.Text += " changed"
			changed = true
		}
		return !changed
	})
	return changed
}

// A settle a spelling left reads the spelling's own tree, so a search takes it only while that tree
// holds the blocks it held at the leave, each as it was then. A caller that changes the tree in
// place after the leave, or puts an equal block at a place and changes the one it took out, leaves
// a settle that stands for no tree: the search of the content as it was settles anew, and answers
// as a fresh search with nothing logged.
//
//nolint:paralleltest // it reads the process's reuse counter (LeftSettleReuses) and sets the default logger.
func TestALeftSettleStandsOnlyWhileItsTreeIsUnchanged(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	front, err := Parse("---\na\n---\n\nPlan.\n")
	if err != nil {
		t.Fatal(err)
	}
	rows := append([]seededTree{{group: "front matter", name: "the reviewer's", tree: front}}, spellingsRows(t)...)
	changed := 0
	for _, row := range rows {
		for _, change := range []struct {
			name   string
			change func(tree *Node) bool
		}{
			{"unchanged", func(*Node) bool { return true }},
			{"changed in place", func(tree *Node) bool { return changeFirstText(tree.Children[0]) }},
			{"an equal block put in its place and the one taken out changed", func(tree *Node) bool {
				old := tree.Children[0]
				tree.Children[0] = cloneNode(old)
				changeFirstText(old)
				return true
			}},
		} {
			name := row.group + "/" + row.name + " " + change.name
			form := Form{}.In(farPlace())
			tree := cloneNode(row.tree)
			var write, own Spellings
			if _, err := own.SpellBeside(&write, form, tree); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if write.memo == nil || len(write.memo.searched) == 0 {
				continue
			}
			was := cloneNode(tree)
			if !change.change(tree) {
				continue
			}
			var fresh Spellings
			want, err := fresh.NearestLosses(form, was)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			wantMarkdown, _, _, err := fresh.Render(form, mustValid(t, was))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			logged.Reset()
			left := LeftSettleReuses()
			got, err := write.NearestLosses(form, was)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			gotMarkdown, _, _, err := write.Render(form, mustValid(t, was))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			taken := LeftSettleReuses() - left
			if unchanged := change.name == "unchanged"; taken != map[bool]uint64{true: 1}[unchanged] {
				t.Fatalf("%s: the search took %d settles the spelling left, want one only where its tree is unchanged", name, taken)
			}
			if !reflect.DeepEqual(got, want) || gotMarkdown != wantMarkdown || logged.Len() > 0 {
				t.Fatalf("%s: the search answers %q losing %v and logged %q, want a fresh search's %q losing %v and nothing logged", name, gotMarkdown, got, logged.String(), wantMarkdown, want)
			}
			if change.name != "unchanged" {
				changed++
			}
		}
	}
	if changed == 0 {
		t.Fatal("no spelling left a settle: the rows hold no tree to change after a leave")
	}
}

// A spelling counts a block's first write by its place, so a tree that holds one block at two
// places spells, fresh or taking the settle of a search of an equal tree with the block cloned, with
// the work of that tree.
//
//nolint:paralleltest // it reads the process's reuse counter (SettleReuses), which a test beside it would add to.
func TestATreeHoldingOneBlockTwiceCountsEachPlace(t *testing.T) {
	counted := 0
	for _, row := range spellingsRows(t) {
		block := row.tree.Children[0]
		if !HoldsCandidate(block) {
			continue
		}
		name := row.group + "/" + row.name
		form := Form{}.In(farPlace())
		twice := &Node{Type: "doc", Children: []*Node{block, block}}
		cloned := &Node{Type: "doc", Children: []*Node{block, cloneNode(block)}}
		want, err := form.Spell(cloned)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fresh, err := form.Spell(twice)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var write, own Spellings
		if _, err := write.NearestLosses(form, cloned); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		reuses := SettleReuses()
		shared, err := own.SpellBeside(&write, form, twice)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, got := range []struct {
			name     string
			spelling DocumentSpelling
		}{{"fresh", fresh}, {"taking the search's settle", shared}} {
			if got.spelling.Work != want.Work || got.spelling.Bound != want.Bound || got.spelling.Stopped != want.Stopped || got.spelling.Markdown != want.Markdown {
				t.Fatalf("%s %s: Work=%d Bound=%d Stopped=%v, want the cloned tree's Work=%d Bound=%d Stopped=%v", name, got.name,
					got.spelling.Work, got.spelling.Bound, got.spelling.Stopped, want.Work, want.Bound, want.Stopped)
			}
		}
		if SettleReuses() > reuses {
			counted++
		}
	}
	if counted == 0 {
		t.Fatal("no spelling of a tree holding one block twice took a search's settle: the rows prove nothing")
	}
}

// A write's Spellings keeps its newest reads alone (sharedReads): a write whose operations each read
// back a rendering of its own (readStoredIn, as each operation of a batch of inserts reads back the
// document it leaves) keeps two, and the first one's tree is collected.
func TestAWriteOfManyOperationsKeepsItsNewestReads(t *testing.T) {
	t.Parallel()
	var write Spellings
	reads := write.searcher(Form{}.In(farPlace()))
	var first weak.Pointer[Node]
	text := "Row 0."
	for operation := range 256 {
		doc, err := Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readStoredIn(doc, text, reads); err != nil {
			t.Fatalf("operation %d: %v", operation, err)
		}
		if operation == 0 {
			if write.memo == nil || len(write.memo.reads) != 1 || write.memo.reads[0].doc == nil {
				t.Fatal("the first operation's read-back kept no read: this test proves nothing")
			}
			first = weak.Make(write.memo.reads[0].doc)
		}
		text += fmt.Sprintf("\n\nRow %d.", operation+1)
	}
	if kept := len(write.memo.reads); kept != sharedReads {
		t.Fatalf("the write keeps %d reads after 256 operations, want %d", kept, sharedReads)
	}
	runtime.GC()
	runtime.GC()
	if first.Value() != nil {
		t.Fatal("the first operation's read is still alive after 256 operations")
	}
}
