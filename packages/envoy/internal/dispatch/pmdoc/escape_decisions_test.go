package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"
)

func renderWithLayoutUncached(doc *Node) (string, []BlockOffset, *Layout, error) {
	return renderWithLayout(doc, true, nil)
}

type escapeCorpusDocument struct {
	name string
	doc  *Node
}

func escapeCorpus(t *testing.T) []escapeCorpusDocument {
	t.Helper()
	paths, err := filepath.Glob("testdata/*/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("the markdown corpora: %v (%d documents)", err, len(paths))
	}
	var documents []escapeCorpusDocument
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if doc, err := Parse(string(markdown)); err == nil {
			documents = append(documents, escapeCorpusDocument{path, doc})
		}
	}
	parsed := len(documents)
	for _, fx := range loadFixtures(t) {
		if doc, err := Parse(fx.Markdown); err == nil {
			documents = append(documents, escapeCorpusDocument{"fixtures.json markdown " + fx.Name, doc})
		}
		if doc, err := FromJSON(fx.PMJSON); err == nil {
			documents = append(documents, escapeCorpusDocument{"fixtures.json tree " + fx.Name, doc})
		}
	}
	if parsed < len(paths)*9/10 || len(documents) == parsed {
		t.Fatalf("%d of %d corpus documents parse and %d fixtures read: the corpus is not the one these checks were written over", parsed, len(paths), len(documents)-parsed)
	}
	return documents
}

type escapeRendering struct {
	markdown string
	offsets  []BlockOffset
	err      string
}

func renderedWith(doc *Node, decisions *escapeDecisions) escapeRendering {
	markdown, offsets, err := renderWithBlockOffsets(doc, true, decisions)
	rendering := escapeRendering{markdown: markdown, offsets: offsets}
	if err != nil {
		rendering.err = err.Error()
	}
	return rendering
}

func heldDecisions(decisions *escapeDecisions) int {
	held := 0
	decisions.cache.DeleteFunc(func([32]byte) bool {
		held++
		return false
	})
	return held
}

func runText(nodes []*Node) string {
	var b strings.Builder
	for _, node := range nodes {
		fmt.Fprintf(&b, "[%s %q", node.Type, node.Text)
		for _, mark := range node.Marks {
			b.WriteString(" " + mark.Type)
		}
		b.WriteString("]")
	}
	return b.String()
}

func searchAgain(search escapeSearch, withheld string) string {
	in := search.inputs
	context := search.context
	if withheld == "tableCell" {
		context.tableCell = !context.tableCell
	}
	s := &renderer{footnoteLabels: search.labels, breakLineHTML: search.breaks, footnoteLineAt: -1}
	lineStart := 0
	if in.wholeLine && !in.startsDoc {
		s.b.WriteByte('\n')
		lineStart = 1
	}
	if withheld != "before" {
		s.b.Write(in.before)
	}
	if in.checkboxEnd > 0 {
		s.checkboxEnd = lineStart + in.checkboxEnd
	}
	if in.footnote != "" {
		s.footnoteLineAt, s.footnoteLabel = lineStart, in.footnote
	}
	for _, frame := range in.scopes {
		if frame.node != nil {
			frame.node = &Node{Type: frame.node.Type}
		}
		s.scopes = append(s.scopes, frame)
	}
	from := s.b.Len()
	fused := s.writeInlineRun(search.nodes, search.prefix, context, runSpelling{})
	needs := runNeedsOf(search.nodes, context, fused, s.misflanked(from))
	var decision escapeDecision
	if s.err == nil && needs != (runNeeds{}) {
		decision = s.searchEscapes(search.nodes, search.prefix, context, from, needs)
	}
	written := string(s.b.Bytes()[from:])
	if s.err != nil || !reflect.DeepEqual(decision, search.decision) || written != search.written {
		return fmt.Sprintf("the run %s under %q in %+v after %q decided %+v and wrote %q; searched again from its key's inputs, it decides %+v and writes %q (%v)",
			runText(search.nodes), search.prefix, search.context, in.before, search.decision, search.written, decision, written, s.err)
	}
	return ""
}

