package onesource

import (
	"cmp"
	"maps"
	"slices"
	"time"
)

const (
	tenth        = 0.1
	pagesMargin  = 10.0
	medianMargin = 5.0
)

// Number is one measured number with the limit that it has to keep: a p95 or a p99 in milliseconds,
// or the load of a background pass as a share of the database's processors.
type Number struct {
	Name     string  `json:"name"`
	Subject  string  `json:"subject"`
	Limit    float64 `json:"limit"`
	Value    float64 `json:"value"`
	Requests int64   `json:"requests,omitempty"`
}

// Missed says whether the number is over its limit.
func (n Number) Missed() bool { return n.Value > n.Limit }

// Narrow says whether the number keeps its limit by less than a tenth.
func (n Number) Narrow() bool { return !n.Missed() && n.Value > (1-tenth)*n.Limit }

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

func (u Use) workEach() float64 { return (u.ExecMs - u.ReadMs - u.LockMs) / u.Calls }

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
	Middle     map[string]float64              `json:"middle_ms,omitempty"`
	Shares     map[string]float64              `json:"pass_shares,omitempty"`
	Unshared   []string                        `json:"passes_without_a_share,omitempty"`
	Fives      map[string][]float64            `json:"fives,omitempty"`
	Families   map[string]string               `json:"families,omitempty"`
	Unread     []string                        `json:"unread,omitempty"`
	Errors     []Number                        `json:"errors,omitempty"`
	Indexes    []string                        `json:"indexes,omitempty"`
	Broken     string                          `json:"broken,omitempty"`

	clone   string
	holes   bool
	near    map[string]float64
	judged  Word
	changed bool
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

// Verdict is how one number of part 2 was judged.
type Verdict struct {
	Number               string  `json:"number"`
	Pass                 bool    `json:"pass"`
	By                   Word    `json:"by"`
	Limit                float64 `json:"limit"`
	Head                 float64 `json:"head"`
	Original             float64 `json:"original,omitempty"`
	Spread               float64 `json:"spread,omitempty"`
	First                Word    `json:"first,omitempty"`
	OriginalFirstMinutes int     `json:"original_first_minutes,omitempty"`
	IncompleteHours      int     `json:"incomplete_hours,omitempty"`
	FirstIncomplete      bool    `json:"first_incomplete,omitempty"`
}

const (
	byOneHour      Word = "one hour, within its limit"
	byLaterHours   Word = "the median of the later hours against its limit"
	byLastThree    Word = "a plan changed between the hours, so the median of the last three alone"
	byOriginal     Word = "the original build misses this limit, so the median of the later hours against the original build's"
	byErrors       Word = "the median of the hours against its limit"
	byErrorsBefore Word = "the original build misses this limit, so the median of the hours against a tenth over the original build's"
	byNothing      Word = "an hour gives no value for it"
	byNobody       Word = "no hour measured it"
	firstCold      Word = "the first hour was too long and only the reads from disk and the waits for locks differ"
	firstPlan      Word = "the first hour was too long and ran another plan than a later one"
	firstPages     Word = "the first hour was too long and read over a tenth more pages for each call"
	firstWork      Word = "the first hour was too long and worked over a tenth longer for each call"
	firstUnproven  Word = "the first hour was too long and no statement is known for it"
	fiveMinutes         = 5
	lastHours           = 3
)

