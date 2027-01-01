package nativeclient_test

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	callsInARow     = 64
	callsAMinute    = 24
	callsOfTheStart = 10
	closedProject   = "private_project"
)

type mailRound func(r *mailRig) func(q mailRequest, n int) *mailTreatment

func (s *readService) says(status string, change func(r *native.SessionListResult)) *mailTreatment {
	return &mailTreatment{answer: func(q mailRequest) []byte {
		s.lists++
		result := native.SessionListResult{Status: status, List: &native.SessionList{
			SessionListBase: native.SessionListBase{LogID: s.log, ListSeq: s.lists, Write: fmt.Sprintf("%032x", s.lists)},
			ListID:          fmt.Sprint("sign-in-", s.lists), Topics: []string{topicOne}, TakenOff: map[string][]string{},
		}}
		if status == native.SessionListStatusChanged {
			result.ContextID = s.under
		}
		change(&result)
		s.list, s.lastWrite = result.List, result.List.Write
		return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Result: &result}))
	}}
}

func changedAndStored(changes func(n int) []string, stores func(s *readService, n int, r *native.SessionListResult)) mailRound {
	return func(r *mailRig) func(q mailRequest, n int) *mailTreatment {
		n := 0
		return func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbList || q.list.End != "" {
				return nil
			}
			n++
			turn := n
			if turn%2 == 1 {
				return r.svc.says(native.SessionListStatusChanged, func(a *native.SessionListResult) { a.List.TakenOff[closedProject] = changes(turn) })
			}
			return r.svc.says(native.SessionListStatusStored, func(a *native.SessionListResult) { stores(r.svc, turn, a) })
		}
	}
}

func aNewMailboxWithEveryAnswer(r *mailRig) func(q mailRequest, n int) *mailTreatment {
	mailboxes := 0
	return func(q mailRequest, _ int) *mailTreatment {
		if q.Verb == native.HeartbeatVerb || q.Verb == native.SessionCallVerbList {
			return nil
		}
		mailboxes++
		r.svc.store = fmt.Sprint("mailbox-", mailboxes)
		if cmp.Or(q.mail.MailboxID, q.receipt.MailboxID, q.refuse.MailboxID) == "" {
			return nil
		}
		return &mailTreatment{answer: func(q mailRequest) []byte { return names(q, r.svc.store) }}
	}
}

func aKnownMessageUnderAHigherNumberEachTime(r *mailRig) func(q mailRequest, n int) *mailTreatment {
	return func(q mailRequest, _ int) *mailTreatment {
		after, named := q.mail.After[mySession]
		if q.Verb != native.SessionCallVerbMail || !named {
			return nil
		}
		return &mailTreatment{answer: func(q mailRequest) []byte {
			s, at := r.svc, after+1
			c := s.parcels[0].copy
			c.Seq, c.Before, c.LogSeq, c.HandledElsewhere = at, after, 10*at, "no"
			s.seq = max(s.seq, at)
			return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: &native.SessionMailPage{
				MailboxID: s.store, LogID: s.log, More: true, Copies: []native.SessionMailCopy{c},
				Through: map[string]native.SessionPlace{mySession: {Seq: at, LogID: s.log, LogSeq: 10 * at}},
			}}))
		}}
	}
}

func pagesWithoutACopy(step, until uint64) mailRound {
	return func(r *mailRig) func(q mailRequest, n int) *mailTreatment {
		return func(q mailRequest, _ int) *mailTreatment {
			at := q.mail.After[mySession] + step
			if q.Verb != native.SessionCallVerbMail || at > until {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				r.svc.seq = max(r.svc.seq, at)
				return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: &native.SessionMailPage{
					MailboxID: r.svc.store, LogID: r.svc.log, More: true, Through: map[string]native.SessionPlace{mySession: {Seq: at, LogID: r.svc.log, LogSeq: 10 * at}},
				}}))
			}}
		}
	}
}

