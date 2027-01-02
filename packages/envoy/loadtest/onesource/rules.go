package onesource

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	tenth        = 0.1
	pagesMargin  = 10.0
	medianMargin = 5.0
)

// Number is one measured number with the limit that it has to keep: a p95 or a p99 in milliseconds,
// or the load of a background pass as a share of the database's processors. Nobody judges one that is
// Beside: it stands beside the number of its family.
type Number struct {
	Name     string  `json:"name"`
	Subject  string  `json:"subject"`
	Limit    float64 `json:"limit"`
	Value    float64 `json:"value"`
	Requests int64   `json:"requests,omitempty"`
	Beside   bool    `json:"beside,omitempty"`
}

// Missed says whether the number is over its limit.
func (n Number) Missed() bool { return n.Value > n.Limit }

// Use is what pg_stat_statements gained for one statement, with the waits for a lock from samples.
type Use struct {
	Calls  float64 `json:"calls"`
	ExecMs float64 `json:"exec_ms"`
	ReadMs float64 `json:"read_ms"`
	LockMs float64 `json:"lock_ms"`
	Pages  float64 `json:"pages"`
}

func (u Use) plus(v Use) Use {
	return Use{u.Calls + v.Calls, u.ExecMs + v.ExecMs, u.ReadMs + v.ReadMs, u.LockMs + v.LockMs, u.Pages + v.Pages}
}

func (u Use) pagesEach() float64 { return u.Pages / u.Calls }

func (u Use) times(many float64) Use {
	return Use{u.Calls * many, u.ExecMs * many, u.ReadMs * many, u.LockMs * many, u.Pages * many}
}

func (u Use) work() float64 {
	if u.ReadMs > atOnce*u.ExecMs {
		return max(0, u.ExecMs-u.LockMs)
	}
	return max(0, u.ExecMs-u.ReadMs-u.LockMs)
}

func (u Use) workEach() float64 { return u.work() / u.Calls }

const atOnce = 1.01

// Statement is what an hour of load saw of one statement of a list or a write.
type Statement struct {
	Use   Use      `json:"use"`
	Plans []string `json:"plans"`
}

// Hour is one hour of the load.
type Hour struct {
	Build      string                          `json:"build"`
	From       time.Time                       `json:"from"`
	To         time.Time                       `json:"to"`
	Numbers    []Number                        `json:"numbers"`
	Statements map[string]map[string]Statement `json:"statements"`
	Every      map[string]Statement            `json:"every,omitempty"`
	Middle     map[string]float64              `json:"middle_ms,omitempty"`
	Shares     map[string]float64              `json:"pass_shares,omitempty"`
	Unshared   []string                        `json:"passes_without_a_share,omitempty"`
	Fives      map[string][]float64            `json:"fives,omitempty"`
	Unread     []string                        `json:"unread,omitempty"`
	Ungated    []Ungated                       `json:"ungated,omitempty"`
	LeftOut    []string                        `json:"routes_that_the_load_leaves_out,omitempty"`
	Errors     []Number                        `json:"errors,omitempty"`
	Failures   map[string]int64                `json:"failures,omitempty"`
	Light      []string                        `json:"less_than_the_load_of_r1,omitempty"`
	Forgot     []string                        `json:"forgotten_statements,omitempty"`
	Indexes    []string                        `json:"indexes,omitempty"`
	Broken     string                          `json:"broken,omitempty"`

	Requests  map[string]Taken  `json:"requests,omitempty"`
	Families  map[string]string `json:"families,omitempty"`
	Sent      int64             `json:"sent,omitempty"`
	Asked     map[string]int64  `json:"asked,omitempty"`
	FromReady float64           `json:"hours_from_ready,omitempty"`
	Worked    *float64          `json:"worked_seconds,omitempty"`
	Recounts  float64           `json:"search_recounts,omitempty"`
	Fixed     *[2]float64       `json:"fixed_ms,omitempty"`
	Readied   float64           `json:"load_ready_seconds,omitempty"`
	Late      bool              `json:"load_not_ready,omitempty"`

	clone string
	holes bool
	old   []string
}

