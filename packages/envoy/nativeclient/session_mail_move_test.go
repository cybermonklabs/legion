package nativeclient_test

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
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

func TestSessionMail_MV6_AnUnknownPathIsAskedForAgain(t *testing.T) {
	t.Parallel()
	playsMail(t, "the token names no path for ten minutes", func(t *testing.T, r *mailRig) {
		from, tries := time.Now(), []time.Duration(nil)
		r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
			if tries = append(tries, time.Since(from)); time.Since(from) < 10*time.Minute {
				return nil, fmt.Errorf("the record of the session cannot be read: %w", nativeclient.ErrPathUnknown)
			}
			return r.svc.dial(ctx, rights, events)
		}
		r.hasList(topicOne)
		r.svc.stores("one")
		r.start()
		after(11 * time.Minute)
		r.host.got("one")
		if told := r.host.hears(nativeclient.WordOldPath); len(told) != 0 {
			t.Errorf("the host hears %+v, want no word on the old path", told)
		}
		for i, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
			if d := tries[i+1] - tries[i]; d < pause || d > pause*5/4 {
				t.Errorf("the host is asked for a connection after %s, want the pause %d to take %s and a quarter more at most", tries, i+1, pause)
			}
		}
	})
}
