package pmdoc

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
)

type skip struct {
	names map[string]bool
	all   bool
	text  bool
}

var shapeOnly = skip{all: true, text: true}

func (s skip) has(name string) bool { return s.all || s.names[name] }

type WrittenReadBack struct {
	Markdown string
	Tree     *Node
}

func ReadBack(doc *Node) (*Node, error) {
	written, err := readBackWritten(doc, maxSpanCells)
	return written.Tree, err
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

func readBack(doc *Node, spanCells int) (*Node, error) {
	written, err := readBackWritten(doc, spanCells)
	return written.Tree, err
}

func readBackWritten(doc *Node, spanCells int) (WrittenReadBack, error) {
	r, err := render(doc, spanCells)
	if err != nil {
		return WrittenReadBack{}, err
	}
	return readStored(doc, r.b.String())
}

func readStored(doc *Node, markdown string) (WrittenReadBack, error) {
	back, err := ParseRendering(markdown)
	return WrittenReadBack{Markdown: markdown, Tree: back}, renderedNesting(doc, err)
}

func readsBackAsWritten(doc, back *Node) bool {
	return readDifference(asWritten(doc), back, skip{}) == ""
}

func NewMisread(before, after *Node) (string, error) {
	found, err := newMisread(staleMisreadsOf(before, maxSpanCells), after, maxSpanCells)
	return found.reason, err
}

func newMisread(before func() (staleMisreads, error), after *Node, spanCells int) (misread, error) {
	backAfter, err := readBack(after, spanCells)
	if err != nil && !errors.Is(err, ErrSchema) {
		return misread{}, err
	}
	return misreadSince(after, backAfter, err, before)
}

func misreadSince(after, backAfter *Node, refused error, before func() (staleMisreads, error)) (misread, error) {
	written := asWritten(after)
	if refused == nil && readDifference(written, backAfter, skip{}) == "" {
		return misread{}, nil
	}
	stale, err := before()
	switch {
	case err != nil:
		return misread{}, err
	case stale.verdict.reason != "":
		return stale.verdict, nil
	case stale.unread:
		return misread{}, nil
	case refused != nil:
		return refusedMisread(refused), nil
	}
	for _, found := range misreads(written, backAfter, stale.drift) {
		if found.id == "" || !stale.known[sameMisread{found.id, found.differs}] {
			return found, nil
		}
	}
	return misread{}, nil
}

func refusedMisread(refused error) misread {
	return misread{kind: RefusalClass(refused), reason: refused.Error()}
}

type staleMisreads struct {
	verdict misread
	unread  bool
	drift   skip
	known   map[sameMisread]bool
}

func staleMisreadsOf(before *Node, spanCells int) func() (staleMisreads, error) {
	return sync.OnceValues(func() (staleMisreads, error) {
		backBefore, err := readBack(before, spanCells)
		switch {
		case err != nil && !errors.Is(err, ErrSchema):
			return staleMisreads{}, err
		case errors.Is(err, ErrTablePadding):
			return staleMisreads{verdict: refusedMisread(err)}, nil
		case err != nil:
			return staleMisreads{unread: true}, nil
		}
		return staleMisreadsFrom(before, backBefore), nil
	})
}

func staleMisreadsFrom(before, backBefore *Node) staleMisreads {
	previous := asWritten(before)
	stale := staleMisreads{drift: skip{names: attributeDrift(previous, backBefore)}, known: map[sameMisread]bool{}}
	for _, found := range misreads(previous, backBefore, stale.drift) {
		stale.known[sameMisread{found.id, found.differs}] = true
	}
	return stale
}

func documentMisread(doc *Node) (read WrittenReadBack, found misread, refused error, err error) {
	r, err := render(doc, maxSpanCells)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return WrittenReadBack{}, misread{}, err, nil
		}
		return WrittenReadBack{}, misread{}, nil, err
	}
	reading, refused, err := storedMisread(doc, r.b.String())
	return reading.read, reading.misread(), refused, err
}

