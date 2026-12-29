package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type roomRendering struct {
	room      string
	deliver   sync.Mutex
	log       *crdt.UpdateLog
	delivered uint64
	classify  drainClassifier
	cursor    *roomCursor
	instance  *roomInstance
	sizeHolds *heldSizes

	rendering         *layoutRendering
	fragment          *crdt.YXmlFragment
	blocks            []roomBlock
	asks              map[string]struct{}
	loadedUnder       pmdoc.Schema
	seq               uint64
	lastTaken         takenRendering
	registrationMu    sync.Mutex
	writeRegistration *liveWriteRegistration
	scratch           noteScratch
	notes             [][]byte
	resident          residentRendering
	verdict           atomic.Uint64
	approvedCarry     approvedCarryCache

	paths  *renderPathCounts
	hooks  *commitHooks
	logger *slog.Logger
}

type schemaVerdict int32

const (
	verdictUnknown schemaVerdict = iota
	verdictInsideSchema
	verdictOutsideSchema
)

func verdictOf(err error) schemaVerdict {
	switch {
	case err == nil:
		return verdictInsideSchema
	case errors.Is(err, ErrDocOutsideSchema):
		return verdictOutsideSchema
	}
	return verdictUnknown
}

func (v schemaVerdict) String() string {
	switch v {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
}

func (r *roomRendering) measureVerdict(verdict schemaVerdict, schema pmdoc.Schema) {
	r.verdict.Store(schema.Serial()<<2 | uint64(verdict))
}

func (r *roomRendering) verdictUnder(schema pmdoc.Schema) schemaVerdict {
	measured := r.verdict.Load()
	if measured>>2 != schema.Serial() {
		return verdictUnknown
	}
	return schemaVerdict(measured & 3)
}

func (s *Service) residentRendering(ctx context.Context, room string) (*crdt.Doc, *roomRendering, error) {
	live, err := s.residentRoom(ctx, room)
	if err != nil || live == nil {
		return nil, nil, err
	}
	return live, s.renderingOf(live), nil
}

func (s *Service) residentVerdict(ctx context.Context, room string) (schemaVerdict, error) {
	_, rendering, err := s.residentRendering(ctx, room)
	if err != nil || rendering == nil {
		return verdictUnknown, err
	}
	return rendering.verdictUnder(pmdoc.ServedSchema()), nil
}

type layoutRendering struct {
	schema      pmdoc.Schema
	markdown    string
	layout      *pmdoc.Layout
	offsets     []pmdoc.BlockOffset
	totalsCause string
	indexHeld   bool
}

func layoutRenderingWith(schema pmdoc.Schema, markdown string, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout) *layoutRendering {
	if offsets == nil {
		offsets = []pmdoc.BlockOffset{}
	}
	return &layoutRendering{schema: schema, markdown: markdown, offsets: offsets, layout: layout}
}

func (l *layoutRendering) madeUnder(schema pmdoc.Schema) bool {
	return l != nil && l.schema == schema
}

type renderPathCounts struct {
	noteReused         atomic.Uint64
	noteRendered       atomic.Uint64
	noteIncremental    atomic.Uint64
	noteUntouched      atomic.Uint64
	beforeFromRoom     atomic.Uint64
	beforeFromWrite    atomic.Uint64
	beforeRendered     atomic.Uint64
	residentReadBuilds atomic.Uint64
	residentReadJoins  atomic.Uint64
	blockPathWalks     atomic.Uint64
}

const maxTouchedBlocks = 64

const maxMemoizedTopTypes = 256

type topBlockResult struct {
	block crdt.SharedType
	under bool
}

func (s *noteScratch) topLevelBlock(root, changed crdt.SharedType) (block crdt.SharedType, under bool) {
	if changed == root {
		return nil, true
	}
	if hit, ok := s.tops[changed]; ok {
		return hit.block, hit.under
	}
	path := s.path[:0]
	cur := changed
	var result topBlockResult
	for {
		if hit, ok := s.tops[cur]; ok {
			result = hit
			break
		}
		path = append(path, cur)
		parent := cur.Parent()
		if parent == nil {
			result = topBlockResult{under: false}
			break
		}
		if parent == root {
			result = topBlockResult{block: cur, under: true}
			break
		}
		cur = parent
	}
	if s.tops == nil {
		s.tops = make(map[crdt.SharedType]topBlockResult)
	}
	for _, node := range path {
		s.tops[node] = result
	}
	clear(path)
	s.path = path[:0]
	return result.block, result.under
}

type drainClassifier func(update crdt.LoggedUpdate, seq uint64, changed bool, asks map[string]struct{}) (settles, contentChanged, local bool)

type commitNote struct {
	seq            uint64
	contentChanged bool
	asks           map[string]struct{}
	verdict        schemaVerdict
	touched        []touchedBlock
}

type touchedBlock struct {
	id     string
	was    string
	kind   blockTouch
	item   crdt.ID
	placed bool
	at     int
}

func touchedOf(block roomBlock, kind blockTouch, at int) touchedBlock {
	item, placed := block.item()
	return touchedBlock{id: block.id, kind: kind, item: item, placed: placed, at: at}
}

func changedTouchOf(block roomBlock, was string, at int) touchedBlock {
	touched := touchedOf(block, blockTouchChanged, at)
	if was != block.id {
		touched.was = was
	}
	return touched
}

type blockTouch uint8

const (
	blockTouchChanged blockTouch = iota + 1
	blockTouchInserted
	blockTouchDeleted
)

func (k blockTouch) String() string {
	switch k {
	case blockTouchChanged:
		return "changed"
	case blockTouchInserted:
		return "inserted"
	case blockTouchDeleted:
		return "deleted"
	}
	return ""
}

func (n *commitNote) MarshalJSON() ([]byte, error) {
	type touchedJSON struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	asks := make([]string, 0, len(n.asks))
	for id := range n.asks {
		asks = append(asks, id)
	}
	slices.Sort(asks)
	touched := make([]touchedJSON, len(n.touched))
	for index, block := range n.touched {
		touched[index] = touchedJSON{ID: block.id, Kind: block.kind.String()}
	}
	slices.SortFunc(touched, func(a, b touchedJSON) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return json.Marshal(struct {
		Seq            uint64        `json:"seq"`
		ContentChanged bool          `json:"contentChanged"`
		Asks           []string      `json:"asks"`
		Verdict        string        `json:"verdict"`
		Touched        []touchedJSON `json:"touched"`
	}{n.seq, n.contentChanged, asks, n.verdict.String(), touched})
}

type roomBlock struct {
	node crdt.SharedType
	id   string
	rare *roomBlockRare
}

type roomBlockRare struct {
	asks   []string
	item   crdt.ID
	placed bool
}

func (b roomBlock) asks() []string {
	if b.rare == nil {
		return nil
	}
	return b.rare.asks
}

func (b roomBlock) item() (crdt.ID, bool) {
	if b.rare == nil {
		return crdt.ID{}, false
	}
	return b.rare.item, b.rare.placed
}

func (b roomBlock) unplaced() bool {
	_, placed := b.item()
	return b.id == "" && !placed
}

func (b *roomBlock) setAsks(asks []string) {
	item, placed := b.item()
	b.rare = newRoomBlockRare(asks, item, placed)
}

func (b *roomBlock) setItem(item crdt.ID) {
	b.rare = newRoomBlockRare(b.asks(), item, true)
}

func newRoomBlockRare(asks []string, item crdt.ID, placed bool) *roomBlockRare {
	if len(asks) == 0 && !placed {
		return nil
	}
	return &roomBlockRare{asks: asks, item: item, placed: placed}
}

type takenRendering struct {
	mark forkReadMark
	seq  uint64
}

type noteScratch struct {
	changed     map[crdt.SharedType]struct{}
	tops        map[crdt.SharedType]topBlockResult
	path        []crdt.SharedType
	index       map[crdt.SharedType]int
	reread      []int
	droppedAsks bool
	nodes       []*pmdoc.Node
	runs        []pmdoc.BlockRun
	spare       []roomBlock
}

func (s *noteScratch) clear() {
	clear(s.changed)
	if len(s.tops) > maxMemoizedTopTypes {
		s.tops = nil
	} else {
		clear(s.tops)
	}
	clear(s.path)
	clear(s.index)
	clear(s.nodes)
	clear(s.spare)
	s.droppedAsks = false
	s.path, s.reread, s.nodes, s.runs, s.spare = s.path[:0], s.reread[:0], s.nodes[:0], s.runs[:0], s.spare[:0]
}

type commitHooks struct {
	afterCommitNote            atomic.Pointer[func(room string, note []byte)]
	afterClassDelivered        atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote)]
	afterClassQueued           atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)]
	afterForkPointPosition     atomic.Pointer[func(room string)]
	beforeReadPointDrain       atomic.Pointer[func(room string)]
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
	beforeStoredTextCounts     atomic.Pointer[func(room string)]
	beforeWriteSchemaCheck     atomic.Pointer[func()]
	beforeWriteStep            atomic.Pointer[func(*Ledger)]
	afterFirstSpeculation      atomic.Pointer[func()]
}

