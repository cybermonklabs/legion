package pmdoc

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
)

type skip struct {
	names   map[string]bool
	all     bool
	text    bool
	pairing bool
}

var shapeOnly = skip{all: true, text: true, pairing: true}

func (s skip) has(nodeType, name string) bool {
	return s.all || s.names[name] || !s.pairing && nodeType == "heading" && name == "id"
}

type WrittenReadBack struct {
	Markdown string
	Tree     *Node
	refused  error
	reading  TextReading
	schema   Schema
	proven   *provenBlocks
	written  *RenderedDocument
}

// AsStored is r without the document that it read back, and what the text of stored reads back as,
// where stored is that document as the server keeps it, without the attributes that a writer does
// not set. The reading says nothing where the blocks that differ cannot decide.
func (r WrittenReadBack) AsStored(stored *RenderedDocument) (WrittenReadBack, TextReading) {
	written := r.written
	r.written = nil
	if written == nil || written.Markdown == stored.Markdown {
		return r, r.reading
	}
	return r, written.ReadChanges(stored, written.RunsTo(stored.Tree), nil)
}

// Rendering is the rendering that r read back. It is nil in what AsStored answers.
func (r WrittenReadBack) Rendering() *RenderedDocument {
	return r.written
}

func ReadBack(doc *Node) (*Node, error) {
	return readBack(doc, maxSpanCells, nil)
}

func RenderingOf(stored string) (rendering string, read bool, err error) {
	tree, err := ParseRendering(stored)
	if err != nil {
		return "", false, err
	}
	rendering, err = Render(tree)
	return rendering, true, err
}

func SameRendering(a, b string) bool {
	return withoutFinalLineFeeds(a) == withoutFinalLineFeeds(b)
}

func RenderingSum(rendering string) [sha256.Size]byte {
	return sha256.Sum256([]byte(withoutFinalLineFeeds(rendering)))
}

func withoutFinalLineFeeds(rendering string) string {
	return strings.TrimRight(rendering, "\n")
}

func readsAsRendering(stored, rendering string) bool {
	again, _, err := RenderingOf(stored)
	if err != nil {
		return false
	}
	if SameRendering(again, rendering) {
		return true
	}
	renderingAgain, _, err := RenderingOf(rendering)
	return err == nil && SameRendering(again, renderingAgain)
}

func FragmentReadsAs(stored, rendering string) bool {
	return !strings.Contains(stored, "[^") && !strings.Contains(rendering, "[^") && readsAsRendering(stored, rendering)
}

func OtherRenderer(stamp *int) bool {
	return stamp == nil || *stamp != RendererVersion
}

const rendererBeforeImageLinks = 12

// MayHold reports whether stored, a text a build of renderer stamp wrote, can read as the
// document that this build writes as rendering, so that a caller reads stored again only where it
// can. Renderer 12 writes a document as this build does but for three things: the links of its
// images, and an address or a last line break that a person typed, none of which reading its text
// again brings back, and the line feeds of titles, which some of its builds write as they are.
// The texts of an older renderer differ in other ways, and of those it always answers true.
func MayHold(stamp *int, stored, rendering string) bool {
	return stamp == nil || *stamp != rendererBeforeImageLinks || strings.Contains(rendering, "&#10;") || SameRendering(stored, rendering)
}

func readBack(doc *Node, spanCells int, kept *WrittenReadBack) (*Node, error) {
	r, err := render(doc, spanCells)
	if err != nil {
		return nil, err
	}
	read, err := readKept(doc, r.b.String(), kept)
	return read.Tree, err
}

func (r *WrittenReadBack) holds(markdown string, schema Schema) bool {
	return r != nil && (r.Tree != nil || r.refused != nil) && r.schema == schema && r.Markdown == markdown
}

