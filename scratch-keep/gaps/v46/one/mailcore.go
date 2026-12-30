package nativeclient

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type mailCore struct {
	list     *follows
	box      *inbox
	lost     *coverage
	context  string
	projects []string
	saving   *mailSave

	hadPage     bool
	lastHandled *native.SessionHandled
}

type mailDue struct {
	list        followDue
	box         boxDue
	save        *mailSave
	lastHandled *native.SessionHandled
}

type mailSave struct {
	*followNews
	projectRecord string
	missing       []coverageWord
}

func newMailCore(list *follows, box *inbox, lost *coverage) *mailCore {
	c := &mailCore{list: list, box: box, lost: lost}
	c.settles()
	return c
}

func (c *mailCore) connect(context string, projects []string, now time.Time) { if broken == "v35-73" { c.connect__144(context, projects, now); return };
	changed := context != c.context
	c.context, c.projects = context, slices.Clone(projects)
	if changed {
		c.list.renewed(context, now)
	}
	c.list.connect(changed, now)
	c.box.connect(now)
	c.settles()
}

func (c *mailCore) disconnect() {
	c.list.disconnect()
	c.box.disconnect()
	c.settles()
}

func (c *mailCore) stops() { c.box.ending = true }

func (c *mailCore) isBusy() bool {
	m := c.list.mail()
	switch {
	case c.box.count(open) > 0, m.awaitsList:
		return true
	case m.hasEnded, m.cannotRead && c.box.reading == noReading:
		return false
	}
	return c.box.owes()
}

func (c *mailCore) beatGoes(now time.Time) { if broken == "v35-74" { c.beatGoes__145(now); return }; if broken == "v35-75" { c.beatGoes__146(now); return };
	c.list.freed(now)
	c.box.freed(now)
}

func (c *mailCore) settles() { if broken == "list34-21" { c.settles__137(); return };
	m := c.list.mail()
	c.box.slept, c.box.answerGaps, c.box.listDue = m.slept, m.answerGaps, m.listDue
	c.box.ending = c.box.ending || m.isEnding
	if m.signedIn {
		c.box.opens(m.sign, m.first)
	} else {
		c.box.shuts()
	}
	c.list.recordIsRead(c.box.isReadToTheEnd())
}

func (c *mailCore) listed(number uint64, a *native.SessionCallAnswer[native.SessionListResult], now time.Time) {
	before := c.list.answers
	c.list.answered(number, a, now)
	if c.list.answers != before && a.Result != nil {
		switch r := a.Result; r.Status {
		case native.SessionListStatusStored:
			c.lost.isStored(c.list.answers, r.List.SessionListBase, c.projects, now)
		case native.SessionListStatusChanged:
			c.lost.isChanged(c.list.answers, r.List.SessionListBase, r.Lacks, c.projects, r.ContextID == c.context, now)
		case native.SessionListStatusNoList:
			c.lost.hasNoList(c.list.answers, r.Lacks)
		}
	}
	c.settles()
}

func (c *mailCore) live(l liveCopy, whole native.SessionMailCopy, now time.Time) {
	switch {
	case l.isGap:
	case l.list.seq == 0 || whole.Kind == "":
		l.list = listNumber{}
	case c.box.reads && l.store == c.box.store && l.Seq > c.box.number.Seq:
		c.list.otherLog(l.list.logID)
		c.settles()
	}
	c.box.live(l, whole, now)
}

func (c *mailCore) paged(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) error { if broken == "core-last-once" { return c.paged__152(number, a, now) };
	if c.list.mail().hasEnded {
		return nil
	}
	counts, err := c.box.paged(number, a, now)
	switch {
	case !counts:
	case a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalNoList:
		c.list.mailHasNoList(now)
	case a.Refusal == nil:
		c.list.mailCame()
		if !c.hadPage {
			c.hadPage, c.lastHandled = true, a.Result.HostHandled
		}
	}
	c.settles()
	return err
}