func (r *roomRendering) note(txn *crdt.Transaction, view *crdt.ApplyView) (value any) {
	served := pmdoc.ServedSchema()
	r.seq++
	if r.instance != nil {
		r.instance.delivery.committed.Store(r.seq)
		r.instance.noteCommit(txn, view)
	}
	note := &commitNote{seq: r.seq}
	moved := false
	fragment := r.fragment
	defer func() {
		if recovered := recover(); recovered != nil {
			if !moved {
				r.moveGeneration()
			}
			r.rendering, r.asks = nil, nil
			r.measureVerdict(verdictUnknown, served)
			r.blocks = appendChildBlocks(nil, view, fragment)
			r.forgetLiveWriteCommit()
			note.contentChanged, note.asks, note.verdict = true, nil, verdictUnknown
			logTo(r.logger).Error("dispatch: the room's commit note failed; the commit counts as a content change", "room", r.room, "panic", recovered)
		}
		r.scratch.clear()
		r.noted(note)
		value = note
	}()
	root := crdt.SharedType(fragment)
	if r.scratch.changed == nil {
		r.scratch.changed = make(map[crdt.SharedType]struct{})
	}
	changed := r.scratch.changed
	fragmentChanged, inFragment := false, false
	for _, kind := range view.ChangedTypes() {
		block, under := r.scratch.topLevelBlock(root, kind)
		switch {
		case !under:
		case block == nil:
			fragmentChanged, inFragment = true, true
		default:
			changed[block], inFragment = struct{}{}, true
		}
	}
	if inFragment {
		r.sizeHolds.noteCommit(view, fragment)
		r.moveGeneration()
	}
	moved = true

	before := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
	_, caughtUp := txn.Origin.(*remoteUpdateOrigin)
	r.recordForLiveWrite(note, fragmentChanged, inFragment, caughtUp)
	published, taken := r.publishedOn(txn, view)
	switch {
	case stale:
	case taken && published.rendering.madeUnder(served):
		if r.rereadAsks(view, blocks) {
			r.paths.noteReused.Add(1)
			r.take(note, before, published.rendering, view, blocks)
			r.lastTaken = takenRendering{mark: published.mark, seq: note.seq}
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	case !inFragment && before.madeUnder(served):
		r.paths.noteUntouched.Add(1)
		note.asks, note.verdict = r.asks, verdictInsideSchema
		return note
	case before.madeUnder(served) && len(note.touched) <= maxTouchedBlocks:
		if spliced := r.splice(view, blocks, before); spliced != nil && r.rereadAsks(view, blocks) {
			r.paths.noteIncremental.Add(1)
			r.take(note, before, spliced, view, blocks)
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	}
	touched := blocks
	if stale {
		touched, blocks = nil, r.childBlocks(view, fragment)
	}
	r.renderWhole(view, fragment, blocks, touched, note, before, served)
	if !inFragment && before != nil {
		note.contentChanged = false
	}
	r.finish(blocks, fragmentChanged || stale, inFragment)
	return note
}

func (r *roomRendering) moveGeneration() {
	cache := &r.resident
	cache.mu.Lock()
	cache.generation++
	cache.entry, cache.rendering, cache.flight = nil, nil, nil
	cache.mu.Unlock()
}

func (r *roomRendering) heldRendering() *layoutRendering {
	r.resident.mu.Lock()
	defer r.resident.mu.Unlock()
	if held := r.resident.rendering; held != nil {
		return held
	}
	return r.rendering
}

func (r *roomRendering) touch(view *crdt.ApplyView, fragment *crdt.YXmlFragment, fragmentChanged bool, note *commitNote) (blocks []roomBlock, stale bool) {
	scratch := &r.scratch
	changed := scratch.changed
	old := r.blocks
	unplaced := false
	if !fragmentChanged {
		if len(changed) == 0 {
			return old, false
		}
		hits := 0
		for index := range old {
			edit := pmdoc.BlockKept
			if _, hit := changed[old[index].node]; hit {
				hits++
				edit = pmdoc.BlockChanged
				was := old[index].id
				old[index].id = blockIDOf(view, old[index].node)
				unplaced = unplaced || old[index].unplaced()
				note.touched = append(note.touched, changedTouchOf(old[index], was, index))
				scratch.reread = append(scratch.reread, index)
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			if hits == len(changed) {
				if rest := len(old) - index - 1; rest > 0 {
					scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockKept, rest)
				}
				break
			}
		}
		if hits != len(changed) {
			nameUnheldBlocks(view, fragment, old, changed, note)
			return old, true
		}
		if unplaced {
			placeTouched(fragment, old, note)
		}
		return old, false
	}
	if scratch.index == nil {
		scratch.index = make(map[crdt.SharedType]int, len(old))
	}
	for index, block := range old {
		scratch.index[block.node] = index
	}
	next := scratch.spare[:0]
	taken := 0
	deleteThrough := func(end int) {
		for ; taken < end; taken++ {
			note.touched = append(note.touched, touchedOf(old[taken], blockTouchDeleted, -1))
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockDeleted, 1)
			if len(old[taken].asks()) > 0 {
				scratch.droppedAsks = true
			}
		}
	}
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, named := child.(crdt.SharedType)
		if !named {
			note.touched = append(note.touched, touchedBlock{kind: blockTouchChanged, at: -1})
			stale = true
			return false
		}
		at, kept := scratch.index[node]
		if kept && at >= taken {
			deleteThrough(at)
			taken = at + 1
			block := old[at]
			edit := pmdoc.BlockKept
			if _, hit := changed[node]; hit {
				edit = pmdoc.BlockChanged
				was := block.id
				block.id = blockIDOf(view, node)
				unplaced = unplaced || block.unplaced()
				note.touched = append(note.touched, changedTouchOf(block, was, len(next)))
				scratch.reread = append(scratch.reread, len(next))
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			next = append(next, block)
			return true
		}
		block := roomBlock{node: node, id: blockIDOf(view, node)}
		unplaced = unplaced || block.unplaced()
		note.touched = append(note.touched, touchedOf(block, blockTouchInserted, len(next)))
		scratch.reread = append(scratch.reread, len(next))
		scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockInserted, 1)
		next = append(next, block)
		return true
	})
	deleteThrough(len(old))
	if unplaced && !stale {
		placeTouched(fragment, next, note)
	}
	scratch.spare = next
	return next, stale
}

func nameUnheldBlocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment, old []roomBlock, changed map[crdt.SharedType]struct{}, note *commitNote) {
	items := childItems(fragment)
	held := make(map[crdt.SharedType]struct{}, len(old))
	for _, block := range old {
		held[block.node] = struct{}{}
	}
	for index := range note.touched {
		touched := &note.touched[index]
		if touched.at >= 0 && !touched.placed && touched.id == "" {
			touched.item, touched.placed = items[old[touched.at].node]
		}
	}
	for node := range changed {
		if _, holds := held[node]; holds {
			continue
		}
		touched := touchedBlock{id: blockIDOf(view, node), kind: blockTouchChanged, at: -1}
		touched.item, touched.placed = items[node]
		note.touched = append(note.touched, touched)
	}
}

func childItems(fragment *crdt.YXmlFragment) map[crdt.SharedType]crdt.ID {
	var ids []crdt.ID
	whole := true
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		if deleted {
			return true
		}
		whole = length == 1
		ids = append(ids, id)
		return whole
	})
	if !whole {
		return nil
	}
	items := make(map[crdt.SharedType]crdt.ID, len(ids))
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		node, named := child.(crdt.SharedType)
		if !named || index >= len(ids) {
			whole = false
			return false
		}
		items[node] = ids[index]
		return true
	})
	if !whole || len(items) != len(ids) {
		return nil
	}
	return items
}

