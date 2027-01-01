package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	mixScheduleSchema    = 1
	mixScheduleFilledMax = 60*(100-mixWeekCoveredPercent)/100 + mixWeekHourDownMax
)

type mixScheduleSource struct {
	View      string `json:"view"`
	Filter    string `json:"filter"`
	PagesRead int64  `json:"pages_read"`
	Lines     int64  `json:"lines"`
	Complete  bool   `json:"complete"`
}

type mixScheduleDocument struct {
	Schema         int                 `json:"schema"`
	Hour           time.Time           `json:"hour"`
	Source         mixScheduleSource   `json:"source"`
	MinutesChecked bool                `json:"minutes_checked"`
	Filled         []mixScheduleFilled `json:"filled,omitempty"`
	Counts         []int64             `json:"counts"`
	Total          int64               `json:"total"`
	Mean           float64             `json:"mean"`
	Factors        []float64           `json:"factors"`
	BusiestMinute  int                 `json:"busiest_minute"`
}

type mixScheduleFilled struct {
	Minute int    `json:"minute"`
	Count  int64  `json:"count"`
	Why    string `json:"why"`
}

type mixShortMinutes func(ctx context.Context, from time.Time, lines []int64) ([]mixWeekMinute, error)

type mixScheduleInput struct {
	name, sha256 string
	doc          mixScheduleDocument
}

func (d *mixScheduleDocument) derive() {
	d.Total = 0
	for _, n := range d.Counts {
		d.Total += n
	}
	d.Mean, d.BusiestMinute = d.unfilled()
	d.Factors = make([]float64, len(d.Counts))
	if d.Mean == 0 {
		return
	}
	for i := range d.Counts {
		d.Factors[i] = d.factor(i, d.Mean)
	}
}

func (d *mixScheduleDocument) isFilled(minute int) bool {
	return slices.ContainsFunc(d.Filled, func(f mixScheduleFilled) bool { return f.Minute == minute })
}

func (d *mixScheduleDocument) unfilled() (mean float64, busiest int) {
	var sum int64
	busiest = -1
	for i, n := range d.Counts {
		if d.isFilled(i) {
			continue
		}
		sum += n
		if busiest < 0 || n > d.Counts[busiest] {
			busiest = i
		}
	}
	return float64(sum) / float64(len(d.Counts)-len(d.Filled)), busiest
}

func (d *mixScheduleDocument) factor(minute int, mean float64) float64 {
	if d.isFilled(minute) {
		return 1
	}
	return float64(d.Counts[minute]) / mean
}

func (d *mixScheduleDocument) checkMinutes(ctx context.Context, down []mixWeekMinute, short mixShortMinutes) error {
	lost, err := short(ctx, d.Hour, d.Counts)
	if err != nil {
		return fmt.Errorf("the comparison of its lines with the request counter: %w", err)
	}
	out := slices.Clone(down)
	for _, m := range lost {
		if i := slices.IndexFunc(out, func(o mixWeekMinute) bool { return o.Minute == m.Minute }); i >= 0 {
			out[i].Why += "; " + m.Why
		} else {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b mixWeekMinute) int { return cmp.Compare(a.Minute, b.Minute) })
	if len(out) > mixScheduleFilledMax {
		names := make([]string, len(out))
		for i, m := range out {
			names[i] = fmt.Sprintf("minute %d (%s)", m.Minute, m.Why)
		}
		return fmt.Errorf("%d of its minutes are missing or down, more than %d: %s", len(out), mixScheduleFilledMax, strings.Join(names, ", "))
	}
	d.fill(out)
	return nil
}

func (d *mixScheduleDocument) fill(out []mixWeekMinute) {
	d.MinutesChecked = true
	for _, m := range out {
		d.Filled = append(d.Filled, mixScheduleFilled{Minute: m.Minute, Count: d.Counts[m.Minute], Why: m.Why})
	}
}

func (d *mixScheduleDocument) checkFilled() (field, reason string) {
	switch {
	case len(d.Filled) == 0:
		return "", ""
	case !d.MinutesChecked:
		return "filled", "names a minute, and minutes_checked is false"
	case len(d.Filled) > mixScheduleFilledMax:
		return "filled", fmt.Sprintf("names %d minutes; an hour with more than %d minutes missing or down shapes no run", len(d.Filled), mixScheduleFilledMax)
	}
	last := -1
	for i, f := range d.Filled {
		switch at := fmt.Sprintf("filled[%d]", i); {
		case f.Minute <= last || f.Minute > 59:
			return at, fmt.Sprintf("names minute %d; its minutes are 0 to 59, each once and in order", f.Minute)
		case f.Why == "":
			return at, "gives no reason"
		case f.Count != d.Counts[f.Minute]:
			return at, fmt.Sprintf("gives the count %d, and counts[%d] is %d", f.Count, f.Minute, d.Counts[f.Minute])
		}
		last = f.Minute
	}
	return "", ""
}

