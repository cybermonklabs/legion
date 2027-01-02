package storetest

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/rolelease"
)

// World is every store of the role service in memory, with a clock that a test moves. The service
// serves both groups. An outcome goes as rolelease.CopyAge passes after its last write, and a notice
// with the id of one stored in the last contracts.DeliveryDuplicateWindow is not stored again, as on
// NATS.
type World struct {
	Leases, Links, Outcomes Bucket
	Mail                    *rolemailboxtest.Store

	mu       sync.Mutex
	clock    func() time.Time
	passed   time.Duration
	groups   roleservice.Groups
	behind   time.Duration
	presence map[roleservice.Process]rolelease.Presence
	since    time.Time
	marks    map[string]rolelease.Mark
	public   map[string]rolelease.Answer
	notices  []Notice
	noticed  map[string]time.Time
	pushes   []Notice
	wait     time.Duration
	taken    map[string]int
	holders  []StoredHolderMark
	sequence uint64
}

// StoredHolderMark is a mark of a change of a role's holder, with the sequence under which the world stored it.
type StoredHolderMark struct {
	Sequence uint64
	roleservice.HolderMove
}

// Notice is a message that the service sent on its own. ID is empty for one that nobody keeps.
type Notice struct {
	Subject, ID string
	Body        []byte
}

const (
	mailRoom  = 1 << 30
	maxAnswer = 1 << 20
)

// NewWorld starts at this time, which stands until Pass moves it. The store of presences is an hour old.
func NewWorld(now time.Time) *World { return NewWorldOn(func() time.Time { return now }) }

// NewWorldOn is a world whose time runs with clock.
func NewWorldOn(clock func() time.Time) *World {
	w := &World{
		clock: clock, since: clock().Add(-time.Hour), presence: map[roleservice.Process]rolelease.Presence{},
		marks: map[string]rolelease.Mark{}, public: map[string]rolelease.Answer{}, taken: map[string]int{}, noticed: map[string]time.Time{},
	}
	w.groups.Small.Side, w.groups.Rest.Side = roleservice.SideService, roleservice.SideService
	w.Mail = rolemailboxtest.NewStore(w.Now, mailRoom)
	w.Outcomes.Ages(w.Now, rolelease.CopyAge)
	return w
}

// Engine is an engine on this world. Each call gives another one on the same stores.
func (w *World) Engine() *roleservice.Engine { return w.EngineOn(w.Stores()) }

// EngineOn is an engine on these stores with the clock of this world.
func (w *World) EngineOn(stores roleservice.Stores) *roleservice.Engine {
	return roleservice.New(stores, roleservice.Options{Now: w.Now, Logger: slog.New(slog.DiscardHandler), Signals: roleservice.NewSignals(metrics.New()), Charge: w.charge})
}

func (w *World) Stores() roleservice.Stores {
	return roleservice.Stores{
		Leases: &w.Leases, Links: &w.Links, Outcomes: &w.Outcomes, Held: &w.Leases, Mail: w.Mail, MaxAnswer: maxAnswer,
		Groups: groups{w}, Presence: presences{w}, Marks: marks{w}, Projects: projects{w}, Notices: notices{w}, Holders: holders{w},
	}
}

func (w *World) Now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.time()
}

func (w *World) time() time.Time { return w.clock().Add(w.passed) }

// Pass moves the clock.
func (w *World) Pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.passed += d
}

// Serve sets who serves the roles. The store's clock is the engine's, less what StoreBehind says.
func (w *World) Serve(groups roleservice.Groups) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.groups = groups
}

// StoreBehind sets how far the store's clock is behind the engine's.
func (w *World) StoreBehind(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.behind = d
}

// Seen writes the presence of a process now, in a record that does not say what the process takes.
func (w *World) Seen(session, process string) { w.seen(session, process, rolelease.Modes{}) }

// SeenTaking writes the presence of a process now, with the delivery modes that it takes.
func (w *World) SeenTaking(session, process string, modes ...string) {
	w.seen(session, process, rolelease.Modes{Known: true, Names: modes})
}

func (w *World) seen(session, process string, takes rolelease.Modes) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.presence[roleservice.Process{Session: session, ID: process}] = rolelease.Presence{Seen: w.time(), Takes: takes}
}

// Gone deletes the presence of a process, which leaves its key known.
func (w *World) Gone(session, process string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.presence[roleservice.Process{Session: session, ID: process}] = rolelease.Presence{}
}

// LosePresence makes the store of presences again, empty.
func (w *World) LosePresence() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.since, w.presence = w.time(), map[roleservice.Process]rolelease.Presence{}
}

// Mark sets the suspend mark of a session.
func (w *World) Mark(session string, mark rolelease.Mark) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marks[session] = mark
}

