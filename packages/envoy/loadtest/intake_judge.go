package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	intakePass    = "pass"
	intakeFail    = "fail"
	intakeUnknown = "not measured"
	intakeReading = "reading"

	intakePage  = "page"
	intakeQuiet = "quiet"

	intakeAtListener = "listener"

	intakeRoundsTwice = 0.01
	intakeLoadShare   = 0.99
	intakeStopShare   = 0.95

	intakeLostOneIn     = 10_000
	intakeAnswerP99     = 1000
	intakeGitHubLongest = 8000
	intakeSlackLongest  = 2500
	intakeArrivedP99    = 2000

	intakeEmptyAfter   = 3 * time.Minute
	intakeCatchUp      = 30 * time.Minute
	intakePageLimit    = 12 * time.Minute
	intakeWarnFrom     = 55 * time.Minute
	intakeWarnTo       = 80 * time.Minute
	intakeDuplicateAge = 72 * time.Hour
	intakeProcessEnds  = 3
	intakeNamesPrinted = 50
)

type intakeNumbers struct {
	rate    float64
	length  time.Duration
	records int
}

var (
	intakeRounds = intakeNumbers{rate: 1080, length: 30 * time.Minute, records: 73_000}
	intakeStop   = intakeNumbers{rate: 110, length: 15 * time.Minute}
)

type intakeLoad struct {
	Check     string `json:"check"`
	Target    string `json:"target"`
	Lane      string `json:"lane"`
	StatusApp string `json:"status_app"`
	CIRecords int    `json:"ci_records"`
}

type intakeInstant struct {
	At    time.Time `json:"at"`
	What  string    `json:"what"`
	Event string    `json:"event"`
}

type failedDelivery struct {
	ID        string    `json:"id"`
	Failure   string    `json:"failure"`
	Received  time.Time `json:"received"`
	Published time.Time `json:"published"`
}

type alarmNotice struct {
	Incident struct {
		PolicyName string      `json:"policy_name"`
		State      string      `json:"state"`
		StartedAt  json.Number `json:"started_at"`
	} `json:"incident"`
	Published    time.Time `json:"published"`
	Subscription string    `json:"subscription"`
}

type intakeLine struct {
	Line     string   `json:"line"`
	Limit    string   `json:"limit,omitempty"`
	Measured string   `json:"measured"`
	Result   string   `json:"result"`
	Names    []string `json:"names,omitempty"`
}

type intakeWaiting struct {
	Minute time.Time `json:"minute"`
	CI     *int64    `json:"ci"`
	Other  *int64    `json:"other"`
}

type intakeVerdict struct {
	Check   string          `json:"check"`
	Target  string          `json:"target,omitempty"`
	Verdict string          `json:"verdict"`
	Passed  bool            `json:"passed"`
	Lines   []intakeLine    `json:"lines"`
	Waiting []intakeWaiting `json:"waiting,omitempty"`
}

func (v *intakeVerdict) judge(line, limit, measured string, holds bool, names ...string) {
	result := intakeFail
	if holds {
		result = intakePass
	}
	v.Lines = append(v.Lines, intakeLine{Line: line, Limit: limit, Measured: measured, Result: result, Names: names})
}

func (v *intakeVerdict) unknown(line, limit, why string) {
	v.Lines = append(v.Lines, intakeLine{Line: line, Limit: limit, Measured: why, Result: intakeUnknown})
}

func (v *intakeVerdict) reading(line, measured string) {
	v.Lines = append(v.Lines, intakeLine{Line: line, Measured: measured, Result: intakeReading})
}

func readIntakeFile[T any](dir, name string) (T, error) {
	var out T
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

func readIntakeLines[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []T
	for lines := json.NewDecoder(f); ; {
		var line T
		if err := lines.Decode(&line); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("entry %d of %s: %w", len(out)+1, filepath.Base(path), err)
		}
		out = append(out, line)
	}
}

type intakeRun struct {
	dir      string
	name     string
	load     intakeLoad
	sender   webhooksRecord
	accepted []acceptedDelivery
	handled  map[string]time.Time
	last     time.Time
	failed   []failedDelivery
	instants []intakeInstant
	errs     map[string]error
}

func readIntakeRun(dir string) (*intakeRun, error) {
	r := &intakeRun{dir: dir, handled: map[string]time.Time{}, errs: map[string]error{}}
	var err error
	if r.load, err = readIntakeFile[intakeLoad](dir, "load.json"); err != nil {
		return nil, err
	}
	r.name = r.load.Check
	if r.load.Lane != "" {
		r.name += " " + r.load.Lane
	}
	b, err := os.ReadFile(filepath.Join(dir, "webhooks.json"))
	if err == nil {
		err = json.Unmarshal(b, &r.sender)
	}
	r.errs["webhooks.json"] = err
	r.accepted, r.errs["accepted.jsonl"] = readIntakeLines[acceptedDelivery](filepath.Join(dir, "accepted.jsonl"))
	handled, err := readIntakeLines[handledDelivery](filepath.Join(dir, "handled.jsonl"))
	r.errs["handled.jsonl"] = err
	for _, h := range handled {
		r.handled[h.ID] = h.At
		if h.At.After(r.last) {
			r.last = h.At
		}
	}
	r.failed, r.errs["failed.jsonl"] = readIntakeLines[failedDelivery](filepath.Join(dir, "failed.jsonl"))
	r.instants, r.errs["instants.jsonl"] = readIntakeLines[intakeInstant](filepath.Join(dir, "instants.jsonl"))
	return r, nil
}

