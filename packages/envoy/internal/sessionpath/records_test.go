package sessionpath_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/sessionpath"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const session = "ses_moved"

func TestEachRecordAnswersForItsSession(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_other")
	put := func(changes ...func(*native.Transfer)) func(string) {
		return func(sessionID string) { h.putRecord(sessionID, changes...) }
	}
	old, open := sessionpath.Answer{Side: sessionpath.Old}, sessionpath.Answer{Side: sessionpath.NotOld, Moved: true}
	unread, saysUnknown := sessionpath.Answer{Lack: sessionpath.LacksRead}, sessionpath.Answer{Lack: sessionpath.LacksSide}
	noPlace := sessionpath.Answer{Side: sessionpath.Old, NoPlace: true}
	back := func(stay uint64) sessionpath.Answer {
		return sessionpath.Answer{Side: sessionpath.Old, Moved: true, CameBack: true, Back: sessionpath.Return{Stay: stay, Start: 41, Log: record("").Log}}
	}
	newSide, deleted := sessionpath.Answer{Side: sessionpath.NotOld, Moved: true, HandedOver: true}, sessionpath.Answer{Side: sessionpath.NotOld, Moved: true, HandedOver: true, Delete: true}
	for sessionID, row := range map[string]struct {
		put  func(sessionID string)
		want sessionpath.Answer
	}{
		"ses_without_a_record":  {func(string) {}, old},
		"ses.no.key":            {func(string) {}, old},
		"ses_open":              {put(), open},
		"ses_on_its_way":        {put(went(native.SideNative, morning)), open},
		"ses_on_its_way_back":   {put(went(native.SideLegacy, morning)), open},
		"ses_delete":            {put(deletes), deleted},
		"ses_new_side":          {put(closed, went(native.SideNative, morning)), newSide},
		"ses_back":              {put(closed, went(native.SideLegacy, morning), kept), sessionpath.Answer{Side: sessionpath.Old, Moved: true, CameBack: true}},
		"ses_back_no_place":     {put(closed, went(native.SideLegacy, morning)), sessionpath.Answer{Side: sessionpath.Old, Moved: true, CameBack: true, NoPlace: true}},
		"ses_given_up":          {put(closed, kept), old},
		"ses_given_up_no_place": {put(closed), noPlace},
		"ses_back_from_new":     {put(closed, went(native.SideLegacy, morning), startsOnTheOldSide), back(1)},
		"ses_turned_round":      {put(closed, went(native.SideLegacy, morning), startsOnTheOldSide, func(r *native.Transfer) { r.To, r.Change.Place, r.Change.Continues = native.SideNative, 4, 2 }), back(2)},
		"ses_going_back":        {put(func(r *native.Transfer) { r.To = native.SideLegacy }), sessionpath.Answer{Side: sessionpath.NotOld, Moved: true, GoesBack: true}},
		"ses_moves_again":       {put(went(native.SideNative, morning), afterAWayBack), open},
		"ses_unknown":           {put(func(r *native.Transfer) { *r = native.Transfer{State: native.TransferUnknown, SessionID: r.SessionID} }), saysUnknown},
		"ses_damaged":           {func(sessionID string) { h.put(sessionID, []byte("{")) }, unread},
		"ses_wrong_name":        {func(sessionID string) { h.put(sessionID, encoded(t, record("ses_other"))) }, unread},
		"ses_not_returned":      {func(sessionID string) { h.damage(h.putRecord(sessionID)) }, unread},
		"ses_deleted_key": {func(sessionID string) {
			h.putRecord(sessionID)
			h.deleteKey(sessionID)
		}, old},
	} {
		row.put(sessionID)
		require.Equal(t, row.want, h.Ask(h.ctx, sessionID, nil), sessionID)
		if row.want != old {
			require.Equal(t, row.want, h.Last(sessionID, nil), "%s from memory", sessionID)
		}
		require.Equal(t, row.want.Back, h.Returned(sessionID), sessionID)
	}
	change, err := h.ReadReturn(h.ctx, "ses_back_from_new")
	require.NoError(t, err)
	require.Equal(t, []string{topic}, change.Start.Topics)
	require.False(t, h.ReturnTellsMore("ses_back_from_new", time.Time{}, time.Time{}), "the record names no loss")
	h.putRecord("ses_back_from_new", closed, went(native.SideLegacy, morning), startsOnTheOldSide, func(r *native.Transfer) {
		r.Change.Start.Lost = []native.TransferLoss{{Since: morning}}
	})
	h.Ask(h.ctx, "ses_back_from_new", nil)
	require.True(t, h.ReturnTellsMore("ses_back_from_new", time.Time{}, time.Time{}), "a loss that no letter told of")
	require.False(t, h.ReturnTellsMore("ses_back_from_new", morning, time.Time{}), "a loss that the letter told of")
	require.False(t, h.ReturnTellsMore("ses_without_a_record", time.Time{}, time.Time{}))
	require.False(t, h.ReturnTellsMore("ses_open", time.Time{}, time.Time{}))
	_, err = h.ReadReturn(h.ctx, "ses_open")
	require.ErrorIs(t, err, sessionpath.ErrNotReturned)
	require.NotContains(t, h.log.String(), topic)
}

