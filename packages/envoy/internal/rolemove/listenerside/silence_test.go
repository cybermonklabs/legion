package listenerside

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemovetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/rolelease"
)

type silentListeners struct{ listeners }

func (silentListeners) SessionReadFloorAsItStands(ctx context.Context, _ string) (uint64, bool, error) {
	<-ctx.Done()
	return 0, false, ctx.Err()
}

func (silentListeners) TakeoverRecords(context.Context, string) ([]bus.StoredTakeoverRecord, error) {
	return nil, nil
}

func silentList(ctx context.Context) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func emptyStream(message *nats.Msg) (*nats.Msg, error) {
	if strings.Contains(message.Subject, ".MSG.GET.") {
		return answerWith(noMessageFound)
	}
	return answerWith(`{"state":{}}`)
}

// TestWhoeverSaysNothingIsGivenUp has a mover with half an hour: each part that stays silent ends its own question.
func TestWhoeverSaysNothingIsGivenUp(t *testing.T) {
	type of = func(s *Side, ctx context.Context) bool
	reads := func(after ...rolemove.OwnCutoff) of {
		return func(s *Side, ctx context.Context) bool {
			return s.Read(ctx, rolemove.ReadRequest{After: after}).State == rolemove.ReadUnknown
		}
	}
	for name, row := range map[string]struct {
		silent string
		ends   of
	}{
		"the log":                    {"." + bus.Stream, reads()},
		"the holder records":         {"KV_" + bus.RoleClaimBucket, reads()},
		"the registrations":          {"KV_" + bus.KnownSessionBucket, reads()},
		"a former leader of theirs":  {"none", reads(rolemove.OwnCutoff{Store: claimsAt, Number: 7, Revision: 1})},
		"a former leader of the log": {"none", reads(rolemove.OwnCutoff{Store: logAt, Number: 7, Revision: 1})},
		"a write": {"notifications.", func(s *Side, ctx context.Context) bool {
			return s.WriteCutoff(ctx, rolemove.CutoffWrite{Store: logAt, Number: 7}).State == rolemove.WriteUnknown
		}},
		"the private projects": {"none", func(s *Side, ctx context.Context) bool {
			return s.publicIn(ctx, false)("ACME") == rolelease.Unknown
		}},
		"what a session has read": {"none", func(s *Side, ctx context.Context) bool {
			return s.confirmations(ctx, []*mail{{session: "ses_a"}}) != nil
		}},
		"the registration of a holder": {"none", func(s *Side, ctx context.Context) bool {
			return s.register(ctx, []rolemove.Holder{{Lease: rolelease.Lease{Role: reviewer, Holder: &rolelease.Holder{Session: "ses_a"}}}}, true) != nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				side, err := newSide(silentListeners{}, func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
					if strings.Contains(message.Subject, row.silent) {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return emptyStream(message)
				}, func(ctx context.Context, _ string) (session.KnownSession, error) {
					<-ctx.Done()
					return session.KnownSession{}, ctx.Err()
				}, rolemove.SideOptions{Group: contracts.CutoffRest, Now: time.Now, Private: silentList})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
				defer cancel()
				began := time.Now()
				if !row.ends(side, ctx) {
					t.Error("it is not said to be without an answer")
				}
				if took := time.Since(began); took < 10*time.Second || took > 10*time.Second+10*time.Millisecond {
					t.Errorf("it took %s, want ten seconds", took)
				}
			})
		})
	}
}

