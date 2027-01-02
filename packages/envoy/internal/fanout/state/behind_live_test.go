//go:build natslive

package state

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type intercepted struct {
	jetstream.JetStream
	publish func(context.Context, *nats.Msg, ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

func (j *intercepted) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return j.publish(ctx, msg, opts...)
}

func TestMarksWrittenAtOnceUnderOneClaimAreAllStored(t *testing.T) {
	t.Parallel()
	s, _, _ := clusterState(t)
	ctx := testwait.Context(t)
	owner := claim(t, s, 0, "owner", 0)
	var marks sync.WaitGroup
	for i := range 16 {
		marks.Go(func() {
			if answer, err := s.WriteBehind(ctx, 0, fmt.Sprintf("session-%d", i), behindAt(uint64(10+i)), owner); err != nil || answer.Outcome != Stored {
				t.Errorf("a mark that was written at once with others under one claim: %+v, %v", answer, err)
			}
		})
	}
	marks.Wait()
}

func TestAFormerOwnersLateMarkAndEndAreRefused(t *testing.T) {
	t.Parallel()
	s, _, js := clusterState(t)
	ctx := testwait.Context(t)
	old := claim(t, s, 0, "old", 0)
	if answer, err := s.WriteBehind(ctx, 0, "session", behindAt(10), old); err != nil || answer.Outcome != Stored {
		t.Fatalf("mark under the claim: %+v, %v", answer, err)
	}
	owner := claim(t, s, 0, "new", old.Revision)
	stored, err := s.WriteBehind(ctx, 0, "session", behindAt(20), owner)
	if err != nil || stored.Outcome != Stored {
		t.Fatalf("mark of the new owner: %+v, %v", stored, err)
	}
	if answer, err := s.WriteBehind(ctx, 0, "session", native.FanoutBehind{}, owner); !errors.Is(err, ErrFormRefused) || answer.Outcome != Unknown {
		t.Fatalf("a mark that its own form refuses: %+v, %v, want %v", answer, err, ErrFormRefused)
	}
	if late, err := s.WriteBehind(ctx, 0, "session", behindAt(15), old); err != nil || late.Outcome != Refused || late.Seq != owner.Revision {
		t.Fatalf("a former owner's late mark was accepted: %+v, %v, want a refusal that names %d", late, err, owner.Revision)
	}
	if late, err := s.EndBehind(ctx, 0, "session", old); err != nil || late.Outcome != Refused || late.Seq != owner.Revision {
		t.Fatalf("a former owner's late end was accepted: %+v, %v, want a refusal that names %d", late, err, owner.Revision)
	}
	mark, revision, err := s.ReadBehind(ctx, 0, "session")
	if err != nil || !reflect.DeepEqual(mark, behindAt(20)) || revision != stored.Seq {
		t.Fatalf("mark of the new owner: %+v at %d, %v", mark, revision, err)
	}
	ended, err := s.EndBehind(ctx, 0, "session", owner)
	if err != nil || ended.Outcome != Stored {
		t.Fatalf("end: %+v, %v", ended, err)
	}
	if _, _, err := s.ReadBehind(ctx, 0, "session"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("an ended mark still stands: %v", err)
	}
	marker, err := js.GetMsg("KV_envoy_fanout", ended.Seq)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"KV-Operation": "DEL", jetstream.MsgTTLHeader: "1h", jetstream.ExpectedLastSubjSeqSubjHeader: "$KV.envoy_fanout.owner.0",
	} {
		if got := marker.Header.Get(name); got != want {
			t.Errorf("end's %s = %q, want %q", name, got, want)
		}
	}
}

