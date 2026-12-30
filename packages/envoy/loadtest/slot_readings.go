package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

// meaningSlotsAProcess is the server's meaningSearchLimit, the searches by meaning that one Dispatch
// process runs at once.
const meaningSlotsAProcess = 4

const (
	stepMeaningSlot   = "meaning_slot"
	stepEmbed         = "embed"
	stepEmbedWait     = "embed_wait"
	stepBM25Read      = "bm25_read"
	stepStatement     = "statement"
	stepStatementPage = "statement_page"
	stepPostMarks     = "post_marks"
)

const relatedMeaningMSColumn = "meaning_ms"

type searchStepPlace int

const (
	outsideTheSlot searchStepPlace = iota
	inTheSlot
	withinAnotherStep
)

// searchStepPlaces says where each step of a search's record stands to the search's slot: outside
// it, in it, or within the time of another step, which already counts it. heldUS gives the place of
// embed, bm25_read and post_marks in the records where it is another one.
var searchStepPlaces = map[string]searchStepPlace{
	"search_indexes":          outsideTheSlot,
	"keys":                    outsideTheSlot,
	"numnode":                 outsideTheSlot,
	stepMeaningSlot:           outsideTheSlot,
	"asks_at_cut":             outsideTheSlot,
	"display":                 outsideTheSlot,
	stepBM25Read:              inTheSlot,
	stepEmbedWait:             inTheSlot,
	stepStatement:             inTheSlot,
	"keyword_fallback":        inTheSlot,
	stepPostMarks:             inTheSlot,
	stepEmbed:                 withinAnotherStep,
	"cold_dropped":            withinAnotherStep,
	"filtered_pass":           withinAnotherStep,
	"statement_count":         withinAnotherStep,
	"statement_round_1":       withinAnotherStep,
	"statement_slowest_walk":  withinAnotherStep,
	"statement_slowest_exact": withinAnotherStep,
	"statement_round_2":       withinAnotherStep,
	stepStatementPage:         withinAnotherStep,
}

type slotStep struct {
	name, outcome string
	us            int64
}

type slotSearch struct {
	at            time.Time
	source, shape string
	steps         []slotStep
}

func (s slotSearch) step(name string) *slotStep {
	if i := slices.IndexFunc(s.steps, func(step slotStep) bool { return step.name == name }); i >= 0 {
		return &s.steps[i]
	}
	return nil
}

// begin is when the search's step of that name began. The steps before it run one after the other
// from the search's start.
func (s slotSearch) begin(name string) time.Time {
	at := s.at
	for _, step := range s.steps {
		if step.name == name {
			break
		}
		at = at.Add(micros(step.us))
	}
	return at
}

// postMarksInTheSlot is whether the server that wrote the record held the slot while it read
// post_marks. A server that writes statement_page gives the slot back before it.
func (s slotSearch) postMarksInTheSlot() bool {
	return s.step(stepPostMarks) != nil && s.step(stepStatementPage) == nil
}

// heldUS is how long a search that got a slot held it, with the names of the steps that
// searchStepPlaces does not know, which it counts as held. A search of the present embeds its words
// beside its first bm25_read and waits for them in embed_wait. A search at a past time has neither
// step and waits for embed alone. A bm25_read after the first, or after statement, is
// keyword_fallback's.
func (s slotSearch) heldUS() (us int64, unknown []string) {
	pastTime := s.shape != "" && s.step(stepBM25Read) == nil && s.step(stepEmbedWait) == nil
	firstRead := true
	for _, step := range s.steps {
		place, known := searchStepPlaces[step.name]
		held := place == inTheSlot
		switch step.name {
		case stepEmbed:
			held = pastTime
		case stepBM25Read:
			held, firstRead = firstRead, false
		case stepStatement:
			firstRead = false
		case stepPostMarks:
			held = s.postMarksInTheSlot()
		}
		if !known {
			held, unknown = true, append(unknown, step.name)
		}
		if held {
			us += step.us
		}
	}
	return us, unknown
}

func micros(us int64) time.Duration { return time.Duration(us) * time.Microsecond }

// parseSearchSteps reads the steps column of searchRecordsFile. A list that ends inside a step does
// not read.
func parseSearchSteps(text string) ([]slotStep, bool) {
	if text == "" {
		return nil, true
	}
	var steps []slotStep
	for entry := range strings.SplitSeq(text, ";") {
		fields := strings.Split(entry, " ")
		if len(fields) != 3 {
			return nil, false
		}
		us, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, false
		}
		steps = append(steps, slotStep{name: fields[0], us: us, outcome: fields[2]})
	}
	return steps, true
}