// JudgeShort judges the head on the short course, on which the original build kept every limit: by
// its one hour, or, where that misses a limit, every number by the median of the hours after it.
// A number that the original build's hour gives, or that nobody could read in it, and that no hour of
// the head gives fails too.
func JudgeShort(original Hour, hours []Hour) []Verdict {
	var out []Verdict
	first, later := hours[0], hours[1:]
	for _, n := range everyNumber(hours, original.Numbers) {
		value, known := first.value(n.Name)
		if len(later) > 0 {
			value, known = first.nearly(n.Name)
		}
		if n.Value = value; !known {
			out = append(out, Verdict{Number: n.Name, Limit: n.Limit, By: byNothing})
			continue
		}
		v := Verdict{Number: n.Name, Limit: n.Limit, Head: n.Value, By: byOneHour, Pass: !n.Missed()}
		if len(later) > 0 {
			v = v.withMiddle(byLaterHours, middleOf(later, n.Name, true), func(value float64) bool { return value > n.Limit })
			v = v.withFirst(n, n.Missed(), first, later)
		}
		out = append(out, v)
	}
	return append(out, unmeasured(append(slices.Clone(hours), original))...)
}

func unmeasured(hours []Hour) (out []Verdict) {
	measured := everyNumber(hours, nil)
	for _, hour := range hours {
		for _, name := range hour.Unread {
			if !slices.ContainsFunc(measured, func(n Number) bool { return n.Name == name }) && !slices.ContainsFunc(out, func(v Verdict) bool { return v.Number == name }) {
				out = append(out, Verdict{Number: name, By: byNobody})
			}
		}
	}
	return out
}

// JudgeLonger judges the head on the longer course. original are the counted hours of the original
// build on the same clone with originalFirst, the hour before them, and head are the head's hours,
// the first of which does not count.
func JudgeLonger(originalFirst Hour, original, head []Hour) []Verdict {
	first, counted := head[0], head[1:]
	all := slices.Concat(head, original, []Hour{originalFirst})
	out := unmeasured(all)
	for _, n := range everyNumber(all, nil) {
		before, by, deciding := middleOf(original, n.Name, false), byLaterHours, counted
		missed := before.value > n.Limit
		switch {
		case planChanged(counted, n.Subject):
			by, deciding = byLastThree, counted[max(0, len(counted)-lastHours):]
		case missed:
			by = byOriginal
		}
		v := Verdict{Number: n.Name, Limit: n.Limit, Original: before.value, Spread: spreadOf(original, n.Name)}
		tooLong := func(value float64) bool {
			if !missed {
				return value > n.Limit
			}
			return value-before.value > v.Spread || value-before.value > tenth*before.value
		}
		v = v.withMiddle(by, middleOf(deciding, n.Name, true), tooLong)
		value, known := first.nearly(n.Name)
		if !before.whole || !known {
			v.By, v.Pass = byNothing, false
		}
		v = v.withFirst(n, known && tooLong(value), first, counted)
		if v.First != "" {
			for _, value := range originalFirst.Fives[n.Name] {
				if value > n.Limit {
					v.OriginalFirstMinutes += fiveMinutes
				}
			}
		}
		out = append(out, v)
	}
	return out
}

// JudgeErrors judges the share of errors of each family and of all routes, by the median of the hours
// that count. Where the original build is over the limit itself, the head may be over it too, by at
// most a tenth more than that build. These shares never choose the course.
func JudgeErrors(original, head []Hour) (out []Verdict) {
	if len(head) > 1 {
		head = head[1:]
	}
	original, head = ofErrors(original), ofErrors(head)
	for _, n := range everyNumber(slices.Concat(head, original), nil) {
		before, after := middleOf(original, n.Name, false), middleOf(head, n.Name, true)
		v := Verdict{Number: n.Name, Limit: n.Limit, Original: before.value}
		by, most := byErrors, n.Limit
		if before.whole && before.value > n.Limit {
			by, most = byErrorsBefore, (1+tenth)*before.value
		}
		out = append(out, v.withMiddle(by, after, func(value float64) bool { return value > most }))
	}
	return out
}

func ofErrors(hours []Hour) (out []Hour) {
	for _, hour := range hours {
		out = append(out, Hour{Numbers: hour.Errors, Broken: hour.Broken})
	}
	return out
}

