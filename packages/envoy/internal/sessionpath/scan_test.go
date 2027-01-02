package sessionpath_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (h *hub) sides(want map[string]sessionpath.Side) {
	h.t.Helper()
	for sessionID, side := range want {
		require.Equal(h.t, sideNames[side], sideNames[h.Last(sessionID, nil).Side], sessionID)
	}
}

func (h *hub) complete(want bool) {
	h.t.Helper()
	looked := h.clock.Now()
	require.Equal(h.t, want, h.Measure().Complete.Equal(looked), "the last complete look was at %s, and the last look at %s\n%s", h.Measure().Complete, looked, h.log)
}

func TestALookReadsWhatIsNew(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_a")
	h.putRecord("ses_b", closed, kept)
	h.run()
	require.Equal(t, []string{"ses_a", "ses_b"}, h.changed())
	h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.NotOld, "ses_b": sessionpath.Old, "ses_none": sessionpath.Old})
	h.complete(true)

	require.Empty(t, h.look())
	require.Equal(t, []string{readsInfo, readsValue}, h.requests(), "a look that finds nothing new")
	h.complete(true)

	h.putRecord("ses_a", closed, kept)
	h.putRecord("ses_c")
	require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, "ses_c", nil).Side)
	require.Equal(t, []string{"ses_a", "ses_c"}, h.look(), "also the record that a request has read first")
	h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.Old, "ses_c": sessionpath.NotOld})
	h.complete(true)
}

func TestTheScanStartsAnewAfterARestore(t *testing.T) {
	restored := func(id string) func(*hub) {
		return func(h *hub) {
			h.makeBucket(id)
			h.putRecord("ses_a", closed, kept)
		}
	}
	for name, row := range map[string]struct {
		restore  func(h *hub)
		anew     bool
		complete bool
	}{
		"another identity": {restored("two"), true, true},
		"another identity, and as many records": {func(h *hub) {
			restored("two")(h)
			for range 3 {
				h.putRecord("ses_d")
			}
		}, true, true},
		"no identity":                           {restored(""), true, false},
		"the same identity, and a lower number": {restored("one"), true, false},
		"another creation time alone": {func(h *hub) {
			h.set(func() { h.info = func(answer map[string]any) { answer["created"] = "2020-01-01T00:00:00Z" } })
		}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.putRecord("ses_a")
			h.putRecord("ses_b", closed, kept)
			h.putRecord("ses_c")
			h.run()
			h.complete(true)
			row.restore(h)
			changed := h.look()
			h.complete(row.complete)
			if !row.anew {
				require.Empty(t, changed)
				h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.NotOld, "ses_b": sessionpath.Old, "ses_c": sessionpath.NotOld})
				return
			}
			require.Subset(t, changed, []string{"ses_a", "ses_b", "ses_c"})
			h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.Old, "ses_b": sessionpath.Old, "ses_c": sessionpath.Old})
			h.look()
			h.complete(row.complete)
			h.fails(down)
			require.Equal(t, sessionpath.NotKnown, h.Ask(h.ctx, "ses_c", moved("legacy", 0)).Side, "its record was seen before the restore")
			require.Equal(t, sessionpath.Old, h.Ask(h.ctx, "ses_none", moved("legacy", 0)).Side)
		})
	}
	for _, session := range []string{"ses_b", "ses_new"} {
		t.Run("the same identity and a lower number, and then a move of "+session, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.putRecord("ses_a")
			h.putRecord("ses_b", closed, kept)
			h.putRecord("ses_c")
			h.run()
			h.makeBucket("one")
			h.putRecord("ses_a", closed, kept)
			h.look()
			h.putRecord(session)
			require.Equal(t, []string{session}, h.look())
			h.fails(down)
			require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, session, nil).Side)
		})
	}
	t.Run("no identity before it either, and as many records", func(t *testing.T) {
		h := newHub(t)
		h.makeBucket("")
		h.putRecord("ses_a")
		h.run()
		h.makeBucket("")
		h.putRecord("ses_a", closed, kept)
		h.look()
		h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.Old})
	})
	t.Run("the same identity, once the number has grown past the old one", func(t *testing.T) {
		h := newHub(t)
		h.makeBucket("one")
		h.putRecord("ses_a")
		h.putRecord("ses_b")
		h.run()
		h.makeBucket("one")
		h.putRecord("ses_a")
		h.look()
		h.complete(false)
		h.putRecord("ses_b")
		h.look()
		h.complete(true)
	})
}