func TestAReadWithoutAnAnswer(t *testing.T) {
	served, notKnown := sessionpath.Answer{Side: sessionpath.Old}, sessionpath.Answer{Lack: sessionpath.LacksRead, Unanswered: true}
	unread := sessionpath.Answer{Side: sessionpath.Old, Unread: true, Unanswered: true}
	for name, row := range map[string]struct {
		fails         func(context.Context, string) error
		bucket        bool
		first, second sessionpath.Answer
	}{
		"the store is down":     {down, true, notKnown, notKnown},
		"the right is missing":  {denied, true, served, notKnown},
		"the bucket is missing": {nil, false, served, notKnown},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			if row.bucket {
				h.makeBucket("one")
			}
			h.fails(row.fails)
			require.Equal(t, row.first, h.Ask(h.ctx, session, nil), "before the first good read")
			never := h.Ask(h.ctx, session, moved("legacy", 0))
			require.Equal(t, sessionpath.Old, never.Side)
			require.Equal(t, row.first != served, never.Unread)

			h.fails(nil)
			h.makeBucket("one")
			require.Equal(t, served, h.Ask(h.ctx, session, nil))
			h.fails(row.fails)
			if !row.bucket {
				require.NoError(t, h.js.DeleteStream(h.ctx, bucket))
			}
			require.Equal(t, row.second, h.Ask(h.ctx, session, nil), "after a good read")
			require.Equal(t, unread, h.Ask(h.ctx, session, moved("legacy", 0)))
		})
	}
}

func TestAnAnswerThatStandsFromAnEarlierReadSaysThatNothingWasReadNow(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord(session)
	require.Equal(t, sessionpath.Answer{Side: sessionpath.NotOld, Moved: true}, h.Ask(h.ctx, session, nil))
	h.fails(down)
	require.Equal(t, sessionpath.Answer{Side: sessionpath.NotOld, Lack: sessionpath.LacksRead, Unanswered: true}, h.Ask(h.ctx, session, nil))
}

func TestAReadThatHangsEndsAfterTwoSeconds(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord(session)
	require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, session, nil).Side)
	h.fails(hangs)
	answers := make(chan sessionpath.Answer, 2)
	limit := h.clock.Now().Add(2 * time.Second)
	for _, sessionID := range []string{session, "ses_other"} {
		go func() { answers <- h.Ask(h.ctx, sessionID, nil) }()
	}
	h.clock.AwaitArmedCountAt(t, "both reads' ends", limit, 2)
	require.Equal(t, sessionpath.NotOld, h.Last(session, nil).Side, "memory answers while a read hangs")
	h.clock.Advance(2 * time.Second)
	require.ElementsMatch(t, []sessionpath.Side{sessionpath.NotOld, sessionpath.NotKnown}, []sessionpath.Side{(<-answers).Side, (<-answers).Side})
}