func readKept(doc *Node, markdown string, kept *WrittenReadBack) (WrittenReadBack, error) {
	schema := ServedSchema()
	if kept.holds(markdown, schema) {
		return *kept, renderedNesting(doc, kept.refused)
	}
	countReadBack(len(markdown))
	budget := countingBudget()
	back, refused := parseStampedAt(markdown, fromStart, dropLeadingMark, budget, MintBlockID)
	read := WrittenReadBack{Markdown: markdown, Tree: back, refused: refused, schema: schema, reading: readingOf(schema, markdown, countsOf(budget))}
	if kept != nil {
		read.proven = kept.proven
		*kept = read
	}
	return read, renderedNesting(doc, refused)
}

func NewMisread(before, after *Node) (string, error) {
	found, err := newMisread(before, after, maxSpanCells, nil)
	return found.reason, err
}

func newMisread(before, after *Node, spanCells int, kept *WrittenReadBack) (misread, error) {
	backAfter, err := readBack(after, spanCells, kept)
	if err != nil && !errors.Is(err, ErrSchema) {
		return misread{}, err
	}
	written := asWritten(after)
	same := err == nil && readsAlike(written, backAfter, skip{})
	if kept != nil {
		kept.proven.readWhole(after, kept, same)
	}
	if same {
		return misread{}, nil
	}
	backBefore, beforeErr := readBack(before, spanCells, nil)
	if beforeErr != nil && !errors.Is(beforeErr, ErrSchema) {
		return misread{}, beforeErr
	}
	if errors.Is(beforeErr, ErrTablePadding) {
		return refusedMisread(beforeErr), nil
	}
	if beforeErr != nil {
		return misread{}, nil
	}
	if err != nil {
		return refusedMisread(err), nil
	}
	previous := asWritten(before)
	drift := skip{names: attributeDrift(previous, backBefore)}
	known := map[sameMisread]bool{}
	for _, stale := range misreads(previous, backBefore, drift) {
		known[sameMisread{stale.id, stale.differs}] = true
	}
	for _, found := range misreads(written, backAfter, drift) {
		if found.id == "" || !known[sameMisread{found.id, found.differs}] {
			return found.withReason(), nil
		}
	}
	return misread{}, nil
}

func refusedMisread(refused error) misread {
	return misread{kind: RefusalClass(refused), reason: refused.Error()}
}

func documentMisread(doc *Node, given *WrittenReadBack) (read WrittenReadBack, found misread, refused error, err error) {
	r, err := renderDocument(doc, renderer{spanBudget: maxSpanCells}, true, true)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return WrittenReadBack{}, misread{}, err, nil
		}
		return WrittenReadBack{}, misread{}, nil, err
	}
	rendering := r.b.String()
	if given != nil && SameRendering(given.Markdown, rendering) {
		given.Markdown = rendering
	}
	reading, refused, err := misreadAsWritten(doc, r.written, rendering, given)
	read, found = reading.read, reading.misread()
	if refused == nil && err == nil && found.reason == "" {
		read.written = &RenderedDocument{Tree: doc, Markdown: rendering, Offsets: r.blockOffsets, Layout: r.layout.WithReading(read.reading), Schema: read.schema}
	}
	return read, found, refused, err
}

type sameMisread struct{ id, differs string }

func RefuseMisreadWrite(before, after *Node, kept *WrittenReadBack) error {
	if kept != nil && kept.proven.prove(after) {
		return nil
	}
	misread, err := newMisread(before, after, 0, kept)
	return refuseMisread(misread, nil, err)
}

var ErrRenderingRefused = errors.New("the markdown the document would be stored as cannot be read back")

var ErrMisreadRendering = fmt.Errorf("%w: the markdown the document would be stored as reads back otherwise", ErrSchema)

func refuseMisread(found misread, refused, err error) error {
	switch {
	case err != nil:
		return err
	case found.refused != nil:
		return refuseMisread(misread{}, found.refused, nil)
	case refused != nil:
		slog.Warn("pmdoc: refused a write whose markdown cannot be read back", "refusal", RefusalClass(refused))
		return fmt.Errorf("%w: %w", ErrRenderingRefused, refused)
	case found.reason == "":
		return nil
	}
	slog.Warn("pmdoc: refused a write whose markdown reads back otherwise", "block", found.id, "difference", found.kind)
	return fmt.Errorf("%w (%s)", ErrMisreadRendering, found.reason)
}

