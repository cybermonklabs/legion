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

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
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
		"more with every page, and a known message under a higher number": aKnownMessageUnderAHigherNumberEachTime,
		"more with every page, no message, and one number further":        pagesWithoutACopy(1, math.MaxInt32),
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
	all := slices.DeleteFunc(r.callsOfTheMail(from), func(q mailRequest) bool { return q.Verb != verb })
	if len(all) < least {
		r.t.Fatalf("%d calls of %s go, want %d or more", len(all), verb, least)
	}
	for i := 1; i < least; i++ {
		if d := all[i].At.Sub(all[i-1].At); d > 3*lag {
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
		round mailRound
		due   []string
	}{
		"lists for a topic that waits a second each time": {aTopicInLaterForASecond, []string{mail, receipt}},
		"lists that hear changed and stored in turn":      {all["two removals with every changed, and none with every stored"], []string{mail, receipt}},
		"reads that bring a known message":                {aKnownMessageUnderAHigherNumberEachTime, []string{list, receipt}},
		"calls that each hear of a new mailbox":           {aNewMailboxWithEveryAnswer, []string{list}},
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
			r.untilACallWaits()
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
				t.Errorf("no %s goes on the new connection", verb)
			}
		}
		if d := all[len(all)-1].At.Sub(conn.at); d > time.Second {
			t.Errorf("the last call goes %s after the connection stands, want each at once", d)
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