func TestALateEndTakesNoLaterMarkAway(t *testing.T) {
	t.Parallel()
	s, _, js := clusterState(t)
	ctx := testwait.Context(t)
	owner := claim(t, s, 0, "owner", 0)
	if answer, err := s.WriteBehind(ctx, 0, "session", behindAt(10), owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("mark: %+v, %v", answer, err)
	}
	real := s.js
	var late *nats.Msg
	s.js = &intercepted{JetStream: real, publish: func(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		late = msg
		return nil, nats.ErrTimeout
	}}
	if answer, err := s.EndBehind(ctx, 0, "session", owner); err == nil || answer.Outcome != Unknown {
		t.Fatalf("end without an answer: %+v, %v", answer, err)
	}
	s.js = real
	answer, err := s.WriteBehind(ctx, 0, "session", behindAt(20), owner)
	held := errors.Is(err, ErrOwnerRenewalNeeded)
	if held {
		if answer, err := s.EndBehind(ctx, 0, "other", owner); !errors.Is(err, ErrOwnerRenewalNeeded) || answer.Outcome != Unknown {
			t.Fatalf("end of the slice's other mark before the renewal: %+v, %v", answer, err)
		}
		if answer, err := s.WritePlace(ctx, 0, placeAt(10), owner); err != nil || answer.Outcome != Stored {
			t.Fatalf("place before the renewal: %+v, %v", answer, err)
		}
		if owner, answer, err = s.RenewOwner(ctx, 0, owner); err != nil || answer.Outcome != Stored {
			t.Fatalf("renewal: %+v, %v", answer, err)
		}
		answer, err = s.WriteBehind(ctx, 0, "session", behindAt(20), owner)
	}
	if err != nil || answer.Outcome != Stored {
		t.Fatalf("later mark: %+v, %v", answer, err)
	}
	_, landed := js.PublishMsg(late, nats.Context(ctx))
	mark, _, err := s.ReadBehind(ctx, 0, "session")
	if err != nil || mark.LogSeq != 20 {
		t.Fatalf("a late end took the later mark away: %+v, %v; the end's own answer: %v", mark, err, landed)
	}
	if !held || landed == nil {
		t.Fatalf("a mark after an unanswered end asked for a renewal: %v; the late end's answer: %v", held, landed)
	}
}

//nolint:paralleltest // slog.SetDefault changes the process's logger, and the test counts its lines.
func TestALowerOwnerNumberStopsThePlaceAndTheMarks(t *testing.T) {
	s, _, js := clusterState(t)
	ctx := testwait.Context(t)
	var lines bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lines, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	first := claim(t, s, 0, "first", 0)
	owner := claim(t, s, 0, "owner", first.Revision)
	real, sent := s.js, 0
	s.js = &intercepted{JetStream: real, publish: func(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
		if sent++; sent == 1 {
			return nil, wrongLast(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 1")
		}
		return real.PublishMsg(ctx, msg, opts...)
	}}
	if answer, err := s.WritePlace(ctx, 0, placeAt(10), owner); !errors.Is(err, ErrOwnerNumberLowered) || answer != (Answer{Outcome: Refused, Seq: 1}) {
		t.Fatalf("a lower owner number was accepted: claim %d, %+v, %v", owner.Revision, answer, err)
	}
	for name, write := range map[string]func() (Answer, error){
		"place":    func() (Answer, error) { return s.WritePlace(ctx, 0, placeAt(10), owner) },
		"mark":     func() (Answer, error) { return s.WriteBehind(ctx, 0, "session", behindAt(10), owner) },
		"mark end": func() (Answer, error) { return s.EndBehind(ctx, 0, "session", owner) },
		"renewal": func() (Answer, error) {
			_, answer, err := s.RenewOwner(ctx, 0, owner)
			return answer, err
		},
	} {
		if answer, err := write(); !errors.Is(err, ErrOwnerNumberLowered) || answer.Outcome != Unknown || sent != 1 {
			t.Errorf("%s after a lower owner number: %+v, %v, %d writes sent, want 1", name, answer, err, sent)
		}
	}
	if answer, err := s.WriteSign(ctx, 0, signAt(10), owner); err != nil || answer.Outcome != Stored {
		t.Errorf("sign note after a lower owner number: %+v, %v", answer, err)
	}
	owner = claim(t, s, 0, "owner", owner.Revision)
	if answer, err := s.WritePlace(ctx, 0, placeAt(10), owner); err != nil || answer.Outcome != Stored {
		t.Errorf("place under a new claim: %+v, %v", answer, err)
	}
	if answer, err := s.WriteBehind(ctx, 0, "session", behindAt(10), owner); err != nil || answer.Outcome != Stored {
		t.Errorf("mark under a new claim: %+v, %v", answer, err)
	}
	if errs := strings.Count(lines.String(), "level=ERROR"); errs != 1 || !strings.Contains(lines.String(), "key=owner.0") {
		t.Errorf("%d error lines, want one that names the key:\n%s", errs, lines.String())
	}

	owner = claim(t, s, 1, "owner", 0)
	if err := js.PurgeStream("KV_envoy_fanout", &nats.StreamPurgeRequest{Subject: "$KV.envoy_fanout.owner.1"}, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	if answer, err := s.WriteBehind(ctx, 1, "session", behindAt(10), owner); !errors.Is(err, ErrOwnerNumberLowered) || answer != (Answer{Outcome: Refused}) {
		t.Errorf("mark after the store lost the owner key: %+v, %v", answer, err)
	}
}