type misread struct {
	id, differs, kind, reason string
	spread                    bool
	refused                   error
	unpaired                  *unpairedReason
}

func (m misread) withReason() misread {
	if m.unpaired != nil {
		m.reason, m.unpaired = m.unpaired.write(), nil
	}
	return m
}

type unpairedReason struct {
	text          string
	written, back *Node
	ignore        skip
}

func (r *unpairedReason) write() string {
	if r.back == nil {
		return r.text
	}
	return readDifference(r.written, r.back, r.ignore)
}

func misreads(want, got *Node, ignore skip) []misread {
	var found []misread
	collectMisreads(want, got, ignore, &found)
	return found
}

func collectMisreads(want, got *Node, ignore skip, found *[]misread) {
	add := func(id, differs, kind, reason string) {
		*found = append(*found, misread{id: id, differs: differs, kind: kind, reason: reason})
	}
	own := selfDifference(want, got, ignore)
	if own.kind != nil {
		kind := want.Type + " as " + got.Type
		add(want.ID(), kind, kind, own.kind())
		return
	}
	for _, attribute := range own.attributes {
		reason := attribute.reason(want)
		*found = append(*found, misread{
			id:      want.ID(),
			differs: want.Type + " " + reason,
			kind:    want.Type + " " + attribute.key,
			reason:  reason,
			spread:  attribute.key == "spread",
		})
	}
	if isTextblock(want.Type) {
		if own.text != nil && readsBackSpaced(want, got) {
			*found = append(*found, misread{
				id: want.ID(), differs: want.Type + " " + blockHTMLClass, kind: blockHTMLClass,
				reason: ErrBlockHTML.Error(), refused: ErrBlockHTML,
			})
		} else if own.text != nil {
			add(want.ID(), want.Type+" text "+differingSpan(TextContent(want), TextContent(got)), want.Type+" text", own.text())
		}
		return
	}
	written := writtenChildren(want)
	pairs, unpaired := pairChildren(want.Type, written, got.Children, ignore)
	for _, pair := range pairs {
		collectMisreads(written[pair[0]], got.Children[pair[1]], ignore, found)
	}
	indexes := make([]int, 0, len(unpaired))
	for index := range unpaired {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		child := written[index]
		kind := child.Type + " unpaired"
		*found = append(*found, misread{id: child.ID(), differs: kind, kind: kind, unpaired: unpaired[index]})
	}
}

var blockHTMLClass = RefusalClass(ErrBlockHTML)

func readsBackSpaced(want, got *Node) bool {
	return len(want.Children) > 1 && want.Children[0].Type == "html" &&
		len(got.Children) > 1 && got.Children[0].Text == " " && got.Children[1].Type == "html"
}

func refuseSpacedHTML(block, alone, back *Node) error {
	opens := false
	Walk(block, func(node *Node) bool {
		opens = opens || node.Type == "paragraph" && len(node.Children) > 1 && node.Children[0].Type == "html"
		return !opens
	})
	if !opens {
		return nil
	}
	for _, found := range misreads(alone, back, skip{}) {
		if found.refused != nil {
			return found.refused
		}
	}
	return nil
}

func pairChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]*unpairedReason) {
	if len(written) != len(back) {
		return alignChildren(parent, written, back, ignore)
	}
	pairs := make([][2]int, len(written))
	for index := range written {
		pairs[index] = [2]int{index, index}
	}
	return pairs, nil
}

type ownDifference struct {
	kind, text func() string
	attributes []attributeDifference
}

func selfDifference(want, got *Node, ignore skip) ownDifference {
	if want.Type != got.Type {
		return ownDifference{kind: func() string { return blockName(want.Type) + " reads back as " + blockName(got.Type) }}
	}
	own := ownDifference{attributes: attributeDifferences(want, got, ignore)}
	if isTextblock(want.Type) && !ignore.text && !inlineEqual(want.Children, got.Children) {
		own.text = func() string {
			return fmt.Sprintf("%s reads back holding %q, not %q", blockName(want.Type), TextContent(got), TextContent(want))
		}
	}
	return own
}