// readSlotSearches reads the step's search records and counts the records that do not read.
func readSlotSearches(step string) (searches []slotSearch, unread int, err error) {
	f, err := os.Open(filepath.Join(step, searchRecordsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, fmt.Errorf("the step holds no %s", searchRecordsFile)
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	r := csv.NewReader(f)
	if header, err := r.Read(); err != nil || !slices.Equal(header, searchRecordsColumns) {
		return nil, 0, fmt.Errorf("the columns of %s are %q (error: %v), not %q", searchRecordsFile, header, err, searchRecordsColumns)
	}
	column := func(record []string, name string) string { return record[slices.Index(searchRecordsColumns, name)] }
	for {
		record, err := r.Read()
		switch {
		case errors.Is(err, io.EOF):
			return searches, unread, nil
		case errors.Is(err, csv.ErrFieldCount):
			unread++
			continue
		case err != nil:
			return nil, 0, fmt.Errorf("%s does not read: %w", searchRecordsFile, err)
		}
		at, err := time.Parse(time.RFC3339Nano, column(record, "searched_at"))
		steps, whole := parseSearchSteps(column(record, "steps"))
		if err != nil || !whole {
			unread++
			continue
		}
		searches = append(searches, slotSearch{at: at, source: column(record, "source"), shape: column(record, "shape"), steps: steps})
	}
}

type slotSeconds struct {
	P50  float64 `json:"p50_s"`
	P95  float64 `json:"p95_s"`
	P99  float64 `json:"p99_s"`
	Most float64 `json:"most_s"`
}

func slotSecondsOf(us []int64) *slotSeconds {
	if len(us) == 0 {
		return nil
	}
	slices.Sort(us)
	at := func(q float64) float64 { return float64(nearestRank(us, q)) / 1e6 }
	return &slotSeconds{P50: at(0.5), P95: at(0.95), P99: at(0.99), Most: at(1)}
}

// searchSlotReadings are the readings of the slots for searches by meaning over the measured window.
// They decide nothing.
type searchSlotReadings struct {
	Unmeasured   string         `json:"unmeasured,omitempty"`
	Searches     int            `json:"searches"`
	Outside      int            `json:"outside_window"`
	Unread       int            `json:"unread_records"`
	Wait         slotWait       `json:"wait"`
	Held         slotHold       `json:"held"`
	ActiveNoWait activeSessions `json:"active_no_wait"`
}

// slotWait is the wait of the searches that asked for a slot. Seconds is over those that waited. The
// answerer's searches stand apart, since the server records no wait of theirs.
type slotWait struct {
	Asked            int          `json:"asked"`
	Waited           int          `json:"waited"`
	WaitedShare      float64      `json:"waited_share"`
	Seconds          *slotSeconds `json:"seconds"`
	WithoutSlot      int          `json:"without_slot"`
	WithoutSlotShare float64      `json:"without_slot_share"`
	Answerer         int          `json:"answerer_searches"`
}

// slotHold is how long the searches of the window held their slots. NoStatement counts the holds
// that end at a failed first bm25_read, which leave out the wait for the search's connection.
type slotHold struct {
	Searches        int               `json:"searches"`
	Seconds         *slotSeconds      `json:"seconds"`
	SumS            float64           `json:"sum_s"`
	SlotsAProcess   int               `json:"slots_a_process"`
	Processes       int               `json:"processes"`
	WindowS         float64           `json:"window_s"`
	ShareInUse      *float64          `json:"share_in_use"`
	ShareUnmeasured string            `json:"share_unmeasured,omitempty"`
	Minutes         []slotMinute      `json:"minutes"`
	WithPostMarks   int               `json:"with_post_marks"`
	NoStatement     int               `json:"no_statement"`
	UnknownSteps    map[string]int    `json:"unknown_steps,omitempty"`
	RelatedChecks   slotRelatedChecks `json:"related_checks"`
}

type slotMinute struct {
	Minute     time.Time `json:"minute"`
	ShareInUse float64   `json:"share_in_use"`
}

// slotRelatedChecks are the seconds of the window's related checks in their meaning and
// cross-project reads, the waits for a slot included. Each read holds a slot of its own.
type slotRelatedChecks struct {
	Unread string   `json:"unread,omitempty"`
	Checks int      `json:"checks"`
	SumS   *float64 `json:"sum_s"`
}

type activeSessions struct {
	Unmeasured string        `json:"unmeasured,omitempty"`
	IntervalS  float64       `json:"interval_s"`
	InVain     *activeNoWait `json:"while_a_search_waited_in_vain"`
	Other      *activeNoWait `json:"other"`
}

type activeNoWait struct {
	Samples int     `json:"samples"`
	Mean    float64 `json:"mean"`
	P95     int     `json:"p95"`
}

// searchSlotsOf reads the slots' readings over the measured window alone, since pg-statements
// samples on until the replay has ended.
func searchSlotsOf(step string, stmts *stepStatements, layout *stepLayout, ws, we time.Time) *searchSlotReadings {
	all, unread, err := readSlotSearches(step)
	if err != nil {
		return &searchSlotReadings{Unmeasured: err.Error()}
	}
	r := &searchSlotReadings{Unread: unread}
	searches := slices.DeleteFunc(all, func(s slotSearch) bool { return s.at.Before(ws) || !s.at.Before(we) })
	r.Searches, r.Outside = len(searches), len(all)-len(searches)
	switch {
	case len(searches) == 0:
		r.Unmeasured = fmt.Sprintf("%s holds no search of the measured window that reads (%d do not read)", searchRecordsFile, unread)
		return r
	case len(searches) > 0 && !slices.ContainsFunc(searches, func(s slotSearch) bool { return len(s.steps) > 0 }):
		r.Unmeasured = fmt.Sprintf("none of the window's %d search records holds a step: the server writes none", len(searches))
		return r
	}
	var vain []reportWindow
	r.Wait, vain = slotWaitOf(searches)
	r.Held = slotHoldOf(searches, layout, ws, we)
	r.ActiveNoWait = activeSessionsOf(stmts, vain, ws, we)
	return r
}

func slotWaitOf(searches []slotSearch) (w slotWait, vain []reportWindow) {
	var waits []int64
	for _, s := range searches {
		if s.source == searchorigin.AnswererSource {
			w.Answerer++
			continue
		}
		wait := s.step(stepMeaningSlot)
		if wait == nil && s.step(stepEmbed) == nil {
			continue
		}
		w.Asked++
		if wait == nil {
			continue
		}
		waits = append(waits, wait.us)
		if wait.outcome != "ok" {
			from := s.begin(stepMeaningSlot)
			vain = append(vain, reportWindow{From: from, To: from.Add(micros(wait.us))})
		}
	}
	w.Waited, w.WithoutSlot, w.Seconds = len(waits), len(vain), slotSecondsOf(waits)
	if w.Asked > 0 {
		w.WaitedShare, w.WithoutSlotShare = float64(w.Waited)/float64(w.Asked), float64(w.WithoutSlot)/float64(w.Asked)
	}
	return w, vain
}

func slotHoldOf(searches []slotSearch, layout *stepLayout, ws, we time.Time) slotHold {
	h := slotHold{SlotsAProcess: meaningSlotsAProcess, WindowS: we.Sub(ws).Seconds(), Minutes: []slotMinute{}}
	minutes := make([]time.Duration, (we.Sub(ws)+time.Minute-1)/time.Minute)
	var holds []int64
	var sum int64
	for _, s := range searches {
		if s.step(stepEmbed) == nil {
			continue
		}
		us, unknown := s.heldUS()
		holds, sum = append(holds, us), sum+us
		if s.postMarksInTheSlot() {
			h.WithPostMarks++
		}
		if s.step(stepStatement) == nil {
			h.NoStatement++
		}
		for _, name := range unknown {
			if h.UnknownSteps == nil {
				h.UnknownSteps = map[string]int{}
			}
			h.UnknownSteps[name]++
		}
		from := s.begin(stepEmbed)
		for i, until := int(from.Sub(ws)/time.Minute), from.Add(micros(us)); i < len(minutes) && from.Before(until); i++ {
			next := ws.Add(time.Duration(i+1) * time.Minute)
			if until.Before(next) {
				next = until
			}
			minutes[i] += next.Sub(from)
			from = next
		}
	}
	h.Searches, h.Seconds, h.SumS = len(holds), slotSecondsOf(holds), float64(sum)/1e6
	if layout == nil {
		h.ShareUnmeasured = "the step holds no readable " + layoutFileName + ", so the number of servers is not known"
		return h
	}
	for _, d := range layout.Deployments {
		if slices.Contains(d.Roles, "all") || slices.Contains(d.Roles, "api") {
			h.Processes += d.Replicas
		}
	}
	if h.Processes == 0 {
		h.ShareUnmeasured = layoutFileName + " names no server of the role all or api, which serve searches"
		return h
	}
	slots := float64(h.Processes * h.SlotsAProcess)
	h.ShareInUse = new(h.SumS / (slots * h.WindowS))
	for i, held := range minutes {
		minute := ws.Add(time.Duration(i) * time.Minute)
		h.Minutes = append(h.Minutes, slotMinute{Minute: minute, ShareInUse: held.Seconds() / (slots * min(time.Minute, we.Sub(minute)).Seconds())})
	}
	return h
}

func activeSessionsOf(stmts *stepStatements, vain []reportWindow, ws, we time.Time) activeSessions {
	if stmts == nil || stmts.Activity == nil {
		return activeSessions{Unmeasured: "the step holds no activity in a readable " + pgStatementsFileName}
	}
	a := activeSessions{IntervalS: stmts.Activity.IntervalS}
	var inVain, other []int
	for _, s := range stmts.Activity.Samples {
		if s.At.Before(ws) || !s.At.Before(we) {
			continue
		}
		n := s.Active
		for _, waiting := range s.Waiting {
			n -= waiting
		}
		if slices.ContainsFunc(vain, func(w reportWindow) bool { return !s.At.Before(w.From) && !s.At.After(w.To) }) {
			inVain = append(inVain, n)
		} else {
			other = append(other, n)
		}
	}
	a.InVain, a.Other = activeNoWaitOf(inVain), activeNoWaitOf(other)
	if a.InVain == nil && a.Other == nil {
		a.Unmeasured = fmt.Sprintf("%s holds no activity sample of the measured window (%d reads failed)", pgStatementsFileName, stmts.Activity.Failures)
	}
	return a
}

func activeNoWaitOf(counts []int) *activeNoWait {
	if len(counts) == 0 {
		return nil
	}
	slices.Sort(counts)
	sum := 0
	for _, n := range counts {
		sum += n
	}
	return &activeNoWait{Samples: len(counts), Mean: float64(sum) / float64(len(counts)), P95: nearestRank(counts, 0.95)}
}

// withRelatedChecks is r with the seconds of the related checks that the judge read from the step.
func (r *searchSlotReadings) withRelatedChecks(checks *relatedChecks) *searchSlotReadings {
	if r == nil {
		return &searchSlotReadings{Unmeasured: judgeInputFile + " holds no search_slots: its build did not read them"}
	}
	out := *r
	if r.Unmeasured != "" {
		return &out
	}
	if checks == nil {
		out.Held.RelatedChecks = slotRelatedChecks{Unread: "the step holds no " + relatedChecksFile}
		return &out
	}
	if _, ok := checks.column(relatedMeaningMSColumn); !ok {
		out.Held.RelatedChecks = slotRelatedChecks{Unread: relatedChecksFile + " has no column " + relatedMeaningMSColumn}
		return &out
	}
	var ms float64
	for _, name := range []string{relatedMeaningMSColumn, relatedLegMSColumn} {
		values, _ := checks.column(name)
		for _, v := range values {
			if n, ok := v.(float64); ok {
				ms += n
			}
		}
	}
	out.Held.RelatedChecks = slotRelatedChecks{Checks: len(checks.Rows), SumS: new(ms / 1000)}
	return &out
}

// oneAMinute is a with the first sample of each minute from its first sample on. The readings by
// minute take one sample of each: the most of many samples is higher than the most of few, so it
// would not compare with a run sampled once a minute.
func (a *pgActivityWindow) oneAMinute() *pgActivityWindow {
	if a == nil || a.IntervalS >= time.Minute.Seconds() {
		return a
	}
	out := &pgActivityWindow{IntervalS: time.Minute.Seconds(), Samples: []pgActivitySample{}, Failures: a.Failures}
	interval, last := time.Duration(a.IntervalS*float64(time.Second)), -1
	for _, s := range a.Samples {
		if minute := int(s.At.Sub(a.Samples[0].At).Round(interval) / time.Minute); minute > last {
			out.Samples, last = append(out.Samples, s), minute
		}
	}
	return out
}

func renderSearchSlotsMarkdown(b *strings.Builder, r *searchSlotReadings) {
	if r == nil {
		return
	}
	fmt.Fprint(b, "\n## Search slots\n\n")
	if r.Unmeasured != "" {
		fmt.Fprintf(b, "Unmeasured: %s.\n", r.Unmeasured)
		return
	}
	fmt.Fprintf(b, "A server has %d slots for searches by meaning.\nA search that finds none free waits for one, and answers by keywords alone if it gets none.\nThese readings decide nothing.\n\n", meaningSlotsAProcess)
	w, h, a := r.Wait, r.Held, r.ActiveNoWait
	fmt.Fprintf(b, "%d searches began in the window, and %d of them asked for a slot.\n\n", r.Searches, w.Asked)
	fmt.Fprintln(b, "| searches | count | p50 s | p95 s | p99 s | longest s |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
	seconds := func(s *slotSeconds) string {
		if s == nil {
			return "— | — | — | —"
		}
		return fmt.Sprintf("%.3f | %.3f | %.3f | %.3f", s.P50, s.P95, s.P99, s.Most)
	}
	fmt.Fprintf(b, "| waited for a slot | %d of %d (%.1f%%) | %s |\n", w.Waited, w.Asked, 100*w.WaitedShare, seconds(w.Seconds))
	fmt.Fprintf(b, "| ended without a slot | %d of %d (%.1f%%) | %s |\n", w.WithoutSlot, w.Asked, 100*w.WithoutSlotShare, seconds(nil))
	fmt.Fprintf(b, "| held a slot | %d | %s |\n\n", h.Searches, seconds(h.Seconds))
	if h.ShareInUse == nil {
		fmt.Fprintf(b, "Share of the slots in use: unmeasured, since %s.\nThe searches held slots for %.1f s together.\n", h.ShareUnmeasured, h.SumS)
	} else {
		fmt.Fprintf(b, "Share of the slots in use: %.3f, which is %.1f s held of %d servers x %d slots x %.0f s.\n", *h.ShareInUse, h.SumS, h.Processes, h.SlotsAProcess, h.WindowS)
		low, high := h.Minutes[0], h.Minutes[0]
		for _, m := range h.Minutes {
			if m.ShareInUse < low.ShareInUse {
				low = m
			}
			if m.ShareInUse > high.ShareInUse {
				high = m
			}
		}
		shown := func(m slotMinute) string {
			return fmt.Sprintf("%.3f at %s", m.ShareInUse, m.Minute.UTC().Format("15:04:05"))
		}
		fmt.Fprintf(b, "The lowest minute is %s and the highest %s; the first minute lacks the holds that began before it.\n", shown(low), shown(high))
		fmt.Fprintln(b, "The share is too low: a related-item check holds slots too, and no search record shows them.")
	}
	if c := h.RelatedChecks; c.SumS == nil {
		fmt.Fprintf(b, "The related checks' seconds are not read: %s.\n", c.Unread)
	} else {
		fmt.Fprintf(b, "The window's %d related checks spent %.1f s in the reads that hold a slot, their waits for one included.\n", c.Checks, *c.SumS)
	}
	if h.WithPostMarks > 0 {
		fmt.Fprintf(b, "%d of the %d holds include `%s`: the server of a record with no `%s` step gives the slot back after it.\n", h.WithPostMarks, h.Searches, stepPostMarks, stepStatementPage)
	}
	if h.NoStatement > 0 {
		fmt.Fprintf(b, "%d holds are too short: their first `%s` failed, so no step holds their wait for a connection.\n", h.NoStatement, stepBM25Read)
	}
	for _, name := range sortedKeys(h.UnknownSteps) {
		fmt.Fprintf(b, "This build does not know the step `%s`, and counts it as held in %d searches.\n", name, h.UnknownSteps[name])
	}
	if w.Answerer > 0 {
		fmt.Fprintf(b, "The question answerer's %d searches are in the holds and not in the waits, since the server records no wait of theirs.\n", w.Answerer)
	}
	if r.Outside > 0 {
		fmt.Fprintf(b, "%d search records began outside the measured window and are left out.\n", r.Outside)
	}
	if r.Unread > 0 {
		fmt.Fprintf(b, "%d search records do not read and are left out.\n", r.Unread)
	}
	if a.Unmeasured != "" {
		fmt.Fprintf(b, "\nActive sessions with no wait: unmeasured, since %s.\n", a.Unmeasured)
		return
	}
	fmt.Fprintf(b, "\n| active sessions with no wait, sampled every %g s | samples | mean | p95 |\n| --- | --- | --- | --- |\n", a.IntervalS)
	for _, side := range []struct {
		name string
		of   *activeNoWait
	}{{"while a search waited for a slot in vain", a.InVain}, {"in the other samples", a.Other}} {
		if side.of == nil {
			fmt.Fprintf(b, "| %s | 0 | — | — |\n", side.name)
			continue
		}
		fmt.Fprintf(b, "| %s | %d | %.1f | %d |\n", side.name, side.of.Samples, side.of.Mean, side.of.P95)
	}
}
