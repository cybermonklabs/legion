//go:build natslive

package fanouttest

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRegisterReadsBackOnlyAConfirmationWithItsAcceptedIdentityAndWitness(t *testing.T) {
	rig := StartRig(t, RigConfig{StoreRoom: Options{}.RigStoreRoom()})
	ops := rig.ConnectOperators(t, 0)
	Stores(t, ops, Options{})
	proxy := testnats.StartProxy(t, rig.Servers[0].URL())
	heads := ContextHeads(t, rig.connectOperators(t, proxy.URL()))
	kv, err := ops.JetStream(store.ContextRecordsStream).KeyValue(testnats.Context(t), native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open the competing writer's context bucket: %v", err)
	}
	notifications, err := ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream's identity: %v", err)
	}
	stream, err := native.RegistrationStream(notifications.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey])
	if err != nil {
		t.Fatalf("build the registration stream: %v", err)
	}

	for n, row := range []struct {
		name   string
		valid  bool
		mutate func(*listenerwire.CatchupContextHead)
	}{
		{name: "valid witness", valid: true},
		{name: "absent witness", mutate: func(head *listenerwire.CatchupContextHead) {
			head.Registration.Witness = nil
		}},
		{name: "wrong accepted identity", mutate: func(head *listenerwire.CatchupContextHead) {
			revision := *head.Registration.Identity.Revision + 1
			head.Registration.Identity.Revision = &revision
		}},
		{name: "witness for another accepted identity", mutate: func(head *listenerwire.CatchupContextHead) {
			revision := *head.Registration.Witness.Identity.Revision + 1
			head.Registration.Witness.Identity.Revision = &revision
		}},
		{name: "wrong witness birth pair", mutate: func(head *listenerwire.CatchupContextHead) {
			head.Registration.Witness.Seq++
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := *heads
			h.t = t
			c := h.Context(fmt.Sprintf("ses_readback_%d", n), "all", false)
			key, err := native.ContextHeadKey(c.SID, c.Ctx)
			if err != nil {
				t.Fatalf("build the head key: %v", err)
			}
			subject, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
			if err != nil {
				t.Fatalf("build the head-key subject: %v", err)
			}
			headSubject, err := native.ContextSubject(c.SID, c.Ctx)
			if err != nil {
				t.Fatalf("build the sourced-head subject: %v", err)
			}
			stopping := &stoppingTB{TB: t}
			h.t = stopping
			held := proxy.Withhold(subject, `"stream":"`)
			finished := make(chan struct{})
			var gotCut uint64
			returned := false
			go func() {
				defer close(finished)
				gotCut = c.Register("notifications.readback.accepted")
				returned = true
			}()
			t.Cleanup(func() {
				held.Release()
				testwait.Receive(t, "Register to end after releasing its confirmation", finished)
			})
			testwait.Until(t, "Register's confirmation to reach its publish hold", func() (bool, bool) {
				select {
				case <-finished:
					t.Fatalf("Register ended before its confirmation was held: %s", stopping.stop())
				default:
				}
				select {
				case <-held.Held():
					return true, true
				default:
					return false, false
				}
			})

			commit := LastOn(t, ops.Leader(store.ContextRecordsStream), store.ContextRecordsStream, subject)
			winner, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](commit.Data)
			if err != nil {
				t.Fatalf("decode the held writer's registration commit: %v", err)
			}
			if winner.Registration.ContextRetirementPair != nil || winner.Registration.Identity.Revision != nil || winner.Registration.Witness != nil {
				t.Fatalf("the held confirmation already changed the head key: %s", commit.Data)
			}
			sourced := LastOn(t, ops.Leader(bus.Stream), bus.Stream, headSubject)
			if SourcedRevision(t, sourced.Header) != commit.Sequence || !bytes.Equal(sourced.Data, commit.Data) {
				t.Fatalf("the sourced head at %d does not hold the registration commit at revision %d", sourced.Sequence, commit.Sequence)
			}
			cut, revision := sourced.Sequence, commit.Sequence
			pair := native.ContextRetirementPair{Seq: cut, Stream: stream}
			winner.Registration.Identity.Revision, winner.Change.Identity.Revision = &revision, &revision
			winner.Registration.ContextRetirementPair = &pair
			winner.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: winner.Registration.Identity, ContextRetirementPair: pair}
			if row.mutate != nil {
				row.mutate(&winner)
			}
			value, err := listenerwire.EncodeCatchup(winner)
			if err != nil {
				t.Fatalf("encode the competing confirmation: %v", err)
			}
			winnerRevision, err := kv.Update(testnats.Context(t), key, value, commit.Sequence)
			if err != nil {
				t.Fatalf("conditionally confirm the registration at revision %d: %v", commit.Sequence, err)
			}
			winnerCut := testwait.Until(t, "the competing confirmation to be sourced before releasing Register's write", func() (uint64, bool) {
				msg := LastOn(t, ops.Leader(bus.Stream), bus.Stream, headSubject)
				return msg.Sequence, SourcedRevision(t, msg.Header) == winnerRevision && bytes.Equal(msg.Data, value)
			})
			held.Release()
			testwait.Receive(t, "Register to finish its refused confirmation's read-back", finished)
			if err := h.records.Conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the registration writer's released operations: %v", err)
			}

			stored := LastOn(t, ops.Leader(store.ContextRecordsStream), store.ContextRecordsStream, subject)
			if stored.Sequence != winnerRevision || !bytes.Equal(stored.Data, value) {
				t.Fatalf("Register changed the winning confirmation: revision %d holding %s; want revision %d holding %s", stored.Sequence, stored.Data, winnerRevision, value)
			}
			var revisions []uint64
			for next := uint64(0); ; {
				msg, err := ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, headSubject, next)
				if errors.Is(err, bus.ErrNoMessage) {
					break
				}
				if err != nil {
					t.Fatalf("read the context's sourced head records: %v", err)
				}
				revisions = append(revisions, SourcedRevision(t, msg.Header))
				next = msg.Sequence + 1
			}
			if len(revisions) != 3 || revisions[1] != commit.Sequence || revisions[2] != winnerRevision {
				t.Fatalf("the sourced head revisions are %v; want only creation, commit %d and winning confirmation %d", revisions, commit.Sequence, winnerRevision)
			}
			if !row.valid {
				if returned || gotCut != 0 {
					t.Fatalf("Register accepted an invalid concurrent confirmation and returned cut %d", gotCut)
				}
				if reason := stopping.stop(); !strings.Contains(reason, "after a refused confirmation") || !strings.Contains(reason, string(value)) {
					t.Fatalf("Register did not refuse the stored concurrent confirmation: %q", reason)
				}
				return
			}
			if !returned || gotCut != cut || stopping.stop() != "" {
				t.Fatalf("Register returned=%t, cut=%d, refusal=%q; want the original cut %d", returned, gotCut, stopping.stop(), cut)
			}
			if c.revision != winnerRevision {
				t.Fatalf("Register kept revision %d; want the winning confirmation's revision %d", c.revision, winnerRevision)
			}
			if adopted, err := listenerwire.EncodeCatchup(c.Head()); err != nil || !bytes.Equal(adopted, value) {
				t.Fatalf("Register adopted %s, %v; want the stored winning confirmation %s", adopted, err, value)
			}
			followed := make(chan struct{})
			var followCut uint64
			go func() {
				defer close(followed)
				followCut = c.Follow("notifications.readback.followed")
			}()
			testwait.Receive(t, "Follow on the adopted winning revision to finish", followed)
			if followCut <= winnerCut || stopping.stop() != "" {
				t.Fatalf("Follow returned cut %d, refusal=%q; want a new sourced head after %d", followCut, stopping.stop(), winnerCut)
			}
			follow := LastOn(t, ops.Leader(store.ContextRecordsStream), store.ContextRecordsStream, subject)
			after, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](follow.Data)
			if err != nil {
				t.Fatalf("decode the subsequent follow: %v", err)
			}
			digest, err := native.TopicDigest("notifications.readback.followed")
			if err != nil {
				t.Fatalf("build the followed topic's digest: %v", err)
			}
			if follow.Sequence <= winnerRevision || after.Change.Kind != listenerwire.CatchupChangeFollow || after.Registration.ID != winner.Registration.ID || len(after.Follows) != 2 || !slices.Contains(after.Follows, digest) || !slices.Contains(after.Follows, winner.Follows[0]) {
				t.Fatalf("Follow did not extend the adopted registration at revision %d: %s", winnerRevision, follow.Data)
			}
		})
	}
}

type stoppingTB struct {
	testing.TB
	mu      sync.Mutex
	stopped string
}

func (s *stoppingTB) Fatalf(format string, args ...any) {
	s.mu.Lock()
	s.stopped = fmt.Sprintf(format, args...)
	s.mu.Unlock()
	runtime.Goexit()
}

func (s *stoppingTB) Fatal(args ...any) { s.Fatalf("%s", fmt.Sprint(args...)) }

func (s *stoppingTB) FailNow() { s.Fatalf("FailNow") }

func (s *stoppingTB) stop() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}