func TestEscapeDecisionsKeepEveryCorpusRendering(t *testing.T) {
	t.Parallel()
	documents := escapeCorpus(t)
	uncached := make([]escapeRendering, len(documents))
	for index, document := range documents {
		uncached[index] = renderedWith(document.doc, nil)
	}
	decisions := newEscapeDecisions(256 << 20)
	searched, differed := 0, 0
	decisions.searched = func(search escapeSearch) {
		searched++
		if problem := searchAgain(search, ""); problem != "" {
			differed++
			if differed <= 5 {
				t.Errorf("%s", problem)
			}
		}
	}
	for pass := range 2 {
		searchedBefore := searched
		for index, document := range documents {
			if got := renderedWith(document.doc, decisions); !reflect.DeepEqual(got, uncached[index]) {
				t.Errorf("%s, pass %d: with kept decisions it renders %q, offsets %+v, error %q; uncached, %q, offsets %+v, error %q",
					document.name, pass+1, got.markdown, got.offsets, got.err, uncached[index].markdown, uncached[index].offsets, uncached[index].err)
			}
		}
		t.Logf("pass %d over %d documents searched %d runs; %d decisions held, %d bytes charged",
			pass+1, len(documents), searched-searchedBefore, heldDecisions(decisions), decisions.cache.Held())
		if pass == 0 && searched == 0 {
			t.Fatal("UNKNOWN: no run of the corpus searched its escapes, so nothing here judged a kept decision")
		}
		if pass == 1 && searched != searchedBefore {
			t.Errorf("the second pass searched %d runs again, want each decision the first pass kept found by its key", searched-searchedBefore)
		}
	}
	if differed > 0 {
		t.Errorf("%d of %d runs searched again from their key's inputs alone decide otherwise", differed, searched)
	}
}

func TestASearchAgainWithoutOneOfItsInputsDecidesOtherwise(t *testing.T) {
	t.Parallel()
	documents := escapeCorpus(t)
	for _, withheld := range []string{"before", "tableCell"} {
		decisions := newEscapeDecisions(256 << 20)
		searched, differed := 0, 0
		decisions.searched = func(search escapeSearch) {
			searched++
			if differed == 0 && searchAgain(search, withheld) != "" {
				differed++
			}
		}
		for _, document := range documents {
			renderedWith(document.doc, decisions)
			if differed > 0 {
				break
			}
		}
		if differed == 0 {
			t.Errorf("%d runs searched again without their %s decide as before: searchAgain cannot see that input", searched, withheld)
		}
	}
}

func TestARunRendersAsUncachedInEachHostAKeptDecisionMeetsItIn(t *testing.T) {
	t.Parallel()
	contents := []string{
		"a *b* c", "1. x *y*", "1) x", "# x *y*", "- x *y*", "+ x", "> x *y*", "a|b *c*", "[^a] *x*", "[x] *y*",
		"<b>x</b> *y*", "<!-- x --> *y*", "www.example.com *a*", "a@b.cc *x*", "http://e.com/a_b_ *x*", "*a **b***",
		"**a** b*", "~~x~~ y*", "`a` *b*", "a\\*b *c*", "x\\\ny *z*", "x  \ny *z*", "a_b_c *d*", "_a_b *c*", "***", "---",
		"=== *x*", "    x *y*", "```x *y*", ":::callout *x*", "&amp; *x*", "\\# x *y*", "[a]: b *c*", "x <https://e.com> *y*",
	}
	hosts := []func(string) string{
		func(c string) string { return c + "\n" },
		func(c string) string { return "Before.\n\n" + c + "\n" },
		func(c string) string { return "# " + c + "\n" },
		func(c string) string { return "| h |\n| - |\n| " + c + " |\n" },
		func(c string) string { return "| h | i |\n| - | - |\n| x | " + c + " |\n" },
		func(c string) string { return "- " + c + "\n" },
		func(c string) string { return "- [ ] " + c + "\n" },
		func(c string) string { return "1. " + c + "\n" },
		func(c string) string { return "> " + c + "\n" },
		func(c string) string { return "> - " + c + "\n" },
		func(c string) string { return "x[^n]\n\n[^n]: " + c + "\n" },
		func(c string) string { return "- x\n\n  " + c + "\n" },
		func(c string) string { return ":::callout{kind=\"note\"}\n" + c + "\n:::\n" },
	}
	decisions := newEscapeDecisions(64 << 20)
	searched := 0
	decisions.searched = func(escapeSearch) { searched++ }
	rendered := 0
	for round := range 2 {
		for _, content := range contents {
			for host, write := range hosts {
				markdown := write(content)
				doc, err := Parse(markdown)
				if err != nil {
					continue
				}
				rendered++
				if got, want := renderedWith(doc, decisions), renderedWith(doc, nil); !reflect.DeepEqual(got, want) {
					t.Errorf("round %d, %q in host %d (%q): with kept decisions it renders %q (%q), uncached %q (%q)",
						round+1, content, host, markdown, got.markdown, got.err, want.markdown, want.err)
				}
			}
		}
	}
	if rendered == 0 || searched == 0 {
		t.Fatalf("UNKNOWN: %d documents rendered, %d runs searched: nothing here judged a kept decision", rendered, searched)
	}
	t.Logf("%d renders of %d contents in %d hosts searched %d runs", rendered, len(contents), len(hosts), searched)
}