func roundsWithoutAPause() map[string]mailRound {
	another := func(n int) string { return fmt.Sprint("notifications.acme.t", n) }
	return map[string]mailRound{
		"a new stay with every no_list": func(r *mailRig) func(q mailRequest, n int) *mailTreatment {
			return func(q mailRequest, n int) *mailTreatment {
				if q.Verb != native.SessionCallVerbList || q.list.End != "" {
					return nil
				}
				return &mailTreatment{answer: func(q mailRequest) []byte {
					r.svc.list = nil
					return must(native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: q.id, Result: &native.SessionListResult{
						Status: native.SessionListStatusNoList, CameBy: uint64(n), LastWrite: r.svc.lastWrite,
					}}))
				}}
			}
		},
		"a new mailbox with every answer": aNewMailboxWithEveryAnswer,
		"another removal with every changed, and a new log with every stored": func(r *mailRig) func(q mailRequest, n int) *mailTreatment {
			time.AfterFunc(lag, func() { r.wishes("notifications.acme.wished", false) })
			return changedAndStored(
				func(n int) []string { return []string{another(n)} },
				func(_ *readService, n int, r *native.SessionListResult) { r.List.LogID = fmt.Sprint("log-", n) })(r)
		},
		"a removal with every changed, and a new topic in later with every stored": changedAndStored(
			func(int) []string { return []string{topicThree} },
			func(_ *readService, n int, r *native.SessionListResult) {
				r.Later = &native.SessionTopicsLater{Topics: []string{another(n)}, RetryAfterMs: 30_000}
			}),
		"two removals with every changed, and none with every stored": changedAndStored(
			func(int) []string { return []string{topicTwo, topicThree} },
			func(*readService, int, *native.SessionListResult) {}),
	}
}

func (r *mailRig) goesRound(answers mailRound) (begun time.Time) {
	r.t.Helper()
	r.signedIn(topicOne)
	return r.beginsARound(answers)
}

func (r *mailRig) beginsARound(answers mailRound) (begun time.Time) {
	r.svc.stores("first")
	after(time.Second)
	begun = time.Now()
	r.svc.treats(answers(r))
	r.svc.with(func() {
		r.svc.list.TakenOff = map[string][]string{closedProject: {topicThree}}
		r.svc.liveDead = true
	})
	r.svc.stores("lost on the way")
	r.svc.with(func() { r.svc.liveDead = false })
	r.svc.stores("live")
	return begun
}

func (r *mailRig) goesRoundUntilACallWaits(answers mailRound) {
	r.t.Helper()
	r.goesRound(answers)
	r.untilACallWaits()
	r.svc.treats(nil)
}

func (r *mailRig) untilACallWaits() {
	r.t.Helper()
	for range 6000 {
		if strings.Contains(r.logs.String(), "settled nothing") {
			return
		}
		after(lag)
	}
	r.t.Fatal("no call of the round waits within five minutes")
}

func (r *mailRig) callsOfTheMail(from time.Time) []mailRequest {
	return slices.DeleteFunc(r.svc.state().requests, func(q mailRequest) bool { return q.At.Before(from) || q.Verb == native.HeartbeatVerb })
}

func (r *mailRig) goesWithoutAPause(verb string, least int, from time.Time) {
	r.t.Helper()
	r.goesWithin(verb, least, from, 3*lag)
}

func (r *mailRig) goesWithin(verb string, least int, from time.Time, most time.Duration) {
	r.t.Helper()
	all := slices.DeleteFunc(r.callsOfTheMail(from), func(q mailRequest) bool { return q.Verb != verb })
	if len(all) < least {
		r.t.Fatalf("%d calls of %s go, want %d or more", len(all), verb, least)
	}
	for i := 1; i < least; i++ {
		if d := all[i].At.Sub(all[i-1].At); d > most {
			r.t.Fatalf("call %d of %s goes %s after the one before it, want it with that one's answer", i+1, verb, d)
		}
	}
}

func TestSessionMail_HB4_CallsThatSettleNothingWait(t *testing.T) {
	t.Parallel()
	for name, answers := range roundsWithoutAPause() {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			const minutes = 10
			begun := r.goesRound(answers)
			after(minutes * time.Minute)
			went, highest := map[string]int{}, 0
			for _, q := range r.callsOfTheMail(begun) {
				went[q.Verb]++
				highest = max(highest, went[q.Verb])
			}
			if most := callsInARow + minutes*callsAMinute + callsOfTheStart; highest > most {
				t.Errorf("%v calls go in %d minutes, want %d of each kind at most", went, minutes, most)
			}
			if highest < callsInARow {
				t.Errorf("only %v calls go in %d minutes, so nothing goes round: want %d or more of one kind", went, minutes, callsInARow)
			}
			r.svc.treats(nil)
			r.wishes(topicTwo, false)
			r.svc.stores("after the round")
			after(time.Minute)
			if got := r.host.texts(); !slices.Contains(got, "after the round") {
				t.Errorf("a minute after the round the host has got %q, want the message from after it too", got)
			}
			if l := r.svc.state().list; l == nil || !slices.Contains(l.Topics, topicTwo) {
				t.Errorf("a minute after the round the service has the list %+v, want the new follow in it", l)
			}
		})
	}
}

