package recallsecond

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

// Schema names the form of a Report.
const Schema = "recall-second-v1"

// Limits are the floor of the check, and the number of expected results under which a group is small.
type Limits struct {
	Mean   float64 `json:"mean"`
	Lowest float64 `json:"lowest"`
	Small  int     `json:"small"`
}

// Group is the line of one kind, case and form. Differs names each result in which the check's own record of the form
// says something else. A difference of "verdict" or "control_end" alone makes the two verdicts different.
type Group struct {
	Kind          string   `json:"kind"`
	Filter        string   `json:"filter"`
	Case          string   `json:"case"`
	Form          string   `json:"form"`
	Planned       int      `json:"planned"`
	Read          int      `json:"read"`
	Judged        int      `json:"judged"`
	Scored        int      `json:"scored"`
	Mean          *float64 `json:"mean"`
	Lowest        *float64 `json:"lowest"`
	L             *int     `json:"l"`
	D             *int     `json:"d"`
	ControlL      *int     `json:"control_l"`
	ControlD      *int     `json:"control_d"`
	ControlMean   *float64 `json:"control_mean"`
	ControlLowest *float64 `json:"control_lowest"`
	Verdict       string   `json:"verdict"`
	Reason        string   `json:"reason"`
	Differs       []string `json:"differs,omitempty"`
}

// Query is the row of one query, with no more of it than its running number. Expected, Found and Recall are empty where
// the evidence does not hold what they need.
type Query struct {
	Kind         string   `json:"kind"`
	Filter       string   `json:"filter"`
	Case         string   `json:"case"`
	Form         string   `json:"form"`
	Query        int      `json:"query"`
	Expected     *int     `json:"expected"`
	Found        *int     `json:"found"`
	Recall       *float64 `json:"recall"`
	FilterBudget bool     `json:"filter_budget"`
	Completed    bool     `json:"completed"`
	Seconds      float64  `json:"seconds"`
}

// Joined is the one row for the queries of a small group, whose single numbers could tell who wrote the rows.
type Joined struct {
	Kind         string   `json:"kind"`
	Filter       string   `json:"filter"`
	Case         string   `json:"case"`
	Form         string   `json:"form"`
	Queries      int      `json:"queries"`
	Expected     int      `json:"expected"`
	Found        int      `json:"found"`
	Lowest       *float64 `json:"lowest"`
	FilterBudget int      `json:"filter_budget"`
	Completed    int      `json:"completed"`
	BelowLowest  int      `json:"below_lowest"`
	Seconds      float64  `json:"seconds"`
}

// Report is the second verdict beside the first. It holds no id, project, value or text of the evidence.
type Report struct {
	Schema  string   `json:"schema"`
	Version string   `json:"version"`
	Verdict string   `json:"verdict"`
	Reason  string   `json:"reason"`
	Line    int      `json:"line,omitempty"`
	First   string   `json:"first"`
	Exit    int      `json:"exit"`
	Same    bool     `json:"same"`
	Limits  Limits   `json:"limits"`
	Groups  []Group  `json:"groups"`
	Queries []Query  `json:"queries"`
	Joined  []Joined `json:"joined"`
}

// Judge gives the second verdict on the evidence at path and compares it with the first. Evidence with a line that
// cannot be used, or without a row that a finished check writes, gives the verdict none and an Unusable error beside
// the report. Any other error comes without a report.
func Judge(path string, first First, exit int, limits Limits) (*Report, error) {
	r := &Report{Schema: Schema, Verdict: noVerdict, First: first.Verdict, Exit: exit, Limits: limits, Groups: []Group{}, Queries: []Query{}, Joined: []Joined{}}
	e, err := readEvidence(path)
	var unusable *Unusable
	if err != nil && !errors.As(err, &unusable) {
		return nil, err
	}
	stopped := exit != 0
	if unusable == nil && !stopped {
		unusable = e.complete()
	}
	for _, kind := range kindNames {
		if e.kinds[kind] == nil {
			e.kinds[kind] = &kindQueries{}
		}
	}
	slices.SortStableFunc(e.forms, func(a, b *form) int {
		return cmp.Or(
			cmp.Compare(slices.Index(kindNames, a.kind), slices.Index(kindNames, b.kind)),
			cmp.Compare(slices.Index(caseNames, a.name), slices.Index(caseNames, b.name)),
			cmp.Compare(slices.Index(formNames, a.form), slices.Index(formNames, b.form)))
	})
	r.Version = e.version
	r.Same = true
	var judged []*judgement
	for _, f := range e.forms {
		j, err := e.judge(f, Floor{limits.Mean, limits.Lowest}, stopped || unusable != nil)
		if err != nil {
			unusable = cmp.Or(unusable, &Unusable{Reason: "row_unusable"})
			j.verdict, j.reason = noVerdict, "row_unusable"
		}
		judged = append(judged, j)
		g := j.group(first.depths)
		r.Same = r.Same && !slices.Contains(g.Differs, "verdict") && !slices.Contains(g.Differs, "control_end")
		r.Groups = append(r.Groups, g)
		r.addQueries(j)
	}
	if unusable != nil {
		r.Reason, r.Line, r.Same = unusable.Reason, unusable.Line, false
		return r, unusable
	}
	r.Verdict, r.Reason = overall(judged, stopped)
	r.Same = r.Same && r.Verdict == r.First
	return r, nil
}