func differingSpan(wanted, read string) string {
	w, r := []rune(wanted), []rune(read)
	prefix := 0
	for prefix < len(w) && prefix < len(r) && w[prefix] == r[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(w)-prefix && suffix < len(r)-prefix && w[len(w)-1-suffix] == r[len(r)-1-suffix] {
		suffix++
	}
	return fmt.Sprintf("%q as %q", string(w[prefix:len(w)-suffix]), string(r[prefix:len(r)-suffix]))
}

func AgreeWithReadBack(before, doc *Node, first, last int, halves bool, kept *WrittenReadBack) *Node {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for index := first; index <= last; index++ {
		out.Children[index] = cloneNode(doc.Children[index])
	}
	if halves {
		children := make([]*Node, 0, len(out.Children))
		written := writtenChildren(out)
		dropped := 0
		for index, child := range out.Children {
			changed := index >= first && index <= last
			if changed {
				dropUnwrittenHalves(child)
			}
			if changed && !slices.Contains(written, child) && child.ID() == "" {
				dropped++
				continue
			}
			children = append(children, child)
		}
		out.Children = children
		last -= dropped
	}
	if !slices.ContainsFunc(out.Children[first:last+1], holdsList) {
		return out
	}
	held := sync.OnceValue(func() map[string]*Node {
		blocks := map[string]*Node{}
		Walk(before, func(node *Node) bool {
			if id := node.ID(); id != "" {
				blocks[id] = node
			}
			return true
		})
		return blocks
	})
	stood := func(node *Node) bool {
		previous, ok := held()[node.ID()]
		return ok && previous.Equal(node)
	}
	if kept != nil && kept.proven.agree(out, first, last, stood) {
		return out
	}
	back, err := readBack(out, maxSpanCells, kept)
	if err != nil {
		return out
	}
	staleBefore := sync.OnceValues(func() (map[string]bool, bool) { return staleSpreads(before) })
	settled := false
	spreadDifferences(out, back, first, last, func(node, read *Node) {
		if stood(node) {
			if stale, known := staleBefore(); !known || stale[node.ID()] {
				return
			}
		}
		settled = true
		setListSpread(node, listSpread(read))
	})
	if kept != nil && !settled {
		kept.proven.readWhole(out, kept, readsAlike(asWritten(out), back, skip{}))
	}
	return out
}

func holdsList(block *Node) bool {
	found := false
	Walk(block, func(node *Node) bool {
		found = isList(node) || node.Type == "list_item"
		return !found
	})
	return found
}

func staleSpreads(before *Node) (map[string]bool, bool) {
	back, err := ReadBack(before)
	if err != nil {
		return nil, false
	}
	return spreadIDs(before, back), true
}

func spreadIDs(doc, back *Node) map[string]bool {
	ids := map[string]bool{}
	spreadDifferences(doc, back, 0, len(doc.Children)-1, func(node, _ *Node) {
		ids[node.ID()] = true
	})
	return ids
}

func spreadDifferences(doc, back *Node, first, last int, visit func(node, read *Node)) {
	pairs, _ := pairChildren("doc", writtenChildren(StripAnchorMarks(doc)), back.Children, spreadAside)
	writtenIndex := writtenIndexes(doc)
	for _, pair := range pairs {
		if index := writtenIndex[pair[0]]; index >= first && index <= last {
			blockSpreadDifferences(doc.Children[index], back.Children[pair[1]], visit)
		}
	}
}

var spreadAside = skip{names: map[string]bool{"spread": true}}

func dropUnwrittenHalves(node *Node) {
	if isTextblock(node.Type) {
		return
	}
	written := writtenChildren(node)
	kept := node.Children[:0]
	for _, child := range node.Children {
		if !slices.Contains(written, child) && child.ID() == "" {
			continue
		}
		dropUnwrittenHalves(child)
		kept = append(kept, child)
	}
	node.Children = kept
}

func blockSpreadDifferences(node, back *Node, visit func(node, read *Node)) {
	blockDerivedDifferences(node, back, func(node, read *Node, name string) {
		if name == "spread" {
			visit(node, read)
		}
	})
}

func writtenChildren(node *Node) []*Node {
	only := len(node.Children) == 1
	fills := node.Type == "list_item" || opensWithAParagraph(node.Type)
	next := firstWritten(node.Children)
	written := make([]*Node, 0, len(node.Children))
	for index, child := range node.Children {
		readFirst := fills && index == 0 && next != nil && next.Type != "paragraph"
		if only || readFirst || child.Type != "paragraph" || len(child.Children) != 0 {
			written = append(written, child)
		}
	}
	return written
}

func writtenIndexes(doc *Node) []int {
	written := writtenChildren(doc)
	indexes := make([]int, 0, len(written))
	for index, child := range doc.Children {
		if slices.Contains(written, child) {
			indexes = append(indexes, index)
		}
	}
	return indexes
}

const resyncWindow = 8

func alignChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]*unpairedReason) {
	var pairs [][2]int
	unpaired := map[int]*unpairedReason{}
	ignore.pairing = true
	i, j := 0, 0
	for i < len(written) && j < len(back) {
		if readsAlike(written[i], back[j], ignore) {
			pairs = append(pairs, [2]int{i, j})
			i, j = i+1, j+1
			continue
		}
		di, dj, found := resync(written, back, i, j, ignore)
		if !found {
			break
		}
		reason := &unpairedReason{written: written[i], back: back[j], ignore: ignore}
		if di == 0 {
			unpaired[max(i-1, 0)] = reason
		}
		for k := i; k < i+di; k++ {
			unpaired[k] = reason
		}
		i, j = i+di, j+dj
	}
	for k := i; k < len(written); k++ {
		if j < len(back) {
			unpaired[k] = &unpairedReason{written: written[k], back: back[j], ignore: ignore}
		} else {
			unpaired[k] = &unpairedReason{text: blockName(written[k].Type) + " reads back as nothing"}
		}
	}
	if i == len(written) && j < len(back) && len(written) > 0 {
		unpaired[len(written)-1] = &unpairedReason{text: endOf(parent) + " reads back as " + blockName(back[j].Type)}
	}
	return pairs, unpaired
}

