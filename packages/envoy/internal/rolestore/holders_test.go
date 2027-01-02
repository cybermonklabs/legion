package rolestore_test

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
)

// The listener reads the fence of a review's copy from the subject on which the service marks the holder.
func TestAMarkOfTheHolderIsTheFenceOfTheListener(t *testing.T) {
	r := start(t)
	r.empty(t, bus.Stream)
	marks := r.open(t, r.client(t, r.cluster.URL())).Holders
	listener := bustest.Client(t, r.cluster.URL())
	const role = "legion-acme-reviewer"
	fence := func() bus.HolderFence {
		t.Helper()
		got, err := listener.ReadHolderFence(t.Context(), role)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	copyUnder := func(fence bus.HolderFence) error {
		_, err := r.js.PublishMsg(&nats.Msg{Subject: storetest.NoticeSubject, Data: []byte("a review"), Header: nats.Header{
			nats.ExpectedLastSubjSeqHdr:             []string{strconv.FormatUint(fence.Sequence, 10)},
			jetstream.ExpectedLastSubjSeqSubjHeader: []string{fence.Subject},
		}})
		return err
	}
	none := fence()
	if err := copyUnder(none); none.Sequence != 0 || err != nil {
		t.Fatalf("before the first mark the fence is %+v and a copy under it answers %v, want sequence 0 and stored", none, err)
	}
	at := time.UnixMilli(time.Now().UnixMilli())
	move := roleservice.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", At: at, GiveUpAt: at.Add(15 * time.Second)}
	sequence, err := marks.Write(t.Context(), move, 0)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.js.GetLastMsg(bus.Stream, bus.HolderFenceSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	var body bus.HolderMove
	want := bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: at.UnixMilli(), GiveUpAt: at.Add(15 * time.Second).UnixMilli()}
	if err := json.Unmarshal(stored.Data, &body); err != nil || body != want || stored.Sequence != sequence {
		t.Errorf("the mark is %s at %d (%v), want %+v at %d", stored.Data, stored.Sequence, err, want, sequence)
	}
	marked := fence()
	if marked != (bus.HolderFence{Subject: bus.HolderFenceSubject(role), Sequence: sequence, Next: "ses_b", GiveUpAt: want.GiveUpAt}) {
		t.Errorf("after the mark the listener reads the fence %+v, want the mark at %d", marked, sequence)
	}
	if err := copyUnder(none); !wrongLastSequence(err) {
		t.Errorf("a copy under the fence read before the mark answers %v, want the wrong last sequence", err)
	}
	if err := copyUnder(marked); err != nil {
		t.Errorf("a copy under the fence read after the mark answers %v, want it stored", err)
	}
	next, err := listener.WriteHolderMarker(t.Context(), bus.HolderMove{Role: role, Previous: "ses_b", Next: "ses_c"}, sequence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := marks.Write(t.Context(), move, sequence); !errors.Is(err, roleservice.ErrHolderMoved) {
		t.Errorf("a mark after the one that the listener followed answers %v, want %v", err, roleservice.ErrHolderMoved)
	}
	if last, err := marks.Last(t.Context(), role); err != nil || last.Sequence != next || last.Next != "ses_c" {
		t.Errorf("the service reads the last mark %+v (%v), want the listener's at %d", last, err, next)
	}
}

func wrongLastSequence(err error) bool {
	var refused *nats.APIError
	return errors.As(err, &refused) &&
		(refused.ErrorCode == nats.JSErrCodeStreamWrongLastSequence || refused.ErrorCode == nats.JSErrCodeStreamWrongLastSequenceConstant)
}

// A refusal at 0 of the first mark is the leader's failed read, and no other writer's mark.
func TestARefusedMarkOfTheHolder(t *testing.T) {
	const subject = bus.HolderFenceSubjectPrefix + "legion-acme-reviewer"
	refusal := func(code jetstream.ErrorCode, description string) error {
		return &jetstream.APIError{Code: 400, ErrorCode: code, Description: description}
	}
	for _, row := range []struct {
		what   string
		after  uint64
		err    error
		moved  bool
		unread bool
	}{
		{"the first mark, refused at 0", 0, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 0"), false, true},
		{"the first mark, refused at another's", 0, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 7"), true, false},
		{"a later mark, refused at 0", 3, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 0"), true, false},
		{"a later mark, refused at another's", 3, refusal(jetstream.JSErrCodeStreamWrongLastSequence, "wrong last sequence: 7"), true, false},
		{"a later mark, refused without a number", 3, refusal(jetstream.JSErrCodeStreamWrongLastSequenceConstant, "wrong last sequence"), true, false},
		{"a mark without an answer", 3, nats.ErrTimeout, false, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			err := rolestore.HolderMarkRefusal(subject, row.after, row.err)
			var unread *bus.UnreadableSubjectError
			if moved, unreadable := errors.Is(err, roleservice.ErrHolderMoved), errors.As(err, &unread); moved != row.moved || unreadable != row.unread {
				t.Errorf("the refusal is %v: moved %t and unreadable %t, want %t and %t", err, moved, unreadable, row.moved, row.unread)
			}
		})
	}
}
