package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func playsMail(t *testing.T, name string, play func(t *testing.T, r *mailRig), roles ...nativeclient.Role) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			play(t, newMailRig(t, roles...))
		})
	})
}

func TestSessionMail_LV1_ThreeMessagesComeLiveWithoutARead(t *testing.T) {
	t.Parallel()
	playsMail(t, "idle", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
			after(time.Second)
		}
		r.host.got("one", "two", "three")
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n != 1 {
			t.Errorf("%d reads went out, want the first one alone", n)
		}
		r.svc.placeIs(3)
		m := r.host.nth(1).Item
		if m.Role != (nativeclient.Role{}) || m.Copy != nil || m.Mail.Message.Mail.MessageID != messageID(1) || m.Mail.Message.Mail.OriginProject != "ACME" {
			t.Errorf("the first item is %+v, want the message by itself", m)
		}
	})
}

func (r *mailRig) wantReach(reads int, reach uint64) {
	r.t.Helper()
	all := r.svc.sent(native.SessionCallVerbMail)
	if len(all) != reads || all[len(all)-1].mail.Reach != reach {
		r.t.Errorf("the reads are %+v, want %d and the last one with the reach %d", all, reads, reach)
	}
}

func TestSessionMail_LV2_ALostCopyComesBeforeTheNextOne(t *testing.T) {
	t.Parallel()
	playsMail(t, "the service is a moment behind", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.with(func() { r.svc.liveDead = true })
		r.svc.stores("one")
		r.svc.with(func() { r.svc.liveDead, r.svc.behind = false, 1 })
		r.svc.stores("two")
		after(500 * time.Millisecond)
		r.host.got("one")
		r.wantReach(2, 2)
		after(2 * time.Second)
		r.host.got("one", "two")
		r.svc.placeIs(2)
	})
}

func TestSessionMail_RD5_ACopyThatAPageBringsTooLateIsInTheLog(t *testing.T) {
	t.Parallel()
	playsMail(t, "on two pages", func(t *testing.T, r *mailRig) {
		r.signedIn(topicOne)
		r.svc.stores("private words")
		after(time.Second)
		r.svc.placeIs(1)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbMail {
				return nil
			}
			page := r.svc.page(q.mail)
			late := r.svc.parcels[0].copy
			late.HandledElsewhere = "no"
			page.Copies = append([]native.SessionMailCopy{late}, page.Copies...)
			answer := must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: page}))
			return &mailTreatment{answer: func(mailRequest) []byte { return answer }}
		})
		r.svc.with(func() { r.svc.liveDead = true })
		for _, text := range []string{"two", "three"} {
			r.svc.stores(text)
			after(90 * time.Second)
		}
		r.host.got("private words", "two", "three")
		lines := slices.DeleteFunc(r.logs.lines("WARN"), func(line string) bool { return !strings.Contains(line, "at or below the number") })
		if len(lines) != 1 || !strings.Contains(lines[0], messageID(1)) || strings.Contains(lines[0], "private words") {
			t.Errorf("the log says %q, want one line that names the message 1 without its text", lines)
		}
	})
}

func TestSessionMail_LV14_WhatElseComesOnTheLiveSubject(t *testing.T) {
	t.Parallel()
	bad := func(name string, values ...string) func(nats.Header) {
		return func(h nats.Header) {
			delete(h, name)
			if len(values) > 0 {
				h[name] = values
			}
		}
	}
	for name, run := range map[string]struct {
		breaks func(nats.Header)
		reads  int
	}{
		"a good copy":              {func(nats.Header) {}, 1},
		"without the one before":   {bad(native.HeaderMailboxBefore), 2},
		"a list that is no number": {bad(native.HeaderListSeq, "many"), 2},
		"without its message":      {bad(native.HeaderMessageID), 2},
		"without its log":          {bad(native.HeaderLogID), 2},
		"two log numbers":          {bad(native.HeaderLogSeq, "10", "11"), 2},
		"without its kind":         {bad(native.HeaderKind), 2},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.roles.store(reviewer, "for the role")
			conn := r.svc.state().conn
			conn.brings(nats.Header{native.HeaderNatsStream: {native.MailboxStream}, native.HeaderNatsSubject: {native.SessionMailboxPrefix + mySession + "." + conn.rights.Context}}, []byte("what is this"))
			after(time.Second)
			r.svc.with(func() { r.svc.liveDead = true })
			r.svc.stores("mine")
			header, raw := r.svc.liveText(r.svc.state().parcels[0].copy, conn.rights)
			run.breaks(header)
			conn.brings(header, raw)
			after(time.Second)

			if got := r.host.host.texts(reviewer); !slices.Equal(got, []string{"for the role"}) {
				t.Errorf("the role got %q", got)
			}
			if n := r.svc.roles.unread(reviewer) + len(r.svc.sent(native.SessionCallVerbRefuse)) + len(r.svc.roles.sent(native.RoleCallVerbRefuse, reviewer)); n != 0 {
				t.Errorf("%d messages are left or refused", n)
			}
			r.host.got("mine")
			reach := uint64(0)
			if run.reads > 1 {
				reach = 1
			}
			r.wantReach(run.reads, reach)
			if n := r.MailStatus().DroppedLive; n != 1 {
				t.Errorf("%d live texts are counted as dropped, want the one that says nothing", n)
			}
			r.svc.placeIs(1)
		}, reviewer)
	}
}

