package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const loadShortfall = 0.2

type axisLoad struct {
	axis string
	n    float64
}

func registrationLoad(registration ProfileRegistration) []axisLoad {
	return []axisLoad{{"registrations_per_s", 1}, {"topics_per_session", float64(registration.Topics)}}
}

func messageLoad(message ProfileMessage, publication resolvedPublication) []axisLoad {
	load := familyLoad(message)
	for _, group := range message.Recipients {
		if len(group.IDs) > 0 {
			load = append(load, recipientLoad(group.Kind, len(group.IDs))...)
		}
	}
	if publication.path == publicationRole || publication.path == publicationKeep || publication.path == publicationRefused {
		load = append(load, axisLoad{"role_sends_per_s", 1})
	}
	return load
}

func familyAxis(family string) string { return "stored_per_s_by_family/" + family }

func familyLoad(message ProfileMessage) []axisLoad {
	return []axisLoad{{familyAxis(message.Family), 1}, {"burst", 1}}
}

func recipientLoad(kind string, n int) []axisLoad {
	return []axisLoad{{"recipients_per_message_by_kind/" + kind, float64(n)}}
}

// LoadCounts is what a step's schedule planned for an axis over the steady window, what the harness
// sent in it, and what the system accepted of that, each a total: actions, topics, recipients,
// sessions or roles. ExpectedRefusals is what the system refused of it as the schedule meant it to.
type LoadCounts struct {
	Planned          float64 `json:"planned"`
	Sent             float64 `json:"sent"`
	Accepted         float64 `json:"accepted"`
	ExpectedRefusals float64 `json:"expected_refusals"`
}

func (c LoadCounts) short() bool {
	return min(c.Sent, c.Accepted+c.ExpectedRefusals) < c.Planned*(1-loadShortfall)
}

// AxisRefusals is how much of an axis, or how many actions of a kind, the system refused, by
// status: what an event explains, what nothing does, and what the schedule meant to be refused.
type AxisRefusals struct {
	Explained   map[string]float64 `json:"explained"`
	Unexplained map[string]float64 `json:"unexplained"`
	Expected    map[string]float64 `json:"expected"`
}

// FamilyStores is how many messages of a family the profile asks for over a step's steady window,
// and how many the stream stored in it. Where the step replays a corpus, Profile leaves out what
// the webhooks that the replay replaces would have stored. Excused is how many of the profile's a
// program under test publishes by itself, in a run with a build marked before_counters, which may
// not: that they are missing says nothing of the load.
type FamilyStores struct {
	Profile float64 `json:"profile"`
	Stored  float64 `json:"stored"`
	Excused float64 `json:"excused"`
}

func (f FamilyStores) short() bool {
	want := math.Round(f.Profile - f.Excused)
	return f.Stored < want*(1-loadShortfall) && want-f.Stored > 1
}

// StepLoad is how a step kept its schedule. Steady holds each axis over the schedule's steady
// window, from the ramp's end to the schedule's, and the fetches of each service durable that the
// harness reads itself beside them (fetches/<durable>). StoredByFamily sets what the stream stored
// in that window beside the profile, and ControlWakes counts the wakes in it that the listeners
// stored for messages of the harness's own, which are no load. Lag is how late each kind of action began, over the whole
// schedule, each durable's fetches a kind of their own; Waited counts the actions that waited for a
// free slot (bound) and for their turn (turn); NotStarted counts those the schedule ended before.
// Refused holds each axis the system refused some of over the whole schedule, but the burst, whose
// messages are their families'. RefusedActions counts by its action each LoadError of the step, a
// keep-alive and a row read among them, which no axis counts, and each expected refusal, which is
// no LoadError. NotServed is how much of an axis the whole schedule had for a route the build under
// test lacks: none of it was sent. A step with an axis in Short sent less of it than its schedule
// planned, or the system accepted less of what it was not meant to refuse, by more than
// loadShortfall, or the stream stored less of a family than its profile, by more than that and one
// message. So it is no load point: what it measured is not that load's.
type StepLoad struct {
	LoadPoint      bool                      `json:"load_point"`
	Short          []string                  `json:"short"`
	Steady         map[string]LoadCounts     `json:"steady"`
	StoredByFamily map[string]FamilyStores   `json:"stored_by_family"`
	ControlWakes   int                       `json:"control_wakes"`
	Refused        map[string]AxisRefusals   `json:"refused"`
	RefusedActions map[string]AxisRefusals   `json:"refused_actions"`
	NotServed      map[string]float64        `json:"not_served"`
	Lag            map[string]LatencySummary `json:"lag"`
	Waited         map[string]int            `json:"waited"`
	NotStarted     int                       `json:"not_started"`
	Crossed        []CrossedAction           `json:"crossed,omitempty"`
}

// CrossedAction is an action that started in another minute of the steady window than it was due in,
// or on the other side of one of the window's ends. Planned counts it where it was due and Sent where
// it started, so these rows are the whole difference between the two in a step that sent every action.
type CrossedAction struct {
	Action    string             `json:"action"`
	DueAt     time.Time          `json:"due_at"`
	StartedAt time.Time          `json:"started_at"`
	Axes      map[string]float64 `json:"axes"`
}