func storedAndRemovalsInTurn(first string, at func(turn int) (logID string, seq uint64)) mailRound {
	others := map[string]string{native.SessionListStatusStored: native.SessionListStatusChanged, native.SessionListStatusChanged: native.SessionListStatusStored}
	return func(r *mailRig) func(q mailRequest, n int) *mailTreatment {
		turn, status := 0, others[first]
		return func(q mailRequest, _ int) *mailTreatment {
			if q.Verb != native.SessionCallVerbList || q.list.End != "" {
				return nil
			}
			turn, status = turn+1, others[status]
			return r.svc.says(status, func(a *native.SessionListResult) {
				a.List.LogID, a.List.ListSeq = at(turn)
				isUnconfirmed := func(t string) bool { return !slices.Contains(q.list.Saved, t) }
				for _, t := range []string{topicTwo, topicThree, "notifications.acme.four"} {
					if status == native.SessionListStatusChanged && isUnconfirmed(t) {
						a.List.TakenOff[closedProject] = append(a.List.TakenOff[closedProject], t)
					}
				}
			})
		}
	}
}

func TestSessionMail_HB4_StoredAndRemovalsThatNoCallHasConfirmedInTurn(t *testing.T) {
	t.Parallel()
	const minutes, stored, changed = 10, native.SessionListStatusStored, native.SessionListStatusChanged
	oneLog := func(int) (string, uint64) { return "l1", 200 }
	rising := func(turn int) (string, uint64) { return "l1", 200 + uint64(turn) }
	twoLogs := func(turn int) (string, uint64) { return []string{"l1", "l2"}[turn%2], 200 }
	for name, run := range map[string]struct {
		answers     mailRound
		save        time.Duration
		least, most int
	}{
		"one log, stored first":                      {storedAndRemovalsInTurn(stored, oneLog), 3 * time.Second, 1, 1},
		"one log, changed first":                     {storedAndRemovalsInTurn(changed, oneLog), 3 * time.Second, 2, 2},
		"rising numbers, stored first":               {storedAndRemovalsInTurn(stored, rising), 3 * time.Second, 1, 1},
		"rising numbers, changed first":              {storedAndRemovalsInTurn(changed, rising), 3 * time.Second, 2, 2},
		"two logs, stored first":                     {storedAndRemovalsInTurn(stored, twoLogs), 3 * time.Second, 10, 30},
		"two logs, changed first, and saves of 3s":   {storedAndRemovalsInTurn(changed, twoLogs), 3 * time.Second, 200, callsInARow + minutes*callsAMinute},
		"two logs, changed first, and saves of 0.3s": {storedAndRemovalsInTurn(changed, twoLogs), 300 * time.Millisecond, callsInARow, callsInARow + callsAMinute},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			begun := time.Now()
			r.host.saves = func(int) (time.Duration, error) { return run.save, nil }
			r.svc.treats(run.answers(r))
			r.svc.with(func() { r.svc.list.TakenOff = map[string][]string{closedProject: {topicThree}} })
			after((minutes + 2) * time.Minute)
			lists := slices.DeleteFunc(r.callsOfTheMail(begun), func(q mailRequest) bool { return q.Verb != native.SessionCallVerbList })
			lists = slices.DeleteFunc(lists, func(q mailRequest) bool { return q.At.Sub(lists[0].At) >= minutes*time.Minute })
			if n := len(lists); n < run.least || n > run.most {
				t.Errorf("%d lists go in %d minutes, want %d to %d", n, minutes, run.least, run.most)
			}
			r.svc.treats(nil)
			r.wishes(topicTwo, false)
			after(time.Minute)
			if l := r.svc.state().list; l == nil || !slices.Contains(l.Topics, topicTwo) {
				t.Errorf("a minute after the round the service has the list %+v, want the new follow in it", l)
			}
		})
	}
}