func TestARecordThatIsNotReturnedHidesNoOther(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_a", closed, kept)
	bad := h.putRecord("ses_bad", closed, kept)
	h.putRecord("ses_c")
	h.damage(bad)
	h.run()
	require.Subset(t, h.changed(), []string{"ses_a", "ses_bad", "ses_c"})
	h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.Old, "ses_bad": sessionpath.NotKnown, "ses_c": sessionpath.NotOld, "ses_none": sessionpath.NotKnown})
	h.complete(false)

	h.putRecord("ses_d")
	require.Contains(t, h.look(), "ses_d")
	h.complete(false)
	h.heal()
	require.Equal(t, []string{"ses_bad"}, h.look())
	h.sides(map[string]sessionpath.Side{"ses_bad": sessionpath.Old, "ses_none": sessionpath.Old})
	h.complete(true)

	bad = h.putRecord("ses_a")
	h.putRecord("ses_e")
	h.damage(bad)
	h.look()
	h.complete(false)
	h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.NotKnown, "ses_e": sessionpath.NotOld})
	h.putRecord("ses_a", closed, kept)
	h.look()
	h.sides(map[string]sessionpath.Side{"ses_a": sessionpath.Old})
	h.complete(true)
}

func TestAListedRecordCountsAsSeenThoughItsReadGetsNoAnswer(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.run()
	h.complete(true)
	h.damage(h.putRecord("ses_listed"))
	infos := 0
	h.fails(func(ctx context.Context, subject string) error {
		if strings.Contains(subject, "STREAM.INFO") {
			infos++
		} else if listed := infos > 1; listed {
			return down(ctx, subject)
		}
		return nil
	})
	h.look()
	h.fails(down)
	require.Equal(t, sessionpath.NotKnown, h.Ask(h.ctx, "ses_listed", path("none")).Side)
	require.Equal(t, sessionpath.Old, h.Ask(h.ctx, "ses_never_listed", path("none")).Side)
}

func TestALastNumberThatNoRecordExplainsIsNoCompleteLook(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_a")
	h.run()
	h.complete(true)
	h.set(func() {
		h.info = func(answer map[string]any) { answer["state"].(map[string]any)["last_seq"] = 2 }
	})
	for range 2 {
		h.look()
		h.complete(false)
	}
	h.set(func() { h.info = nil })
	h.putRecord("ses_b")
	require.Contains(t, h.look(), "ses_b")
	h.complete(true)
}

func TestWhileTheLooksFailTheLastAnswerStands(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_open")
	h.putRecord("ses_back", closed, kept)
	h.run()
	complete := h.Measure().Complete
	h.fails(down)
	for range 2 {
		require.Empty(t, h.look())
		h.sides(map[string]sessionpath.Side{"ses_open": sessionpath.NotOld, "ses_back": sessionpath.Old, "ses_none": sessionpath.NotKnown})
		require.Equal(t, sessionpath.Answer{Side: sessionpath.Old, Unread: true}, h.Last("ses_none", moved("legacy", 0)))
		require.Equal(t, sessionpath.Answer{Side: sessionpath.Old, Unread: true}, h.Last("ses_none", noToken), "it had one whole scan")
		require.Equal(t, complete, h.Measure().Complete)
	}
	require.Equal(t, 1, h.lines("cannot be read"), h.log)
	h.fails(nil)
	h.look()
	h.complete(true)
	h.sides(map[string]sessionpath.Side{"ses_none": sessionpath.Old})
	require.Equal(t, 2, h.lines("every record"), h.log)
	h.fails(denied)
	require.Equal(t, sessionpath.Answer{Lack: sessionpath.LacksRead, Unanswered: true}, h.Ask(h.ctx, "ses_none", nil), "a look has read the store, so it is not one that was never there")
}

func TestALookDoesNotReplaceANewerRead(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.run()
	h.putRecord(session, closed, kept)
	h.set(func() {
		h.answered = func(subject string) {
			if subject != readsValue {
				return
			}
			h.set(func() { h.answered = nil })
			h.putRecord(session)
			assert.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, session, nil).Side)
			h.fails(func(context.Context, string) error {
				h.fails(nil)
				assert.Equal(t, sessionpath.NotOld, h.Last(session, nil).Side, "before the look reads on")
				return nil
			})
		}
	})
	h.look()
	require.Equal(t, sessionpath.NotOld, h.Last(session, nil).Side)
}