const (
	waitedForBound = "bound"
	waitedForTurn  = "turn"
)

func familyStores(axes ProfileAxes, schedule Schedule, ramp time.Duration, replayed, beforeCounters bool, stored []StoredMessage) map[string]FamilyStores {
	families := map[string]FamilyStores{}
	for family, rate := range axes.StoredPerSByFamily.Value {
		families[family] = FamilyStores{Profile: rate * (schedule.Duration - ramp).Seconds()}
	}
	for i, message := range schedule.Messages {
		stores, profiled := families[message.Family]
		if !profiled || message.At < ramp {
			continue
		}
		switch kind := schedule.resolved.messages[i].cause.kind; {
		case replayed && kind == causeWebhook:
			stores.Profile = max(0, stores.Profile-1)
		case beforeCounters && kind == causePeriodic:
			stores.Excused++
		}
		families[message.Family] = stores
	}
	for _, message := range stored {
		if message.Control {
			continue
		}
		stores := families[message.Family]
		stores.Stored++
		families[message.Family] = stores
	}
	return families
}

// steadyMinute is the minute of the steady window that an offset lies in, or -1 outside the window.
func steadyMinute(ramp, end, offset time.Duration) time.Duration {
	if offset < ramp || offset >= end {
		return -1
	}
	return (offset - ramp) / time.Minute
}

func stepLoad(kept ScheduleKept, ramp, end time.Duration, gauges map[string]LoadCounts, families map[string]FamilyStores) StepLoad {
	load := StepLoad{Short: []string{}, Steady: maps.Clone(gauges), StoredByFamily: families, Refused: map[string]AxisRefusals{}, RefusedActions: map[string]AxisRefusals{},
		NotServed: map[string]float64{}, Lag: map[string]LatencySummary{}, Waited: map[string]int{waitedForBound: 0, waitedForTurn: 0}}
	if load.Steady == nil {
		load.Steady = map[string]LoadCounts{}
	}
	steady := func(offset time.Duration) bool { return steadyMinute(ramp, end, offset) >= 0 }
	minute := func(offset time.Duration) time.Duration { return steadyMinute(ramp, end, offset) }
	plannedMinutes, sentMinutes, acceptedMinutes := map[time.Duration]float64{}, map[time.Duration]float64{}, map[time.Duration]float64{}
	lags := map[string][]float64{}
	for i, action := range kept.actions {
		timing := kept.timings[i]
		sentAt := timing.startedAt.Sub(kept.start)
		started := !timing.startedAt.IsZero()
		sent := started && !timing.outcome.unsent && !timing.outcome.notServed
		for _, axis := range action.axes {
			refused, parts := timing.outcome.of(axis)
			if axis.axis == "burst" {
				if steady(action.at) {
					plannedMinutes[minute(action.at)] += axis.n
				}
				if sent && steady(sentAt) {
					sentMinutes[minute(sentAt)] += axis.n
					acceptedMinutes[minute(sentAt)] += axis.n - refused
				}
				continue
			}
			for _, part := range parts {
				refuse(load.Refused, part.axis, part.loadRefusal, part.n)
			}
			if timing.outcome.notServed {
				load.NotServed[axis.axis] += axis.n
			}
			counts := load.Steady[axis.axis]
			if steady(action.at) {
				counts.Planned += axis.n
			}
			if sent && steady(sentAt) {
				counts.Sent += axis.n
				counts.Accepted += axis.n - refused
				for _, part := range parts {
					if part.expected {
						counts.ExpectedRefusals += part.n
					}
				}
			}
			if counts != (LoadCounts{}) {
				load.Steady[axis.axis] = counts
			}
		}
		for _, part := range timing.outcome.parts {
			if part.expected {
				refuse(load.RefusedActions, action.kind, part.loadRefusal, 1)
			}
		}
		if !started {
			load.NotStarted++
		}
		if !sent {
			continue
		}
		lags[action.kind] = append(lags[action.kind], float64(timing.lag)/float64(time.Millisecond))
		if timing.waited != "" {
			load.Waited[timing.waited]++
		}
		if minute(sentAt) != minute(action.at) && len(action.axes) > 0 {
			crossed := CrossedAction{Action: action.kind, DueAt: kept.start.UTC().Add(action.at), StartedAt: kept.start.UTC().Add(sentAt), Axes: map[string]float64{}}
			for _, axis := range action.axes {
				crossed.Axes[axis.axis] += axis.n
			}
			load.Crossed = append(load.Crossed, crossed)
		}
	}
	if len(plannedMinutes) > 0 {
		busiest := LoadCounts{Planned: slices.Max(slices.Collect(maps.Values(plannedMinutes)))}
		if len(sentMinutes) > 0 {
			busiest.Sent = slices.Max(slices.Collect(maps.Values(sentMinutes)))
			busiest.Accepted = slices.Max(slices.Collect(maps.Values(acceptedMinutes)))
		}
		load.Steady["burst"] = busiest
	}
	for kind, ms := range lags {
		load.Lag[kind] = latencySummary(ms)
	}
	for _, failed := range kept.Errors {
		refuse(load.RefusedActions, failed.Action, loadRefusal{status: failed.Status, explained: failed.Event != nil}, 1)
	}
	load.Short = append(load.Short, load.shortAxes()...)
	load.LoadPoint = len(load.Short) == 0
	return load
}