func TestSessionMail_LV15_ACopyOfAnotherSessionsMailbox(t *testing.T) {
	t.Parallel()
	for name, subject := range map[string][]string{
		"another session": {native.SessionMailboxPrefix + otherSession + "." + rights("full").Context},
		"a role":          {native.RoleMailboxPrefix + "ACME.reviewer"},
		"nobody says":     nil,
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.with(func() { r.svc.liveDead = true })
			r.svc.stores("not mine")
			was := r.svc.state()
			header, raw := r.svc.liveText(was.parcels[0].copy, was.conn.rights)
			r.svc.with(func() { r.svc.parcels, r.svc.seq = nil, 0 })
			delete(header, native.HeaderNatsSubject)
			if subject != nil {
				header[native.HeaderNatsSubject] = subject
			}
			was.conn.brings(header, raw)
			after(time.Second)
			r.host.got()
			r.wantReach(1, 0)
			r.svc.with(func() { r.svc.liveDead = false })
			r.svc.stores("mine")
			after(time.Second)
			r.host.got("mine")
			r.wantReach(1, 0)
			if n := r.MailStatus().DroppedLive; n != 1 {
				t.Errorf("%d live texts are counted as dropped, want 1", n)
			}
		})
	}
}

func TestSessionMail_RC8_TheHostHearsOfItsLastHandledMessage(t *testing.T) {
	t.Parallel()
	playsMail(t, "the program starts again", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
			if g.Text == "two" {
				return nil
			}
			return &nativeclient.Handled
		})
		r.signedIn(topicOne)
		if heard := r.host.hears(nativeclient.WordLastHandled); len(heard) != 1 || heard[0].MessageID != "" || heard[0].LogSeq != 0 {
			t.Errorf("a session that has handled nothing hears %+v, want that once", heard)
		}
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Second)
		r.svc.placeIs(1)
		r.Session.Close()
		r.host.answersWith(handlesMail)
		r.start()
		after(time.Second)
		heard := r.host.hears(nativeclient.WordLastHandled)
		if len(heard) != 2 || heard[1].MessageID != messageID(3) || heard[1].Role != (nativeclient.Role{}) {
			t.Fatalf("the host hears %+v, want the message three once after the start", heard)
		}
		if first := r.host.nth(4); first.At.Before(heard[1].At) {
			t.Errorf("the host gets %q at %s, before the word at %s", first.Text, first.At, heard[1].At)
		}
		r.host.got("one", "two", "three", "two")
	})
}

func TestSessionMail_RC9_TheWordComesOnceForEachStart(t *testing.T) {
	t.Parallel()
	playsMail(t, "the connection breaks", func(t *testing.T, r *mailRig) {
		r.svc.with(func() {
			r.svc.handled = &native.SessionHandled{LogID: "l1", LogSeq: 700, MessageID: messageID(70)}
		})
		r.signedIn(topicOne)
		for range 3 {
			r.breaks()
			after(20 * time.Second)
		}
		heard := r.host.hears(nativeclient.WordLastHandled)
		if len(heard) != 1 || heard[0].MessageID != messageID(70) || heard[0].LogID != "l1" || heard[0].LogSeq != 700 {
			t.Fatalf("the host hears %+v over 4 connections, want the message 70 at its place in the log once", heard)
		}
	})
}

