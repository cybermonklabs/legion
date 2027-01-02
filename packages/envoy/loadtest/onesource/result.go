package onesource

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
)

// Result is what the second half found.
type Result struct {
	PartTwo       []Verdict        `json:"part_two"`
	PartTwoPassed bool             `json:"part_two_passed"`
	Warm          map[Build][]Over `json:"over_while_it_warmed,omitempty"`
	Broke         []string         `json:"broke,omitempty"`
	Tried         []Tried          `json:"hours_that_do_not_count,omitempty"`
	Light         []string         `json:"less_than_the_load_of_r1,omitempty"`

	Unsent   map[string]string  `json:"routes_that_the_load_leaves_out,omitempty"`
	Unfilled map[Build][]string `json:"steps_of_the_key_fill_that_nobody_filled,omitempty"`

	Rare Rare `json:"families_without_a_request"`

	Trial    bool     `json:"a_trial,omitempty"`
	OfATrial []string `json:"options_of_a_trial,omitempty"`
	Late     []string `json:"loads_not_ready,omitempty"`

	PartThree       string          `json:"part_three"`
	OfItems         Items           `json:"of_these_items_alone,omitempty"`
	PartThreePassed bool            `json:"part_three_passed"`
	Losses          []Loss          `json:"losses,omitempty"`
	Longer          []Loss          `json:"longer_outside_their_statements,omitempty"`
	Spread          []Loss          `json:"the_same_build_twice,omitempty"`
	Open            []Loss          `json:"over_the_limit_and_not_told_apart,omitempty"`
	Once            []Loss          `json:"over_the_limit_with_one_set_alone,omitempty"`
	Sometimes       []Sometimes     `json:"statements_of_some_requests,omitempty"`
	LeftOut         []Loss          `json:"left_out,omitempty"`
	Changed         []ItemOf        `json:"changed_beside_a_migration,omitempty"`
	Uncompared      []string        `json:"without_a_compared_item,omitempty"`
	Without         map[string]Word `json:"without_a_comparison,omitempty"`
	Written         []Written       `json:"issues_of_the_writes,omitempty"`

	Drift      map[string]Drift  `json:"beside_the_kept_statistics,omitempty"`
	OtherStats []string          `json:"rounds_with_other_statistics,omitempty"`
	Slowed     map[string]Slowed `json:"turns_beside_a_slow_machine,omitempty"`

	Left         map[string]TableRows  `json:"what_the_first_half_left,omitempty"`
	After        bool                  `json:"both_halves_on_one_clone,omitempty"`
	Faults       int64                 `json:"rows_that_differ_from_the_graph,omitempty"`
	Returned     map[string][2]int64   `json:"rows_of_each_list,omitempty"`
	Fastest      map[string][2]float64 `json:"fastest_calculation_ms,omitempty"`
	LargestIssue *Stand                `json:"largest_issue,omitempty"`
	GoneIndexes  []string              `json:"gone_indexes,omitempty"`
	GoneInPlans  []string              `json:"gone_in_plans,omitempty"`

	Control       string   `json:"control"`
	ControlPassed bool     `json:"control_passed"`
	ControlTwo    bool     `json:"control_of_part_two_passed"`
	ControlThree  bool     `json:"control_of_part_three_passed"`
	ControlGone   []string `json:"control_gone_indexes,omitempty"`

	Hours     float64        `json:"hours"`
	Runs      int            `json:"runs"`
	Smaller   map[string]Met `json:"smaller,omitempty"`
	Exit      int            `json:"exit"`
	Verdict   Word           `json:"verdict"`
	NotPassed []string       `json:"not_passed,omitempty"`

	Middles  map[Build]map[string]float64 `json:"middles_ms,omitempty"`
	Shares   map[Build]map[string]float64 `json:"pass_shares,omitempty"`
	Unshared map[Build][]string           `json:"passes_without_a_share,omitempty"`
	Worked   map[Build]Used               `json:"worked,omitempty"`

	Aside map[string][]Pair `json:"left_out_of_the_sums,omitempty"`

	AsideWithin []string `json:"left_out_of_the_sums_and_within_the_rule_for_requests_alone,omitempty"`

	Jobs map[Build]map[string][]Due `json:"jobs,omitempty"`
	Old  map[string][]string        `json:"hours_with_old_work,omitempty"`

	Answers map[Build]Fetched `json:"answers_of_sessions,omitempty"`
}

// Written is where the two builds of part 3 wrote for one place, as each issue was before the first write there.
type Written struct {
	Place  string  `json:"place"`
	Before []Stand `json:"before"`
	After  []Stand `json:"after"`
}

func writtenOn(before, after []Item) (all []Written) {
	for _, was := range before {
		if len(was.Stands) == 0 || slices.ContainsFunc(all, func(one Written) bool { return one.Place == was.Item }) {
			continue
		}
		one := Written{Place: was.Item}
		for _, side := range []struct {
			items []Item
			to    *[]Stand
		}{{before, &one.Before}, {after, &one.After}} {
			for _, item := range side.items {
				for _, stand := range item.Stands {
					if item.Item == one.Place && !slices.Contains(*side.to, stand) {
						*side.to = append(*side.to, stand)
					}
				}
			}
		}
		all = append(all, one)
	}
	return all
}

// Slowed is how often the fixed calculation found the machine slow beside the items of one build: Again are
// the turns that do not count for it, and Waited those that had to wait.
type Slowed struct {
	Turns    int     `json:"turns"`
	Again    int     `json:"again"`
	Waited   int     `json:"waited"`
	WaitedMs float64 `json:"waited_ms"`
}

func slowedIn(items []Item) (met Slowed) {
	for _, item := range items {
		for _, round := range item.Rounds {
			met.Turns++
			met.Again += len(round.BesideSlow)
			if round.WaitedMs > 0 {
				met.Waited++
				met.WaitedMs += round.WaitedMs
			}
		}
	}
	return met
}

