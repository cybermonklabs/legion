package docs

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type roomRendering struct {
	room         string
	deliver      sync.Mutex
	log          *crdt.UpdateLog
	delivered    uint64
	classify     drainClassifier
	cursor       *roomCursor
	instance     *roomInstance
	sizeHolds    *heldSizes
	limit        *measuredText
	tooLarge     sync.Map
	messages     messageAccounting
	recordsFacts bool

	rendering  *layoutRendering
	fragment   *crdt.YXmlFragment
	blocks     []roomBlock
	chargeKept func(kept int64)
	asks       map[string]struct{}
	seq        uint64
	lastTaken  takenRendering
	scratch    noteScratch
	notes      commitNotes
	followers  []*commitFollower
	resident   residentRendering
	verdict    atomic.Uint64
	settled    atomic.Pointer[settledReading]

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

type settledReading struct {
	seq     uint64
	reading pmdoc.TextReading
}

func (r *roomRendering) settle(reading settledReading) {
	for {
		held := r.settled.Load()
		if held != nil && held.seq >= reading.seq || r.settled.CompareAndSwap(held, &reading) {
			return
		}
	}
}

func (r *roomRendering) withSettledReading() *layoutRendering {
	settled := r.settled.Load()
	if r.rendering == nil || settled == nil || settled.seq != r.seq {
		return r.rendering
	}
	read := *r.rendering
	read.layout = read.layout.WithReading(settled.reading)
	return &read
}

type layoutRendering struct {
	schema   pmdoc.Schema
	markdown string
	layout   *pmdoc.Layout
	offsets  []pmdoc.BlockOffset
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

func (l *layoutRendering) of(tree *pmdoc.Node) *pmdoc.RenderedDocument {
	return &pmdoc.RenderedDocument{Tree: tree, Markdown: l.markdown, Offsets: l.offsets, Layout: l.layout, Schema: l.schema}
}

type renderPathCounts struct {
	noteReused         atomic.Uint64
	noteRendered       atomic.Uint64
	noteIncremental    atomic.Uint64
	noteUntouched      atomic.Uint64
	noteBlockReads     atomic.Uint64
	beforeFromRoom     atomic.Uint64
	beforeFromWrite    atomic.Uint64
	beforeRendered     atomic.Uint64
	limitItems         atomic.Uint64
	limitBlocks        atomic.Uint64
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

type drainClassifier func(update crdt.LoggedUpdate, seq uint64, changed bool, asks readAsks) (settles, contentChanged, local bool)

type commitNote struct {
	seq            uint64
	contentChanged bool
	asks           readAsks
	verdict        schemaVerdict
	touched        []touchedBlock
	partial        []waitingMessage
	size           messageSize
	arrival        *waitingMessage
	unmeasured     bool
	staged         bool
	guarded        []guardedRange
	continued      *waitingMessage
	owing          bool
	pasted         bool
}

type readAsks struct {
	ids     map[string]struct{}
	partial bool
}

type touchedBlock struct {
	id   string
	kind blockTouch
}

type blockTouch uint8

const (
	blockTouchChanged blockTouch = iota + 1
	blockTouchInserted
	blockTouchDeleted
)

type roomBlock struct {
	node crdt.SharedType
	id   string
	asks []string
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

func (s *noteScratch) noteChanged(view *crdt.ApplyView, root crdt.SharedType) (fragmentChanged, inFragment bool) {
	if s.changed == nil {
		s.changed = make(map[crdt.SharedType]struct{})
	}
	for _, kind := range view.ChangedTypes() {
		block, under := s.topLevelBlock(root, kind)
		switch {
		case !under:
		case block == nil:
			fragmentChanged, inFragment = true, true
		default:
			s.changed[block], inFragment = struct{}{}, true
		}
	}
	return fragmentChanged, inFragment
}

func (r *roomRendering) note(txn *crdt.Transaction, view *crdt.ApplyView) (value any) {
	served := pmdoc.ServedSchema()
	r.seq++
	if r.instance != nil {
		r.instance.delivery.committed.Store(r.seq)
		r.instance.noteCommit(txn, view)
	}
	note := &commitNote{seq: r.seq}
	checked := r.messages.checked && r.messages.origin == txn.Origin
	facts := r.messages.judged
	r.messages.checked = checked
	if !checked {
		r.messages.landing, r.messages.pending = nil, nil
	}
	r.messages.origin = txn.Origin
	moved, before := false, r.textBytes()
	fragment := r.fragment
	defer func() {
		if recovered := recover(); recovered != nil {
			if !moved {
				r.moveGeneration()
			}
			r.rendering, r.asks = nil, nil
			r.measureVerdict(verdictUnknown, served)
			r.blocks = appendChildBlocks(nil, view, fragment)
			note.contentChanged, note.asks, note.verdict = true, readAsks{}, verdictUnknown
			logTo(r.logger).Error("dispatch: the room's commit note failed; the commit counts as a content change", "room", r.room, "panic", recovered)
		}
		if remote, ok := txn.Origin.(*remoteUpdateOrigin); ok {
			r.refreshMessages(remote)
		}
		r.noteText(view)
		text := r.textBytes()
		note.pasted = text-before > maxTypedInsertBytes
		if r.instance != nil {
			r.instance.text.Store(int64(text))
		}
		r.messages.checked, r.messages.judged = false, nil
		if facts != nil && checked {
			note.size = *facts
		}
		note.size.growth = r.messages.growth
		note.partial = r.takePartial()
		note.unmeasured, r.messages.unmeasured = r.messages.unmeasured, false
		r.registerArrival(txn.Origin, note, view)
		r.reportProgress()
		r.messages.pending = nil
		r.scratch.clear()
		r.notes.keep(r, note)
		value = note
	}()
	fragmentChanged, inFragment := r.scratch.noteChanged(view, fragment)
	if inFragment {
		r.sizeHolds.noteCommit(view, fragment)
		r.moveGeneration()
	}
	moved = true

	rendered := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
	published, taken := r.publishedOn(txn, view)
	switch {
	case stale:
	case taken && published.rendering.madeUnder(served):
		r.scratch.hold(published.tree, len(blocks))
		if r.rereadAsks(view, blocks) {
			r.paths.noteReused.Add(1)
			r.take(note, rendered, published.rendering, view, blocks, inFragment)
			r.lastTaken = takenRendering{mark: published.mark, seq: note.seq}
			r.finish(blocks, fragmentChanged)
			return note
		}
	case !inFragment && rendered != nil:
		r.paths.noteUntouched.Add(1)
		note.asks, note.verdict = readAsks{ids: r.asks}, verdictInsideSchema
		return note
	case rendered.madeUnder(served) && len(note.touched) <= maxTouchedBlocks:
		if spliced := r.splice(view, blocks, rendered); spliced != nil && r.rereadAsks(view, blocks) {
			r.paths.noteIncremental.Add(1)
			r.take(note, rendered, spliced, view, blocks, inFragment)
			r.finish(blocks, fragmentChanged)
			return note
		}
	}
	touched := blocks
	if stale {
		touched, blocks = nil, r.childBlocks(view, fragment)
	}
	r.renderWhole(view, fragment, blocks, touched, note, rendered, served, inFragment)
	r.finish(blocks, fragmentChanged || stale)
	return note
}

func (r *roomRendering) moveGeneration() {
	cache := &r.resident
	cache.mu.Lock()
	cache.generation++
	cache.entry, cache.rendering, cache.flight = nil, nil, nil
	r.chargeKeptLocked()
	cache.mu.Unlock()
}

func (r *roomRendering) touch(view *crdt.ApplyView, fragment *crdt.YXmlFragment, fragmentChanged bool, note *commitNote) (blocks []roomBlock, stale bool) {
	scratch := &r.scratch
	changed := scratch.changed
	old := r.blocks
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
				old[index].id = blockIDOf(view, old[index].node)
				note.touched = append(note.touched, touchedBlock{id: old[index].id, kind: blockTouchChanged})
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
		return old, hits != len(changed)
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
			note.touched = append(note.touched, touchedBlock{id: old[taken].id, kind: blockTouchDeleted})
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockDeleted, 1)
			if len(old[taken].asks) > 0 {
				scratch.droppedAsks = true
			}
		}
	}
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, named := child.(crdt.SharedType)
		if !named {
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
				block.id = blockIDOf(view, node)
				note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, len(next))
			}
			scratch.runs = pmdoc.AppendBlockRun(scratch.runs, edit, 1)
			next = append(next, block)
			return true
		}
		block := roomBlock{node: node, id: blockIDOf(view, node)}
		note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchInserted})
		scratch.reread = append(scratch.reread, len(next))
		scratch.runs = pmdoc.AppendBlockRun(scratch.runs, pmdoc.BlockInserted, 1)
		next = append(next, block)
		return true
	})
	deleteThrough(len(old))
	scratch.spare = next
	return next, stale
}