type sameMisread struct{ id, differs string }

func RefuseMisreadWrite(before, after *Node) error {
	misread, err := newMisread(staleMisreadsOf(before, 0), after, 0)
	return refuseMisread(misread, nil, err)
}

func RefuseMisreadDocument(doc *Node) error {
	_, misread, refused, err := documentMisread(doc)
	return refuseMisread(misread, refused, err)
}

var ErrRenderingRefused = errors.New("the markdown the document would be stored as cannot be read back")

var ErrMisreadRendering = fmt.Errorf("%w: the markdown the document would be stored as reads back otherwise", ErrSchema)

func refuseMisread(found misread, refused, err error) error {
	switch {
	case err != nil:
		return err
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
	spreadAlone               bool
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
	switch {
	case own.kind != "":
		kind := want.Type + " as " + got.Type
		add(want.ID(), kind, kind, own.kind)
		return
	case own.attribute != "":
		*found = append(*found, misread{
			id:          want.ID(),
			differs:     want.Type + " " + own.attribute,
			kind:        want.Type + " " + own.attributeKey,
			reason:      own.attribute,
			spreadAlone: own.attributeKey == "spread" && !differsBeside(want, got, ignore, "spread"),
		})
	}
	if isTextblock(want.Type) {
		if own.text != "" {
			add(want.ID(), want.Type+" text "+own.textDiffers, want.Type+" text", own.text)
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
		add(child.ID(), kind, kind, unpaired[index])
	}
}

func pairChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]string) {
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
	kind, attribute, attributeKey, text, textDiffers string
}