func (s Slowed) share() float64 { return float64(s.Again+s.Waited) / float64(max(1, s.Turns)) }

func otherStatistics(all ...[]Item) (subjects []string) {
	for _, item := range slices.Concat(all...) {
		if slices.ContainsFunc(item.Rounds, func(round Round) bool { return round.Changed }) {
			subjects = append(subjects, item.Subject)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(subjects)))
}

// Fetched is how many of their answers the sessions get from a build, and how many sessions get fewer
// than from the original build.
type Fetched struct {
	Sessions int   `json:"sessions"`
	Rows     int64 `json:"rows"`
	Fewer    int   `json:"sessions_with_fewer"`
}

// Unmet is the end of a run that came to its end and does not say that everything passed.
type Unmet struct {
	Status int
	why    Word
}

// The exit statuses of such an end: a part failed, or something was not judged.
const (
	PartFailed = 3
	NotJudged  = 4
)

// Error gives the first reason.
func (u Unmet) Error() string { return string(u.why) }

const (
	partMeasured = "measured"

	sideBefore = "before"
	sideAfter  = "after"
)

func (r *Result) judge(options Options, head Build) {
	r.NotPassed, r.Exit = nil, 0
	add := func(status int, why Word) {
		if r.NotPassed = append(r.NotPassed, string(why)); r.Exit != PartFailed {
			r.Exit = status
		}
	}
	alone := options.Three != ""
	if !alone && !r.PartTwoPassed {
		status := NotJudged
		if slices.ContainsFunc(judged(r.PartTwo), r.counts) || len(r.Broke) > 0 {
			status = PartFailed
		}
		add(status, map[int]Word{PartFailed: "part 2 failed", NotJudged: "a number of part 2 was not measured, or a person has to decide it"}[status])
	}
	switch {
	case r.PartThree == partMeasured && !r.PartThreePassed:
		timed := len(r.Longer)
		for _, loss := range r.Losses {
			if loss.Why == longer {
				timed++
			}
		}
		if len(r.Losses)+len(r.Longer)+len(r.GoneInPlans) > timed || timed > 0 && (r.machines(partThreeIs) == asFast || r.machines(partThreeIs) == fasterHead) {
			add(PartFailed, "part 3 failed")
		} else if len(r.LeftOut) > 0 || timed == 0 && len(r.Open) == 0 {
			add(NotJudged, "part 3 compared not every item")
		}
		if len(r.Open) > 0 {
			add(NotJudged, "an item of part 3 is over its limit, and its rounds do not tell the two builds apart")
		}
	case r.PartThree != partMeasured && !options.SkipDeletion:
		add(NotJudged, "part 3 did not run")
	}
	if !alone && !r.ControlTwo {
		add(NotJudged, "no list went over its limit without its indexes, so part 2 does not count")
		r.PartTwoPassed = false
	}
	if !r.ControlThree && (alone || r.PartThree == partMeasured) {
		add(NotJudged, "part 3 did not name a list without its indexes, so it does not count")
		r.PartThreePassed = false
	}
	if !alone && !r.Rare.byChance() {
		add(NotJudged, "so many of the families without a request in the hour take over a tenth longer that it is no chance")
		r.PartTwoPassed = false
	}
	if machines := r.machines(partTwoIs); !alone && machines != asFast && slices.ContainsFunc(judged(r.PartTwo), func(v Verdict) bool { return v.By == otherwise[machines] }) {
		add(NotJudged, "part 2: "+uncertain[machines])
	}
	if machines := r.machines(partThreeIs); r.PartThree == partMeasured && (machines == unknownSpeed || machines == fasterHead || machines == slowerHead && len(r.Losses)+len(r.Longer) > 0) {
		add(NotJudged, "part 3: "+uncertain[machines])
		r.PartThreePassed = false
	}
	if r.After && slices.ContainsFunc(judged(r.PartTwo), func(v Verdict) bool { return !v.Pass }) {
		add(NotJudged, "both halves ran on one clone, so a number that the head misses needs a clone of its own")
	}
	if len(r.OtherStats) > 0 {
		add(NotJudged, "somebody read the statistics anew during a round of part 3, so the two builds did not run with the same ones")
	}
	if math.Abs(r.Slowed[sideBefore].share()-r.Slowed[sideAfter].share()) > tenth {
		add(NotJudged, "one build of part 3 met a slow machine in clearly more turns than the other, and a person has to say whether its own work is the cause")
	}
	if len(r.Without) > 0 {
		add(NotJudged, "a list has no comparison, and the result names it")
	}
	if r.Runs < runsLeast {
		add(NotJudged, "an item ran fewer than 30 times")
	}
	if slices.ContainsFunc(r.Tried, func(one Tried) bool { return one.Build == head && one.Began && !one.Broke }) {
		add(NotJudged, "an hour of the head ended with an error, and a person has to say why")
	}
	if options.WholeLoad && len(r.Light) > 0 {
		add(NotJudged, "nobody knows that the load was that of R1")
	}
	if options.WholeLoad && slices.Contains(slices.Collect(maps.Values(r.Unsent)), "") {
		add(NotJudged, "the load leaves out a route of which nobody has confirmed that it touches no table of ours")
	}
	if r.dearerAside() {
		add(NotJudged, "a statement that the sums leave out is new or got dearer, and a person has to decide")
	}
	r.OfATrial = options.OfATrial
	if r.Trial = options.Trial; r.Trial {
		add(NotJudged, "this run is a trial, which decides nothing")
	}
	r.Verdict = map[int]Word{0: "passed", PartFailed: "failed", NotJudged: "not judged"}[r.Exit]
	if r.OfItems = options.Items; len(r.OfItems) > 0 {
		r.Verdict += ", for these items alone"
	}
}

