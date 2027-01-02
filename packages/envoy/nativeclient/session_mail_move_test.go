package nativeclient_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (r *mailRig) startsNamed() (numbers []string) {
	for _, q := range r.svc.sent(native.SessionCallVerbList) {
		if !q.list.Start {
			continue
		}
		number := "none"
		if q.list.PathChange != nil {
			number = fmt.Sprint(*q.list.PathChange)
		}
		numbers = append(numbers, number)
	}
	return numbers
}

func TestSessionMail_MV1_AfterSixMinutesTheChangesOfTheOldSideGoOn(t *testing.T) {
	t.Parallel()
	playsMail(t, "the old side is through then", func(t *testing.T, r *mailRig) {
		r.host.follows = []string{topicOne, topicTwo}
		r.wishesBeforeTheStart(topicTwo, true)
		r.svc.with(func() { r.svc.added = []string{topicTwo} })
		through := time.Now().Add(6 * time.Minute)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			isCall := q.Verb == native.SessionCallVerbList || q.Verb == native.SessionCallVerbMail
			if isCall && time.Now().Before(through) {
				return &mailTreatment{answer: tryAgain(20 * time.Second)}
			}
			return nil
		})
		number := uint64(4)
		r.config.Rights.PathChange = &number
		r.start()
		after(3 * time.Minute)
		if still := r.host.hears(nativeclient.WordMailStill); len(still) != 1 {
			t.Errorf("in the first three minutes the host hears %+v, want once that the mail stands still", still)
		}
		after(4 * time.Minute)
		r.svc.follows(topicOne)
		if moves := r.host.hears(nativeclient.WordMailMoves); len(moves) != 1 {
			t.Errorf("the host hears %+v once the old side is through, want once that the mail moves", moves)
		}
		if numbers := r.startsNamed(); slices.ContainsFunc(numbers, func(n string) bool { return n != "4" }) {
			t.Errorf("the starts name the moves %q, want 4 in each", numbers)
		}
	})
}

func TestSessionMail_MV1_WhatWaitedThroughTheMoveComesOnce(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]bool{"the connection stands": false, "it breaks in the wait and between two messages": true} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			r.host.follows = []string{topicOne}
			var want []string
			for n := range 25 {
				want = append(want, fmt.Sprint("m", n+1))
				r.svc.stores(want[n])
			}
			began := time.Now()
			r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
				since := time.Since(began)
				if q.Verb == native.SessionCallVerbList && since < 5*time.Minute || q.Verb == native.SessionCallVerbMail && since < 6*time.Minute {
					return &mailTreatment{answer: tryAgain(20 * time.Second)}
				}
				return nil
			})
			r.host.answersWith(func(*mailItem) *nativeclient.Answer {
				if breaks && len(r.host.texts()) == 10 {
					r.breaks()
				}
				return &nativeclient.Handled
			})
			number := uint64(4)
			r.config.Rights.PathChange = &number
			r.start()
			after(3 * time.Minute)
			if breaks {
				r.breaks()
			}
			after(3*time.Minute - time.Second)
			r.host.got()
			after(2 * time.Minute)
			r.host.got(want...)
			r.svc.stores("new")
			after(time.Minute)
			r.host.got(append(want, "new")...)
			r.svc.placeIs(26)
		})
	}
}

func TestSessionMail_MV4_ANewerTokenBringsTheNumberOfTheLastMove(t *testing.T) {
	t.Parallel()
	playsMail(t, "the first token is from before the move", func(t *testing.T, r *mailRig) {
		older, newer := uint64(3), uint64(4)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbList && (q.list.PathChange == nil || *q.list.PathChange != newer) {
				return &mailTreatment{answer: tryAgain(10 * time.Second)}
			}
			return nil
		})
		r.hasList(topicOne)
		r.start()
		after(25 * time.Second)
		r.config.Rights.PathChange = &older
		r.SetRights(r.config.Rights)
		after(25 * time.Second)
		r.config.Rights.PathChange = &newer
		r.SetRights(r.config.Rights)
		after(25 * time.Second)
		numbers := slices.Compact(r.startsNamed())
		if !slices.Equal(numbers, []string{"none", "3", "4"}) {
			t.Errorf("the starts name the moves %q, want none, then 3, then 4", numbers)
		}
		r.svc.stores("one")
		after(time.Second)
		r.host.got("one")
	})
}

func TestSessionMail_MV4_ANumberThatComesWithADialCounts(t *testing.T) {
	t.Parallel()
	playsMail(t, "the token for the connection is the newer one", func(t *testing.T, r *mailRig) {
		older, newer := uint64(3), uint64(4)
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			if q.Verb == native.SessionCallVerbList && (q.list.PathChange == nil || *q.list.PathChange != newer) {
				return &mailTreatment{answer: tryAgain(10 * time.Second)}
			}
			return nil
		})
		r.config.Rights.PathChange = &older
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			fresh := rights
			fresh.PathChange = &newer
			r.SetRights(fresh)
			return r.svc.dial(ctx, rights, events)
		}
		r.hasList(topicOne)
		r.start()
		after(25 * time.Second)
		if numbers := slices.Compact(r.startsNamed()); !slices.Equal(numbers, []string{"4"}) {
			t.Errorf("the starts name the moves %q, want 4 alone", numbers)
		}
		r.svc.stores("one")
		after(time.Second)
		r.host.got("one")
	})
}

