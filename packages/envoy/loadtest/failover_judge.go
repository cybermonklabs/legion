package main

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

type writeOutcome struct{ kind, why string }

const (
	outcomeMatched       = "matched"
	outcomeReplaced      = "replaced"
	outcomeMissing       = "missing"
	outcomeDoubled       = "doubled"
	outcomeStoredNothing = "stored nothing"
	outcomeNotJudged     = "not judged"
)

const (
	whyNoRule       = "the program has no rule for this route"
	whyNoEvent      = "the answer names no event"
	whyHeldBefore   = "the session held the claim before the request was sent"
	whyNoThreadMark = "the person never wrote in the thread, so there is no mark to move"
	whyLateMark     = "a mark later than this write's is there, and no write that outlived the old server shows that this one did too"
	whyLowMark      = "the mark is lower than the request's, as the server's own clock can make it, and no later write shows that this one outlived the old server"
	whyMarkBefore   = "the thread's mark was already that late before the run"
	whyNoMark       = "the thread has no mark, and no later write shows that the old server kept none"
	whyLateRead     = "another read of the document could have left this mark, and no later write shows that this one outlived the old server"
	whySharedEvent  = "a write with no answer could have left the event that this one names"
	whyAlikeEvent   = "more events of its kind are there than the answers name: a write whose answer names no event could have left them, or this one is there twice"
	whyGateSame     = "the issue's gates were already as the request has them"
)

type provenWrite struct{ sent, answered, stored time.Time }

// betweenStarts is the life of the server whose start a second one followed.
type betweenStarts struct{ from, until, through time.Time }

type failoverLog struct {
	proven       []provenWrite
	through      time.Time
	serverAfter  *time.Time
	acceptedFrom *time.Time
	between      *betweenStarts
}

func (l *failoverLog) prove(w journalWrite, stored time.Time) {
	l.proven = append(l.proven, provenWrite{sent: w.Sent, answered: w.Answered, stored: stored})
	through := &l.through
	if l.serverAfter != nil && !stored.Before(*l.serverAfter) {
		if l.between == nil || !stored.Before(l.between.until) {
			return
		}
		through = &l.between.through
	}
	if w.Sent.After(*through) {
		*through = w.Sent
	}
}

func (l *failoverLog) settled(w journalWrite) bool {
	return !w.Answered.After(l.through) || l.fresh(w)
}

func (l *failoverLog) fresh(w journalWrite) bool {
	if b := l.between; b != nil && !w.Sent.Before(b.from) && !w.Answered.After(b.through) {
		return true
	}
	return l.acceptedFrom != nil && !w.Sent.Before(*l.acceptedFrom)
}

func (l *failoverLog) storedBefore(sent time.Time) time.Time {
	var latest time.Time
	for _, p := range l.proven {
		if !p.answered.After(sent) && p.stored.After(latest) {
			latest = p.stored
		}
	}
	return latest
}

type journalJudge struct {
	base     failoverBase
	log      *failoverLog
	gates    map[string]gateRecord
	writes   map[string][]journalWrite
	facts    map[int64]writeFacts
	alone    []rowAlone
	outcomes map[int64]writeOutcome
	extra    map[string]int
}

func (j *journalJudge) judge() *matchResult {
	if len(j.log.proven) == 0 {
		for name, writes := range j.writes {
			rule := failoverRules[name]
			for _, w := range writes {
				if f := j.facts[w.Seq]; rule != nil && !rule.Weak && w.acknowledged() && f.own > 0 && f.stored != nil {
					j.log.prove(w, *f.stored)
				}
			}
		}
	}
	j.extra = map[string]int{}
	named := map[int64][]journalWrite{}
	for name, writes := range j.writes {
		for _, w := range writes {
			if !w.acknowledged() {
				continue
			}
			j.outcomes[w.Seq] = j.outcome(failoverRules[name], w)
			for _, id := range w.Events {
				named[id] = append(named[id], w)
			}
		}
	}
	for _, sharing := range named {
		j.judgeShared(sharing)
	}
	for _, row := range j.alone {
		j.judgeAlone(row)
	}
	for name := range j.writes {
		j.countAlike(name)
	}
	j.designGates()
	result := &matchResult{}
	for _, name := range slices.Sorted(maps.Keys(j.writes)) {
		route := result.count(name, j)
		result.Routes = append(result.Routes, route)
		result.Total.add(route.matchCount)
	}
	return result
}