func readMixSchedule(path string) (*mixScheduleInput, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-schedule: %w", err)
	}
	var d mixScheduleDocument
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("-schedule %s: %w", path, err)
	}
	refuse := func(field, reason string) (*mixScheduleInput, error) {
		return nil, fmt.Errorf("-schedule %s: %s %s", path, field, reason)
	}
	switch {
	case d.Schema != mixScheduleSchema:
		return refuse("schema", fmt.Sprintf("is %d; this loadgen reads schema %d", d.Schema, mixScheduleSchema))
	case d.Hour.IsZero() || !d.Hour.Equal(d.Hour.Truncate(time.Hour)):
		return refuse("hour", fmt.Sprintf("%s is not a whole UTC hour", d.Hour.Format(time.RFC3339Nano)))
	case len(d.Counts) != 60:
		return refuse("counts", fmt.Sprintf("holds %d minutes, not 60", len(d.Counts)))
	case len(d.Factors) != 60:
		return refuse("factors", fmt.Sprintf("holds %d minutes, not 60", len(d.Factors)))
	case !d.Source.Complete:
		return refuse("source.complete", "is false: a page of the hour was not read")
	}
	var sum int64
	for i, n := range d.Counts {
		if n < 0 {
			return refuse(fmt.Sprintf("counts[%d]", i), fmt.Sprintf("is %d, below 0", n))
		}
		if n > math.MaxInt64-sum {
			return refuse("counts", "sum past the largest integer")
		}
		sum += n
	}
	if d.Total != sum {
		return refuse("total", fmt.Sprintf("is %d, not the counts' sum %d", d.Total, sum))
	}
	if field, reason := d.checkFilled(); field != "" {
		return refuse(field, reason)
	}
	mean, busiest := d.unfilled()
	if mean == 0 {
		return refuse("total", fmt.Sprintf("is %d, with no request in a minute that is not filled: such an hour has no schedule", sum))
	}
	for i, f := range d.Factors {
		want := d.factor(i, mean)
		if !finite(f) || f < 0 || math.Abs(f-want) > 1e-9*want {
			return refuse(fmt.Sprintf("factors[%d]", i), fmt.Sprintf("is %g, not %g: a filled minute has the factor 1, and another its count divided by the mean of the minutes that are not filled", f, want))
		}
	}
	if d.BusiestMinute != busiest {
		return refuse("busiest_minute", fmt.Sprintf("is %d, not %d, the first minute of the largest count among those that are not filled", d.BusiestMinute, busiest))
	}
	d.Hour = d.Hour.UTC()
	return &mixScheduleInput{name: filepath.Base(path), sha256: sha256Hex(b), doc: d}, nil
}

func parseMixScheduleHours(list string, from time.Time) ([]time.Time, error) {
	if list == "" {
		return nil, nil
	}
	var want [24]bool
	if list == "all" {
		for h := range want {
			want[h] = true
		}
	} else {
		for item := range strings.SplitSeq(list, ",") {
			h, err := strconv.Atoi(strings.TrimSpace(item))
			if err != nil || h < 0 || h > 23 {
				return nil, fmt.Errorf("-schedule-hours %q: give comma-separated UTC hours 0 to 23, or all", list)
			}
			want[h] = true
		}
	}
	var hours []time.Time
	for i := range 24 {
		at := from.Add(time.Duration(i) * time.Hour)
		if want[at.Hour()] {
			hours = append(hours, at)
		}
	}
	return hours, nil
}

func captureMixSchedule(ctx context.Context, lr *loggingReader, view string, hour time.Time, week *mixWeek, short mixShortMinutes) (mixScheduleDocument, error) {
	d := mixScheduleDocument{Schema: mixScheduleSchema, Hour: hour, Counts: make([]int64, 60),
		Source: mixScheduleSource{View: view, Filter: requestFilter + " " + timeFilter(hour, hour.Add(time.Hour))}}
	pages, lines := lr.pages, lr.lines
	err := lr.readFields(ctx, d.Source.Filter, loggingTimestampFields, loggingPageSize, func(entries []loggingEntry) bool {
		for _, e := range entries {
			d.Counts[e.Timestamp.UTC().Minute()]++
		}
		return true
	})
	d.Source.PagesRead, d.Source.Lines, d.Source.Complete = lr.pages-pages, lr.lines-lines, err == nil
	if err == nil && week != nil {
		if choice, other := week.choiceOf(hour); other == nil {
			err = d.checkMinutes(ctx, choice.out, short)
		}
	}
	d.derive()
	return d, err
}

