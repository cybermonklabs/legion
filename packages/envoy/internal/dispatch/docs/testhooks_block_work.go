package docs

import (
	"bytes"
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
// It records in a test binary and not in a server (recordsBlockWork), and a benchmark run
// records nothing at all, so the recorder's own rows never join a measured allocation (gap
// finding 15). Each agent edit starts a fresh record (ApplyOps, through startBlockWork), so what
// BlockWorkForTest answers is one path's work and not the sum of every edit a test made.
//
// Two counts are kept whether or not the recorder records: the whole reads and renders one write
// made, and its reads of its fork, which its `dispatch: agent edit` line reports (logAgentEdit,
// section 15's H13), counted at the very places the recorder counts `whole` and
// forkTreeCounts.read. They are kept on the write (liveWrite), so a server holds them with the
// recorder off.
//
// What counts where. The counting points this file gives are:
//
//   - currentBlockWork(), the recorder of the write running on this goroutine, for a per-block
//     path an edit runs: read, copied, rendered and streamed go on it
//     (currentBlockWork().readBlock(id) and its fellows), each a no-op where nothing records.
//   - (*Service).blockWork(), the same recorder reached through the service, for work made
//     outside a write and away from its goroutine: a room's commit note (rendered, tagged
//     `note`), the version's index (tagged `index`).
//   - countWholeRead(site) and the pmdoc render hook (countWholeRenderInPmdoc), for the work an
//     edit was meant not to do: a whole read of the document and a whole render of it. Both also
//     count on the write, for its log line.
//   - countForkTreeRead(site), the same read counted once more as a read of the write's fork,
//     beside forkTreeCounts.read, for the trees an operation reads off it.
//   - currentBlockWork().loadedState(tag), for each decode of a stored history.
//
// Which write a render belongs to. A whole render is counted inside pmdoc, at the entry every
// render reaches (pmdoc.OnWholeRender), so a render this package does not make itself - the
// read-back's own renders of the document it checks - is counted too. That hook is handed no
// context and no service, and the runtime gives a goroutine no identity of its own, so what says
// which write made the render is the goroutine it runs on: a write registers itself on its
// goroutine while it is open (enterBlockWork) and the hook looks it up there. Every operation of
// a write, its commit and its publish run on the transaction's own goroutine, so the lookup finds
// the write that caused the render.

// recordsBlockWork reports whether this process records block work: a test binary running tests,
// never a server and never a benchmark run, whose allocation measure the recorder's own rows
// would join (the plan's gap finding 15). A test binary is known by the `test.v` flag the testing
// package registers; this file does not import that package itself, since importing it would
// register the `-test.*` flags in the server too. It is read once: the flags a test binary
// registers are set before the first test runs.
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
// makes (coldFork, rebuildFork, reseatRebuilt).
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
// It is separate from renderedBlock so existing splice-render counts keep their meaning.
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

// SetWholeRenderSiteForTest makes every edit of this service from now on render the document
// whole at site, `read-back` or `writtenRendering`, which the recorder must then hold in `whole`
// with that site: section 4's own control, which says the recorder sees a whole render wherever
// one is made. The empty string takes it off.
func (s *Service) SetWholeRenderSiteForTest(site string) {
	s.blockWorkStateOf().wholeRenderSite.Store(&site)
}

// renderWholeForTest renders tree whole where a test asked this service for a whole render at
// site (SetWholeRenderSiteForTest), and does nothing otherwise. The render itself is the point,
// not its markdown: it passes pmdoc's render hook, so the recorder holds it in `whole` tagged
// with this site.
func (s *Service) renderWholeForTest(site string, tree pmdoc.ValidDocument) {
	if !recordsBlockWork() || tree.Node() == nil {
		return
	}
	asked := s.blockWorkStateOf().wholeRenderSite.Load()
	if asked == nil || *asked != site {
		return
	}
	defer wholeRenderAt(site, "")()
	// The control's subject is the render being made, not the markdown it answers.
	_, _ = documentMarkdownValid(tree)
}

// blockWorkScope is the write running on one goroutine: the write a whole read or render made
// there is counted on, the service whose recorder holds it, and the site and cause the renders
// made under it are counted with (wholeRenderAt). site and cause are read and written on that
// goroutine alone.
type blockWorkScope struct {
	service   *Service
	write     *liveWrite
	goroutine uint64
	// under is the scope this one replaced on the goroutine: a transaction writing a second
	// document opens a second write while the first is open.
	under *blockWorkScope
	site  string
	cause string
	// dropped marks a scope whose write finished while another scope stood above it on the
	// goroutine, so the restore below passes it by.
	dropped atomic.Bool
}

// blockWorkScopes is the innermost scope of each goroutine that has one.
var blockWorkScopes sync.Map // uint64 (goroutine) -> *blockWorkScope

// openBlockWorkScopes counts the scopes that stand open, so a process with no write open - and a
// render made with none - pays one atomic load and reads no goroutine number.
var openBlockWorkScopes atomic.Int64

// enterBlockWork registers write on the goroutine opening it, so the whole renders made for it
// inside pmdoc are counted on it (countWholeRenderInPmdoc). finishLiveWrite takes it off again
// (leaveBlockWork).
func (s *Service) enterBlockWork(write *liveWrite) {
	scope := &blockWorkScope{service: s, write: write, goroutine: goroutineID()}
	if held, found := blockWorkScopes.Load(scope.goroutine); found {
		scope.under, _ = held.(*blockWorkScope)
	}
	write.scope = scope
	blockWorkScopes.Store(scope.goroutine, scope)
	openBlockWorkScopes.Add(1)
}

// leaveBlockWork takes write's scope off its goroutine, putting back the scope it replaced. A
// write that finishes while another stands above it is marked dropped instead, and the restore
// passes it by: the writes of one transaction finish in the order they were opened, not in the
// order they were stacked.
func leaveBlockWork(write *liveWrite) {
	scope := write.scope
	if scope == nil {
		return
	}
	write.scope = nil
	openBlockWorkScopes.Add(-1)
	held, found := blockWorkScopes.Load(scope.goroutine)
	top, _ := held.(*blockWorkScope)
	if !found || top != scope {
		scope.dropped.Store(true)
		return
	}
	for under := scope.under; ; under = under.under {
		if under == nil {
			blockWorkScopes.Delete(scope.goroutine)
			return
		}
		if !under.dropped.Load() {
			blockWorkScopes.Store(scope.goroutine, under)
			return
		}
	}
}

// currentBlockWorkScope is the write running on this goroutine, and nil where none is.
func currentBlockWorkScope() *blockWorkScope {
	if openBlockWorkScopes.Load() == 0 {
		return nil
	}
	held, found := blockWorkScopes.Load(goroutineID())
	if !found {
		return nil
	}
	scope, _ := held.(*blockWorkScope)
	return scope
}

// currentBlockWork is the recorder of the write running on this goroutine, which a per-block path
// records on. It is nil where no write runs here and in a process that records nothing, and every
// method of the recorder takes a nil receiver.
func currentBlockWork() *blockWorkRecorder {
	if !recordsBlockWork() {
		return nil
	}
	scope := currentBlockWorkScope()
	if scope == nil {
		return nil
	}
	return scope.service.blockWork()
}

// countWholeLoad counts a cold write's load as one whole row, at the site `cold load` with the
// cause `load`: the read of the document it decoded from the store and the render of that same
// document are that one row's work, counted here together (the plan's section 6, "A cold edit",
// and H13's `whole_renders`), so neither is counted again where it runs (countWhole). A write
// that copies a room loads nothing and counts nothing here.
func countWholeLoad(write *liveWrite) {
	write.loadWhole = true
	write.countWholeWork("load")
	currentBlockWork().wholeDocument(blockWorkColdLoad, "load")
}

// countWhole records one whole read or whole render of the document on the write this scope
// stands for and on its service's recorder. The work of a cold write's load is left out: it was
// counted once as the load's own row (countWholeLoad), and the read and render that make it up
// are that row, not two more.
func (c *blockWorkScope) countWhole(site, cause string) {
	if cause == "load" && c.write.loadWhole {
		return
	}
	c.write.countWholeWork(cause)
	c.service.blockWork().wholeDocument(site, cause)
}

// countWholeRead records one whole read of a document at site - the reader this package calls
// there, treeOf, treeOfUnshared, ReadInTransaction or ReadUnshared - on the write running on this
// goroutine. A read made outside a write is counted on no write and on no recorder: the record is
// one edit's work.
func countWholeRead(site string) {
	if scope := currentBlockWorkScope(); scope != nil {
		scope.countWholeRead(site)
	}
}

// countWholeRead records one whole read of the document on this scope's write.
func (c *blockWorkScope) countWholeRead(site string) {
	cause := c.cause
	if cause == "" {
		cause = c.write.wholeCause()
	}
	c.countWhole(site, cause)
	// A cold write's load is read once: the reads its operations make afterwards are their own
	// work, whatever the load cost (liveWrite.wholeCause).
	c.write.loadCounted = true
}

// countForkTreeRead records one tree read off the write's fork: a whole read of the document
// (countWholeRead) and one more read of the fork on the write itself, beside the service-wide
// count (forkTreeCounts.read), for the `fork_reads` of its log line. It is one lookup of the
// goroutine's write for the two counts.
func countForkTreeRead(site string) {
	scope := currentBlockWorkScope()
	if scope == nil {
		return
	}
	scope.write.forkTreeReads++
	scope.countWholeRead(site)
}

// wholeRenderAt names the site the whole renders made until the returned function runs are
// counted at, and the cause they are made for where their caller knows one: the renders made
// under it are this package's own calls into the renderer, which know where they are. A render
// made with no site named is counted at pmdoc's own entry, and one with no cause named takes the
// write's own (liveWrite.wholeCause). It does nothing where no write runs on this goroutine.
func wholeRenderAt(site, cause string) (done func()) {
	scope := currentBlockWorkScope()
	if scope == nil {
		return func() {}
	}
	underSite, underCause := scope.site, scope.cause
	scope.site, scope.cause = site, cause
	return func() { scope.site, scope.cause = underSite, underCause }
}

// countWholeRenderInPmdoc counts one render pmdoc made (pmdoc.OnWholeRender), on the write
// running on this goroutine: a render this package did not make itself - the read-back's own
// renders of the document it checks - is counted here and nowhere else.
func countWholeRenderInPmdoc() {
	scope := currentBlockWorkScope()
	if scope == nil {
		return
	}
	site, cause := scope.site, scope.cause
	if site == "" {
		site = "renderDocument"
	}
	if cause == "" {
		cause = scope.write.wholeCause()
	}
	scope.countWhole(site, cause)
}

func init() {
	// One hook for the process, installed whether or not the recorder records: the counts an
	// edit's log line reports are kept with the recorder off.
	pmdoc.OnWholeRender(countWholeRenderInPmdoc)
}

// goroutineID is the number the runtime gives the goroutine this runs on, read from the first
// line runtime.Stack writes for it ("goroutine 18 [running]:"). The runtime exports no other way
// to tell one goroutine from another, and a render inside pmdoc reaches neither a context nor a
// service: what says which write made it is the goroutine it runs on. A line this cannot read
// answers 0, which every such goroutine shares.
func goroutineID() uint64 {
	var line [32]byte
	written := runtime.Stack(line[:], false)
	digits, found := bytes.CutPrefix(line[:written], []byte("goroutine "))
	if !found {
		return 0
	}
	number := uint64(0)
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			break
		}
		number = number*10 + uint64(digit-'0')
	}
	return number
}