func TestSessionMail_FO13_WhatIsHeldOutlivesTheTopic(t *testing.T) {
	t.Parallel()
	playsMail(t, "the agent ends the topic", func(t *testing.T, r *mailRig) {
		r.host.answersWith(nil)
		r.hasList(topicOne, topicTwo)
		var want []string
		for i := range 20 {
			want = append(want, fmt.Sprint("m", i+1))
			r.svc.stores(want[i])
		}
		r.start()
		after(time.Second)
		r.host.got(want[:16]...)
		r.wishes(topicTwo, true)
		after(time.Second)
		r.svc.follows(topicOne)
		want = append(want, "m21")
		r.svc.stores("m21")
		after(time.Second)
		for n := range 21 {
			r.host.nth(n + 1).answer(nativeclient.Handled)
			after(time.Second)
		}
		r.host.got(want...)
		r.svc.placeIs(21)
	})
}

func TestSessionMail_TheStart(t *testing.T) {
	t.Parallel()
	first := func(r *mailRig) native.SessionListRequest {
		lists := r.svc.sent(native.SessionCallVerbList)
		if len(lists) == 0 {
			t.Fatal("no list has gone out")
		}
		return lists[0].list
	}
	playsMail(t, "on a saved list", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		base := r.svc.state().list.SessionListBase
		r.svc.stores("one")
		r.start()
		after(time.Second)
		var verbs []string
		for _, q := range r.svc.state().requests {
			verbs = append(verbs, q.Verb)
		}
		if want := []string{"heartbeat", "list", "mail", "receipt"}; !slices.Equal(verbs, want) {
			t.Errorf("the calls are %q, want %q", verbs, want)
		}
		if q := first(r); !q.Start || q.Base == nil || *q.Base != base || len(q.Add) != 0 || q.Presence == nil || q.Presence.SessionID != mySession || q.NewSession || q.Whole {
			t.Errorf("the first list is %+v, want a sign-in on %+v alone", q, base)
		}
		r.host.got("one")
		disk, news := r.host.stored()
		if len(news) != 1 || disk.List.At.ListSeq != base.ListSeq+1 || !slices.Equal(disk.List.Topics, []string{topicOne}) || disk.ProjectRecord == "" {
			t.Errorf("the host keeps %+v after %d saves, want the list %d", disk, len(news), base.ListSeq+1)
		}
		if n := len(r.svc.sent(native.SessionCallVerbMail)); n != 1 {
			t.Errorf("%d reads went out, want 1", n)
		}
	})
	playsMail(t, "on none", func(t *testing.T, r *mailRig) {
		r.host.follows = []string{topicOne, topicTwo}
		r.start()
		after(time.Second)
		lists := r.svc.sent(native.SessionCallVerbList)
		if len(lists) != 2 || lists[0].list.Base != nil || lists[0].list.Whole || !lists[1].list.Whole || !lists[1].list.Start || !slices.Equal(lists[1].list.Add, []string{topicOne, topicTwo}) {
			t.Fatalf("the lists are %+v, want the question first and then the whole list", lists)
		}
		r.svc.follows(topicOne, topicTwo)
		disk, news := r.host.stored()
		if len(news) < 2 || !news[0].ListWasAsked || r.host.asked != 1 || disk.ListWasAsked || len(disk.Changes) != 0 {
			t.Errorf("the host was asked %d times and keeps %+v after %+v, want the mark first, one question and nothing left", r.host.asked, disk, news)
		}
	})
	playsMail(t, "new", func(t *testing.T, r *mailRig) {
		r.host.disk.IsNew = true
		r.start()
		after(time.Second)
		for _, q := range r.svc.sent(native.SessionCallVerbList) {
			if !q.list.NewSession {
				t.Errorf("a list before the first one is stored does not say that the session is new: %+v", q.list)
			}
		}
		r.wishes(topicOne, false)
		after(time.Second)
		if q := r.svc.last(native.SessionCallVerbList); q.list.NewSession || q.list.Start {
			t.Errorf("after the first list %+v goes, want the change alone", q.list)
		}
		r.svc.follows(topicOne)
	})
	playsMail(t, "with a mark", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		r.host.disk.ListWasAsked = true
		gap := native.SessionMailPageGap{GapID: fmt.Sprintf("%032x", 7), Kind: native.SessionMailGapKindLost, Session: mySession, MailboxID: "m1", Since: 1}
		r.svc.with(func() { r.svc.gaps = []native.SessionMailPageGap{gap} })
		r.start()
		after(time.Second)
		if g := r.host.nth(1).Item.Mail.Gap; g == nil || !g.FollowsSlept || g.Gap != gap {
			t.Errorf("the host gets %+v, want the gap with the word that its topics slept", r.host.nth(1).Item.Mail)
		}
		if disk, _ := r.host.stored(); disk.ListWasAsked {
			t.Error("the mark stands after the gap is saved and the mailbox is read")
		}
		r.svc.with(func() {
			if len(r.svc.gaps) != 0 {
				t.Errorf("the service still tells of %+v", r.svc.gaps)
			}
		})
	})
	playsMail(t, "on a list that another program has changed", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		saved := r.host.disk.List
		r.hasList(topicTwo)
		r.host.disk.List = saved
		r.start()
		after(time.Second)
		_, news := r.host.stored()
		if len(news) == 0 || !slices.Equal(news[0].TakenOff, []nativeclient.TopicNotice{{Topic: topicOne, Reason: "changed_elsewhere"}}) ||
			!slices.Equal(news[0].TakenOn, []nativeclient.TopicNotice{{Topic: topicTwo, Reason: "changed_elsewhere"}}) {
			t.Errorf("the host is to save %+v, want one topic gone and one new", news)
		}
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != 2 {
			t.Errorf("%d lists went out, want the start twice", n)
		}
	})
	for name, isElsewhere := range map[string]bool{"and the service then renews its list": false, "and another program then signs in on the same topics": true} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			_, before := r.host.stored()
			r.svc.with(func() {
				r.svc.lists++
				l := *r.svc.list
				l.SessionListBase = native.SessionListBase{LogID: r.svc.log, ListSeq: r.svc.lists, Write: fmt.Sprintf("%032x", r.svc.lists)}
				if isElsewhere {
					l.ListID = "another sign-in"
				}
				r.svc.list, r.svc.lastWrite = &l, l.Write
			})
			after(2 * time.Minute)
			_, news := r.host.stored()
			news = slices.DeleteFunc(news, func(n nativeclient.SessionNews) bool { return n.List == nil })
			if last := news[len(news)-1]; len(news) <= len(before) || last.SignedInElsewhere != isElsewhere || news[0].SignedInElsewhere {
				t.Errorf("the host is to save %+v, want a new list with SignedInElsewhere %t, and the first one without it", news, isElsewhere)
			}
		})
	}
	playsMail(t, "with a lost record of projects", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		r.host.disk.ProjectRecordLost = true
		r.start()
		after(time.Second)
		_, news := r.host.stored()
		if len(news) != 1 || !slices.Equal(news[0].Missing, []nativeclient.MissingMail{{}}) || news[0].ProjectRecord == "" {
			t.Errorf("the host is to save %+v, want a new record and once that mail of the last days can be missing", news)
		}
	})
	playsMail(t, "with the word of a move", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		r.host.disk.PathChangeSaved = "7.l1"
		r.svc.with(func() { r.svc.path = "9.l1" })
		r.start()
		after(time.Second)
		if q := first(r); q.PathChangeSaved != "7.l1" {
			t.Errorf("the start gives back %q, want what the host has stored", q.PathChangeSaved)
		}
		if disk, _ := r.host.stored(); disk.PathChangeSaved != "9.l1" {
			t.Errorf("the host keeps %q, want the word of the answer", disk.PathChangeSaved)
		}
	})
}