type escapeKeyCase struct {
	nodes   []*Node
	prefix  string
	context inlineContext
	inputs  escapeInputs
	labels  footnoteLabelSet
	breaks  map[*Node]bool
}

func baseEscapeKeyCase() *escapeKeyCase {
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://e.com"), Title: Null[string]()}}}
	return &escapeKeyCase{
		nodes: []*Node{
			{Type: "text", Text: "a *b", Marks: []Mark{{Type: "strong"}}},
			{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("s"), Alt: Some("a"), Title: Null[string](), Link: Some("l"), LinkTitle: Some("t")}}},
			{Type: "text", Text: "c_d", Marks: []Mark{link}},
		},
		prefix: "  ",
		inputs: escapeInputs{before: []byte("x "), checkboxEnd: 1, footnote: "f", scopes: []scope{{
			node: &Node{Type: "list_item"}, prefix: "  ", items: 1, quotes: 1, listReadsLoose: true,
			footnote: &footnoteScope{quotes: 1, indentAt: 2}, typed: &typedScope{prefix: "  ", colons: 3, quotes: 1},
		}}},
		labels: footnoteLabelSet{keys: map[string]bool{"a": true}, lowered: map[string]bool{"a": true}, longestRuneCount: 1, hasBracket: true},
		breaks: map[*Node]bool{},
	}
}

func (c *escapeKeyCase) key() ([32]byte, bool) {
	r := &renderer{footnoteLabels: c.labels, breakLineHTML: c.breaks}
	return r.escapeKey(c.nodes, c.prefix, c.context, c.inputs)
}