func (e *evidence) complete() *Unusable {
	missing := &Unusable{Reason: "row_missing"}
	for _, kind := range kindNames {
		if e.kinds[kind] == nil {
			return missing
		}
		for _, name := range caseNames {
			for _, form := range formNames {
				f := e.byKey[formKey{kind, name, form}]
				if f == nil && name != "none" && e.byKey[formKey{kind, name, "every"}] == nil && e.byKey[formKey{kind, name, "one"}] == nil {
					continue
				}
				if f == nil || !e.finished(f) || f.check == nil {
					return missing
				}
			}
		}
	}
	return nil
}

func overall(judged []*judgement, stopped bool) (string, string) {
	for _, verdict := range precedence {
		for _, j := range judged {
			if j.verdict == verdict && (!stopped || verdict == miss) {
				return verdict, j.reason
			}
		}
	}
	if stopped {
		return noVerdict, "check_stopped"
	}
	return noProof, "nothing_judged"
}

func (j *judgement) group(depths map[formKey][2]int) Group {
	g := Group{
		Kind: j.kind, Filter: j.filter(), Case: j.name, Form: j.form.form, Planned: max(len(j.queries), j.planned), Read: len(j.counted),
		Judged: j.judged, Scored: j.values, Verdict: j.verdict, Reason: j.reason,
	}
	if depth, known := depths[j.formKey]; known {
		g.L, g.D = &depth[0], &depth[1]
	}
	if !j.scoreless {
		g.Mean, g.Lowest = &j.mean, &j.lowest
	}
	if c := j.control; c != nil {
		step := j.steps[c.End]
		g.ControlL, g.ControlD = &step.l, &step.d
		if c.Scored > 0 {
			g.ControlMean, g.ControlLowest = &c.Mean, &c.Lowest
		}
	}
	if j.verdict != noVerdict && j.check != nil {
		g.Differs = j.differs(g)
	}
	return g
}

func (j *judgement) differs(g Group) []string {
	var names []string
	note := func(name string, different bool) {
		if different {
			names = append(names, name)
		}
	}
	far := func(own *float64, check float64) bool { return own != nil && math.Abs(*own-check) > 1e-9 }
	note("verdict", j.verdict != j.check.Verdict)
	note("reason", j.verdict != miss && j.reason != j.check.Reason)
	note("judged", j.judged != j.check.Judged)
	note("mean", far(g.Mean, j.check.Mean))
	note("lowest", far(g.Lowest, j.check.Low))
	note("control_end", j.beyondControl)
	if j.control != nil && j.control.Outcome != ControlIncomplete {
		note("control_depth", *g.ControlL != j.check.ControlL || *g.ControlD != j.check.ControlD)
		note("control_mean", far(g.ControlMean, j.check.ControlMean))
		note("control_lowest", far(g.ControlLowest, j.check.ControlLow))
	}
	return names
}

func (r *Report) addQueries(j *judgement) {
	small := slices.ContainsFunc(j.queries, func(q scored) bool { return !q.referenced || q.expected < r.Limits.Small })
	joined := Joined{Kind: j.kind, Filter: j.filter(), Case: j.name, Form: j.form.form}
	for _, q := range j.queries {
		row := Query{Kind: j.kind, Filter: j.filter(), Case: j.name, Form: j.form.form, Query: q.query}
		if q.run != nil {
			row.FilterBudget, row.Completed, row.Seconds = q.run.marked(), q.run.Error == "", q.run.Seconds
		}
		if q.referenced {
			row.Expected = &q.expected
		}
		if q.run != nil && q.referenced {
			row.Found = &q.recall.Hits
			if q.recall.NoScore == "" {
				row.Recall = &q.recall.Recall
			}
		}
		if !small {
			r.Queries = append(r.Queries, row)
			continue
		}
		joined.add(row, r.Limits)
	}
	if joined.Queries > 0 {
		r.Joined = append(r.Joined, joined)
	}
}

func (j *Joined) add(row Query, limits Limits) {
	j.Queries++
	j.Seconds += row.Seconds
	if row.FilterBudget {
		j.FilterBudget++
	}
	if row.Completed {
		j.Completed++
	}
	if row.Expected != nil {
		j.Expected += *row.Expected
	}
	if row.Found != nil {
		j.Found += *row.Found
	}
	if row.Recall == nil || row.FilterBudget {
		return
	}
	if !(Floor{limits.Mean, limits.Lowest}).Met(limits.Mean, *row.Recall) {
		j.BelowLowest++
	}
	if j.Lowest == nil || *row.Recall < *j.Lowest {
		j.Lowest = row.Recall
	}
}