func selfDifference(want, got *Node, ignore skip) ownDifference {
	if want.Type != got.Type {
		return ownDifference{kind: blockName(want.Type) + " reads back as " + blockName(got.Type)}
	}
	own := ownDifference{}
	own.attribute, own.attributeKey = attributeReason(want, got, ignore)
	if isTextblock(want.Type) && !ignore.text && !inlineEqual(want.Children, got.Children) {
		wanted, read := TextContent(want), TextContent(got)
		marks := ""
		if wanted == read {
			marks = markDifference(want.Children, got.Children)
		}
		if marks != "" {
			own.text, own.textDiffers = blockName(want.Type)+" reads back "+marks, marks
		} else {
			own.text = fmt.Sprintf("%s reads back holding %q, not %q", blockName(want.Type), read, wanted)
			own.textDiffers = differingSpan(wanted, read)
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

func markDifference(want, got []*Node) string {
	i, wantEnd := nextTextNode(want, 0, 0)
	j, gotEnd := nextTextNode(got, 0, 0)
	for i < len(want) && j < len(got) {
		gained, gains := firstMarkOutside(got[j].Marks, want[i].Marks)
		lost, loses := firstMarkOutside(want[i].Marks, got[j].Marks)
		switch {
		case gains && loses && gained.Type == "link" && lost.Type == "link":
			return fmt.Sprintf("linking %q to %s, not %s", markedRun(got, j, gained), namedLinkTarget(gained), namedLinkTarget(lost))
		case gains && (!loses || renderMarkRank(gained.Type) <= renderMarkRank(lost.Type)):
			return fmt.Sprintf("with %s on %q", markNoun(gained.Type, true), markedRun(got, j, gained))
		case loses:
			return fmt.Sprintf("without %s on %q", markNoun(lost.Type, false), markedRun(want, i, lost))
		}
		end := min(wantEnd, gotEnd)
		if wantEnd == end {
			i, wantEnd = nextTextNode(want, i+1, wantEnd)
		}
		if gotEnd == end {
			j, gotEnd = nextTextNode(got, j+1, gotEnd)
		}
	}
	return ""
}

func nextTextNode(nodes []*Node, index, from int) (int, int) {
	for ; index < len(nodes); index++ {
		if length := len(TextContent(nodes[index])); length > 0 {
			return index, from + length
		}
	}
	return index, from
}

func firstMarkOutside(marks, others []Mark) (Mark, bool) {
	first, found := Mark{}, false
	for _, mark := range marks {
		if !holdsWrittenMark(others, mark) && (!found || renderMarkRank(mark.Type) < renderMarkRank(first.Type)) {
			first, found = mark, true
		}
	}
	return first, found
}

func holdsWrittenMark(marks []Mark, mark Mark) bool {
	return slices.ContainsFunc(marks, func(other Mark) bool { return sameWrittenMark(other, mark) })
}

func markedRun(nodes []*Node, index int, mark Mark) string {
	from, to := index, index+1
	for from > 0 && holdsWrittenMark(nodes[from-1].Marks, mark) {
		from--
	}
	for to < len(nodes) && holdsWrittenMark(nodes[to].Marks, mark) {
		to++
	}
	var run strings.Builder
	for _, node := range nodes[from:to] {
		run.WriteString(TextContent(node))
	}
	return run.String()
}

func markNoun(markType string, gained bool) string {
	switch markType {
	case "link":
		if gained {
			return "a link"
		}
		return "the link"
	case "strong":
		return "bold"
	case "strike_through":
		return "strikethrough"
	case "inlineCode":
		return "code"
	}
	return markType
}

func namedLinkTarget(link Mark) string {
	attrs := attrsOf[LinkAttrs](link.Attrs.Core)
	target := fmt.Sprintf("%q", attrs.Href.Value())
	if title, ok := attrs.Title.Get(); ok {
		target += fmt.Sprintf(" titled %q", title)
	}
	return target
}

func AgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	for index := first; index <= last; index++ {
		out.Children[index] = cloneNode(doc.Children[index])
	}
	if halves {
		kept := make([]*Node, 0, len(out.Children))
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
			kept = append(kept, child)
		}
		out.Children = kept
		last -= dropped
	}
	back, err := ReadBack(out)
	if err != nil {
		return out
	}
	held := map[string]*Node{}
	Walk(before, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = node
		}
		return true
	})
	stale, known := staleSpreads(before)
	spreadDifferences(out, back, first, last, func(node, read *Node) {
		id := node.ID()
		if previous, ok := held[id]; ok && previous.Equal(node) && (!known || stale[id]) {
			return
		}
		setListSpread(node, listSpread(read))
	})
	return out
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
	written := make([]*Node, 0, len(node.Children))
	for index, child := range node.Children {
		readFirst := fills && index == 0 && len(node.Children) > 1 && node.Children[1].Type != "paragraph"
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

func alignBlocks(doc, back *Node, ignore skip) ([][2]int, map[int]string) {
	indexes := writtenIndexes(doc)
	pairs, unpaired := alignChildren(doc.Type, writtenChildren(doc), back.Children, ignore)
	misread := make(map[int]string, len(unpaired))
	for index, reason := range unpaired {
		misread[indexes[index]] = reason
	}
	return pairs, misread
}

func alignChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]string) {
	var pairs [][2]int
	misread := map[int]string{}
	i, j := 0, 0
	for i < len(written) && j < len(back) {
		reason := readDifference(written[i], back[j], ignore)
		if reason == "" {
			pairs = append(pairs, [2]int{i, j})
			i, j = i+1, j+1
			continue
		}
		di, dj, found := resync(written, back, i, j, ignore)
		if !found {
			break
		}
		if di == 0 {
			misread[max(i-1, 0)] = reason
		}
		for k := i; k < i+di; k++ {
			misread[k] = reason
		}
		i, j = i+di, j+dj
	}
	for k := i; k < len(written); k++ {
		reason := blockName(written[k].Type) + " reads back as nothing"
		if j < len(back) {
			reason = readDifference(written[k], back[j], ignore)
		}
		misread[k] = reason
	}
	if i == len(written) && j < len(back) && len(written) > 0 {
		misread[len(written)-1] = endOf(parent) + " reads back as " + blockName(back[j].Type)
	}
	return pairs, misread
}