func aTopicInLaterForASecond(r *mailRig) func(q mailRequest, n int) *mailTreatment {
	r.svc.later = map[string]time.Duration{topicTwo: time.Second}
	time.AfterFunc(lag, func() { r.wishes(topicTwo, false) })
	return nil
}

func TestSessionMail_HB4_NoCallWaitsForCallsOfAnotherKind(t *testing.T) {
	t.Parallel()
	const mail, receipt, list = native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbList
	all := roundsWithoutAPause()
	for name, run := range map[string]struct {
		round  mailRound
		isHeld bool
		due    []string
	}{
		"lists for a topic that waits a second each time": {aTopicInLaterForASecond, true, []string{mail, receipt}},
		"lists that hear changed and stored in turn":      {all["two removals with every changed, and none with every stored"], true, []string{mail, receipt}},
		"reads that bring a known message":                {aKnownMessageUnderAHigherNumberEachTime, false, []string{list, receipt}},
		"calls that each hear of a new mailbox":           {aNewMailboxWithEveryAnswer, true, []string{list}},
	} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.signedIn(topicOne)
			r.host.answersWith(func(i *mailItem) *nativeclient.Answer {
				if i.Text == "held" {
					return nil
				}
				return &nativeclient.Handled
			})
			r.svc.stores("held")
			r.beginsARound(run.round)
			if run.isHeld {
				r.untilACallWaits()
			} else {
				after(5 * time.Minute)
			}
			due := time.Now()
			r.host.nth(1).answer(nativeclient.Handled)
			r.wishes(topicThree, false)
			r.svc.with(func() { r.svc.liveDead = true })
			r.svc.stores("lost beside the round")
			r.svc.with(func() { r.svc.liveDead = false })
			r.svc.stores("after it")
			after(time.Minute)
			for _, verb := range run.due {
				at := slices.IndexFunc(r.callsOfTheMail(due), func(q mailRequest) bool { return q.Verb == verb })
				if at < 0 {
					t.Errorf("no %s goes in the minute after it is due", verb)
				} else if d := r.callsOfTheMail(due)[at].At.Sub(due); d > time.Second {
					t.Errorf("the %s goes %s after it is due, want it at once: only calls of another kind have settled nothing", verb, d)
				}
			}
			if slices.Contains(run.due, mail) && !slices.Contains(r.host.texts(), "lost beside the round") {
				t.Errorf("the host has %q, want the message whose push was lost too", r.host.texts())
			}
		})
	}
}

func TestSessionMail_HB4_ALongListInSingleFollowsWaitsForNothing(t *testing.T) {
	t.Parallel()
	playsMail(t, "two hundred follows", func(t *testing.T, r *mailRig) {
		const follows = 200
		r.signedIn(topicOne)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if len(q.list.Add) < 2 {
				return nil
			}
			return &mailTreatment{answer: refuses(native.SessionCallRefusalListTooLarge, 0)}
		})
		begun := time.Now()
		for i := range follows {
			r.wishes(fmt.Sprintf("notifications.github.acme.repository.pull-request.%08d", i), false)
		}
		after(time.Minute)
		r.goesWithoutAPause(native.SessionCallVerbList, follows, begun)
		if n := len(r.svc.state().list.Topics); n != follows+1 {
			t.Errorf("the service has %d topics, want %d", n, follows+1)
		}
	})
}