func TestAStoreThatWasNeverReadServesAsBefore(t *testing.T) {
	for name, row := range map[string]struct {
		prepare  func(h *hub)
		side     sessionpath.Side
		noBucket bool
	}{
		"no bucket":   {func(*hub) {}, sessionpath.Old, true},
		"no right":    {func(h *hub) { h.makeBucket("one"); h.fails(denied) }, sessionpath.Old, false},
		"no answer":   {func(h *hub) { h.makeBucket("one"); h.fails(down) }, sessionpath.NotKnown, false},
		"no complete": {func(h *hub) { h.makeBucket(""); h.putRecord("ses_a") }, sessionpath.NotKnown, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			row.prepare(h)
			h.run()
			for range 2 {
				h.sides(map[string]sessionpath.Side{session: row.side})
				m := h.Measure()
				require.True(t, m.Complete.IsZero())
				require.Equal(t, row.noBucket, m.NoBucket)
				h.look()
			}
		})
	}
}

func TestEachLookHandsOverTheSessionsWhoseConsumerMayGo(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_a", deletes)
	h.putRecord("ses_b")
	h.run()
	require.Subset(t, h.changed(), []string{"ses_a", "ses_b"})
	require.Equal(t, []string{"ses_a"}, h.look())
	h.fails(down)
	require.Equal(t, []string{"ses_a"}, h.look())
	h.fails(nil)
	h.putRecord("ses_a", closed, went(native.SideNative, morning))
	h.look()
	require.Empty(t, h.look())
}

func TestARecordWithoutATimeIsAsOldAsItsEntry(t *testing.T) {
	for what, value := range map[string][]byte{
		"it does not decode": []byte("{"),
		"it says unknown":    encoded(t, native.Transfer{State: native.TransferUnknown, SessionID: "ses_held"}),
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.run()
			h.put("ses_held", value)
			h.look()
			stream, err := h.js.Stream(h.ctx, bucket)
			require.NoError(t, err)
			stored, err := stream.GetLastMsgForSubject(h.ctx, keys+"ses_held")
			require.NoError(t, err)
			require.WithinDuration(t, stored.Time, h.Measure().Oldest, 0)
		})
	}
}

func TestTheMeasurementsOfMoves(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_closed", closed, went(native.SideNative, morning))
	h.run()
	started := h.Measure().Started
	require.Equal(t, sessionpath.Measurements{Started: started, Complete: started}, h.Measure())

	h.put("ses_damaged", []byte("{"))
	h.putRecord("ses_open", func(r *native.Transfer) { r.OpenedAt = morning.Add(time.Hour) })
	h.putRecord("ses_opened_first")
	h.putRecord("ses_back", closed, went(native.SideLegacy, morning.Add(2*time.Hour)), kept)
	h.putRecord("ses_back_first", closed, went(native.SideLegacy, morning), kept)
	h.look()
	require.WithinDuration(t, morning, h.Measure().Oldest, 0)
	require.WithinDuration(t, morning.Add(2*time.Hour), h.Measure().WentBack, 0)

	h.putRecord("ses_opened_first", closed, kept)
	h.putRecord("ses_back")
	h.look()
	require.WithinDuration(t, morning, h.Measure().Oldest, 0)
	require.WithinDuration(t, morning.Add(2*time.Hour), h.Measure().WentBack, 0, "the way back of a session that moves again")

	h.putRecord("ses_back", closed, went(native.SideLegacy, morning.Add(3*time.Hour)), startsOnTheOldSide, func(r *native.Transfer) {
		r.OpenedAt = morning.Add(-time.Hour)
		r.Change.Start.Back = &native.TransferBack{EndOwed: &native.TransferEndOwed{Stay: 1}}
	})
	h.putRecord("ses_moves_again", went(native.SideLegacy, morning.Add(3*time.Hour)), startsOnTheOldSide, func(r *native.Transfer) {
		r.To, r.Change.TransferID = native.SideNative, strings.Repeat("e", 32)
	})
	h.look()
	require.WithinDuration(t, morning.Add(2*time.Hour), h.Measure().WentBack, 0, "a move to the old side that somebody ordered")
	require.WithinDuration(t, morning.Add(-time.Hour), h.Measure().Oldest, 0, "a closed record that owes the end of the list on the new side")
	require.Equal(t, 1, h.lines("is still owed\" session=ses_back "), h.log.String())
}

func TestAListenerForgetsWhatAProgramNamedADayAgo(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.run()
	require.Equal(t, sessionpath.NotOld, h.Last(session, moved("native", 1)).Side)
	h.lookAfter(23 * time.Hour)
	h.sides(map[string]sessionpath.Side{session: sessionpath.NotOld})
	h.lookAfter(2 * time.Hour)
	h.sides(map[string]sessionpath.Side{session: sessionpath.Old})
}