// Private makes a project private, or one that nobody can judge now. Every other project is public.
func (w *World) Private(project string, public rolelease.Answer) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.public[project] = public
}

// Exhaust makes each send wait this long for the limit of its session.
func (w *World) Exhaust(wait time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wait = wait
}

// Taken is how many sends a session was charged.
func (w *World) Taken(session string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.taken[session]
}

// Notices are the stored messages in order, each id once in each duplicate window.
func (w *World) Notices() []Notice {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.notices)
}

// Pushes are the messages that nobody keeps.
func (w *World) Pushes() []Notice {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.pushes)
}

// HolderMarks are the marks of the changes of holders in the order in which they were stored.
func (w *World) HolderMarks() []StoredHolderMark {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.holders)
}

// LastHolderMark is the last mark of a role, with the sequence 0 for none.
func (w *World) LastHolderMark(role string) roleservice.HolderMark {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastHolderMark(role)
}

func (w *World) lastHolderMark(role string) roleservice.HolderMark {
	for _, mark := range slices.Backward(w.holders) {
		if mark.Role == role {
			return roleservice.HolderMark{Sequence: mark.Sequence, Next: mark.Next, GiveUpAt: mark.GiveUpAt}
		}
	}
	return roleservice.HolderMark{}
}

func (w *World) touchHolders(role string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	last, now := w.lastHolderMark(role), w.time()
	w.sequence++
	w.holders = append(w.holders, StoredHolderMark{Sequence: w.sequence, HolderMove: roleservice.HolderMove{
		Role: role, Previous: last.Next, Next: last.Next, At: now, GiveUpAt: now,
	}})
}

type groups struct{ *World }

func (w groups) Read(context.Context) (roleservice.Groups, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	answer := w.groups
	answer.StoreTime = w.time().Add(-w.behind)
	return answer, nil
}

type presences struct{ *World }

func (w presences) Read(_ context.Context, session, process string) (rolelease.Presence, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	answer := w.presence[roleservice.Process{Session: session, ID: process}]
	answer.Read, answer.Since = true, w.since
	return answer, nil
}

func (w presences) Known(context.Context) (map[roleservice.Process]bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	known := map[roleservice.Process]bool{}
	for process := range w.presence {
		known[process] = true
	}
	return known, nil
}

type marks struct{ *World }

func (w marks) Read(_ context.Context, session string) (rolelease.Mark, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if mark, ok := w.marks[session]; ok {
		return mark, nil
	}
	return rolelease.Mark{Stands: rolelease.No}, nil
}

func (w marks) Standing(context.Context) (map[string]rolelease.Mark, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for session, mark := range w.marks {
		if mark.Stands == rolelease.Unknown {
			return nil, fmt.Errorf("the mark of %s can be missing", session)
		}
	}
	standing := maps.Clone(w.marks)
	maps.DeleteFunc(standing, func(_ string, mark rolelease.Mark) bool { return mark.Stands != rolelease.Yes })
	return standing, nil
}

type projects struct{ *World }

func (w projects) Public(_ context.Context, project string) rolelease.Answer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if public, ok := w.public[project]; ok {
		return public
	}
	return rolelease.Yes
}

func (w projects) Named(context.Context) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for project, public := range w.public {
		if public == rolelease.Unknown {
			return nil, fmt.Errorf("nobody can say whether %s is public", project)
		}
	}
	return slices.Collect(maps.Keys(w.public)), nil
}

type notices struct{ *World }

func (w notices) Store(_ context.Context, subject, id string, body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.time()
	if at, stored := w.noticed[id]; stored && now.Before(at.Add(contracts.DeliveryDuplicateWindow)) {
		return nil
	}
	w.noticed[id] = now
	w.notices = append(w.notices, Notice{Subject: subject, ID: id, Body: slices.Clone(body)})
	return nil
}

func (w notices) Push(_ context.Context, subject string, body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pushes = append(w.pushes, Notice{Subject: subject, Body: slices.Clone(body)})
	return nil
}

type holders struct{ *World }

func (w holders) Last(_ context.Context, role string) (roleservice.HolderMark, error) {
	return w.LastHolderMark(role), nil
}

func (w holders) Write(_ context.Context, move roleservice.HolderMove, after uint64) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if last := w.lastHolderMark(move.Role).Sequence; last != after {
		return 0, fmt.Errorf("%w: the last mark of %s is at %d, not at %d", roleservice.ErrHolderMoved, move.Role, last, after)
	}
	w.sequence++
	w.holders = append(w.holders, StoredHolderMark{Sequence: w.sequence, HolderMove: move})
	return w.sequence, nil
}

func (w *World) charge(session string) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wait == 0 {
		w.taken[session]++
	}
	return w.wait
}
