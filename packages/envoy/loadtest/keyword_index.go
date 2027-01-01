package main

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	indexJoinMessage    = "dispatch: joined segments of a search index"
	indexJoinCutMessage = "dispatch: a step that joins segments of a search index was cut off; its join starts from the beginning"
)

var keywordIndexMessages = []string{textWrittenMessage, keywordTookMessage, indexJoinMessage, indexJoinCutMessage}

// newTextLimit is the most time, at p95, from a text's commit until the keyword index has it.
const newTextLimit = 2 * time.Second

type textItem struct{ kind, id string }

type textCommitted struct {
	item textItem
	at   time.Time
}

type textTaken struct{ read, committed time.Time }

type indexJoin struct {
	Index string    `json:"index"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
}

// newTextReading's AtMost texts committed while a batch that took their item ran. The log does not say whether that batch
// had the text, so the wait until the next one is an upper bound, which can be as long as the item then goes without a
// write, and HighestS leaves it out.
type newTextReading struct {
	Texts      int      `json:"texts"`
	NeverTaken int      `json:"never_taken"`
	AtMost     int      `json:"at_most"`
	LeftOut    int      `json:"left_out"`
	P50S       *float64 `json:"p50_s"`
	P95S       *float64 `json:"p95_s"`
	HighestS   *float64 `json:"highest_s"`
}

// searchesWithin counts the searches that one line of the judge covers and those that meet its limit: of the whole
// window, and of its minutes in which no join ran.
type searchesWithin struct {
	Answers       int64 `json:"answers"`
	Within        int64 `json:"within"`
	BesideAnswers int64 `json:"answers_beside_joins"`
	BesideWithin  int64 `json:"within_beside_joins"`
}

// keywordIndexReading is what the Dispatch pods' logs show of the keyword index in the window. Searches has the id of a
// line of the judge as its key.
type keywordIndexReading struct {
	Unmeasured  string                    `json:"unmeasured,omitempty"`
	NewText     newTextReading            `json:"new_text"`
	Joins       []indexJoin               `json:"joins,omitempty"`
	JoinMinutes []time.Time               `json:"join_minutes,omitempty"`
	Searches    map[string]searchesWithin `json:"searches,omitempty"`
}

type searchAnswer struct {
	at            time.Time
	method, route string
	elapsedMS     int64
	degraded      bool
}

type keywordIndexLog struct {
	committed []textCommitted
	taken     map[textItem][]textTaken
	joins     []indexJoin
	searches  []searchAnswer
	unread    string
}

func namesKeywordIndexLine(text string) bool {
	return slices.ContainsFunc(keywordIndexMessages, func(message string) bool { return strings.Contains(text, strconv.Quote(message)) })
}

func (l *keywordIndexLog) read(fields []lineField) (is bool, err error) {
	message := slices.IndexFunc(fields, func(f lineField) bool { return f.Key == "msg" })
	if message < 0 || !slices.Contains(keywordIndexMessages, fields[message].Value) {
		return false, nil
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	timeOf := func(key string) time.Time {
		at, unread := time.Parse(time.RFC3339Nano, values[key])
		err = errors.Join(err, unread)
		return at
	}
	item := textItem{values["kind"], values["id"]}
	switch fields[message].Value {
	case textWrittenMessage:
		l.committed = append(l.committed, textCommitted{item, timeOf("committed_at")})
	case keywordTookMessage:
		if l.taken == nil {
			l.taken = map[textItem][]textTaken{}
		}
		l.taken[item] = append(l.taken[item], textTaken{read: timeOf("read_at"), committed: timeOf("committed_at")})
	default:
		end := timeOf("time")
		took, unread := time.ParseDuration(values["took"])
		err = errors.Join(err, unread)
		l.joins = append(l.joins, indexJoin{Index: values["index"], From: end.Add(-took), To: end})
	}
	return true, err
}

// takenAfter pairs a write with a batch as the server's store.SearchWriteTakenLine says: with the first that began to
// read after the write, else with the last that committed after it.
func takenAfter(taken []textTaken, at time.Time) (takenAt time.Time, ok, sure bool) {
	var first, last time.Time
	sure = true
	for _, t := range taken {
		if !t.read.After(at) && t.committed.After(at) {
			sure = false
		}
		if t.read.After(at) && (first.IsZero() || t.committed.Before(first)) {
			first = t.committed
		}
		if t.committed.After(last) {
			last = t.committed
		}
	}
	if !first.IsZero() {
		return first, true, sure
	}
	return last, last.After(at), sure
}

func (l *keywordIndexLog) newTextIn(window reportWindow) newTextReading {
	var r newTextReading
	var waits []float64
	for _, w := range l.committed {
		if !inWindow(w.at, window.From, window.To) {
			continue
		}
		if w.at.After(window.To.Add(-newTextLimit)) {
			r.LeftOut++
			continue
		}
		r.Texts++
		at, ok, sure := takenAfter(l.taken[w.item], w.at)
		wait := at.Sub(w.at).Seconds()
		switch {
		case !ok:
			r.NeverTaken++
			wait = math.Inf(1)
		case !sure:
			r.AtMost++
		case r.HighestS == nil || wait > *r.HighestS:
			r.HighestS = &wait
		}
		waits = append(waits, wait)
	}
	if r.Texts == 0 {
		return r
	}
	slices.Sort(waits)
	at := func(quantile float64) *float64 {
		if wait := nearestRank(waits, quantile); !math.IsInf(wait, 1) {
			return &wait
		}
		return nil
	}
	r.P50S, r.P95S = at(0.5), at(0.95)
	return r
}

func (l *keywordIndexLog) readingIn(window reportWindow) *keywordIndexReading {
	k := &keywordIndexReading{NewText: l.newTextIn(window), Searches: map[string]searchesWithin{}}
	minuteOf := func(at time.Time) time.Time { return window.From.Add(at.Sub(window.From).Truncate(time.Minute)) }
	for _, j := range l.joins {
		if j.To.Before(window.From) || !j.From.Before(window.To) {
			continue
		}
		k.Joins = append(k.Joins, j)
		for m := minuteOf(maxTime(j.From, window.From)); !m.After(j.To) && m.Before(window.To); m = m.Add(time.Minute) {
			k.JoinMinutes = append(k.JoinMinutes, m)
		}
	}
	slices.SortFunc(k.Joins, func(a, b indexJoin) int { return a.From.Compare(b.From) })
	slices.SortFunc(k.JoinMinutes, time.Time.Compare)
	k.JoinMinutes = slices.CompactFunc(k.JoinMinutes, time.Time.Equal)
	for _, s := range l.searches {
		class := classifyRoute(s.method, s.route)
		beside := !slices.ContainsFunc(k.JoinMinutes, minuteOf(s.at).Equal)
		p95, p99 := percentileLimitsFor(class.Family, class.Kind)
		for stat, limit := range map[string]float64{"p95": p95, "p99": p99} {
			within := !s.degraded && float64(s.elapsedMS)/1000 <= limit
			for _, id := range []string{fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat), fmt.Sprintf(measureRouteIDFormat, s.method, s.route, stat)} {
				n := k.Searches[id]
				n.Answers++
				if within {
					n.Within++
				}
				if beside {
					n.BesideAnswers++
				}
				if beside && within {
					n.BesideWithin++
				}
				k.Searches[id] = n
			}
		}
	}
	return k
}

func (rl *requestLines) keywordIndexIn(window reportWindow) *keywordIndexReading {
	if why := cmp.Or(rl.unread, rl.keywordIndex.unread); why != "" {
		return &keywordIndexReading{Unmeasured: why}
	}
	return rl.keywordIndex.readingIn(window)
}

const keywordIndexMean = "How long the keyword index took to hold a new text, and the minutes in which a join of its parts ran, beside each search line that misses its limit. " +
	"Both are worked out from the lines of the Dispatch pods' logs, and not from the servers' counters that the verdict uses; a degraded answer counts as above every limit, as it does there. This moves no verdict."

func (r newTextReading) text() string {
	if r.Texts == 0 {
		return fmt.Sprintf("New text (INFRA-7302 R4): none in the window; %d left out, written in its last %s.", r.LeftOut, newTextLimit)
	}
	verb := "misses"
	if r.P95S != nil && *r.P95S <= newTextLimit.Seconds() {
		verb = "meets"
	}
	seconds := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return fmt.Sprintf("%.3f s", *v)
	}
	return fmt.Sprintf("New text %s INFRA-7302 R4, at most %s at p95 from its commit until the keyword index took it: p50 %s, p95 %s, highest %s, over %d texts. "+
		"Never taken, and so above the limit: %d. Written while a batch took the same item, and so with an upper bound alone, which the highest leaves out: %d. "+
		"Not among them, written in the window's last %s: %d.",
		verb, newTextLimit, seconds(r.P50S), seconds(r.P95S), seconds(r.HighestS), r.Texts, r.NeverTaken, r.AtMost, newTextLimit, r.LeftOut)
}

func minuteSpans(minutes []time.Time) string {
	var spans []string
	for i := 0; i < len(minutes); {
		from := i
		for i++; i < len(minutes) && minutes[i].Equal(minutes[i-1].Add(time.Minute)); i++ {
		}
		spans = append(spans, clockTime(minutes[from])+" to "+clockTime(minutes[i-1].Add(time.Minute)))
	}
	return strings.Join(spans, ", ")
}

func (k *keywordIndexReading) lines(measures []measure) []string {
	switch {
	case k == nil:
		return nil
	case k.Unmeasured != "":
		return []string{"Unmeasured, since " + k.Unmeasured + "."}
	}
	out := []string{k.NewText.text()}
	for _, m := range measures {
		n, search := k.Searches[m.ID]
		if !search || m.State != measureFail {
			continue
		}
		if len(k.Joins) == 0 {
			out = append(out, fmt.Sprintf("`%s` misses its limit: no join over 5 s in the log; shorter ones are not logged.", m.ID))
			continue
		}
		if n.BesideAnswers == 0 {
			out = append(out, fmt.Sprintf("`%s` misses its limit: a join of the keyword index ran in each minute that holds one of its searches (%s), so none is left to compare.", m.ID, minuteSpans(k.JoinMinutes)))
			continue
		}
		quantile := 0.95
		if strings.HasSuffix(m.ID, ".p99") {
			quantile = 0.99
		}
		meets := func(within, answers int64) bool { return float64(within)/float64(answers) >= quantile }
		where := "not only"
		if !meets(n.Within, n.Answers) && meets(n.BesideWithin, n.BesideAnswers) {
			where = "only"
		}
		out = append(out, fmt.Sprintf("`%s` misses its limit %s in the minutes in which a join of the keyword index ran (%s): %d of %d searches meet it, and %d of %d without those minutes.",
			m.ID, where, minuteSpans(k.JoinMinutes), n.Within, n.Answers, n.BesideWithin, n.BesideAnswers))
	}
	return out
}

func renderKeywordIndexMarkdown(b *strings.Builder, k *keywordIndexReading, measures []measure) {
	if k == nil {
		return
	}
	fmt.Fprintf(b, "\n## New text and the joins of the keyword index\n\n%s\n\n", keywordIndexMean)
	for _, line := range k.lines(measures) {
		fmt.Fprintf(b, "- %s\n", line)
	}
}

func writeShapeKeywordIndex(b *strings.Builder, sum shapesSummary) {
	fmt.Fprintf(b, "\n## New text and the joins of the keyword index in each measured hour\n\n%s\n\n", keywordIndexMean)
	row := func(name string, r shapeRun) {
		for _, line := range r.KeywordIndex {
			fmt.Fprintf(b, "- %s, %s: %s\n", name, r.Dir, line)
		}
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			row(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		row(c.Name, c.shapeRun)
	}
}
