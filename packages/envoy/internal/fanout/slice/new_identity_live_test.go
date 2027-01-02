//go:build natslive && unix

package slice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/newidentity"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type longLed struct{ *nats.Conn }

func (l longLed) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	reply, err := l.Conn.RequestWithContext(ctx, subject, data)
	if err != nil || !strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
		return reply, err
	}
	var answer map[string]any
	decoder := json.NewDecoder(bytes.NewReader(reply.Data))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		return nil, err
	}
	if cluster, led := answer["cluster"].(map[string]any); led && cluster["leader_since"] != nil {
		cluster["leader_since"] = time.Now().Add(-settled)
	}
	reply.Data, err = json.Marshal(answer)
	return reply, err
}

func (r *rig) standingNotes(ctx context.Context) ([]newidentity.Note, error) {
	var notes []newidentity.Note
	for slice := range native.FanoutSlices {
		sign, revision, err := r.states.ReadSign(ctx, slice)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		key, err := native.FanoutSignKey(slice)
		if err != nil {
			return nil, err
		}
		stored, err := r.raw.GetMsg("KV_"+native.FanoutBucket, revision, nats.Context(ctx))
		if err != nil {
			return nil, err
		}
		notes = append(notes, newidentity.Note{Key: key, Revision: revision, NotedAt: stored.Time, Sign: sign})
	}
	return notes, nil
}

func (r *rig) plan() *newidentity.Plan {
	r.t.Helper()
	plan, err := newidentity.Read(r.ctx, newidentity.Hub{Log: longLed{r.conn}, Mailboxes: longLed{r.conn}, Notes: r.standingNotes})
	if err != nil {
		r.t.Fatal(err)
	}
	return plan
}

func changed(plan *newidentity.Plan) []string {
	var streams []string
	for _, renewal := range plan.Renewals {
		streams = append(streams, renewal.Store.Stream)
	}
	return streams
}

func (r *rig) goesOnByItself(run *running) {
	r.t.Helper()
	if err := testwait.Receive(r.t, "the slice to end at the new identity", run.ended); !errors.Is(err, ErrStoreChanged) {
		r.t.Fatalf("the slice ended with %v, want %v", err, ErrStoreChanged)
	}
	start := r.take("after the new identity")
	r.goOnUnder(start)
	r.runner(start, nil).begin()
}

func (r *rig) awaitCopyOf(session string, mail uint64) {
	r.t.Helper()
	testwait.Until(r.t, "the next mail to stand in the mailbox", func() ([]uint64, bool) {
		sources := sourcesOf(r.copies(session))
		return sources, slices.Contains(sources, mail)
	})
}

func TestANewIdentityLetsFanoutGoOnAfterTheLogLostItsEnd(t *testing.T) {
	for _, c := range []struct {
		name        string
		isBrokenOff bool
	}{{"in one run", false}, {"broken off between the stores", true}} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRig(t)
			session := rig.name(0)
			rig.servedOnce(1)
			snap, err := testnats.SnapshotStream(rig.ctx, rig.conn, bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			run := rig.runner(rig.take("running"), nil)
			run.begin()
			lost := rig.mail(session, "the lost one")
			rig.passed(lost)
			rig.loseSince(bus.Stream, snap)
			rig.reader(bus.Stream, topology.FanoutLogReaderName(rig.slice))
			var taken uint64
			for taken < lost+1 {
				taken = rig.mail(rig.foreign(), "takes a lost number")
			}
			rig.notedBefore(func() bool { return rig.place().LogSeq > lost })
			next := rig.mail(session, "the next one")
			rig.stoppedFor(native.FanoutStopSignNote)

			plan := rig.plan()
			if got, want := changed(plan), []string{native.MailboxStream, bus.Stream}; !slices.Equal(got, want) {
				t.Fatalf("after a loss of the log the plan changes %v, want %v", got, want)
			}
			if c.isBrokenOff {
				ctx, breakOff := context.WithCancel(rig.ctx)
				if err := plan.Write(ctx, func(newidentity.Renewal) { breakOff() }); !errors.Is(err, context.Canceled) {
					t.Fatalf("the broken-off run ends with %v", err)
				}
				plan = rig.plan()
				if got, want := changed(plan), []string{bus.Stream}; !slices.Equal(got, want) {
					t.Fatalf("after a break between the stores the plan changes %v, want %v", got, want)
				}
			}
			var renewed []string
			if err := plan.Write(rig.ctx, func(r newidentity.Renewal) { renewed = append(renewed, r.Store.Stream) }); err != nil {
				t.Fatal(err)
			}
			if want := changed(plan); !slices.Equal(renewed, want) {
				t.Fatalf("the run tells of %v, want %v", renewed, want)
			}
			rig.goesOnByItself(run)
			rig.awaitCopyOf(session, next)
			if made := rig.madeOf(session, next); made != 1 {
				t.Fatalf("the next message stands %d times in the mailbox, want once", made)
			}
			if left := rig.plan(); len(left.Renewals) != 0 {
				t.Fatalf("a second run changes %v, want nothing", changed(left))
			}
		})
	}
}

func TestANewIdentityOfTheMailboxesMakesTheirLostCopiesAgain(t *testing.T) {
	rig := newRig(t)
	session, other := rig.name(0), rig.name(1)
	rig.servedOnce(2)
	snap, err := testnats.SnapshotStream(rig.ctx, rig.conn, native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	run := rig.runner(rig.take("running"), nil)
	run.begin()
	lost := rig.mail(session, "whose copy gets lost")
	rig.passed(lost)
	rig.passedCopies(session)
	own := rig.copies(session)
	rig.loseSince(native.MailboxStream, snap)
	rig.storedCopy(other, 0, lost, messageID)
	next := rig.mail(session, "the next one")
	note, _ := rig.notedBefore(func() bool { return rig.madeOf(session, next) != 0 })
	if note.Store != rig.mailboxID || note.Seq != own[len(own)-1].seq {
		t.Fatalf("the slice noted %+v, want the lost copy %d of %s", note, own[len(own)-1].seq, rig.mailboxID)
	}

	logID := rig.identity(bus.Stream)
	plan := rig.plan()
	if got, want := changed(plan), []string{native.MailboxStream}; !slices.Equal(got, want) {
		t.Fatalf("after a loss of the mailboxes alone the plan changes %v, want %v", got, want)
	}
	if err := plan.Write(rig.ctx, func(newidentity.Renewal) {}); err != nil {
		t.Fatal(err)
	}
	if now := rig.identity(bus.Stream); now != logID {
		t.Fatalf("the log has the identity %s, want %s as before", now, logID)
	}
	rig.goesOnByItself(run)
	rig.awaitCopyOf(session, next)
	if rig.madeOf(session, lost) == 0 {
		t.Fatalf("the session has copies of %v, want the lost one of %d made again", sourcesOf(rig.copies(session)), lost)
	}
}