func TestAnOlderReadDoesNotReplaceANewerOne(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord(session, closed, kept)
	h.set(func() {
		h.answered = func(string) {
			h.set(func() { h.answered = nil })
			h.putRecord(session)
			require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, session, nil).Side)
		}
	})
	require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, session, nil).Side)
	require.Equal(t, sessionpath.NotOld, h.Last(session, nil).Side)
}

func TestAReadFromBeforeARestoreDoesNotCountAfterIt(t *testing.T) {
	for _, late := range []string{"once the look has read the record", "before the look has read the record"} {
		t.Run(late, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.putRecord("ses_other")
			h.putRecord(session)
			h.run()
			answered, goesOn := make(chan struct{}), make(chan struct{})
			h.set(func() {
				h.answered = func(string) {
					h.set(func() { h.answered = nil })
					close(answered)
					<-goesOn
				}
			})
			side := make(chan sessionpath.Side, 1)
			go func() { side <- h.Ask(h.ctx, session, nil).Side }()
			<-answered
			h.makeBucket("two")
			h.putRecord(session, closed, kept)
			if late == "once the look has read the record" {
				h.look()
				close(goesOn)
				require.Equal(t, sessionpath.Old, <-side)
			} else {
				h.fails(func(_ context.Context, subject string) error {
					if subject == readsValue {
						h.fails(nil)
						close(goesOn)
						side <- <-side
					}
					return nil
				})
				h.look()
			}
			require.Equal(t, sessionpath.Old, h.Last(session, nil).Side)
		})
	}
}

func TestWhatTheProgramNamesHoldsUntilAnotherAnswerOrRecord(t *testing.T) {
	h := newHub(t)
	h.makeBucket("")
	h.putRecord("ses_given_up", closed, kept)
	h.run()
	for _, sessionID := range []string{"ses_without_a_record", "ses_given_up"} {
		side := func(told *sessionpath.Told) sessionpath.Side { return h.Ask(h.ctx, sessionID, told).Side }
		require.Equal(t, sessionpath.Old, side(nil), sessionID)
		require.Equal(t, sessionpath.NotOld, side(moved("native", 1)), sessionID)
		require.Equal(t, sessionpath.NotOld, side(nil), sessionID)
		h.look()
		require.Equal(t, sessionpath.NotOld, h.Last(sessionID, nil).Side, "%s after another look", sessionID)
		require.Equal(t, sessionpath.NotOld, side(moved("legacy", 2)), sessionID)
		require.Equal(t, sessionpath.Old, side(moved("legacy", 0)), sessionID)
		require.Equal(t, sessionpath.Old, side(nil), sessionID)

		require.Equal(t, sessionpath.NotOld, side(path("ended")), sessionID)
		h.putRecord(sessionID, closed, kept)
		require.Equal(t, sessionpath.Old, side(nil), "%s with another record", sessionID)
	}
}

func TestARecordThatHoldsASessionBackIsLoggedOnce(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_open")
	h.putRecord("ses_closed", closed, kept)
	h.put("ses_damaged", []byte("{"))
	h.run()
	h.look()
	h.Ask(h.ctx, "ses_open", nil)
	for part, times := range map[string]int{"session=ses_open record=open": 1, "session=ses_damaged record=unreadable": 1, "ses_closed": 0, topic: 0} {
		require.Equal(t, times, h.lines(part), "%s in\n%s", part, h.log)
	}
	require.Equal(t, 1, strings.Count(h.log.String(), "every record"))
}