func (j *journalJudge) outcome(rule *failoverRule, w journalWrite) writeOutcome {
	switch {
	case rule == nil:
		return writeOutcome{outcomeNotJudged, whyNoRule}
	case rule.Nothing != "":
		return writeOutcome{outcomeStoredNothing, rule.Nothing}
	}
	if rule.Unstored != nil {
		if why := rule.Unstored(w.Named); why != "" {
			return writeOutcome{outcomeStoredNothing, why}
		}
	}
	if lacks := rule.lacks(w); lacks != "" {
		return writeOutcome{outcomeNotJudged, lacks}
	}
	switch w.name() {
	case failoverGatesRoute:
		return writeOutcome{}
	case failoverDocumentReadRoute:
		return j.documentRead(rule, w)
	case failoverThreadReadRoute:
		return j.threadRead(w)
	}
	f := j.facts[w.Seq]
	switch {
	case rule.Event != "" && len(w.Events) == 0:
		if since, err := time.Parse(time.RFC3339Nano, w.Named[rule.Since]); err == nil && since.Before(j.log.storedBefore(w.Sent)) {
			return writeOutcome{outcomeStoredNothing, whyHeldBefore}
		}
		return writeOutcome{outcomeNotJudged, whyNoEvent}
	case f.rows == 0 || f.events < len(w.Events) || (rule.Event != "" && f.own == 0) || (f.held == 0 && (rule.Weak || !f.later)):
		return writeOutcome{kind: outcomeMissing}
	case f.again > 0:
		return writeOutcome{kind: outcomeDoubled}
	case rule.Group == "" && f.alike > 0:
		return writeOutcome{outcomeNotJudged, whyAlikeEvent}
	case rule.Weak && !j.log.settled(w) && slices.ContainsFunc(j.writes[w.name()], func(o journalWrite) bool {
		return o.maybe() && o.Person == w.Person && !o.repeats(w)
	}):
		return writeOutcome{outcomeNotJudged, whySharedEvent}
	case f.mine > 1:
		return writeOutcome{kind: outcomeDoubled}
	case f.held == 0:
		return writeOutcome{kind: outcomeReplaced}
	}
	return writeOutcome{kind: outcomeMatched}
}

func (j *journalJudge) unlessLost(w journalWrite, kind, why string) writeOutcome {
	if j.log.settled(w) {
		return writeOutcome{kind: kind}
	}
	return writeOutcome{outcomeNotJudged, why}
}

func (j *journalJudge) documentRead(rule *failoverRule, w journalWrite) writeOutcome {
	held := j.facts[w.Seq].mark
	before, had := j.base.marks[w.Seq]
	read, err := time.Parse(time.RFC3339Nano, w.Named["read_at"])
	switch {
	case err != nil:
		return writeOutcome{outcomeNotJudged, "the answer's read_at is no time"}
	case held == nil || (had && held.Equal(before)):
		return writeOutcome{kind: outcomeMissing}
	case held.Equal(read):
		return writeOutcome{kind: outcomeMatched}
	}
	if !slices.ContainsFunc(j.writes[w.name()], func(o journalWrite) bool {
		if rule.slot(o) != rule.slot(w) || o.Seq == w.Seq {
			return false
		}
		if o.maybe() {
			return o.Status == 0 || o.Answered.After(w.Sent)
		}
		at, err := time.Parse(time.RFC3339Nano, o.Named["read_at"])
		return o.acknowledged() && err == nil && at.Equal(*held) && o.Answered.After(w.Sent)
	}) {
		return writeOutcome{kind: outcomeMissing}
	}
	return j.unlessLost(w, outcomeReplaced, whyLateRead)
}

func (j *journalJudge) threadRead(w journalWrite) writeOutcome {
	before, had := j.base.marks[w.Seq]
	held := j.facts[w.Seq].mark
	through, err := time.Parse(time.RFC3339Nano, w.Named["read_through"])
	if err != nil {
		return writeOutcome{outcomeNotJudged, "the request's read_through is no time"}
	}
	through = through.Round(time.Microsecond)
	switch {
	case held == nil && had:
		return writeOutcome{kind: outcomeMissing}
	case held == nil && j.log.settled(w):
		return writeOutcome{outcomeStoredNothing, whyNoThreadMark}
	case held == nil:
		return writeOutcome{outcomeNotJudged, whyNoMark}
	case had && !before.Before(through) && !held.Before(before):
		return writeOutcome{outcomeStoredNothing, whyMarkBefore}
	case held.Equal(through):
		return writeOutcome{kind: outcomeMatched}
	case held.After(through):
		return j.unlessLost(w, outcomeReplaced, whyLateMark)
	case held.Before(j.log.storedBefore(w.Sent)) || (had && !held.After(before)):
		return writeOutcome{kind: outcomeMissing}
	}
	return j.unlessLost(w, outcomeMatched, whyLowMark)
}

func (j *journalJudge) stands(w journalWrite) bool {
	kind := j.outcomes[w.Seq].kind
	return kind == outcomeMatched || kind == outcomeReplaced || kind == outcomeDoubled
}

func (j *journalJudge) judgeShared(sharing []journalWrite) {
	slices.SortFunc(sharing, func(a, b journalWrite) int { return cmp.Compare(a.Seq, b.Seq) })
	var first *journalWrite
	for i, w := range sharing {
		switch {
		case !j.stands(w):
		case first == nil:
			first = &sharing[i]
		case !w.repeats(*first):
			j.outcomes[w.Seq] = writeOutcome{kind: outcomeMissing}
		}
	}
}

