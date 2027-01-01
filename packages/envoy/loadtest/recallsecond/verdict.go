package recallsecond

import (
	"math"
	"slices"
)

const (
	pass      = "pass"
	miss      = "miss"
	invalid   = "invalid"
	noProof   = "no_proof"
	posted    = "posted"
	noVerdict = "none"

	picksOfKind = 20
	exactCopies = 10000
)

var precedence = []string{miss, invalid, noProof, pass}

type scored struct {
	query      int
	run        *answer
	expected   int
	referenced bool
	recall     QueryRecall
}

type judgement struct {
	*form
	queries         []scored
	judged, values  int
	mean, lowest    float64
	scoreless       bool
	control         *ControlResult
	beyondControl   bool
	verdict, reason string
}

func (j *judgement) fail(reason string) { j.verdict, j.reason = invalid, reason }

func offPlan(a answer) bool {
	return !a.PlansOK ||
		slices.ContainsFunc(a.Causes, func(cause string) bool { return cause != "filter_budget" }) ||
		slices.ContainsFunc(a.Slices, func(s slice) bool { return s.Path == "read_exactly_missing" || s.Path == "no_graph" })
}

func recallOf(run, exact answer) (QueryRecall, error) {
	rows := make([]ExactRow[rowID], len(exact.Rows))
	for i, row := range exact.Rows {
		rows[i] = ExactRow[rowID]{Row: row.rowID, Distance: row.Distance}
	}
	return RecallOfQuery(rows, run.walk())
}

func (e *evidence) finished(f *form) bool {
	picks := e.kinds[f.kind].picks
	return f.exact != nil && len(f.exact) == len(picks) && len(f.counted) == len(picks)
}

func (e *evidence) judge(f *form, floor Floor, stopped bool) (*judgement, error) {
	j := &judgement{form: f, verdict: pass, scoreless: true}
	kind := e.kinds[f.kind]
	if kind.late > 0 {
		j.fail("late_query_picked")
	}
	if len(kind.picks) != picksOfKind {
		j.fail("query_count")
	}
	for _, name := range filterCases {
		if e.byKey[formKey{f.kind, name, f.form}] == nil {
			j.fail("missing_selective_" + name)
		}
	}
	if f.offPlan {
		j.fail("graph_or_plan")
	}
	sum, cut := 0.0, false
	j.lowest = math.Inf(1)
	for i, pick := range kind.picks {
		q := scored{query: pick}
		if run, read := f.counted[pick]; read {
			q.run = &run
		}
		if i < len(f.exact) {
			q.expected, q.referenced = min(len(f.exact[i].Rows), 100), true
		}
		if q.run != nil && q.referenced {
			var err error
			if q.recall, err = recallOf(*q.run, f.exact[i]); err != nil {
				return j, err
			}
			if offPlan(*q.run) {
				j.fail("graph_or_plan")
			}
			if q.run.Error != "" {
				j.fail("search_failed")
			}
			if !f.exact[i].Found || q.recall.NoScore == "" && len(f.exact[i].Rows) < 100 && q.recall.Unfound > 0 {
				j.fail("run_not_found_again")
			}
			cut = cut || q.recall.NoScore == ReferenceCutShort
			if !q.run.marked() {
				j.judged++
				if q.recall.NoScore == "" {
					j.values++
					sum += q.recall.Recall
					j.lowest = min(j.lowest, q.recall.Recall)
				}
			}
		}
		j.queries = append(j.queries, q)
	}
	if !e.finished(f) {
		j.verdict, j.reason = noVerdict, "not_finished"
		return j, nil
	}
	j.scoreless = cut || j.values == 0
	j.mean = sum / float64(max(j.values, 1))
	switch {
	case j.verdict == invalid:
	case cut:
		j.fail(string(ReferenceCutShort))
	case j.judged == 0:
		j.verdict = posted
	case j.values == 0:
		j.fail("empty_judged_set")
	case !floor.Met(j.mean, j.lowest):
		j.verdict, j.reason = miss, "below_floor"
	}
	if stopped {
		if j.verdict != miss && j.verdict != invalid {
			j.verdict, j.reason = noVerdict, "check_stopped"
		}
		return j, nil
	}
	if reason := e.unproved(f); reason != "" {
		if j.verdict != miss {
			j.verdict = invalid
		}
		j.reason = reason
	}
	if j.verdict == pass {
		if err := j.judgeControl(floor); err != nil {
			return j, err
		}
	}
	j.judgeDiagnosis()
	return j, nil
}

func (e *evidence) unproved(f *form) string {
	if f.filter() == "none" || f.kind != "document_block" && f.kind != "comment_block" {
		return ""
	}
	required := false
	for _, name := range formNames {
		r := e.byKey[formKey{f.kind, f.base() + "_t", name}]
		if r == nil {
			continue
		}
		required = true
		for _, run := range r.counted {
			if readCodes(run) {
				return ""
			}
		}
	}
	if required {
		return "required_exact_not_completed"
	}
	if !e.proven[formKey{kind: f.kind, name: f.base()}] {
		return "no_value_unproved"
	}
	return ""
}

func readCodes(a answer) bool {
	large := 0
	for _, s := range a.Slices {
		if s.Copies <= exactCopies {
			continue
		}
		large++
		if !s.Admitted || s.Pass != "ok" || !s.Ready || s.Count > s.T || s.Path != "read_codes" || !s.Completed ||
			!within(s.PreparationNS, s.PassAllowanceNS) || !within(s.ElapsedNS, s.AllowanceNS) {
			return false
		}
	}
	return large > 0 && a.Error == ""
}

func within(took, allowance int64) bool { return took > 0 && took <= allowance }

func (j *judgement) judgeControl(floor Floor) error {
	var depths []ControlDepth
	for _, step := range j.steps {
		depth := ControlDepth{L: step.l, D: step.d}
		for i, q := range j.queries {
			if q.run.marked() {
				continue
			}
			run, read := step.runs[q.query]
			search := ControlSearch{Failed: !read || run.Error != "", OffPlan: read && offPlan(run)}
			if read {
				var err error
				if search.Recall, err = recallOf(run, j.exact[i]); err != nil {
					return err
				}
			}
			depth.Searches = append(depth.Searches, search)
		}
		depths = append(depths, depth)
	}
	control, err := ControlOfForm(floor, depths)
	if err != nil {
		j.fail(string(ControlIncomplete))
		return nil
	}
	j.control, j.beyondControl = &control, control.End < len(depths)-1
	switch control.Outcome {
	case ControlMissed:
	case ControlNeverMissed:
		j.verdict, j.reason = noProof, string(control.Outcome)
	default:
		j.fail(string(control.Outcome))
	}
	return nil
}

func (j *judgement) judgeDiagnosis() {
	first := slices.IndexFunc(j.queries, func(q scored) bool { return q.run.marked() })
	if first < 0 || j.diagnosis != nil && j.diagnosis.proven && j.diagnosis.query == j.queries[first].query {
		return
	}
	j.reason = "diagnostic_inconclusive"
	if j.verdict == pass || j.verdict == posted {
		j.verdict = noProof
	}
}