func TestSessionMail_MV5_BackOnTheOldPathTheConnectionIsTheLastOne(t *testing.T) {
	t.Parallel()
	playsMail(t, "three messages are open", func(t *testing.T, r *mailRig) {
		var isOld atomic.Bool
		var dials atomic.Int64
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			if dials.Add(1); isOld.Load() {
				return nil, nativeclient.ErrOldPath
			}
			return r.svc.dial(ctx, rights, events)
		}
		r.host.answersWith(func(*mailItem) *nativeclient.Answer { return nil })
		r.signedIn(topicOne)
		for _, text := range []string{"one", "two", "three"} {
			r.svc.stores(text)
		}
		after(time.Second)
		isOld.Store(true)
		r.host.nth(1).answer(nativeclient.Handled)
		r.svc.stores("four")
		after(10 * time.Second)
		r.host.got("one", "two", "three", "four")
		r.svc.placeIs(1)
		if told := r.host.hears(nativeclient.WordOldPath); len(told) != 0 {
			t.Fatalf("the host hears %+v while the connection stands", told)
		}
		r.svc.treats(func(q mailRequest, _ int) *mailTreatment {
			return &mailTreatment{loseRequest: q.Verb == native.SessionCallVerbList}
		})
		r.wishes(topicOne, true)
		after(time.Second)
		r.breaks()
		after(time.Hour)
		if told := r.host.hears(nativeclient.WordOldPath); len(told) != 1 || dials.Load() != 2 {
			t.Errorf("the host hears %+v and %d dials went out, want the word once after one more dial", told, dials.Load())
		}
		if still := r.host.hears(nativeclient.WordMailStill, nativeclient.WordStill, nativeclient.WordTopicsWait); len(still) != 0 {
			t.Errorf("the host hears %+v of a session that is on the old path", still)
		}
		if disk, _ := r.host.stored(); len(disk.Changes) != 1 || !disk.Changes[0].Ends {
			t.Errorf("the host has the changes %+v without an answer, want the end of the topic", disk.Changes)
		}
	})
}

func TestSessionMail_MV5_BackOnTheOldPathNothingMoreComesByThisOne(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]nativeclient.Answer{"the open ones are handled": nativeclient.Handled, "the open ones are put off": nativeclient.NotNow} {
		playsMail(t, name, func(t *testing.T, r *mailRig) {
			var isOld atomic.Bool
			r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
				if isOld.Load() {
					return nil, nativeclient.ErrOldPath
				}
				return r.svc.dial(ctx, rights, events)
			}
			r.host.answersWith(func(*mailItem) *nativeclient.Answer { return nil })
			var stored []string
			for n := range 25 {
				stored = append(stored, fmt.Sprint("m", n+1))
				r.svc.stores(stored[n])
			}
			r.signedIn(topicOne)
			r.host.got(stored[:16]...)
			isOld.Store(true)
			r.breaks()
			after(10 * time.Second)
			if told := r.host.hears(nativeclient.WordOldPath); len(told) != 1 {
				t.Fatalf("the host hears %+v, want once that the session is on the old path", told)
			}
			for n := range 16 {
				r.host.nth(n + 1).answer(answer)
				after(time.Second)
			}
			after(time.Hour)
			r.host.got(stored[:16]...)
		})
	}
}

func TestSessionMail_MV6_AnUnknownPathIsAskedForAgain(t *testing.T) {
	t.Parallel()
	playsMail(t, "the token names no path for ten minutes", func(t *testing.T, r *mailRig) {
		began := time.Now()
		var tries []time.Time
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			now := time.Now()
			tries = append(tries, now)
			unknown := nativeclient.ErrPathUnknown
			switch since := now.Sub(began); {
			case since < 6*time.Minute:
				unknown = &nativeclient.PathUnknownError{Reason: "try_again"}
			case since < 10*time.Minute:
				unknown = &nativeclient.PathUnknownError{Reason: "no_answer"}
			case since < 11*time.Minute || since >= 12*time.Minute:
				return r.svc.dial(ctx, rights, events)
			}
			return nil, fmt.Errorf("the record of the session cannot be read: %w", unknown)
		}
		hears := func(reasons ...string) {
			t.Helper()
			var want []nativeclient.Word
			for _, reason := range reasons {
				want = append(want, nativeclient.Word{Kind: nativeclient.WordPathUnknown, Reason: reason})
			}
			var got []nativeclient.Word
			for _, w := range r.host.hears(nativeclient.WordPathUnknown, nativeclient.WordOldPath, nativeclient.WordSignInRefused) {
				got = append(got, w.Word)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the host hears %+v of its path, want %+v", got, want)
			}
		}
		r.hasList(topicOne)
		r.svc.stores("one")
		r.start()
		after(time.Second)
		hears("try_again")
		after(5 * time.Minute)
		hears("try_again")
		after(6 * time.Minute)
		r.host.got("one")
		for i, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
			if d := tries[i+1].Sub(tries[i]); d < pause || d > pause*5/4 {
				t.Errorf("the host is asked for a connection at %s, want the pause %d to take %s and a quarter more at most", tries, i+1, pause)
			}
		}
		hears("try_again", "no_answer")
		r.breaks()
		after(2 * time.Minute)
		hears("try_again", "no_answer", "")
	})
}