func settable(field reflect.Value) reflect.Value {
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

func changeField(t *testing.T, field reflect.Value) {
	t.Helper()
	field = settable(field)
	switch field.Kind() {
	case reflect.Bool:
		field.SetBool(!field.Bool())
	case reflect.Int:
		field.SetInt(field.Int() + 1)
	case reflect.Uint8:
		field.SetUint((field.Uint() + 1) % 3)
	case reflect.String:
		field.SetString(field.String() + "x")
	case reflect.Map:
		grown := reflect.MakeMap(field.Type())
		for _, key := range field.MapKeys() {
			grown.SetMapIndex(key, field.MapIndex(key))
		}
		grown.SetMapIndex(reflect.ValueOf("added"), reflect.ValueOf(true))
		field.Set(grown)
	case reflect.Pointer:
		field.Set(reflect.Zero(field.Type()))
	default:
		t.Fatalf("no change written for a field of kind %s", field.Kind())
	}
}

type escapeKeyChange struct {
	name   string
	change func(*escapeKeyCase)
}

func structChanges(t *testing.T, name string, typ reflect.Type, at func(*escapeKeyCase) reflect.Value) []escapeKeyChange {
	t.Helper()
	var changes []escapeKeyChange
	for index := range typ.NumField() {
		field := typ.Field(index)
		changes = append(changes, escapeKeyChange{name + "." + field.Name, func(c *escapeKeyCase) { changeField(t, at(c).Field(index)) }})
		if field.Type.Kind() != reflect.Pointer || field.Type.Elem().Kind() != reflect.Struct || field.Type == reflect.TypeFor[*Node]() {
			continue
		}
		for inner := range field.Type.Elem().NumField() {
			changes = append(changes, escapeKeyChange{name + "." + field.Name + "." + field.Type.Elem().Field(inner).Name, func(c *escapeKeyCase) {
				pointer := settable(at(c).Field(index))
				copied := reflect.New(field.Type.Elem())
				copied.Elem().Set(pointer.Elem())
				changeField(t, copied.Elem().Field(inner))
				pointer.Set(copied)
			}})
		}
	}
	return changes
}

func attrChanges(t *testing.T, name string, core func(*escapeKeyCase) reflect.Value, set func(*escapeKeyCase, reflect.Value)) []escapeKeyChange {
	t.Helper()
	var changes []escapeKeyChange
	typ := core(baseEscapeKeyCase()).Type()
	for index := range typ.NumField() {
		for _, part := range []string{"state", "value"} {
			changes = append(changes, escapeKeyChange{name + "." + typ.Field(index).Name + " " + part, func(c *escapeKeyCase) {
				copied := reflect.New(typ).Elem()
				copied.Set(core(c))
				attr := copied.Field(index)
				field, _ := attr.Type().FieldByName(part)
				changeField(t, attr.FieldByIndex(field.Index))
				set(c, copied)
			}})
		}
	}
	return changes
}

func TestEachInputOfAnEscapeSearchChangesItsKey(t *testing.T) {
	t.Parallel()
	changes := []escapeKeyChange{
		{"prefix", func(c *escapeKeyCase) { c.prefix = "> " }},
		{"inputs.before", func(c *escapeKeyCase) { c.inputs.before = []byte("y ") }},
		{"inputs.before longer", func(c *escapeKeyCase) { c.inputs.before = []byte("x  ") }},
		{"inputs.startsDoc", func(c *escapeKeyCase) { c.inputs.startsDoc = true }},
		{"inputs.wholeLine", func(c *escapeKeyCase) { c.inputs.wholeLine = true }},
		{"inputs.checkboxEnd", func(c *escapeKeyCase) { c.inputs.checkboxEnd = 4 }},
		{"inputs.footnote", func(c *escapeKeyCase) { c.inputs.footnote = "g" }},
		{"inputs.scopes", func(c *escapeKeyCase) { c.inputs.scopes = append(c.inputs.scopes, scope{}) }},
		{"inputs.scopes.node.Type", func(c *escapeKeyCase) { c.inputs.scopes[0].node = &Node{Type: "blockquote"} }},
		{"a node's line HTML", func(c *escapeKeyCase) { c.breaks[c.nodes[0]] = true }},
		{"a node more", func(c *escapeKeyCase) { c.nodes = append(c.nodes, &Node{Type: "text", Text: "e"}) }},
		{"the nodes' order", func(c *escapeKeyCase) { c.nodes[0], c.nodes[2] = c.nodes[2], c.nodes[0] }},
		{"a node's Type", func(c *escapeKeyCase) { c.nodes[0].Type = "html" }},
		{"a node's Text", func(c *escapeKeyCase) { c.nodes[0].Text = "a *c" }},
		{"a node's BlockID", func(c *escapeKeyCase) { c.nodes[0].Attrs.BlockID = Some("b") }},
		{"a node's Block values", func(c *escapeKeyCase) { c.nodes[0].Attrs.Block = BlockValues{"k": "v"} }},
		{"a node's carried values", func(c *escapeKeyCase) { c.nodes[0].Attrs.carried = carriedAttrs{"k": "v"} }},
		{"a mark more", func(c *escapeKeyCase) { c.nodes[0].Marks = append(c.nodes[0].Marks, Mark{Type: "emphasis"}) }},
		{"a mark's Type", func(c *escapeKeyCase) { c.nodes[0].Marks[0].Type = "emphasis" }},
		{"a mark's carried values", func(c *escapeKeyCase) { c.nodes[0].Marks[0].Attrs.carried = carriedAttrs{"k": "v"} }},
	}
	changes = append(changes, structChanges(t, "context", reflect.TypeFor[inlineContext](), func(c *escapeKeyCase) reflect.Value {
		return reflect.ValueOf(&c.context).Elem()
	})...)
	changes = append(changes, structChanges(t, "inputs.scopes", reflect.TypeFor[scope](), func(c *escapeKeyCase) reflect.Value {
		return reflect.ValueOf(&c.inputs.scopes[0]).Elem()
	})...)
	changes = append(changes, structChanges(t, "labels", reflect.TypeFor[footnoteLabelSet](), func(c *escapeKeyCase) reflect.Value {
		return reflect.ValueOf(&c.labels).Elem()
	})...)
	changes = append(changes, attrChanges(t, "a node's Core", func(c *escapeKeyCase) reflect.Value {
		return reflect.ValueOf(c.nodes[1].Attrs.Core)
	}, func(c *escapeKeyCase, core reflect.Value) { c.nodes[1].Attrs.Core = core.Interface().(ImageAttrs) })...)
	changes = append(changes, attrChanges(t, "a mark's Core", func(c *escapeKeyCase) reflect.Value {
		return reflect.ValueOf(c.nodes[2].Marks[0].Attrs.Core)
	}, func(c *escapeKeyCase, core reflect.Value) { c.nodes[2].Marks[0].Attrs.Core = core.Interface().(LinkAttrs) })...)

	named := map[string]bool{}
	for _, change := range changes {
		named[change.name] = true
	}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[escapeInputs]()) {
		if !named["inputs."+field.Name] {
			t.Errorf("no change here moves escapeInputs.%s: say what the escape search reads of it, and change it here", field.Name)
		}
	}

	base, exact := baseEscapeKeyCase().key()
	if !exact {
		t.Fatal("the base case is not keyed exactly, so no change of it is judged")
	}
	if again, _ := baseEscapeKeyCase().key(); again != base {
		t.Fatal("two equal cases key apart")
	}
	for _, change := range changes {
		c := baseEscapeKeyCase()
		change.change(c)
		key, exact := c.key()
		switch {
		case !exact:
			t.Errorf("%s: the changed case is not keyed exactly", change.name)
		case key == base:
			t.Errorf("%s: the changed case keys as the base case does, so a decision searched for one is used for the other", change.name)
		}
	}
	nested := baseEscapeKeyCase()
	nested.nodes[0].Children = []*Node{{Type: "text", Text: "x"}}
	if _, exact := nested.key(); exact {
		t.Error("a node holding children is keyed exactly, though the key reads no child")
	}
	t.Logf("%d changes of one input each, each keyed apart from the base", len(changes))
}