func TestSessionMail_HB4_AFullMailboxWaitsForNothing(t *testing.T) {
	t.Parallel()
	const messages = 256
	fills := func(r *mailRig, onAPage int) (begun time.Time) {
		r.hasList(topicOne)
		r.svc.pageMost = onAPage
		for i := range messages {
			r.svc.stores(fmt.Sprint("m", i))
		}
		begun = time.Now()
		r.start()
		after(time.Minute)
		return begun
	}
	playsMail(t, "one message on each page, and each is handled", func(t *testing.T, r *mailRig) {
		begun := fills(r, 1)
		r.goesWithoutAPause(native.SessionCallVerbMail, messages, begun)
		r.goesWithoutAPause(native.SessionCallVerbReceipt, messages, begun)
		r.svc.placeIs(messages)
	})
	playsMail(t, "ten thousand messages that the rights hide, and one behind them", func(t *testing.T, r *mailRig) {
		const hidden = 10_000
		r.hasList(topicOne)
		r.svc.with(func() { r.svc.seq = hidden })
		r.svc.stores("visible")
		r.svc.treats(pagesWithoutACopy(native.SessionMailPageMaxCopies, hidden)(r))
		begun := time.Now()
		r.start()
		after(time.Minute)
		r.goesWithoutAPause(native.SessionCallVerbMail, hidden/native.SessionMailPageMaxCopies+1, begun)
		r.host.got("visible")
	})
	for name, run := range map[string]struct {
		odd, even uint64
		each      time.Duration
	}{
		"so each page goes one or two further":                     {1, 2, 0},
		"so each page goes one further":                            {1, 1, 0},
		"so each page goes one further, and needs a second for it": {1, 1, time.Second},
	} {
		playsMail(t, "three hundred messages of a megabyte that the rights hide, "+name, func(t *testing.T, r *mailRig) {
			const hidden = 300
			r.hasList(topicOne)
			r.svc.with(func() { r.svc.seq = hidden })
			r.svc.stores("visible")
			odd, even := pagesWithoutACopy(run.odd, hidden)(r), pagesWithoutACopy(run.even, hidden)(r)
			r.svc.treats(func(q mailRequest, n int) *mailTreatment {
				how := odd(q, n)
				if n%2 == 0 {
					how = even(q, n)
				}
				if how != nil {
					how.answerDelay = run.each
				}
				return how
			})
			begun := time.Now()
			r.start()
			after(10 * time.Minute)
			r.goesWithin(native.SessionCallVerbMail, hidden*2/int(run.odd+run.even), begun, run.each+3*lag)
			r.host.got("visible")
			if heard := r.host.hears(nativeclient.WordMailStill, nativeclient.WordMailMoves); len(heard) != 0 {
				t.Errorf("the host hears %+v while each page goes further, want nothing", heard)
			}
		})
	}
	playsMail(t, "a message that the connection knows comes again on each page, under a higher number", func(t *testing.T, r *mailRig) {
		begun := r.goesRound(aKnownMessageUnderAHigherNumberEachTime)
		after(time.Minute)
		r.goesWithoutAPause(native.SessionCallVerbMail, messages, begun)
	})
	playsMail(t, "after a break, two hundred messages that the host has handled behind one that it has open", func(t *testing.T, r *mailRig) {
		const handled = 200
		r.host.answersWith(func(i *mailItem) *nativeclient.Answer {
			if i.Text == "held" {
				return nil
			}
			return &nativeclient.Handled
		})
		r.svc.pageMost = 1
		r.signedIn(topicOne)
		r.svc.stores("held")
		for i := range handled {
			r.svc.stores(fmt.Sprint("m", i))
		}
		after(time.Minute)
		begun := time.Now()
		r.breaks()
		after(time.Minute)
		r.goesWithoutAPause(native.SessionCallVerbMail, handled, begun)
		if n := len(r.host.texts()); n != handled+1 {
			t.Errorf("the host has %d messages, want each of the %d once", n, handled+1)
		}
	})
	playsMail(t, "the host refuses each message", func(t *testing.T, r *mailRig) {
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return &nativeclient.Never })
		begun := fills(r, 100)
		all := slices.DeleteFunc(r.callsOfTheMail(begun), func(q mailRequest) bool { return q.Verb != native.SessionCallVerbRefuse })
		if len(all) != messages {
			t.Fatalf("%d refusals go, want one for each of the %d messages", len(all), messages)
		}
		if d := all[messages-1].At.Sub(all[0].At); d > time.Second {
			t.Errorf("the last refusal goes %s after the first, want all of them with their pages", d)
		}
	})
}