func placeTouched(fragment *crdt.YXmlFragment, blocks []roomBlock, note *commitNote) {
	placeItems(fragment, blocks)
	for index := range note.touched {
		touched := &note.touched[index]
		if touched.at >= 0 && !touched.placed {
			touched.item, touched.placed = blocks[touched.at].item()
		}
	}
}

func placeItems(fragment *crdt.YXmlFragment, blocks []roomBlock) {
	live, whole := 0, true
	fragment.EachChildItem(func(_ crdt.ID, length uint64, deleted bool) bool {
		if deleted {
			return true
		}
		live++
		whole = length == 1
		return whole
	})
	if !whole || live != len(blocks) {
		return
	}
	index := 0
	fragment.EachChildItem(func(id crdt.ID, _ uint64, deleted bool) bool {
		if deleted {
			return true
		}
		if blocks[index].unplaced() {
			blocks[index].setItem(id)
		}
		index++
		return true
	})
}

func appendChildBlocks(dst []roomBlock, view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	from, unplaced := len(dst), false
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, _ := child.(crdt.SharedType)
		block := roomBlock{node: node, id: blockIDOf(view, node)}
		unplaced = unplaced || block.unplaced()
		dst = append(dst, block)
		return true
	})
	if unplaced {
		placeItems(fragment, dst[from:])
	}
	return dst
}

