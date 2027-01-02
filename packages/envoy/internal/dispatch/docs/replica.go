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

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomtext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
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

	text       roomtext.Room
	codec      doctext.Codec
	serving    context.Context
	fragment   *crdt.YXmlFragment
	blocks     []roomBlock
	schema     pmdoc.Schema
	chargeKept func(kept int64)
	asks       map[string]struct{}
	seq        uint64
	lastTaken  takenRendering
	scratch    noteScratch
	notes      commitNotes
	followers  []*commitFollower
	resident   residentRendering
	verdict    atomic.Uint64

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

type layoutRendering struct {
	writer   int
	schema   pmdoc.Schema
	markdown string
	layout   *pmdoc.Layout
	offsets  []pmdoc.BlockOffset
	text     *roomtext.Text
}

func (l *layoutRendering) madeUnder(schema pmdoc.Schema) bool {
	return l != nil && l.schema == schema
}

func (l *layoutRendering) of(tree *pmdoc.Node) *pmdoc.RenderedDocument {
	return &pmdoc.RenderedDocument{Tree: tree, Writer: l.writer, Markdown: l.markdown, Offsets: l.offsets, Layout: l.layout, Schema: l.schema}
}

type renderPathCounts struct {
	noteReused         atomic.Uint64
	noteWhole          atomic.Uint64
	noteTouched        atomic.Uint64
	noteUntouched      atomic.Uint64
	noteBlockReads     atomic.Uint64
	textCurrent        atomic.Uint64
	textRead           atomic.Uint64
	textSpliced        atomic.Uint64
	textWhole          atomic.Uint64
	beforeFromRoom     atomic.Uint64
	beforeFromWrite    atomic.Uint64
	beforeRendered     atomic.Uint64
	residentReadBuilds atomic.Uint64
	residentReadJoins  atomic.Uint64
	blockPathWalks     atomic.Uint64
}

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
	node    crdt.SharedType
	id      string
	asks    []string
	shows   roomtext.Block
	refused error
	unread  bool
	empty   bool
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
	was, now    []roomtext.Block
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
	clear(s.was)
	clear(s.now)
	clear(s.spare)
	s.droppedAsks = false
	s.path, s.reread, s.nodes, s.was, s.now, s.spare = s.path[:0], s.reread[:0], s.nodes[:0], s.was[:0], s.now[:0], s.spare[:0]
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
			r.asks, r.schema = nil, pmdoc.Schema{}
			r.measureVerdict(verdictUnknown, served)
			r.blocks = appendChildBlocks(nil, view, fragment)
			note.contentChanged, note.asks, note.verdict = true, readAsks{}, verdictUnknown
			logTo(r.logger).Error("dispatch: the room's commit note failed; the commit counts as a content change", "room", r.room, "panic", recovered)
		}
		r.scratch.clear()
		r.notes.keep(r, note)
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

	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
	if stale {
		blocks = r.childBlocks(view, fragment)
	}
	published, taken := r.publishedOn(txn, view)
	taken = taken && !stale && published.rendering.madeUnder(served)
	switch {
	case taken:
		r.paths.noteReused.Add(1)
		r.scratch.hold(published.tree, len(blocks))
		r.lastTaken = takenRendering{mark: published.mark, seq: note.seq}
	case !inFragment && r.asks != nil:
		r.paths.noteUntouched.Add(1)
		note.asks, note.verdict = readAsks{ids: r.asks}, verdictInsideSchema
		return note
	case stale || r.schema != served:
		r.paths.noteWhole.Add(1)
	default:
		r.paths.noteTouched.Add(1)
	}
	note.contentChanged = r.measure(view, blocks, fragmentChanged, stale, served)
	r.judge(note, blocks, served)
	if taken && note.verdict == verdictInsideSchema {
		r.publish(note.seq, published.rendering, blocks)
	}
	r.finish(blocks, fragmentChanged || stale)
	return note
}

