package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// loadgen effects -step <dir> reads what a run did and judges the six effects the replay must have
// no fault of (the recovery limits of dispatch://INFRA-6722): every acknowledged write the run
// logged is in the database exactly once (effects.lost, effects.doubled); the issue numbers it
// created are dense and unique per project (effects.number_gaps); no blocked_by cycle crosses
// projects (effects.cross_project_cycles); and each live subscriber got each owner's events, in
// owner order (effects.missed_frames, effects.out_of_order). Each is a measure of the report, 0 to
// pass. effects.lost and effects.doubled are always measured; the other four are unmeasured where
// the run holds nothing to judge them on, gated but for effects.cross_project_cycles, which is
// reported ungated with its reason for a run that created no blocked_by link.

// effectsInputFile is the file loadgen run writes into a step directory for the judge and
// loadgen effects to read: the run's own record of what it did, with the count of its rows the
// database holds of each acknowledged write, which the run read back.
const effectsInputFile = "effects.json"

// effectsInput is a run's record of what the judge checks: its acknowledged writes with how many
// rows the database holds of each, the issue numbers it created, the blocked_by links it created,
// and the marked frames each live subscriber was owed and got, read until FramesReadAfterWindowS
// seconds after the window's end. MissedEvents, which the judge does not read, names the events
// behind the missed frames for effects-faults.json; MissedEventsReadError is why the run could not
// read their rows of the copy's events table (readMissedEventRows).
type effectsInput struct {
	Writes                 []effectsWrite       `json:"writes"`
	Numbers                []effectsNumber      `json:"numbers"`
	Links                  []effectsLink        `json:"links"`
	Subscribers            []effectsSubscriber  `json:"subscribers"`
	FramesReadAfterWindowS float64              `json:"frames_read_after_window_s,omitempty"`
	MissedEvents           []effectsMissedEvent `json:"missed_events,omitempty"`
	MissedEventsReadError  string               `json:"missed_events_read_error,omitempty"`
}

// effectsWrite is one acknowledged write the run logged: its kind and Ref, the run's marker the
// commit trigger copied into public.loadtest_event_commits, with its project, AckedAt, when the run
// read its 2xx answer, and DBCount, how many of that table's rows hold the marker and the write's
// own primary event type (mixWriteEventType). A write the table holds no such row of is lost; one
// it holds more than one such row of is doubled.
type effectsWrite struct {
	Kind    string    `json:"kind"`
	Ref     string    `json:"ref"`
	Project string    `json:"project"`
	AckedAt time.Time `json:"acked_at,omitzero"`
	DBCount int       `json:"db_count"`
}

// effectsNumber is one issue number the run created, by its project. The numbers of a project must
// be unique and dense: a project whose created numbers skip one, or hold one twice, is a gap.
type effectsNumber struct {
	Project string `json:"project"`
	Number  int    `json:"number"`
}

// effectsLink is one blocked_by edge the run created, from one issue to the issue it is blocked by,
// each by its project and key. A cycle of these that visits more than one project is a
// cross-project cycle.
type effectsLink struct {
	FromProject string `json:"from_project"`
	FromKey     string `json:"from_key"`
	ToProject   string `json:"to_project"`
	ToKey       string `json:"to_key"`
}

// effectsSubscriber is one live subscriber's frames: Owed is, per owner, the event seqs it should
// have received, in the owner's order (increasing); Got is, per owner, the seqs it received, in the
// order it received them; LastFrameAt is when the last frame it got arrived, of any owner, zero
// where it got none. A seq owed and not got is a missed frame; a got owner whose seqs are not
// increasing is out of order.
type effectsSubscriber struct {
	Name        string             `json:"name"`
	Owed        map[string][]int64 `json:"owed"`
	Got         map[string][]int64 `json:"got"`
	LastFrameAt time.Time          `json:"last_frame_at,omitzero"`
}

// effectsMissedEvent is one event of the run's committed marked writes that a live socket owed it
// did not get: its id and type, the replay's write it came from (its entry, "" for a marker no write
// of the replay holds), how many sockets were owed it and how many of those got it, and what the
// copy's events table held of it when the run read it after the window.
type effectsMissedEvent struct {
	EventID     int64  `json:"event_id"`
	Type        string `json:"type"`
	Write       string `json:"write"`
	SocketsOwed int    `json:"sockets_owed"`
	SocketsGot  int    `json:"sockets_got"`
	// InEventsTable is whether the table held a row of EventID, null where the run did not read it.
	InEventsTable *bool            `json:"in_events_table"`
	EventsRow     *effectsEventRow `json:"events_row,omitempty"`
}