func (f *mixFlags) scheduleOptions(o mixReplayOptions, path string, duration time.Duration) (mixReplayOptions, error) {
	given := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	o.scheduleStart = *f.scheduleStart
	if path == "" {
		if given["schedule-start-minute"] {
			return o, errors.New("-schedule-start-minute requires -schedule")
		}
		return o, nil
	}
	if o.meanRate {
		return o, fmt.Errorf("-%s cannot be used with -schedule %s: a step is sent at its hour's mean rate or by the minutes of a schedule", mixMeanRateFlag, path)
	}
	in, hour, err := readMixScheduleWindow(path, o.scheduleStart, duration, o.hour, given["mix-hour"], o.phaseCopies)
	if err != nil {
		return o, err
	}
	o.schedule, o.hour = in, hour
	return o, nil
}

func readMixScheduleWindow(path string, start int, duration time.Duration, hour string, hourGiven bool, phaseCopies int) (*mixScheduleInput, string, error) {
	switch {
	case start < 0 || start > 59:
		return nil, "", fmt.Errorf("-schedule-start-minute must be 0 to 59, not %d", start)
	case phaseCopies > 0:
		return nil, "", errors.New("-schedule cannot be used with -phase-copies: the pre-window phase is not shaped")
	case hourGiven && hour == mixHourDay:
		return nil, "", errors.New("-mix-hour day cannot be used with -schedule: a schedule shapes one hour")
	}
	in, err := readMixSchedule(path)
	if err != nil {
		return nil, "", err
	}
	if time.Duration(start)*time.Minute+duration > time.Hour {
		return nil, "", fmt.Errorf("-schedule-start-minute %d with -duration %s would cross the end of source minute 59, the last of hour %s: the window must end inside the schedule's hour",
			start, duration, in.doc.Hour.Format(time.RFC3339))
	}
	if !hourGiven {
		hour = in.doc.Hour.Format("15")
	}
	return in, hour, nil
}

func (in *mixScheduleInput) checkDay(doc mixDocument) error {
	if in.doc.Hour.Before(doc.Source.From) || !in.doc.Hour.Before(doc.Source.To) {
		return fmt.Errorf("-schedule %s: its hour %s is outside the mix's day, %s to %s", in.name, in.doc.Hour.Format(time.RFC3339), doc.Source.From.Format(time.RFC3339), doc.Source.To.Format(time.RFC3339))
	}
	if doc.Agents == nil {
		return nil
	}
	switch hour := doc.Agents.Hour.UTC(); {
	case !in.doc.Hour.Equal(hour):
		return fmt.Errorf("-schedule %s: its hour is %s, and -mix holds a load by agents of the hour %s", in.name, in.doc.Hour.Format(time.RFC3339), hour.Format(time.RFC3339))
	case doc.Agents.ScheduleSHA256 == "":
		return fmt.Errorf("-schedule %s: -mix holds a load by agents that names no schedule", in.name)
	case in.sha256 != doc.Agents.ScheduleSHA256:
		return fmt.Errorf("-schedule %s has SHA-256 %s, and -mix holds a load by agents that the schedule of SHA-256 %s shapes", in.name, in.sha256, doc.Agents.ScheduleSHA256)
	}
	return nil
}

func (in *mixScheduleInput) checkHour(flag string, hour int) error {
	if hour != in.doc.Hour.Hour() {
		return fmt.Errorf("-mix-hour %s resolves to hour %02d, not the -schedule's hour %s", flag, hour, in.doc.Hour.Format(time.RFC3339))
	}
	return nil
}