const (
	partTwoIs   = "part 2"
	partThreeIs = "part 3"
)

func (r *Result) machines(part string) Word {
	both := r.Fastest[part]
	return speedOf(both[0], both[1])
}

func (r *Result) counts(v Verdict) bool {
	return !v.Pass && !v.Open && v.By != byNothing && v.By != byNobody && !r.After
}

func (r *Result) speeds(log *Log, part string, before, after float64) {
	if r.Fastest == nil {
		r.Fastest = map[string][2]float64{}
	}
	r.Fastest[part] = log.speeds(part, before, after)
}

func (l *Log) speeds(part string, before, after float64) [2]float64 {
	if math.IsInf(before, 1) {
		before = 0
	}
	if math.IsInf(after, 1) {
		after = 0
	}
	l.Say(speedsOfBoth, Name("part", Word(part)), Count("fastest_ms_before", before), Count("fastest_ms_head", after), Name("machines", speedOf(before, after)))
	return [2]float64{before, after}
}

func fastestIn(hours []Hour) float64 {
	best := math.Inf(1)
	for _, hour := range hours {
		if hour.Fixed != nil && min(hour.Fixed[0], hour.Fixed[1]) > 0 {
			best = min(best, hour.Fixed[0], hour.Fixed[1])
		}
	}
	return best
}

func (r *Result) returned(before, after []Item) {
	r.Returned = map[string][2]int64{}
	now := map[ItemOf]int64{}
	for _, item := range after {
		if !item.Write && item.None == "" {
			now[ItemOf{item.Subject, item.Item}] = item.rows()
		}
	}
	for _, item := range before {
		if rows, both := now[ItemOf{item.Subject, item.Item}]; both && !item.Write {
			sum := r.Returned[item.Subject]
			r.Returned[item.Subject] = [2]int64{sum[0] + item.rows(), sum[1] + rows}
		}
	}
}

func (r *Result) end() error {
	if r.Exit == 0 {
		return nil
	}
	return Unmet{r.Exit, Word(strings.Join(r.NotPassed, "; "))}
}

func (r *Result) same(items []Item) []Item {
	return slices.DeleteFunc(slices.Clone(items), func(item Item) bool {
		return r.Without[item.Subject] != "" || slices.Contains(r.Changed, ItemOf{item.Subject, item.Item})
	})
}

func (r *Result) lacks(all ...[]Item) {
	for _, item := range slices.Concat(all...) {
		if item.None == "" {
			continue
		}
		if r.Without == nil {
			r.Without = map[string]Word{}
		}
		r.Without[item.Subject] = item.None
	}
	for i, v := range r.PartTwo {
		for subject := range r.Without {
			r.PartTwo[i].Beside = r.PartTwo[i].Beside || strings.HasSuffix(v.Number, " of "+subject)
		}
	}
}

func (r *Result) uncompared(all []Item, left []Loss) []string {
	return slices.DeleteFunc(uncompared(all, r.same(all), left), func(subject string) bool { return r.Without[subject] != "" })
}

func (r *Result) holds(all ...[]Item) {
	r.Runs = math.MaxInt
	for _, items := range all {
		if len(items) == 0 {
			r.Runs = 0
		}
		for _, item := range items {
			if item.None != "" {
				continue
			}
			if r.Runs = min(r.Runs, item.Runs); item.Smaller == nil {
				continue
			}
			if r.Smaller == nil {
				r.Smaller = map[string]Met{}
			}
			r.Smaller[item.Subject] = *item.Smaller
		}
	}
}

func (r *run) judgeTwo(h *Half) {
	first := h
	if r.first().counts() {
		first = r.first()
	}
	head := r.head()
	original, ours := first.counted(Original), h.counted(head)
	answers, err := r.answers()
	if err != nil {
		r.log.Say("the answers of the run cannot be read", Failure("why", err))
	}
	judged := JudgeRuns(limited(r.log, original, r.options.NoLimits), limited(r.log, ours, r.options.NoLimits), answers.Confirmed)
	result := &Result{
		PartTwo: append(judged, JudgeErrors(original, ours)...), PartThree: "it did not run", Control: "it did not run", Unsent: map[string]string{},
		Warm:    map[Build][]Over{Original: overIn(first.Loads[loadOf(Original, 0)]), head: overIn(h.Loads[loadOf(head, 0)])},
		Middles: map[Build]map[string]float64{}, Shares: map[Build]map[string]float64{}, Unshared: map[Build][]string{}, Worked: map[Build]Used{},
	}
	for _, waits := range h.Waits {
		result.Changed = append(result.Changed, waits.Changed...)
	}
	for _, name := range h.Broke {
		if strings.HasPrefix(name, string(head)+"-") {
			result.Broke = append(result.Broke, name)
		}
	}
	if result.Late = slices.Clone(h.Late); first != h {
		result.Late = slices.Concat(first.Late, h.Late)
	}
	before, after := first.Items[aloneOf(Original)], h.Items[aloneOf(head)]
	result.fetched(first.Answers[Original], h.Answers)
	result.lacks(before, after)
	result.PartTwo = append(result.PartTwo, r.byAge(result, original, ours, before, after)...)
	result.returned(before, after)
	for _, subject := range slices.Sorted(maps.Keys(result.Returned)) {
		rows := result.Returned[subject]
		r.log.Say("the rows that a list returns for the same items", Name("subject", Word(subject)), Count("rows_original", rows[0]), Count("rows_head", rows[1]))
	}
	result.speeds(r.log, partTwoIs, fastestIn(original), fastestIn(ours))
	result.PartTwo = bySpeed(result.PartTwo, result.machines(partTwoIs))
	result.Rare = rareIn(result.PartTwo)
	if result.Tried = slices.Clone(h.Tried); first != h {
		result.Tried = slices.Concat(first.Tried, h.Tried)
	}
	for _, hour := range slices.Concat(original, ours) {
		result.Light = append(result.Light, hour.Light...)
		for _, route := range hour.LeftOut {
			result.Unsent[route] = answers.Confirmed[route]
		}
	}
	result.Light = slices.Compact(slices.Sorted(slices.Values(result.Light)))
	plansAtStart(result.PartTwo, after)
	result.Aside = leftOutOf(original, ours)
	result.AsideWithin = asideWithin(result.Aside, original, ours)
	result.Uncompared = result.uncompared(before, nil)
	result.holds(before, after)
	for build, hours := range map[Build][]Hour{Original: original, head: ours} {
		result.Middles[build] = mediansOf(hours, func(hour Hour) map[string]float64 { return hour.Middle })
		result.Shares[build] = mediansOf(hours, func(hour Hour) map[string]float64 { return hour.Shares })
		result.Unshared[build] = unsharedIn(hours, result.Shares[build])
		if used, known := workedIn(hours); known {
			result.Worked[build] = used
		}
	}
	result.PartTwoPassed = len(original) == countedRuns && len(ours) == countedRuns && len(result.Broke) == 0 && len(result.Uncompared) == 0 && passed(result.PartTwo)
	result.background(first, h, head)
	h.Result = result
	r.sayPartTwo(result)
	r.sayBackground(result)
}