func resync(written, back []*Node, i, j int, ignore skip) (int, int, bool) {
	for distance := 1; distance <= 2*resyncWindow; distance++ {
		for di := range distance + 1 {
			dj := distance - di
			if di > resyncWindow || dj > resyncWindow || i+di >= len(written) || j+dj >= len(back) {
				continue
			}
			if readsAlike(written[i+di], back[j+dj], ignore) {
				return di, dj, true
			}
		}
	}
	return 0, 0, false
}

func attributeDrift(doc, back *Node) map[string]bool {
	drift := map[string]bool{}
	written := writtenChildren(doc)
	pairs, _ := alignChildren(doc.Type, written, back.Children, skip{all: true})
	for _, pair := range pairs {
		collectDrift(written[pair[0]], back.Children[pair[1]], drift)
	}
	delete(drift, "checked")
	return drift
}

func collectDrift(node, back *Node, drift map[string]bool) {
	for _, attribute := range attributeDifferences(node, back, skip{names: drift, pairing: true}) {
		drift[attribute.key] = true
	}
	children := back.Children
	if isTextblock(node.Type) {
		return
	}
	for index, child := range writtenChildren(node) {
		if index < len(children) {
			collectDrift(child, children[index], drift)
		}
	}
}

func readDifference(want, got *Node, ignore skip) string {
	if reason := differenceOf(want, got, ignore); reason != nil {
		return reason()
	}
	return ""
}

func readsAlike(want, got *Node, ignore skip) bool {
	return differenceOf(want, got, ignore) == nil
}