func TestSessionMail_AStartNeedsAHostAndATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.config.ClientInstanceID = myProcess
		for name, change := range map[string]func(c *nativeclient.Config){
			"a host of roles alone": func(c *nativeclient.Config) { c.Host = r.host.host },
			"no time":               func(c *nativeclient.Config) { c.Mail.ListConfirmedAt = time.Time{} },
		} {
			c := r.config
			c.Mail = &nativeclient.SessionMail{ListConfirmedAt: time.Now()}
			change(&c)
			if s, err := nativeclient.Start(c); err == nil {
				s.Close()
				t.Errorf("a session with mail of its own started with %s", name)
			}
		}
		c := r.config
		c.Host = r.host.host
		s, err := nativeclient.Start(c)
		if err != nil {
			t.Fatal(err)
		}
		s.Change(nativeclient.TopicChange{ID: "wish", Topic: topicOne})
		after(time.Second)
		if n := len(r.svc.sent(native.SessionCallVerbList)); n != 0 || len(s.MailStatus().Mailboxes) != 0 {
			t.Errorf("a session without mail of its own sends %d lists and says %+v", n, s.MailStatus())
		}
		if q := r.svc.last(native.HeartbeatVerb); q.beat.Mail != nil {
			t.Errorf("its heartbeat speaks of mail: %+v", q.beat.Mail)
		}
		s.Close()
	})
}