func asideWithin(aside map[string][]Pair, original, head []Hour) (within []string) {
	var unasked []Word
	for _, one := range ungatedIn(slices.Concat(original, head)) {
		if one.unasked() {
			unasked = append(unasked, Word(one.Subject))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(aside)) {
		route := head[len(head)-1].Requests[name].Route
		rare := slices.ContainsFunc(unasked, func(one Word) bool { return one == Word(name) || one == Word(route.Name) || one == Word(route.Family) })
		if rare && dearerIn(aside[name]) && !worseAside(aside[name]) {
			within = append(within, name)
		}
	}
	return within
}

func (r *Result) dearerAside() bool {
	for name, pairs := range r.Aside {
		if dearerIn(pairs) && !slices.Contains(r.AsideWithin, name) {
			return true
		}
	}
	return false
}

func leftOutOf(original, head []Hour) map[string][]Pair {
	if len(original) == 0 || len(head) == 0 {
		return nil
	}
	all := map[string][]Pair{}
	before, after := original[len(original)-1].Requests, head[len(head)-1].Requests
	for name, taken := range after {
		if pairs := asideOf(sent{aside: before[name].Aside}, sent{aside: taken.Aside}); len(pairs) > 0 {
			all[name] = pairs
		}
	}
	return all
}

func (r *Result) fetched(original []int64, later map[Build][]int64) {
	r.Answers, r.Without = map[Build]Fetched{}, map[string]Word{}
	for build, rows := range later {
		if len(rows) == 0 {
			continue
		}
		one := Fetched{Sessions: len(rows)}
		for i, n := range rows {
			if one.Rows += n; i < len(original) && n < original[i] {
				one.Fewer++
				r.Without[string(agentsAnswers)] = "a later build gives a session fewer of them than the original one"
			}
		}
		r.Answers[build] = one
	}
}

func (r *run) byAge(result *Result, original, head []Hour, before, after []Item) (out []Verdict) {
	if len(original) == 0 || len(head) == 0 {
		return nil
	}
	was, is := result.same(before), result.same(after)
	for _, item := range is {
		i := slices.IndexFunc(was, func(one Item) bool { return one.Subject == item.Subject && one.Item == item.Item })
		if i < 0 || item.IDs == nil {
			continue
		}
		asked := head[0].From
		if item.ToldAt != nil {
			asked = *item.ToldAt
		}
		missing, old := tooOld(was[i].IDs, item.IDs, asked)
		r.log.Say("the rows of a list that goes by their age", Name("subject", Word(item.Subject)), Placed("item", item.Item), Count("rows_original", len(was[i].IDs)), Count("rows_head", len(item.IDs)), Count("missing", missing), Count("missing_and_too_old", old))
		if missing > old {
			out = append(out, Verdict{Number: item.Subject + ", the rows that are missing", By: byLostRows, Head: float64(missing - old)})
		}
	}
	for _, subject := range Fewer(was, is) {
		v := Verdict{Number: subject + ", for each row", By: byRows, Timed: true}
		rowsBefore, rowsAfter := rowsEach(was, subject), rowsEach(is, subject)
		one := requestsOf(original, head, subject, nil)[0].each(rowsBefore, rowsAfter)
		v.Pass, v.Requests = one.Pass, []Request{one}
		if !v.Pass {
			v.By, v.Open = byOneMoment, true
		}
		out = append(out, v)
		r.log.Say("a list returns fewer rows on the second clone", Name("subject", Word(subject)), Count("rows_original", rowsBefore), Count("rows_head", rowsAfter))
	}
	return out
}

const (
	byRows      Word = "it returns over a tenth fewer rows on the second clone, so what one request takes for each row"
	byOneMoment Word = "it returns over a tenth fewer rows on the second clone and takes more for each, or returns none, so the statements of both builds have to run from one moment on one clone"
	byLostRows  Word = "a row that the original build returned is missing with the head and is not too old"
)

func rowsEach(items []Item, subject string) float64 {
	var rows, many float64
	for _, item := range items {
		if item.Subject == subject {
			rows, many = rows+float64(item.rows()), many+1
		}
	}
	return rows / max(1, many)
}

func (r Request) each(before, after float64) Request {
	if before == 0 || after == 0 {
		r.Pass = false
		return r
	}
	r.PagesOriginal, r.WorkOriginalMs = r.PagesOriginal/before, r.WorkOriginalMs/before
	r.PagesHead, r.WorkHeadMs = r.PagesHead/after, r.WorkHeadMs/after
	r.RequestOriginalMs, r.RequestHeadMs = r.RequestOriginalMs/before, r.RequestHeadMs/after
	r.Pass = r.PagesOriginal > 0 && r.PagesHead <= (1+tenth)*r.PagesOriginal && r.WorkHeadMs <= (1+tenth)*r.WorkOriginalMs
	return r
}

const again = "again"

func (r *run) partThree(ctx context.Context, h *Half) error {
	if r.options.SkipDeletion {
		return nil
	}
	head, result := r.head(), h.Result
	if _, begun := h.Steps["alone "+again]; !begun {
		rest := r.options.Expected[stepThree] + r.options.Expected[stepDeletes] + r.options.Expected[stepControl]
		if left := r.allowed() - r.used(); rest > left {
			r.log.Say("part 3 does not fit into the hours of the clones, so it runs elsewhere", Count("hours_left", left), Count("hours_needed", rest))
			result.PartThree = "the hours of the clones were not enough"
			return r.save(ctx)
		}
	}
	for _, do := range []func() error{
		func() error { return r.fresher(ctx, h, stepThree, "part 3", true) },
		func() error { return r.alone(ctx, 2, h, stepThree, head, "alone "+again, aloneOf(head)) },
		func() error { return r.indexed(ctx, h, stepThree, head) },
		func() error { return r.roll(ctx, h, stepDeletes, Deletes) },
		func() error { return r.fresher(ctx, h, stepDeletes, Deletes, true) },
		func() error { return r.alone(ctx, 2, h, stepDeletes, Deletes, aloneOf(Deletes), "alone "+again) },
		func() error { return r.indexed(ctx, h, stepDeletes, Deletes) },
		func() error {
			return r.step(ctx, 2, h, stepDeletes, "judge part 3", func() error { r.judgeThree(h); return nil })
		},
	} {
		if err := do(); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) indexed(ctx context.Context, h *Half, letter Word, build Build) error {
	return r.step(ctx, 2, h, letter, "indexes "+string(build), func() (err error) {
		h.Indexes[string(build)], err = r.rig.Indexes(ctx)
		return err
	})
}

func (r *run) judgeThree(h *Half) {
	head, result := r.head(), h.Result
	before, after := h.Items["alone "+again], h.Items[aloneOf(Deletes)]
	result.lacks(before, after)
	result.Changed = append(result.Changed, h.Waits[Deletes].Changed...)
	result.GoneIndexes = lacking(h.Indexes[string(head)], h.Indexes[string(Deletes)])
	inPlans := usedIndexes(result.GoneIndexes, h.counted(head), slices.Concat(h.Items[aloneOf(head)], before))
	if r.options.Three != ThreeBuilds {
		result.GoneInPlans = inPlans
	}
	found := Compare(result.same(before), result.same(after))
	result.Losses, result.Longer, result.LeftOut, result.Open, result.Once, result.Sometimes = found.Losses, found.Longer, found.LeftOut, found.Open, found.Once, found.Sometimes
	earlier := h.Items[aloneOf(head)]
	twice := Compare(result.same(earlier), result.same(before)).and(Compare(result.same(before), result.same(earlier)))
	result.Spread = slices.Concat(twice.Losses, twice.Longer, twice.Open)
	alone := result.uncompared(before, result.LeftOut)
	result.Uncompared = slices.Compact(slices.Sorted(slices.Values(append(result.Uncompared, alone...))))
	result.PartThree = partMeasured
	result.OtherStats = otherStatistics(before, after)
	bestBefore, _ := calculationsOf(before)
	bestAfter, _ := calculationsOf(after)
	result.speeds(r.log, partThreeIs, bestBefore, bestAfter)
	result.Slowed = map[string]Slowed{sideBefore: slowedIn(before), sideAfter: slowedIn(after)}
	if result.Written = writtenOn(before, after); h.Picks != nil {
		result.LargestIssue = &h.Picks.Stock.Most
	}
	runs := result.Runs
	result.holds(before, after)
	result.Runs = min(runs, result.Runs)
	result.PartThreePassed = found.Compared > 0 && len(alone) == 0 && len(result.Losses) == 0 && len(result.Longer) == 0 && len(result.Open) == 0 && len(result.LeftOut) == 0 && len(result.GoneInPlans) == 0
	r.log.Say("part 3 counts only where part 2 passed, by the processors too", Name("part_three_alone", cmp.Or(r.options.Three, "no")), Yes("part_two_passed", result.PartTwoPassed), Count("compared", found.Compared), Count("losses", len(result.Losses)), Count("longer_outside_their_statements", len(result.Longer)),
		Count("open", len(result.Open)), Count("left_out", len(result.LeftOut)), Yes("pass", result.PartThreePassed))
	for _, loss := range result.Losses {
		r.sayLoss("part 3 names an item", loss)
	}
	for _, longer := range result.Longer {
		r.sayLoss("part 3 names a write that takes longer, and not by its statements", longer)
	}
	for _, open := range result.Open {
		r.sayLoss("part 3 does not judge an item, which has to run alone in at least 12 rounds of each build", open)
	}
	for _, once := range result.Once {
		r.sayLoss("an item reads more with one set of statistics alone, which decides nothing", once)
	}
	for _, one := range result.Sometimes {
		r.log.Say("a statement that not every request sends", Name("subject", Word(one.Subject)), Placed("item", one.Item), ID("statement", one.ID),
			Count("in_requests_before", one.Before.Runs), Count("of_before", one.Before.Of), Count("in_requests_after", one.After.Runs), Count("of_after", one.After.Of),
			Count("calls_before", one.Before.Calls), Count("calls_after", one.After.Calls), Count("pages_each_before", one.Before.Each), Count("pages_each_after", one.After.Each),
			Yes("more_than_chance", one.More), Yes("counts", one.Counts))
	}
	for _, apart := range result.Spread {
		r.sayLoss("the head differs from itself in two passes, which decides nothing", apart)
	}
	for _, left := range result.LeftOut {
		r.sayLoss("part 3 leaves an item out", left)
	}
	for _, place := range result.Written {
		for _, side := range []struct {
			name   Word
			stands []Stand
		}{{"before", place.Before}, {"after", place.After}} {
			for _, stand := range side.stands {
				r.log.Say("an issue on which the writes of part 3 ran, before the first of them", Placed("item", place.Place), Name("side", side.name), ID("issue", stand.Issue),
					Count("comments", stand.Comments), Count("questions", stand.Questions))
			}
		}
	}
	if largest := result.LargestIssue; largest != nil {
		r.log.Say("the largest issue that is open and that everybody sees", ID("issue", largest.Issue), Count("comments", largest.Comments), Count("questions", largest.Questions))
	}
	for _, index := range result.GoneIndexes {
		r.log.Say("the later build lacks an index of the earlier one", Name("index", Word(index)), Yes("in_a_plan_of_the_earlier_one", slices.Contains(inPlans, index)))
	}
}

const (
	withIndexes  = "with the two"
	withoutThem  = "without the two"
	withoutAlone = "alone without the two"
)

func (r *run) control(ctx context.Context, h *Half) error {
	serving := h.Serving
	if err := r.step(ctx, 2, h, stepControl, "indexes "+withIndexes, func() (err error) {
		h.Indexes[withIndexes], err = r.rig.Indexes(ctx)
		return err
	}); err != nil {
		return err
	}
	if h.Drops = true; len(h.Steps) > 0 {
		if err := r.save(ctx); err != nil {
			return err
		}
	}
	drop := func() error {
		if r.dropped {
			return nil
		}
		if err := r.serving(ctx, h); err != nil {
			return err
		}
		if err := r.rig.Drop(ctx, ControlIndexes); err != nil {
			return Fail("dropping the indexes of the control", err)
		}
		r.dropped = true
		return nil
	}
	if err := r.step(ctx, 2, h, stepControl, withoutAlone, func() (err error) {
		if err := drop(); err != nil {
			return err
		}
		if h.Indexes[withoutThem], err = r.rig.Indexes(ctx); err != nil {
			return err
		}
		pass := Pass{Only: []Word{ControlSubject, knownSessions}, Sets: serving == Deletes}
		if pass.Sets {
			if err := r.sets(ctx, h, withoutAlone); err != nil {
				return err
			}
		}
		if h.Items[withoutAlone], err = r.rig.Alone(ctx, serving, pass); err != nil {
			return err
		}
		for _, item := range h.Items[withoutAlone] {
			r.log.Say("alone without the two indexes", Name("subject", Word(item.Subject)), Placed("item", item.Item), Count("rows", item.Rows), Count("pages", item.Pages),
				Count("request_ms", item.Request), Count("limit_ms", item.Limit), Yes("over_its_limit", item.Request > item.Limit))
		}
		return nil
	}); err != nil {
		return err
	}
	found := r.withoutThem(h)
	if !found.missed && r.options.Three == "" {
		if err := r.step(ctx, 2, h, stepControl, controlHour, func() error {
			for try := 1; try <= retries; try++ {
				if err := drop(); err != nil {
					return err
				}
				hour, err := r.hour(ctx, h, serving, controlHour)
				if hour.Late {
					if kept := r.late(ctx, h, controlHour); kept != nil || try == retries {
						return stop{error: errors.Join(err, kept)}
					}
					r.fresh, r.dropped = true, false
					continue
				}
				if err != nil {
					return err
				}
				if h.Loads[controlHour] = hour; hour.Broken == "" {
					break
				}
			}
			return nil
		}); err != nil {
			return err
		}
		found = r.withoutThem(h)
	}
	r.sayControl(h.Result, found)
	return nil
}

type without struct {
	gone             []string
	named            bool
	missed, measured bool
	compared         int
	losses           []Loss
}

func (r *run) withoutThem(h *Half) (found without) {
	of := func(items []Item) (out []Item) {
		for _, item := range h.Result.same(items) {
			if item.Subject == ControlSubject {
				out = append(out, item)
			}
		}
		return out
	}
	found.gone = lacking(h.Indexes[withIndexes], h.Indexes[withoutThem])
	found.named = len(lacking(ControlIndexes, found.gone)) == 0 && len(found.gone) == len(ControlIndexes)
	reference, now := of(h.Items[aloneOf(h.Serving)]), of(h.Items[withoutAlone])
	comparison := Compare(reference, now)
	found.losses, found.compared = comparison.Losses, comparison.Compared
	byPages := r.options.JudgeByPages || r.options.Three != ""
	found.missed, found.measured = byPages && len(found.losses) > 0, len(now) > 0
	over := func(item Item) bool { return item.Request > item.Limit }
	for _, item := range now {
		found.missed = found.missed || over(item) && slices.ContainsFunc(reference, func(was Item) bool { return was.Item == item.Item && !over(was) })
	}
	if slices.ContainsFunc(reference, over) {
		found.missed = found.missed || len(found.losses) > 0
	}
	hour, loaded := h.Loads[controlHour]
	if found.missed || !loaded {
		return found
	}
	found.measured = hour.Broken == "" && slices.ContainsFunc(hour.Numbers, func(n Number) bool { return n.Subject == ControlSubject })
	for _, n := range hour.Missed() {
		with, known := middleOf(h.counted(r.head()), n.Name)
		found.missed = found.missed || found.measured && n.Subject == ControlSubject && known && with <= n.Limit
	}
	return found
}

func (r *run) sayControl(result *Result, found without) {
	result.ControlGone = found.gone
	for _, index := range found.gone {
		r.log.Say("the control removes an index", Name("index", Word(index)))
	}
	result.ControlTwo = found.named && found.measured && found.missed
	result.ControlThree = found.named && found.compared > 0 && len(found.losses) > 0
	switch {
	case !found.named:
		result.Control = "the comparison of the indexes did not name the two that were dropped, and them alone"
	case !found.measured:
		result.Control = "no whole hour measured the list without its indexes"
	case found.compared == 0:
		result.Control = "no item of the list was compared, so the control shows nothing"
	case len(found.losses) == 0:
		result.Control = "part 3 did not name the list without its indexes"
	case !found.missed:
		result.Control = "the list kept its limit without its indexes"
	default:
		result.Control, result.ControlPassed = "the list failed without its indexes", true
	}
	r.log.Say("the control", Yes("pass", result.ControlPassed), Name("said", Word(result.Control)), Count("items", found.compared), Count("losses", len(found.losses)), Yes("over_its_limit", found.missed))
}

func (r *run) sayLoss(what Word, loss Loss) {
	r.log.Say(what, Name("subject", Word(loss.Subject)), Placed("item", loss.Item), Name("why", loss.Why), Count("pages_before", loss.Before), Count("pages_after", loss.After),
		Count("median_before_ms", loss.MedianBefore), Count("median_after_ms", loss.MedianAfter), Count("request_before_ms", loss.RequestBefore), Count("request_after_ms", loss.RequestAfter),
		ID("grew_the_most", loss.Most.ID), Name("because", loss.Most.Why), Count("its_pages_before", loss.Most.Before), Count("its_pages_after", loss.Most.After),
		Count("its_work_before_ms", loss.Most.WorkBefore), Count("its_work_after_ms", loss.Most.WorkAfter), Count("set", loss.Set))
	for _, one := range loss.Within {
		r.log.Say("a statement within those of the write reads more", Name("subject", Word(loss.Subject)), Placed("item", loss.Item), ID("statement", one.ID), Name("said", one.Said),
			Count("its_pages_before", one.Before), Count("its_pages_after", one.After))
	}
	if loss.Most.PlanBefore != loss.Most.PlanAfter {
		r.log.Say("the plans of the statement that grew the most", Name("subject", Word(loss.Subject)), Placed("item", loss.Item), ID("statement", loss.Most.ID),
			Name("before", Word(loss.Most.PlanBefore)), Name("after", Word(loss.Most.PlanAfter)))
	}
	for _, side := range []struct {
		name   Word
		rounds []Round
	}{{"before", loss.RoundsBefore}, {"after", loss.RoundsAfter}} {
		for i, round := range side.rounds {
			fields := []Field{Name("subject", Word(loss.Subject)), Placed("item", loss.Item), Name("side", side.name), Count("round", i+1), Count("runs", round.Runs), Count("pages", round.Pages),
				Count("median_ms", round.Median), Count("request_ms", round.Request), Count("calculation_before_ms", round.Fixed[0]), Count("calculation_after_ms", round.Fixed[1])}
			if len(round.BesideSlow) > 0 || round.WaitedMs > 0 {
				fields = append(fields, Count("turns_that_do_not_count", len(round.BesideSlow)), Count("waited_ms", round.WaitedMs))
			}
			if round.Set > 0 {
				fields = append(fields, Count("set", round.Set), Yes("statistics_changed", round.Changed))
			}
			r.log.Say("a round of this item", fields...)
			for _, slow := range round.BesideSlow {
				r.log.Say("a turn that does not count, since the fixed calculation after it was slow", Name("subject", Word(loss.Subject)), Placed("item", loss.Item), Name("side", side.name), Count("round", i+1),
					Count("pages", slow.Pages), Count("median_ms", slow.Median), Count("request_ms", slow.Request), Count("calculation_before_ms", slow.Fixed[0]), Count("calculation_after_ms", slow.Fixed[1]))
			}
		}
	}
}

func (r *run) sayPartTwo(result *Result) {
	r.log.verdicts(result.PartTwo)
	r.log.Say("the families without a request in the hour, each judged by the rule for requests alone", Count("families", result.Rare.Families), Count("over_a_tenth_longer", result.Rare.Longer), Count("over_a_tenth_shorter", result.Rare.Shorter), Count("over_a_tenth_more_pages", result.Rare.MorePages), Yes("chance", result.Rare.byChance()))
	for _, build := range slices.Sorted(maps.Keys(result.Warm)) {
		for _, over := range result.Warm[build] {
			r.log.Say("over its limit while the run warmed the memory, which nobody judges", Name("build", Word(build)), Name("number", Word(over.Number)), Count("value", over.Value), Count("limit", over.Limit), Count("minutes", over.Minutes))
		}
	}
	for _, build := range slices.Sorted(maps.Keys(result.Middles)) {
		for _, name := range slices.Sorted(maps.Keys(result.Middles[build])) {
			r.log.Say("the p50 of a kind of request", Name("of", Word(name)), Name("build", Word(build)), Count("median_ms", result.Middles[build][name]))
		}
	}
	for _, build := range slices.Sorted(maps.Keys(result.Unshared)) {
		for _, pass := range result.Unshared[build] {
			r.log.Say("nobody measured the share of a background pass, since it did not run", Name("pass", Word(pass)), Name("build", Word(build)))
		}
	}
	for _, build := range slices.Sorted(maps.Keys(result.Shares)) {
		for _, pass := range slices.Sorted(maps.Keys(result.Shares[build])) {
			r.log.Say("a background pass's share of the database's processors", Name("pass", Word(pass)), Name("build", Word(build)), Count("share", result.Shares[build][pass]))
		}
	}
	if original, head := result.Worked[Original], result.Worked[r.head()]; original.Fixed > 0 && head.Fixed > 0 {
		r.log.Say("the time of PostgreSQL's own processes in an hour of each build, over that of the fixed calculation on its machine", Count("seconds_original", original.Seconds), Count("seconds_head", head.Seconds), Count("ratio", head.Fixed/original.Fixed),
			Yes("a_person_decides", head.Fixed > (1+tenth)*original.Fixed), Name("the_load", "it sends no deliveries from GitHub"))
	}
	for _, name := range result.Broke {
		r.log.Say("an hour of the head broke off, which counts as a failure until somebody shows a cause outside the head", Name("hour", Word(name)))
	}
	for _, one := range result.Tried {
		r.log.Say("an hour of the load does not count", Name("hour", Word(one.Hour)), Name("build", Word(one.Build)), Name("why", Word(one.Why)), Yes("it_broke_off", one.Broke), Yes("the_program_was_stopped", one.Stopped))
	}
	for _, name := range result.Light {
		r.log.Say("the load was less than that of R1 in an hour that counts, or nobody knows it", Name("measure", Word(name)))
	}
	for _, route := range slices.Sorted(maps.Keys(result.Unsent)) {
		r.log.Say("the load leaves this route out in an hour that counts", Name("route", Word(route)), Yes("a_person_has_confirmed_it", result.Unsent[route] != ""))
	}
	for _, name := range slices.Sorted(maps.Keys(result.Aside)) {
		for _, pair := range result.Aside[name] {
			if pair.dearer() {
				r.log.pair("a statement that the sums leave out is new or got dearer", Word(name), pair)
			}
		}
	}
	for _, name := range result.AsideWithin {
		r.log.Say("no request of the hour asked for it, and what the sums leave out is within the rule for requests alone", Name("of", Word(name)))
	}
	for _, name := range result.Late {
		r.log.Say("a load was not ready in time and got a second try", Name("hour", Word(name)))
	}
	r.log.Say(processorsLater, Name("head", Word(r.head())), Name("original_half", r.originalHalf()))
	r.log.Say("part 2 is judged by the numbers of this program", Name("processors", "not judged yet: each clone's file comes when the clone is gone"), Yes("pass", result.PartTwoPassed), Count("broken_hours", len(result.Broke)), Count("hours_left", r.allowed()-r.used()))
}

// Used is the time that PostgreSQL's own processes used in an hour, in seconds and as so many of the
// fixed calculation: the two halves can run on two machines.
type Used struct {
	Seconds float64 `json:"seconds"`
	Fixed   float64 `json:"fixed_calculations"`
}

func workedIn(hours []Hour) (used Used, known bool) {
	var seconds, fixed []float64
	for _, hour := range hours {
		if hour.Worked == nil || hour.Fixed == nil || min(hour.Fixed[0], hour.Fixed[1]) <= 0 {
			return Used{}, false
		}
		seconds, fixed = append(seconds, *hour.Worked), append(fixed, 2000**hour.Worked/(hour.Fixed[0]+hour.Fixed[1]))
	}
	return Used{Median(seconds), Median(fixed)}, len(hours) > 0
}

func (r *run) originalHalf() Word {
	if r.first().counts() {
		return firstHalf
	}
	return secondHalf
}

func (r *run) sayEnd(h *Half) {
	result := h.Result
	result.Unfilled = h.Unfilled
	for _, build := range slices.Sorted(maps.Keys(result.Answers)) {
		one := result.Answers[build]
		r.log.Say("the answers that sessions get from a build", Name("build", Word(build)), Count("sessions", one.Sessions), Count("rows", one.Rows), Count("sessions_with_fewer", one.Fewer))
	}
	for _, subject := range result.Uncompared {
		r.log.Say("no item of a list or a write was compared", Name("subject", Word(subject)))
	}
	for _, subject := range slices.Sorted(maps.Keys(result.Without)) {
		r.log.Say("a list has no comparison, which is no fault of a build and no pass", Name("subject", Word(subject)), Name("why", result.Without[subject]))
	}
	for _, subject := range slices.Sorted(maps.Keys(result.Smaller)) {
		met := result.Smaller[subject]
		r.log.Say("a write met a smaller place than the largest", Name("subject", Word(subject)), Count("rows", float64(met.Rows)), Count("largest_rows", float64(met.Largest)))
	}
	for _, build := range slices.Sorted(maps.Keys(h.Waits)) {
		if h.Waits[build].Unknown {
			r.log.Say("nobody knows how long a write waited beside this rollout, since it broke off", Name("build", Word(build)))
		}
	}
	for _, build := range slices.Sorted(maps.Keys(result.Unfilled)) {
		r.log.Say("nobody filled these steps of the stored keys, which this build opened", Name("build", Word(build)), Name("steps", Word(strings.Join(result.Unfilled[build], " "))))
	}
	r.log.Say("the second half is measured", Yes("part_two_passed", result.PartTwoPassed), Name("part_three", Word(result.PartThree)),
		Yes("part_three_passed", result.PartThreePassed), Name("control", Word(result.Control)), Yes("control_passed", result.ControlPassed), Count("hours", result.Hours),
		Count("runs", result.Runs), Count("exit", result.Exit), Name("verdict", result.Verdict), Name("not_passed", Word(strings.Join(result.NotPassed, "; "))), Name("processors", "not judged by this call"))
}

func usedIndexes(indexes []string, hours []Hour, items []Item) (used []string) {
	for _, index := range indexes {
		inPlan := slices.ContainsFunc(items, func(item Item) bool {
			for _, plan := range item.Plans {
				if plan.Uses(index) {
					return true
				}
			}
			return false
		})
		for _, hour := range hours {
			inPlan = inPlan || slices.Contains(hour.Indexes, index)
		}
		if inPlan {
			used = append(used, index)
		}
	}
	return used
}