func TestEveryRunSpellingFieldSurvivesAKeptDecision(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[runSpelling]()
	for index := range typ.NumField() {
		var spelling runSpelling
		field := settable(reflect.ValueOf(&spelling).Elem().Field(index))
		switch field.Kind() {
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Int:
			field.SetInt(2)
		default:
			t.Fatalf("runSpelling.%s is a %s, which no kept decision writes", typ.Field(index).Name, field.Kind())
		}
		for _, decision := range []escapeDecision{
			{outcome: keptSpelling, spelling: spelling},
			{outcome: keptSegments, spellings: []runSpelling{{}, spelling, {}}},
		} {
			value, fits := decision.encode()
			if !fits {
				t.Fatalf("runSpelling.%s: the decision %+v does not fit", typ.Field(index).Name, decision)
			}
			if got := decodeEscapeDecision(value); !reflect.DeepEqual(got, decision) {
				t.Errorf("runSpelling.%s: the decision %+v is kept as %+v", typ.Field(index).Name, decision, got)
			}
		}
	}
	for _, outcome := range []escapeOutcome{keptFirstWrite, wroteBesideAddresses} {
		value, fits := escapeDecision{outcome: outcome}.encode()
		if got := decodeEscapeDecision(value); !fits || got.outcome != outcome {
			t.Errorf("the outcome %d is kept as %+v (%v)", outcome, got, fits)
		}
	}
	if _, fits := (escapeDecision{outcome: keptSegments, spellings: make([]runSpelling, escapeDecisionValueBytes)}).encode(); fits {
		t.Error("a decision of more segments than escapeDecisionValueBytes holds is kept")
	}
}

func TestEachRendererFieldIsKeyedSetBeforeReadOrNotRead(t *testing.T) {
	t.Parallel()
	classes := map[string]string{
		"b": "keyed", "breakLineHTML": "keyed", "footnoteLineAt": "keyed", "footnoteLabel": "keyed", "checkboxEnd": "keyed",
		"scopes": "keyed", "footnoteLabels": "keyed",
		"inlineCodeFence": "none kept", "inlineCodePadded": "none kept", "heldLineStart": "none kept", "htmlLineAt": "none kept",
		"segments": "none kept", "addresses": "none kept", "escapedOpeners": "none kept", "err": "none kept",
		"textFrom": "set first", "openers": "set first", "markRuns": "set first", "htmlLine": "set first", "labelBrackets": "set first",
		"asteriskRule": "not read", "otherListMarker": "not read", "bareEmptyCode": "not read", "wroteBlankEmptyCode": "not read",
		"spanBudget": "not read", "blockOffsets": "not read", "layout": "not read",
		"escapes": "the cache's", "escapeKeyBuf": "the cache's", "footnoteLabelsSum": "the cache's", "footnoteLabelsKeyed": "the cache's",
	}
	typ := reflect.TypeFor[renderer]()
	for index := range typ.NumField() {
		name := typ.Field(index).Name
		class, held := classes[name]
		if !held {
			t.Errorf("renderer.%s: say whether the escape search reads it, and key it (escapeKey), keep no decision while it is set (escapeDecisionsAtEntry), or show it is set before the search reads it", name)
			continue
		}
		delete(classes, name)
		if class != "none kept" {
			continue
		}
		r := &renderer{escapes: newEscapeDecisions(1 << 10)}
		if r.escapeDecisionsAtEntry() == nil {
			t.Fatal("a renderer with decisions and nothing set keeps none")
		}
		field := settable(reflect.ValueOf(r).Elem().Field(index))
		switch field.Kind() {
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Int:
			field.SetInt(1)
		case reflect.String:
			field.SetString("`")
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		case reflect.Slice:
			field.Set(reflect.MakeSlice(field.Type(), 0, 1))
		case reflect.Interface:
			field.Set(reflect.ValueOf(errors.New("set")))
		default:
			t.Fatalf("renderer.%s: no setting written for a %s", name, field.Kind())
		}
		if r.escapeDecisionsAtEntry() != nil {
			t.Errorf("renderer.%s is set, and the run still reads and keeps decisions", name)
		}
	}
	for name := range classes {
		t.Errorf("renderer.%s is classed here but is no field", name)
	}
}