func (v Verdict) withMiddle(by Word, head middle, tooLong func(float64) bool) Verdict {
	v.By, v.Head, v.Pass = by, head.value, head.whole && !tooLong(head.value)
	if !head.whole && !tooLong(head.least) {
		v.By = byNothing
	}
	return v
}

func (v Verdict) withFirst(n Number, tooLong bool, first Hour, later []Hour) Verdict {
	if !tooLong {
		return v
	}
	v.First = firstHour(first, later, n.Subject)
	v.Pass = v.Pass && v.First == firstCold
	return v
}

func firstHour(first Hour, later []Hour, subject string) Word {
	if first.judged != "" {
		return first.judged
	}
	statements := first.Statements[subject]
	if len(statements) == 0 {
		return firstUnproven
	}
	counted := false
	for _, id := range slices.Sorted(maps.Keys(statements)) {
		here := statements[id]
		if here.Use.Calls == 0 {
			continue
		}
		counted = true
		var after Use
		for _, hour := range later {
			there, known := hour.Statements[subject][id]
			if !known || !samePlans(here.Plans, there.Plans) {
				return firstPlan
			}
			after = after.plus(there.Use)
		}
		switch {
		case after.Calls == 0:
			return firstUnproven
		case here.Use.pagesEach() > (1+tenth)*after.pagesEach():
			return firstPages
		case here.Use.workEach() > (1+tenth)*after.workEach():
			return firstWork
		}
	}
	if !counted {
		return firstUnproven
	}
	return firstCold
}

func planChanged(hours []Hour, subject string) bool {
	if len(hours) > 0 && hours[0].changed {
		return true
	}
	for _, hour := range hours[min(1, len(hours)):] {
		for id, there := range hour.Statements[subject] {
			if here, known := hours[0].Statements[subject][id]; !known || !samePlans(here.Plans, there.Plans) {
				return true
			}
		}
	}
	return false
}

