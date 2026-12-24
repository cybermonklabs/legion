package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// Every outcome of a mark store's write is exactly one of four (writeResultOf): stored; refused for
// a stated reason, 10071, 10176 and 10199, 10077 with "maximum bytes exceeded", which Full reports,
// any code not listed, and the guard's read of a value at a create, which counts as 10071; held back
// by the server, 10210, 10167, 10163 and any other 10077; or unknown, 10164, which answers while
// another write of the subject is still in flight, a write with no answer, a lost connection and
// the guard's ErrCreateUnknown and unreadable subject, each settled by the resend rule.
func TestEachWriteResultIsOneOfFour(t *testing.T) {
	t.Parallel()
	refusal := func(code int, description string) error {
		return fmt.Errorf("bus: store on $KV.envoy_session_marks.mark.ses_a: %w: %w", bus.ErrStreamRefused, &jetstream.APIError{Code: 400, ErrorCode: jetstream.ErrorCode(code), Description: description})
	}
	wrongLast := func(code int) error {
		return fmt.Errorf("%w: %w", bus.ErrWrongLastSequence, &jetstream.APIError{Code: 400, ErrorCode: jetstream.ErrorCode(code), Description: "wrong last sequence: 7"})
	}
	for _, row := range []struct {
		name string
		seq  uint64
		err  error
		want WriteResult
	}{
		{"a stored write", 9, nil, Stored{Revision: 9}},
		{"10071", 0, wrongLast(10071), Refused{Reason{Code: 10071, Description: "wrong last sequence: 7"}}},
		{"10176", 0, refusal(10176, "expected stream does not match"), Refused{Reason{Code: 10176, Description: "expected stream does not match"}}},
		{"10199", 0, refusal(10199, "message counter is not a number"), Refused{Reason{Code: 10199, Description: "message counter is not a number"}}},
		{"10077 at the byte limit", 0, refusal(10077, "maximum bytes exceeded"), Refused{Reason{Code: 10077, Description: "maximum bytes exceeded"}}},
		{"an unlisted code", 0, refusal(10999, "some refusal"), Refused{Reason{Code: 10999, Description: "some refusal"}}},
		{"the guard's read of a value", 0, &bus.SubjectExistsError{Stream: "KV_envoy_session_marks", Subject: "$KV.envoy_session_marks.mark.ses_a", Seq: 4}, Refused{Reason{Code: 10071, Description: bus.ErrSubjectExists.Error()}}},
		{"10210", 0, refusal(10210, "batch publish in progress"), HeldBack{Reason{Code: 10210, Description: "batch publish in progress"}}},
		{"10167", 0, refusal(10167, "too many inflight"), HeldBack{Reason{Code: 10167, Description: "too many inflight"}}},
		{"10163", 0, refusal(10163, "server is busy"), HeldBack{Reason{Code: 10163, Description: "server is busy"}}},
		{"another 10077", 0, refusal(10077, "maximum messages exceeded"), HeldBack{Reason{Code: 10077, Description: "maximum messages exceeded"}}},
		{"10164", 0, wrongLast(10164), Unknown{}},
		{"the guard's ErrCreateUnknown", 0, fmt.Errorf("%w: %w", bus.ErrCreateUnknown, wrongLast(10071)), Unknown{}},
		{"the guard's unreadable subject", 0, &bus.UnreadableSubjectError{Stream: "KV_envoy_session_marks", Subject: "$KV.envoy_session_marks.mark.ses_a"}, Unknown{}},
		{"no answer", 0, fmt.Errorf("bus: %w: %w", bus.ErrUnacknowledged, context.DeadlineExceeded), Unknown{}},
		{"a lost connection", 0, fmt.Errorf("bus: %w", bus.ErrConnectionEnded), Unknown{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := writeResultOf(row.seq, row.err)
			if unknown, ok := got.(Unknown); ok {
				if unknown.Err != row.err {
					t.Errorf("writeResultOf(%v) = Unknown of %v, want it of the write's own error", row.err, unknown.Err)
				}
				got = Unknown{}
			}
			if got != row.want {
				t.Errorf("writeResultOf(%d, %v) = %#v, want %#v", row.seq, row.err, got, row.want)
			}
		})
	}
	if full := (Refused{Reason{Code: 10077, Description: "maximum bytes exceeded"}}); !full.Full() || full.WrongLastSequence() {
		t.Errorf("%#v reports Full %t and WrongLastSequence %t, want true and false", full, full.Full(), full.WrongLastSequence())
	}
	if wrong := (Refused{Reason{Code: 10071}}); wrong.Full() || !wrong.WrongLastSequence() {
		t.Errorf("%#v reports Full %t and WrongLastSequence %t, want false and true", wrong, wrong.Full(), wrong.WrongLastSequence())
	}
}
