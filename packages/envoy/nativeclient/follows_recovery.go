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
	isLeft bool
}

type followContexts struct{ own, other string }

type followMail struct {
	listDue    bool
	signedIn   bool
	reads      bool
	sign       uint64
	first      listNumber
	slept      bool
	answerGaps []string
}

type ownWish struct{ follows, ends bool }

func (w ownWish) explains(present bool) bool { return present && w.follows || !present && w.ends }

func (w ownWish) with(other ownWish) ownWish {
	return ownWish{follows: w.follows || other.follows, ends: w.ends || other.ends}
}

func (f *follows) wished(topic string) (own ownWish) {
	for _, c := range f.standing(topic) {
		own = own.with(ownWish{follows: !c.ends, ends: c.ends})
	}
	return own
}

func (f *follows) ownChanges() map[string]ownWish {
	own := map[string]ownWish{}
	for _, c := range f.changes {
		own[c.topic] = f.wished(c.topic)
	}
	return own
}

func (f *follows) answerNews() followNews {
	return followNews{answer: f.answers, own: f.ownChanges()}
}

func (f *follows) reconciled(number uint64, list native.SessionListBase) {
	f.reconcile.paidBy(number)
	f.reconcile.is = f.reconcile.is && list != f.differs
}

func (f *follows) isChanged(number uint64, r *native.SessionListResult, now time.Time) {
	n := f.answerNews()
	f.reconciled(number, r.List.SessionListBase)
	b := f.sent.base
	lower := b != nil && b.LogID == r.List.LogID && r.List.ListSeq < b.ListSeq
	otherLog := b != nil && b.LogID != r.List.LogID
	otherStay := f.known.cameBy != r.List.CameBy
	restores := f.sent.isWhole || f.sent.start && f.listWasAsked && isSameBase(b, f.known.at)
	addsBack := lower || restores && (b == nil || otherLog || otherStay && f.hasSavedList())
	isGiven := f.sent.isWhole && f.remembered == nil && f.stay == r.List.CameBy
	if addsBack && !isGiven {
		f.hasWhole, f.whole = false, nil
		f.adoption = &followAdoption{result: r, news: n}
		f.asksHost, f.asked = true, false
		return
	}
	if addsBack {
		n.restored = f.restored(r.List)
	}
	if f.sent.isWhole {
		f.hasWhole, f.whole = false, nil
	}
	if f.sent.passive {
		f.restateAt = now.Add(f.limits.spread(doubled(f.limits.repeat, f.restateTries-1, f.limits.repeatMost)))
	}
	if r.ContextID == f.context && !f.activeObligation() {
		f.restate.is = false
	}
	if f.log != "" && f.log != r.List.LogID {
		f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
	}
	f.adopt(r, n, now)
}

func isSameBase(a, b *native.SessionListBase) bool { return a == b || a != nil && b != nil && *a == *b }

func (f *follows) hasSavedList() bool { return f.known.at != nil || f.known.topics != nil }

func (f *follows) hadOnceSaved(topic string, cameBy uint64) bool {
	known, isNone := f.known, f.followsNone
	for _, n := range f.news {
		if n.list != nil {
			known, isNone = *n.list, false
		}
	}
	return !isNone && known.cameBy == cameBy && slices.Contains(known.topics, topic)
}

func (f *follows) compares(cameBy uint64) bool {
	return f.followsNone && f.stay == cameBy || f.known.cameBy == cameBy && f.hasSavedList()
}