func samePlans(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

func everyNumber(hours []Hour, others []Number) []Number {
	var all []Number
	for _, hour := range append(slices.Clone(hours), Hour{Numbers: others}) {
		for _, n := range hour.Numbers {
			if !slices.ContainsFunc(all, func(one Number) bool { return one.Name == n.Name }) {
				all = append(all, n)
			}
		}
	}
	return all
}

type middle struct {
	value, least float64
	whole        bool
}

func middleOf(hours []Hour, name string, ours bool) middle {
	var values []float64
	complete := 0
	for _, hour := range hours {
		value, known := hour.value(name)
		switch {
		case hour.Broken != "" || !known && !hour.holes:
			return middle{}
		case !hour.holes:
			complete++
		case !known || !ours:
			continue
		}
		values = append(values, value)
	}
	between := Median
	if name == processorsP95 || name == processorsMax {
		between = lowerMiddle
		if ours {
			between = upperMiddle
		}
	}
	return middle{
		value: between(values), whole: complete > 0 && 3*complete >= 2*len(hours),
		least: between(append(make([]float64, len(hours)-len(values)), values...)),
	}
}

func upperMiddle(values []float64) float64 { return middleAt(values, len(values)/2) }

func lowerMiddle(values []float64) float64 { return middleAt(values, (len(values)-1)/2) }

func middleAt(values []float64, place int) float64 {
	if len(values) == 0 {
		return 0
	}
	return slices.Sorted(slices.Values(values))[place]
}

func (h Hour) nearly(name string) (float64, bool) {
	if value, known := h.value(name); known {
		return value, true
	}
	value, known := h.near[name]
	return value, known
}

func spreadOf(hours []Hour, name string) float64 {
	var values []float64
	for _, hour := range hours {
		if value, known := hour.value(name); known && !hour.holes {
			values = append(values, value)
		}
	}
	if len(values) == 0 {
		return 0
	}
	return slices.Max(values) - slices.Min(values)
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

// Item is one list or write alone, for one of its items.
type Item struct {
	Subject string          `json:"subject"`
	Item    string          `json:"item"`
	Largest bool            `json:"largest,omitempty"`
	Smaller *Met            `json:"smaller,omitempty"`
	Runs    int             `json:"runs"`
	Rows    int64           `json:"rows"`
	Pages   float64         `json:"pages"`
	Median  float64         `json:"median_ms"`
	Request float64         `json:"request_ms"`
	Limit   float64         `json:"limit_ms"`
	Planned int             `json:"planned,omitempty"`
	Plans   map[string]Plan `json:"plans,omitempty"`
}

// Loss is an item that is slower or reads more with the later build.
type Loss struct {
	Subject      string  `json:"subject"`
	Item         string  `json:"item"`
	Why          Word    `json:"why"`
	Before       float64 `json:"before"`
	After        float64 `json:"after"`
	MedianBefore float64 `json:"median_before_ms"`
	MedianAfter  float64 `json:"median_after_ms"`
}

const (
	morePages Word = "it reads over a tenth and over ten pages more"
	longer    Word = "its median is over a tenth and over 5 ms longer"
	missing   Word = "one of the two builds has no result for it"
	otherRows Word = "the two builds return another number of rows for it"
	otherRuns Word = "the two builds ran it another number of times"
	otherPlan Word = "one of the two builds writes where the other one reads, and nobody measured that write"
)

// Compare gives each item that reads over a tenth and over ten pages more with the later build, or
// whose median is over a tenth and over 5 ms longer. An item for which the two builds return another
// number of rows is no comparison: it comes back in left, for somebody to say why.
func Compare(before, after []Item) (losses, left []Loss, compared int) {
	return compare(before, after, true)
}

// CompareTimes is Compare without the pages, for a list whose rows are clearly fewer on the later
// copy.
func CompareTimes(before, after []Item) (losses, left []Loss, compared int) {
	return compare(before, after, false)
}

func compare(before, after []Item, pages bool) (losses, left []Loss, compared int) {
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
		loss := Loss{Subject: b.Subject, Item: b.Item, Before: b.Pages, After: a.Pages, MedianBefore: b.Median, MedianAfter: a.Median}
		if a.Runs > 0 && b.Runs > 0 {
			switch {
			case a.Rows != b.Rows:
				loss.Why = otherRows
			case a.Runs != b.Runs:
				loss.Why = otherRuns
			case a.Planned != b.Planned:
				loss.Why = otherPlan
			}
			if loss.Why != "" {
				left = append(left, loss)
				continue
			}
		}
		compared++
		switch {
		case a.Runs == 0 || b.Runs == 0:
			loss.Why = missing
		case pages && a.Pages > (1+tenth)*b.Pages && a.Pages > b.Pages+pagesMargin:
			loss.Why = morePages
		case a.Median > (1+tenth)*b.Median && a.Median > b.Median+medianMargin:
			loss.Why = longer
		default:
			continue
		}
		losses = append(losses, loss)
	}
	return losses, left, compared
}

// Fewer are the lists that return over a tenth fewer rows on the second clone than in the first
// half, summed over the same items. A list without such an item is one of them, so with no first half
// each list is.
func Fewer(first, second []Item) []string {
	then, now, both := map[string]int64{}, map[string]int64{}, map[string]bool{}
	items := map[[2]string]bool{}
	for _, item := range first {
		items[[2]string{item.Subject, item.Item}] = true
	}
	subjects := map[string]bool{}
	for _, item := range second {
		subjects[item.Subject] = true
		if items[[2]string{item.Subject, item.Item}] {
			both[item.Subject] = true
			now[item.Subject] += item.Rows
		}
	}
	for _, item := range first {
		then[item.Subject] += item.Rows
	}
	var out []string
	for _, subject := range slices.SortedFunc(maps.Keys(subjects), cmp.Compare) {
		if !both[subject] || float64(now[subject]) < (1-tenth)*float64(then[subject]) {
			out = append(out, subject)
		}
	}
	return out
}
