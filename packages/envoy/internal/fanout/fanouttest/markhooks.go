package fanouttest

import (
	"sync"

	"github.com/sjawhar/envoy/internal/fanout/store"
)

// MarkHooks are a test's holds of a marks store adapter's writes, which its Hooks set on
// store.MarksConfig.Hooks: each hold names the session whose write it holds.
type MarkHooks struct {
	mu        sync.Mutex
	writeBack map[string]*Hold
	record    map[string]*Hold
	pastTime  map[string]*PastTimeout
	drops     map[string]int
}

// NewMarkHooks are MarkHooks that hold nothing until a hold is set.
func NewMarkHooks() *MarkHooks {
	return &MarkHooks{writeBack: map[string]*Hold{}, record: map[string]*Hold{}, pastTime: map[string]*PastTimeout{}, drops: map[string]int{}}
}

// Hooks are h's seams, for store.MarksConfig.Hooks.
func (h *MarkHooks) Hooks() store.MarkWriteHooks {
	return store.MarkWriteHooks{
		BeforeWriteBack:    func(sid string) { h.take(h.writeBack, sid).wait() },
		BeforeRecordWrite:  func(sid string) { h.take(h.record, sid).wait() },
		TimeOutRecordWrite: h.timeOut,
		DropRecordAnswer:   h.drop,
		AfterRecordRead:    h.afterRead,
	}
}

// Hold is one held write: Held is closed once the write reaches the hold, and Release lets it go
// on.
type Hold struct {
	held, released chan struct{}
	once           sync.Once
}

func newHold() *Hold { return &Hold{held: make(chan struct{}), released: make(chan struct{})} }

// Held is closed once the held write has reached its hold.
func (h *Hold) Held() <-chan struct{} { return h.held }

// Release lets the held write go on.
func (h *Hold) Release() { h.once.Do(func() { close(h.released) }) }

// wait marks the hold reached and waits for its release; a nil hold holds nothing.
func (h *Hold) wait() {
	if h == nil {
		return
	}
	close(h.held)
	<-h.released
}

// take is the hold of sid in holds, removed so it holds one write, or nil for none.
func (h *MarkHooks) take(holds map[string]*Hold, sid string) *Hold {
	h.mu.Lock()
	defer h.mu.Unlock()
	hold := holds[sid]
	delete(holds, sid)
	return hold
}

// HoldBeforeWriteBack holds sid's next write-back of a refused create's copy before it is written
// (store.Marks.WriteBack), until the hold's release.
func (h *MarkHooks) HoldBeforeWriteBack(sid string) *Hold {
	return h.set(h.writeBack, sid)
}

// HoldRecordWrite holds sid's next record put between its copy write and the put
// (store.Marks.Write), before it reaches envoy_session_marks, until the hold's release.
func (h *MarkHooks) HoldRecordWrite(sid string) *Hold {
	return h.set(h.record, sid)
}

func (h *MarkHooks) set(holds map[string]*Hold, sid string) *Hold {
	h.mu.Lock()
	defer h.mu.Unlock()
	hold := newHold()
	holds[sid] = hold
	return hold
}

// PastTimeout is a record put held past its timeout (HoldRecordWritePastTheTimeout): Held is
// closed once the adapter answered the put Unknown and kept it, and Read once a leader read of the
// record answered after it, right after which the adapter sends the kept put, unless a resend of
// the put sent it first.
type PastTimeout struct {
	held, read chan struct{}
	readOnce   sync.Once
}

// Held is closed once the put is kept unsent.
func (p *PastTimeout) Held() <-chan struct{} { return p.held }

// Read is closed once a leader read of the record answered after the put was kept.
func (p *PastTimeout) Read() <-chan struct{} { return p.read }

// HoldRecordWritePastTheTimeout holds sid's next record put past its timeout: the adapter answers
// it Unknown without sending it, keeps it, and sends it at the first resend of that put, ahead of
// it on the same connection, or right after the next leader read of the record answers.
func (h *MarkHooks) HoldRecordWritePastTheTimeout(sid string) *PastTimeout {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := &PastTimeout{held: make(chan struct{}), read: make(chan struct{})}
	h.pastTime[sid] = p
	return p
}

func (h *MarkHooks) timeOut(sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.pastTime[sid]
	if !ok || p.isHeld() {
		return false
	}
	close(p.held)
	return true
}

func (p *PastTimeout) isHeld() bool {
	select {
	case <-p.held:
		return true
	default:
		return false
	}
}

func (h *MarkHooks) afterRead(sid string) {
	h.mu.Lock()
	p, ok := h.pastTime[sid]
	h.mu.Unlock()
	if ok && p.isHeld() {
		p.readOnce.Do(func() { close(p.read) })
	}
}

// DropRecordAnswers has the adapter answer the first n puts of sid's record Unknown in place of
// their answers, the stream's or, for a create, the guard's, each put sent as it would be.
func (h *MarkHooks) DropRecordAnswers(sid string, n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drops[sid] = n
}

func (h *MarkHooks) drop(sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.drops[sid] == 0 {
		return false
	}
	h.drops[sid]--
	return true
}
