//go:build natslive

package markcheck

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// moveBackRefusals are the sessions that fan-out's move-back refusals logs names, one for each
// refusal, "" for one whose body names none.
func moveBackRefusals(logs *logtest.Recorder) []string {
	var out []string
	for _, record := range logs.Records() {
		if !strings.HasPrefix(record.Message, "fan-out refused a move-back request") {
			continue
		}
		session := ""
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "session" {
				session = attr.Value.String()
			}
			return true
		})
		out = append(out, session)
	}
	return out
}

// startLoggedOwnerRig is startOwnerRig with fan-out's log kept in logs.
func startLoggedOwnerRig(t *testing.T, o RigOptions, logs *logtest.Recorder) (*Rig, *Fanout) {
	t.Helper()
	r := StartRig(t, o)
	opts := r.FanoutOptions("fanout-a")
	opts.Logger = slog.New(logs)
	f := r.StartFanout(t, 0, opts)
	r.AwaitMarksOn(t, f)
	return r, f
}

// ownerMarkApplied marks sid at N 1 of binding 1 and requires the answer applied.
func ownerMarkApplied(t *testing.T, r *Rig, sid string) {
	t.Helper()
	id, _ := r.Mark(t, sid, 1, 1)
	if answer := answerOf(t, r, "the owner's mark", sid, id); answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
	}
}

// retirementRequest waits for partition 0's retirement request of c and answers it.
func retirementRequest(t *testing.T, r *Rig, c *fanouttest.HeadContext) listenerwire.CatchupOwnerRetirementRequest {
	t.Helper()
	return testwait.Until(t, "the retirement request of "+c.SID+"/"+c.Ctx, func() (listenerwire.CatchupOwnerRetirementRequest, bool) {
		for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(0)) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
			if err != nil {
				t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
			}
			if req.SessionID == c.SID && req.ContextID == c.Ctx {
				return req, true
			}
		}
		return listenerwire.CatchupOwnerRetirementRequest{}, false
	})
}

// retireByRequest commits c's retirement as catch-up does at an owner's request req: retired, with
// the request's term and revision as its retirement member.
func retireByRequest(t *testing.T, c *fanouttest.HeadContext, req listenerwire.CatchupOwnerRetirementRequest) {
	t.Helper()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatalf("draw a change id: %v", err)
	}
	head := c.Head()
	head.StatusBefore = head.Status
	head.Status = listenerwire.CatchupStatusRetired
	head.Retirement = &listenerwire.CatchupHeadRetirement{Term: req.Term, Revision: req.Revision}
	head.Change = listenerwire.CatchupHeadChange{ID: hex.EncodeToString(id[:]), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	c.Write(head)
}

// requireUnchanged fails the test unless c.SID's mark stands at N 1, no retirement request names its
// context c, and c's value reads registered within settleWithin: the owner writes that value at its
// next checkpoint, which can come after the registration marker and the refusals the case awaits.
func requireUnchanged(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext) {
	t.Helper()
	if rec, ok := r.Record(t, c.SID); !ok || rec.Ended != nil || rec.N != 1 {
		t.Errorf("%s: %s's record reads %+v, %t; want its mark standing at N 1", what, c.SID, rec, ok)
	}
	if got := retirementsOf(t, r, c.SID); len(got) != 0 {
		t.Errorf("%s: fan-out requested the retirements %v of %s, want none", what, got, c.SID)
	}
	within(t, what+": "+c.SID+"'s context to read registered", settleWithin, func() (listenerwire.FanoutContextState, bool) {
		return r.Kept(t, c)
	})
}

// marks-v-owner (7): with CLIENTS importing envoy.fanout.v1.moveback with share, let the move
// tool's stand-in send retire for one marked session from the operator entry of
// BROKER_NATS_SERVICES, and let a CLIENTS client of a non-operator entry, a daemon's, connecting
// as user service, answer a request whose reply subject is envoy.fanout.v1.moveback with a
// well-formed retire for a second marked session. Pass: the operator's retire retires the first
// session's contexts and ends its mark with case m, while the forged retire is refused and
// changes nothing.
//
// The request leg is left out: no rig identity can publish into a CLIENTS client's inbox, so the
// layout closes the reply path, which INFRA-7057's own check holds, and the daemon's reply would
// carry the same Nats-Request-Info as the case's publish. The case sends what the reply puts on
// the wire, the daemon's publish on envoy.fanout.v1.moveback with no reply of its own, and reads
// fan-out's refusal of it from its log, since a publish with no reply gets no answer.
func TestMarksVOwner7(t *testing.T) {
	t.Parallel()
	const first, second, daemonEntry = "ses_owner_moved_back", "ses_owner_forged_retire", "daemon/host-a"
	var logs logtest.Recorder
	r, _ := startLoggedOwnerRig(t, RigOptions{}, &logs)
	moved, kept := r.Context(first, 1, 1), r.Context(second, 1, 1)
	registerContexts(t, r, moved, kept)
	ownerMarkApplied(t, r, first)
	ownerMarkApplied(t, r, second)

	forged, err := native.EncodeMoveBackRequest(native.MoveBackRequest{Session: second, RunID: "run-forged"})
	if err != nil {
		t.Fatalf("encode retire of %s: %v", second, err)
	}
	daemon := r.Rig.ConnectClients(t, 0, daemonEntry)
	refused := len(moveBackRefusals(&logs))
	if err := daemon.Publish(listenerwire.MoveBackSubject, forged); err != nil {
		t.Fatalf("publish retire of %s as %s: %v", second, daemonEntry, err)
	}
	if err := daemon.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish as %s: %v", daemonEntry, err)
	}
	if err := daemon.LastError(); err != nil {
		t.Fatalf("the server answered %s's publish on %s with %v, want it admitted: the case tests fan-out's handler, not the grant", daemonEntry, listenerwire.MoveBackSubject, err)
	}
	got := within(t, "fan-out's refusal of the forged retire", settleWithin, func() ([]string, bool) {
		got := moveBackRefusals(&logs)
		return got, len(got) > refused
	})
	if got[refused] != second {
		t.Fatalf("fan-out's refusal names the session %q, want %s, the forged retire's", got[refused], second)
	}

	type retired struct {
		replies []native.MoveBackReply
		err     error
	}
	tool := r.Rig.MoveTool(t, 0)
	done := make(chan retired, 1)
	go func() {
		replies, err := tool.Retire(testnats.Context(t), first, "run-moved")
		done <- retired{replies, err}
	}()
	retireByRequest(t, moved, retirementRequest(t, r, moved))
	if got := testwait.Receive(t, "the move tool's retire of "+first+" to answer done", done); got.err != nil {
		t.Fatalf("the move tool's retire of %s answered %+v, %v; want done", first, got.replies, got.err)
	}
	if rec, ok := r.Record(t, first); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM || rec.Ended.N != 1 {
		t.Fatalf("%s's record reads %+v, %t once retire answered done; want it ended (m) at N 1", first, rec, ok)
	}
	var endedM bool
	for _, m := range r.Lane(t, nativeaccounts.RigOwner) {
		if a := m.EndAnswer; a != nil && a.Session == first && a.Ended != nil && a.Ended.Case == native.MarkEndCaseM {
			endedM = true
		}
	}
	if !endedM {
		t.Errorf("the owner's lane holds no end (m) answer of %s", first)
	}
	if value, ok := r.ContextValue(t, moved); !ok || value.Status != listenerwire.FanoutContextStatusRetired {
		t.Errorf("%s's context reads %+v, %t once retire answered done; want it retired", first, value, ok)
	}
	requireUnchanged(t, r, "the forged retire", kept)
}