func TestSessionMail_HB4_OnlyAReceiptThatMovesThePlaceSettles(t *testing.T) {
	t.Parallel()
	const hidden = 300
	playsMail(t, "behind three hundred pages of hidden copies", func(t *testing.T, r *mailRig) {
		r.hasList(topicOne)
		r.svc.with(func() { r.svc.seq = hidden })
		r.svc.stores("visible")
		r.svc.treats(pagesWithoutACopy(1, hidden)(r))
		begun := time.Now()
		r.start()
		after(time.Minute)
		r.goesWithoutAPause(native.SessionCallVerbReceipt, hidden/2, begun)
		of := func(verb string) mailRequest {
			all := slices.DeleteFunc(r.callsOfTheMail(begun), func(q mailRequest) bool { return q.Verb != verb })
			return all[len(all)-1]
		}
		if d := of(native.SessionCallVerbReceipt).At.Sub(of(native.SessionCallVerbMail).At); d > time.Second {
			t.Errorf("the last receipt goes %s after the last page, want it with that page", d)
		}
		r.svc.placeIs(hidden + 1)
	})
	playsMail(t, "not where the service names the same place each time", func(t *testing.T, r *mailRig) {
		const minutes = 10
		pages := pagesWithoutACopy(1, math.MaxInt32)(r)
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if q.Verb != native.SessionCallVerbReceipt {
				return pages(q, n)
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				return must(native.EncodeSessionReceiptAnswer(native.SessionCallAnswer[native.SessionPlaces]{RequestID: q.id, Result: &native.SessionPlaces{
					MailboxID: r.svc.store, LogID: r.svc.log, Places: map[string]native.SessionPlace{mySession: {Seq: 1, LogID: r.svc.log, LogSeq: 10}},
				}}))
			}}
		})
		r.hasList(topicOne)
		r.start()
		after(minutes * time.Minute)
		if n, most := len(r.svc.sent(native.SessionCallVerbReceipt)), callsInARow+minutes*callsAMinute+callsOfTheStart; n < callsInARow || n > most {
			t.Errorf("%d receipts go in ten minutes, want %d to %d", n, callsInARow, most)
		}
	})
}

func TestSessionMail_HB4_BehindTheFurthestPlaceOnlyANewMessageSettles(t *testing.T) {
	t.Parallel()
	pushes := func(r *mailRig, parcel int, isDamaged bool) {
		is := r.svc.state()
		header, raw := r.svc.liveText(is.parcels[parcel].copy, is.conn.rights)
		if isDamaged {
			delete(header, native.HeaderMessageID)
		}
		is.conn.brings(header, raw)
	}
	playsMail(t, "two hundred messages come to light there", func(t *testing.T, r *mailRig) {
		const hidden = 200
		r.host.answersWith(func(i *mailItem) *nativeclient.Answer {
			if i.Text == "held" {
				return nil
			}
			return &nativeclient.Handled
		})
		r.svc.pageMost = 1
		r.signedIn(topicOne)
		r.svc.stores("held")
		r.svc.with(func() { r.svc.liveDead = true })
		for i := range hidden {
			r.svc.stores(fmt.Sprint("m", i))
			r.svc.with(func() { r.svc.parcels[i+1].hidden = true })
		}
		after(3 * time.Minute)
		r.svc.with(func() {
			for _, p := range r.svc.parcels {
				p.hidden = false
			}
		})
		begun := time.Now()
		pushes(r, 1, false)
		after(time.Minute)
		r.goesWithoutAPause(native.SessionCallVerbMail, hidden, begun)
		if n := len(r.host.texts()); n != hidden+1 {
			t.Errorf("the host has %d messages, want each of the %d once", n, hidden+1)
		}
	})
	playsMail(t, "each push brings the page with the message that the host has", func(t *testing.T, r *mailRig) {
		const minutes = 10
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("held")
		after(time.Second)
		begun := time.Now()
		for range minutes * 60 * 5 {
			pushes(r, 0, true)
			after(200 * time.Millisecond)
		}
		reads := slices.DeleteFunc(r.callsOfTheMail(begun), func(q mailRequest) bool { return q.Verb != native.SessionCallVerbMail })
		if n, most := len(reads), callsInARow+minutes*callsAMinute+callsOfTheStart; n < callsInARow || n > most {
			t.Errorf("%d reads go for pages with nothing new, want %d to %d", n, callsInARow, most)
		}
		r.host.got("held")
	})
}