func (r *roomRendering) childBlocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	r.scratch.spare = appendChildBlocks(r.scratch.spare[:0], view, fragment)
	return r.scratch.spare
}

func blockIDOf(view *crdt.ApplyView, node crdt.SharedType) string {
	element, ok := node.(*crdt.YXmlElement)
	if !ok {
		return ""
	}
	value, _ := view.XMLAttribute(element, pmdoc.BlockIDAttr)
	id, _ := value.(string)
	return id
}

func (r *roomRendering) readBlock(view *crdt.ApplyView, blocks []roomBlock, index int) (*pmdoc.Node, error) {
	nodes := &r.scratch.nodes
	if len(*nodes) != len(blocks) {
		*nodes = slices.Grow((*nodes)[:0], len(blocks))[:len(blocks)]
	}
	if tree := (*nodes)[index]; tree != nil {
		return tree, nil
	}
	element, ok := blocks[index].node.(*crdt.YXmlElement)
	if !ok {
		return nil, pmdoc.ErrSchema
	}
	tree, err := pmdoc.ReadBlockForRenderingInView(view, element)
	if err != nil {
		return nil, err
	}
	(*nodes)[index] = tree
	return tree, nil
}

func askIDsOf(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.WalkCreditedBlocks(tree, func(id string) {
		if id != "" {
			ids = append(ids, id)
		}
	})
	return ids
}

func askUnion(blocks []roomBlock) map[string]struct{} {
	union := make(map[string]struct{})
	for _, block := range blocks {
		for _, id := range block.asks() {
			union[id] = struct{}{}
		}
	}
	return union
}

func (r *roomRendering) rereadAsks(view *crdt.ApplyView, blocks []roomBlock) bool {
	again := r.scratch.droppedAsks
	reread := func(index int) bool {
		tree, err := r.readBlock(view, blocks, index)
		if err != nil {
			return false
		}
		asks := askIDsOf(tree)
		if len(asks) > 0 || len(blocks[index].asks()) > 0 {
			again = true
		}
		blocks[index].setAsks(asks)
		return true
	}
	if r.asks == nil {
		again = true
		for index := range blocks {
			if !reread(index) {
				return false
			}
		}
	} else {
		for _, index := range r.scratch.reread {
			if !reread(index) {
				return false
			}
		}
	}
	if !again {
		return true
	}
	r.asks = askUnion(blocks)
	return true
}

