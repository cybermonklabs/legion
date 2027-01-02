package main

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

const meaningSlotsSetting = "DISPATCH_MEANING_SLOTS"

// defaultMeaningSlots is how many searches by meaning a Dispatch process runs at once where its
// environment does not set meaningSlotsSetting.
const defaultMeaningSlots = 4

const (
	stepMeaningSlot   = "meaning_slot"
	stepEmbed         = "embed"
	stepEmbedWait     = "embed_wait"
	stepBM25Read      = "bm25_read"
	stepSecondConn    = "second_connection"
	stepWordsRead     = "words_read"
	stepStatement     = "statement"
	stepStatementPage = "statement_page"
	stepPostMarks     = "post_marks"
	stepHelpers       = "statement_helpers"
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
	"rerank":                  outsideTheSlot,
	stepBM25Read:              inTheSlot,
	stepEmbedWait:             inTheSlot,
	stepSecondConn:            inTheSlot,
	stepWordsRead:             inTheSlot,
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
	stepHelpers:               withinAnotherStep,
}

// slotStep is one step of a search. helpers is of stepHelpers alone, and nil where the file gives no
// counts of it.
type slotStep struct {
	name, outcome string
	us            int64
	helpers       *searchHelpers
}

// searchHelpers are the parallel helpers that a search asked for and those that got a connection.
type searchHelpers struct{ asked, opened int }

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
// step and waits for embed alone, unless its server embeds the words beside second_connection and
// words_read. A bm25_read after the first, or after statement, is
// keyword_fallback's.
func (s slotSearch) heldUS() (us int64, unknown []string) {
	embedsBeside := slices.ContainsFunc([]string{stepBM25Read, stepEmbedWait, stepSecondConn, stepWordsRead}, func(name string) bool { return s.step(name) != nil })
	embedsAlone := s.shape != "" && !embedsBeside
	firstRead := true
	for _, step := range s.steps {
		place, known := searchStepPlaces[step.name]
		held := place == inTheSlot
		switch step.name {
		case stepEmbed:
			held = embedsAlone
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

// parseSearchSteps reads the steps column of searchRecordsFile, in the form that searchRecords
// writes. A list that ends inside a step does not read.
func parseSearchSteps(text string) ([]slotStep, bool) {
	if text == "" {
		return nil, true
	}
	var steps []slotStep
	for entry := range strings.SplitSeq(text, ";") {
		fields := strings.Split(entry, " ")
		if len(fields) != 3 && len(fields) != 5 {
			return nil, false
		}
		us, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, false
		}
		step := slotStep{name: fields[0], us: us, outcome: fields[2]}
		if len(fields) == 5 {
			step.helpers = &searchHelpers{}
			if n, err := fmt.Sscanf(fields[3]+" "+fields[4], "asked=%d opened=%d", &step.helpers.asked, &step.helpers.opened); err != nil || n != 2 {
				return nil, false
			}
		}
		steps = append(steps, step)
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
	Helpers      slotHelpers    `json:"helpers"`
	ActiveNoWait activeSessions `json:"active_no_wait"`
}

// slotHelpers are the parallel helpers of the window's searches over the vector arms. A search counts
// in the minute in which it began. Short counts the searches that got fewer than they asked for.
type slotHelpers struct {
	Unmeasured    string         `json:"unmeasured,omitempty"`
	Searches      int            `json:"searches"`
	Asked         int            `json:"asked"`
	Opened        int            `json:"opened"`
	Short         int            `json:"short_searches"`
	ShareUnopened *float64       `json:"share_unopened"`
	Minutes       []helperMinute `json:"minutes"`
}

type helperMinute struct {
	Minute        time.Time `json:"minute"`
	Asked         int       `json:"asked"`
	Opened        int       `json:"opened"`
	ShareUnopened *float64  `json:"share_unopened"`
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
// that end at a failed first bm25_read or words_read, which leave out the wait for the search's
// connection. Slots are those of all Processes together.
type slotHold struct {
	Searches        int               `json:"searches"`
	Seconds         *slotSeconds      `json:"seconds"`
	SumS            float64           `json:"sum_s"`
	Slots           int               `json:"slots"`
	SlotsByPod      map[string]int    `json:"slots_by_pod,omitempty"`
	SlotsFrom       string            `json:"slots_from"`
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
	Minute time.Time `json:"minute"`
	Share  float64   `json:"share_in_use"`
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
	r.Held = slotHoldOf(searches, slotServersOf(step, layout), ws, we)
	r.Helpers = slotHelpersOf(searches, ws, we)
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

type slotServers struct {
	processes, slots int
	byPod            map[string]int
	from, unmeasured string
}

type slotPodList struct {
	Items []struct {
		Metadata struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			Containers []struct {
				Name string `json:"name"`
				Env  []struct {
					Name  string `json:"name"`
					Value string `json:"value"`
				} `json:"env"`
			} `json:"containers"`
		} `json:"spec"`
		Status struct {
			Phase string `json:"phase"`
		} `json:"status"`
	} `json:"items"`
}

func servesSearches(roles []string) bool {
	return slices.Contains(roles, "all") || slices.Contains(roles, "api")
}

// slotServersOf counts the slots of the servers that serve searches, from the environment that each
// pod ran with at the window's start. Where no such pod is listed, each server of the layout has the
// default.
func slotServersOf(step string, layout *stepLayout) slotServers {
	pods, found, err := readStepFile[slotPodList](filepath.Join(step, podsWindowStartFile), "pods at the window's start", "a pod listing", true)
	s, set := slotServers{byPod: map[string]int{}}, 0
	for _, p := range pods.Items {
		if p.Metadata.Labels[dispatchRoleLabel] != "dispatch" || p.Status.Phase != "Running" {
			continue
		}
		for _, c := range p.Spec.Containers {
			if c.Name != cgroupDispatchContainer {
				continue
			}
			env := map[string]string{}
			for _, e := range c.Env {
				env[e.Name] = strings.TrimSpace(e.Value)
			}
			if roles := env["DISPATCH_ROLES"]; roles != "" && !servesSearches(strings.Split(roles, ",")) {
				continue
			}
			slots := defaultMeaningSlots
			if v := env[meaningSlotsSetting]; v != "" {
				if slots, err = strconv.Atoi(v); err != nil || slots < 1 {
					return slotServers{unmeasured: fmt.Sprintf("the pod %s has %s %q, which is no number of slots", p.Metadata.Name, meaningSlotsSetting, v)}
				}
				set++
			}
			s.byPod[p.Metadata.Name] = slots
			s.processes, s.slots = s.processes+1, s.slots+slots
		}
	}
	switch {
	case s.processes > 0 && set == s.processes:
		s.from = fmt.Sprintf("%s of each serving pod in %s", meaningSlotsSetting, podsWindowStartFile)
		return s
	case s.processes > 0 && set == 0:
		s.from = fmt.Sprintf("the server's default, since no serving pod in %s sets %s", podsWindowStartFile, meaningSlotsSetting)
		return s
	case s.processes > 0:
		s.from = fmt.Sprintf("%s of %d of the %d serving pods in %s, and the server's default for the others", meaningSlotsSetting, set, s.processes, podsWindowStartFile)
		return s
	}
	why := podsWindowStartFile + " lists no running server that serves searches"
	switch {
	case err != nil:
		why = err.Error()
	case !found:
		why = "the step holds no " + podsWindowStartFile
	}
	if layout == nil {
		return slotServers{unmeasured: why + " and no readable " + layoutFileName + ", so the number of servers is not known"}
	}
	for _, d := range layout.Deployments {
		if servesSearches(d.Roles) {
			s.processes += d.Replicas
		}
	}
	if s.processes == 0 {
		return slotServers{unmeasured: layoutFileName + " names no server of the role all or api, which serve searches"}
	}
	s.slots, s.from = s.processes*defaultMeaningSlots, "the server's default, since "+why
	return s
}

// minutesOf is how many minutes the window has, its last one cut short where the window ends in it.
func minutesOf(ws, we time.Time) int { return int((we.Sub(ws) + time.Minute - 1) / time.Minute) }

func slotHoldOf(searches []slotSearch, servers slotServers, ws, we time.Time) slotHold {
	h := slotHold{WindowS: we.Sub(ws).Seconds(), Minutes: []slotMinute{}, Processes: servers.processes, Slots: servers.slots, SlotsByPod: servers.byPod,
		SlotsFrom: servers.from, ShareUnmeasured: servers.unmeasured}
	minutes := make([]time.Duration, minutesOf(ws, we))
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
	if h.ShareUnmeasured != "" {
		return h
	}
	slots := float64(h.Slots)
	h.ShareInUse = new(h.SumS / (slots * h.WindowS))
	for i, held := range minutes {
		minute := ws.Add(time.Duration(i) * time.Minute)
		h.Minutes = append(h.Minutes, slotMinute{Minute: minute, Share: held.Seconds() / (slots * min(time.Minute, we.Sub(minute)).Seconds())})
	}
	return h
}

func slotHelpersOf(searches []slotSearch, ws, we time.Time) slotHelpers {
	h := slotHelpers{Minutes: []helperMinute{}}
	for i := range minutesOf(ws, we) {
		h.Minutes = append(h.Minutes, helperMinute{Minute: ws.Add(time.Duration(i) * time.Minute)})
	}
	uncounted := 0
	for _, s := range searches {
		step := s.step(stepHelpers)
		if step == nil {
			continue
		}
		if step.helpers == nil {
			uncounted++
			continue
		}
		m := &h.Minutes[s.at.Sub(ws)/time.Minute]
		m.Asked, m.Opened = m.Asked+step.helpers.asked, m.Opened+step.helpers.opened
		h.Searches, h.Asked, h.Opened = h.Searches+1, h.Asked+step.helpers.asked, h.Opened+step.helpers.opened
		if step.helpers.opened < step.helpers.asked {
			h.Short++
		}
	}
	switch {
	case h.Asked > 0:
	case h.Searches > 0:
		return slotHelpers{Searches: h.Searches, Unmeasured: fmt.Sprintf("none of the %d searches over the vector arms asked for a helper", h.Searches)}
	case uncounted > 0:
		return slotHelpers{Unmeasured: fmt.Sprintf("%s holds no counts of its %d `%s` steps", searchRecordsFile, uncounted, stepHelpers)}
	default:
		return slotHelpers{Unmeasured: fmt.Sprintf("none of the window's %d search records holds a `%s` step: this server writes no such step", len(searches), stepHelpers)}
	}
	h.ShareUnopened = new(float64(h.Asked-h.Opened) / float64(h.Asked))
	for i := range h.Minutes {
		if m := &h.Minutes[i]; m.Asked > 0 {
			m.ShareUnopened = new(float64(m.Asked-m.Opened) / float64(m.Asked))
		}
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

func lowestAndHighest(minutes []slotMinute) string {
	byShare := func(a, b slotMinute) int { return cmp.Compare(a.Share, b.Share) }
	shown := func(m slotMinute) string {
		return fmt.Sprintf("%.3f at %s", m.Share, m.Minute.UTC().Format("15:04:05"))
	}
	return fmt.Sprintf("The lowest minute is %s and the highest %s", shown(slices.MinFunc(minutes, byShare)), shown(slices.MaxFunc(minutes, byShare)))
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
	fmt.Fprint(b, "A server runs only so many searches by meaning at once, one in each of its slots.\nA search that finds none free waits for one, and answers by keywords alone if it gets none.\nThese readings decide nothing.\n\n")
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
		pods := slices.Sorted(maps.Keys(h.SlotsByPod))
		differ := slices.ContainsFunc(pods, func(p string) bool { return h.SlotsByPod[p]*h.Processes != h.Slots })
		servers := fmt.Sprintf("%d servers x %d slots", h.Processes, h.Slots/h.Processes)
		if differ {
			servers = fmt.Sprintf("%d servers with %d slots together", h.Processes, h.Slots)
		}
		fmt.Fprintf(b, "Share of the slots in use: %.3f, which is %.1f s held of %s x %.0f s.\n", *h.ShareInUse, h.SumS, servers, h.WindowS)
		fmt.Fprintf(b, "The number of slots is %s.\n", h.SlotsFrom)
		if differ {
			for i, p := range pods {
				pods[i] = fmt.Sprintf("`%s` %d", p, h.SlotsByPod[p])
			}
			fmt.Fprintf(b, "The servers do not have the same number of slots: %s.\n", strings.Join(pods, ", "))
		}
		fmt.Fprintf(b, "%s; the first minute lacks the holds that began before it.\n", lowestAndHighest(h.Minutes))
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
	if p := r.Helpers; p.ShareUnopened == nil {
		fmt.Fprintf(b, "\nParallel helpers that got no connection: unmeasured, since %s.\n", p.Unmeasured)
	} else {
		var minutes []slotMinute
		for _, m := range p.Minutes {
			if m.ShareUnopened != nil {
				minutes = append(minutes, slotMinute{Minute: m.Minute, Share: *m.ShareUnopened})
			}
		}
		fmt.Fprintf(b, "\nParallel helpers that got no connection: %.3f, which is %d of the %d that %d searches asked for, in %d of these searches.\n%s.\n",
			*p.ShareUnopened, p.Asked-p.Opened, p.Asked, p.Searches, p.Short, lowestAndHighest(minutes))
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
