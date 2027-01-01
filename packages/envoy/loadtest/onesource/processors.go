package onesource

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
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
	byRepeats          Word = "the original build misses this limit too, and only the longer course repeats its hours"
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
	missing, last := 0, h.From
	h.Numbers, h.Fives, h.near = nil, map[string][]float64{}, map[string]float64{}
	for _, one := range minutes {
		if one.At.Add(-time.Minute).Before(h.From) || one.At.After(h.To) || !one.At.After(last) {
			continue
		}
		if lost := int(one.At.Sub(last)/time.Minute) - 1; lost > 0 {
			gaps, missing = append(gaps, Gap{last, one.At}), missing+lost
		}
		last = one.At
		within = append(within, *one.Utilization)
	}
	if lost := int(h.To.Sub(last) / time.Minute); lost > 0 {
		gaps, missing = append(gaps, Gap{last, h.To}), missing+lost
	}
	if len(within) == 0 {
		h.holes = true
		return gaps
	}
	for five := range slices.Chunk(within, fiveMinutes) {
		h.Fives[processorsMax] = append(h.Fives[processorsMax], slices.Max(five))
	}
	h.Fives[processorsP95] = h.Fives[processorsMax]
	slices.Sort(within)
	atLeast := append(make([]float64, missing), within...)
	for _, n := range []Number{
		{Name: processorsP95, Limit: processorsP95Limit, Value: share(within, 0.95)},
		{Name: processorsMax, Limit: processorsMaxLimit, Value: share(within, 1)},
	} {
		n.Subject, n.Requests = theProcessors, int64(len(within))
		h.near[n.Name] = n.Value
		least := share(atLeast, 1)
		if n.Name == processorsP95 {
			least = share(atLeast, 0.95)
		}
		if missing == 0 || least > n.Limit {
			h.Numbers = append(h.Numbers, n)
		}
	}
	h.holes = missing > 0
	return gaps
}

func (l *Log) gaps(half, build Word, place int, gaps []Gap) {
	for _, gap := range gaps {
		l.Say("minutes of the database's processors are missing", Name("half", half), Name("build", build), Count("place", place), At("after", gap.After), At("before", gap.Before))
	}
}

func (l *Log) counted(half Word, clone string, hours []Hour) {
	for i, hour := range hours {
		l.Say(hourCounts, Name("half", half), Name("clone", nameOf(clone)), Name("build", Word(hour.Build)), Count("place", i+1), At("from", hour.From), At("to", hour.To), Yes("whole", hour.Broken == ""))
	}
}

func (l *Log) verdicts(all []Verdict) {
	for _, v := range all {
		l.Say("part 2", Name("number", Word(v.Number)), Yes("pass", v.Pass), Name("by", v.By), Count("limit", v.Limit), Count("head", v.Head), Count("original", v.Original),
			Count("spread", v.Spread), Name("first_hour", v.First), Count("original_first_minutes", v.OriginalFirstMinutes),
			Count("incomplete_hours", v.IncompleteHours), Yes("first_hour_incomplete", v.FirstIncomplete))
	}
}

func everyStatement(hours []Hour) []Hour {
	out := slices.Clone(hours)
	for i, hour := range out {
		all := map[string]Statement{}
		for _, of := range hour.Statements {
			for id, one := range of {
				all[id] = one
			}
		}
		out[i].Statements = map[string]map[string]Statement{theProcessors: all}
	}
	return out
}

func (r *run) sayForTheProcessors(course string, head Build, originalFirst Hour, original, hours []Hour) {
	var before []Hour
	if !originalFirst.From.IsZero() {
		before = append(before, originalFirst)
	}
	before = append(before, original...)
	r.log.counted("second", r.rig.Name(), before)
	r.log.counted("second", r.rig.Name(), hours)
	all := everyStatement(hours)
	r.log.Say(processorsLater, Name("course", Word(course)), Name("head", Word(head)), Count("original_hours", len(before)), Count("head_hours", len(hours)),
		Name("first_hour", firstHour(all[0], all[1:], theProcessors)), Yes("plan_changed", planChanged(all[1:], theProcessors)))
}