func refuse(into map[string]AxisRefusals, what string, refusal loadRefusal, n float64) {
	refusals, ok := into[what]
	if !ok {
		refusals = AxisRefusals{Explained: map[string]float64{}, Unexplained: map[string]float64{}, Expected: map[string]float64{}}
		into[what] = refusals
	}
	switch {
	case refusal.expected:
		refusals.Expected[refusal.status] += n
	case refusal.explained:
		refusals.Explained[refusal.status] += n
	default:
		refusals.Unexplained[refusal.status] += n
	}
}

func (l StepLoad) shortAxes() []string {
	short := map[string]bool{}
	for axis, counts := range l.Steady {
		if counts.short() {
			short[axis] = true
		}
	}
	for family, stores := range l.StoredByFamily {
		if stores.short() {
			short[familyAxis(family)] = true
		}
	}
	return slices.Sorted(maps.Keys(short))
}

func (l StepLoad) shortfall() string {
	var said []string
	for _, axis := range slices.Sorted(maps.Keys(l.Steady)) {
		if counts := l.Steady[axis]; counts.short() {
			said = append(said, fmt.Sprintf("%s sent %g and accepted %g of %g planned", axis, counts.Sent, counts.Accepted, counts.Planned))
		}
	}
	for _, family := range slices.Sorted(maps.Keys(l.StoredByFamily)) {
		if stores := l.StoredByFamily[family]; stores.short() {
			said = append(said, fmt.Sprintf("%s stored %g of the profile's %g", familyAxis(family), stores.Stored, stores.Profile))
		}
	}
	return strings.Join(said, ", ")
}

type heldSample struct {
	at              time.Time
	sessions, roles int
}

type heldReads struct {
	mu      sync.Mutex
	asked   int
	samples []heldSample
}

func (h *heldReads) turn(replicas int) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked++
	return h.asked % replicas
}

func (h *heldReads) add(sample heldSample) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.samples = append(h.samples, sample)
}

func (h *heldReads) mean(start, end time.Time) (sessions, roles float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0.0
	for _, sample := range h.samples {
		if sample.at.Before(start) || !sample.at.Before(end) {
			continue
		}
		n++
		sessions += float64(sample.sessions)
		roles += float64(sample.roles)
	}
	if n == 0 {
		return 0, 0
	}
	return sessions / n, roles / n
}

func heldRows(rows []listenerwire.InterestRow, sessions map[string]bool, roles map[string]string, now time.Time) (live, held int) {
	claimed := map[string]bool{}
	for _, row := range rows {
		if !sessions[row.SessionID] || row.Stopped || now.Sub(time.UnixMilli(row.LastSeen)) > contracts.SessionLiveWindow {
			continue
		}
		live++
		for _, topic := range row.Topics {
			role, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
			if _, run := roles[role]; ok && run {
				claimed[role] = true
			}
		}
	}
	return live, len(claimed)
}

func (w *loadWorkload) sampleHeld(ctx context.Context, e *EventContext, sessions *workloadSessions, reads *heldReads, at time.Time) error {
	sessions.mu.Lock()
	running, roles := make(map[string]bool, len(sessions.specs)), maps.Clone(sessions.roles)
	for id := range sessions.specs {
		running[id] = true
	}
	sessions.mu.Unlock()
	w.tracker.RecordGaugeSample(at, len(running), len(roles))
	replicas := e.liveReplicas()
	if len(replicas) == 0 {
		return nil
	}
	replica := replicas[reads.turn(len(replicas))]
	w.programMu.RLock()
	client := w.clients[replica.InstanceID]
	w.programMu.RUnlock()
	if client == nil {
		return fmt.Errorf("load workload: listener %s has no client to read its rows with", replica.InstanceID)
	}
	began := time.Now()
	bounded, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	raw, _, err := w.call(bounded, http.MethodGet, client.URL+"/v1/interests/", nil)
	switch {
	case ctx.Err() != nil:
		return nil
	case err != nil:
		failed := LoadError{Action: actionRowRead, Program: programListener, Listener: &replica.InstanceID, ScheduledAt: at.UTC(), StartedAt: began.UTC(), EndedAt: time.Now().UTC()}
		if _, goesOn := e.load.outages.keep(failed, err, false); goesOn {
			return nil
		}
		return fmt.Errorf("load workload: read the rows of listener %s: %w", replica.InstanceID, err)
	}
	var rows []listenerwire.InterestRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return fmt.Errorf("load workload: the rows of listener %s do not read: %w", replica.InstanceID, err)
	}
	live, held := heldRows(rows, running, roles, time.Now())
	reads.add(heldSample{at: at, sessions: live, roles: held})
	return nil
}

func countOf[T any](list []T, is func(T) bool) int {
	n := 0
	for _, one := range list {
		if is(one) {
			n++
		}
	}
	return n
}