func TestSessionMail_MV2_WhatCameWithoutAWordIsKnownAfterARestart(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		forgets bool
		want    []nativeclient.TopicNotice
	}{
		"the host has stored it":           {false, []nativeclient.TopicNotice{{Topic: topicTwo, Reason: "move"}}},
		"the host's record lacks the word": {true, nil},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.hasList(topicOne)
			saved := r.host.disk.List
			r.hasList(topicOne, topicTwo)
			r.svc.with(func() { r.svc.list.CameBy = 7 })
			r.host.disk.List = saved
			r.svc.treats(func(q mailRequest, n int) *mailTreatment {
				return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbList && n > 1}
			})
			r.start()
			after(time.Second)
			disk, news := r.host.stored()
			if len(news) != 1 || len(news[0].TakenOn) != 0 || !slices.Equal(disk.List.Topics, []string{topicOne, topicTwo}) ||
				!slices.Equal(disk.List.Untold, []string{topicTwo}) {
				t.Fatalf("the host has stored %+v in %d writes, want both topics, and the second as one that nobody has told", disk.List, len(news))
			}
			r.Session.Close()
			if run.forgets {
				disk.List.Untold = nil
			}
			r.svc.treats(nil)
			r.svc.with(func() { r.svc.added = []string{topicOne, topicTwo} })
			r.start()
			after(time.Second)
			disk, news = r.host.stored()
			var told []nativeclient.TopicNotice
			for _, n := range news[1:] {
				told = append(told, n.TakenOn...)
			}
			if !slices.Equal(told, run.want) || len(disk.List.Untold) != 0 || !slices.Equal(disk.List.Topics, []string{topicOne, topicTwo}) {
				t.Errorf("after the restart the host hears of %+v and has stored %+v, want %+v told once and no topic untold", told, disk.List, run.want)
			}
		})
	}
}

func TestSessionMail_LV9_ADamagedLiveCopyEachSecondForTenMinutes(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string]time.Duration{"the service answers at once": 0, "the service needs one and a half seconds": 1500 * time.Millisecond} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				if q.Verb == native.SessionCallVerbMail {
					return &mailTreatment{delay: answers}
				}
				return nil
			})
			r.svc.with(func() { r.svc.liveDead = true })
			place := func() (seq uint64) {
				r.svc.with(func() { seq = r.svc.place.Seq })
				return seq
			}
			reads, behind, waits := len(r.svc.sent(native.SessionCallVerbMail)), uint64(0), 0
			for n := range 600 {
				seq := r.svc.stores(fmt.Sprint("m", n+1))
				is := r.svc.state()
				header, raw := r.svc.liveText(is.parcels[len(is.parcels)-1].copy, is.conn.rights)
				delete(header, native.HeaderMessageID)
				is.conn.brings(header, raw)
				after(time.Second)
				behind, waits = max(behind, seq-place()), max(waits, n+1-len(r.host.texts()))
			}
			after(10 * time.Second)
			went := len(r.svc.sent(native.SessionCallVerbMail)) - reads
			t.Logf("the receipts are at most %d behind, at most %d messages wait, %d reads go, the host has %d, the place is %d", behind, waits, went, len(r.host.texts()), place())
			if most := uint64(1 + 6*answers/time.Second); behind > most || waits > 1 {
				t.Errorf("the receipts are %d behind and %d messages wait, want %d and one at most", behind, waits, most)
			}
			if went > 700 {
				t.Errorf("%d reads go for 600 messages, want about one for each at most", went)
			}
			if n := len(r.host.texts()); n != 600 {
				t.Errorf("the host has %d messages, want each of the 600 once", n)
			}
			r.svc.placeIs(600)
		})
	}
}
