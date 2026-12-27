package docs

import (
	"encoding/json"
	"flag"
	"maps"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The block-work recorder counts what one agent edit read, copied,
// rendered, streamed and loaded, by top-level block id, which the edit-cost tests read as JSON
// through Service.BlockWorkForTest. An edit is meant to work in proportion to the blocks it
// changes, and the recorder is what says whether it did: it counts at the primitives every path
// goes through rather than at a caller's own idea of its work, so a path that reads or renders
// the whole document shows.
//
// It records in a test binary, never in a server or benchmark run, so instrumentation does
// not enter measured allocations (recordsBlockWork). ApplyOps starts a fresh record through
// startBlockWork; BlockWorkForTest therefore answers one edit's work, not the test's total.
//
// Whole reads/renders and reads of the write's state are also kept on liveWrite for the
// `dispatch: agent edit` log (logAgentEdit). These counters run even with the recorder off,
// at the same counting points as `whole` and forkTreeCounts.read.
//
// Every count is made on the write the work belongs to, which the site that does the work holds:
// the operation's or the batch's write, the version's (joinedLiveWrite), the write a room's commit
// was published from (liveWriteOrigin), or the write that left the shadow a measure renders on.
// The counting points are:
//
//   - the write's recorder (liveWrite.blockWork), for a per-block path: read, copied, rendered and
//     streamed go on it, each a no-op where nothing records.
//   - (*Service).blockWork(), the same recorder reached through the service, for work made
//     outside a write: a room's commit note (rendered, tagged `note`), the version's index (tagged
//     `index`).
//   - liveWrite.countWholeRead and liveWrite.countWholeRender, for the work an edit was meant not
//     to do: a whole read of the document and a whole render of it, each counted just before it is
//     made. A call into pmdoc that renders the document whole inside it - the read-back's renders of
//     the documents it checks - is handed the write's counter (liveWrite.wholeRenders), which pmdoc
//     tells as each of those renders starts.
//   - liveWrite.wholeRenderAt, the site and cause the whole renders counted on the write until it
//     is done are counted with; a render counted with no site named is counted at
//     `renderDocument`, and one with no cause named takes the write's own (liveWrite.wholeCause).
//   - liveWrite.countForkTreeRead, a whole read counted once more as a read of the write's fork,
//     beside forkTreeCounts.read, for the trees an operation reads off it.
//   - the write's recorder's loadedState, for each decode of a stored history.
//
// A shadow's measure runs on whichever goroutine flushes the room, so the write's counts and the
// site and cause they are counted with are read and written under blockWorkScope.mu.

// recordsBlockWork enables recording only when the testing package has registered test.v
// and test.bench names no benchmark. Excluding benchmark runs keeps recorder allocations
// out of their measurements. The result is read once after the test flags are set.
var recordsBlockWork = sync.OnceValue(func() bool {
	if flag.Lookup("test.v") == nil {
		return false
	}
	bench := flag.Lookup("test.bench")
	return bench == nil || bench.Value.String() == ""
})

// blockWorkRecorder is what one path through an agent's edit did, by top-level block id. Its
// methods take a nil receiver, which is a process that records nothing, so a counting point is
// one call and no condition of its own.
type blockWorkRecorder struct {
	mu               sync.Mutex
	read             map[string]int
	copied           map[string]int
	rendered         []blockWorkRenderRow
	readBackRendered map[string]int
	whole            []blockWorkWholeRow
	streamed         []blockWorkPassRow
	loaded           []blockWorkLoadRow
}

// blockWorkRenderRow is one render of one top-level block, with the tag of the site that made it:
// empty for a splice, `index` for the version's index, `note` for the room's commit note.
type blockWorkRenderRow struct {
	Block string `json:"block"`
	Tag   string `json:"tag,omitempty"`
}

// blockWorkWholeRow is one whole read or whole render of a document, with the site that made it
// and the cause the whole path was taken for, empty where there is none.
type blockWorkWholeRow struct {
	Site  string `json:"site"`
	Cause string `json:"cause,omitempty"`
}

// blockWorkPassRow is one streaming pass over the whole document, with the site that made it.
type blockWorkPassRow struct {
	Site string `json:"site"`
}

// blockWorkLoadRow is one decode of a stored history, with the tag of what decoded it: `cold
// load`, `write's stored state` or `shadow`.
type blockWorkLoadRow struct {
	Tag string `json:"tag"`
}

// blockWorkColdLoad tags the decode of a stored history a write with no room of the document
// makes (coldFork, reseatRebuilt).
const blockWorkColdLoad = "cold load"

// blockWorkJSON is the recorder's answer, the shape the tests decode (the doc comment of
// blockWork in edit_cost_helpers_test.go).
type blockWorkJSON struct {
	Read             map[string]int       `json:"read"`
	Copied           map[string]int       `json:"copied"`
	Rendered         []blockWorkRenderRow `json:"rendered"`
	ReadBackRendered map[string]int       `json:"read_back_rendered"`
	Whole            []blockWorkWholeRow  `json:"whole"`
	Streamed         []blockWorkPassRow   `json:"streamed"`
	Loaded           []blockWorkLoadRow   `json:"loaded"`
}

// readBlock records one top-level block read into a *pmdoc.Node, inside a speculation or from the
// write's stored state. A second read of one block is a count of two.
func (r *blockWorkRecorder) readBlock(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.read == nil {
		r.read = map[string]int{}
	}
	r.read[id]++
}

// copiedBlock records one top-level block an operation copied.
func (r *blockWorkRecorder) copiedBlock(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.copied == nil {
		r.copied = map[string]int{}
	}
	r.copied[id]++
}

// renderedBlock records a splice or index render of a top-level block, tagged by its site.
func (r *blockWorkRecorder) renderedBlock(id, tag string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rendered = append(r.rendered, blockWorkRenderRow{Block: id, Tag: tag})
}

// renderedReadBack attributes the render inside ReadBackBlock to its document-level block.
// It counts separately from splice renders recorded by renderedBlock.
func (r *blockWorkRecorder) renderedReadBack(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readBackRendered == nil {
		r.readBackRendered = map[string]int{}
	}
	r.readBackRendered[id]++
}

// wholeDocument records one whole read or whole render of the document, with the site that made
// it and the cause the whole path was taken for.
func (r *blockWorkRecorder) wholeDocument(site, cause string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.whole = append(r.whole, blockWorkWholeRow{Site: site, Cause: cause})
}

// streamedPass records one streaming pass over the whole document, which reads and allocates
// nothing in proportion to it.
func (r *blockWorkRecorder) streamedPass(site string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamed = append(r.streamed, blockWorkPassRow{Site: site})
}

// loadedState records one decode of a stored history, tagged with what decoded it.
func (r *blockWorkRecorder) loadedState(tag string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loaded = append(r.loaded, blockWorkLoadRow{Tag: tag})
}

// encode is what the recorder counted, as the JSON BlockWorkForTest answers, read under the lock
// so a room's own work recorded while the test reads it neither races nor is half seen.
func (r *blockWorkRecorder) encode() []byte {
	answer := blockWorkJSON{}
	if r != nil {
		r.mu.Lock()
		answer = blockWorkJSON{
			Read:             maps.Clone(r.read),
			Copied:           maps.Clone(r.copied),
			Rendered:         slices.Clone(r.rendered),
			ReadBackRendered: maps.Clone(r.readBackRendered),
			Whole:            slices.Clone(r.whole),
			Streamed:         slices.Clone(r.streamed),
			Loaded:           slices.Clone(r.loaded),
		}
		r.mu.Unlock()
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		// Nothing in the record holds a value json cannot write; a failure here is this file's
		// own fault and the test that reads it must say so rather than see an empty record.
		panic("dispatch: encode the block work: " + err.Error())
	}
	return encoded
}

// blockWorkServices is the recorder of every service that has one, keyed weakly so a service a
// test built and let go is collected with its record, as the rooms' listings are (listResident).
// Only a process that records has an entry here.
var blockWorkServices sync.Map // weak.Pointer[Service] -> *blockWorkState

// blockWorkState is what one service keeps for the recorder: the record of the edit running now
// or of the latest one, and the site a test asked this service to render the document whole at
// (SetWholeRenderSiteForTest).
type blockWorkState struct {
	work            atomic.Pointer[blockWorkRecorder]
	wholeRenderSite atomic.Pointer[string]
}

// blockWorkStateOf is s's record, built on the first call. The entry goes when s is collected,
// through a cleanup holding the key alone, so no service is kept alive by being recorded (the
// leak check at the end of this package's tests reports a service nothing shut down).
func (s *Service) blockWorkStateOf() *blockWorkState {
	key := weak.Make(s)
	if held, found := blockWorkServices.Load(key); found {
		return held.(*blockWorkState)
	}
	state := &blockWorkState{}
	if held, loaded := blockWorkServices.LoadOrStore(key, state); loaded {
		return held.(*blockWorkState)
	}
	runtime.AddCleanup(s, func(key weak.Pointer[Service]) { blockWorkServices.Delete(key) }, key)
	return state
}

// blockWork is the recorder s records on, nil in a process that records nothing.
func (s *Service) blockWork() *blockWorkRecorder {
	if !recordsBlockWork() || s == nil {
		return nil
	}
	return s.blockWorkStateOf().work.Load()
}

// startBlockWork starts s's record of one path afresh, so what the recorder answers is that
// path's own work. An edit starts one (startAgentEdit).
func (s *Service) startBlockWork() {
	if !recordsBlockWork() || s == nil {
		return
	}
	s.blockWorkStateOf().work.Store(&blockWorkRecorder{})
}

// BlockWorkForTest is what the block-work recorder counted for the latest agent edit of this
// service, as JSON: the contract is the doc comment of blockWork in edit_cost_helpers_test.go,
// which the edit-cost tests decode it with. It answers an empty record where this process
// records nothing and where no edit has run yet.
func (s *Service) BlockWorkForTest() []byte {
	return s.blockWork().encode()
}

// SetWholeRenderSiteForTest makes edits render whole at `read-back` or `writtenRendering`.
// The recorder must then report that site in `whole`, proving it sees the injected work.
// The empty string disables the control.
func (s *Service) SetWholeRenderSiteForTest(site string) {
	s.blockWorkStateOf().wholeRenderSite.Store(&site)
}

func (s *Service) renderWholeForTest(write *liveWrite, site string, tree pmdoc.ValidSparseDocument) {
	if !recordsBlockWork() || tree.Document() == nil {
		return
	}
	asked := s.blockWorkStateOf().wholeRenderSite.Load()
	if asked == nil || *asked != site {
		return
	}
	defer write.wholeRenderAt(site, "")()
	write.countWholeRender()
	if whole, err := tree.Whole(); err == nil {
		_, _ = documentMarkdownValid(whole)
	}
}

type blockWorkScope struct {
	service *Service
	write   *liveWrite
	mu      sync.Mutex
	site    string
	cause   string
}

// countWholeLoad counts the read and render of a cold load together as one whole-work row,
// at `cold load` with cause `load`. countWhole excludes those components to avoid counting
// them again. A warm write loads nothing and records no such row.
func countWholeLoad(write *liveWrite) {
	write.scope.mu.Lock()
	defer write.scope.mu.Unlock()
	write.loadWhole = true
	write.countWholeWork("load")
	write.blockWork().wholeDocument(blockWorkColdLoad, "load")
}

// countWhole records one whole read or whole render of the document on the write this scope
// stands for and on its service's recorder. The work of a cold write's load is left out: it was
// counted once as the load's own row (countWholeLoad), and the read and render that make it up
// are that row, not two more.
func (c *blockWorkScope) countWhole(site, cause string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countWholeLocked(site, cause)
}

func (c *blockWorkScope) countWholeLocked(site, cause string) {
	if cause == "load" && c.write.loadWhole {
		return
	}
	c.write.countWholeWork(cause)
	c.service.blockWork().wholeDocument(site, cause)
}

// countWholeRead records one whole read of the document on this scope's write.
func (c *blockWorkScope) countWholeRead(site string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cause := c.cause
	if cause == "" {
		cause = c.write.wholeCause()
	}
	c.countWholeLocked(site, cause)
	// A cold write's load is read once: the reads its operations make afterwards are their own
	// work, whatever the load cost (liveWrite.wholeCause).
	c.write.loadCounted = true
}

func (w *liveWrite) blockWork() *blockWorkRecorder {
	if w == nil || w.scope == nil || !recordsBlockWork() {
		return nil
	}
	return w.scope.service.blockWork()
}

func (w *liveWrite) countWholeRead(site string) {
	if w == nil || w.scope == nil {
		return
	}
	w.scope.countWholeRead(site)
}

func (w *liveWrite) countForkTreeRead(site string) {
	if w == nil || w.scope == nil {
		return
	}
	w.forkTreeReads++
	w.scope.countWholeRead(site)
}

func (w *liveWrite) wholeRenderAt(site, cause string) (done func()) {
	if w == nil || w.scope == nil {
		return func() {}
	}
	scope := w.scope
	scope.mu.Lock()
	underSite, underCause := scope.site, scope.cause
	scope.site, scope.cause = site, cause
	scope.mu.Unlock()
	return func() {
		scope.mu.Lock()
		scope.site, scope.cause = underSite, underCause
		scope.mu.Unlock()
	}
}

func (w *liveWrite) countWholeRender() {
	if w == nil || w.scope == nil {
		return
	}
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
	site, cause := w.scope.site, w.scope.cause
	if site == "" {
		site = "renderDocument"
	}
	if cause == "" {
		cause = w.wholeCause()
	}
	w.scope.countWholeLocked(site, cause)
}

func (w *liveWrite) wholeRenders() pmdoc.WholeRenderCount {
	if w == nil {
		return nil
	}
	return w.countWholeRender
}

func (w *liveWrite) shadowRenders() pmdoc.WholeRenderCount {
	if w == nil || w.scope == nil {
		return nil
	}
	scope := w.scope
	return func() {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		scope.countWholeLocked("renderDocument", w.wholeCause())
	}
}
