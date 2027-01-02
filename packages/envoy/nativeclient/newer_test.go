package nativeclient_test

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	olderCopy = "01942a53-6b1e-7c3d-8e5f-0123456789ab"
	newerCopy = "01942a53-6b1f-7c3d-8e5f-0123456789ab"
)

func says(newer bool, how treatment) func(request) *treatment {
	return func(q request) *treatment {
		a := native.HeartbeatAnswer{RequestID: q.beat.RequestID, Presence: native.HeartbeatPresenceStands, Newer: &newer}
		if newer {
			a.NewerID = newerCopy
		}
		how := how
		how.answer = must(native.EncodeHeartbeatAnswer(a))
		return &how
	}
}

func treatsAs(raw string) func(request) *treatment {
	return func(q request) *treatment {
		return &treatment{answer: []byte(`{"request_id":"` + q.beat.RequestID + `",` + raw + `}`)}
	}
}

type copiesRig struct {
	*rig
	t *testing.T
}

func playsCopies(t *testing.T, name string, play func(r *copiesRig)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &copiesRig{newRig(t), t}
			r.config.ClientInstanceID, r.config.NewerWanted = olderCopy, true
			r.treats(says(false, treatment{}))
			r.start(t)
			after(5 * time.Second)
			play(r)
		})
	})
}

func (r *copiesRig) treats(beat func(request) *treatment) {
	r.svc.with(func() {
		r.svc.treat = func(q request, _ int) *treatment {
			if q.beat.Presence == nil {
				return nil
			}
			return beat(q)
		}
	})
}

func (r *copiesRig) beats() []request { return r.svc.sent(native.HeartbeatVerb, nativeclient.Role{}) }

func (r *copiesRig) asks(maxAge, patience, took time.Duration, wantNewer, wantFresh bool, wantBeats int) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), patience)
	defer cancel()
	before, began := len(r.beats()), time.Now()
	isNewer, isFresh := r.NewerCopy(ctx, maxAge)
	if isNewer != wantNewer || isFresh != wantFresh {
		r.t.Errorf("a newer copy runs: %t, fresh: %t, want %t and %t", isNewer, isFresh, wantNewer, wantFresh)
	}
	if d := time.Since(began); d != took {
		r.t.Errorf("the word comes after %s, want %s", d, took)
	}
	if sent := len(r.beats()) - before; sent != wantBeats {
		r.t.Errorf("%d heartbeats go for it, want %d", sent, wantBeats)
	}
}

func TestNewerCopyAsksWithAnEarlyHeartbeatOnlyWhereItHasTo(t *testing.T) {
	t.Parallel()
	const young, patience = 10 * time.Second, 30 * time.Second
	playsCopies(t, "a young answer counts, an old one does not", func(r *copiesRig) {
		r.asks(young, patience, 0, false, true, 0)
		after(young)
		r.treats(says(true, treatment{}))
		r.asks(young, patience, 2*lag, true, true, 1)
		r.asks(young, patience, 0, true, true, 0)
	})
	playsCopies(t, "the age counts from when the heartbeat went out", func(r *copiesRig) {
		after(young)
		r.treats(says(false, treatment{delay: 8 * time.Second}))
		r.asks(young, patience, 8*time.Second+2*lag, false, true, 1)
		after(3 * time.Second)
		r.asks(young, patience, 8*time.Second+2*lag, false, true, 1)
	})
	playsCopies(t, "with an age of 0 only one that goes out after the call counts", func(r *copiesRig) {
		r.asks(0, patience, 2*lag, false, true, 1)
		r.treats(says(false, treatment{delay: 3 * time.Second}))
		go r.NewerCopy(r.t.Context(), 0)
		synctest.Wait()
		after(time.Second)
		r.asks(0, patience, 2*time.Second+2*lag+3*time.Second+2*lag, false, true, 1)
	})
	playsCopies(t, "two that ask at once share one heartbeat", func(r *copiesRig) {
		after(young)
		go r.NewerCopy(r.t.Context(), young)
		r.asks(young, patience, 2*lag, false, true, 1)
	})
	playsCopies(t, "the next regular one is due 90 seconds after it", func(r *copiesRig) {
		after(30 * time.Second)
		r.asks(young, patience, 2*lag, false, true, 1)
		after(5 * time.Minute)
		beats := r.beats()
		if len(beats) != 5 {
			r.t.Fatalf("%d heartbeats go, want 5", len(beats))
		}
		for i, q := range beats[2:] {
			if d := q.At.Sub(beats[i+1].At); d != 90*time.Second {
				r.t.Errorf("a heartbeat goes %s after the one before, want 90 s", d)
			}
		}
		for _, q := range beats {
			if !q.beat.NewerWanted || q.beat.Presence == nil {
				r.t.Errorf("a heartbeat goes as %s, want one that asks for a newer copy beside its presence", q.Body)
			}
		}
	})
}

