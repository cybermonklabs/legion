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

// RenderingOf is stored read back and rendered again. It renders unsearched (RenderUnsearched),
// each node at the rung stored wrote it at: its callers compare stored texts outside any spelling's
// place, where no search may run.
func RenderingOf(stored string) (rendering string, read bool, err error) {
	tree, err := ParseRendering(stored)
	if err != nil {
		return "", false, err
	}
	rendering, _, err = RenderUnsearched(tree)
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

// readBackWritten is what doc's rendering reads back as, its tables' spans adding at most spanCells
// cells, with the markdown it read back, so a caller that stores that markdown shares this reading
// of it.
func readBackWritten(doc *Node, spanCells int) (WrittenReadBack, error) {
	return readBackWrittenIn(doc, spanCells, nil)
}

// readBackWrittenIn is readBackWritten making its search through q (searcher).
func readBackWrittenIn(doc *Node, spanCells int, q *searcher) (WrittenReadBack, error) {
	r, err := renderIn(doc, spanCells, q)
	if err != nil {
		return WrittenReadBack{}, err
	}
	return readStoredIn(doc, r.b.String(), q)
}

// readStoredIn is what markdown, the text a write stores as doc, reads back as, read through q's
// memo, which every read of the same bytes in the write shares (writeMemo.read).
func readStoredIn(doc *Node, markdown string, q *searcher) (WrittenReadBack, error) {
	back, err := q.reads().parseRendering(markdown)
	return WrittenReadBack{Markdown: markdown, Tree: back}, renderedNesting(doc, err)
}

func NewMisread(before, after *Node) (string, error) {
	found, err := newMisread(before, after, maxSpanCells)
	return found.reason, err
}

func newMisread(before, after *Node, spanCells int) (misread, error) {
	return newMisreadIn(before, after, spanCells, nil)
}

// newMisreadIn is newMisread making its searches through q (searcher). A block of after that a
// stop at q's work bound or deadline left in its nearest spelling is not judged (searcher.cut): the
// write's spelling stores it with that loss.
func newMisreadIn(before, after *Node, spanCells int, q *searcher) (misread, error) {
	readAfter, err := readBackWrittenIn(after, spanCells, q)
	if err != nil && !errors.Is(err, ErrSchema) {
		return misread{}, err
	}
	backAfter := readAfter.Tree
	written := asWritten(after)
	if err == nil && readDifference(written, backAfter, skip{}) == "" {
		return misread{}, nil
	}
	cut := q.cut(after, spanCells)
	readBefore, beforeErr := readBackWrittenIn(before, spanCells, q)
	if beforeErr != nil && !errors.Is(beforeErr, ErrSchema) {
		return misread{}, beforeErr
	}
	backBefore := readBefore.Tree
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
		if cut[found.id] {
			continue
		}
		if found.id == "" || !known[sameMisread{found.id, found.differs}] {
			return found, nil
		}
	}
	return misread{}, nil
}

func refusedMisread(refused error) misread {
	return misread{kind: RefusalClass(refused), reason: refused.Error()}
}

func documentMisread(doc *Node) (read WrittenReadBack, found misread, refused error, err error) {
	return documentMisreadIn(doc, nil)
}

// documentMisreadIn is documentMisread making its search through q (searcher). A block that a stop
// at q's work bound or deadline left in its nearest spelling is not judged (searcher.cut): the
// write's spelling stores it with that loss.
func documentMisreadIn(doc *Node, q *searcher) (read WrittenReadBack, found misread, refused error, err error) {
	r, err := renderIn(doc, maxSpanCells, q)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return WrittenReadBack{}, misread{}, err, nil
		}
		return WrittenReadBack{}, misread{}, nil, err
	}
	reading, refused, err := storedMisreadIn(doc, r.b.String(), q)
	return reading.read, reading.setAside(q.cut(doc, maxSpanCells)).misread(), refused, err
}

type sameMisread struct{ id, differs string }

func RefuseMisreadDocument(doc *Node) error {
	_, misread, refused, err := documentMisread(doc)
	return refuseMisread(misread, refused, err)
}