func (j *journalJudge) judgeAlone(row rowAlone) {
	repeats := slices.DeleteFunc(slices.Clone(row.repeats), func(seq int64) bool { return !j.stands(journalWrite{Seq: seq}) })
	if len(repeats) == 0 {
		j.extra[row.route]++
		return
	}
	for _, seq := range repeats {
		if j.outcomes[seq].kind != outcomeDoubled {
			j.outcomes[seq] = writeOutcome{kind: outcomeDoubled}
			return
		}
	}
}

func (j *journalJudge) countAlike(name string) {
	type sameRequest struct{ group, actor string }
	alike, odd := map[sameRequest]int{}, map[sameRequest]bool{}
	answered, sources := map[sameRequest][]journalWrite{}, map[sameRequest]int{}
	for _, w := range j.writes[name] {
		f := j.facts[w.Seq]
		if f.group == nil {
			continue
		}
		same := sameRequest{group: *f.group}
		if f.actor != nil {
			same.actor = *f.actor
		}
		alike[same], odd[same] = max(alike[same], f.alike), odd[same] || f.odd > 0
		switch {
		case w.acknowledged() && f.own > 0:
			answered[same] = append(answered[same], w)
		case w.acknowledged() && j.outcomes[w.Seq].kind == outcomeNotJudged,
			w.maybe() && !slices.ContainsFunc(j.writes[name], func(o journalWrite) bool { return o.acknowledged() && o.repeats(w) }):
			sources[same]++
		}
	}
	for same, more := range alike {
		open := sources[same]
		if same.actor != "" {
			open += sources[sameRequest{group: same.group}]
		}
		if odd[same] {
			j.extra[name]++
		}
		if open > 0 || !slices.ContainsFunc(answered[same], j.stands) {
			j.extra[name] += max(0, more-open)
		}
		for _, w := range answered[same] {
			switch {
			case more <= 0 || !j.stands(w):
			case open == 0:
				j.outcomes[w.Seq] = writeOutcome{kind: outcomeDoubled}
				more--
			case j.outcomes[w.Seq].kind != outcomeDoubled:
				j.outcomes[w.Seq] = writeOutcome{outcomeNotJudged, whyAlikeEvent}
			}
		}
	}
}

func (m *matchResult) count(name string, j *journalJudge) *matchRoute {
	rule := failoverRules[name]
	route := &matchRoute{Name: name, Why: map[string]int{}}
	route.Unexplained = j.extra[name]
	if rule != nil {
		route.Table, route.Key = rule.Table, rule.Key
	}
	for _, w := range j.writes[name] {
		if !w.acknowledged() {
			route.Unacknowledged++
			if w.Status == 0 {
				route.NoAnswer++
			}
			f := j.facts[w.Seq]
			switch {
			case rule == nil || (rule.Nothing == "" && (rule.Group != "" || (rule.Trace == "" && rule.Event == ""))):
				route.RowUnknown++
			case f.again > 0:
				route.WithRow++
				if f.again+f.alike > 1 && !slices.ContainsFunc(j.writes[name], func(o journalWrite) bool { return o.acknowledged() && o.repeats(w) }) {
					route.Unexplained++
				}
			default:
				route.WithoutRow++
			}
			continue
		}
		route.Acknowledged++
		found := j.outcomes[w.Seq]
		if found.why != "" {
			route.Why[found.why]++
		}
		switch found.kind {
		case outcomeMatched:
			route.Matched++
			m.matched = append(m.matched, w)
		case outcomeReplaced:
			route.Replaced++
		case outcomeMissing:
			route.Missing++
			if found.why == "" {
				m.Missing = keepFirst(m.Missing, w)
			} else {
				m.LostGates = append(m.LostGates, w.Named["path.key"])
			}
		case outcomeDoubled:
			route.Doubled++
			m.Doubled = keepFirst(m.Doubled, w)
		case outcomeStoredNothing:
			route.StoredNothing++
		default:
			route.NotJudged++
		}
	}
	return route
}

func keepFirst(kept []journalWrite, w journalWrite) []journalWrite {
	if len(kept) < failoverNamedWrites {
		kept = append(kept, w)
	}
	return kept
}

func (r *failoverRule) slot(w journalWrite) string {
	var parts []string
	if r.Personal {
		parts = append(parts, w.Person)
	}
	for _, name := range r.Slot {
		parts = append(parts, w.Named[name])
	}
	text, _ := json.Marshal(parts)
	return string(text)
}

func (r *failoverRule) lacks(w journalWrite) string {
	for _, name := range slices.Sorted(maps.Keys(r.Names)) {
		if w.Named[name] == "" {
			return "the answer names no " + name
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Request)) {
		if w.Named[name] == "" {
			return "the request names no " + name
		}
	}
	if r.Personal && w.Person == "" {
		return "the request names no person"
	}
	if len(r.Marked) > 0 && w.Marker == "" {
		return "the request carries no marker"
	}
	return ""
}