// Missed are the numbers of the hour that are over their limits.
func (h Hour) Missed() []Number {
	var over []Number
	for _, n := range h.Numbers {
		if n.Missed() {
			over = append(over, n)
		}
	}
	return over
}

func (h Hour) value(name string) (float64, bool) {
	for _, n := range h.Numbers {
		if n.Name == name {
			return n.Value, true
		}
	}
	return 0, false
}

// Verdict is how one number of part 2 was judged. One that is Beside counts for nothing by itself.
type Verdict struct {
	Number   string  `json:"number"`
	Pass     bool    `json:"pass"`
	Open     bool    `json:"open,omitempty"`
	Beside   bool    `json:"beside,omitempty"`
	Timed    bool    `json:"by_time,omitempty"`
	By       Word    `json:"by"`
	Limit    float64 `json:"limit"`
	Head     float64 `json:"head"`
	Original float64 `json:"original,omitempty"`

	Why       Word             `json:"why,omitempty"`
	Confirmed string           `json:"confirmed,omitempty"`
	Failures  map[string]int64 `json:"failures_of_the_head,omitempty"`
	Before    map[string]int64 `json:"failures_of_the_original,omitempty"`

	IncompleteHours int       `json:"incomplete_hours,omitempty"`
	Requests        []Request `json:"requests,omitempty"`

	SentOriginal int64 `json:"sent_original,omitempty"`
	SentHead     int64 `json:"sent_head,omitempty"`
}

const (
	byLimit        Word = "the median of the three runs against its limit"
	byRequest      Word = "the original build misses this limit, so what the statements of one request take together"
	byProcessors   Word = "the original build misses this limit, so the head against a tenth over the original build's"
	byErrorsBefore Word = "both builds miss this limit, and nothing allows that: a person decides by the two shares and the kinds of errors"
	byNothing      Word = "not each of the three runs gives a value for it"
	byNobody       Word = "no run measured it"
	byNobodyYet    Word = "the original build misses this limit, and the program cannot send nine tenths of its requests alone: a person decides by the statements that got dearer"
	byUncounted    Word = "the original build misses this limit, and nobody knows what each statement of the head's request takes: a person decides"
	byNoStatement  Word = "the original build misses this limit, and no statement is known for it"
	byAside        Word = "the original build misses this limit, and a statement that the sums leave out got dearer by over a tenth: a person decides"
	byAlone        Word = "no run is held to this limit, so what the statements of one request take together where it runs alone"
	byNobodySends  Word = "no run is held to this limit, and the program cannot send nine tenths of its requests alone: a person decides"
	byOverBesides  Word = "no run is held to this limit, and the head is over it where the original build is not: a person decides"
	bySingle       Word = "no load sends it, so what each build takes for it where it runs alone"
	byConfirmed    Word = "no run can judge it, and a person has confirmed before that it touches no table of ours"
	fiveMinutes         = 5
	countedRuns         = 3
)

// JudgeRuns judges the head by the median of its three runs. Each number has to keep its limit, and
// where the original build's median misses that limit too, one request of the head may take at most a
// tenth more of the database than one of the original build. So may one of a family or a route that an
// hour does not hold to its limit, because no request of it came or another service was not the real one.
// Where the program can send less than nine tenths of its requests alone, a person decides, since many
// cheap calls can hide a dear one. Confirmed gives for a family or a route the place where a person has
// said before that it touches no table of ours.
func JudgeRuns(original, head []Hour, confirmed map[string]string) []Verdict {
	out := unmeasured(slices.Concat(original, head))
	loose := ungatedIn(slices.Concat(head, original))
	for _, n := range everyNumber(slices.Concat(head, original)) {
		if slices.ContainsFunc(loose, func(one Ungated) bool { return one.Name == n.Name }) {
			continue
		}
		before, known := middleOf(original, n.Name)
		after, measured := middleOf(head, n.Name)
		v := Verdict{Number: n.Name, Limit: n.Limit, Original: before, Head: after, By: byNothing, Beside: n.Beside, Timed: true, SentOriginal: sentFor(original, n.Name), SentHead: sentFor(head, n.Name)}
		switch {
		case measured && after <= n.Limit:
			v.By, v.Pass = byLimit, true
		case !measured || !known:
		case before <= n.Limit:
			v.By = byLimit
		default:
			v = v.by(byRequest, requestsOf(original, head, n.Subject, confirmed)).confirmed(confirmed[n.Subject])
		}
		out = append(out, v)
	}
	for _, one := range loose {
		out = append(out, ofUngated(original, head, one, confirmed).confirmed(confirmed[one.Subject]))
	}
	return out
}

