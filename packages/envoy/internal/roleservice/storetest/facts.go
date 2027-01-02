package storetest

import (
	"context"
	"fmt"
	"log/slog"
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

	mu           sync.Mutex
	clock        func() time.Time
	passed       time.Duration
	groups       roleservice.Groups
	behind       time.Duration
	leasesBehind time.Duration
	presence     map[roleservice.Process]rolelease.Presence
	since        time.Time
	away         bool
	public       map[string]rolelease.Answer
	notices      []Notice
	noticed      map[string]time.Time
	pushes       []Notice
	wait         time.Duration
	taken        map[string]int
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
		public: map[string]rolelease.Answer{}, taken: map[string]int{}, noticed: map[string]time.Time{},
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
		Groups: groups{w}, Presence: presences{w}, Projects: projects{w}, Notices: notices{w}, LeasesTime: w.leasesTime,
		LeasesCutoff: w.leasesCutoff, GiveUpStop: w.giveUpStop, EndDeadMove: w.endDeadMove,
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

// Serve sets who serves the roles. The clock of their store is the engine's, less what StoreBehind says.
func (w *World) Serve(groups roleservice.Groups) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.groups = groups
}

// StoreBehind sets how far the clock of the groups' store is behind the engine's.
func (w *World) StoreBehind(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.behind = d
}

// LeasesBehind sets how far the clock of the leases' store is behind the engine's.
func (w *World) LeasesBehind(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.leasesBehind = d
}

// CutOff writes a cutoff of a group into the leases and into every part of the mail, as a mover does.
func (w *World) CutOff(group contracts.CutoffGroup, number uint64) {
	w.Leases.Put(contracts.CutoffKey(group), contracts.CutoffValue(number))
	w.Mail.CutOff(group, number)
}

func (w *World) leasesCutoff(ctx context.Context, group contracts.CutoffGroup) (rolelease.Cutoff, error) {
	record, err := w.Leases.Read(ctx, contracts.CutoffKey(group))
	return rolelease.Cutoff{Known: err == nil, Number: contracts.ReadCutoff(record.Value).Number}, err
}

var ruleSides = map[roleservice.Side]rolelease.Side{roleservice.SideListener: rolelease.SideListener, roleservice.SideService: rolelease.SideService}

func (w *World) group(name contracts.CutoffGroup) *roleservice.Group {
	if name == contracts.CutoffSmall {
		return &w.groups.Small
	}
	return &w.groups.Rest
}

func (w *World) endDeadMove(_ context.Context, name contracts.CutoffGroup) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	group := w.group(name)
	if rolelease.MoveDied(ruleSides[group.Side], ruleSides[group.Goal], group.StartedAt, w.time().Add(-w.behind)) {
		group.StartedAt, group.Goal, group.Number = time.Time{}, roleservice.SideMissing, group.Number+1
	}
	return nil
}

func (w *World) giveUpStop(_ context.Context, name contracts.CutoffGroup, number uint64, known time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	group := w.group(name)
	note := rolelease.GroupNote{Side: ruleSides[group.From], Stopped: group.Side == roleservice.SideMoving, Number: group.Number}
	if next, may := rolelease.GiveUpStop(note, true, known); may && group.Number == number {
		group.Side, group.From, group.StartedAt, group.Number = group.From, roleservice.SideMissing, time.Time{}, next.Number
	}
	return nil
}

func (w *World) leasesTime(context.Context) (time.Time, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.time().Add(-w.leasesBehind), nil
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

func (w *World) WriterAway(away bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.away = away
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

type groups struct{ *World }

func (w groups) Read(context.Context) (roleservice.Groups, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	answer := w.groups
	answer.StoreTime = w.time().Add(-w.behind)
	return answer, nil
}

func (groups) MakeWhole(context.Context) error { return nil }

type presences struct{ *World }

func (w presences) Read(_ context.Context, session, process string) (rolelease.Presence, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	answer := w.presence[roleservice.Process{Session: session, ID: process}]
	answer.Read, answer.Since, answer.WriterAway = true, w.since, w.away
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

type projects struct{ *World }

func (w projects) Public(_ context.Context, project string) rolelease.Answer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if public, ok := w.public[project]; ok {
		return public
	}
	return rolelease.Yes
}

func (w projects) Private(context.Context) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var private []string
	for project, public := range w.public {
		switch public {
		case rolelease.Unknown:
			return nil, fmt.Errorf("nobody can say whether %s is public", project)
		case rolelease.No:
			private = append(private, project)
		}
	}
	return private, nil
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

func (w *World) charge(session string) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wait == 0 {
		w.taken[session]++
	}
	return w.wait
}