func TestEscapeDecisionsServeConcurrentRenders(t *testing.T) {
	t.Parallel()
	documents := escapeCorpus(t)
	uncached := make([]escapeRendering, len(documents))
	for index, document := range documents {
		uncached[index] = renderedWith(document.doc, nil)
	}
	decisions := newEscapeDecisions(256 << 10)
	var group sync.WaitGroup
	var mu sync.Mutex
	var differed []string
	const workers = 4
	for worker := range workers {
		group.Go(func() {
			for step := range documents {
				index := (step*7 + worker*len(documents)/workers) % len(documents)
				if got := renderedWith(documents[index].doc, decisions); !reflect.DeepEqual(got, uncached[index]) {
					mu.Lock()
					differed = append(differed, fmt.Sprintf("%s: %q, uncached %q", documents[index].name, got.markdown, uncached[index].markdown))
					mu.Unlock()
				}
			}
		})
	}
	group.Wait()
	slices.Sort(differed)
	for _, difference := range differed[:min(len(differed), 5)] {
		t.Errorf("rendered beside %d other renders: %s", workers-1, difference)
	}
	if len(differed) > 0 {
		t.Errorf("%d of %d renders differ from the uncached render", len(differed), workers*len(documents))
	}
	t.Logf("%d workers rendered %d documents each through one cache of %d bytes, which holds %d decisions",
		workers, len(documents), int64(256<<10), heldDecisions(decisions))
}

func TestEscapeDecisionsHoldNoMoreLiveHeapThanTheirBound(t *testing.T) {
	decisions := newEscapeDecisions(escapeDecisionsBytes)
	charged, searched := int64(0), 0
	decisions.searched = func(search escapeSearch) {
		value, fits := search.decision.encode()
		if fits {
			searched++
			charged += escapeDecisionEntryBytes + int64(len(value))
		}
	}
	before := liveHeap()
	paragraphs := 0
	for charged < 2*escapeDecisionsBytes {
		var source strings.Builder
		for range 500 {
			fmt.Fprintf(&source, "a\\*b\\* %d *c* www.x%d.com\n\n", paragraphs, paragraphs)
			paragraphs++
		}
		doc, err := Parse(source.String())
		if err != nil {
			t.Fatal(err)
		}
		was := searched
		if _, _, err := renderWithBlockOffsets(doc, true, decisions); err != nil {
			t.Fatal(err)
		}
		if searched == was {
			t.Fatalf("UNKNOWN: 500 paragraphs of distinct runs kept no decision")
		}
	}
	after := liveHeap()
	holding := after - before
	held := heldDecisions(decisions)
	t.Logf("%d paragraphs searched %d runs, charging %d bytes; the cache holds %d decisions, charging %d of its %d bytes, and the live heap rose %d bytes (%d a decision)",
		paragraphs, searched, charged, held, decisions.cache.Held(), int64(escapeDecisionsBytes), holding, holding/int64(max(held, 1)))
	if held == 0 || held == searched {
		t.Fatalf("UNKNOWN: the cache holds %d of %d decisions, so it never dropped one", held, searched)
	}
	if holding > escapeDecisionsBytes {
		t.Errorf("the escape decisions, full, hold %d bytes of live heap, over their bound of %d bytes (escapeDecisionsBytes): escapeDecisionEntryBytes, %d, is less than what keeping a decision costs the heap",
			holding, int64(escapeDecisionsBytes), int64(escapeDecisionEntryBytes))
	}
}