func (c *mailCore) said(key string, given uint64, word boxWord, reason native.SessionRefuseReason, now time.Time) {
	c.box.said(key, given, word, reason, now)
	c.settles()
}

func (c *mailCore) beats(list followBeat, box boxBeat, now time.Time) {
	if box.at.After(c.box.beatAt) && !box.unknown {
		list.listRead = list.listRead && !c.lost.waits()
		box.confirms = c.list.beats(list, now)
		if box.confirms {
			c.lost.isConfirmed(box.at)
		}
	}
	c.box.beats(box, now)
	c.settles()
}

func (c *mailCore) isSaved(save uint64, now time.Time) { if broken == "rec-55" { c.isSaved__50(save, now); return };
	if c.saving == nil || c.saving.number != save || !c.list.given {
		return
	}
	gap := c.saving.gap
	c.saving = nil
	c.list.isSaved(save, now)
	if gap != nil {
		c.box.answerGapIsSaved(native.SessionGapID{Session: gap.Session, GapID: gap.GapID}, now)
	}
	c.settles()
}

func (c *mailCore) isPutOff(save uint64, now time.Time) { c.list.isPutOff(save, now) }

func (c *mailCore) next(now time.Time) mailDue {
	due := mailDue{list: c.list.next(now)}
	if n := due.list.news; n != nil {
		due.list.news = nil
		if c.saving == nil || c.saving.number != n.number {
			record, missing := c.lost.gives(n.answer)
			c.saving = &mailSave{followNews: n, projectRecord: record, missing: missing}
		}
		due.save = c.saving
	}
	c.settles()
	if !c.list.mail().hasEnded {
		due.box = c.box.next(now)
	}
	due.lastHandled, c.lastHandled = c.lastHandled, nil
	return due
}

func (c *mailCore) wake(now time.Time) (at time.Time) {
	wakes := []time.Time{c.list.wake(now)}
	if !c.list.mail().hasEnded {
		wakes = append(wakes, c.box.wake(now))
	}
	for _, t := range wakes {
		if t.After(now) && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	return at
}

func (c *mailCore) isSaved__50(save uint64, now time.Time) {
	if c.saving == nil || c.saving.number != save {
		return
	}
	gap := c.saving.gap
	c.saving = nil
	c.list.isSaved(save, now)
	if gap != nil {
		c.box.answerGapIsSaved(native.SessionGapID{Session: gap.Session, GapID: gap.GapID}, now)
	}
	c.settles()
}

func (c *mailCore) settles__137() {
	m := c.list.mail()
	c.box.slept, c.box.answerGaps, c.box.listDue = m.slept, m.answerGaps, m.listDue
	c.box.ending = c.box.ending || m.isEnding
	if m.signedIn {
		c.box.opens(m.sign, m.first)
	} else {
		c.box.shuts()
	}
}

func (c *mailCore) connect__144(context string, projects []string, now time.Time) {
	changed := context != c.context
	c.context, c.projects = context, slices.Clone(projects)
	if changed || c.list.tokenAsked {
		c.list.renewed(context, now)
	}
	c.list.connect(changed, now)
	c.box.connect(now)
	c.settles()
}

func (c *mailCore) beatGoes__145(now time.Time) {
	c.box.freed(now)
}

func (c *mailCore) beatGoes__146(now time.Time) {
	c.list.freed(now)
}

func (c *mailCore) paged__152(number uint64, a *native.SessionCallAnswer[native.SessionMailPage], now time.Time) error {
	if c.list.mail().hasEnded {
		return nil
	}
	counts, err := c.box.paged(number, a, now)
	switch {
	case !counts:
	case a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalNoList:
		c.list.mailHasNoList(now)
	case a.Refusal == nil:
		c.list.mailCame()
		if true {
			c.hadPage, c.lastHandled = true, a.Result.HostHandled
		}
	}
	c.settles()
	return err
}