func (r *intakeRun) lacks(names ...string) error {
	for _, name := range names {
		if err := r.errs[name]; err != nil {
			return err
		}
	}
	return nil
}

func (r *intakeRun) instant(what, event string) (time.Time, bool) {
	for _, i := range r.instants {
		if i.What == what && i.Event == event {
			return i.At, true
		}
	}
	return time.Time{}, false
}

func (r *intakeRun) planned() int {
	n := 0
	for _, m := range r.sender.Minutes {
		n += m.Planned
	}
	return n
}

func (r *intakeRun) rate() float64 {
	return float64(r.planned()) / r.sender.PlannedUntil.Sub(r.sender.Started).Seconds()
}

func (r *intakeRun) provable(d acceptedDelivery) bool {
	if d.Route == webhookSlackEvent {
		return true
	}
	_, sent := webhookBodies[d.Event]
	return sent && (d.Event != "status" || r.load.StatusApp == webhookTargetApp)
}

func (r *intakeRun) reasons(id string, after time.Time) []failedDelivery {
	found := slices.DeleteFunc(slices.Clone(r.failed), func(f failedDelivery) bool { return f.ID != id || !f.Published.After(after) })
	slices.SortFunc(found, func(a, b failedDelivery) int { return a.Published.Compare(b.Published) })
	return found
}

func (v *intakeVerdict) durable(r *intakeRun) string {
	line, limit := r.name+": every event with a 2xx was handled, by its key in "+intakeHandledBucket+", or lies in the failed place", "none missing"
	if r.load.Target == intakeAtListener {
		v.unknown(line, limit, "at the listener's own address a 2xx is the handler's answer, and it writes no key")
		return intakeUnknown
	}
	if err := r.lacks("accepted.jsonl", "handled.jsonl", "failed.jsonl"); err != nil {
		v.unknown(line, limit, err.Error())
		return intakeUnknown
	}
	accepted, err := os.Open(filepath.Join(r.dir, "accepted.jsonl"))
	if err != nil {
		v.unknown(line, limit, err.Error())
		return intakeUnknown
	}
	defer func() { _ = accepted.Close() }()
	var ids strings.Builder
	for id := range r.handled {
		ids.WriteString(id + "\n")
	}
	own, failed := map[string]bool{}, map[string]bool{}
	for _, d := range r.accepted {
		own[d.ID] = true
	}
	for _, f := range r.failed {
		if own[f.ID] {
			failed[f.ID] = true
		}
	}
	for id := range failed {
		ids.WriteString(id + "\n")
	}
	record, err := compareIntake(accepted, strings.NewReader(ids.String()), r.provable)
	if err != nil {
		v.unknown(line, limit, err.Error())
		return intakeUnknown
	}
	measured := fmt.Sprintf("%d with a 2xx: %d keys say handled, %d lie in the failed place, %d are missing, %d are not provable",
		record.Accepted, len(r.handled), len(failed), record.Missing, record.NotProvable)
	if record.Missing == 0 && record.NotProvable > 0 {
		v.unknown(line, limit, measured+": the listener writes no key for their kind")
		return intakeUnknown
	}
	v.judge(line, limit, measured, record.Missing == 0, record.MissingFirst...)
	return v.Lines[len(v.Lines)-1].Result
}

func (v *intakeVerdict) lost(r *intakeRun) string {
	line, limit := r.name+": events that got no 2xx on any post, each named", fmt.Sprintf("at most 1 in %d", intakeLostOneIn)
	lines, err := readIntakeLines[unacceptedDelivery](filepath.Join(r.dir, "unaccepted.jsonl"))
	if err = cmp.Or(err, r.lacks("webhooks.json", "accepted.jsonl")); err != nil {
		v.unknown(line, limit, err.Error())
		return intakeUnknown
	}
	seen := map[string]bool{}
	for _, d := range r.accepted {
		seen[d.ID] = true
	}
	names := make([]string, 0, len(lines))
	for _, d := range lines {
		seen[d.ID] = true
		names = append(names, fmt.Sprintf("%s %s %s %s", d.ID, d.Route, d.Planned.UTC().Format(time.RFC3339Nano), strings.TrimSuffix(d.Answer+"/"+d.Again, "/")))
	}
	planned := r.planned()
	measured := fmt.Sprintf("%d of %d", len(lines), planned)
	if planned == 0 || len(seen) != planned {
		v.unknown(line, limit, fmt.Sprintf("%s, but -accepted and -unaccepted name %d of the planned events", measured, len(seen)))
		return intakeUnknown
	}
	v.judge(line, limit, measured, len(lines)*intakeLostOneIn <= planned, names...)
	return v.Lines[len(v.Lines)-1].Result
}

func milliseconds(ms float64) string {
	if math.IsInf(ms, 1) {
		return "never"
	}
	return strconv.FormatFloat(math.Round(ms), 'f', 0, 64) + " ms"
}

func (v *intakeVerdict) answers(r *intakeRun) {
	for _, route := range []struct {
		name, of string
		longest  float64
	}{{"GitHub", webhookGitHubRoute, intakeGitHubLongest}, {"Slack", webhookSlackEvent, intakeSlackLongest}} {
		p99, longest := "99th percentile of the answer to "+route.name, "longest wait for an answer to "+route.name
		limits := []string{"at most " + milliseconds(intakeAnswerP99), "at most " + milliseconds(route.longest)}
		var got webhooksRouteAnswers
		err := r.lacks("webhooks.json")
		if err == nil {
			err = errors.New("the sender's record has no answer of this route")
			if r.sender.Answers != nil {
				if times, ok := r.sender.Answers.Routes[route.of]; ok && times.Ms.N > 0 {
					got, err = times, nil
				}
			}
		}
		if err != nil {
			v.unknown(p99, limits[0], err.Error())
			v.unknown(longest, limits[1], err.Error())
			continue
		}
		v.judge(p99, limits[0], fmt.Sprintf("%s over %d answers", milliseconds(got.Ms.P99), got.Ms.N), got.Ms.P99 <= intakeAnswerP99)
		v.judge(longest, limits[1], milliseconds(got.LongestWaitMs), got.LongestWaitMs <= route.longest)
	}
}