func (v Verdict) by(rule Word, requests []Request) Verdict {
	v.By, v.Requests = rule, requests
	v.Pass = len(requests) > 0 && !slices.ContainsFunc(requests, func(r Request) bool { return !r.Pass })
	switch last := len(requests) - 1; {
	case last < 0:
		v.By = byNoStatement
	case requests[last].Of == wholeDatabase:
		v.By, v.Pass, v.Open = byNobodyYet, false, true
	case !v.Pass && requests[last].Uncounted:
		v.By, v.Open = byUncounted, true
	case v.Pass && slices.ContainsFunc(requests, Request.dearerAside):
		v.By, v.Pass, v.Open = byAside, false, true
	}
	return v
}

func (v Verdict) confirmed(where string) Verdict {
	dearer := slices.ContainsFunc(v.Requests, func(r Request) bool { return !r.Pass && r.Of != wholeDatabase })
	if where != "" && (v.By == byNobodySends || v.By == byNobodyYet) && !dearer {
		v.By, v.Pass, v.Open, v.Confirmed = byConfirmed, true, false, where
	}
	return v
}

func ungatedIn(hours []Hour) (all []Ungated) {
	for _, hour := range hours {
		for _, one := range hour.Ungated {
			if !slices.ContainsFunc(all, func(other Ungated) bool { return other.Name == one.Name }) {
				all = append(all, one)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b Ungated) int { return cmp.Compare(a.Name, b.Name) })
	return all
}

func ofUngated(original, head []Hour, one Ungated, confirmed map[string]string) Verdict {
	before, after := anyOf(original, one.Name), anyOf(head, one.Name)
	v := Verdict{Number: one.Name, Limit: one.Limit, Original: Median(before), Head: Median(after), By: byNobodySends, Why: one.Why, Open: true, Timed: true}
	if len(original) == 0 || len(head) == 0 {
		return v
	}
	request, known := requestOf(original, head, one.Subject, confirmed)
	if !known {
		return v
	}
	if one.unasked() {
		request = request.ranAlone()
	}
	v.Open = false
	switch v = v.by(byAlone, []Request{request}); {
	case !v.Pass:
	case request.Share+atRounding < nearlyAll:
		v.By, v.Pass, v.Open = byNobodySends, false, true
	case one.Limit > 0 && v.Head > one.Limit && v.Original <= one.Limit:
		v.By, v.Pass, v.Open = byOverBesides, false, true
	}
	return v
}

func anyOf(hours []Hour, name string) (values []float64) {
	for _, hour := range hours {
		if value, known := hour.value(name); known {
			values = append(values, value)
		}
		for _, one := range hour.Ungated {
			if one.Name == name && one.Value != nil {
				values = append(values, *one.Value)
			}
		}
	}
	return values
}

func sentFor(hours []Hour, number string) (sent int64) {
	for _, hour := range hours {
		for _, n := range hour.Numbers {
			if n.Name == number {
				sent += n.Requests
			}
		}
	}
	return sent
}

func judged(verdicts []Verdict) []Verdict {
	return slices.DeleteFunc(slices.Clone(verdicts), func(v Verdict) bool { return v.Beside })
}

func passed(verdicts []Verdict) bool {
	return !slices.ContainsFunc(judged(verdicts), func(v Verdict) bool { return !v.Pass })
}

func failed(verdicts []Verdict) bool {
	return slices.ContainsFunc(judged(verdicts), func(v Verdict) bool { return !v.Pass && !v.Open && v.By != byNothing && v.By != byNobody })
}

func limited(log *Log, hours []Hour, no bool) []Hour {
	if !no {
		return hours
	}
	log.Say("each limit counts as 0, so the rule for one request decides every number", Count("hours", len(hours)))
	hours = slices.Clone(hours)
	for i, hour := range hours {
		hours[i].Numbers = slices.Clone(hour.Numbers)
		for n := range hours[i].Numbers {
			hours[i].Numbers[n].Limit = 0
		}
	}
	return hours
}

// JudgeStored judges hours that are stored already, those of one build against those of another.
func JudgeStored(log *Log, original, head []Hour, noLimits bool) error {
	speeds := log.speeds(partTwoIs, fastestIn(original), fastestIn(head))
	verdicts := bySpeed(append(JudgeRuns(limited(log, original, noLimits), limited(log, head, noLimits), nil), JudgeErrors(original, head)...), speedOf(speeds[0], speeds[1]))
	log.verdicts(verdicts)
	whole := len(original) == countedRuns && len(head) == countedRuns && len(judged(verdicts)) > 0
	log.Say("the stored hours are judged", Yes("pass", whole && passed(verdicts)), Name("it_is", "no verdict of part 2, whose hours that broke off nobody looks at here"), Count("hours_of_the_original", len(original)), Count("hours_of_the_head", len(head)), Count("numbers", len(judged(verdicts))))
	switch {
	case failed(verdicts):
		return Unmet{PartFailed, "a number is slower than that of the original build"}
	case !whole || !passed(verdicts):
		return Unmet{NotJudged, "a number was not measured, or a person has to decide it"}
	}
	return nil
}

func unmeasured(hours []Hour) (out []Verdict) {
	measured := everyNumber(hours)
	for _, hour := range hours {
		for _, name := range hour.Unread {
			if !slices.ContainsFunc(measured, func(n Number) bool { return n.Name == name }) && !slices.ContainsFunc(out, func(v Verdict) bool { return v.Number == name }) {
				out = append(out, Verdict{Number: name, By: byNobody})
			}
		}
	}
	return out
}

// JudgeErrors judges the share of errors of each family, of each route that counts alone and of all routes. Where the original build is
// over the limit itself and the head too, a person decides.
func JudgeErrors(original, head []Hour) (out []Verdict) {
	failuresBefore, failures := failuresIn(original), failuresIn(head)
	original, head = ofErrors(original), ofErrors(head)
	for _, n := range everyNumber(slices.Concat(head, original)) {
		before, known := middleOf(original, n.Name)
		after, measured := middleOf(head, n.Name)
		v := Verdict{Number: n.Name, Limit: n.Limit, Original: before, Head: after, By: byNothing}
		switch {
		case measured && (after <= n.Limit || known && before <= n.Limit):
			v.By, v.Pass = byLimit, after <= n.Limit
		case measured && known:
			v.By, v.Open, v.Before, v.Failures = byErrorsBefore, true, failuresBefore, failures
		}
		out = append(out, v)
	}
	return out
}

func failuresIn(hours []Hour) map[string]int64 {
	all := map[string]int64{}
	for _, hour := range hours {
		for kind, many := range hour.Failures {
			all[kind] += many
		}
	}
	return all
}

func ofErrors(hours []Hour) (out []Hour) {
	for _, hour := range hours {
		out = append(out, Hour{Numbers: hour.Errors, Broken: hour.Broken})
	}
	return out
}

func samePlans(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

func everyNumber(hours []Hour) []Number {
	var all []Number
	for _, hour := range hours {
		for _, n := range hour.Numbers {
			if !slices.ContainsFunc(all, func(one Number) bool { return one.Name == n.Name }) {
				all = append(all, n)
			}
		}
	}
	return all
}

func middleOf(hours []Hour, name string) (median float64, whole bool) {
	var values []float64
	for _, hour := range hours {
		if value, known := hour.value(name); known && hour.Broken == "" {
			values = append(values, value)
		}
	}
	return Median(values), len(values) == countedRuns
}

// Over is a limit that a build missed while it warmed the memory, which nobody judges.
type Over struct {
	Number  string  `json:"number"`
	Value   float64 `json:"value"`
	Limit   float64 `json:"limit"`
	Minutes int     `json:"minutes"`
}

func overIn(warm Hour) (out []Over) {
	for _, n := range warm.Missed() {
		over := Over{Number: n.Name, Value: n.Value, Limit: n.Limit}
		for _, value := range warm.Fives[n.Name] {
			if value > n.Limit {
				over.Minutes += fiveMinutes
			}
		}
		out = append(out, over)
	}
	return out
}

func mediansOf(hours []Hour, of func(Hour) map[string]float64) map[string]float64 {
	each := map[string][]float64{}
	for _, hour := range hours {
		if hour.Broken != "" {
			continue
		}
		for name, value := range of(hour) {
			each[name] = append(each[name], value)
		}
	}
	medians := map[string]float64{}
	for name, all := range each {
		medians[name] = Median(all)
	}
	return medians
}

func unsharedIn(hours []Hour, shares map[string]float64) (out []string) {
	for _, hour := range hours {
		for _, pass := range hour.Unshared {
			if _, known := shares[pass]; !known && !slices.Contains(out, pass) {
				out = append(out, pass)
			}
		}
	}
	return out
}

// Median is the middle of the values, and the mean of the two middle ones of an even number.
func Median(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Sorted(slices.Values(values))
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

// Met is the size of the place that a write met, where it is clearly smaller than the largest one, and the
// size of that one: the comments and questions of an issue or a document.
type Met struct {
	Rows    int64 `json:"rows"`
	Largest int64 `json:"largest"`
}

// Item is one list or write alone, for one of its items. None says why nobody can compare the list, which
// then has no other item and no measurement. More is how many of its runs belong to the rounds that it got
// because an earlier pass named it. Sets is what its rounds found with each kept set of statistics. Otherwise is
// for each statement the plan that it would run with the statistics of the clone's start, where that is another
// one; without it, nobody asked. Stands are the issues on which a write ran, as they were before its first run.
type Item struct {
	Subject string          `json:"subject"`
	Item    string          `json:"item"`
	Largest bool            `json:"largest,omitempty"`
	Write   bool            `json:"write,omitempty"`
	Stands  []Stand         `json:"stands,omitempty"`
	Smaller *Met            `json:"smaller,omitempty"`
	Runs    int             `json:"runs"`
	Rows    int64           `json:"rows"`
	Pages   float64         `json:"pages"`
	Median  float64         `json:"median_ms"`
	Request float64         `json:"request_ms"`
	Limit   float64         `json:"limit_ms"`
	Planned int             `json:"planned,omitempty"`
	Plans   map[string]Plan `json:"plans,omitempty"`
	Takes   *Taken          `json:"takes,omitempty"`
	None    Word            `json:"none,omitempty"`
	Rounds  []Round         `json:"rounds,omitempty"`
	More    int             `json:"more_runs,omitempty"`
	Sets    map[int]Item    `json:"sets,omitempty"`
	IDs     []string        `json:"ids"`
	ToldAt  *time.Time      `json:"told_at,omitempty"`
	Aged    *int64          `json:"rows_by_their_age,omitempty"`

	Otherwise map[string]string `json:"with_the_statistics_of_the_start"`
}

func (i Item) rows() int64 {
	if i.Aged != nil {
		return *i.Aged
	}
	return i.Rows
}

func (i Item) each() map[string]Sends {
	each := map[string]Sends{}
	shape := func(id string) []string {
		if plan, known := i.Plans[id]; known {
			return []string{plan.Shape()}
		}
		return nil
	}
	if i.Takes != nil {
		for id, calls := range i.Takes.Calls {
			cost := i.Takes.Alone[id]
			each[id] = Sends{Calls: calls, Pages: cost.Pages, WorkMs: cost.WorkMs, Plans: shape(id)}
		}
		return each
	}
	for id, plan := range i.Plans {
		each[id] = Sends{Calls: 1, Pages: plan.Pages(), WorkMs: plan.ExecutionMs, Plans: shape(id)}
	}
	return each
}

func (i Item) beside(other Item) Item {
	if i.Takes == nil || other.Takes == nil {
		return i
	}
	taken := i.Takes.with(*other.Takes)
	i.Takes, i.Pages, i.Median = &taken, taken.pages(), taken.work()
	return i
}

func grown(before, after Item, by func(Sends) float64) (most Grown) {
	was, is := before.each(), after.each()
	var grew float64
	for _, id := range slices.Sorted(maps.Keys(is)) {
		if more := by(is[id]) - by(was[id]); most.ID == "" || more > grew {
			one, there := was[id]
			other := is[id]
			if len(one.Plans) == 0 || len(other.Plans) == 0 {
				one.Plans, other.Plans = nil, nil
			}
			grew = more
			most = Grown{ID: id, Why: differ(one, other, there, true)}
			most.Before, most.WorkBefore = one.takes()
			most.After, most.WorkAfter = other.takes()
			if !samePlans(one.Plans, other.Plans) {
				most.PlanBefore, most.PlanAfter = strings.Join(one.Plans, "; "), strings.Join(other.Plans, "; ")
			}
		}
	}
	return most
}

// Grown is the statement of an item that grew the most: what its calls of one request read and take together.
type Grown struct {
	ID         string  `json:"id"`
	Why        Word    `json:"why,omitempty"`
	Before     float64 `json:"before"`
	After      float64 `json:"after"`
	WorkBefore float64 `json:"work_before_ms"`
	WorkAfter  float64 `json:"work_after_ms"`
	PlanBefore string  `json:"plan_before,omitempty"`
	PlanAfter  string  `json:"plan_after,omitempty"`
}

// Loss is an item that is slower or reads more with the later build.
type Loss struct {
	Subject       string   `json:"subject"`
	Item          string   `json:"item"`
	Why           Word     `json:"why"`
	Set           int      `json:"set,omitempty"`
	Before        float64  `json:"before"`
	After         float64  `json:"after"`
	MedianBefore  float64  `json:"median_before_ms"`
	MedianAfter   float64  `json:"median_after_ms"`
	RequestBefore float64  `json:"request_before_ms"`
	RequestAfter  float64  `json:"request_after_ms"`
	Most          Grown    `json:"grew_the_most"`
	Within        []Deeper `json:"grew_within,omitempty"`
	RoundsBefore  []Round  `json:"rounds_before,omitempty"`
	RoundsAfter   []Round  `json:"rounds_after,omitempty"`
}

// Deeper is a statement within those of a write, as in a trigger, that reads more for one request.
type Deeper struct {
	ID     string  `json:"id"`
	Said   Word    `json:"said,omitempty"`
	Before float64 `json:"before"`
	After  float64 `json:"after"`
}

const deeperNamed = 5

func deeper(before, after Item) (all []Deeper) {
	if before.Takes == nil || after.Takes == nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(after.Takes.Within)) {
		if was, is := before.Takes.Within[id], after.Takes.Within[id]; is.Pages > was.Pages+pagesMargin {
			all = append(all, Deeper{id, is.Said, was.Pages, is.Pages})
		}
	}
	slices.SortStableFunc(all, func(a, b Deeper) int { return cmp.Compare(b.After-b.Before, a.After-a.Before) })
	return all[:min(len(all), deeperNamed)]
}

// Comparison is what a later pass is beside an earlier one. Longer are the writes whose request takes clearly
// longer while its statements do not, which a person has to explain.
type Comparison struct {
	Losses, Longer, LeftOut []Loss
	Compared                int
}

func (c Comparison) and(more Comparison) Comparison {
	return Comparison{slices.Concat(c.Losses, more.Losses), slices.Concat(c.Longer, more.Longer), slices.Concat(c.LeftOut, more.LeftOut), c.Compared + more.Compared}
}

func longerThan(before, after float64) bool {
	return after > (1+tenth)*before && after > before+medianMargin
}

const (
	morePages Word = "it reads over a tenth and over ten pages more"
	longer    Word = "its median is over a tenth and over 5 ms longer"
	outside   Word = "its request is over a tenth and over 5 ms longer, and its statements are not: no statement shows the cause, such as a wait or a trigger that only calculates"
	missing   Word = "one of the two builds has no result for it"
	otherRows Word = "the two builds return another number of rows for it"
	otherRuns Word = "the two builds ran it another number of times"
	otherPlan Word = "one of the two builds writes where the other one reads, and nobody measured that write"
)

// Compare gives each item that reads over a tenth and over ten pages more with the later build, or
// does so with any one of the kept sets of statistics where both builds ran with them, or whose median is over a tenth and over 5 ms longer. An item for which the two builds return another
// number of rows is no comparison: it is left out, for somebody to say why. A statement that counts for a
// write in one of the two counts in both.
func Compare(before, after []Item) (found Comparison) {
	type key struct{ subject, item string }
	later := map[key]Item{}
	for _, item := range after {
		later[key{item.Subject, item.Item}] = item
	}
	known := map[key]bool{}
	for _, item := range before {
		known[key{item.Subject, item.Item}] = true
	}
	before = slices.Clone(before)
	for _, item := range after {
		if !known[key{item.Subject, item.Item}] {
			before = append(before, Item{Subject: item.Subject, Item: item.Item})
		}
	}
	for _, b := range before {
		a := later[key{b.Subject, b.Item}]
		b, a = b.beside(a), a.beside(b)
		pages := func(s Sends) float64 { pages, _ := s.takes(); return pages }
		loss := Loss{
			Subject: b.Subject, Item: b.Item, Before: b.Pages, After: a.Pages, MedianBefore: b.Median, MedianAfter: a.Median, RequestBefore: b.Request, RequestAfter: a.Request,
			Most: grown(b, a, pages), Within: deeper(b, a), RoundsBefore: b.Rounds, RoundsAfter: a.Rounds,
		}
		if a.Runs > 0 && b.Runs > 0 {
			switch {
			case a.Rows != b.Rows:
				loss.Why = otherRows
			case a.Runs-a.More != b.Runs-b.More:
				loss.Why = otherRuns
			case a.Planned != b.Planned:
				loss.Why = otherPlan
			}
			if loss.Why != "" {
				found.LeftOut = append(found.LeftOut, loss)
				continue
			}
		}
		found.Compared++
		switch {
		case a.Runs == 0 || b.Runs == 0:
			loss.Why = missing
		case readsMore(&loss, b, a, pages):
		case longerThan(b.Median, a.Median):
			loss.Why, loss.Most = longer, grown(b, a, func(s Sends) float64 { _, work := s.takes(); return work })
		case a.Write && longerThan(b.Request, a.Request):
			loss.Why = outside
			found.Longer = append(found.Longer, loss)
			continue
		default:
			continue
		}
		found.Losses = append(found.Losses, loss)
	}
	return found
}

// JudgeSingles judges each request that no load sends by its own numbers, as Compare does, so that no family hides
// one. Where the builds cannot be compared, a person decides.
func JudgeSingles(before, after []Item) (out []Verdict) {
	for _, write := range Writes() {
		others := func(item Item) bool { return item.Subject != string(write.Name) }
		was, is := slices.DeleteFunc(slices.Clone(before), others), slices.DeleteFunc(slices.Clone(after), others)
		if write.Alone == "" || len(was)+len(is) == 0 {
			continue
		}
		one := Request{Of: write.Name, Pass: true}
		for _, item := range was {
			one.PagesOriginal, one.WorkOriginalMs, one.RequestOriginalMs = item.Pages, item.Median, item.Request
		}
		for _, item := range is {
			one.PagesHead, one.WorkHeadMs, one.RequestHeadMs = item.Pages, item.Median, item.Request
		}
		v := Verdict{Number: string(write.Name) + ", alone", By: bySingle, Pass: true, Timed: true, Original: one.RequestOriginalMs, Head: one.RequestHeadMs}
		found := Compare(was, is)
		for _, loss := range slices.Concat(found.Losses, found.Longer, found.LeftOut) {
			one.Pass, one.PagesOriginal, one.PagesHead = false, loss.Before, loss.After
			v.Pass, v.Why, v.Timed, v.Open = false, loss.Why, loss.Why != morePages, loss.Why == missing || len(found.LeftOut) > 0
		}
		v.Requests = []Request{one}
		out = append(out, v)
	}
	return out
}

func readsMore(loss *Loss, before, after Item, pages func(Sends) float64) (more bool) {
	if len(before.Sets) == 0 || len(after.Sets) == 0 {
		loss.Why = morePages
		return morePagesThan(before, after)
	}
	for _, set := range slices.Sorted(maps.Keys(after.Sets)) {
		was, both := before.Sets[set]
		is := after.Sets[set]
		if was, is = was.beside(is), is.beside(was); both && morePagesThan(was, is) && (!more || is.Pages-was.Pages > loss.After-loss.Before) {
			loss.Why, loss.Set, loss.Before, loss.After, loss.Most, more = morePages, set, was.Pages, is.Pages, grown(was, is, pages), true
			loss.Within = deeper(was, is)
		}
	}
	return more
}

func morePagesThan(before, after Item) bool {
	return overPages(before.Pages, after.Pages)
}

func overPages(before, after float64) bool {
	return after > (1+tenth)*before && after > before+pagesMargin
}

func uncompared(all, kept []Item, left []Loss) (out []string) {
	type key struct{ subject, item string }
	compared := map[key]bool{}
	for _, item := range kept {
		compared[key{item.Subject, item.Item}] = true
	}
	for _, one := range left {
		compared[key{one.Subject, one.Item}] = false
	}
	had, lost, largest := map[string]int{}, map[string]int{}, map[string]bool{}
	for _, item := range all {
		had[item.Subject]++
		if !compared[key{item.Subject, item.Item}] {
			lost[item.Subject]++
			largest[item.Subject] = largest[item.Subject] || item.Largest
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(had)) {
		if largest[subject] || 2*lost[subject] > had[subject] {
			out = append(out, subject)
		}
	}
	return out
}

// Fewer are the lists that return over a tenth fewer rows on the second clone than in the first
// half, summed over the same items. A list without such an item is one of them, so with no first half
// each list is. A write returns no rows, so it never is.
func Fewer(first, second []Item) []string {
	then, now, both := map[string]int64{}, map[string]int64{}, map[string]bool{}
	items := map[[2]string]bool{}
	for _, item := range first {
		items[[2]string{item.Subject, item.Item}] = true
	}
	subjects := map[string]bool{}
	for _, item := range second {
		if item.Write {
			continue
		}
		subjects[item.Subject] = true
		if items[[2]string{item.Subject, item.Item}] {
			both[item.Subject] = true
			now[item.Subject] += item.rows()
		}
	}
	for _, item := range first {
		then[item.Subject] += item.rows()
	}
	var out []string
	for _, subject := range slices.SortedFunc(maps.Keys(subjects), cmp.Compare) {
		if !both[subject] || float64(now[subject]) < (1-tenth)*float64(then[subject]) {
			out = append(out, subject)
		}
	}
	return out
}
