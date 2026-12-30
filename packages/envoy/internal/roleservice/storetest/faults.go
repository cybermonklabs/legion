package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// Call names one call of a store, such as {"Mail.Read", <subject>}. Key is empty for a call without one.
type Call struct{ Name, Key string }

// Writes says whether the call changes the store.
func (c Call) Writes() bool {
	_, does, _ := strings.Cut(c.Name, ".")
	return slices.Contains([]string{"Write", "Delete", "Put", "End", "EndStray", "Store", "Push", "Take"}, does)
}

func (c Call) expects() bool {
	store, does, _ := strings.Cut(c.Name, ".")
	return c.Name == "Mail.Put" || (does == "Write" || does == "Delete") && slices.Contains([]string{"Leases", "Links", "Outcomes"}, store)
}

// Hook decides what becomes of a call. do makes the call and says whether it failed. The engine gets the
// error that the hook returns, and without one the answer of the call, which the hook has made then. The
// hook may keep do and make the call later. The two calls of Projects have no
// error, and give Unknown for one.
type Hook = func(ctx context.Context, call Call, do func() error) error

// Around gives stores whose every call goes through hook.
func Around(stores roleservice.Stores, hook Hook) roleservice.Stores {
	stores.Leases = aroundBucket{stores.Leases, "Leases", hook}
	stores.Links = aroundLinks{aroundBucket{stores.Links, "Links", hook}, stores.Links}
	stores.Outcomes = aroundBucket{stores.Outcomes, "Outcomes", hook}
	stores.Held = aroundHeld{stores.Held, hook}
	stores.Mail = aroundMail{stores.Mail, hook}
	stores.Groups = aroundGroups{stores.Groups, hook}
	stores.Presence = aroundPresence{stores.Presence, hook}
	stores.Marks = aroundMarks{stores.Marks, hook}
	stores.Projects = aroundProjects{stores.Projects, hook}
	stores.Notices = aroundNotices{stores.Notices, hook}
	return stores
}

func around[T any](ctx context.Context, hook Hook, call Call, do func() (T, error)) (T, error) {
	var answer, none T
	if err := hook(ctx, call, func() (err error) { answer, err = do(); return err }); err != nil {
		return none, err
	}
	return answer, nil
}

type aroundBucket struct {
	roleservice.Bucket
	name string
	hook Hook
}

func (b aroundBucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	return around(ctx, b.hook, Call{b.name + ".Read", key}, func() (roleservice.Record, error) { return b.Bucket.Read(ctx, key) })
}

func (b aroundBucket) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	return changes(ctx, b.hook, Call{b.name + ".Write", key}, func() (bool, error) { return b.Bucket.Write(ctx, key, value, read) })
}

func (b aroundBucket) Delete(ctx context.Context, key string, read uint64) (bool, error) {
	return changes(ctx, b.hook, Call{b.name + ".Delete", key}, func() (bool, error) { return b.Bucket.Delete(ctx, key, read) })
}

func changes(ctx context.Context, hook Hook, call Call, do func() (bool, error)) (bool, error) {
	landed, err := around(ctx, hook, call, do)
	if errors.Is(err, rolemailbox.ErrThere) {
		return false, nil
	}
	return landed, err
}

func (b aroundBucket) Keys(ctx context.Context, filter string) ([]string, error) {
	return around(ctx, b.hook, Call{b.name + ".Keys", filter}, func() ([]string, error) { return b.Bucket.Keys(ctx, filter) })
}

type aroundLinks struct {
	aroundBucket
	links roleservice.LinkStore
}

func (l aroundLinks) Identity(ctx context.Context) (string, error) {
	return around(ctx, l.hook, Call{Name: l.name + ".Identity"}, func() (string, error) { return l.links.Identity(ctx) })
}

type aroundHeld struct {
	roleservice.HeldLeases
	hook Hook
}

func (h aroundHeld) All(ctx context.Context) (map[string][]byte, error) {
	return around(ctx, h.hook, Call{Name: "Held.All"}, func() (map[string][]byte, error) { return h.HeldLeases.All(ctx) })
}

type aroundMail struct {
	rolemailbox.Store
	hook Hook
}

