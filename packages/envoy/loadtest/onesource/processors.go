package onesource

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"time"
)

const (
	hourCounts         Word = "an hour counts for the database's processors"
	processorsLater    Word = "what the reading of the database's processors needs"
	theProcessors           = "the database's processors"
	processorsP95           = "p95 of the minutes of " + theProcessors
	processorsP95Limit      = 0.65
	processorsMaxLimit      = 0.85
	sameShare               = 0.005
	processorsMax           = "the highest minute of " + theProcessors

	firstHalf  Word = "first"
	secondHalf Word = "second"
)

// Minute is the share of its processors that a database used in the minute up to At.
type Minute struct {
	At          time.Time `json:"at"`
	Utilization *float64  `json:"utilization"`
}

// Minutes are those of one clone.
type Minutes struct {
	Clone string
	All   []Minute
}

// ReadMinutes reads the file that holds the processors of one clone for its whole life.
func ReadMinutes(raw []byte) (Minutes, error) {
	var file struct {
		Instance string   `json:"instance"`
		Points   []Minute `json:"points"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return Minutes{}, Fail("the file with the minutes of a clone", err)
	}
	for _, one := range file.Points {
		if one.At.IsZero() || one.Utilization == nil || *one.Utilization < 0 {
			return Minutes{}, Refuse("a minute of a clone has no time or no share of the processors")
		}
	}
	if len(file.Points) == 0 {
		return Minutes{}, Refuse("the file with the minutes of a clone holds none")
	}
	if file.Instance == "" {
		return Minutes{}, Refuse("the file with the minutes of a clone does not name the clone")
	}
	return Minutes{Clone: file.Instance}.and(Minutes{file.Instance, file.Points})
}

// Gap is a time in an hour for which no minute of the processors is known.
type Gap struct {
	After  time.Time `json:"after"`
	Before time.Time `json:"before"`
}

func (h *Hour) use(minutes []Minute) []Gap {
	var within []float64
	var gaps []Gap
	last := h.From
	h.Numbers, h.holes = nil, true
	for _, one := range minutes {
		if one.At.Add(-time.Minute).Before(h.From) || one.At.After(h.To) || !one.At.After(last) {
			continue
		}
		if one.At.Sub(last) >= 2*time.Minute {
			gaps = append(gaps, Gap{last, one.At})
		}
		last = one.At
		within = append(within, *one.Utilization)
	}
	if h.To.Sub(last) >= time.Minute {
		gaps = append(gaps, Gap{last, h.To})
	}
	if len(gaps) > 0 || len(within) == 0 {
		return gaps
	}
	h.holes = false
	slices.Sort(within)
	h.Numbers = []Number{
		{Name: processorsP95, Subject: theProcessors, Limit: processorsP95Limit, Value: share(within, 0.95), Requests: int64(len(within))},
		{Name: processorsMax, Subject: theProcessors, Limit: processorsMaxLimit, Value: share(within, 1), Requests: int64(len(within))},
	}
	return nil
}

var cloneName = regexp.MustCompile(`\A[a-z][a-z0-9-]{0,97}\z`)

func nameOf(clone string) Word {
	if !cloneName.MatchString(clone) {
		return heldBack
	}
	return Word(clone)
}

func (l *Log) gaps(half, build Word, place int, gaps []Gap) {
	for _, gap := range gaps {
		l.Say("minutes of the database's processors are missing", Name("half", half), Name("build", build), Count("place", place), At("after", gap.After), At("before", gap.Before))
	}
}

func (l *Log) counted(half Word, clone string, hours []Hour) {
	for i, hour := range hours {
		l.Say(hourCounts, Name("half", half), Name("clone", nameOf(clone)), Name("build", Word(hour.Build)), Count("place", i+1), At("from", hour.From), At("to", hour.To), Yes("whole", hour.Broken == ""), Yes("old_work", len(hour.old) > 0))
	}
}

func (l *Log) verdicts(all []Verdict) {
	for _, v := range all {
		l.Say("part 2", Name("number", Word(v.Number)), Yes("judged", !v.Beside), Yes("pass", v.Pass), Name("by", v.By), Count("limit", v.Limit), Count("head", v.Head), Count("original", v.Original), Count("requests_original", v.SentOriginal), Count("requests_head", v.SentHead), Count("incomplete_hours", v.IncompleteHours))
		if v.Why != "" {
			l.Say("no run is held to the limit of this number", Name("number", Word(v.Number)), Name("why", v.Why), Yes("a_person_has_confirmed_it", v.Confirmed != ""))
		}
		for _, side := range []struct {
			name Word
			many map[string]int64
		}{{"original", v.Before}, {"head", v.Failures}} {
			for _, kind := range slices.Sorted(maps.Keys(side.many)) {
				l.Say("a kind of errors in the three hours", Name("number", Word(v.Number)), Name("build", side.name), Name("kind", Word(kind)), Count("many", side.many[kind]))
			}
		}
		for _, r := range v.Requests {
			l.Say("what one request takes", Name("number", Word(v.Number)), Name("of", r.Of), Yes("pass", r.Pass), Count("pages_original", r.PagesOriginal), Count("pages_head", r.PagesHead),
				Count("work_original_ms", r.WorkOriginalMs), Count("work_head_ms", r.WorkHeadMs),
				Count("request_original_ms", r.RequestOriginalMs), Count("request_head_ms", r.RequestHeadMs), Count("share", r.Share), Count("statements_that_differ", len(r.Differ)))
			for _, pair := range r.Differ {
				l.pair("a statement that the builds do not send or run alike", r.Of, pair)
			}
			for _, pair := range r.Aside {
				l.pair("a statement that the sums leave out, since the answer does not wait for it", r.Of, pair)
			}
			for _, route := range r.LeftOut {
				l.Say("the program cannot send a route of this family alone", Name("of", r.Of), Name("route", Word(route)))
			}
			for _, route := range r.Confirmed {
				l.Say("the program cannot send a route of this family alone, and a person has confirmed it", Name("of", r.Of), Name("route", Word(route)))
			}
		}
	}
}

func (l *Log) pair(what, of Word, pair Pair) {
	fields := []Field{Name("of", of), ID("statement", pair.ID), Name("why", pair.Why)}
	for _, side := range []struct {
		calls, pages, work, hours Word
		sends                     *Sends
	}{{"calls_original", "pages_original", "work_original_ms", "hours_original", pair.Original}, {"calls_head", "pages_head", "work_head_ms", "hours_head", pair.Head}} {
		if side.sends != nil {
			fields = append(fields, Count(side.calls, side.sends.Calls), Count(side.pages, side.sends.Pages), Count(side.work, side.sends.WorkMs), Count(side.hours, side.sends.Hours))
		}
	}
	if pair.AtStart != "" {
		fields = append(fields, Name("at_the_start", pair.AtStart))
	}
	l.Say(what, fields...)
}

type hourLine struct {
	What         Word      `json:"what"`
	Half         Word      `json:"half"`
	Clone        string    `json:"clone"`
	Build        Build     `json:"build"`
	Place        int       `json:"place"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
	Whole        bool      `json:"whole"`
	Old          bool      `json:"old_work"`
	Head         Build     `json:"head"`
	OriginalHalf Word      `json:"original_half"`
	Part         Word      `json:"part"`
	AnotherSpeed bool      `json:"another_speed"`

	enough map[string]bool
}

func eachLine(logs [][]byte, do func(hourLine)) error {
	for _, raw := range logs {
		lines := bufio.NewScanner(bytes.NewReader(raw))
		lines.Buffer(nil, 1<<24)
		for lines.Scan() {
			var line hourLine
			if json.Unmarshal(lines.Bytes(), &line) == nil {
				do(line)
			}
		}
		if err := lines.Err(); err != nil {
			return Fail("a log of a half", err)
		}
	}
	return nil
}

func hoursOf(logs [][]byte) (map[string]Hour, *hourLine, error) {
	hours, enough, slower := map[string]Hour{}, map[string]bool{}, false
	var needs *hourLine
	err := eachLine(logs, func(line hourLine) {
		switch line.What {
		case hourCounts:
			hour := Hour{Build: string(line.Build), From: line.From, To: line.To, clone: line.Clone, Broken: brokenIn(line)}
			if line.Old {
				hour.old = []string{"named in the log"}
			}
			hours[placeOf(line.Half, line.Build, line.Place)] = hour
		case oneHourIsEnough:
			enough[placeOf(line.Half, line.Build, 0)] = true
		case speedsOfBoth:
			if line.Part == partTwoIs {
				slower = line.AnotherSpeed
			}
		case processorsLater:
			needs = &line
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if needs == nil || needs.Head == "" || needs.Head == Original || needs.OriginalHalf == "" {
		return nil, nil, Refuse("no log says what the reading of the processors needs, so part 2 has not come to its end")
	}
	needs.enough, needs.AnotherSpeed = enough, slower
	return hours, needs, nil
}

func (m Minutes) and(more Minutes) (Minutes, error) {
	if m.Clone != "" && m.Clone != more.Clone {
		return Minutes{}, Refuse("two files with the minutes of one half name another clone")
	}
	all := slices.Concat(m.All, more.All)
	slices.SortStableFunc(all, func(a, b Minute) int { return a.At.Compare(b.At) })
	for i := 1; i < len(all); i++ {
		if all[i].At.Equal(all[i-1].At) && math.Abs(*all[i].Utilization-*all[i-1].Utilization) > sameShare {
			return Minutes{}, Refuse("one minute of a clone has two shares of the processors")
		}
	}
	return Minutes{more.Clone, slices.CompactFunc(all, func(a, b Minute) bool { return a.At.Equal(b.At) })}, nil
}

func placeOf(half Word, build Build, place int) string {
	return fmt.Sprint(half, "/", build, "/", place)
}

func brokenIn(line hourLine) string {
	if line.Whole {
		return ""
	}
	return "the hour broke off"
}

// NoProcessors says that too few hours have each minute of the processors, which is neither a pass nor a miss.
const NoProcessors Word = "under two of the three hours have each minute of the processors"

// OtherMachines says that the two clones ran on machines of another speed, whose shares do not compare.
const OtherMachines Word = "the two builds ran on machines of another speed"

const speedsOfBoth Word = "the fixed calculation at its fastest with each build"

const oneHourIsEnough Word = "the first hour of this build that counts is enough, so the other two did not run"

// JudgeProcessors judges the database's processors in the runs of part 2. logs are the logs of the
// halves, and first and second the minutes of the two clones. An hour with a missing minute gives no
// value, and clones on machines of another speed give no result. Of two hours the one counts that is worse for the head, and one alone gives no result, unless the
// log says that the first hour of the head is enough: then it has to keep both limits, and where it misses one
// there is no result, since the other two hours have to run. With
// under two hours of the original build, the head passes where it keeps the limit in three whole hours.
// An hour of the original build in which old work of the servers ran gives no value, and one of the head
// counts as it is.
func JudgeProcessors(log *Log, logs [][]byte, first, second Minutes) ([]Verdict, error) {
	hours, needs, err := hoursOf(logs)
	if err != nil {
		return nil, err
	}
	incomplete := 0
	of := func(half Word, build Build) (out []Hour, err error) {
		minutes := second
		if half == firstHalf {
			minutes = first
		}
		for place := 1; place <= countedRuns; place++ {
			hour, known := hours[placeOf(half, build, place)]
			if needs.enough[placeOf(half, build, 0)] && place > 1 {
				break
			}
			if !known || hour.Broken != "" {
				return nil, Refuse("the logs lack an hour that counts")
			}
			if len(minutes.All) > 0 && (minutes.Clone == "" || minutes.Clone != hour.clone) {
				return nil, Refuse("the minutes are those of another clone than the hours of the log")
			}
			log.gaps(half, Word(build), place, hour.use(minutes.All))
			if hour.holes {
				incomplete++
			}
			if build == Original && len(hour.old) > 0 {
				hour.Numbers = nil
			}
			out = append(out, hour)
		}
		return out, nil
	}
	original, err := of(needs.OriginalHalf, Original)
	if err != nil {
		return nil, err
	}
	head, err := of(secondHalf, needs.Head)
	if err != nil {
		return nil, err
	}
	var verdicts []Verdict
	for _, n := range []Number{{Name: processorsP95, Limit: processorsP95Limit}, {Name: processorsMax, Limit: processorsMaxLimit}} {
		before, known := ofTwoOrThree(original, n.Name, slices.Min)
		after, measured := ofTwoOrThree(head, n.Name, slices.Max)
		v := Verdict{Number: n.Name, Limit: n.Limit, Original: before, Head: after, By: NoProcessors, IncompleteHours: incomplete}
		switch {
		case len(head) == 1:
			value, whole := head[0].value(n.Name)
			if v.Head = value; whole && value <= n.Limit {
				v.By, v.Pass = byLimit, true
			}
		case measured && known && (after <= n.Limit || before <= n.Limit), eachKeeps(head, n):
			v.By, v.Pass = byLimit, after <= n.Limit
		case measured && known:
			v.By, v.Pass = byProcessors, after <= (1+tenth)*before
		}
		if needs.AnotherSpeed && v.By != NoProcessors {
			v.By, v.Pass, v.Open = OtherMachines, false, true
		}
		verdicts = append(verdicts, v)
	}
	return verdicts, nil
}

func eachKeeps(hours []Hour, n Number) bool {
	kept := 0
	for _, hour := range hours {
		if value, whole := hour.value(n.Name); whole && value <= n.Limit {
			kept++
		}
	}
	return kept == countedRuns
}

func ofTwoOrThree(hours []Hour, name string, worse func([]float64) float64) (value float64, known bool) {
	var values []float64
	for _, hour := range hours {
		if value, whole := hour.value(name); whole {
			values = append(values, value)
		}
	}
	switch len(values) {
	case countedRuns:
		return Median(values), true
	case countedRuns - 1:
		return worse(values), true
	}
	return 0, false
}