type takenPublish struct {
	rendering *layoutRendering
	mark      forkReadMark
}

func (r *roomRendering) publishedOn(txn *crdt.Transaction, view *crdt.ApplyView) (takenPublish, bool) {
	published, _ := txn.Origin.(*liveWriteOrigin)
	if published == nil {
		return takenPublish{}, false
	}
	rendering := published.rendering
	published.rendering = publishedRendering{}
	rendered, mark := rendering.rendered, rendering.forkReadMark
	if rendered == nil || rendered.layout == nil || rendered.offsets == nil {
		return takenPublish{}, false
	}
	if mark.cursor == nil || mark.cursor != r.cursor || !mark.noPendingDeletes {
		return takenPublish{}, false
	}
	before := r.seq - 1
	if before != mark.seq && r.lastTaken != (takenRendering{mark: mark, seq: before}) {
		return takenPublish{}, false
	}
	if !maps.Equal(view.StateVector(), rendering.forkVector) {
		return takenPublish{}, false
	}
	return takenPublish{rendering: rendered, mark: mark}, true
}

func (r *roomRendering) take(note *commitNote, before, rendering *layoutRendering, view *crdt.ApplyView, touched []roomBlock) {
	if before != nil && before != rendering && before.markdown == rendering.markdown {
		kept := *rendering
		kept.markdown = before.markdown
		rendering = &kept
	}
	switch {
	case before == nil:
		note.contentChanged = true
	case before.schema == rendering.schema:
		note.contentChanged = before.markdown != rendering.markdown
	default:
		note.contentChanged = touched == nil || r.touchedChanged(view, touched, before)
	}
	note.asks, note.verdict = r.asks, verdictInsideSchema
	r.rendering = rendering
	r.measureVerdict(verdictInsideSchema, rendering.schema)
}

func (r *roomRendering) touchedChanged(view *crdt.ApplyView, touched []roomBlock, before *layoutRendering) bool {
	parsed, err := pmdoc.ParseRendering(before.markdown)
	if err != nil {
		return true
	}
	var was, now []*pmdoc.Node
	old, next := 0, 0
	for _, run := range r.scratch.runs {
		switch run.Edit {
		case pmdoc.BlockKept:
		case pmdoc.BlockChanged:
			for index := range run.Blocks {
				if old+index >= len(parsed.Children) {
					return true
				}
				block, err := r.readBlock(view, touched, next+index)
				if err != nil {
					return true
				}
				was, now = append(was, parsed.Children[old+index]), append(now, block)
			}
		default:
			return true
		}
		old, next = old+run.Blocks, next+run.Blocks
	}
	if old != len(parsed.Children) || next != len(touched) {
		return true
	}
	if len(was) == 0 {
		return false
	}
	wasText, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: was})
	if err != nil {
		return true
	}
	nowText, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: now})
	return err != nil || wasText != nowText
}

func (r *roomRendering) splice(view *crdt.ApplyView, blocks []roomBlock, before *layoutRendering) *layoutRendering {
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			return nil
		}
	}
	read := func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(blocks) {
			return nil, pmdoc.ErrSchema
		}
		return r.readBlock(view, blocks, index)
	}
	markdown, offsets, layout, ok := before.layout.Splice(before.markdown, before.offsets, r.scratch.runs, read)
	if !ok {
		return nil
	}
	return layoutRenderingWith(before.schema, markdown, offsets, layout)
}