func (m aroundMail) Identity(ctx context.Context, of rolemailbox.Name) (string, error) {
	return around(ctx, m.hook, Call{"Mail.Identity", string(of)}, func() (string, error) { return m.Store.Identity(ctx, of) })
}

func (m aroundMail) Put(ctx context.Context, subject string, meta map[string]string, body []byte) error {
	return m.hook(ctx, Call{"Mail.Put", subject}, func() error { return m.Store.Put(context.WithoutCancel(ctx), subject, meta, body) })
}

func (m aroundMail) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	return around(ctx, m.hook, Call{"Mail.Read", subject}, func() (rolemailbox.Copy, error) { return m.Store.Read(ctx, subject) })
}

func (m aroundMail) Subjects(ctx context.Context, of rolemailbox.Name) ([]string, error) {
	return around(ctx, m.hook, Call{"Mail.Subjects", string(of)}, func() ([]string, error) { return m.Store.Subjects(ctx, of) })
}

func (m aroundMail) Parts(ctx context.Context) []rolemailbox.Part {
	parts, err := around(ctx, m.hook, Call{Name: "Mail.Parts"}, func() ([]rolemailbox.Part, error) { return m.Store.Parts(ctx), nil })
	if err != nil {
		return []rolemailbox.Part{{Err: err}}
	}
	return parts
}

func (m aroundMail) End(ctx context.Context, subject string, sequence uint64) error {
	return m.hook(ctx, Call{"Mail.End", subject}, func() error { return m.Store.End(context.WithoutCancel(ctx), subject, sequence) })
}

func (m aroundMail) EndStray(ctx context.Context, part int, subject string, keep func(c rolemailbox.Copy) bool) error {
	return m.hook(ctx, Call{"Mail.EndStray", subject}, func() error { return m.Store.EndStray(context.WithoutCancel(ctx), part, subject, keep) })
}

type aroundGroups struct {
	roleservice.GroupRecords
	hook Hook
}

func (g aroundGroups) Read(ctx context.Context) (roleservice.Groups, error) {
	return around(ctx, g.hook, Call{Name: "Groups.Read"}, func() (roleservice.Groups, error) { return g.GroupRecords.Read(ctx) })
}

type aroundPresence struct {
	roleservice.Presence
	hook Hook
}

func (p aroundPresence) Read(ctx context.Context, session, process string) (rolelease.Presence, error) {
	return around(ctx, p.hook, Call{"Presence.Read", session + "." + process}, func() (rolelease.Presence, error) { return p.Presence.Read(ctx, session, process) })
}

func (p aroundPresence) Known(ctx context.Context) (map[roleservice.Process]bool, error) {
	return around(ctx, p.hook, Call{Name: "Presence.Known"}, func() (map[roleservice.Process]bool, error) { return p.Presence.Known(ctx) })
}

type aroundMarks struct {
	roleservice.Marks
	hook Hook
}

func (m aroundMarks) Read(ctx context.Context, name rolelease.MarkName) (rolelease.Mark, error) {
	return around(ctx, m.hook, Call{"Marks.Read", name.Owner + "." + name.Session}, func() (rolelease.Mark, error) { return m.Marks.Read(ctx, name) })
}

func (m aroundMarks) All(ctx context.Context) (roleservice.AllMarks, error) {
	return around(ctx, m.hook, Call{Name: "Marks.All"}, func() (roleservice.AllMarks, error) { return m.Marks.All(ctx) })
}

type aroundProjects struct {
	roleservice.Projects
	hook Hook
}

func (p aroundProjects) Public(ctx context.Context, project string) rolelease.Answer {
	answer, _ := around(ctx, p.hook, Call{"Projects.Public", project}, func() (rolelease.Answer, error) { return p.Projects.Public(ctx, project), nil })
	return answer
}

func (p aroundProjects) AllPublic(ctx context.Context) rolelease.Answer {
	answer, _ := around(ctx, p.hook, Call{Name: "Projects.AllPublic"}, func() (rolelease.Answer, error) { return p.Projects.AllPublic(ctx), nil })
	return answer
}

type aroundNotices struct {
	roleservice.Notices
	hook Hook
}

