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
	return CurrentSchemaContext().ReadBack(doc)
}

// ReadBack reads a document's rendering under this captured context.
func (c SchemaContext) ReadBack(doc *Node) (*Node, error) {
	if c.manifest == nil {
		return nil, fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	written, err := c.manifest.readBackWritten(doc, maxSpanCells)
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
	again, _, err := fragmentRenderingOf(stored)
	if err != nil {
		return false
	}
	if SameRendering(again, rendering) {
		return true
	}
	renderingAgain, _, err := fragmentRenderingOf(rendering)
	return err == nil && SameRendering(again, renderingAgain)
}

func fragmentRenderingOf(stored string) (rendering string, read bool, err error) {
	tree, err := ParseRendering(stored)
	if err != nil {
		return "", false, err
	}
	r, err := renderBlockAlone(tree, maxSpanCells)
	if err != nil {
		return "", true, err
	}
	return r.b.String(), true, nil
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
	return active.Load().readBackWritten(doc, spanCells)
}

func (m *compiledManifest) readBackWritten(doc *Node, spanCells int) (WrittenReadBack, error) {
	return m.readBackWrittenCounting(doc, spanCells, nil)
}

func (m *compiledManifest) readBackWrittenCounting(doc *Node, spanCells int, count WholeRenderCount) (WrittenReadBack, error) {
	r, err := m.renderDocumentCounting(count, doc, spanCells, true, false)
	if err != nil {
		return WrittenReadBack{}, err
	}
	return m.readStored(doc, r.b.String())
}

func readStored(doc *Node, markdown string) (WrittenReadBack, error) {
	return active.Load().readStored(doc, markdown)
}

func (m *compiledManifest) readStored(doc *Node, markdown string) (WrittenReadBack, error) {
	back, err := (SchemaContext{manifest: m}).ParseRendering(markdown)
	return WrittenReadBack{Markdown: markdown, Tree: back}, renderedNesting(doc, err)
}

func NewMisread(before, after *Node) (string, error) {
	return CurrentSchemaContext().NewMisread(before, after)
}

// NewMisread describes a new read-back difference under this captured context.
func (c SchemaContext) NewMisread(before, after *Node) (string, error) {
	return c.NewMisreadCounting(before, after, nil)
}

// NewMisreadCounting is NewMisread telling count of each whole render it makes.
func (c SchemaContext) NewMisreadCounting(before, after *Node, count WholeRenderCount) (string, error) {
	if c.manifest == nil {
		return "", fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	found, err := c.manifest.newMisread(before, after, maxSpanCells, count)
	return found.reason, err
}

func (m *compiledManifest) newMisread(before, after *Node, spanCells int, count WholeRenderCount) (misread, error) {
	backAfter, err := m.readBackWrittenCounting(after, spanCells, count)
	if err != nil && !errors.Is(err, ErrSchema) {
		return misread{}, err
	}
	written := asWritten(after)
	if err == nil && m.readDifference(written, backAfter.Tree, skip{}) == "" {
		return misread{}, nil
	}
	backBefore, beforeErr := m.readBackWrittenCounting(before, spanCells, count)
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
	drift := skip{names: m.attributeDrift(previous, backBefore.Tree)}
	known := map[sameMisread]bool{}
	for _, stale := range m.misreads(previous, backBefore.Tree, drift) {
		known[sameMisread{stale.id, stale.differs}] = true
	}
	for _, found := range m.misreads(written, backAfter.Tree, drift) {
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
	return active.Load().documentMisread(doc, nil)
}

func (m *compiledManifest) documentMisread(doc *Node, count WholeRenderCount) (read WrittenReadBack, found misread, refused error, err error) {
	r, err := m.renderDocumentCounting(count, doc, maxSpanCells, true, false)
	if err != nil {
		if errors.Is(err, ErrSchema) {
			return WrittenReadBack{}, misread{}, err, nil
		}
		return WrittenReadBack{}, misread{}, nil, err
	}
	reading, refused, err := m.storedMisread(doc, r.b.String())
	return reading.read, reading.misread(), refused, err
}

type sameMisread struct{ id, differs string }

func RefuseMisreadDocument(doc *Node) error {
	_, misread, refused, err := documentMisread(doc)
	return refuseMisread(misread, refused, err)
}

func RefuseMisreadWrite(before, after *Node) error {
	return CurrentSchemaContext().RefuseMisreadWrite(before, after)
}

// RefuseMisreadWrite compares a write under this captured context.
func (c SchemaContext) RefuseMisreadWrite(before, after *Node) error {
	return c.RefuseMisreadWriteCounting(before, after, nil)
}

// RefuseMisreadWriteCounting is RefuseMisreadWrite telling count of each whole render it makes.
func (c SchemaContext) RefuseMisreadWriteCounting(before, after *Node, count WholeRenderCount) error {
	if c.manifest == nil {
		return fmt.Errorf("%w: schema context is missing", ErrSchema)
	}
	observeWholeReadBack()
	misread, err := c.manifest.newMisread(before, after, 0, count)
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

func misreads(want, got *Node, ignore skip) []misread {
	return active.Load().misreads(want, got, ignore)
}

func (m *compiledManifest) misreads(want, got *Node, ignore skip) []misread {
	var found []misread
	m.collectMisreads(want, got, ignore, &found)
	return found
}

func collectMisreads(want, got *Node, ignore skip, found *[]misread) {
	active.Load().collectMisreads(want, got, ignore, found)
}

func (m *compiledManifest) collectMisreads(want, got *Node, ignore skip, found *[]misread) {
	add := func(id, differs, kind, reason string) {
		*found = append(*found, misread{id: id, differs: differs, kind: kind, reason: reason})
	}
	own := m.selfDifference(want, got, ignore)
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
			spreadAlone: own.attributeKey == "spread" && !m.differsBeside(want, got, ignore, "spread"),
		})
	}
	if isTextblock(want.Type) {
		if own.text != "" {
			add(want.ID(), want.Type+" text "+own.textDiffers, want.Type+" text", own.text)
		}
		return
	}
	written := m.writtenChildren(want)
	pairs, unpaired := m.pairChildren(want.Type, written, got.Children, ignore)
	for _, pair := range pairs {
		m.collectMisreads(written[pair[0]], got.Children[pair[1]], ignore, found)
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
	return active.Load().pairChildren(parent, written, back, ignore)
}

func (m *compiledManifest) pairChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]string) {
	if len(written) != len(back) {
		return m.alignChildren(parent, written, back, ignore)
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

func (m *compiledManifest) selfDifference(want, got *Node, ignore skip) ownDifference {
	if want.Type != got.Type {
		return ownDifference{kind: blockName(want.Type) + " reads back as " + blockName(got.Type)}
	}
	own := ownDifference{}
	own.attribute, own.attributeKey = m.attributeReason(want, got, ignore)
	if isTextblock(want.Type) && !ignore.text && !m.inlineEqual(want.Children, got.Children) {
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
	return active.Load().agreeWithReadBack(before, doc, first, last, halves, nil)
}

func (c SchemaContext) AgreeWithReadBack(before, doc *Node, first, last int, halves bool) *Node {
	return c.AgreeWithReadBackCounting(before, doc, first, last, halves, nil)
}

// AgreeWithReadBackCounting is AgreeWithReadBack telling count of each whole render it makes.
func (c SchemaContext) AgreeWithReadBackCounting(before, doc *Node, first, last int, halves bool, count WholeRenderCount) *Node {
	return c.manifest.agreeWithReadBack(before, doc, first, last, halves, count)
}

func (m *compiledManifest) agreeWithReadBack(before, doc *Node, first, last int, halves bool, count WholeRenderCount) *Node {
	out := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
	if halves {
		for index := first; index <= last; index++ {
			if doc.Children[index].Unfilled() {
				continue
			}
			out.Children[index] = cloneNode(doc.Children[index])
		}
		kept := make([]*Node, 0, len(out.Children))
		written := m.writtenChildren(out)
		dropped := 0
		for index, child := range out.Children {
			changed := index >= first && index <= last && !child.Unfilled()
			if changed {
				m.dropUnwrittenHalves(child)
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
	writtenBack, err := m.readBackWrittenCounting(out, maxSpanCells, count)
	if err != nil {
		return out
	}
	back := writtenBack.Tree
	held := map[string]*Node{}
	Walk(before, func(node *Node) bool {
		if id := node.ID(); id != "" {
			held[id] = node
		}
		return true
	})
	stale, known := m.staleSpreads(before, count)
	var spreads map[*Node]Attr[bool]
	m.spreadDifferences(out, back, first, last, func(node, read *Node) {
		id := node.ID()
		if previous, ok := held[id]; ok && previous.Equal(node) && (!known || stale[id]) {
			return
		}
		if halves {
			setListSpread(node, listSpread(read))
			return
		}
		if spreads == nil {
			spreads = map[*Node]Attr[bool]{}
		}
		spreads[node] = listSpread(read)
	})
	for index := first; index <= last && len(spreads) > 0; index++ {
		block := out.Children[index]
		if block.Unfilled() || !holdsAnyNode(block, spreads) {
			continue
		}
		copied := cloneNode(block)
		setSpreadsIn(block, copied, spreads)
		out.Children[index] = copied
	}
	return out
}

// holdsAnyNode reports whether block, or a node under it, is a key of nodes.
func holdsAnyNode(block *Node, nodes map[*Node]Attr[bool]) bool {
	found := false
	Walk(block, func(node *Node) bool {
		_, found = nodes[node]
		return !found
	})
	return found
}

// setSpreadsIn gives each list and list item of copied, a copy of original (cloneNode), the
// spread spreads holds for the node of original it copies.
func setSpreadsIn(original, copied *Node, spreads map[*Node]Attr[bool]) {
	if spread, held := spreads[original]; held {
		setListSpread(copied, spread)
	}
	for index, child := range original.Children {
		setSpreadsIn(child, copied.Children[index], spreads)
	}
}

func staleSpreads(before *Node) (map[string]bool, bool) {
	return active.Load().staleSpreads(before, nil)
}

func (m *compiledManifest) staleSpreads(before *Node, count WholeRenderCount) (map[string]bool, bool) {
	written, err := m.readBackWrittenCounting(before, maxSpanCells, count)
	if err != nil {
		return nil, false
	}
	return m.spreadIDs(before, written.Tree), true
}

func spreadIDs(doc, back *Node) map[string]bool {
	return active.Load().spreadIDs(doc, back)
}

func (m *compiledManifest) spreadIDs(doc, back *Node) map[string]bool {
	ids := map[string]bool{}
	m.spreadDifferences(doc, back, 0, len(doc.Children)-1, func(node, _ *Node) {
		ids[node.ID()] = true
	})
	return ids
}

func spreadDifferences(doc, back *Node, first, last int, visit func(node, read *Node)) {
	active.Load().spreadDifferences(doc, back, first, last, visit)
}

func (m *compiledManifest) spreadDifferences(doc, back *Node, first, last int, visit func(node, read *Node)) {
	pairs, _ := m.pairChildren("doc", m.writtenChildren(StripAnchorMarks(doc)), back.Children, spreadAside)
	writtenIndex := m.writtenIndexes(doc)
	for _, pair := range pairs {
		if index := writtenIndex[pair[0]]; index >= first && index <= last {
			m.blockSpreadDifferences(doc.Children[index], back.Children[pair[1]], visit)
		}
	}
}

var spreadAside = skip{names: map[string]bool{"spread": true}}

func dropUnwrittenHalves(node *Node) {
	active.Load().dropUnwrittenHalves(node)
}

func (m *compiledManifest) dropUnwrittenHalves(node *Node) {
	if isTextblock(node.Type) {
		return
	}
	written := m.writtenChildren(node)
	kept := node.Children[:0]
	for _, child := range node.Children {
		if !slices.Contains(written, child) && child.ID() == "" {
			continue
		}
		m.dropUnwrittenHalves(child)
		kept = append(kept, child)
	}
	node.Children = kept
}

func blockSpreadDifferences(node, back *Node, visit func(node, read *Node)) {
	active.Load().blockSpreadDifferences(node, back, visit)
}

func (m *compiledManifest) blockSpreadDifferences(node, back *Node, visit func(node, read *Node)) {
	m.blockDerivedDifferences(node, back, func(node, read *Node, name string) {
		if name == "spread" {
			visit(node, read)
		}
	})
}

func writtenChildren(node *Node) []*Node {
	return active.Load().writtenChildren(node)
}

func (m *compiledManifest) writtenChildren(node *Node) []*Node {
	only := len(node.Children) == 1
	fills := node.Type == "list_item" || m.opensWithAParagraph(node.Type)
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
	return active.Load().writtenIndexes(doc)
}

func (m *compiledManifest) writtenIndexes(doc *Node) []int {
	written := m.writtenChildren(doc)
	indexes := make([]int, 0, len(written))
	for index, child := range doc.Children {
		if slices.Contains(written, child) {
			indexes = append(indexes, index)
		}
	}
	return indexes
}

const resyncWindow = 8

func (m *compiledManifest) alignBlocks(doc, back *Node, ignore skip) ([][2]int, map[int]string) {
	indexes := m.writtenIndexes(doc)
	pairs, unpaired := m.alignChildren(doc.Type, m.writtenChildren(doc), back.Children, ignore)
	misread := make(map[int]string, len(unpaired))
	for index, reason := range unpaired {
		misread[indexes[index]] = reason
	}
	return pairs, misread
}

func alignChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]string) {
	return active.Load().alignChildren(parent, written, back, ignore)
}

func (m *compiledManifest) alignChildren(parent string, written, back []*Node, ignore skip) ([][2]int, map[int]string) {
	var pairs [][2]int
	misread := map[int]string{}
	i, j := 0, 0
	for i < len(written) && j < len(back) {
		reason := m.readDifference(written[i], back[j], ignore)
		if reason == "" {
			pairs = append(pairs, [2]int{i, j})
			i, j = i+1, j+1
			continue
		}
		di, dj, found := resync(written, back, i, j, func(a, b *Node) bool { return m.readDifference(a, b, ignore) == "" })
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
			reason = m.readDifference(written[k], back[j], ignore)
		}
		misread[k] = reason
	}
	if i == len(written) && j < len(back) && len(written) > 0 {
		misread[len(written)-1] = endOf(parent) + " reads back as " + blockName(back[j].Type)
	}
	return pairs, misread
}

// resync is the nearest offsets past written[i] and back[j], each at most resyncWindow, whose
// blocks are the same by same, nearer by their summed distance and, at one distance, with fewer
// written blocks skipped: where alignChildren and fingerprintAlignment pick up after a mismatch.
func resync[T any](written, back []T, i, j int, same func(a, b T) bool) (int, int, bool) {
	for distance := 1; distance <= 2*resyncWindow; distance++ {
		for di := range distance + 1 {
			dj := distance - di
			if di > resyncWindow || dj > resyncWindow || i+di >= len(written) || j+dj >= len(back) {
				continue
			}
			if same(written[i+di], back[j+dj]) {
				return di, dj, true
			}
		}
	}
	return 0, 0, false
}

func (m *compiledManifest) attributeDrift(doc, back *Node) map[string]bool {
	drift := map[string]bool{}
	pairs, _ := m.alignBlocks(doc, back, skip{all: true})
	written := m.writtenChildren(doc)
	for _, pair := range pairs {
		m.collectDrift(written[pair[0]], back.Children[pair[1]], drift)
	}
	delete(drift, "checked")
	return drift
}

func (m *compiledManifest) collectDrift(node, back *Node, drift map[string]bool) {
	for {
		key, _, _, differs := m.attributeDifference(node, back, skip{names: drift})
		if !differs {
			break
		}
		drift[key] = true
	}
	children := back.Children
	if isTextblock(node.Type) {
		return
	}
	for index, child := range m.writtenChildren(node) {
		if index < len(children) {
			m.collectDrift(child, children[index], drift)
		}
	}
}

func readDifference(want, got *Node, ignore skip) string {
	return active.Load().readDifference(want, got, ignore)
}

func (m *compiledManifest) readDifference(want, got *Node, ignore skip) string {
	own := m.selfDifference(want, got, ignore)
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
	written := m.writtenChildren(want)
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
		if reason := m.readDifference(written[index], got.Children[index], ignore); reason != "" {
			return reason
		}
	}
	return own.attribute
}

func (m *compiledManifest) attributeReason(want, got *Node, ignore skip) (reason, key string) {
	key, wanted, read, differs := m.attributeDifference(want, got, ignore)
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
	return active.Load().attributeDifference(want, got, ignore)
}

func (m *compiledManifest) attributeDifference(want, got *Node, ignore skip) (string, any, any, bool) {
	if ignore.all {
		return "", nil, nil, false
	}
	wanted, read := m.writtenAttrs(want), m.tokenAttrs(got.Type, got.Attrs)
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

func (m *compiledManifest) differsBeside(want, got *Node, ignore skip, name string) bool {
	names := map[string]bool{name: true}
	maps.Copy(names, ignore.names)
	_, _, _, differs := m.attributeDifference(want, got, skip{all: ignore.all, names: names})
	return differs
}

func writtenAttrs(node *Node) map[string]any {
	return active.Load().writtenAttrs(node)
}

func (m *compiledManifest) writtenAttrs(node *Node) map[string]any {
	attrs := m.tokenAttrs(node.Type, node.Attrs)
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
	return active.Load().inlineEqual(want, got)
}

func (m *compiledManifest) inlineEqual(want, got []*Node) bool {
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		w, g := want[index], got[index]
		if w.Type != g.Type || w.Text != g.Text || !sameRawAttrMap(m.tokenAttrs(w.Type, w.Attrs), m.tokenAttrs(g.Type, g.Attrs)) || !sameWrittenMarks(sortedMarks(w.Marks), sortedMarks(g.Marks)) || !m.inlineEqual(w.Children, g.Children) {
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