func appendChildBlocks(dst []roomBlock, view *crdt.ApplyView, fragment *crdt.YXmlFragment) []roomBlock {
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		node, _ := child.(crdt.SharedType)
		dst = append(dst, roomBlock{node: node, id: blockIDOf(view, node)})
		return true
	})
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

func (s *noteScratch) hold(tree *pmdoc.Node, blocks int) {
	if tree != nil && len(tree.Children) == blocks {
		s.nodes = append(s.nodes[:0], tree.Children...)
	}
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
	r.paths.noteBlockReads.Add(1)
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
		for _, id := range block.asks {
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
		if len(asks) > 0 || len(blocks[index].asks) > 0 {
			again = true
		}
		blocks[index].asks = asks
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
	tree      *pmdoc.Node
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
	return takenPublish{tree: rendering.tree, rendering: rendered, mark: mark}, true
}

func (r *roomRendering) take(note *commitNote, before, rendering *layoutRendering, view *crdt.ApplyView, touched []roomBlock, inFragment bool) {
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
	case !inFragment:
		note.contentChanged = false
	default:
		note.contentChanged = before.markdown != rendering.markdown
		if touched != nil && len(note.touched) <= maxTouchedBlocks {
			if spliced := r.splice(view, touched, before); spliced != nil {
				note.contentChanged = spliced.markdown != before.markdown
			}
		}
	}
	note.asks, note.verdict = readAsks{ids: r.asks}, verdictInsideSchema
	r.rendering = rendering
	r.measureVerdict(verdictInsideSchema, rendering.schema)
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
	markdown, offsets, layout, ok := before.layout.Splice(before.markdown, before.offsets, r.scratch.runs, read, nil)
	if !ok {
		return nil
	}
	return layoutRenderingWith(before.schema, markdown, offsets, layout)
}