func TestNoAnswerEndsWithTimeWhileTheSideIsNotKnown(t *testing.T) {
	sessions := []string{"ses_never", "ses_read_open", "ses_given_up"}
	for name, begin := range map[string]func(h *hub){
		"each read fails": func(h *hub) { h.fails(down) },
		"the records say unknown": func(h *hub) {
			for _, sessionID := range sessions {
				h.put(sessionID, encoded(h.t, native.Transfer{State: native.TransferUnknown, SessionID: sessionID}))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.putRecord("ses_given_up", closed, kept)
			h.run()
			h.putRecord("ses_read_open")
			h.Ask(h.ctx, "ses_read_open", nil)
			begin(h)
			h.look()
			answers := func() map[string][]sessionpath.Answer {
				all := map[string][]sessionpath.Answer{}
				for _, sessionID := range sessions {
					for _, told := range []*sessionpath.Told{nil, noToken, path("none"), moved("legacy", 0), moved("legacy", 2)} {
						all[sessionID] = append(all[sessionID], h.Ask(h.ctx, sessionID, told), h.Last(sessionID, told))
					}
				}
				return all
			}
			before := answers()
			for _, withRecord := range sessions[1:] {
				require.NotEqual(t, sessionpath.Old, h.Ask(h.ctx, withRecord, moved("legacy", 0)).Side, withRecord)
			}
			h.lookAfter(25 * time.Hour)
			require.Equal(t, before, answers())
		})
	}
}

func (h *hub) lookNow() *sessionpath.Look {
	h.t.Helper()
	look := h.LookNow()
	h.clock.AwaitArmedAt(h.t, "the end of the look that was asked for", h.clock.Now().Add(sessionpath.LookEvery))
	return look
}

func TestALookThatIsAskedForBeginsAtOnceAndAnswersForAll(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_back", closed, went(native.SideLegacy, morning), kept)
	h.run()
	h.clock.Advance(time.Second)
	h.putRecord("ses_moves")
	h.requests()

	look := h.lookNow()
	require.Contains(t, h.changed(), "ses_moves")
	asked := len(h.requests())
	for sessionID, want := range map[string]sessionpath.Side{"ses_moves": sessionpath.NotOld, "ses_back": sessionpath.Old, "ses_without": sessionpath.Old} {
		require.Equal(t, want, look.Last(h.ctx, sessionID).Side, sessionID)
	}
	require.Empty(t, h.requests(), "one look answers for every session")
	require.LessOrEqual(t, asked, 4)
}

func TestALookThatFailsOrIsLateLeavesTheSideNotKnown(t *testing.T) {
	for name, fails := range map[string]func(context.Context, string) error{"no answer": down, "late": hangs} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.putRecord("ses_back", closed, went(native.SideLegacy, morning), kept)
			h.putRecord("ses_moves")
			h.run()
			h.fails(fails)
			look := h.LookNow()
			for sessionID, want := range map[string]sessionpath.Side{"ses_moves": sessionpath.NotOld, "ses_back": sessionpath.NotKnown, "ses_without": sessionpath.NotKnown} {
				answered := make(chan sessionpath.Answer, 1)
				limit := h.clock.Now().Add(2 * time.Second)
				go func() { answered <- look.Last(h.ctx, sessionID) }()
				if name == "late" {
					h.clock.AwaitArmedAt(t, "the wait for the look", limit)
					h.clock.Advance(2 * time.Second)
				}
				require.Equal(t, want, (<-answered).Side, sessionID)
			}
		})
	}
}

func TestARecordThatIsGoneAfterARestoreIsNotLoggedAsHeldBack(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord(session, closed, kept)
	h.run()
	h.makeBucket("two")
	h.look()
	require.Equal(t, sessionpath.Old, h.Last(session, nil).Side)
	require.Zero(t, h.lines("holds the session back"), h.log.String())
}

func TestALookThatIsAlreadyRunningIsNotTheOneThatIsAskedFor(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.putRecord("ses_back", closed, went(native.SideLegacy, morning), kept)
	h.run()
	reading, readOn := make(chan struct{}), make(chan struct{})
	h.set(func() {
		h.answered = func(subject string) {
			if subject == readsValue {
				h.set(func() { h.answered = nil })
				close(reading)
				<-readOn
			}
		}
	})
	h.clock.Advance(sessionpath.LookEvery)
	<-reading
	h.putRecord("ses_moves")
	look := h.LookNow()
	close(readOn)
	require.Equal(t, sessionpath.NotOld, look.Last(h.ctx, "ses_moves").Side)
}