// effectsEventRow is what a missed event's row of the copy's events table says: its project, as
// the event feed's reads resolve it (api's eventSelect), and the outbox's record of its publish,
// which holds no stream sequence: when it was published, null while it is not, the subjects it
// reached, and why its last attempt failed. The events view, which the replay's sockets subscribe,
// forwards every committed event above a socket's cursor whatever its project, quiet flag or
// publish (api's feedEvents reads the log, not the outbox), so a row that is there tells a loss on
// the way to the socket from one Dispatch never committed. The row holds no quiet flag for that
// reason: a quiet event is forwarded too, so being quiet explains no missed frame.
type effectsEventRow struct {
	Project            string   `json:"project"`
	OutboxPublishedAt  *string  `json:"outbox_published_at"`
	OutboxDestinations []string `json:"outbox_destinations"`
	OutboxPublishError string   `json:"outbox_publish_error,omitempty"`
}

// evaluateEffects is the six effects measures of input. A gated measure the run has no evidence to
// judge is unmeasured with its reason, not a false pass: a gated measure that cannot fail is no
// check. The replay sends no blocked_by write (mixRun.effects), so a run with no link reports its
// cycle line ungated, since a gated line no run can measure would end every run unmeasured. A
// measured effects.missed_frames names how long the live sockets read after the window's end.
func evaluateEffects(input effectsInput) []measure {
	lost, doubled := 0, 0
	for _, w := range input.Writes {
		switch {
		case w.DBCount == 0:
			lost++
		case w.DBCount > 1:
			doubled += w.DBCount - 1
		}
	}
	owed := 0
	for _, s := range input.Subscribers {
		for _, seqs := range s.Owed {
			owed += len(seqs)
		}
	}
	missed := effectMeasure(measureEffectsMissed, owed > 0, missedFrames(input.Subscribers), "no live subscriber was owed a frame")
	if owed > 0 {
		missed.Reason = fmt.Sprintf("the live sockets read frames for %g s after the window's end", input.FramesReadAfterWindowS)
	}
	return []measure{
		atMostMeasure(measureEffectsLost, float64(lost), 0, unitCount),
		atMostMeasure(measureEffectsDoubled, float64(doubled), 0, unitCount),
		effectMeasure(measureEffectsGaps, len(input.Numbers) > 0, numberGaps(input.Numbers), "the replay created no issue"),
		cycleMeasure(input.Links),
		effectMeasure(measureEffectsOrder, owed > 0, outOfOrderOwners(input.Subscribers), "no live subscriber was owed a frame"),
		missed,
	}
}