func TestSessionMail_HB4_APageThatSaysMoreAndGetsNoFurtherIsNoAnswer(t *testing.T) {
	t.Parallel()
	playsMail(t, "for ten minutes", func(t *testing.T, r *mailRig) {
		const place = 40
		r.hasList(topicOne)
		r.svc.with(func() { r.svc.seq = place })
		r.svc.stores("behind it")
		first, later := pagesWithoutACopy(place, place)(r), pagesWithoutACopy(0, place)(r)
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if _, isLater := q.mail.After[mySession]; !isLater {
				return first(q, n)
			}
			return later(q, n)
		})
		r.start()
		after(10 * time.Minute)
		reads := r.svc.sent(native.SessionCallVerbMail)
		if n := len(reads); n < 10 || n > growingCalls {
			t.Fatalf("%d reads go in ten minutes, want growing pauses between them: 10 to %d", n, growingCalls)
		}
		for i := 2; i < len(reads); i++ {
			if d := reads[i].At.Sub(reads[i-1].At); d < 5*time.Second {
				t.Errorf("read %d goes %s after the one before it, want it after 5 seconds at least", i+1, d)
			}
		}
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 1 || !still[0].Since.Equal(reads[1].At) {
			t.Errorf("the host hears %+v, want once that the mail stands still since %s", still, reads[1].At)
		}
		r.svc.treats(nil)
		after(time.Minute)
		r.host.got("behind it")
	})
}

func TestSessionMail_HB4_ANewConnectionWaitsForNoCallsBeforeIt(t *testing.T) {
	t.Parallel()
	playsMail(t, "everything is owed", func(t *testing.T, r *mailRig) {
		r.goesRoundUntilACallWaits(aNewMailboxWithEveryAnswer)
		r.svc.with(func() {
			r.svc.storesAnother(r.svc.under)
			r.svc.store = "mailbox-last"
		})
		r.breaks()
		after(20 * time.Second)
		conn := r.svc.state().conn
		all := r.callsOfTheMail(conn.at)
		for _, verb := range []string{native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt} {
			if !slices.ContainsFunc(all, func(q mailRequest) bool { return q.Verb == verb }) {
				t.Fatalf("no %s goes on the new connection", verb)
			}
		}
		if d := all[len(all)-1].At.Sub(conn.at); d > time.Second {
			t.Errorf("the last call goes %s after the connection stands, want each at once", d)
		}
	})
}

func TestSessionMail_HB4_TheEndHasACountOfItsOwn(t *testing.T) {
	t.Parallel()
	const bound = 40 * time.Second
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
		r.host.answersWith(nil)
		r.signedIn(topicOne)
		r.svc.stores("refused")
		after(time.Second)
		r.svc.treats(func(q mailRequest, n int) *mailTreatment {
			if q.Verb != native.SessionCallVerbMail {
				return nil
			}
			return &mailTreatment{answer: func(q mailRequest) []byte {
				if q.mail.MailboxID != "" {
					r.svc.store, r.svc.parcels = fmt.Sprint("another-", n), nil
					return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: r.svc.store}}))
				}
				return must(native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: q.id, Result: &native.SessionMailPage{
					MailboxID: r.svc.store, LogID: r.svc.log, More: true, Through: map[string]native.SessionPlace{mySession: {LogID: r.svc.log}},
				}}))
			}}
		})
		r.breaks()
		for r.svc.state().conn.number == 1 {
			time.Sleep(time.Millisecond)
		}
		reads := len(r.svc.sent(native.SessionCallVerbMail))
		ctx, cancel := context.WithTimeout(context.Background(), bound)
		defer cancel()
		r.ends(ctx, forGood)
		r.host.nth(1).answer(nativeclient.Never)
		after(bound)
		if n, most := len(r.svc.sent(native.SessionCallVerbMail))-reads, callsInARow+callsAMinute+callsOfTheStart; n < 10 || n > most {
			t.Errorf("%d reads go while the session ends, want 10 to %d", n, most)
		}
	})
}

func TestSessionMail_HB4_TheEndWaitsForNoCallsBeforeIt(t *testing.T) {
	t.Parallel()
	eachEnd(t, func(t *testing.T, r *mailRig, forGood bool, _ []string) {
		r.goesRoundUntilACallWaits(aNewMailboxWithEveryAnswer)
		e := r.ends(context.Background(), forGood)
		after(time.Minute)
		if d := e.lasts(); d > 2*time.Second {
			t.Errorf("the end lasts %s, want it over with its answers", d)
		}
	})
}
