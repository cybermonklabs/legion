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

const effectsInputFile = "effects.json"

type effectsInput struct {
	Writes                 []effectsWrite       `json:"writes"`
	Numbers                []effectsNumber      `json:"numbers"`
	Links                  []effectsLink        `json:"links"`
	Subscribers            []effectsSubscriber  `json:"subscribers"`
	FramesReadAfterWindowS float64              `json:"frames_read_after_window_s,omitempty"`
	MissedEvents           []effectsMissedEvent `json:"missed_events,omitempty"`
	MissedEventsReadError  string               `json:"missed_events_read_error,omitempty"`
}

type effectsWrite struct {
	Kind    string    `json:"kind"`
	Ref     string    `json:"ref"`
	Project string    `json:"project"`
	AckedAt time.Time `json:"acked_at,omitzero"`
	DBCount int       `json:"db_count"`
}

type effectsNumber struct {
	Project string `json:"project"`
	Number  int    `json:"number"`
}

type effectsLink struct {
	FromProject string `json:"from_project"`
	FromKey     string `json:"from_key"`
	ToProject   string `json:"to_project"`
	ToKey       string `json:"to_key"`
}

type effectsSubscriber struct {
	Name        string             `json:"name"`
	Owed        map[string][]int64 `json:"owed"`
	Got         map[string][]int64 `json:"got"`
	LastFrameAt time.Time          `json:"last_frame_at,omitzero"`
}

type effectsMissedEvent struct {
	EventID       int64            `json:"event_id"`
	Type          string           `json:"type"`
	Write         string           `json:"write"`
	SocketsOwed   int              `json:"sockets_owed"`
	SocketsGot    int              `json:"sockets_got"`
	InEventsTable *bool            `json:"in_events_table"`
	EventsRow     *effectsEventRow `json:"events_row,omitempty"`
}

type effectsEventRow struct {
	Project            string   `json:"project"`
	OutboxPublishedAt  *string  `json:"outbox_published_at"`
	OutboxDestinations []string `json:"outbox_destinations"`
	OutboxPublishError string   `json:"outbox_publish_error,omitempty"`
}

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

func effectMeasure(id string, hasEvidence bool, count int, reason string) measure {
	if !hasEvidence {
		limit := 0.0
		return measure{ID: id, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	return atMostMeasure(id, float64(count), 0, unitCount)
}

func cycleMeasure(links []effectsLink) measure {
	m := effectMeasure(measureEffectsCycles, len(links) > 0, crossProjectCycles(links), "the replay created no blocked_by link")
	if len(links) == 0 {
		m.Gated = false
	}
	return m
}

func effectsUnwritten(reason string) []measure {
	var out []measure
	for _, id := range []string{measureEffectsLost, measureEffectsDoubled, measureEffectsGaps, measureEffectsCycles, measureEffectsOrder, measureEffectsMissed} {
		m := effectMeasure(id, false, 0, reason)
		m.Gated = id != measureEffectsCycles
		out = append(out, m)
	}
	return out
}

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
				gaps++
			case d > 1:
				gaps += d - 1
			}
		}
	}
	return gaps
}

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

func missedFrames(subs []effectsSubscriber) int {
	missed := 0
	for _, s := range subs {
		for owner, owed := range s.Owed {
			missed += len(missedSeqs(owed, s.Got[owner]))
		}
	}
	return missed
}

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

const effectsFaultsFile = "effects-faults.json"

const effectsFaultsListed = 100

const effectsFaultsTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

type effectsFaults struct {
	WindowEnd    string             `json:"window_end"`
	Lost         effectsWriteFaults `json:"lost"`
	Doubled      effectsWriteFaults `json:"doubled"`
	MissedFrames effectsFrameFaults `json:"missed_frames"`
}

type effectsWriteFaults struct {
	Count  int                 `json:"count"`
	Writes []effectsWriteFault `json:"writes"`
}

type effectsWriteFault struct {
	Kind          string  `json:"kind"`
	Ref           string  `json:"ref"`
	Project       string  `json:"project"`
	DBCount       int     `json:"db_count"`
	AckedAt       string  `json:"acked_at"`
	OffsetSeconds float64 `json:"offset_seconds"`
}

type effectsFrameFaults struct {
	Count           int                  `json:"count"`
	LastFrameAt     string               `json:"last_frame_at,omitempty"`
	EventCount      int                  `json:"event_count"`
	Events          []effectsMissedEvent `json:"events"`
	EventsReadError string               `json:"events_read_error,omitempty"`
}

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