func (r *roomRendering) moveGeneration() {
	cache := &r.resident
	cache.mu.Lock()
	cache.generation++
	cache.entry, cache.flight = nil, nil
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
		for index := 0; index < len(old) && hits < len(changed); index++ {
			if _, hit := changed[old[index].node]; hit {
				hits++
				old[index].id = blockIDOf(view, old[index].node)
				note.touched = append(note.touched, touchedBlock{id: old[index].id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, index)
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
			if _, hit := changed[node]; hit {
				block.id = blockIDOf(view, node)
				note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchChanged})
				scratch.reread = append(scratch.reread, len(next))
			}
			next = append(next, block)
			return true
		}
		block := roomBlock{node: node, id: blockIDOf(view, node)}
		note.touched = append(note.touched, touchedBlock{id: block.id, kind: blockTouchInserted})
		scratch.reread = append(scratch.reread, len(next))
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

func shownBlocks(dst []roomtext.Block, blocks []roomBlock) []roomtext.Block {
	for index := range blocks {
		if !blocks[index].empty {
			dst = append(dst, blocks[index].shows)
		}
	}
	return dst
}

func (r *roomRendering) measure(view *crdt.ApplyView, blocks []roomBlock, replaced, stale bool, served pmdoc.Schema) (contentChanged bool) {
	scratch := &r.scratch
	known := r.asks != nil
	compared := func(dst []roomtext.Block, all []roomBlock) []roomtext.Block {
		if replaced || stale {
			return shownBlocks(dst, all)
		}
		for _, index := range scratch.reread {
			dst = shownBlocks(dst, blocks[index:index+1])
		}
		return dst
	}
	scratch.was = compared(scratch.was[:0], r.blocks)
	again := !known || scratch.droppedAsks
	reread := func(index int) {
		had := len(blocks[index].asks) > 0
		r.readShown(view, blocks, index)
		again = again || had || len(blocks[index].asks) > 0
	}
	if stale {
		for index := range blocks {
			reread(index)
		}
	} else {
		for _, index := range scratch.reread {
			reread(index)
		}
	}
	scratch.now = compared(scratch.now[:0], blocks)
	contentChanged = !known || !roomtext.SameContent(scratch.was, scratch.now)
	if r.schema != served && !stale {
		for index := range blocks {
			reread(index)
		}
	}
	if again {
		r.asks = askUnion(blocks)
	}
	r.schema = served
	return contentChanged
}

func (r *roomRendering) readShown(view *crdt.ApplyView, blocks []roomBlock, index int) {
	node, id := blocks[index].node, blocks[index].id
	block := roomBlock{node: node, id: id}
	if text, isText := node.(*crdt.YXmlText); isText && text.Len() == 0 {
		block.empty = true
		blocks[index] = block
		return
	}
	tree, err := r.readBlock(view, blocks, index)
	if err != nil {
		_, element := node.(*crdt.YXmlElement)
		block.refused, block.unread = err, element
		blocks[index] = block
		return
	}
	block.asks = askIDsOf(tree)
	if _, block.refused = pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{tree}}); block.refused == nil {
		block.shows = roomtext.Of(tree)
	}
	blocks[index] = block
}

func refusalOf(blocks []roomBlock) (unread bool, refused error) {
	shown := false
	for index := range blocks {
		block := &blocks[index]
		shown = shown || !block.empty
		unread = unread || block.unread
		if refused == nil || errors.Is(block.refused, pmdoc.ErrUnknownElement) && !errors.Is(refused, pmdoc.ErrUnknownElement) {
			refused = block.refused
		}
	}
	if !shown {
		_, refused = pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc"})
	}
	return unread, documentSchemaError(refused)
}

func (r *roomRendering) judge(note *commitNote, blocks []roomBlock, schema pmdoc.Schema) {
	unread, refused := refusalOf(blocks)
	note.asks, note.verdict = readAsks{ids: r.asks, partial: unread}, verdictOf(refused)
	r.measureVerdict(note.verdict, schema)
	if refused == nil {
		return
	}
	note.contentChanged = true
	r.asks = nil
	switch {
	case errors.Is(refused, ErrDocOutsideSchema):
		logTo(r.logger).Warn("dispatch: updated document outside Proof schema", "room", r.room, "error", LoggedError(refused))
	case errors.Is(refused, ErrDocNewerContent):
		logTo(r.logger).Warn("dispatch: updated document holds an element this build cannot read", "room", r.room, "error", LoggedError(refused))
	default:
		logTo(r.logger).Error("dispatch: read updated document", "room", r.room, "error", LoggedError(refused))
	}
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
	if rendered == nil || rendered.layout == nil {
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

func (r *roomRendering) finish(blocks []roomBlock, replaced bool) {
	if replaced {
		old := r.blocks
		r.blocks = blocks
		clear(old)
		r.scratch.spare = old[:0]
	}
	kept := int64(0)
	for index := range r.blocks {
		kept += roomHeapPerBlock + int64(r.blocks[index].shows.HeapBytes())
	}
	r.resident.mu.Lock()
	defer r.resident.mu.Unlock()
	r.resident.blockBytes = kept
	r.chargeKeptLocked()
}

func (r *roomRendering) chargeKeptLocked() {
	cache := &r.resident
	kept := cache.blockBytes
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
	mark forkReadMark
	at   textPoint
}

type loadedText struct {
	admissionRendering
	blocks  []roomBlock
	refused error
}

func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, load *residentLoad, loaded loadedText) *roomRendering {
	rendering := &roomRendering{
		room: room, log: log, fragment: live.GetXmlFragment(fragmentName), codec: s.codec, serving: s.serving,
		schema: loaded.schema, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger,
	}
	rendering.chargeKept = func(kept int64) { s.chargeKept(load, kept) }
	rendering.finish(loaded.blocks, true)
	if loaded.refused != nil {
		rendering.measureVerdict(verdictOf(loaded.refused), loaded.schema)
	} else {
		rendering.measureVerdict(verdictInsideSchema, loaded.schema)
		rendering.asks = askUnion(loaded.blocks)
		rendering.publishFirst(loaded)
	}
	listResident(&s.renderings, live, weak.Make(rendering))
	return rendering
}

func (s *Service) readBlocks(live *crdt.Doc, tree *pmdoc.Node) (blocks []roomBlock) {
	reader := roomRendering{paths: &renderPathCounts{}}
	fragment := live.GetXmlFragment(fragmentName)
	live.View(func(view *crdt.ApplyView) {
		blocks = appendChildBlocks(nil, view, fragment)
		reader.scratch.hold(tree, len(blocks))
		for index := range blocks {
			reader.readShown(view, blocks, index)
		}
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