// TestTheNextReadingGoesOnWhereTheLeaderFellSilent has a log of two parts, and one message of the second without an answer.
func TestTheNextReadingGoesOnWhereTheLeaderFellSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const last, unanswered = 2 * readChunk, readChunk + 7
		var mu sync.Mutex
		asked := map[uint64]int{}
		isSilent := true
		side, err := newSide(silentListeners{}, func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
			switch {
			case !strings.HasSuffix(message.Subject, "."+bus.Stream):
				return emptyStream(message)
			case strings.Contains(message.Subject, ".INFO."):
				return answerWith(fmt.Sprintf(`{"state":{"messages":%d,"first_seq":1,"last_seq":%d}}`, last, last))
			}
			var question struct {
				Seq uint64 `json:"seq"`
			}
			if err := json.Unmarshal(message.Data, &question); err != nil {
				return nil, err
			}
			mu.Lock()
			asked[question.Seq]++
			mu.Unlock()
			if isSilent && question.Seq == unanswered {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return answerWith(fmt.Sprintf(`{"message":{"subject":"other","seq":%d}}`, question.Seq))
		}, nil, rolemove.SideOptions{Group: contracts.CutoffRest, Now: time.Now, Private: silentList})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Minute)
		defer cancel()
		cut := side.Read(ctx, rolemove.ReadRequest{})
		if want := fmt.Sprintf("the log is read up to %d of %d", readChunk, last); cut.State != rolemove.ReadUnknown || !strings.Contains(cut.Cause, want) {
			t.Errorf("the reading is %d: %s, want none and %q", cut.State, cut.Cause, want)
		}
		clear(asked)
		isSilent = false
		next := side.Read(ctx, rolemove.ReadRequest{})
		if side.log.last != last || len(asked) != last-readChunk || asked[readChunk] != 0 {
			t.Errorf("the next reading asks for %d messages and ends at %d, want the %d after %d: %s", len(asked), side.log.last, last-readChunk, readChunk, next.Cause)
		}
	})
}

// TestTheTakeoversOfASilentServerAreGivenUp has the client's own calls, which keep no limit under a deadline.
func TestTheTakeoversOfASilentServerAreGivenUp(t *testing.T) {
	f := start(t)
	f.freeze()
	ctx, cancel := context.WithTimeout(f.Context(), time.Minute)
	defer cancel()
	began := time.Now()
	_, err := f.side.takeoverRecords(ctx)
	if took := time.Since(began); err == nil || took < 9*time.Second || took > 30*time.Second {
		t.Errorf("after %s the records are given with the error %v, want none after ten seconds", took, err)
	}
	ctx, end := context.WithCancel(f.Context())
	time.AfterFunc(100*time.Millisecond, end)
	began = time.Now()
	if _, err := f.side.takeoverRecords(ctx); err == nil || time.Since(began) > 5*time.Second {
		t.Errorf("after the end of its caller the question goes on for %s, with the error %v", time.Since(began), err)
	}
}

// TestTheOldSideGoesOnWhereALeaderSaysNothing has the leader of the log fall silent as soon as the group is stopped.
func TestTheOldSideGoesOnWhereALeaderSaysNothing(t *testing.T) {
	f := start(t)
	world := rolemovetest.New(time.Now)
	world.Group = bus.RoleGroupSmall
	for store := range 2 {
		world.Notes.Put(store, world.Group, roles.Group{Side: roles.GroupListener, Number: 2, Roles: []string{reviewer.Key()}})
	}
	through := f.side.request
	asked := func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
		if message.Subject == "$JS.API.STREAM.INFO."+bus.Stream && world.Notes.Group(world.Group).Side == roles.GroupMoving {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return through(ctx, message)
	}
	f.side.request, f.side.log.from.request, f.side.claims.from.request = asked, asked, asked
	ctx, end := context.WithTimeout(f.Context(), 45*time.Second)
	defer end()
	mover := world.Mover(rolelease.SideService)
	mover.Listener = f.side
	var stopped time.Time
	var took time.Duration
	mover.Report = func(d rolemove.Decision) {
		switch side := d.State.Own.Side; {
		case side == roles.GroupMoving && stopped.IsZero():
			stopped = time.Now()
		case side == roles.GroupListener && !stopped.IsZero():
			took = time.Since(stopped)
			end()
		}
	}
	last, _ := mover.Run(ctx)
	if g := world.Notes.Group(world.Group); g.Side != roles.GroupListener || took == 0 || took > 15*time.Second {
		t.Errorf("%s after the stop the group is at %q: %s", took, g.Side, last.Cause)
	}
}