type hourLine struct {
	What          Word      `json:"what"`
	Half          Word      `json:"half"`
	Clone         string    `json:"clone"`
	Build         Build     `json:"build"`
	Place         int       `json:"place"`
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	Course        string    `json:"course"`
	Head          Build     `json:"head"`
	OriginalHours int       `json:"original_hours"`
	HeadHours     int       `json:"head_hours"`
	FirstHour     Word      `json:"first_hour"`
	Whole         bool      `json:"whole"`
	PlanChanged   bool      `json:"plan_changed"`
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
	hours := map[string]Hour{}
	var needs *hourLine
	err := eachLine(logs, func(line hourLine) {
		switch line.What {
		case hourCounts:
			hours[placeOf(line.Half, line.Build, line.Place)] = Hour{Build: string(line.Build), From: line.From, To: line.To, clone: line.Clone, holes: !line.Whole}
		case processorsLater:
			needs = &line
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if needs == nil || needs.Head == Original || needs.HeadHours < 1 {
		return nil, nil, Refuse("no log says what the reading of the processors needs, so part 2 has not come to its end")
	}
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

// NoProcessors says that too few hours have each minute of the processors, which is neither a pass nor a miss.
const NoProcessors = byNothing

// JudgeProcessors judges the database's processors in the hours of part 2 by the rules for each
// other number. logs are the logs of the halves, and first and second the minutes of the two clones.
func JudgeProcessors(log *Log, logs [][]byte, first, second Minutes) ([]Verdict, error) {
	hours, needs, err := hoursOf(logs)
	if err != nil {
		return nil, err
	}
	of := func(half Word, build Build, many int, minutes Minutes) (out []Hour, err error) {
		for place := 1; place <= many; place++ {
			hour, known := hours[placeOf(half, build, place)]
			if !known {
				return nil, Refuse("the logs lack an hour that counts")
			}
			if len(minutes.All) > 0 && (minutes.Clone == "" || minutes.Clone != hour.clone) {
				return nil, Refuse("the minutes are those of another clone than the hours of the log")
			}
			if !hour.holes {
				log.gaps(half, Word(build), place, hour.use(minutes.All))
			}
			out = append(out, hour)
		}
		return out, nil
	}
	original, err := of("second", Original, needs.OriginalHours, second)
	if err != nil {
		return nil, err
	}
	head, err := of("second", needs.Head, needs.HeadHours, second)
	if err != nil {
		return nil, err
	}
	head[0].judged = needs.FirstHour
	if len(head) > 1 {
		head[1].changed = needs.PlanChanged
	}
	limits := []Number{{Name: processorsP95, Subject: theProcessors, Limit: processorsP95Limit}, {Name: processorsMax, Subject: theProcessors, Limit: processorsMaxLimit}}
	if needs.Course == courseLonger {
		if len(original) < 2 || len(head) < 2 {
			return nil, Refuse("the longer course has too few hours")
		}
		original[0].Numbers = append(original[0].Numbers, limits...)
		return incomplete(JudgeLonger(original[0], original[1:], head), original, head), nil
	}
	if len(original) == 0 {
		if original, err = of("first", Original, 1, first); err != nil {
			return nil, err
		}
	}
	verdicts := JudgeShort(Hour{Numbers: limits}, head)
	for i := range verdicts {
		v := &verdicts[i]
		var known bool
		v.Original, known = original[0].value(v.Number)
		switch {
		case v.Pass && (!known || original[0].holes):
			v.Pass, v.By = false, byNothing
		case !v.Pass && v.By != byNothing && v.Original > v.Limit:
			v.By = byRepeats
		}
	}
	return incomplete(verdicts, original, head), nil
}

func incomplete(verdicts []Verdict, original, head []Hour) []Verdict {
	hours := 0
	for _, hour := range slices.Concat(original, head) {
		if hour.holes {
			hours++
		}
	}
	for i := range verdicts {
		verdicts[i].IncompleteHours, verdicts[i].FirstIncomplete = hours, head[0].holes
	}
	return verdicts
}