func differenceOf(want, got *Node, ignore skip) func() string {
	own := selfDifference(want, got, ignore)
	if own.kind != nil {
		return own.kind
	}
	var attribute func() string
	if len(own.attributes) > 0 {
		attribute = func() string { return own.attributes[0].reason(want) }
	}
	list := want.Type == "bullet_list" || want.Type == "ordered_list"
	if !list && attribute != nil {
		return attribute
	}
	if isTextblock(want.Type) {
		return own.text
	}
	written := writtenChildren(want)
	if !ignore.pairing && len(written) == 0 && holdsOnlyAnEmptyParagraph(got) {
		written = got.Children
	}
	for index := range max(len(written), len(got.Children)) {
		switch {
		case index >= len(written):
			return func() string {
				if list && got.Children[index].Type == "list_item" {
					return blockName(want.Type) + " beside another of its kind reads back as one list"
				}
				return endOf(want.Type) + " reads back as " + blockName(got.Children[index].Type)
			}
		case index >= len(got.Children):
			return func() string { return blockName(written[index].Type) + " reads back as nothing" }
		}
		if reason := differenceOf(written[index], got.Children[index], ignore); reason != nil {
			return reason
		}
	}
	return attribute
}

type attributeDifference struct {
	key          string
	wanted, read any
}

func (d attributeDifference) reason(want *Node) string {
	if want.Type == "list_item" && d.key == "checked" && d.read == nil {
		return "a task item reads back as a plain list item"
	}
	return fmt.Sprintf("%s reads back with %s %v, not %v", blockName(want.Type), d.key, orNone(d.read), orNone(d.wanted))
}

func orNone(value any) any {
	if value == nil {
		return "none"
	}
	return value
}

func attributeDifferences(want, got *Node, ignore skip) []attributeDifference {
	if ignore.all || attributesAlike(want, got) {
		return nil
	}
	wanted, read := writtenAttrs(want), tokenAttrs(got.Type, got.Attrs)
	keys := make([]string, 0, len(wanted))
	for key := range wanted {
		keys = append(keys, key)
	}
	for key := range read {
		if _, ok := wanted[key]; !ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var differ []attributeDifference
	for _, key := range keys {
		if !ignore.has(want.Type, key) && !(key == "spread" && writesOneBlockBesideUnwritten(want)) && !sameRawAttrValue(wanted[key], read[key]) {
			differ = append(differ, attributeDifference{key: key, wanted: wanted[key], read: read[key]})
		}
	}
	return differ
}

func attributesAlike(want, got *Node) bool {
	a, b := want.Attrs, got.Attrs
	cell, _ := a.Core.(TableCellAttrs)
	alignment, held := cell.Alignment.Get()
	return want.Type == got.Type && (!held || writesAlignment(alignment)) &&
		len(a.Block)+len(a.carried)+len(b.Block)+len(b.carried) == 0 && attrsEqualButBlockID(a, b)
}

func writesAlignment(alignment any) bool {
	return alignment == "left" || alignment == "center" || alignment == "right"
}

func writtenAttrs(node *Node) map[string]any {
	attrs := tokenAttrs(node.Type, node.Attrs)
	if (node.Type == "table_header" || node.Type == "table_cell") && !writesAlignment(attrs["alignment"]) {
		delete(attrs, "alignment")
	}
	return attrs
}

func inlineEqual(want, got []*Node) bool {
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		w, g := want[index], got[index]
		if w.Type != g.Type || w.Text != g.Text || !attributesAlike(w, g) && !sameRawAttrMap(tokenAttrs(w.Type, w.Attrs), tokenAttrs(g.Type, g.Attrs)) || !sameWrittenMarks(sortedMarks(w.Marks), sortedMarks(g.Marks)) || !inlineEqual(w.Children, g.Children) {
			return false
		}
	}
	return true
}

func sortedMarks(marks []Mark) []Mark {
	if len(marks) < 2 {
		return marks
	}
	sorted := slices.Clone(marks)
	sortMarks(sorted)
	return sorted
}