// RefuseMisreadWrite refuses a write into a document; see RefuseMisreadDocument. It reads both
// documents back as renderSpanlessIn writes them. An insert checks its write with it once for each
// operation of a batch, and a batch holds as many as a request carries, where a budget of span
// cells for each read-back would let one batch spend two for every operation. An insert of blocks
// writes markdown, which carries no span, between blocks no table holds - the document's, a typed
// block's, a list item's, a blockquote's or a list's children (ValidDocument.BlockBoundary,
// ValidDocument.ListBoundary) - so it changes no table, and every table reads back the same way
// before and after it under the same block ids: a table that reads back otherwise does so in
// both, and NewMisread's filter of misreads before already held, which keys on the block id, sets
// it aside either way. A row insert changes the one table it writes rows into, and its rows carry
// no span either (InsertTableRows), so only that table can read back otherwise for the first
// time. Spanless, a render writes no more than the cells the tables hold, and its parse pads the
// rows a span leaves short on the read-back's own budget (ParseRendering).
func RefuseMisreadWrite(before, after *Node) error {
	misread, err := newMisread(before, after, 0)
	return refuseMisread(misread, nil, err)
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

// misreads lists the blocks under want, a block as written, that read back otherwise in got, in
// document order (walkMisreads).
func misreads(want, got *Node, ignore skip) []misread {
	var found []misread
	add := func(id, differs, kind, reason string) {
		found = append(found, misread{id: id, differs: differs, kind: kind, reason: reason})
	}
	walkMisreads(want, got, ignore, func(_ []int, want, got *Node, own ownDifference, unpaired string) {
		switch {
		case got == nil:
			kind := want.Type + " unpaired"
			add(want.ID(), kind, kind, unpaired)
			return
		case own.kind != "":
			kind := want.Type + " as " + got.Type
			add(want.ID(), kind, kind, own.kind)
			return
		case own.attribute != "":
			found = append(found, misread{
				id:          want.ID(),
				differs:     want.Type + " " + own.attribute,
				kind:        want.Type + " " + own.attributeKey,
				reason:      own.attribute,
				spreadAlone: own.attributeKey == "spread" && !differsBeside(want, got, ignore, "spread"),
			})
		}
		if own.text != "" {
			add(want.ID(), want.Type+" text "+own.textDiffers, want.Type+" text", own.text)
		}
	})
	return found
}

// walkMisreads calls visit with each block under want, a block as written, that reads back
// otherwise in got, in document order and each as far down as the two still pair: children pair
// one to one when both hold as many, and otherwise as alignChildren pairs them. It gives the
// block's path of child indexes from want, which visit copies to keep, the block as written, the
// block it reads back as with how the two differ (selfDifference), or nil and why for a child
// pairChildren pairs with nothing. Under a block whose kind differs, and inside a textblock, it
// looks no further.
func walkMisreads(want, got *Node, ignore skip, visit func(path []int, want, got *Node, own ownDifference, unpaired string)) {
	var path []int
	var walk func(want, got *Node)
	walk = func(want, got *Node) {
		own := selfDifference(want, got, ignore)
		textblock := isTextblock(want.Type)
		if own.kind != "" || own.attribute != "" || textblock && own.text != "" {
			visit(path, want, got, own, "")
		}
		if own.kind != "" || textblock {
			return
		}
		written := writtenChildren(want)
		pairs, unpaired := pairChildren(want.Type, written, got.Children, ignore)
		var positions []int
		if len(written) != len(want.Children) {
			positions = make([]int, len(written))
			for at, original := 0, 0; at < len(written); original++ {
				if want.Children[original] == written[at] {
					positions[at] = original
					at++
				}
			}
		}
		position := func(index int) int {
			if positions != nil {
				return positions[index]
			}
			return index
		}
		for _, pair := range pairs {
			path = append(path, position(pair[0]))
			walk(written[pair[0]], got.Children[pair[1]])
			path = path[:len(path)-1]
		}
		for _, index := range slices.Sorted(maps.Keys(unpaired)) {
			path = append(path, position(index))
			visit(path, written[index], nil, ownDifference{}, unpaired[index])
			path = path[:len(path)-1]
		}
	}
	walk(want, got)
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
		own.text = fmt.Sprintf("%s reads back holding %q, not %q", blockName(want.Type), read, wanted)
		own.textDiffers = differingSpan(wanted, read)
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

func AgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	out, _ := agreeWithReadBackIn(before, doc, first, last, halves, nil)
	return out
}

// agreeWithReadBackIn is AgreeWithReadBack making its searches through q (searcher): a lookup-only
// view's *NeedsSpelling is its error, and any other failure of a read-back leaves the spreads as
// AgreeWithReadBack leaves them.
func agreeWithReadBackIn(before, doc *Node, first, last int, halves bool, q *searcher) (*Node, error) {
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
	read, err := readBackWrittenIn(out, maxSpanCells, q)
	if need := (*NeedsSpelling)(nil); errors.As(err, &need) {
		return nil, err
	}
	if err != nil {
		return out, nil
	}
	held := map[string]*Node{}
	Walk(before, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = node
		}
		return true
	})
	stale, known, err := staleSpreadsIn(before, q)
	if err != nil {
		return nil, err
	}
	spreadDifferences(out, read.Tree, first, last, func(node, read *Node) {
		id := node.ID()
		if previous, ok := held[id]; ok && previous.Equal(node) && (!known || stale[id]) {
			return
		}
		setListSpread(node, listSpread(read))
	})
	return out, nil
}

// staleSpreadsIn is the block ids of before's lists and list items whose spread already read back
// otherwise (spreadIDs), and whether before read back, its search made through q (searcher), with a
// lookup-only view's *NeedsSpelling as its error.
func staleSpreadsIn(before *Node, q *searcher) (map[string]bool, bool, error) {
	read, err := readBackWrittenIn(before, maxSpanCells, q)
	if need := (*NeedsSpelling)(nil); errors.As(err, &need) {
		return nil, false, err
	}
	if err != nil {
		return nil, false, nil
	}
	return spreadIDs(before, read.Tree), true, nil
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
