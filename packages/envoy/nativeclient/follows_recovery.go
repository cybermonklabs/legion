package nativeclient

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type followAdoption struct {
	result *native.SessionListResult
	news   followNews
}

type followContexts struct{ own, other string }

type followMail struct {
	reads      bool
	sign       uint64
	first      listNumber
	slept      bool
	answerGaps []string
}

func (f *follows) ownChanges() map[string]bool {
	own := map[string]bool{}
	for _, c := range f.changes {
		own[c.topic] = !c.ends
	}
	return own
}

func (f *follows) answerNews(r *native.SessionListResult, now time.Time) followNews {
	n := followNews{answer: f.answers, own: f.ownChanges()}
	if !f.sent.isWhole {
		for _, t := range f.sent.request.Add {
			n.own[t] = true
		}
		for _, t := range f.sent.request.Remove {
			n.own[t] = false
		}
	}
	return n
}

func (f *follows) isChanged(number uint64, r *native.SessionListResult, now time.Time) {
	n := f.answerNews(r, now)
	f.reconcile.paidBy(number)
	b := f.sent.base
	lower := b != nil && b.LogID == r.List.LogID && r.List.ListSeq < b.ListSeq
	otherLog := b != nil && b.LogID != r.List.LogID
	otherStay := f.known.cameBy != r.List.CameBy
	if otherStay {
		f.noBaseline = true
	}
	restores := f.sent.isWhole || f.sent.start && f.listWasAsked && isSameBase(b, f.known.at)
	if lower || restores && (otherLog || otherStay && f.hasSavedList()) {
		f.hasWhole, f.whole, f.wholeBase = false, nil, nil
		f.adoption = &followAdoption{r, n}
		f.asksHost, f.asked = true, false
		return
	}
	if restores && b == nil {
		n.restored = f.restored(r.List)
	}
	if f.sent.isWhole {
		f.hasWhole, f.whole, f.wholeBase = false, nil, nil
	}
	if f.sent.passive {
		f.restateAt = now.Add(f.limits.spread(doubled(f.limits.repeat, f.restateTries, f.limits.repeatMost)))
		f.restateTries++
	}
	if r.ContextID == f.context && !f.activeObligation() {
		f.restate.is = false
	}
	if f.log != "" && f.log != r.List.LogID {
		f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
		f.listed = false
	}
	f.adopt(r, n, now)
}

func isSameBase(a, b *native.SessionListBase) bool { return a == b || a != nil && b != nil && *a == *b }

func (f *follows) hasSavedList() bool { return f.known.at != nil || f.known.topics != nil }

func (f *follows) compares(cameBy uint64) bool {
	return !f.noBaseline && f.known.cameBy == cameBy && f.hasSavedList()
}

func (f *follows) restored(l *native.SessionList) []string {
	takenOff := reasons(l.TakenOff)
	var restored []string
	for _, c := range f.changes {
		if c.ends || slices.Contains(l.Topics, c.topic) || takenOff[c.topic] != "" {
			continue
		}
		if c.provesFollow() || f.compares(l.CameBy) && slices.Contains(f.known.topics, c.topic) {
			restored = append(restored, c.topic)
		}
	}
	return restored
}

func (f *follows) adopt(r *native.SessionListResult, n followNews, now time.Time) {
	has := f.listOf(r.List)
	if r.Status == native.SessionListStatusStored {
		has.context = f.sent.context
	} else {
		has.context = r.ContextID
	}
	if r.PathChangeSaved != "" {
		has.path = r.PathChangeSaved
	}
	f.takes(r.List)
	f.latest = has
	n.list = &has
	if r.Gap != nil && !f.gapped[r.List.SessionListBase] {
		g := *r.Gap
		n.gap = &g
		n.followsSlept = f.listWasAsked
		n.listAskIsOver = f.listWasAsked
		f.gapped[r.List.SessionListBase] = true
	}
	f.tell(n)
}

func (f *follows) noList(r *native.SessionListResult, paused boxCall, now time.Time) {
	if f.ending {
		f.ended = f.listID == ""
		return
	}
	f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
	f.listed = false
	if f.sent.isWhole {
		f.call = paused
		return
	}
	f.noListIn = f.sign
	if f.known.cameBy != r.CameBy {
		f.noBaseline = true
	}
	remember := f.base != nil && f.latest.at != nil && *f.latest.at == *f.base && f.latest.cameBy == r.CameBy
	if remember {
		has := f.latest
		f.tell(followNews{listWasAsked: true, marker: &has})
	} else {
		f.asksHost, f.asked = true, false
	}
}

