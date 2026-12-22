//go:build natslive

package native_test

import (
	"math"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestMailboxPredecessorVectors runs the committed Envoy-Mailbox-Predecessor vectors of
// fixtures/envoy-native/frames.json, which the TypeScript twin runs too: each value taken is read
// as its sequence and write time and written back byte for byte, and each refused value is
// refused. The longest value makes a 63-byte header line, and the writer refuses a sequence of 0
// and a write time out of its range.
func TestMailboxPredecessorVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		MailboxPredecessors []struct {
			Name    string `json:"name"`
			Value   string `json:"value"`
			Seq     string `json:"seq"`
			UnixMs  string `json:"unix_ms"`
			Refused bool   `json:"refused"`
		} `json:"mailbox_predecessors"`
	}
	readVectors(t, "frames", &vectors)
	atLeast(t, "mailbox predecessors", len(vectors.MailboxPredecessors), 19)
	for _, vector := range vectors.MailboxPredecessors {
		t.Run(vector.Name, func(t *testing.T) {
			got, ok := native.ParseMailboxPredecessor(vector.Value)
			if vector.Refused {
				if ok {
					t.Fatalf("ParseMailboxPredecessor(%q) = %+v, want a refusal", vector.Value, got)
				}
				return
			}
			seq, err1 := strconv.ParseUint(vector.Seq, 10, 64)
			ms, err2 := strconv.ParseInt(vector.UnixMs, 10, 64)
			if err1 != nil || err2 != nil {
				t.Fatalf("the vector's sequence %q or write time %q: %v %v", vector.Seq, vector.UnixMs, err1, err2)
			}
			if want := (native.MailboxPredecessor{Seq: seq, UnixMs: ms}); !ok || got != want {
				t.Fatalf("ParseMailboxPredecessor(%q) = %+v, %t; want %+v", vector.Value, got, ok, want)
			}
			if written, err := native.FormatMailboxPredecessor(got); err != nil || written != vector.Value {
				t.Fatalf("FormatMailboxPredecessor(%+v) = %q, %v; want %q", got, written, err, vector.Value)
			}
		})
	}

	longest, err := native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: math.MaxUint64, UnixMs: native.MailboxPredecessorTimeMaxMs})
	if err != nil {
		t.Fatalf("the longest value: %v", err)
	}
	if line := len(native.HeaderMailboxPredecessor + ": " + longest + "\r\n"); line != 63 {
		t.Errorf("the longest header line is %d bytes, want 63", line)
	}
	for _, refused := range []native.MailboxPredecessor{
		{Seq: 0, UnixMs: 0},
		{Seq: 1, UnixMs: -1},
		{Seq: 1, UnixMs: native.MailboxPredecessorTimeMaxMs + 1},
	} {
		if written, err := native.FormatMailboxPredecessor(refused); err == nil {
			t.Errorf("FormatMailboxPredecessor(%+v) = %q, want a refusal", refused, written)
		}
	}
}
