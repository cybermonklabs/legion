package storetest

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox/rolemailboxtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	marksrule "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/rolelease"
)

// World is every store of the role service in memory, with a clock that a test moves. The service
// serves both groups.
type World struct {
	Leases, Links, Outcomes Bucket
	Mail                    *rolemailboxtest.Store

	mu       sync.Mutex
	clock    func() time.Time
	passed   time.Duration
	groups   roleservice.Groups
	behind   time.Duration
	presence map[roleservice.Process]time.Time
	since    time.Time
	away     bool
	native   bool
	alone    bool
	marks    roleservice.AllMarks
	left     map[string]bool
	public   map[string]rolelease.Answer
	notices  []Notice
	pushes   []Notice
	wait     time.Duration
	taken    map[string]int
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
		clock: clock, since: clock().Add(-time.Hour), presence: map[roleservice.Process]time.Time{},
		marks: roleservice.AllMarks{Marks: map[rolelease.MarkName]rolelease.Mark{}}, public: map[string]rolelease.Answer{}, taken: map[string]int{},
	}
	w.groups.Small.Side, w.groups.Rest.Side = roleservice.SideService, roleservice.SideService
	w.Mail = rolemailboxtest.NewStore(w.Now, mailRoom)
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
		Leases: &w.Leases, Links: links{&w.Links, w}, Outcomes: &w.Outcomes, Held: &w.Leases, Mail: w.Mail, MaxAnswer: maxAnswer,
		Groups: groups{w}, Presence: presences{w}, Marks: marks{w}, Projects: projects{w}, Notices: notices{w},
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

// WriterAway says that the listeners are away, which write the presences of today's sessions.
func (w *World) WriterAway(away bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.away = away
}

// ReadServiceAway says that the read service is away, which writes those of the native sessions.
func (w *World) ReadServiceAway(away bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.native = away
}

// Alone ends the replica that runs beside the engines of a test: until then a minute pass has just begun, at
// every time, and the service has run for an hour.
func (w *World) Alone() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.alone = true
}

type links struct {
	*Bucket
	world *World
}

func (l links) beside(key string) (rolelease.Passes, bool) {
	l.world.mu.Lock()
	defer l.world.mu.Unlock()
	now := l.world.time()
	return rolelease.Passes{Since: now.Add(-time.Hour), Last: now}, key == rolelease.PassesKey && !l.world.alone
}

func (l links) Read(ctx context.Context, key string) (roleservice.Record, error) {
	if passes, beside := l.beside(key); beside {
		value, err := rolelease.EncodePasses(passes)
		return roleservice.Record{Found: true, Value: value, Revision: 1}, err
	}
	return l.Bucket.Read(ctx, key)
}

func (l links) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	if _, beside := l.beside(key); beside {
		return true, nil
	}
	return l.Bucket.Write(ctx, key, value, read)
}

// Seen writes the presence of a process now.
func (w *World) Seen(session, process string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.presence[roleservice.Process{Session: session, ID: process}] = w.time()
}

// Gone deletes the presence of a process, which leaves its key known.
func (w *World) Gone(session, process string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.presence[roleservice.Process{Session: session, ID: process}] = time.Time{}
}

// LosePresence makes the store of presences again, empty.
func (w *World) LosePresence() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.since, w.presence = w.time(), map[roleservice.Process]time.Time{}
}

// Mark sets the suspend mark of a session under its owner. A zero mark is one that cannot be read.
func (w *World) Mark(name rolelease.MarkName, mark rolelease.Mark) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marks.Marks[name] = mark
}

// LoseMarks makes the store of marks again, empty. These owners have not put their marks right in it.
func (w *World) LoseMarks(owners ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marks = roleservice.AllMarks{Marks: map[rolelease.MarkName]rolelease.Mark{}, Incomplete: owners}
	w.left = nil
}

// Leave says that an owner has put its marks right in the store and never comes back.
func (w *World) Leave(owner string) {
	w.CompleteMarks(owner)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.left == nil {
		w.left = map[string]bool{}
	}
	w.left[owner] = true
}

const markStore = "the-store"

// markReading holds the encoded values of the store of marks, nil for a missing one.
type markReading struct{ complete, mark []byte }

func (r *markReading) Ends(id string) bool { return marksrule.Ends(id, markStore, r.complete, r.mark) }

// read puts the reading behind a mark that does not stand, and what is said of its owner to one that does. An end
// without an id ends no mark.
func (w *World) read(name rolelease.MarkName, mark rolelease.Mark) rolelease.Mark {
	if mark.Stands != rolelease.No {
		mark.OwnerGone = mark.Stands == rolelease.Yes && w.left[name.Owner]
		return mark
	}
	var by markReading
	if w.left[name.Owner] {
		by.complete, _ = native.EncodeComplete(native.Complete{Store: markStore, IsOwnerGone: true})
	}
	if mark.ID != "" {
		by.mark, _ = native.EncodeMark(native.Mark{State: native.MarkStateEnded, ID: mark.ID, At: mark.EndedAt.UTC(), Host: "host", Title: "agent", Reason: native.MarkEndResumed})
	}
	mark.By = &by
	return mark
}

// CompleteMarks says that an owner has put its marks right in the store, and that it is there.
func (w *World) CompleteMarks(owner string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marks.Incomplete = slices.DeleteFunc(slices.Clone(w.marks.Incomplete), func(other string) bool { return other == owner })
	delete(w.left, owner)
}

// DropMark takes a suspend mark away without a word of its end.
func (w *World) DropMark(name rolelease.MarkName) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.marks.Marks, name)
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

// Notices are the stored messages in order, each id once.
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

type groups struct{ *World }

func (w groups) Read(context.Context) (roleservice.Groups, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	answer := w.groups
	answer.StoreTime = w.time().Add(-w.behind)
	return answer, nil
}

func (w groups) Heal(context.Context) error { return nil }

type presences struct{ *World }

func (w presences) Read(_ context.Context, session, process string) (rolelease.Presence, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return rolelease.Presence{Read: true, Seen: w.presence[roleservice.Process{Session: session, ID: process}], Since: w.since, WriterAway: w.away, ReadServiceAway: w.native}, nil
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

func (w marks) Read(_ context.Context, name rolelease.MarkName) (rolelease.Mark, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	mark, ok := w.marks.Marks[name]
	if !ok && !slices.Contains(w.marks.Incomplete, name.Owner) {
		mark.Stands = rolelease.No
	}
	return w.read(name, mark), nil
}

func (w marks) All(context.Context) (roleservice.AllMarks, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	listed := make(map[rolelease.MarkName]rolelease.Mark, len(w.marks.Marks))
	for name, mark := range w.marks.Marks {
		listed[name] = w.read(name, mark)
	}
	return roleservice.AllMarks{Marks: listed, Incomplete: slices.Clone(w.marks.Incomplete)}, nil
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

type notices struct{ *World }

func (w notices) Store(_ context.Context, subject, id string, body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.ContainsFunc(w.notices, func(n Notice) bool { return n.ID == id }) {
		w.notices = append(w.notices, Notice{Subject: subject, ID: id, Body: slices.Clone(body)})
	}
	return nil
}

func (w notices) Push(_ context.Context, subject string, body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pushes = append(w.pushes, Notice{Subject: subject, Body: slices.Clone(body)})
	return nil
}

func (w *World) charge(session string) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wait == 0 {
		w.taken[session]++
	}
	return w.wait
}