// effectMeasure is one gated effects measure: when the run holds no evidence to judge it
// (hasEvidence false) it is unmeasured with reason, since a gated measure that cannot fail is no
// check; otherwise it is a count held at most 0.
func effectMeasure(id string, hasEvidence bool, count int, reason string) measure {
	if !hasEvidence {
		limit := 0.0
		return measure{ID: id, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	return atMostMeasure(id, float64(count), 0, unitCount)
}

// cycleMeasure is effects.cross_project_cycles over links: ungated and unmeasured, with its reason,
// for a run that created none.
func cycleMeasure(links []effectsLink) measure {
	m := effectMeasure(measureEffectsCycles, len(links) > 0, crossProjectCycles(links), "the replay created no blocked_by link")
	if len(links) == 0 {
		m.Gated = false
	}
	return m
}

// effectsUnwritten are the six effects lines of a run that wrote no effects.json, each unmeasured
// for reason, gated as a run with no link gates each (cycleMeasure).
func effectsUnwritten(reason string) []measure {
	var out []measure
	for _, id := range []string{measureEffectsLost, measureEffectsDoubled, measureEffectsGaps, measureEffectsCycles, measureEffectsOrder, measureEffectsMissed} {
		m := effectMeasure(id, false, 0, reason)
		m.Gated = id != measureEffectsCycles
		out = append(out, m)
	}
	return out
}

// numberGaps is how many issue numbers a project's created numbers skip or repeat: per project,
// the duplicates plus the missing numbers between the lowest and the highest created, so a dense
// unique run has 0.
func numberGaps(numbers []effectsNumber) int {
	byProject := map[string][]int{}
	for _, n := range numbers {
		byProject[n.Project] = append(byProject[n.Project], n.Number)
	}
	gaps := 0
	for _, nums := range byProject {
		slices.Sort(nums)
		for i := 1; i < len(nums); i++ {
			switch d := nums[i] - nums[i-1]; {
			case d == 0:
				gaps++ // a repeated number
			case d > 1:
				gaps += d - 1 // the missing numbers between two created ones
			}
		}
	}
	return gaps
}

// crossProjectCycles is how many blocked_by cycles visit more than one project. The links are a
// directed graph of issues (project:key); a strongly connected component of more than one node, or
// a self-loop, that holds nodes of more than one project is a cross-project cycle.
func crossProjectCycles(links []effectsLink) int {
	type node struct{ project, key string }
	id := func(p, k string) node { return node{p, k} }
	adj := map[node][]node{}
	nodes := map[node]bool{}
	for _, l := range links {
		from, to := id(l.FromProject, l.FromKey), id(l.ToProject, l.ToKey)
		adj[from] = append(adj[from], to)
		nodes[from] = true
		nodes[to] = true
	}
	// Tarjan's strongly connected components.
	var order []node
	for n := range nodes {
		order = append(order, n)
	}
	sort.Slice(order, func(i, j int) bool {
		if order[i].project != order[j].project {
			return order[i].project < order[j].project
		}
		return order[i].key < order[j].key
	})
	index := map[node]int{}
	low := map[node]int{}
	onStack := map[node]bool{}
	var stack []node
	next := 0
	cycles := 0
	var strongconnect func(v node)
	strongconnect = func(v node) {
		index[v] = next
		low[v] = next
		next++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range adj[v] {
			if _, seen := index[w]; !seen {
				strongconnect(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var component []node
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				component = append(component, w)
				if w == v {
					break
				}
			}
			// A component of more than one node is a cycle; it is cross-project when its nodes are
			// of more than one project. A lone node holds one project, so a self-loop on it is
			// never cross-project and needs no check.
			projects := map[string]bool{}
			for _, n := range component {
				projects[n.project] = true
			}
			if len(component) > 1 && len(projects) > 1 {
				cycles++
			}
		}
	}
	for _, n := range order {
		if _, seen := index[n]; !seen {
			strongconnect(n)
		}
	}
	return cycles
}

// The gap, cycle and frame checks are pure functions of effectsInput, so the tests judge them with
// no database; the run fills effectsInput (mix_replay_run.go) and loadgen effects reads it back
// from the step's effects.json alone.

// outOfOrderOwners is how many (subscriber, owner) pairs received their owner's events out of the
// owner's order: the seqs the subscriber got of an owner are not in increasing order.
func outOfOrderOwners(subs []effectsSubscriber) int {
	out := 0
	for _, s := range subs {
		for _, got := range s.Got {
			if !slices.IsSorted(got) {
				out++
			}
		}
	}
	return out
}

// missedFrames is how many owed frames a subscriber did not get: per subscriber and owner, the
// owed seqs the got seqs do not hold.
func missedFrames(subs []effectsSubscriber) int {
	missed := 0
	for _, s := range subs {
		for owner, owed := range s.Owed {
			missed += len(missedSeqs(owed, s.Got[owner]))
		}
	}
	return missed
}

// missedSeqs are the seqs of owed that got does not hold, in owed's order.
func missedSeqs(owed, got []int64) []int64 {
	held := make(map[int64]bool, len(got))
	for _, g := range got {
		held[g] = true
	}
	var out []int64
	for _, seq := range owed {
		if !held[seq] {
			out = append(out, seq)
		}
	}
	return out
}

// effectsFaultsFile is the file loadgen run writes beside effectsInputFile with only the faults of
// its effects record, each with its time, so loadgen job-files ships it to the Job's log, where
// effects.json, which holds every write, does not go: a failed effects.lost, effects.doubled or
// effects.missed_frames is then named after the run.
const effectsFaultsFile = "effects-faults.json"

// effectsFaultsListed is the most lost writes, doubled writes and missed events effects-faults.json
// lists, so the file stays small whatever the run's rate; each list's count holds every fault of
// its kind.
const effectsFaultsListed = 100

// effectsFaultsTimeLayout is effects-faults.json's form of a time: RFC 3339 in UTC with every
// digit of its nanoseconds, so each time carries its fraction.
const effectsFaultsTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// effectsFaults is effects-faults.json: the window's end, the lost and the doubled writes, and the
// live sockets' missed frames.
type effectsFaults struct {
	WindowEnd    string             `json:"window_end"`
	Lost         effectsWriteFaults `json:"lost"`
	Doubled      effectsWriteFaults `json:"doubled"`
	MissedFrames effectsFrameFaults `json:"missed_frames"`
}

// effectsWriteFaults are the writes of one fault: Count of them all, and the effectsFaultsListed
// acknowledged first.
type effectsWriteFaults struct {
	Count  int                 `json:"count"`
	Writes []effectsWriteFault `json:"writes"`
}

// effectsWriteFault is one lost or doubled write: its kind, marker and project, the rows the
// database holds of it, when the run read its answer, and that time's offset in seconds from the
// window's end, negative inside the window.
type effectsWriteFault struct {
	Kind          string  `json:"kind"`
	Ref           string  `json:"ref"`
	Project       string  `json:"project"`
	DBCount       int     `json:"db_count"`
	AckedAt       string  `json:"acked_at"`
	OffsetSeconds float64 `json:"offset_seconds"`
}

// effectsFrameFaults are the live sockets' missed frames: Count of them, effects.missed_frames's
// value; when the last frame a subscriber got arrived, absent where none did; and the events they
// are frames of, EventCount of them all and the effectsFaultsListed lowest ids, with why the run
// could not read their rows of the copy's events table, where it could not.
type effectsFrameFaults struct {
	Count           int                  `json:"count"`
	LastFrameAt     string               `json:"last_frame_at,omitempty"`
	EventCount      int                  `json:"event_count"`
	Events          []effectsMissedEvent `json:"events"`
	EventsReadError string               `json:"events_read_error,omitempty"`
}

// effectsFaultsOf is the faults of input for a window that ended at windowEnd.
func effectsFaultsOf(input effectsInput, windowEnd time.Time) effectsFaults {
	out := effectsFaults{WindowEnd: windowEnd.UTC().Format(effectsFaultsTimeLayout), Lost: effectsWriteFaults{Writes: []effectsWriteFault{}},
		Doubled: effectsWriteFaults{Writes: []effectsWriteFault{}}}
	writes := slices.Clone(input.Writes)
	slices.SortStableFunc(writes, func(a, b effectsWrite) int { return a.AckedAt.Compare(b.AckedAt) })
	for _, w := range writes {
		var faults *effectsWriteFaults
		switch {
		case w.DBCount == 0:
			faults = &out.Lost
		case w.DBCount > 1:
			faults = &out.Doubled
		default:
			continue
		}
		faults.Count++
		if len(faults.Writes) < effectsFaultsListed {
			faults.Writes = append(faults.Writes, effectsWriteFault{Kind: w.Kind, Ref: w.Ref, Project: w.Project, DBCount: w.DBCount,
				AckedAt: w.AckedAt.UTC().Format(effectsFaultsTimeLayout), OffsetSeconds: w.AckedAt.Sub(windowEnd).Seconds()})
		}
	}
	listed := input.MissedEvents[:min(len(input.MissedEvents), effectsFaultsListed)]
	out.MissedFrames = effectsFrameFaults{Count: missedFrames(input.Subscribers), EventCount: len(input.MissedEvents),
		Events: append([]effectsMissedEvent{}, listed...), EventsReadError: input.MissedEventsReadError}
	var last time.Time
	for _, s := range input.Subscribers {
		if s.LastFrameAt.After(last) {
			last = s.LastFrameAt
		}
	}
	if !last.IsZero() {
		out.MissedFrames.LastFrameAt = last.UTC().Format(effectsFaultsTimeLayout)
	}
	return out
}

// writeEffectsFiles writes the run's effects record into the step directory dir: effects.json, and
// its faults beside it (effectsFaultsFile) for a window that ended at windowEnd.
func writeEffectsFiles(dir string, input effectsInput, windowEnd time.Time, lg *log.Logger) {
	writeJSONFile(filepath.Join(dir, effectsInputFile), input, 0o644, lg)
	writeJSONFile(filepath.Join(dir, effectsFaultsFile), effectsFaultsOf(input, windowEnd), 0o644, lg)
}

func runEffects(args []string) error {
	fs := newCommandFlagSet("effects", "", "")
	step := fs.String("step", "", "the step directory whose "+effectsInputFile+" the run wrote (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen effects -step <step dir>")
		_, _ = fmt.Fprintln(fs.Output(), "Judges the run's six effects from the step's "+effectsInputFile+" and prints each gated measure.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory the run wrote " + effectsInputFile + " into")
	}
	b, err := os.ReadFile(filepath.Join(*step, effectsInputFile))
	if err != nil {
		return fmt.Errorf("the run's effects record: %w", err)
	}
	var input effectsInput
	if err := json.Unmarshal(b, &input); err != nil {
		return fmt.Errorf("%s is not %s: %w", filepath.Join(*step, effectsInputFile), effectsInputFile, err)
	}
	measures := evaluateEffects(input)
	logger := newLogger("effects")
	for _, m := range measures {
		if m.Value == nil {
			logger.Printf("%s has no value (%s, gated %t): %s", m.ID, m.State, m.Gated, m.Reason)
			continue
		}
		logger.Printf("%s = %g (%s)", m.ID, *m.Value, m.State)
	}
	if code, named := reportExit(measures); code != exitAllPass {
		return fmt.Errorf("the run has a fault: %v", named)
	}
	return nil
}