func TestAProgramThatStillAsksForTheOldPathLongAfterTheMoveEndedIsCounted(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	const stays, batch = "ses_never_changes_over", 100
	moved := []string{stays}
	for i := range batch {
		moved = append(moved, fmt.Sprintf("ses_of_the_batch_%03d", i))
	}
	for _, sessionID := range moved {
		h.putRecord(sessionID, closed, went(native.SideNative, morning))
		require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, sessionID, nil).Side)
	}
	h.putRecord("ses_open")
	require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, "ses_open", nil).Side)
	late := func() int { return h.Measure().AskLate }

	h.clock.Advance(sessionpath.LateAfter - time.Minute)
	for _, sessionID := range moved {
		h.Refused(sessionID)
	}
	require.Zero(t, late(), "a batch of %d whose programs ask within their 30 minutes", batch)

	h.clock.Advance(2 * time.Minute)
	h.Refused(stays)
	h.Refused(stays)
	h.Refused("ses_open")
	h.Refused("ses_without_a_record")
	require.Equal(t, 1, late(), "the one session whose program still asks")
	require.Equal(t, 1, h.lines("session="+stays), "the session is named once while it counts:\n%s", h.log)

	h.startAnew()
	require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, stays, nil).Side)
	h.Refused(stays)
	require.Equal(t, 1, late(), "a listener that starts anew counts from the record's own time")

	h.clock.Advance(5 * time.Minute)
	require.Zero(t, late(), "a session that no longer asks")

	h.Refused(stays)
	require.Equal(t, 1, late())
	h.putRecord(stays, closed, went(native.SideLegacy, morning), kept)
	require.Equal(t, sessionpath.Old, h.Ask(h.ctx, stays, nil).Side)
	require.Zero(t, late(), "a session that went back to the old path")
}

func TestAWayBackThatWasRefusedBeginsNoNewThirtyMinutes(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	changed := went(native.SideNative, h.clock.Now().Add(-sessionpath.LateAfter-time.Minute))
	h.putRecord("ses_moved_just_now", closed, changed)
	h.putRecord("ses_path_set_by_hand", closed, changed, func(r *native.Transfer) { r.Change.TransferID = strings.Repeat("e", 32) })
	h.putRecord("ses_way_back_refused", closed, changed, func(r *native.Transfer) {
		r.TransferID, r.To = strings.Repeat("e", 32), native.SideLegacy
	})
	for _, row := range []struct {
		sessionID string
		late      int
	}{{"ses_moved_just_now", 0}, {"ses_path_set_by_hand", 0}, {"ses_way_back_refused", 1}} {
		require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, row.sessionID, nil).Side, row.sessionID)
		h.Refused(row.sessionID)
		require.Equal(t, row.late, h.Measure().AskLate, row.sessionID)
	}
}

func (h *hub) askUntil(limit time.Duration) sessionpath.Answer {
	h.t.Helper()
	answered := make(chan sessionpath.Answer, 1)
	at := h.clock.Now().Add(limit)
	go func() { answered <- h.Ask(h.ctx, "ses_asks", nil) }()
	h.clock.AwaitArmedAt(h.t, "the end of the read", at)
	h.clock.Advance(limit)
	return <-answered
}

func TestASilentStoreIsWaitedForBrieflyUntilItAnswersAgain(t *testing.T) {
	for name, answers := range map[string]func(*hub){
		"a single read": func(h *hub) { h.Ask(h.ctx, "ses_other", nil) },
		"the scan":      func(h *hub) { h.lookNow() },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.run()
			h.fails(hangs)
			for _, limit := range []time.Duration{2 * time.Second, 200 * time.Millisecond, 200 * time.Millisecond} {
				require.Equal(t, sessionpath.NotKnown, h.askUntil(limit).Side)
			}
			h.fails(nil)
			answers(h)
			h.fails(hangs)
			require.Equal(t, sessionpath.NotKnown, h.askUntil(2*time.Second).Side)
		})
	}
}