func (f *follows) recoveryOpen() bool {
	return f.reconcile.is || f.hasWhole || f.asksHost || f.adoption != nil || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.marker != nil || n.gone })
}

func (f *follows) foreignRights() bool {
	return f.latest.context != "" && f.latest.context != f.context
}

func (f *follows) activeObligation() bool {
	return f.signs.is || f.owes.is || len(f.changes) > 0 || len(f.saved) > 0
}

func (f *follows) isPassive() bool { return !f.ending && f.foreignRights() && !f.activeObligation() }

func (f *follows) passiveUntil() time.Time {
	at := f.restated[followContexts{f.context, f.latest.context}]
	switch {
	case !f.isPassive():
		return time.Time{}
	case f.freshFor == f.latest.context:
		return f.restateAt
	case at.IsZero():
		return time.Time{}
	}
	return at.Add(10 * time.Minute)
}

func (f *follows) renewed(context string, now time.Time) {
	if f.ending {
		return
	}
	changed := f.context != context
	f.context, f.tokenAsked, f.freshFor = context, false, f.latest.context
	f.restate, f.restateAt = followNeed{true, f.calls}, time.Time{}
	if changed {
		f.listed = false
		f.first = listNumber{}
		f.owes = followNeed{true, f.calls}
	}
	if !f.call.named {
		f.call.at = now
	}
	f.call.number = 0
}

func (f *follows) deferred(n *followNews, listID, topic string, again, now time.Time) {
	digest := sha256.Sum256([]byte(listID + "\x00" + topic))
	number := binary.BigEndian.Uint64(digest[:8]) | 1<<63
	c := followChange{topic: topic, number: number, id: fmt.Sprintf("%x", digest[:]), since: now, at: again}
	n.changes = append(n.changes, c)
	n.waits = append(n.waits, c)
	f.changes = append([]*followChange{&c}, f.changes...)
}

func (f *follows) mail() followMail {
	m := followMail{
		reads: f.online && !f.ending && f.listed && !f.owes.is && !f.signs.is,
		sign:  f.sign, first: f.first,
		slept: f.listWasAsked && !f.pendingGap() && !slices.ContainsFunc(f.news, func(n *followNews) bool { return n.listAskIsOver }),
	}
	for _, n := range f.news {
		if n.gap != nil && !slices.Contains(m.answerGaps, n.gap.GapID) {
			m.answerGaps = append(m.answerGaps, n.gap.GapID)
		}
	}
	if a := f.adoption; a != nil && a.result.Gap != nil && !slices.Contains(m.answerGaps, a.result.Gap.GapID) {
		m.answerGaps = append(m.answerGaps, a.result.Gap.GapID)
	}
	return m
}

func (f *follows) pendingGap() bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool { return n.gap != nil }) || f.adoption != nil && f.adoption.result.Gap != nil
}

func (f *follows) firstPage(hasNewGap bool, now time.Time) {
	f.pagedIn = f.sign
	if f.mail().reads && f.listWasAsked && !hasNewGap && !f.pendingGap() && !slices.ContainsFunc(f.news, func(n *followNews) bool { return n.listAskIsOver }) {
		f.tell(followNews{listAskIsOver: true})
	}
}

func (f *follows) sleptGapIsSaved(now time.Time) {
	if f.hasWhole || f.asksHost || f.adoption != nil || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.marker != nil }) || f.pagedIn <= f.noListIn && !f.pendingGap() {
		f.listWasAsked = true
		f.tell(followNews{listWasAsked: true})
		return
	}
	if !f.pendingGap() {
		f.listWasAsked = false
	}
}

func (f *follows) confirms(h followBeat) bool {
	if !f.online || f.ending || !h.listRead || h.gaps || h.answers != f.answers || f.known.at == nil || f.adoption != nil || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.list != nil || n.marker != nil }) {
		return false
	}
	return h.list.logID == f.known.at.LogID && h.list.seq == f.known.at.ListSeq && h.write == f.known.at.Write
}

func (f *follows) confirmedAt() time.Time { return f.confirmed }