func TestNewerCopyKeepsTheLastWordWhereNoAnswerComes(t *testing.T) {
	t.Parallel()
	const patience = 30 * time.Second
	for name, silent := range map[string]bool{"before a newer copy was named": false, "after one was named": true} {
		playsCopies(t, "no answer, "+name, func(r *copiesRig) {
			if silent {
				r.treats(says(true, treatment{}))
				r.asks(0, patience, 2*lag, true, true, 1)
			}
			r.treats(func(request) *treatment { return &treatment{loseRequest: true} })
			r.asks(0, 4*time.Second, 4*time.Second, silent, false, 1)
		})
		playsCopies(t, "a service that does not know the question, "+name, func(r *copiesRig) {
			if silent {
				r.treats(says(true, treatment{}))
				r.asks(0, patience, 2*lag, true, true, 1)
			}
			r.treats(func(request) *treatment { return nil })
			r.asks(0, patience, 2*lag, silent, false, 1)
		})
	}
	playsCopies(t, "a young word counts although a later answer has none", func(r *copiesRig) {
		r.treats(func(request) *treatment { return nil })
		r.asks(0, patience, 2*lag, false, false, 1)
		r.asks(10*time.Second, patience, 0, false, true, 0)
	})
	playsCopies(t, "the session ends", func(r *copiesRig) {
		r.treats(func(request) *treatment { return &treatment{loseRequest: true} })
		time.AfterFunc(time.Second, r.Close)
		r.asks(0, patience, time.Second, false, false, 1)
	})
}

func TestNewerCopyShortensNoPause(t *testing.T) {
	t.Parallel()
	const patience = time.Minute
	for name, row := range map[string]struct {
		answer string
		least  time.Duration
	}{
		"after unavailable": {`"refusal":{"code":"unavailable","retry_after_ms":20000}`, 20 * time.Second},
		"after bad_request": {`"refusal":{"code":"bad_request"}`, 90 * time.Second},
	} {
		playsCopies(t, name, func(r *copiesRig) {
			r.treats(treatsAs(row.answer))
			r.asks(0, patience, 2*lag, false, false, 1)
			r.treats(says(true, treatment{}))
			refused := r.beats()[len(r.beats())-1].At
			for time.Since(refused) < row.least-time.Second {
				r.asks(0, patience, 0, false, false, 0)
				after(time.Second)
			}
			after(20 * time.Second)
			r.asks(time.Minute, patience, 0, true, true, 0)
		})
	}
}

func TestAnEarlyHeartbeatSaysAndHearsHowTheMailStands(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newMailRig(t)
		r.hasList(topicOne)
		mail, _ := r.host.stored()
		r.config.Mail, r.config.ClientInstanceID, r.config.NewerWanted = &mail, olderCopy, true
		s, err := nativeclient.Start(r.config)
		if err != nil {
			t.Fatal(err)
		}
		r.Session = s
		t.Cleanup(s.Close)
		after(5 * time.Second)
		r.svc.stores("one")
		after(5 * time.Second)
		asked := time.Now()
		s.NewerCopy(t.Context(), 0)
		synctest.Wait()
		q := r.svc.last(native.HeartbeatVerb)
		if !q.At.Equal(asked) || q.beat.Presence == nil || !q.beat.NewerWanted || q.beat.Mail == nil || q.beat.Mail.AtHost[mySession] != 1 {
			t.Errorf("the heartbeat of %s says %+v of the mail, want one at %s beside the presence, and that the host has the copy 1", q.At, q.beat.Mail, asked)
		}
		if at := r.MailStatus().NothingMissingAt[mySession]; !at.Equal(asked) {
			t.Errorf("nothing was missing at %s, want %s, when the early heartbeat went out", at, asked)
		}
	})
}

func TestTheLogNamesTheNewerCopyOnceAtEachChange(t *testing.T) {
	t.Parallel()
	playsCopies(t, "it runs, and runs no more", func(r *copiesRig) {
		for _, newer := range []bool{false, true, true, false, false} {
			r.treats(says(newer, treatment{}))
			r.asks(0, time.Minute, 2*lag, newer, true, 1)
		}
		lines := r.logs.lines("WARN")
		lines = append(lines, r.logs.lines("INFO")...)
		var named []string
		for _, line := range lines {
			if strings.Contains(line, `"newer_id":"`+newerCopy+`"`) {
				named = append(named, line)
			}
		}
		if len(named) != 2 || !strings.Contains(named[0], "stand back") || !strings.Contains(named[1], "go on") {
			r.t.Errorf("the log names the newer copy in %q, want one line as it runs and one as it no longer does", named)
		}
	})
}

func TestASessionAsksForNewerCopiesOnlyUnderAnIDThatSaysWhenItStarted(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		id      string
		wanted  bool
		refused bool
	}{
		"a random id":                       {"01942a53-6b1e-4c3d-8e5f-0123456789ab", true, true},
		"an id in upper case":               {strings.ToUpper(olderCopy), true, true},
		"an id of another form":             {myProcess, true, true},
		"another form without the question": {myProcess, false, false},
		"a UUID of version 7":               {olderCopy, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				r.config.ClientInstanceID, r.config.NewerWanted = row.id, row.wanted
				s, err := nativeclient.StartWatched(t, r.config)
				if s != nil {
					defer s.Close()
				}
				if (err != nil) != row.refused {
					t.Fatalf("a session starts under %s with %v, want it refused: %t", row.id, err, row.refused)
				}
				if row.wanted || row.refused {
					return
				}
				after(time.Second)
				if newer, fresh := s.NewerCopy(t.Context(), time.Minute); newer || fresh {
					t.Errorf("a session that does not ask hears %t, fresh %t", newer, fresh)
				}
				if q := r.svc.last(native.HeartbeatVerb, nativeclient.Role{}); q.beat.NewerWanted {
					t.Errorf("its heartbeat asks for newer copies: %s", q.Body)
				}
			})
		})
	}
}