func runScheduleCheck(args []string, w io.Writer) error {
	fs := newCommandFlagSet("schedule-check", "-schedule <file> -mix <file> [flags]",
		"Checks a schedule against a saved-mix run's flags as loadgen run and replay-plan -source mix do, with no copy record and no stack:\n"+
			"the file's own fields, the window from -schedule-start-minute inside the schedule's hour, that hour inside the mix's day,\n"+
			"and -mix-hour day or an HH other than that hour. A load by agents takes only the schedule whose SHA-256 it names, of its own hour.\n"+
			"-mix-hour peak is refused for a day's capture: its busiest hour counts only the routes the copy can send, which no check without\n"+
			"the copy's record can tell; replay-plan -source mix with the copy's -copy takes it. A load by agents has one hour, its peak.")
	schedulePath := fs.String("schedule", "", "the schedule, schedule-<day>T<HH>.json of loadgen mix-fetch -schedule-hours or -whole-hour (required)")
	start := fs.Int("schedule-start-minute", 0, "the source minute, 0 to 59, the measured window starts at")
	duration := fs.Duration("duration", 180*time.Second, "the measured window; it must end inside the schedule's hour")
	mixPath := fs.String("mix", "", "the saved mix, mix-<day>.json of loadgen mix-fetch, or the load by agents, mix-agents-<day>T<HH>.json of loadgen mix-agents (required)")
	hour := fs.String("mix-hour", "", "the run's -mix-hour: HH must be the schedule's hour, day is refused, and so is peak with a day's capture (default: the schedule's hour)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	hourGiven := false
	fs.Visit(func(fl *flag.Flag) { hourGiven = hourGiven || fl.Name == "mix-hour" })
	switch {
	case *schedulePath == "":
		return errors.New("-schedule is required")
	case *mixPath == "":
		return errors.New("-mix is required")
	}
	var givenHour int
	if hourGiven {
		var err error
		if givenHour, err = parseMixHour(*hour); err != nil {
			return err
		}
	}
	in, runHour, err := readMixScheduleWindow(*schedulePath, *start, *duration, *hour, hourGiven, 0)
	if err != nil {
		return err
	}
	doc, _, err := readMixFile(*mixPath)
	if err != nil {
		return err
	}
	if err := in.checkDay(doc); err != nil {
		return err
	}
	switch {
	case runHour == mixHourPeak && doc.Agents == nil && false:
		return fmt.Errorf("-mix-hour %s: the busiest hour counts only the routes that the copy can send, and this check has no copy record to hold it to the -schedule's hour %s; give -mix-hour %s",
			runHour, in.doc.Hour.Format(time.RFC3339), in.doc.Hour.Format("15"))
	case hourGiven && givenHour >= 0:
		if err := in.checkHour(runHour, givenHour); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "-schedule %s: hour %s, a window of %s from source minute %d, inside the mix's day; -mix-hour %s\n",
		in.name, in.doc.Hour.Format(time.RFC3339), *duration, *start, runHour)
	return err
}

func (s *mixSetup) mixRatePlan(base float64, start, winStart time.Time) []rateSegment {
	var factors schedule
	if in := s.opt.schedule; in != nil {
		factors = minuteFactorSegments(in.doc.Factors[s.opt.scheduleStart:])
	}
	return ratePlan(base, start, winStart, factors)
}

type mixScheduleMinute struct {
	Minute       int       `json:"minute"`
	At           time.Time `json:"at,omitzero"`
	Factor       float64   `json:"factor"`
	Seconds      float64   `json:"seconds"`
	Offered      int64     `json:"offered"`
	Dropped      int64     `json:"dropped"`
	Sent         int64     `json:"sent"`
	TopUpOffered int64     `json:"top_up_offered,omitempty"`
	TopUpSent    int64     `json:"top_up_sent,omitempty"`
}

type mixScheduleRecord struct {
	// MeanRate is in words what a step without a schedule sent, "" for one that a schedule shaped. Its
	// minutes count from the window's start, each at factor 1.
	MeanRate       string              `json:"mean_rate,omitempty"`
	Name           string              `json:"name"`
	SHA256         string              `json:"sha256"`
	Hour           time.Time           `json:"hour"`
	StartMinute    int                 `json:"start_minute"`
	BusiestMinute  int                 `json:"busiest_minute"`
	BusiestCount   int64               `json:"busiest_count"`
	BusiestFactor  float64             `json:"busiest_factor"`
	MinutesChecked bool                `json:"minutes_checked"`
	Filled         []mixScheduleFilled `json:"filled,omitempty"`
	Minutes        []mixScheduleMinute `json:"minutes"`
}

func (r *mixScheduleRecord) atMeanRate() bool { return r != nil && r.MeanRate != "" }

type mixPlanScheduleMinute struct {
	Minute  int       `json:"minute"`
	At      time.Time `json:"at,omitzero"`
	Factor  float64   `json:"factor"`
	Seconds float64   `json:"seconds"`
	Offered int64     `json:"offered"`
}

type mixPlanSchedule struct {
	MeanRate      string                  `json:"mean_rate,omitempty"`
	Name          string                  `json:"name"`
	SHA256        string                  `json:"sha256"`
	Hour          time.Time               `json:"hour"`
	StartMinute   int                     `json:"start_minute"`
	BusiestMinute int                     `json:"busiest_minute"`
	Minutes       []mixPlanScheduleMinute `json:"minutes"`
}

func (s *mixSetup) scheduleRecord(duration time.Duration) *mixScheduleRecord {
	in := s.opt.schedule
	switch {
	case s.opt.meanRate:
		return s.meanRateRecord(duration)
	case in == nil:
		return nil
	}
	d := &in.doc
	out := &mixScheduleRecord{Name: in.name, SHA256: in.sha256, Hour: d.Hour, StartMinute: s.opt.scheduleStart,
		BusiestMinute: d.BusiestMinute, BusiestCount: d.Counts[d.BusiestMinute], BusiestFactor: d.Factors[d.BusiestMinute],
		MinutesChecked: d.MinutesChecked, Filled: d.Filled}
	for m := s.opt.scheduleStart; duration > 0 && m < len(d.Factors); m++ {
		span := min(duration, time.Minute)
		out.Minutes = append(out.Minutes, mixScheduleMinute{Minute: m, At: d.Hour.Add(time.Duration(m) * time.Minute), Factor: d.Factors[m], Seconds: span.Seconds()})
		duration -= span
	}
	return out
}

func (s *mixSetup) meanRateRecord(duration time.Duration) *mixScheduleRecord {
	hour := s.doc.Source.From.UTC().Truncate(mixDay).Add(time.Duration(s.hour) * time.Hour)
	share := ""
	if n := s.doc.recordedShare(s.opt.share); n != 0 {
		share = fmt.Sprintf(" and a share of %g", n)
	}
	out := &mixScheduleRecord{Hour: hour, MeanRate: fmt.Sprintf("sent at the mean rate of the hour from %s, at a rate multiple of %g%s, and without a schedule", hour.Format(time.RFC3339), s.opt.rate, share)}
	for m := 0; duration > 0; m++ {
		span := min(duration, time.Minute)
		out.Minutes = append(out.Minutes, mixScheduleMinute{Minute: m, Factor: 1, Seconds: span.Seconds()})
		duration -= span
	}
	return out
}

func (s *mixSetup) planSchedule(duration time.Duration) *mixPlanSchedule {
	r := s.scheduleRecord(duration)
	if r == nil {
		return nil
	}
	out := &mixPlanSchedule{MeanRate: r.MeanRate, Name: r.Name, SHA256: r.SHA256, Hour: r.Hour, StartMinute: r.StartMinute, BusiestMinute: r.BusiestMinute,
		Minutes: make([]mixPlanScheduleMinute, len(r.Minutes))}
	for i, m := range r.Minutes {
		out.Minutes[i] = mixPlanScheduleMinute{Minute: m.Minute, At: m.At, Factor: m.Factor, Seconds: m.Seconds}
	}
	return out
}

type mixMinuteCounts struct {
	offered, dropped, sent  atomic.Int64
	topUpOffered, topUpSent atomic.Int64
}

type mixScheduleLedger struct {
	start, end time.Time
	rows       []mixMinuteCounts
}

func (mr *mixRun) scheduleWindow(start, end time.Time) {
	mr.scheduleOnce.Do(func() {
		if mr.setup.opt.schedule != nil || mr.setup.opt.meanRate {
			mr.scheduleLedger = &mixScheduleLedger{start: start, end: end, rows: make([]mixMinuteCounts, (end.Sub(start)+time.Minute-1)/time.Minute)}
		}
	})
}

func (l *mixScheduleLedger) minute(at time.Time) *mixMinuteCounts {
	if l == nil || at.Before(l.start) || !at.Before(l.end) {
		return nil
	}
	return &l.rows[at.Sub(l.start)/time.Minute]
}

func (mr *mixRun) recordedSchedule() *mixScheduleRecord {
	l := mr.scheduleLedger
	if l == nil {
		return nil
	}
	out := mr.setup.scheduleRecord(l.end.Sub(l.start))
	for i := range out.Minutes {
		if out.MeanRate != "" {
			out.Minutes[i].At = l.start.Add(time.Duration(i) * time.Minute)
		}
		out.Minutes[i].Offered = l.rows[i].offered.Load()
		out.Minutes[i].Dropped = l.rows[i].dropped.Load()
		out.Minutes[i].Sent = l.rows[i].sent.Load()
		out.Minutes[i].TopUpOffered = l.rows[i].topUpOffered.Load()
		out.Minutes[i].TopUpSent = l.rows[i].topUpSent.Load()
	}
	return out
}