func (r *roomRendering) renderWhole(view *crdt.ApplyView, fragment *crdt.YXmlFragment, blocks, touched []roomBlock, note *commitNote, before *layoutRendering, schema pmdoc.Schema) {
	r.paths.noteRendered.Add(1)
	tree, err := pmdoc.ReadInView(view, fragment)
	var rendering *layoutRendering
	if err != nil {
		err = documentSchemaError(err)
	} else {
		rendering, err = layoutRenderingOf(schema, tree)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrDocOutsideSchema):
			logTo(r.logger).Warn("dispatch: updated document outside Proof schema", "room", r.room, "error", LoggedError(err))
		case errors.Is(err, ErrDocNewerContent):
			logTo(r.logger).Warn("dispatch: updated document holds an element this build cannot read", "room", r.room, "error", LoggedError(err))
		default:
			logTo(r.logger).Error("dispatch: read updated document", "room", r.room, "error", LoggedError(err))
		}
		verdict := verdictOf(err)
		r.rendering, r.asks = nil, nil
		r.measureVerdict(verdict, schema)
		note.contentChanged, note.asks, note.verdict = true, nil, verdict
		return
	}
	r.asks = asksOfTree(view, blocks, tree)
	r.take(note, before, rendering, view, touched)
}

func asksOfTree(view *crdt.ApplyView, blocks []roomBlock, tree *pmdoc.Node) map[string]struct{} {
	byChild := tree != nil && len(tree.Children) == len(blocks)
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			byChild = false
			break
		}
	}
	for index := range blocks {
		var asks []string
		if byChild {
			asks = askIDsOf(tree.Children[index])
		} else if element, ok := blocks[index].node.(*crdt.YXmlElement); ok {
			if block, err := pmdoc.ReadBlockForRenderingInView(view, element); err == nil {
				asks = askIDsOf(block)
			}
		}
		blocks[index].setAsks(asks)
	}
	return askUnion(blocks)
}

func (r *roomRendering) finish(blocks []roomBlock, replaced, inFragment bool) {
	if replaced {
		old := r.blocks
		r.blocks = blocks
		clear(old)
		r.scratch.spare = old[:0]
	}
	if !inFragment || r.rendering == nil {
		return
	}
	r.resident.mu.Lock()
	r.resident.rendering = r.rendering
	r.resident.mu.Unlock()
}

func (r *roomRendering) noted(note *commitNote) {
	if r.hooks == nil {
		return
	}
	hook := r.hooks.afterCommitNote.Load()
	if hook == nil {
		return
	}
	raw, err := json.Marshal(note)
	if err != nil {
		logTo(r.logger).Error("dispatch: encode a commit note for a test", "room", r.room, "error", err)
		return
	}
	r.notes = append(r.notes, raw)
	(*hook)(r.room, raw)
}

type drainedOutcome struct {
	settles bool
	changed bool
	local   bool
}

func (r *roomRendering) drain(through uint64) (hasBase bool, before, after drainedOutcome) {
	r.deliver.Lock()
	defer r.deliver.Unlock()
	base, entries := r.log.Drain()
	before, after = r.takeEntries(entries, through)
	return base != nil, before, after
}

func (r *roomRendering) observe() drainedOutcome {
	_, got, _ := r.drain(math.MaxUint64)
	return got
}

func (r *roomRendering) allClassified() bool {
	if !r.deliver.TryLock() {
		return false
	}
	unclassified := r.log.Pending()
	r.deliver.Unlock()
	return unclassified == 0
}

func (r *roomRendering) position(live *crdt.Doc) uint64 {
	var seq uint64
	live.View(func(*crdt.ApplyView) {
		seq = r.seq
	})
	return seq
}

func (r *roomRendering) dropLogBase(live *crdt.Doc) {
	live.Transact(func(*crdt.Transaction) {})
	r.deliver.Lock()
	_, _ = r.log.Drain()
	r.deliver.Unlock()
}