func (n aroundNotices) Store(ctx context.Context, subject, id string, body []byte) error {
	return n.hook(ctx, Call{"Notices.Store", id}, func() error { return n.Notices.Store(ctx, subject, id, body) })
}

func (n aroundNotices) Push(ctx context.Context, subject string, body []byte) error {
	return n.hook(ctx, Call{"Notices.Push", subject}, func() error { return n.Notices.Push(ctx, subject, body) })
}

// Fault is what becomes of the one call that Faults breaks.
type Fault string

const (
	// Refused lets nothing land, and the engine hears it: another write of the record came first, the
	// mailbox is full, or a read fails.
	Refused Fault = "is refused"
	// AnswerLost lets a write land and loses its answer.
	AnswerLost Fault = "lands and its answer is lost"
	// NothingLanded loses the call and its answer.
	NothingLanded Fault = "is lost"
	// LandsLate loses the answer, and the write lands only after the next read.
	LandsLate Fault = "lands after the next read and its answer is lost"
	// LandsAndIsRefused lets a write that expects a revision land, and the engine hears that another one came
	// first, as from a leader that the other servers no longer follow.
	LandsAndIsRefused Fault = "lands and is refused"
	// Dies ends the service after the call. No later call of it reaches a store.
	Dies Fault = "is the last one of the service"
)

// FaultsOf are the faults that a call can have. A read lands nothing, so each way to lose its answer is one.
func FaultsOf(call Call) []Fault {
	if !call.Writes() {
		return []Fault{Refused, NothingLanded, Dies}
	}
	faults := []Fault{Refused, AnswerLost, NothingLanded, LandsLate, Dies}
	if call.expects() {
		faults = append(faults, LandsAndIsRefused)
	}
	return faults
}

var errLost = fmt.Errorf("%w: the answer was lost", rolemailbox.ErrTryAgain)

// Faults notes each call that an engine makes of its stores, and breaks one of them.
type Faults struct {
	world *World
	nth   int
	fault Fault

	mu    sync.Mutex
	calls []Call
	late  func() error
	lost  bool
	dead  bool
}

// Break breaks the nth call, counted from 0, of the stores that Stores gives. It breaks none if nth is
// below 0.
func (w *World) Break(nth int, fault Fault) *Faults { return &Faults{world: w, nth: nth, fault: fault} }

// Stores are those of the world with the fault in them.
func (f *Faults) Stores() roleservice.Stores { return Around(f.world.Stores(), f.hook) }

// Calls are the calls so far.
func (f *Faults) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// Dead says whether the service has died, so that nobody hears its answer.
func (f *Faults) Dead() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dead
}

// Lost says whether a write that had to land late has not.
func (f *Faults) Lost() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lost
}

func (f *Faults) hook(_ context.Context, call Call, do func() error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dead {
		return errLost
	}
	f.calls = append(f.calls, call)
	if len(f.calls)-1 != f.nth {
		err := do()
		if f.late != nil && !call.Writes() {
			f.lost = errors.Is(f.late(), rolemailbox.ErrTryAgain)
			f.late = nil
		}
		return err
	}
	switch f.fault {
	case Refused:
		return f.refuse(call, do)
	case AnswerLost:
		_ = do()
	case LandsAndIsRefused:
		_ = do()
		return rolemailbox.ErrThere
	case LandsLate:
		f.late, f.lost = do, true
	case Dies:
		_ = do()
		f.dead = true
	}
	return errLost
}

func (f *Faults) refuse(call Call, do func() error) error {
	store, does, _ := strings.Cut(call.Name, ".")
	buckets := map[string]*Bucket{"Leases": &f.world.Leases, "Links": &f.world.Links, "Outcomes": &f.world.Outcomes}
	switch bucket := buckets[store]; {
	case bucket != nil && call.Writes():
		bucket.touch(call.Key)
		return do()
	case call.Name == "Mail.Put":
		return rolemailbox.ErrFull
	case call.Name == "Mail.Read":
		return rolemailbox.ErrUnreadable
	case store == "Mail":
		return errLost
	}
	return errors.New(store + " refuses to " + strings.ToLower(does))
}
