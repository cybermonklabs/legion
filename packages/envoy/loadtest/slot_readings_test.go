package main

import (
	"encoding/json"
	"go/ast"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var slotsFrom = time.Date(2026, 12, 29, 11, 20, 0, 0, time.UTC)

type slotRecord struct {
	after         time.Duration
	source, shape string
	steps         string
}

func (r slotRecord) line() string {
	source := r.source
	if source == "" {
		source = "/api/v1/search"
	}
	fields := []string{slotsFrom.Add(r.after).Format(time.RFC3339Nano), source, r.shape, "ok", "200", "", "1", "", r.steps}
	return strings.Join(append(fields, make([]string, len(searchRecordsColumns)-len(fields))...), ",")
}

func slotRecordsAt(t *testing.T, step string, lines ...string) {
	t.Helper()
	text := strings.Join(append([]string{strings.Join(searchRecordsColumns, ",")}, lines...), "\n") + "\n"
	if err := os.WriteFile(filepath.Join(step, searchRecordsFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func slotReadingsFor(t *testing.T, window time.Duration, stmts *stepStatements, layout *stepLayout, records ...slotRecord) *searchSlotReadings {
	t.Helper()
	step := t.TempDir()
	lines := make([]string, len(records))
	for i, r := range records {
		lines[i] = r.line()
	}
	slotRecordsAt(t, step, lines...)
	return searchSlotsOf(step, stmts, layout, slotsFrom, slotsFrom.Add(window))
}

func nearly(got, want float64) bool { return math.Abs(got-want) < 1e-9 }

// TestASearchsStepsGiveItsWaitAndItsHold: a search's own step list says whether it asked for a slot,
// how long it waited, whether it got one, and for how long it held it, in the form of each server
// that writes such lists.
func TestASearchsStepsGiveItsWaitAndItsHold(t *testing.T) {
	t.Parallel()
	type outcome struct {
		asked, waited, withoutSlot, held, heldWithPostMarks, noStatement, unread, answerer int
		waitS, holdS                                                                       float64
		unknown                                                                            map[string]int
	}
	for name, c := range map[string]struct {
		record slotRecord
		want   outcome
	}{
		"waited and got a slot": {
			slotRecord{shape: "meaning-every+vectors", steps: "keys 10 ok;numnode 5 ok;meaning_slot 1500000 ok;embed 400000 ok;bm25_read 1000000 ok;embed_wait 200000 ok;statement 2000000 ok;post_marks 300000 ok;display 900000 ok"},
			outcome{asked: 1, waited: 1, held: 1, heldWithPostMarks: 1, waitS: 1.5, holdS: 3.5},
		},
		"waited in vain": {
			slotRecord{shape: "keyword-busy", steps: "keys 17 ok;numnode 0 ok;meaning_slot 2001326 timed_out;bm25_read 836622 ok;statement 620022 ok;post_marks 297896 ok;display 383384 ok"},
			outcome{asked: 1, waited: 1, withoutSlot: 1, waitS: 2.001326},
		},
		"left while it waited": {
			slotRecord{steps: "keys 17 ok;numnode 0 ok;meaning_slot 700000 canceled"},
			outcome{asked: 1, waited: 1, withoutSlot: 1, waitS: 0.7},
		},
		"got a slot at once": {
			slotRecord{shape: "meaning-every+vectors", steps: "keys 14 ok;numnode 0 ok;embed 221746 ok;bm25_read 1262102 ok;embed_wait 2 ok;statement 2529248 ok;post_marks 135422 ok;display 106248 ok"},
			outcome{asked: 1, held: 1, heldWithPostMarks: 1, holdS: 3.926774},
		},
		"needs no slot": {
			slotRecord{shape: "keyword", steps: "keys 14 ok;numnode 0 ok;bm25_read 543146 ok;statement 1304296 ok;post_marks 1236 ok;display 34807 ok"},
			outcome{},
		},
		"a server that gives the slot back before post_marks": {
			slotRecord{shape: "meaning-every+vectors", steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;bm25_read 1000000 ok;embed_wait 100000 ok;statement_count 50000 ok;statement_round_1 700000 ok;statement_slowest_walk 600000 ok;statement_slowest_exact 300000 ok;statement_round_2 20000 ok;statement_page 200000 ok;statement 1200000 ok;post_marks 300000 ok;display 900000 ok"},
			outcome{asked: 1, held: 1, holdS: 2.3},
		},
		"fell back to keywords after its meaning statement": {
			slotRecord{shape: "meaning-every", steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;bm25_read 1000000 ok;embed_wait 100000 ok;statement 14000000 timed_out;bm25_read 600000 ok;statement_page 200000 ok;keyword_fallback 900000 ok;post_marks 300000 ok"},
			outcome{asked: 1, held: 1, holdS: 16},
		},
		"a first keyword read that failed": {
			slotRecord{shape: "meaning-every", steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;bm25_read 15000000 timed_out;keyword_fallback 1000000 ok;post_marks 500000 ok"},
			outcome{asked: 1, held: 1, heldWithPostMarks: 1, noStatement: 1, holdS: 16.5},
		},
		"a search of the present that never got its connection": {
			slotRecord{steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;statement 15000000 timed_out"},
			outcome{asked: 1, held: 1, holdS: 15},
		},
		"a search at a past time": {
			slotRecord{shape: "meaning-as-of", steps: "keys 1 ok;numnode 900 ok;embed 400000 ok;statement 1000000 ok;post_marks 100000 ok;asks_at_cut 50000 ok;display 60000 ok"},
			outcome{asked: 1, held: 1, heldWithPostMarks: 1, holdS: 1.5},
		},
		"a step that the reading does not know": {
			slotRecord{shape: "meaning-every", steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;bm25_read 1000000 ok;embed_wait 0 ok;rerank 250000 ok;statement 1000000 ok;statement_page 100000 ok;post_marks 0 ok"},
			outcome{asked: 1, held: 1, holdS: 2.25, unknown: map[string]int{"rerank": 1}},
		},
		"parallel helpers, whose summed time is no step's": {
			slotRecord{shape: "meaning-every+vectors", steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;bm25_read 1000000 ok;embed_wait 0 ok;statement_helpers 9000000 ok asked=4 opened=3;statement 1000000 ok;statement_page 100000 ok"},
			outcome{asked: 1, held: 1, holdS: 2},
		},
		"helpers of a file that keeps no counts of them": {
			slotRecord{shape: "meaning-every+vectors", steps: "embed 400000 ok;bm25_read 1000000 ok;embed_wait 0 ok;statement_helpers 9000000 ok;statement 1000000 ok;statement_page 100000 ok"},
			outcome{asked: 1, held: 1, holdS: 2},
		},
		"helpers cut off": {
			slotRecord{shape: "meaning-every+vectors", steps: "embed 400000 ok;bm25_read 1000000 ok;embed_wait 0 ok;statement 1000000 ok;statement_helpers 9000000 ok asked=4"},
			outcome{unread: 1},
		},
		"a step with an empty outcome": {
			slotRecord{shape: "meaning-every", steps: "embed 0 ;bm25_read 1000000 ok;embed_wait 0 ok;statement 1000000 ok;statement_page 100000 ok;cold_dropped 0 "},
			outcome{asked: 1, held: 1, holdS: 2},
		},
		"a record cut off": {
			slotRecord{shape: "keyword-busy", steps: "keys 17 ok;numnode 0 ok;meaning_slot 2001"},
			outcome{unread: 1},
		},
		"the answerer's search, whose wait no step holds": {
			slotRecord{source: "answerer", shape: "meaning-every", steps: "keys 1 ok;numnode 0 ok;embed 400000 ok;bm25_read 1000000 ok;embed_wait 0 ok;statement 1000000 ok;statement_page 100000 ok"},
			outcome{answerer: 1, held: 1, holdS: 2},
		},
	} {
		r := slotReadingsFor(t, time.Minute, nil, nil, c.record)
		got := outcome{asked: r.Wait.Asked, waited: r.Wait.Waited, withoutSlot: r.Wait.WithoutSlot, held: r.Held.Searches,
			heldWithPostMarks: r.Held.WithPostMarks, noStatement: r.Held.NoStatement, unread: r.Unread, answerer: r.Wait.Answerer}
		if r.Wait.Seconds != nil {
			got.waitS = r.Wait.Seconds.Most
		}
		if r.Held.Seconds != nil {
			got.holdS = r.Held.Seconds.Most
			if !nearly(r.Held.SumS, got.holdS) {
				t.Errorf("%s: one hold of %g s sums to %g s", name, got.holdS, r.Held.SumS)
			}
		}
		if !nearly(got.waitS, c.want.waitS) || !nearly(got.holdS, c.want.holdS) || !maps.Equal(r.Held.UnknownSteps, c.want.unknown) {
			t.Errorf("%s: it waited %g s and held %g s with the unknown steps %v, want %g, %g and %v", name, got.waitS, got.holdS, r.Held.UnknownSteps, c.want.waitS, c.want.holdS, c.want.unknown)
		}
		got.waitS, got.holdS, got.unknown = c.want.waitS, c.want.holdS, c.want.unknown
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: the counts are %+v, want %+v", name, got, c.want)
		}
	}
}

// TestTheWaitsQuantilesAreOfTheSearchesThatWaited: the shares are of the searches that asked for a
// slot, and the quantiles, by nearest rank, of those that waited, so a window in which few wait does
// not give 0 for each.
func TestTheSlotsReadRecordsFromBeforeTheNewerColumns(t *testing.T) {
	t.Parallel()
	record := slotRecord{after: time.Second, shape: "words", steps: "slot_wait 5 ok"}.line()
	for _, before := range []string{"keyword_read", "degraded"} {
		n := slices.Index(searchRecordsColumns, before)
		if n < 0 {
			t.Errorf("%s has no column %s", searchRecordsFile, before)
			continue
		}
		step := t.TempDir()
		old := strings.Join(searchRecordsColumns[:n], ",") + "\n" + strings.Join(strings.Split(record, ",")[:n], ",") + "\n"
		if err := os.WriteFile(filepath.Join(step, searchRecordsFile), []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		searches, unread, err := readSlotSearches(step)
		if err != nil || unread != 0 || len(searches) != 1 || searches[0].shape != "words" || len(searches[0].steps) != 1 {
			t.Errorf("the records of a step from before the column %s read as %+v, %d unread, %v", before, searches, unread, err)
		}
	}
}

func TestTheWaitsQuantilesAreOfTheSearchesThatWaited(t *testing.T) {
	t.Parallel()
	const got = "embed 1 ok;bm25_read 1 ok;embed_wait 1 ok;statement 1 ok"
	records := []slotRecord{{shape: "keyword", steps: "keys 1 ok;bm25_read 1 ok;statement 1 ok"}}
	for range 80 {
		records = append(records, slotRecord{shape: "meaning-every", steps: got})
	}
	for i := range 20 {
		outcome, after := "ok", ";"+got
		if i >= 15 {
			outcome, after = "timed_out", ";bm25_read 1 ok;statement 1 ok"
		}
		records = append(records, slotRecord{shape: "meaning-every", steps: "meaning_slot " + strconv.Itoa((i+1)*100000) + " " + outcome + after})
	}
	w := slotReadingsFor(t, time.Minute, nil, nil, records...).Wait
	if w.Asked != 100 || w.Waited != 20 || !nearly(w.WaitedShare, 0.2) || w.WithoutSlot != 5 || !nearly(w.WithoutSlotShare, 0.05) {
		t.Errorf("the wait is %+v, want 20 of 100 waiting and 5 without a slot", w)
	}
	if want := (slotSeconds{P50: 1, P95: 1.9, P99: 2, Most: 2}); w.Seconds == nil || *w.Seconds != want {
		t.Errorf("the wait's seconds are %+v, want %+v", w.Seconds, want)
	}
}

func slotLayout(deployments ...layoutDeployment) *stepLayout {
	return &stepLayout{Layout: layoutSplit, Deployments: deployments}
}

// TestTheSlotsInUseAreTheHeldSecondsOverThoseTheServersHave: the share is of the slots of the
// processes that serve searches over the measured window, each minute has the seconds held in that
// minute, and a record or a hold outside the window stays out of both.
func TestTheSlotsInUseAreTheHeldSecondsOverThoseTheServersHave(t *testing.T) {
	t.Parallel()
	hold := func(after time.Duration, seconds int) slotRecord {
		return slotRecord{after: after, shape: "meaning-every", steps: "keys 1000000 ok;meaning_slot 1000000 ok;embed 5 ok;bm25_read 1000000 ok;embed_wait 0 ok;statement " +
			strconv.Itoa((seconds-1)*1e6) + " ok;statement_page 5 ok;display 7000000 ok"}
	}
	records := []slotRecord{hold(8*time.Second, 48), hold(48*time.Second, 20), hold(-time.Second, 30), hold(2*time.Minute, 30)}
	layout := slotLayout(layoutDeployment{Name: "dispatch", Roles: []string{"api", "rooms"}, Replicas: 2}, layoutDeployment{Name: "dispatch-worker", Roles: []string{"worker"}, Replicas: 3})
	r := slotReadingsFor(t, 2*time.Minute, nil, layout, records...)
	h := r.Held
	if r.Searches != 2 || r.Outside != 2 || h.Searches != 2 || !nearly(h.SumS, 68) || h.Processes != 2 || h.Slots != 8 {
		t.Fatalf("the reading is %+v, want two searches of the window that hold 68 s, two outside it, and two serving processes of 4 slots", r)
	}
	if h.ShareInUse == nil || !nearly(*h.ShareInUse, 68.0/960) {
		t.Errorf("the share in use is %v, want 68 s of 2 processes x 4 slots x 120 s", shown(h.ShareInUse))
	}
	if len(h.Minutes) != 2 || !h.Minutes[1].Minute.Equal(slotsFrom.Add(time.Minute)) || !nearly(h.Minutes[0].Share, 58.0/480) || !nearly(h.Minutes[1].Share, 10.0/480) {
		t.Errorf("the minutes are %+v, want 58 s and 10 s of 480 s", h.Minutes)
	}

	if all := slotReadingsFor(t, 2*time.Minute, nil, &stepLayout{Layout: layoutAll, Deployments: []layoutDeployment{{Name: "dispatch", Roles: []string{"all"}, Replicas: 3}}}, records...).Held; all.ShareInUse == nil || !nearly(*all.ShareInUse, 68.0/1440) {
		t.Errorf("three processes of the role all give %v in use, want 68 s of 1440 s", shown(all.ShareInUse))
	}
	for name, layout := range map[string]*stepLayout{"no layout": nil, "a layout with no serving process": slotLayout(layoutDeployment{Name: "dispatch-worker", Roles: []string{"worker"}, Replicas: 3})} {
		h := slotReadingsFor(t, 2*time.Minute, nil, layout, records...).Held
		if h.ShareInUse != nil || len(h.Minutes) != 0 || !strings.Contains(h.ShareUnmeasured, layoutFileName) || !nearly(h.SumS, 68) || h.Seconds == nil {
			t.Errorf("%s gives %+v, want the holds, and the share unmeasured with the file named", name, h)
		}
	}
}

func slotPod(name, role, phase string, env ...string) map[string]any {
	set := []map[string]string{{"name": "EXAMPLE", "value": "9"}}
	for i := 0; i < len(env); i += 2 {
		set = append(set, map[string]string{"name": env[i], "value": env[i+1]})
	}
	return map[string]any{"metadata": map[string]any{"name": name, "labels": map[string]string{dispatchRoleLabel: role}}, "status": map[string]any{"phase": phase},
		"spec": map[string]any{"containers": []map[string]any{
			{"name": "cloud-sql-proxy", "env": []map[string]string{{"name": "DISPATCH_MEANING_SLOTS", "value": "99"}}}, {"name": "envoy-dispatch", "env": set}}}}
}

// TestTheNumberOfSlotsIsWhatTheServingPodsRanWith: each pod that serves searches at the window's
// start adds the slots of its own DISPATCH_MEANING_SLOTS, or the server's default where it sets none;
// a worker, a pod of another role and one that has ended add none, and the report says where the
// number is from.
func TestTheNumberOfSlotsIsWhatTheServingPodsRanWith(t *testing.T) {
	t.Parallel()
	const slots, roles = "DISPATCH_MEANING_SLOTS", "DISPATCH_ROLES"
	layout := slotLayout(layoutDeployment{Name: "dispatch", Roles: []string{"api"}, Replicas: 5})
	record := slotRecord{shape: "meaning-every", steps: "embed 1 ok;bm25_read 1 ok;embed_wait 0 ok;statement 11999999 ok;statement_page 1 ok"}
	for name, c := range map[string]struct {
		pods             any
		processes, slots int
		says             []string
		unmeasured       string
	}{
		"no pod sets it": {[]any{slotPod("a", "dispatch", "Running"), slotPod("b", "dispatch", "Running", slots, "")}, 2, 8,
			[]string{"2 servers x 4 slots", "default", podsWindowStartFile}, ""},
		"every pod sets it": {[]any{slotPod("a", "dispatch", "Running", slots, "6"), slotPod("b", "dispatch", "Running", slots, "6", roles, "api,rooms")}, 2, 12,
			[]string{"2 servers x 6 slots", slots, podsWindowStartFile}, ""},
		"the pods differ": {[]any{slotPod("a", "dispatch", "Running", slots, "2"), slotPod("b", "dispatch", "Running", slots, "8"), slotPod("c", "dispatch", "Running")}, 3, 14,
			[]string{"3 servers with 14 slots", "`a` 2", "`b` 8", "`c` 4", "default"}, ""},
		"pods that serve no search": {[]any{slotPod("a", "dispatch", "Running", slots, "3"), slotPod("w", "dispatch", "Running", slots, "50", roles, "worker"),
			slotPod("n", "neighbour", "Running", slots, "50"), slotPod("gone", "dispatch", "Failed", slots, "50")}, 1, 3, []string{"1 servers x 3 slots"}, ""},
		"no listing":               {nil, 5, 20, []string{"5 servers x 4 slots", "default", podsWindowStartFile}, ""},
		"a listing of no server":   {[]any{slotPod("w", "dispatch", "Running", roles, "worker")}, 5, 20, []string{"default", podsWindowStartFile}, ""},
		"a value that is no count": {[]any{slotPod("a", "dispatch", "Running", slots, "many")}, 0, 0, []string{"many"}, "many"},
	} {
		step := t.TempDir()
		slotRecordsAt(t, step, record.line())
		if c.pods != nil {
			writeJudgeStepJSON(t, step, podsWindowStartFile, map[string]any{"items": c.pods})
		}
		r := searchSlotsOf(step, nil, layout, slotsFrom, slotsFrom.Add(time.Minute))
		h := r.Held
		if h.Processes != c.processes || h.Slots != c.slots || !strings.Contains(h.ShareUnmeasured, c.unmeasured) || (h.ShareInUse == nil) != (c.unmeasured != "") {
			t.Errorf("%s: %d servers have %d slots and the share is %v (%s), want %d and %d", name, h.Processes, h.Slots, shown(h.ShareInUse), h.ShareUnmeasured, c.processes, c.slots)
		}
		if h.ShareInUse != nil && !nearly(*h.ShareInUse, 12/(float64(c.slots)*60)) {
			t.Errorf("%s: 12 s held give a share of %v, want it of %d slots", name, *h.ShareInUse, c.slots)
		}
		var md strings.Builder
		renderSearchSlotsMarkdown(&md, r)
		for _, says := range c.says {
			if !strings.Contains(md.String(), says) {
				t.Errorf("%s: the report does not say %q:\n%s", name, says, md.String())
			}
		}
	}
}

// TestTheHelpersThatGotNoConnectionAreCountedOverTheSearchesAndByMinute: a search that ran over the
// vector arms says how many parallel helpers it asked for and how many got a connection, whether it
// answered or not; a server that writes no such step leaves the reading unmeasured, never 0.
func TestTheHelpersThatGotNoConnectionAreCountedOverTheSearchesAndByMinute(t *testing.T) {
	t.Parallel()
	helped := func(after time.Duration, outcome string, asked, opened int) slotRecord {
		return slotRecord{after: after, shape: "meaning-every+vectors", steps: "embed 1 ok;bm25_read 1 ok;embed_wait 0 ok;statement_helpers 90000000 " + outcome +
			" asked=" + strconv.Itoa(asked) + " opened=" + strconv.Itoa(opened) + ";statement 1 ok"}
	}
	without := slotRecord{shape: "keyword", steps: "bm25_read 1 ok;statement 1 ok"}
	h := slotReadingsFor(t, 3*time.Minute, nil, nil, without, helped(time.Second, "ok", 4, 4), helped(2*time.Second, "timed_out", 4, 1),
		helped(61*time.Second, "canceled", 2, 0), helped(-time.Second, "ok", 4, 0)).Helpers
	if h.Unmeasured != "" || h.Searches != 3 || h.Asked != 10 || h.Opened != 5 || h.Short != 2 || h.ShareUnopened == nil || !nearly(*h.ShareUnopened, 0.5) {
		t.Errorf("the helpers are %+v, want 5 of the 10 that three searches of the window asked for without a connection, in two of them", h)
	}
	if len(h.Minutes) != 3 || h.Minutes[0].Asked != 8 || h.Minutes[0].Opened != 5 || !nearly(*h.Minutes[0].ShareUnopened, 0.375) ||
		h.Minutes[1].Asked != 2 || !nearly(*h.Minutes[1].ShareUnopened, 1) || h.Minutes[2].Asked != 0 || h.Minutes[2].ShareUnopened != nil {
		t.Errorf("the helpers' minutes are %+v, want 3 of 8, 2 of 2 and none asked for", h.Minutes)
	}

	uncounted := slotRecord{shape: "meaning-every+vectors", steps: "embed 1 ok;bm25_read 1 ok;embed_wait 0 ok;statement_helpers 90000000 ok;statement 1 ok"}
	for name, c := range map[string]struct {
		records []slotRecord
		why     string
	}{
		"a server without the step":         {[]slotRecord{without}, "writes no such step"},
		"a file that keeps no counts":       {[]slotRecord{uncounted}, "no counts"},
		"searches that asked for no helper": {[]slotRecord{helped(0, "ok", 0, 0)}, "asked for"},
	} {
		if h := slotReadingsFor(t, time.Minute, nil, nil, c.records...).Helpers; !strings.Contains(h.Unmeasured, c.why) || h.ShareUnopened != nil {
			t.Errorf("%s gives %+v, want the helpers unmeasured, saying %q", name, h, c.why)
		}
	}
}

func slotSamples(interval time.Duration, at func(i int) pgActivitySample, n int) *stepStatements {
	a := &pgActivityWindow{IntervalS: interval.Seconds()}
	for i := range n {
		s := at(i)
		s.At = slotsFrom.Add(time.Duration(i) * interval)
		a.Samples = append(a.Samples, s)
	}
	return &stepStatements{pgStatementsOut: pgStatementsOut{Activity: a}}
}

// TestActiveSessionsWithNoWaitStandApartByWhetherASearchWaitedInVain: a sample belongs to the
// searches that got no slot where it was taken while one of them waited, not where one waited and
// got its slot, and a sample past the measured window belongs to neither side.
func TestActiveSessionsWithNoWaitStandApartByWhetherASearchWaitedInVain(t *testing.T) {
	t.Parallel()
	samples := slotSamples(time.Second, func(i int) pgActivitySample {
		switch i {
		case 3:
			return pgActivitySample{Active: 10, Waiting: map[string]int{"IO": 2}}
		case 4:
			return pgActivitySample{Active: 14, Waiting: map[string]int{"IO": 2, "Lock": 2}}
		case 7:
			return pgActivitySample{Active: 9, Waiting: map[string]int{"Client": 1}}
		case 10, 11:
			return pgActivitySample{Active: 900}
		}
		return pgActivitySample{Active: 3, Waiting: map[string]int{"LWLock": 2}}
	}, 12)
	vain := slotRecord{after: 1500 * time.Millisecond, shape: "keyword-busy", steps: "keys 1000000 ok;meaning_slot 2000000 timed_out;bm25_read 1 ok;statement 5000000 ok"}
	served := slotRecord{after: 6500 * time.Millisecond, shape: "meaning-every", steps: "meaning_slot 1000000 ok;embed 1 ok;bm25_read 1 ok;embed_wait 1 ok;statement 1 ok"}
	a := slotReadingsFor(t, 10*time.Second, samples, nil, vain, served).ActiveNoWait
	if want := (activeNoWait{Samples: 2, Mean: 9, P95: 10}); a.InVain == nil || *a.InVain != want {
		t.Errorf("while a search waited in vain: %+v, want %+v", a.InVain, want)
	}
	if want := (activeNoWait{Samples: 8, Mean: 15.0 / 8, P95: 8}); a.Other == nil || *a.Other != want {
		t.Errorf("in the other samples: %+v, want %+v", a.Other, want)
	}

	a = slotReadingsFor(t, 10*time.Second, samples, nil, served).ActiveNoWait
	if a.InVain != nil || a.Other == nil || a.Other.Samples != 10 {
		t.Errorf("with no search left without a slot: %+v, want every sample on the other side", a)
	}
}

// TestTheRelatedChecksSecondsStandApart: related checks hold slots that no search record shows, so
// their seconds, both of a check's reads, are a reading of their own beside the share.
func TestTheRelatedChecksSecondsStandApart(t *testing.T) {
	t.Parallel()
	r := slotReadingsFor(t, time.Minute, nil, nil, slotRecord{steps: "embed 1 ok;bm25_read 1 ok;embed_wait 1 ok;statement 1 ok"})
	checks := &relatedChecks{Columns: []string{"id", "meaning_ms", "cross_project_ms"}, Rows: [][]any{{"a", 1500.0, 250.0}, {"b", nil, nil}, {"c", 250.0, nil}}}
	got := r.withRelatedChecks(checks).Held.RelatedChecks
	if got.Checks != 3 || got.SumS == nil || !nearly(*got.SumS, 2) {
		t.Errorf("the related checks are %+v, want three of 2 s together", got)
	}
	if none := r.withRelatedChecks(nil).Held.RelatedChecks; none.SumS != nil || !strings.Contains(none.Unread, relatedChecksFile) {
		t.Errorf("with no %s they are %+v, want them not read, naming the file", relatedChecksFile, none)
	}
	old := &relatedChecks{Columns: []string{"id", "meaning_ms"}, Rows: [][]any{{"a", 1500.0}}}
	if got := r.withRelatedChecks(old).Held.RelatedChecks; got.SumS == nil || !nearly(*got.SumS, 1.5) {
		t.Errorf("a build with no cross-project leg gives %+v, want its 1.5 s", got)
	}
	if got := r.withRelatedChecks(&relatedChecks{Columns: []string{"id"}, Rows: [][]any{{"a"}}}).Held.RelatedChecks; got.SumS != nil || !strings.Contains(got.Unread, "meaning_ms") {
		t.Errorf("checks with no meaning_ms column give %+v, want them not read, naming the column", got)
	}
}

// TestARunWithNoReadingOfItsSlotsSaysWhyAndKeepsItsReport: without search records, or with a server
// that writes no steps, the report names why, and every measure, verdict and other section is that of
// the same step with the records.
func TestARunWithNoReadingOfItsSlotsSaysWhyAndKeepsItsReport(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	judged := func() (report, string) {
		t.Helper()
		_ = readAssembledInput(t, dir)
		in, run, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := reportOf(in, run, runJudgeMeasures(in))
		md := renderReportMarkdown(r)
		slots := r.SearchSlots
		r.SearchSlots = nil
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var block strings.Builder
		renderSearchSlotsMarkdown(&block, slots)
		if strings.Count(md, block.String()) != 1 {
			t.Fatalf("REPORT.md does not hold the slots' block once:\n%s", block.String())
		}
		r.SearchSlots = slots
		return r, string(b) + strings.Replace(md, block.String(), "", 1)
	}
	at := func(steps string) string {
		return slotRecord{after: winStart.Add(time.Second).Sub(slotsFrom), shape: "meaning-every", steps: steps}.line()
	}
	slotRecordsAt(t, dir, at("embed 1 ok;bm25_read 1 ok;embed_wait 1 ok;statement 1 ok"))
	with, rest := judged()
	if with.SearchSlots == nil || with.SearchSlots.Unmeasured != "" || with.SearchSlots.Held.Searches != 1 {
		t.Fatalf("a step with a search record gives %+v, want its one hold", with.SearchSlots)
	}
	for name, c := range map[string]struct {
		change func()
		names  string
	}{
		"no search records":              {func() { _ = os.Remove(filepath.Join(dir, searchRecordsFile)) }, searchRecordsFile},
		"a server that writes no steps":  {func() { slotRecordsAt(t, dir, at(""), at("")) }, "step"},
		"records of other columns":       {func() { _ = os.WriteFile(filepath.Join(dir, searchRecordsFile), []byte("a,b\n1,2\n"), 0o600) }, "columns"},
		"no search in the window at all": {func() { slotRecordsAt(t, dir) }, "no search"},
		"no record that reads":           {func() { slotRecordsAt(t, dir, at("keys 1 ok;meaning_slot 20")) }, "1 do not read"},
	} {
		c.change()
		without, other := judged()
		if s := without.SearchSlots; s == nil || !strings.Contains(s.Unmeasured, c.names) {
			t.Errorf("%s: the slots are %+v, want them unmeasured, naming %q", name, s, c.names)
		}
		if other != rest {
			t.Errorf("%s: the rest of the report changed", name)
		}
	}
	if old := (*searchSlotReadings)(nil).withRelatedChecks(nil); old == nil || !strings.Contains(old.Unmeasured, judgeInputFile) {
		t.Errorf("a judge-input.json of a build without the reading gives %+v, want it unmeasured, naming the file", old)
	}
}

// TestTheMinuteReadingsTakeOneSampleOfEachMinute: the most active backends, the limiting minutes and
// the 1-minute series are of one sample a minute, so a watcher that samples once a second gives the
// lines that one a minute gives, and a run stays comparable with the runs before it.
func TestTheMinuteReadingsTakeOneSampleOfEachMinute(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	judged := func(every time.Duration) report {
		t.Helper()
		a := &pgActivityWindow{IntervalS: every.Seconds(), Samples: []pgActivitySample{}}
		for after := 2 * time.Second; after < 5*time.Minute; after += every {
			s := pgActivitySample{At: winStart.Add(after), Active: 90, Waiting: map[string]int{"IO": 60, "Lock": 9}, Sending: 30}
			if (after-2*time.Second)%time.Minute == 0 {
				minute := int(after / time.Minute)
				s.Active, s.Waiting, s.Sending = 10+minute, map[string]int{"IO": minute}, minute
			}
			a.Samples = append(a.Samples, s)
		}
		writeJudgeStepJSON(t, dir, pgStatementsFileName, pgStatementsOut{Statements: []rankedStatement{}, LockWaits: []pgLockWaitGroup{}, Activity: a})
		_ = readAssembledInput(t, dir)
		in, run, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := reportOf(in, run, runJudgeMeasures(in))
		r.SearchSlots = nil
		return r
	}
	minutes, seconds := judged(time.Minute), judged(time.Second)
	if m := measureByID(t, minutes.Measures, measureBackendsActiveMax); m.Value == nil || *m.Value != 14 || !strings.Contains(m.Reason, "5 samples") || !strings.Contains(m.Reason, "every 60 s") {
		t.Fatalf("one sample a minute gives %+v, want 14 active backends of 5 samples, one every 60 s", m)
	}
	if !reflect.DeepEqual(seconds.Readings, minutes.Readings) {
		t.Errorf("one sample a second gives the readings %+v, want those of one a minute, %+v", seconds.Readings, minutes.Readings)
	}
	if !reflect.DeepEqual(seconds.Measures, minutes.Measures) {
		t.Errorf("one sample a second gives other measures than one a minute: %+v", measureByID(t, seconds.Measures, measureBackendsActiveMax))
	}

	early := &pgActivityWindow{IntervalS: 1}
	for i := range 130 {
		early.Samples = append(early.Samples, pgActivitySample{At: slotsFrom.Add(time.Duration(i)*time.Second - time.Duration(min(i, 1))*3*time.Millisecond), Active: i})
	}
	var kept []int
	for _, s := range early.oneAMinute().Samples {
		kept = append(kept, s.Active)
	}
	if want := []int{0, 60, 120}; !slices.Equal(kept, want) {
		t.Errorf("of samples that come some ms early the minutes keep %v, want %v", kept, want)
	}
}

// TestTheSlotReadingsNameWhatTheServerNames: the slots of a pod that sets none are the server's own
// default, which its code holds as meaningSearchLimit where the number is fixed and as
// DefaultMeaningSlots where it is a setting, and each step that its code can write in a search's
// record has its place to the slot here.
func TestTheSlotReadingsNameWhatTheServerNames(t *testing.T) {
	t.Parallel()
	src := serverAPISource(t)
	limit, steps := "", []string{}
	for _, full := range slices.Sorted(maps.Keys(src.values)) {
		value := src.values[full]
		_, name, _ := strings.Cut(full, ".")
		switch {
		case name == "meaningSearchLimit" || name == "DefaultMeaningSlots":
			if lit, ok := value.expr.(*ast.BasicLit); ok {
				limit = lit.Value
			}
		case value.constant && (strings.HasPrefix(name, "searchStep") || strings.HasPrefix(name, "SearchStep")):
			step, ok := src.str(value)
			if !ok {
				t.Fatalf("UNKNOWN: the server's step %s is written as no string that this reading finds", full)
			}
			steps = append(steps, step)
		}
	}
	if limit != strconv.Itoa(defaultMeaningSlots) {
		t.Errorf("the server's default is %q slots, and the readings count %d for a pod that sets none", limit, defaultMeaningSlots)
	}
	if !slices.Contains(steps, "meaning_slot") {
		t.Fatalf("the server's steps read as %q, want meaning_slot among them", steps)
	}
	for _, step := range steps {
		if _, known := searchStepPlaces[step]; !known {
			t.Errorf("the server writes the step %s, which has no place to the slot in searchStepPlaces", step)
		}
	}
}

// TestTheReportShowsTheSlotReadings: REPORT.md gives the wait, the hold with the servers and slots
// its share is of and its lowest and highest minute, and the sessions, right below the measures.
func TestTheReportShowsTheSlotReadings(t *testing.T) {
	t.Parallel()
	samples := slotSamples(time.Second, func(int) pgActivitySample { return pgActivitySample{Active: 5} }, 120)
	r := slotReadingsFor(t, 2*time.Minute, samples, slotLayout(layoutDeployment{Name: "dispatch", Roles: []string{"api"}, Replicas: 3}),
		slotRecord{after: time.Second, shape: "keyword-busy", steps: "meaning_slot 2000000 timed_out;bm25_read 1 ok;statement 1 ok"},
		slotRecord{after: 70 * time.Second, shape: "meaning-every", steps: "embed 1 ok;bm25_read 1000000 ok;embed_wait 0 ok;statement 34000000 ok;post_marks 1000000 ok"}).withRelatedChecks(nil)
	md := renderReportMarkdown(report{SearchSlots: r})
	for what, want := range map[string]string{
		"the searches that ended without a slot": "1 of 2",
		"the longest wait":                       "2.000",
		"the held seconds":                       "36.0",
		"the servers and slots of the share":     "3 servers x 4 slots",
		"the highest minute":                     "0.050 at 11:21",
		"the lowest minute":                      "0.000 at 11:20",
		"the server's form":                      "statement_page",
		"the related checks, not read":           relatedChecksFile,
		"where the number of slots is from":      "default",
		"the helpers, of a server without them":  "statement_helpers",
		"the samples of a vain wait":             "| 3 |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("REPORT.md does not show %s, %q:\n%s", what, want, md)
		}
	}
	if strings.Contains(md, "CPU") {
		t.Errorf("REPORT.md calls the sessions with no wait CPU:\n%s", md)
	}
}