func (f *follows) restored(l *native.SessionList) []string {
	takenOff := reasons(l.TakenOff)
	var restored []string
	for _, c := range f.changes {
		if c.ends || slices.Contains(l.Topics, c.topic) || takenOff[c.topic] != "" || f.removals[c.topic] != nil {
			continue
		}
		if c.provesFollow() || f.hadOnceSaved(c.topic, l.CameBy) {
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
	n.list = &has
	var stored []string
	if r.Status == native.SessionListStatusStored {
		stored = f.sent.request.Add
	}
	f.hearsRemovals(&n, listNumber{r.List.LogID, r.List.ListSeq}, f.sent.saves, stored)
	f.latest = has
	f.savedTopics()
	if r.Gap != nil && !f.gapped[r.List.SessionListBase] {
		g := *r.Gap
		n.gap = &g
		n.recovery = f.recovering
		n.followsSlept, n.listAskIsOver = f.recovering != 0, f.recovering != 0
		f.gapped[r.List.SessionListBase] = true
	}
	f.tell(n)
}

func (f *follows) noList(r *native.SessionListResult, now time.Time) {
	f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
	f.lastWrite = r.LastWrite
	moved := f.stay != r.CameBy
	f.stay = r.CameBy
	if f.sent.isWhole {
		if moved {
			f.hasWhole, f.whole, f.remembered, f.followsNone = false, nil, nil, false
			f.asksHost, f.asked = true, false
			return
		}
		if f.noLists > 0 {
			f.call.at = f.call.earliest(now.Add(f.limits.spread(doubled(f.limits.repeat, f.noLists-1, f.limits.repeatMost))))
		}
		f.noLists++
		return
	}
	if f.fresh {
		f.asksHost, f.asked = true, false
		return
	}
	f.recoveries++
	f.recovering = f.recoveries
	f.dropsOldEnds(now)
	n := followNews{listWasAsked: true}
	if f.base != nil && f.latest.at != nil && *f.latest.at == *f.base && f.latest.cameBy == r.CameBy {
		has := f.latest
		n.marker = &has
	}
	f.tell(n)
}

func (f *follows) recovers(n *followNews, now time.Time) {
	if n.marker != nil {
		f.sendsWhole(n.marker.topics, now)
		f.remembered = n.marker
		return
	}
	f.asksHost, f.asked = true, false
}

func (f *follows) dropsOldEnds(now time.Time) {
	if f.dropsEnds(func(n *followNews) bool { return n.recovery != f.recovering }) {
		f.newsAt = now
	}
}

func (f *follows) dropsEnds(isOld func(*followNews) bool) (wasNext bool) {
	at := 0
	if f.given {
		at = 1
	}
	kept := slices.DeleteFunc(slices.Clone(f.news[at:]), func(n *followNews) bool { return n.listAskIsOver && n.gap == nil && isOld(n) })
	wasNext = at < len(f.news) && (len(kept) == 0 || kept[0] != f.news[at])
	f.news = append(slices.Clone(f.news[:at]), kept...)
	return wasNext
}

func (f *follows) recoveryOpen() bool {
	return f.reconcile.is && (f.call.number != 0 || !f.isPassive()) || f.hasWhole || f.asksHost || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.listWasAsked || n.gone })
}

func (f *follows) foreignRights() bool {
	return f.latest.context != "" && f.latest.context != f.context
}

func (f *follows) activeObligation() bool {
	return f.signs.is || f.owes.is || len(f.saved) > 0 ||
		slices.ContainsFunc(f.changes, func(c *followChange) bool { return len(f.standing(c.topic)) > 0 })
}

func (f *follows) isPassive() bool { return !f.ending && f.foreignRights() && !f.activeObligation() }

func (f *follows) passiveUntil() time.Time {
	at := f.restated[followContexts{f.context, f.latest.context}]
	switch {
	case !f.isPassive():
		return time.Time{}
	case f.freshFor == f.latest.context:
		return f.restateAt
	case at.IsZero(), f.reconcile.is && f.differs.ListSeq == 0:
		return time.Time{}
	}
	return at.Add(10 * time.Minute)
}

func (f *follows) renewed(context string, now time.Time) {
	if f.ending {
		return
	}
	f.context, f.tokenAsked, f.freshFor = context, false, f.latest.context
	f.restate, f.restateAt = followNeed{true, f.calls}, time.Time{}
	f.call.at = f.call.earliest(now)
}

const madeHere = 1 << 63

func (f *follows) deferred(n *followNews, listID, topic string, again, now time.Time) {
	digest := sha256.Sum256([]byte(listID + "\x00" + topic))
	number := binary.BigEndian.Uint64(digest[:8]) | madeHere
	c := followChange{topic: topic, number: number, id: fmt.Sprintf("%x", digest[:]), since: now, at: again}
	n.changes = append(n.changes, c)
	f.changes = append([]*followChange{&c}, f.changes...)
}

func (f *follows) mail() followMail {
	m := followMail{
		signedIn: f.online && !f.owes.is,
		listDue:  f.signs.is,
		sign:     f.sign, first: f.first,
		slept: f.recovering != 0,
	}
	m.reads = m.signedIn && !m.listDue && !f.ending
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

func (f *follows) recordIsRead(isRead bool) {
	if !isRead {
		f.dropsEnds(func(*followNews) bool { return true })
		return
	}
	if f.recovering != 0 && f.mail().reads && !f.pendingGap() && !slices.ContainsFunc(f.news, func(n *followNews) bool { return n.listAskIsOver }) {
		f.tell(followNews{listAskIsOver: true, recovery: f.recovering})
	}
}

func (f *follows) confirms(h followBeat) bool {
	if !f.online || !h.listRead || h.gaps || h.answers != f.answers || f.known.at == nil || f.adoption != nil || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.list != nil || n.listWasAsked }) {
		return false
	}
	return h.list.logID == f.known.at.LogID && h.list.seq == f.known.at.ListSeq && h.write == f.known.at.Write
}

func (f *follows) confirmedAt() time.Time { return f.confirmed }