func (r *roomRendering) renderWhole(view *crdt.ApplyView, fragment *crdt.YXmlFragment, blocks, touched []roomBlock, note *commitNote, before *layoutRendering, schema pmdoc.Schema, inFragment bool) {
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
		note.contentChanged, note.verdict = true, verdict
		note.asks = asksOfTree(view, blocks, tree)
		return
	}
	r.asks = asksOfTree(view, blocks, tree).ids
	r.take(note, before, rendering, view, touched, inFragment)
}

func asksOfTree(view *crdt.ApplyView, blocks []roomBlock, tree *pmdoc.Node) (read readAsks) {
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
			} else {
				read.partial = true
			}
		}
		blocks[index].asks = asks
	}
	read.ids = askUnion(blocks)
	return read
}

func (r *roomRendering) finish(blocks []roomBlock, replaced bool) {
	if replaced {
		old := r.blocks
		r.blocks = blocks
		clear(old)
		r.scratch.spare = old[:0]
	}
	r.resident.mu.Lock()
	defer r.resident.mu.Unlock()
	if r.rendering != nil {
		r.resident.rendering = r.rendering
	}
	r.resident.blocks = len(r.blocks)
	r.chargeKeptLocked()
}

func (r *roomRendering) chargeKeptLocked() {
	cache := &r.resident
	kept := int64(cache.blocks) * roomHeapPerBlock
	if cache.entry != nil {
		kept += cache.entry.weight - int64(len(cache.entry.markdown))
	}
	if kept != cache.charged {
		cache.charged = kept
		r.chargeKept(kept)
	}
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
		var asks readAsks
		switch {
		case note != nil:
			seq, contentChanged = note.seq, note.contentChanged
			if contentChanged {
				asks = readAsks{ids: maps.Clone(note.asks.ids), partial: note.asks.partial}
			}
		case bytes.Equal(entry.Update, emptyUpdateV1):
		default:
			seq, contentChanged = r.delivered+1, true
			logTo(r.logger).Error("dispatch: the room logged a commit its note did not note; it counts as a content change", "room", r.room, "position", seq)
		}
		if seq != 0 {
			r.delivered = seq
		}
		r.hooks.classDelivered(r.room, r.cursor, seq, entry, note)
		for _, follower := range r.followers {
			follower.take(entry, seq, note != nil)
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
	mark      forkReadMark
	rendering *layoutRendering
}

func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, load *residentLoad, loaded *layoutRendering, blocks []roomBlock, renderErr error, schema pmdoc.Schema) *roomRendering {
	fragment := live.GetXmlFragment(fragmentName)
	rendering := &roomRendering{room: room, log: log, fragment: fragment, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger}
	rendering.messages.pageApplies = &s.pageApplies
	rendering.chargeKept = func(kept int64) { s.chargeKept(load, kept) }
	rendering.rendering, rendering.resident.rendering = loaded, loaded
	switch {
	case loaded != nil:
		rendering.measureVerdict(verdictInsideSchema, loaded.schema)
	case renderErr != nil:
		rendering.measureVerdict(verdictOf(renderErr), schema)
	}
	live.View(func(view *crdt.ApplyView) {
		if blocks == nil {
			blocks = appendChildBlocks(nil, view, fragment)
		}
		rendering.noteText(view)
	})
	rendering.finish(blocks, true)
	if loaded != nil {
		rendering.asks = askUnion(blocks)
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
	live.SetCommitFacts(true)
	r.installDeleteOwners(live)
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
