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
	sizeHolds *heldSizes

	rendering *layoutRendering
	fragment  *crdt.YXmlFragment
	blocks    []roomBlock
	asks      map[string]struct{}
	seq       uint64
	lastTaken takenRendering
	scratch   noteScratch
	notes     [][]byte
	resident  residentRendering
	verdict   atomic.Int32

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

// String is the word a commit note's JSON gives the verdict.
func (v schemaVerdict) String() string {
	switch v {
	case verdictInsideSchema:
		return "inside"
	case verdictOutsideSchema:
		return "outside"
	}
	return "unknown"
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
	return schemaVerdict(rendering.verdict.Load()), nil
}

type layoutRendering struct {
	markdown string
	layout   *pmdoc.Layout
	offsets  []pmdoc.BlockOffset
}

func layoutRenderingWith(markdown string, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout) *layoutRendering {
	if offsets == nil {
		offsets = []pmdoc.BlockOffset{}
	}
	return &layoutRendering{markdown: markdown, offsets: offsets, layout: layout}
}

type renderPathCounts struct {
	noteReused         atomic.Uint64
	noteRendered       atomic.Uint64
	noteIncremental    atomic.Uint64
	noteUntouched      atomic.Uint64
	noteUnkept         atomic.Uint64
	beforeFromRoom     atomic.Uint64
	beforeFromWrite    atomic.Uint64
	beforeRendered     atomic.Uint64
	residentReadBuilds atomic.Uint64
	residentReadJoins  atomic.Uint64
	readSpellings      atomic.Uint64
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
	id   string
	kind blockTouch
}

type blockTouch uint8

const (
	blockTouchChanged blockTouch = iota + 1
	blockTouchInserted
	blockTouchDeleted
)

// String is the word a commit note's JSON gives the touch.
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

// MarshalJSON writes the note as {"seq", "contentChanged", "asks", "verdict", "touched"}: asks
// sorted, touched sorted by kind and then id, and each an array even when empty.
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

type commitHooks struct {
	afterCommitNote            atomic.Pointer[func(room string, note []byte)]
	afterClassDelivered        atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, logged crdt.LoggedUpdate, note *commitNote)]
	afterClassQueued           atomic.Pointer[func(room string, cursor *roomCursor, seq uint64, contentChanged, stored bool)]
	afterForkPointPosition     atomic.Pointer[func(room string)]
	beforeReadPointDrain       atomic.Pointer[func(room string)]
	beforeResidentBuildPublish atomic.Pointer[func(room string)]
	beforeStoredTextCounts     atomic.Pointer[func(room string)]
}