func resync(written, back []*Node, i, j int, ignore skip) (int, int, bool) {
	for distance := 1; distance <= 2*resyncWindow; distance++ {
		for di := range distance + 1 {
			dj := distance - di
			if di > resyncWindow || dj > resyncWindow || i+di >= len(written) || j+dj >= len(back) {
				continue
			}
			if readDifference(written[i+di], back[j+dj], ignore) == "" {
				return di, dj, true
			}
		}
	}
	return 0, 0, false
}

func attributeDrift(doc, back *Node) map[string]bool {
	drift := map[string]bool{}
	pairs, _ := alignBlocks(doc, back, skip{all: true})
	written := writtenChildren(doc)
	for _, pair := range pairs {
		collectDrift(written[pair[0]], back.Children[pair[1]], drift)
	}
	delete(drift, "checked")
	return drift
}

func collectDrift(node, back *Node, drift map[string]bool) {
	for {
		key, _, _, differs := attributeDifference(node, back, skip{names: drift})
		if !differs {
			break
		}
		drift[key] = true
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
	own := selfDifference(want, got, ignore)
	if own.kind != "" {
		return own.kind
	}
	list := want.Type == "bullet_list" || want.Type == "ordered_list"
	if !list && own.attribute != "" {
		return own.attribute
	}
	if isTextblock(want.Type) {
		return own.text
	}
	written := writtenChildren(want)
	for index := range max(len(written), len(got.Children)) {
		switch {
		case index >= len(written):
			if list && got.Children[index].Type == "list_item" {
				return blockName(want.Type) + " beside another of its kind reads back as one list"
			}
			return endOf(want.Type) + " reads back as " + blockName(got.Children[index].Type)
		case index >= len(got.Children):
			return blockName(written[index].Type) + " reads back as nothing"
		}
		if reason := readDifference(written[index], got.Children[index], ignore); reason != "" {
			return reason
		}
	}
	return own.attribute
}

func attributeReason(want, got *Node, ignore skip) (reason, key string) {
	key, wanted, read, differs := attributeDifference(want, got, ignore)
	switch {
	case !differs:
		return "", ""
	case want.Type == "list_item" && key == "checked" && read == nil:
		return "a task item reads back as a plain list item", key
	default:
		return fmt.Sprintf("%s reads back with %s %v, not %v", blockName(want.Type), key, orNone(read), orNone(wanted)), key
	}
}

func orNone(value any) any {
	if value == nil {
		return "none"
	}
	return value
}

func attributeDifference(want, got *Node, ignore skip) (string, any, any, bool) {
	if ignore.all {
		return "", nil, nil, false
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
	for _, key := range keys {
		if !ignore.has(key) && !sameRawAttrValue(wanted[key], read[key]) {
			return key, wanted[key], read[key], true
		}
	}
	return "", nil, nil, false
}

func differsBeside(want, got *Node, ignore skip, name string) bool {
	names := map[string]bool{name: true}
	maps.Copy(names, ignore.names)
	_, _, _, differs := attributeDifference(want, got, skip{all: ignore.all, names: names})
	return differs
}

func writtenAttrs(node *Node) map[string]any {
	attrs := tokenAttrs(node.Type, node.Attrs)
	if node.Type == "table_header" || node.Type == "table_cell" {
		switch attrs["alignment"] {
		case "left", "center", "right":
		default:
			delete(attrs, "alignment")
		}
	}
	return attrs
}

func inlineEqual(want, got []*Node) bool {
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		w, g := want[index], got[index]
		if w.Type != g.Type || w.Text != g.Text || !sameRawAttrMap(tokenAttrs(w.Type, w.Attrs), tokenAttrs(g.Type, g.Attrs)) || !sameWrittenMarks(sortedMarks(w.Marks), sortedMarks(g.Marks)) || !inlineEqual(w.Children, g.Children) {
			return false
		}
	}
	return true
}

func sortedMarks(marks []Mark) []Mark {
	sorted := slices.Clone(marks)
	sortMarks(sorted)
	return sorted
}