func (r *roomRendering) takeEntries(entries []crdt.LoggedUpdate, split uint64) (through, after drainedOutcome) {
	for _, entry := range entries {
		note, _ := entry.Note.(*commitNote)
		var seq uint64
		var contentChanged bool
		var asks map[string]struct{}
		switch {
		case note != nil:
			seq, contentChanged = note.seq, note.contentChanged
			if contentChanged {
				asks = maps.Clone(note.asks)
			}
		case bytes.Equal(entry.Update, emptyUpdateV1):
		default:
			seq, contentChanged = r.delivered+1, true
			logTo(r.logger).Error("dispatch: the room logged a commit its note did not note; it counts as a content change", "room", r.room, "position", seq)
		}
		if seq != 0 {
			r.delivered = seq
			r.kindForLiveWrite(seq, len(entry.Parked) > 0)
		}
		if r.hooks != nil {
			if hook := r.hooks.afterClassDelivered.Load(); hook != nil {
				(*hook)(r.room, r.cursor, seq, entry, note)
			}
		}
		if r.classify != nil && (seq != 0 || len(entry.Parked) > 0) {
			settled, credited, made := r.classify(entry, seq, contentChanged, asks)
			target := &through
			if seq > split {
				target = &after
			}
			target.settles = target.settles || settled
			target.changed = target.changed || credited
			target.local = target.local || made
		}
		if seq != 0 {
			r.instance.classifiedThrough(seq)
		}
	}
	return through, after
}

type pointRead struct {
	mark     forkReadMark
	markdown *string
}

func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, loaded *layoutRendering, blocks []roomBlock, renderErr error, schema pmdoc.Schema) *roomRendering {
	fragment := live.GetXmlFragment(fragmentName)
	rendering := &roomRendering{room: room, log: log, fragment: fragment, loadedUnder: schema, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger}
	rendering.rendering, rendering.resident.rendering = loaded, loaded
	switch {
	case loaded != nil:
		rendering.measureVerdict(verdictInsideSchema, loaded.schema)
	case renderErr != nil:
		rendering.measureVerdict(verdictOf(renderErr), schema)
	}
	if blocks == nil {
		live.View(func(view *crdt.ApplyView) { blocks = appendChildBlocks(nil, view, fragment) })
	}
	rendering.blocks = blocks
	if loaded != nil {
		rendering.asks = askUnion(blocks)
	}
	if state := s.lockExistingState(room); state != nil {
		var held *liveWriteRegistration
		if write := state.liveWriter; write != nil {
			held = write.registration
		}
		s.unlockState(room, state)
		rendering.holdLiveWrite(held)
	}
	listResident(&s.renderings, live, weak.Make(rendering))
	return rendering
}

func blocksWithAsks(live *crdt.Doc, tree *pmdoc.Node) []roomBlock {
	fragment := live.GetXmlFragment(fragmentName)
	var blocks []roomBlock
	live.View(func(view *crdt.ApplyView) {
		blocks = appendChildBlocks(nil, view, fragment)
		asksOfTree(view, blocks, tree)
	})
	return blocks
}

func (r *roomRendering) arm(live *crdt.Doc) {
	live.SetCommitNote(r.note)
}

func (s *Service) fragmentOf(live *crdt.Doc) *crdt.YXmlFragment {
	if rendering := s.renderingOf(live); rendering != nil {
		return rendering.fragment
	}
	return live.GetXmlFragment(fragmentName)
}

func (s *Service) readLive(live *crdt.Doc, read func(view *crdt.ApplyView, fragment *crdt.YXmlFragment)) error {
	if live == nil {
		return errDocUnloaded
	}
	fragment := s.fragmentOf(live)
	live.View(func(view *crdt.ApplyView) {
		read(view, fragment)
	})
	return nil
}

func (s *Service) renderingOf(live *crdt.Doc) *roomRendering {
	if listed, ok := s.renderings.Load(weak.Make(live)); ok {
		return listed.(weak.Pointer[roomRendering]).Value()
	}
	return nil
}

func validOwnedTree(snapshot *pmdoc.Node, readErr error) (pmdoc.ValidDocument, error) {
	if readErr != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(readErr)
	}
	valid, err := pmdoc.ValidateReadDocument(snapshot)
	if err != nil {
		return pmdoc.ValidDocument{}, documentSchemaError(err)
	}
	return valid, nil
}

func (s *Service) liveTree(live *crdt.Doc) (*pmdoc.Node, error) {
	var snapshot *pmdoc.Node
	var readErr error
	if err := s.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
	}); err != nil {
		return nil, err
	}
	valid, err := validOwnedTree(snapshot, readErr)
	if err != nil {
		return nil, err
	}
	return valid.Node(), nil
}