func (r *roomRendering) note(txn *crdt.Transaction, view *crdt.ApplyView) (value any) {
	r.seq++
	note := &commitNote{seq: r.seq}
	moved := false
	fragment := r.fragment
	defer func() {
		if recovered := recover(); recovered != nil {
			if !moved {
				r.moveGeneration()
			}
			r.rendering, r.asks = nil, nil
			r.verdict.Store(int32(verdictUnknown))
			r.blocks = appendChildBlocks(nil, view, fragment)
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
	r.adoptReadSpelling()
	if inFragment {
		r.sizeHolds.noteCommit(view, fragment)
		r.moveGeneration()
	}
	moved = true

	before := r.rendering
	blocks, stale := r.touch(view, fragment, fragmentChanged, note)
	published, taken := r.publishedOn(txn, view)
	switch {
	case stale:
	case taken:
		if r.rereadAsks(view, blocks) {
			r.paths.noteReused.Add(1)
			r.take(note, before, published.rendering)
			r.lastTaken = takenRendering{mark: published.mark, seq: note.seq}
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	case !inFragment && before != nil:
		r.paths.noteUntouched.Add(1)
		note.asks, note.verdict = r.asks, verdictInsideSchema
		return note
	case before != nil && len(note.touched) <= maxTouchedBlocks:
		if spliced, readsBack := r.splice(view, blocks, before); spliced != nil && r.rereadAsks(view, blocks) {
			r.paths.noteIncremental.Add(1)
			if readsBack {
				r.take(note, before, spliced)
			} else {
				r.unkept(note, before, spliced.markdown)
			}
			r.finish(blocks, fragmentChanged, inFragment)
			return note
		}
	}
	reread := r.scratch.reread
	if stale {
		blocks, reread = r.childBlocks(view, fragment), nil
	}
	r.renderWhole(view, fragment, blocks, reread, note, before)
	r.finish(blocks, fragmentChanged || stale, inFragment)
	return note
}

func (r *roomRendering) moveGeneration() {
	cache := &r.resident
	cache.mu.Lock()
	cache.generation++
	cache.entry, cache.rendering, cache.flight, cache.spelled = nil, nil, nil, nil
	cache.mu.Unlock()
}

func (r *roomRendering) adoptReadSpelling() {
	if r.rendering != nil {
		return
	}
	cache := &r.resident
	cache.mu.Lock()
	spelled := cache.spelled
	cache.mu.Unlock()
	if spelled != nil {
		r.rendering = spelled
	}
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

func (r *roomRendering) take(note *commitNote, before, rendering *layoutRendering) {
	if before != nil && before != rendering && before.markdown == rendering.markdown {
		kept := *rendering
		kept.markdown = before.markdown
		rendering = &kept
	}
	note.contentChanged = before == nil || before.markdown != rendering.markdown
	note.asks, note.verdict = r.asks, verdictInsideSchema
	r.rendering = rendering
	r.verdict.Store(int32(verdictInsideSchema))
}

func (r *roomRendering) unkept(note *commitNote, before *layoutRendering, markdown string) {
	r.paths.noteUnkept.Add(1)
	note.contentChanged = before == nil || before.markdown != markdown
	note.asks, note.verdict = r.asks, verdictInsideSchema
	r.rendering = nil
	r.verdict.Store(int32(verdictInsideSchema))
}

func (r *roomRendering) splice(view *crdt.ApplyView, blocks []roomBlock, before *layoutRendering) (*layoutRendering, bool) {
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			return nil, false
		}
	}
	read := func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(blocks) {
			return nil, pmdoc.ErrSchema
		}
		return r.readBlock(view, blocks, index)
	}
	markdown, offsets, layout, ok, readsBack := before.layout.SpliceUnsearched(before.markdown, before.offsets, r.scratch.runs, read)
	if !ok {
		return nil, false
	}
	return layoutRenderingWith(markdown, offsets, layout), readsBack
}

func (r *roomRendering) renderWhole(view *crdt.ApplyView, fragment *crdt.YXmlFragment, blocks []roomBlock, reread []int, note *commitNote, before *layoutRendering) {
	r.paths.noteRendered.Add(1)
	tree, err := pmdoc.ReadInView(view, fragment)
	var valid pmdoc.ValidDocument
	if err == nil {
		valid, err = pmdoc.ValidateReadDocument(tree)
	}
	reading := make(map[int]bool, len(reread))
	if err == nil && blocksAlign(tree, blocks) {
		for _, index := range reread {
			reading[index] = true
		}
	}
	var markdown string
	var offsets []pmdoc.BlockOffset
	var layout *pmdoc.Layout
	readsBack := false
	if err == nil {
		markdown, offsets, layout, readsBack, err = valid.RenderUnsearchedReading(func(index int) bool { return reading[index] })
		countDocumentRender(markdown)
	}
	if err != nil {
		err = documentSchemaError(err)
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
		r.verdict.Store(int32(verdict))
		note.contentChanged, note.asks, note.verdict = true, nil, verdict
		return
	}
	r.asks = asksOfTree(view, blocks, tree)
	if !readsBack || holdsUnreadCandidate(tree, reading) {
		r.unkept(note, before, markdown)
		return
	}
	r.take(note, before, layoutRenderingWith(markdown, offsets, layout))
}

func holdsUnreadCandidate(tree *pmdoc.Node, reading map[int]bool) bool {
	for index, block := range tree.Children {
		if !reading[index] && pmdoc.HoldsCandidate(block) {
			return true
		}
	}
	return false
}

func blocksAlign(tree *pmdoc.Node, blocks []roomBlock) bool {
	if tree == nil || len(tree.Children) != len(blocks) {
		return false
	}
	for _, block := range blocks {
		if _, element := block.node.(*crdt.YXmlElement); !element {
			return false
		}
	}
	return true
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
		blocks[index].asks = asks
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
		}
		if r.hooks != nil {
			if hook := r.hooks.afterClassDelivered.Load(); hook != nil {
				(*hook)(r.room, r.cursor, seq, entry, note)
			}
		}
		if r.classify == nil || (seq == 0 && len(entry.Parked) == 0) {
			continue
		}
		settled, credited, made := r.classify(entry, seq, contentChanged, asks)
		target := &through
		if seq > split {
			target = &after
		}
		target.settles = target.settles || settled
		target.changed = target.changed || credited
		target.local = target.local || made
	}
	return through, after
}

type pointRead struct {
	mark     forkReadMark
	markdown *string
}

func (s *Service) keepRendering(room string, live *crdt.Doc, log *crdt.UpdateLog, loaded *layoutRendering, tree *pmdoc.Node, renderErr error) *roomRendering {
	fragment := live.GetXmlFragment(fragmentName)
	rendering := &roomRendering{room: room, log: log, fragment: fragment, paths: &s.renderPaths, hooks: &s.commitHooks, logger: s.logger}
	rendering.rendering, rendering.resident.rendering = loaded, loaded
	verdict := verdictUnknown
	switch {
	case loaded != nil, renderErr == nil && tree != nil:
		verdict = verdictInsideSchema
	case renderErr != nil:
		verdict = verdictOf(renderErr)
	}
	rendering.verdict.Store(int32(verdict))
	live.View(func(view *crdt.ApplyView) {
		blocks := appendChildBlocks(nil, view, fragment)
		rendering.blocks = blocks
		if verdict == verdictInsideSchema {
			rendering.asks = asksOfTree(view, blocks, tree)
		}
	})
	listResident(&s.renderings, live, weak.Make(rendering))
	return rendering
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