type backlogSample struct {
	at      time.Time
	waiting int64
}

func readBacklog(path string) ([]backlogSample, error) {
	page, err := readIntakeFile[openDocsMonitoringResponse](filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	if page.NextPageToken != "" || len(page.TimeSeries) != 1 {
		return nil, fmt.Errorf("%s holds %d series and names a next page: %t; the samples of one subscription are one series on one page", filepath.Base(path), len(page.TimeSeries), page.NextPageToken != "")
	}
	var samples []backlogSample
	for _, p := range page.TimeSeries[0].Points {
		at, err := time.Parse(time.RFC3339Nano, p.Interval.EndTime)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		n, err := strconv.ParseInt(p.Value.Int64Value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", filepath.Base(path), p.Interval.EndTime, err)
		}
		samples = append(samples, backlogSample{at: at.UTC(), waiting: n})
	}
	slices.SortFunc(samples, func(a, b backlogSample) int { return a.at.Compare(b.at) })
	return samples, nil
}

func (v *intakeVerdict) drained(r *intakeRun) (time.Time, bool) {
	line := r.name + ": both work subscriptions were empty"
	limit := "a sample of 0 on each, at least " + intakeEmptyAfter.String() + " after the last handled event"
	ci, ciErr := readBacklog(filepath.Join(r.dir, "backlog-ci.json"))
	other, otherErr := readBacklog(filepath.Join(r.dir, "backlog-other.json"))
	if err := cmp.Or(ciErr, otherErr, r.lacks("handled.jsonl")); err != nil {
		v.unknown(line, limit, err.Error())
		return time.Time{}, false
	}
	minutes := map[time.Time]*intakeWaiting{}
	var empty time.Time
	both := true
	for i, samples := range [][]backlogSample{ci, other} {
		found := false
		for _, s := range samples {
			minute := s.at.Truncate(time.Minute)
			if minutes[minute] == nil {
				minutes[minute] = &intakeWaiting{Minute: minute}
			}
			if i == 0 {
				minutes[minute].CI = &s.waiting
			} else {
				minutes[minute].Other = &s.waiting
			}
			if !found && s.waiting == 0 && !s.at.Before(r.last.Add(intakeEmptyAfter)) {
				found = true
				if s.at.After(empty) {
					empty = s.at
				}
			}
		}
		both = both && found
	}
	for _, minute := range slices.SortedFunc(maps.Keys(minutes), time.Time.Compare) {
		v.Waiting = append(v.Waiting, *minutes[minute])
	}
	if r.last.IsZero() {
		v.unknown(line, limit, "no event was handled")
		return time.Time{}, false
	}
	if !both {
		v.judge(line, limit, "no such sample on both; the last event was handled at "+r.last.Format(time.RFC3339), false)
		return time.Time{}, false
	}
	v.judge(line, limit, fmt.Sprintf("both at %s, the last event handled at %s", empty.Format(time.RFC3339), r.last.Format(time.RFC3339)), true)
	return empty, true
}

func sendTimes(sends []agentSend, from, to time.Time) (answered, arrived []float64) {
	since := func(at *time.Time, sent time.Time) float64 {
		if at == nil {
			return math.Inf(1)
		}
		return float64(at.Sub(sent)) / float64(time.Millisecond)
	}
	for _, s := range sends {
		if s.Sent.After(from) && !s.Sent.After(to) {
			answered, arrived = append(answered, since(s.Answered, s.Sent)), append(arrived, since(s.Arrived, s.Sent))
		}
	}
	slices.Sort(answered)
	slices.Sort(arrived)
	return answered, arrived
}

func (v *intakeVerdict) agents(r *intakeRun, empty time.Time, wasEmpty bool) {
	agents, err := readIntakeFile[intakeAgentsRecord](r.dir, "agents.json")
	if err == nil && agents.Ended == nil {
		err = errors.New("the sessions' record has no end, so their process was cut off")
	}
	if err == nil {
		err = r.lacks("webhooks.json")
	}
	once := r.name + ": no session got a second message of one event on one topic"
	switch {
	case err != nil:
		v.unknown(once, "0", err.Error())
	case agents.Events == 0:
		v.unknown(once, "0", "no session got an event")
	default:
		var names []string
		for _, again := range agents.Repeats {
			names = append(names, fmt.Sprintf("%s %s %s %d times", again.Event, again.Session, again.Topic, len(again.At)))
		}
		v.judge(once, "0", fmt.Sprintf("%d of %d events seen", len(agents.Repeats), agents.Events), len(agents.Repeats) == 0, names...)
		v.reading(r.name+": messages of the stream delivered to a session again, which its client drops", strconv.FormatInt(agents.Delivery.Duplicates, 10))
	}
	loadEnd := r.sender.PlannedUntil
	windows := []struct {
		when string
		ends []time.Time
		from time.Time
		err  error
	}{{when: "during the load", from: r.sender.Started, ends: []time.Time{loadEnd}, err: err}, {when: "while the rest is worked off", from: loadEnd, ends: []time.Time{r.last, empty}, err: err}}
	switch {
	case err != nil:
	case !wasEmpty:
		windows[1].err = errors.New("the instant when both subscriptions were empty is not known")
	case agents.Ended.Before(empty):
		windows[1].err = errors.New("the sessions ended before both subscriptions were empty")
	}
	for _, w := range windows {
		worst := []float64{0, 0}
		sends := 0
		for _, to := range w.ends {
			answered, arrived := sendTimes(agents.Sends, w.from, to)
			if len(answered) == 0 {
				continue
			}
			sends = max(sends, len(answered))
			worst[0], worst[1] = max(worst[0], nearestRank(answered, 0.99)), max(worst[1], nearestRank(arrived, 0.99))
		}
		if w.err == nil && sends == 0 {
			w.err = fmt.Errorf("no send %s", w.when)
		}
		for i, line := range []struct {
			what  string
			limit float64
		}{{"answered", intakeAnswerP99}, {"arrived", intakeArrivedP99}} {
			what, limit := fmt.Sprintf("%s: an agent's send %s, %s, 99th percentile", r.name, line.what, w.when), "at most "+milliseconds(line.limit)
			if w.err != nil {
				v.unknown(what, limit, w.err.Error())
				continue
			}
			v.judge(what, limit, fmt.Sprintf("%s over %d sends", milliseconds(worst[i]), sends), worst[i] <= line.limit)
		}
	}
}

func (v *intakeVerdict) roundsLoad(r *intakeRun, want intakeNumbers) string {
	line := "the load was the check's"
	limit := fmt.Sprintf("%g events a second for %s, %d CI records, %g of the events sent twice", want.rate, want.length, want.records, intakeRoundsTwice)
	if err := r.lacks("webhooks.json"); err != nil {
		v.unknown(line, limit, err.Error())
		return intakeUnknown
	}
	length, planned, twice := r.sender.PlannedUntil.Sub(r.sender.Started), r.planned(), 0
	if r.sender.Twice != nil {
		twice = r.sender.Twice.Planned
	}
	share := float64(twice) / float64(max(planned, 1))
	v.judge(line, limit, fmt.Sprintf("%.1f a second for %s, %d CI records, %.4f sent twice", r.rate(), length.Round(time.Second), r.load.CIRecords, share),
		r.rate() >= intakeLoadShare*want.rate && length >= time.Duration(intakeLoadShare*float64(want.length)) &&
			r.load.CIRecords == want.records && math.Abs(share-intakeRoundsTwice) <= intakeRoundsTwice/10)
	return v.Lines[len(v.Lines)-1].Result
}

func (v *intakeVerdict) restarts(r *intakeRun) {
	line := "within the load the hub's servers, the listener and each receiver restarted, one after the other"
	limit := "3 servers, each only when the one before is current; then the listener; then each receiver"
	if err := r.lacks("webhooks.json", "instants.jsonl"); err != nil {
		v.unknown(line, limit, err.Error())
		return
	}
	free := r.sender.Started
	order := map[string]int{"hub": 0, "listener": 1, "receiver": 2}
	counts := make([]int, len(order))
	var broken []string
	stage := 0
	for _, deleted := range r.instants {
		kind, _, _ := strings.Cut(deleted.What, "-")
		at, restarted := order[kind]
		if deleted.Event != "deleted" || !restarted {
			continue
		}
		done := "ready"
		if kind == "hub" {
			done = "current"
		}
		until, back := r.instant(deleted.What, done)
		if !back || deleted.At.Before(free) || until.After(r.sender.PlannedUntil) || at < stage {
			broken = append(broken, deleted.What)
		}
		counts[at]++
		free, stage = until, at
	}
	v.judge(line, limit, fmt.Sprintf("%d servers, %d listeners, %d receivers; out of order or outside the load: %d", counts[0], counts[1], counts[2], len(broken)),
		counts[0] == 3 && counts[1] == 1 && (counts[2] > 0 || r.load.Target == intakeAtListener) && len(broken) == 0, broken...)
}

func (v *intakeVerdict) conclude() {
	v.Passed = !slices.ContainsFunc(v.Lines, func(l intakeLine) bool { return l.Result == intakeFail || l.Result == intakeUnknown })
	v.Verdict = intakeFail
	if v.Passed {
		v.Verdict = intakePass
	}
}

func judgeRounds(r *intakeRun, want intakeNumbers) *intakeVerdict {
	v := &intakeVerdict{Check: "rounds", Target: r.load.Target}
	handled := v.durable(r)
	empty, wasEmpty := time.Time{}, false
	if r.load.Target != intakeAtListener {
		empty, wasEmpty = v.drained(r)
	}
	lost := v.lost(r)
	v.answers(r)
	v.agents(r, empty, wasEmpty)
	load := v.roundsLoad(r, want)
	v.restarts(r)
	if r.load.Target != intakeAtListener {
		v.conclude()
		return v
	}
	switch v.Passed = load == intakePass && (handled == intakeFail || lost == intakeFail); {
	case v.Passed:
		v.Verdict = "control fails as it must"
	case load != intakePass:
		v.Verdict = "control had another load: this round does not count"
	default:
		v.Verdict = "control passed: this round does not count"
	}
	return v
}

type intakeAlarms struct {
	notices  []alarmNotice
	policies map[string]string
	sources  map[string]string
	err      error
}

type alarmQuery struct {
	policy  string
	began   time.Time
	sources []string
}

type alarmOpened struct {
	began, published time.Time
	source           string
}

func (o alarmOpened) String() string {
	return "notice at " + o.published.Format(time.RFC3339) + " on the " + o.source + " source, the incident began at " + o.began.Format(time.RFC3339)
}

func (a intakeAlarms) since(q alarmQuery) ([]alarmOpened, error) {
	policy := a.policies[q.policy]
	switch {
	case a.err != nil:
		return nil, a.err
	case policy == "":
		return nil, fmt.Errorf("no -policy %s=<name>", q.policy)
	}
	sourceOf := map[string]string{}
	for _, source := range q.sources {
		if a.sources[source] == "" {
			return nil, fmt.Errorf("no -notice-source %s=<subscription>", source)
		}
		sourceOf[a.sources[source]] = source
	}
	var opened []alarmOpened
	for _, n := range a.notices {
		source := sourceOf[n.Subscription]
		if source == "" || n.Incident.PolicyName != policy || !strings.EqualFold(n.Incident.State, "open") {
			continue
		}
		seconds, err := n.Incident.StartedAt.Float64()
		if err != nil {
			return nil, fmt.Errorf("a notice of %s: %w", policy, err)
		}
		if n.Published.IsZero() {
			return nil, fmt.Errorf("a notice of %s does not say when it was published", policy)
		}
		if began := time.UnixMilli(int64(seconds * 1000)).UTC(); !began.Before(q.began) {
			opened = append(opened, alarmOpened{began: began, published: n.Published.UTC(), source: source})
		}
	}
	slices.SortFunc(opened, func(a, b alarmOpened) int { return a.published.Compare(b.published) })
	return opened, nil
}

func (v *intakeVerdict) opens(alarms intakeAlarms, q alarmQuery, line, limit string, from, least, most time.Time) {
	opened, err := alarms.since(q)
	switch {
	case err != nil:
		v.unknown(line, limit, err.Error())
	case len(opened) == 0:
		v.judge(line, limit, "no notice on the "+strings.Join(q.sources, " or the ")+" source of an incident that began after "+q.began.Format(time.RFC3339), false)
	default:
		first := opened[0]
		v.judge(line, limit, fmt.Sprintf("%s after %s: %s", first.published.Sub(from).Round(time.Second), from.Format(time.RFC3339), first), !first.published.Before(least) && !first.published.After(most))
	}
}

func (v *intakeVerdict) stop(r *intakeRun, alarms intakeAlarms, want intakeNumbers) {
	stopping, asked := r.instant(r.load.Lane, "stopping")
	stopped, began := r.instant(r.load.Lane, "stopped")
	started, ended := r.instant(r.load.Lane, "started")
	length := r.name + ": the stop and its load"
	lengthLimit := fmt.Sprintf("%s at %g events a second", want.length, want.rate)
	caught := fmt.Sprintf("%s: the events that waited were handled within %s after the start, and none before it", r.name, intakeCatchUp)
	counted, cause := stopped, "the first denied read in the listener's log"
	if r.load.Lane == "write" {
		counted, cause = stopping, "the stop was asked for"
	}
	paged, pageLimit := r.name+": the first page after the stop", "within "+intakePageLimit.String()+" after "+cause
	if err := r.lacks("webhooks.json", "accepted.jsonl", "handled.jsonl", "failed.jsonl", "instants.jsonl"); err != nil || !asked || !began || !ended {
		why := "instants.jsonl lacks the stop or the start"
		if err != nil {
			why = err.Error()
		}
		v.unknown(length, lengthLimit, why)
		v.unknown(caught, "all", why)
		v.unknown(paged, pageLimit, why)
		return
	}
	v.judge(length, lengthLimit, fmt.Sprintf("%s from %s at %.1f a second", started.Sub(stopped).Round(time.Second), stopped.Format(time.RFC3339), r.rate()),
		started.Sub(stopped) >= time.Duration(intakeStopShare*float64(want.length)) && r.rate() >= intakeStopShare*want.rate &&
			!r.sender.Started.After(stopped) && !r.sender.PlannedUntil.Before(started))
	waits := fmt.Sprintf("the stop %s", stopped.Sub(stopping).Round(time.Second))
	if starting, again := r.instant(r.load.Lane, "starting"); again {
		waits += fmt.Sprintf(", the start %s", started.Sub(starting).Round(time.Second))
	}
	v.reading(r.name+": the time from asking to seeing", waits)
	moved := maps.Clone(r.handled)
	for _, f := range r.failed {
		if _, handled := moved[f.ID]; !handled {
			moved[f.ID] = f.Published
		}
	}
	waited := map[string]bool{}
	var early, late []string
	var last time.Time
	for _, d := range r.accepted {
		inLane := r.load.Lane == "write" || webhookCILane[d.Event] == (r.load.Lane == "ci")
		if waited[d.ID] || !inLane || !r.provable(d) || d.At.Before(stopped) || !d.At.Before(started) {
			continue
		}
		waited[d.ID] = true
		at, known := moved[d.ID]
		switch {
		case !known || at.After(started.Add(intakeCatchUp)):
			late = append(late, d.ID)
		case at.Before(started):
			early = append(early, d.ID)
		}
		if at.After(last) {
			last = at
		}
	}
	if r.load.Lane == "write" {
		lines, err := readIntakeLines[unacceptedDelivery](filepath.Join(r.dir, "unaccepted.jsonl"))
		refused := 0
		for _, d := range lines {
			if !d.At.Before(stopped) && d.At.Before(started) {
				refused++
			}
		}
		line, limit := r.name+": without the right to write the receivers accepted nothing, so nothing waited", "no 2xx, and events without one"
		if err != nil {
			v.unknown(line, limit, err.Error())
		} else {
			v.judge(line, limit, fmt.Sprintf("%d with a 2xx, %d without", len(waited), refused), len(waited) == 0 && refused > 0)
		}
	} else {
		v.judge(caught, "all, and at least one waited", fmt.Sprintf("%d waited: %d handled before the start, so the stop did not stop them; %d later or never; the last at %s",
			len(waited), len(early), len(late), last.Format(time.RFC3339)), len(waited) > 0 && len(early) == 0 && len(late) == 0, slices.Concat(early, late)...)
	}
	v.opens(alarms, alarmQuery{r.load.Lane, stopping, []string{intakePage}}, paged, pageLimit, counted, stopping, counted.Add(intakePageLimit))
}

type intakeResend struct {
	at     time.Time
	output string
}

type intakeOldCopy struct {
	ID       string    `json:"id"`
	Received time.Time `json:"received"`
}

type intakeOldRecord struct {
	At      time.Time     `json:"at"`
	Older   intakeOldCopy `json:"older"`
	Younger intakeOldCopy `json:"younger"`
}

var (
	resendingLine     = regexp.MustCompile(`Resending delivery "([^"]+)" \(failure `)
	resendWarningLine = regexp.MustCompile(`warning: delivery "([^"]+)" is older than 72 hours`)
	resendSummaryLine = regexp.MustCompile(`Resent \d+ of \d+ failed deliveries`)
)

type resendSaid struct {
	resent, warned, stray map[string]int
}

func readResend(text string) resendSaid {
	said := resendSaid{resent: map[string]int{}, warned: map[string]int{}, stray: map[string]int{}}
	open := map[string]bool{}
	for line := range strings.Lines(text) {
		if m := resendingLine.FindStringSubmatch(line); m != nil {
			said.resent[m[1]]++
			open[m[1]] = true
		}
		if m := resendWarningLine.FindStringSubmatch(line); m != nil {
			if open[m[1]] {
				said.warned[m[1]]++
			} else {
				said.stray[m[1]]++
			}
		}
		if resendSummaryLine.MatchString(line) {
			clear(open)
		}
	}
	return said
}

func (v *intakeVerdict) warnings(line, text string, old intakeOldRecord, failing intakeBadEvent, resent time.Time) {
	limit := "a warning for the copy that is 73 hours old, between its line and the summary, and none for the one of 71 hours"
	said, older, younger := readResend(text), old.Older.ID, old.Younger.ID
	measured := fmt.Sprintf("%s, 73 hours old: %d resent, %d warnings; %s, 71 hours old: %d resent, %d warnings; %d warnings elsewhere",
		older, said.resent[older], said.warned[older], younger, said.resent[younger], said.warned[younger], said.stray[older]+said.stray[younger])
	wrong := said.warned[younger] + said.stray[older] + said.stray[younger]
	switch {
	case resent.Sub(old.Younger.Received) >= intakeDuplicateAge || resent.Sub(failing.At) >= intakeDuplicateAge:
		v.unknown(line, limit, "the younger event was 72 hours old itself when the command ran")
	case wrong == 0 && (said.resent[younger] < 2 || said.warned[older] == 0 && said.resent[older] < 2):
		v.unknown(line, limit, measured+"; an event and its copy make 2, so the command has not taken each copy yet")
	default:
		v.judge(line, limit, measured, said.warned[older] > 0 && wrong == 0)
	}
}

func (v *intakeVerdict) badEvents(r *intakeRun, alarms intakeAlarms, resend intakeResend) {
	place, onward := "both bad events lie in the failed place with their reasons", "other events went on arriving until the failing one was set aside"
	warned, quiet := "the event that always fails warned after about an hour", "the event that always fails paged nobody"
	full, again := "the failed place's alarm fired", "after the operator's command both bad events came to the handler again"
	shown, twice := "the command's output and log show both ids and reasons and nothing of the bodies", "for an event older than 72 hours the command first warned that an agent may get it a second time"
	lines := []string{place, onward, warned, quiet, full, again, shown, twice}
	bad, err := readIntakeFile[intakeBadRecord](r.dir, "bad.json")
	if err = cmp.Or(err, r.lacks("webhooks.json", "handled.jsonl", "failed.jsonl")); err != nil {
		for _, line := range lines {
			v.unknown(line, "", err.Error())
		}
		return
	}
	events := []intakeBadEvent{bad.Refused, bad.Failing}
	var found []string
	var first [2]failedDelivery
	for i, e := range events {
		if f := r.reasons(e.ID, time.Time{}); len(f) > 0 && f[0].Failure != "" {
			first[i] = f[0]
			found = append(found, fmt.Sprintf("%s: %s after %s", e.ID, f[0].Failure, f[0].Published.Sub(f[0].Received).Round(time.Second)))
		}
	}
	v.judge(place, "2 with a reason", fmt.Sprintf("%d: %s", len(found), strings.Join(found, "; ")), len(found) == 2)
	aside := first[1].Published
	if aside.IsZero() {
		v.unknown(onward, "", "the failing event was not set aside")
		v.unknown(quiet, "no page", "the failing event was not set aside")
	} else {
		v.judge(onward, "until "+aside.Format(time.RFC3339), "until "+r.sender.PlannedUntil.Format(time.RFC3339), !r.sender.PlannedUntil.Before(aside))
	}
	v.opens(alarms, alarmQuery{"warning", bad.Failing.At, []string{intakeQuiet}}, warned, fmt.Sprintf("%s to %s after it was sent", intakeWarnFrom, intakeWarnTo), bad.Failing.At, bad.Failing.At.Add(intakeWarnFrom), bad.Failing.At.Add(intakeWarnTo))
	if !aside.IsZero() {
		var pages []string
		var pageErr error
		for _, name := range []string{"ci", "other", "write", "crash", "warning"} {
			notices, err := alarms.since(alarmQuery{name, bad.Failing.At, []string{intakePage}})
			pageErr = cmp.Or(pageErr, err)
			for _, n := range notices {
				if !n.began.After(aside) {
					pages = append(pages, name+": "+n.String())
				}
			}
		}
		if pageErr != nil {
			v.unknown(quiet, "no page", pageErr.Error())
		} else {
			v.judge(quiet, "no page", fmt.Sprintf("%d pages while it failed", len(pages)), len(pages) == 0, pages...)
		}
	}
	if len(found) == 0 {
		v.unknown(full, "a notice", "no bad event lies in the failed place")
	} else {
		from := first[0].Published
		if from.IsZero() || (!aside.IsZero() && aside.Before(from)) {
			from = aside
		}
		v.opens(alarms, alarmQuery{"failed", from, []string{intakePage, intakeQuiet}}, full, "a notice", from, from, from.Add(time.Hour))
	}
	if resend.at.IsZero() {
		for _, line := range lines[5:] {
			v.unknown(line, "", "no -resent: the instant when the operator's command ran")
		}
		return
	}
	old, oldErr := readIntakeFile[intakeOldRecord](r.dir, "old.json")
	if oldErr == nil && resend.at.Before(old.At) {
		for _, line := range lines[5:] {
			v.unknown(line, "", "-resent is before "+old.At.Format(time.RFC3339)+", when old-events made its copies")
		}
		return
	}
	var back []string
	for _, e := range events {
		if at := r.handled[e.ID]; at.After(resend.at) || len(r.reasons(e.ID, resend.at)) > 0 {
			back = append(back, e.ID)
		}
	}
	v.judge(again, "2 handled or set aside after "+resend.at.Format(time.RFC3339), strconv.Itoa(len(back)), len(back) == 2, back...)
	if resend.output == "" {
		v.unknown(shown, "", "no -resend-output: what the command wrote")
		v.unknown(twice, "", "no -resend-output: what the command wrote")
		return
	}
	text, err := os.ReadFile(resend.output)
	if err != nil {
		v.unknown(shown, "", err.Error())
		v.unknown(twice, "", err.Error())
		return
	}
	named := 0
	for i, e := range events {
		if strings.Contains(string(text), e.ID) && first[i].Failure != "" && strings.Contains(string(text), first[i].Failure) {
			named++
		}
	}
	quotes := bad.Marker == "" || strings.Contains(string(text), bad.Marker)
	v.judge(shown, "2 ids with their reasons, and not the marker of the bodies", fmt.Sprintf("%d, and the marker: %t", named, quotes), named == 2 && !quotes)
	if oldErr != nil {
		v.unknown(twice, "", "old-events made no copies: "+oldErr.Error())
		return
	}
	v.warnings(twice, string(text), old, bad.Failing, resend.at)
}

func (v *intakeVerdict) processEnds(r *intakeRun, alarms intakeAlarms) {
	line, limit := fmt.Sprintf("ending the listener's process %d times within an hour paged", intakeProcessEnds), "a notice"
	var ends []time.Time
	for _, i := range r.instants {
		if i.What == "listener" && i.Event == "ended" {
			ends = append(ends, i.At)
		}
	}
	if err := r.lacks("instants.jsonl"); err != nil || len(ends) < intakeProcessEnds || ends[intakeProcessEnds-1].Sub(ends[0]) > time.Hour {
		v.unknown(line, limit, fmt.Sprintf("the process ended %d times, or over more than an hour: %v", len(ends), err))
		return
	}
	v.opens(alarms, alarmQuery{"crash", ends[0], []string{intakePage}}, line, limit, ends[0], ends[0], ends[len(ends)-1].Add(time.Hour))
}

func judgeDelay(runs []*intakeRun, alarms intakeAlarms, resend intakeResend, want intakeNumbers) *intakeVerdict {
	v := &intakeVerdict{Check: "delay"}
	of := map[string]*intakeRun{}
	for _, r := range runs {
		of[r.name] = r
	}
	for _, lane := range []string{"ci", "other", "write"} {
		r := of["stop "+lane]
		if r == nil {
			v.unknown("stop "+lane, "", "no -dir holds this stop")
			continue
		}
		v.durable(r)
		v.stop(r, alarms, want)
	}
	if r := of["bad-events"]; r == nil {
		v.unknown("bad events", "", "no -dir holds them")
	} else {
		v.durable(r)
		v.badEvents(r, alarms, resend)
	}
	if r := of["end-listener"]; r == nil {
		v.unknown("ending the listener's process", "", "no -dir holds it")
	} else {
		v.processEnds(r, alarms)
	}
	v.conclude()
	return v
}

func (v *intakeVerdict) print(w io.Writer, out string) error {
	var text strings.Builder
	for _, l := range v.Lines {
		fmt.Fprintf(&text, "%-12s %s: %s", l.Result, l.Line, l.Measured)
		if l.Limit != "" {
			fmt.Fprintf(&text, " (limit: %s)", l.Limit)
		}
		text.WriteString("\n")
		for _, name := range l.Names[:min(len(l.Names), intakeNamesPrinted)] {
			text.WriteString("             " + name + "\n")
		}
		if more := len(l.Names) - intakeNamesPrinted; more > 0 {
			fmt.Fprintf(&text, "             and %d more in %s\n", more, out)
		}
	}
	count := func(n *int64) string {
		if n == nil {
			return "no sample"
		}
		return strconv.FormatInt(*n, 10)
	}
	for _, m := range v.Waiting {
		fmt.Fprintf(&text, "waiting      %s CI %s, other %s\n", m.Minute.Format(time.RFC3339), count(m.CI), count(m.Other))
	}
	fmt.Fprintf(&text, "%s: %s\n", v.Check, v.Verdict)
	_, err := io.WriteString(w, text.String())
	return err
}

type intakeDirs []string

func (d *intakeDirs) String() string     { return strings.Join(*d, ", ") }
func (d *intakeDirs) Set(v string) error { *d = append(*d, v); return nil }

type intakeNamed struct {
	names  []string
	values map[string]string
}

func (n intakeNamed) String() string { return strings.Join(sortedKeys(n.values), ", ") }

func (n intakeNamed) Set(v string) error {
	name, value, _ := strings.Cut(v, "=")
	if !slices.Contains(n.names, name) || value == "" {
		return fmt.Errorf("%q is not <%s>=<value>", v, strings.Join(n.names, "|"))
	}
	n.values[name] = value
	return nil
}

func runIntakeJudge(args []string, stdout io.Writer) error {
	fs := newCommandFlagSet("intake-judge", "-check <rounds|delay> -dir <dir> [-dir <dir> ...] -out <file>",
		"Judges a run of cluster/intake.sh by the files that it wrote. It prints one line for each sentence of the check with the\n"+
			"limit, the measured value and pass, fail or \"not measured\", and writes the same as JSON to -out. It ends with an error\n"+
			"unless each line passed: a line that is not measured fails the verdict. A \"reading\" is information and counts for nothing.\n"+
			"An event counts as handled only by its key in "+intakeHandledBucket+". The listener writes none for a commit status of another App than\n"+
			"its own, so a status counts only where the listener's App is "+webhookTargetApp+", the one that the sender names.\n"+
			"rounds takes one -dir. A round at the listener's own address is the control: it ends without an error only where events\n"+
			"failed under the check's load. delay takes a -dir for each stop, for the bad events and for the ended processes.\n"+
			"-notices holds what the alarms sent, one JSON line each, of which it reads incident.policy_name, incident.state,\n"+
			"incident.started_at, published, the time of the notice, and subscription, where it was read. A page counts at the time of its notice, and only where its\n"+
			"incident began after the cause. Without it, or without the -policy of an alarm, the lines about pages are not measured.")
	check := fs.String("check", "", "rounds or delay (required)")
	var dirs intakeDirs
	fs.Var(&dirs, "dir", "a directory that intake.sh wrote (required, repeated for delay)")
	noticesPath := fs.String("notices", "", "with -check delay: the alarms' notices")
	policies := intakeNamed{[]string{"ci", "other", "write", "warning", "failed", "crash"}, map[string]string{}}
	sources := intakeNamed{[]string{intakePage, intakeQuiet}, map[string]string{}}
	fs.Var(sources, "notice-source", "with -notices: the subscription of one source as <name>=<subscription>, repeated: page for the notices that page somebody, quiet for the others")
	fs.Var(policies, "policy", "the policy of one alarm as <name>=<policy name>, repeated: ci, other and write page for a stop, crash for ended processes; warning is for an event that fails for an hour, and failed for the failed place")
	resent := fs.String("resent", "", "with -check delay: the instant, in RFC 3339, when the operator's command sent both bad events again")
	resendOutput := fs.String("resend-output", "", "with -resent: a file with all that the command wrote")
	out := fs.String("out", "", "where the verdict is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *check != "rounds" && *check != "delay":
		return errors.New("-check must be rounds or delay")
	case len(dirs) == 0 || *out == "":
		return errors.New("-dir and -out are required")
	case *check == "rounds" && len(dirs) > 1:
		return errors.New("-check rounds takes one -dir")
	}
	resend := intakeResend{output: *resendOutput}
	if *resent != "" {
		var err error
		if resend.at, err = time.Parse(time.RFC3339, *resent); err != nil {
			return fmt.Errorf("-resent: %w", err)
		}
	}
	runs := make([]*intakeRun, len(dirs))
	seen := map[string]bool{}
	for i, dir := range dirs {
		var err error
		if runs[i], err = readIntakeRun(dir); err != nil {
			return fmt.Errorf("-dir %s: %w", dir, err)
		}
		if name := runs[i].name; (name == "rounds") != (*check == "rounds") || seen[name] {
			return fmt.Errorf("-dir %s holds %q, which -check %s does not take, or not twice", dir, name, *check)
		}
		seen[runs[i].name] = true
	}
	var verdict *intakeVerdict
	if *check == "rounds" {
		verdict = judgeRounds(runs[0], intakeRounds)
	} else {
		alarms := intakeAlarms{policies: policies.values, sources: sources.values, err: errors.New("no -notices")}
		if *noticesPath != "" {
			alarms.notices, alarms.err = readIntakeLines[alarmNotice](*noticesPath)
		}
		verdict = judgeDelay(runs, alarms, resend, intakeStop)
	}
	if err := writeIndentedJSON(*out, verdict); err != nil {
		return err
	}
	if err := verdict.print(stdout, *out); err != nil {
		return err
	}
	if !verdict.Passed {
		return fmt.Errorf("the check %s: %s", *check, verdict.Verdict)
	}
	return nil
}
