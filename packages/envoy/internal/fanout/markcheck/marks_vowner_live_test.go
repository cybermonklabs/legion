//go:build natslive

package markcheck

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// unanswered is how long a case waits for fan-out to stay silent on a mark it must not answer:
// many times a mark's answer where nothing holds it, so an answer that does not wait goes out
// within it.
const unanswered = 3 * time.Second

// otherOwner is an owner token the rig declares no account or lane for.
const otherOwner = "another-owner"

// recordsInfo is the subject of a STREAM.INFO of envoy_context_records, which fan-out's leader
// listing of a session's head keys sends.
const recordsInfo = "$JS.API.STREAM.INFO." + store.ContextRecordsStream

// headKeysOf is what a listing request of sid's head keys holds.
func headKeysOf(sid string) string { return native.ContextHeadKeyToken + "." + sid + "." }

// settleWithin bounds each wait for something fan-out does within seconds when it works, so a
// control that stops it fails its case at once rather than at the test binary's deadline.
const settleWithin = 2 * time.Minute

// within polls read until it holds, failing the test with what and the last read where it does
// not within d.
func within[T any](t *testing.T, what string, d time.Duration, read func() (T, bool)) T {
	t.Helper()
	var got T
	for until := time.Now().Add(d); ; time.Sleep(200 * time.Millisecond) {
		var ok bool
		if got, ok = read(); ok {
			return got
		}
		if time.Now().After(until) {
			t.Fatalf("%s: not within %v; last read: %+v", what, d, got)
		}
	}
}

// answerOf waits up to settleWithin for fan-out's answer to sid's mark under publication id id on
// the rig owner's lane.
func answerOf(t *testing.T, r *Rig, what, sid, id string) LaneAnswer {
	t.Helper()
	return within(t, what+": fan-out's answer to the mark "+id+" of "+sid, settleWithin, func() (LaneAnswer, bool) {
		answers := r.AnswersTo(t, sid, id)
		if len(answers) == 0 {
			return LaneAnswer{}, false
		}
		return answers[0], true
	})
}

// requireNoAnswer fails the test where fan-out answers sid's mark under publication id id within
// unanswered.
func requireNoAnswer(t *testing.T, r *Rig, what, sid, id string) {
	t.Helper()
	for until := time.Now().Add(unanswered); ; time.Sleep(100 * time.Millisecond) {
		if answers := r.AnswersTo(t, sid, id); len(answers) > 0 {
			t.Fatalf("%s: fan-out answered the mark %s of %s with %+v, want no answer", what, id, sid, answers[0].MarkAnswer)
		}
		if time.Now().After(until) {
			return
		}
	}
}

// refusedNotOwner fails the test unless a is a refusal not_owner.
func refusedNotOwner(t *testing.T, what string, a LaneAnswer) {
	t.Helper()
	if a.Refused == nil || a.Refused.Reason != native.MarkRefusalNotOwner {
		t.Fatalf("%s: the mark is answered %+v, want refused: %s", what, a.MarkAnswer, native.MarkRefusalNotOwner)
	}
}

// markCopy is sid's copy of its record in envoy_fanout, read at its leader; false for none.
func markCopy(t *testing.T, r *Rig, sid string) (native.MarkCopy, bool) {
	t.Helper()
	stream := "KV_" + native.FanoutBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.FanoutBucket+"."+native.MarkCopyKeyPrefix+sid)
	if errors.Is(err, bus.ErrNoMessage) || err == nil && natsgo.Header(msg.Header).Get("KV-Operation") != "" {
		return native.MarkCopy{}, false
	}
	if err != nil {
		t.Fatalf("read the copy of %s's record at the leader: %v", sid, err)
	}
	c, err := native.DecodeMarkCopy(msg.Data)
	if err != nil {
		t.Fatalf("decode the copy of %s's record: %v", sid, err)
	}
	return c, true
}

// requireNoMarkState fails the test where sid has a record in envoy_session_marks or its copy in
// envoy_fanout.
func requireNoMarkState(t *testing.T, r *Rig, what, sid string) {
	t.Helper()
	if rec, ok := r.Record(t, sid); ok {
		t.Errorf("%s: %s's record %+v stands, want none", what, sid, rec)
	}
	if c, ok := markCopy(t, r, sid); ok {
		t.Errorf("%s: %s's copy %+v stands, want none", what, sid, c)
	}
}

// registerContexts registers each of contexts with no topic and waits until each mailbox holds its
// registration marker: fan-out's view holds each head registered.
func registerContexts(t *testing.T, r *Rig, contexts ...*fanouttest.HeadContext) {
	t.Helper()
	for _, c := range contexts {
		c.Register()
	}
	for _, c := range contexts {
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	}
}

// startOwnerRig is a rig of one partition with fan-out running on member 0, its marks on.
func startOwnerRig(t *testing.T, o RigOptions) (*Rig, *Fanout) {
	t.Helper()
	r := StartRig(t, o)
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, f)
	return r, f
}

// marks-v-owner (1): mark a session whose every context names the mark's owner and binding, with
// the owner's stand-in publishing from an account of its own through a same-name service import
// into the account that holds ENVOY_NOTIFICATIONS. Pass: the mark is applied.
func TestMarksVOwner1(t *testing.T) {
	t.Parallel()
	const sid = "ses_owner_every_context"
	r, _ := startOwnerRig(t, RigOptions{})
	registerContexts(t, r, r.Context(sid, 1, 1), r.Context(sid, 2, 1))
	if got := testnats.ConnAccount(t, r.Owner.Conn()); got != nativeaccounts.OwnerAccount {
		t.Fatalf("the owner stand-in connects into %s, want %s, an account of its own", got, nativeaccounts.OwnerAccount)
	}

	id, p := r.Mark(t, sid, 1, 1)
	block, err := r.Ops.Leader(bus.Stream).StoredHeaderBlock(testnats.Context(t), bus.Stream, p)
	if err != nil {
		t.Fatalf("read the mark's stored header block at %d: %v", p, err)
	}
	if want := "NATS/1.0\r\n" + native.HeaderNatsMsgID + ": " + id + "\r\n\r\n"; string(block) != want {
		t.Errorf("the owner's mark crossed its account's import and is stored with the block %q, want %q: the owner's Nats-Msg-Id alone", block, want)
	}
	if answer := answerOf(t, r, "the owner's mark", sid, id); answer.Applied == nil {
		t.Fatalf("the owner's mark of %s, whose every context names the owner and binding, is answered %+v, want applied", sid, answer.MarkAnswer)
	}
	rec, ok := r.Record(t, sid)
	if !ok || rec.Owner != nativeaccounts.RigOwner || rec.BindingGeneration != 1 || rec.N != 1 || rec.PublicationID != id || rec.Source.Seq != p || rec.Ended != nil {
		t.Fatalf("%s's record reads %+v, %t; want the owner's standing mark %s at %d, binding 1, N 1", sid, rec, ok, id, p)
	}
}

// marks-v-owner (2): mark a session one of whose contexts names another owner. Pass: the mark is
// refused not_owner.
func TestMarksVOwner2(t *testing.T) {
	t.Parallel()
	const sid = "ses_owner_other_owner"
	r, _ := startOwnerRig(t, RigOptions{})
	other := r.Heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project, "P2"}, otherOwner, 1))
	registerContexts(t, r, r.Context(sid, 1, 1), other)

	id, _ := r.Mark(t, sid, 1, 1)
	refusedNotOwner(t, "a session with a context of "+otherOwner, answerOf(t, r, "the owner's mark", sid, id))
	requireNoMarkState(t, r, "after the refusal", sid)
}

// marks-v-owner (3): mark a session that has no context head anywhere, with the heads read
// answered by a leader. Pass: the mark is refused not_owner only after a leader listing finds no
// live head.
func TestMarksVOwner3(t *testing.T) {
	t.Parallel()
	const sid = "ses_owner_no_head"
	r, f := startOwnerRig(t, RigOptions{})

	refused := f.Proxy.RefuseRequests(recordsInfo, headKeysOf(sid))
	id, _ := r.Mark(t, sid, 1, 1)
	requireNoAnswer(t, r, "while the leader's listing of the session's head keys does not answer", sid, id)
	refused.Release()
	if refused.Requests() == 0 {
		t.Fatalf("the mark of %s, which has no head anywhere, sent no listing of its head keys", sid)
	}
	listed := f.Proxy.RecordAnswers(recordsInfo, headKeysOf(sid))
	id, _ = r.Mark(t, sid, 1, 1)
	refusedNotOwner(t, "once the leader's listing answers", answerOf(t, r, "the owner's retry", sid, id))
	if len(listed.Answers()) == 0 {
		t.Fatalf("the retry of %s was refused with no leader listing of its head keys", sid)
	}
	requireNoMarkState(t, r, "after the refusal", sid)
}

// leaderless rewrites a STREAM.INFO answer as a member that knows no leader of its group answers it.
func leaderless(t *testing.T) func(testnats.Answer) testnats.Answer {
	return func(a testnats.Answer) testnats.Answer {
		var info map[string]any
		if err := json.Unmarshal(a.Data, &info); err != nil {
			t.Errorf("decode the STREAM.INFO answer %q: %v", a.Data, err)
			return a
		}
		if cluster, ok := info["cluster"].(map[string]any); ok {
			delete(cluster, "leader")
		}
		data, err := json.Marshal(info)
		if err != nil {
			t.Errorf("encode the leaderless STREAM.INFO answer: %v", err)
			return a
		}
		return testnats.Answer{Header: a.Header, Data: data}
	}
}

// noResponders is the answer NATS gives a request that reaches no responder.
var noResponders = testnats.Answer{Header: []byte("NATS/1.0 503\r\n\r\n")}

// pauseHeadsSource pauses the rig's source of envoy_context_records' heads into
// ENVOY_NOTIFICATIONS, as a source that falls behind stores nothing, or resumes it, as the
// operator of the bucket's account.
func pauseHeadsSource(t *testing.T, r *Rig, paused bool) {
	t.Helper()
	body := []byte(`{}`)
	if paused {
		body = []byte(`{"pause_until":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano) + `"}`)
	}
	msg, err := r.Ops.Conn(store.ContextRecordsStream).RequestWithContext(testnats.Context(t),
		"$JS.API.CONSUMER.PAUSE."+store.ContextRecordsStream+"."+store.ContextHeadsConsumer(1), body)
	if err != nil || strings.Contains(string(msg.Data), `"error"`) {
		t.Fatalf("pause the heads' source (%t): %v, %v", paused, msg, err)
	}
}

// unsourcedRegistration writes into envoy_context_records, as catch-up's step 2 commits one, a
// creation record and then a registration of session sid's context of auth, whose authority parts
// it stores first, without waiting for the bucket's source to land either: a live head that
// fan-out's view does not hold while the source stores nothing.
func unsourcedRegistration(t *testing.T, r *Rig, sid string, auth native.ContextAuthority) string {
	t.Helper()
	ctx := testnats.Context(t)
	c := r.Heads.ContextOf(sid, auth)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, auth)
	if err != nil {
		t.Fatalf("the authority parts of %s/%s: %v", sid, c.Ctx, err)
	}
	kv, err := r.Ops.JetStream(store.ContextRecordsStream).KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	key, err := native.ContextHeadKey(sid, c.Ctx)
	if err != nil {
		t.Fatalf("the head key of %s/%s: %v", sid, c.Ctx, err)
	}
	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		t.Fatalf("encode a creation record: %v", err)
	}
	revision, err := kv.Create(ctx, key, creation)
	if err != nil {
		t.Fatalf("create the head key of %s/%s: %v", sid, c.Ctx, err)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a change id: %v", err)
	}
	change := hex.EncodeToString(b[:])
	identity := listenerwire.CatchupHeadIdentity{Origin: r.StreamIdentity(t, store.ContextRecordsStream)}
	head := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{
			ID: change, Identity: identity,
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.StreamIdentity(t, native.MailboxStream), ContextWatermark: native.ContextWatermark{At: time.Now().UTC()}},
		},
		Change: listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}},
		Parts:  uint64(len(parts)),
	}
	value, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("encode the registration of %s/%s: %v", sid, c.Ctx, err)
	}
	if _, err := kv.Update(ctx, key, value, revision); err != nil {
		t.Fatalf("commit the registration of %s/%s on revision %d: %v", sid, c.Ctx, revision, err)
	}
	return c.Ctx
}

// marks-v-owner (3b): mark a session with a live head that names the mark's owner and binding and
// that fan-out's view does not yet hold, with the heads read answered by a member of a group with no
// leader, then by no responder, then by the leader. Pass: on the leaderless and no-responder
// answers fan-out sends no answer and applies nothing, and the owner's retry of the same N is
// applied once fan-out's view holds the head.
func TestMarksVOwner3b(t *testing.T) {
	t.Parallel()
	const sid = "ses_owner_lacked_head"
	r, f := startOwnerRig(t, RigOptions{})
	pauseHeadsSource(t, r, true)
	lacked := unsourcedRegistration(t, r, sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, nativeaccounts.RigOwner, 1))
	filter := headKeysOf(sid)

	rewritten := f.Proxy.RewriteAnswers(recordsInfo, filter, leaderless(t))
	id, _ := r.Mark(t, sid, 1, 1)
	requireNoAnswer(t, r, "while a member that knows no leader answers the listing of a head the view lacks", sid, id)
	rewritten.Release()
	if rewritten.Rewritten() == 0 {
		t.Fatalf("the mark of %s, whose head the view lacks, sent no listing of its head keys", sid)
	}
	requireNoMarkState(t, r, "on the leaderless answer", sid)

	unreached := f.Proxy.StaleAnswers(recordsInfo, filter, testnats.UntilReleased, noResponders)
	id, _ = r.Mark(t, sid, 1, 1)
	requireNoAnswer(t, r, "while the listing of a head the view lacks reaches no responder", sid, id)
	unreached.Release()
	if unreached.Requests() == 0 {
		t.Fatalf("the retry of %s sent no listing of its head keys", sid)
	}
	requireNoMarkState(t, r, "on the no-responder answer", sid)

	listed := f.Proxy.RecordAnswers(recordsInfo, filter)
	id, _ = r.Mark(t, sid, 1, 1)
	requireNoAnswer(t, r, "once the leader's listing names the head the view lacks", sid, id)
	if len(listed.Answers()) == 0 {
		t.Fatalf("the retry of %s sent no listing of its head keys to the leader", sid)
	}
	requireNoMarkState(t, r, "while the view lacks the head", sid)

	pauseHeadsSource(t, r, false)
	c := &fanouttest.HeadContext{SID: sid, Ctx: lacked}
	r.AwaitItems(t, "once the source lands the head", c, native.MarkerRegistration)
	id, p := r.Mark(t, sid, 1, 1)
	if answer := answerOf(t, r, "once the view holds the head", sid, id); answer.Applied == nil {
		t.Fatalf("once fan-out's view holds the head, the owner's retry of N 1 is answered %+v, want applied", answer.MarkAnswer)
	}
	if rec, ok := r.Record(t, sid); !ok || rec.PublicationID != id || rec.Source.Seq != p {
		t.Fatalf("%s's record reads %+v, %t; want the retry %s at %d", sid, rec, ok, id, p)
	}
}

// retirementsOf are the contexts of sid that fan-out's partition 0 requested the retirement of,
// each with the head revisions requested.
func retirementsOf(t *testing.T, r *Rig, sid string) map[string][]uint64 {
	t.Helper()
	out := map[string][]uint64{}
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(0)) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if req.SessionID == sid {
			out[req.ContextID] = append(out[req.ContextID], req.Revision)
		}
	}
	return out
}

// marks-v-owner (4): end a mark of a session that holds contexts of two bindings. Pass: only the
// end's own binding's contexts change.
func TestMarksVOwner4(t *testing.T) {
	t.Parallel()
	const sid = "ses_owner_two_bindings"
	r, _ := startOwnerRig(t, RigOptions{})
	older, own := r.Context(sid, 1, 1), r.Context(sid, 2, 2)
	registerContexts(t, r, older, own)
	id, _ := r.Mark(t, sid, 2, 1)
	if answer := answerOf(t, r, "the mark of binding 2", sid, id); answer.Applied == nil {
		t.Fatalf("the mark of %s at binding 2 is answered %+v, want applied", sid, answer.MarkAnswer)
	}

	if _, err := r.Owner.End(testnats.Context(t), sid, native.MarkEndCaseB, 2, 1); err != nil {
		t.Fatalf("the owner's end (b) of %s at binding 2: %v", sid, err)
	}
	testwait.Until(t, "the end (b) of binding 2 to end "+sid+"'s mark", func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseB
	})
	testwait.Until(t, "the retirement request of binding 2's context "+own.Ctx, func() (map[string][]uint64, bool) {
		got := retirementsOf(t, r, sid)
		return got, len(got[own.Ctx]) > 0
	})
	for until := time.Now().Add(unanswered); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if got := retirementsOf(t, r, sid); len(got[older.Ctx]) > 0 || len(got) != 1 {
			t.Fatalf("the end (b) of binding 2 requested the retirements %v, want %s's alone: binding 1's context %s changed", got, own.Ctx, older.Ctx)
		}
		if value, kept := r.Kept(t, older); !kept {
			t.Fatalf("binding 1's context %s reads %+v once binding 2's end applied, want it kept registered", older.Ctx, value)
		}
	}
}

// laneOf fetches up to n of the messages owner's lane durable holds unread, as owner's user,
// within wait.
func laneOf(t *testing.T, consumer jetstream.Consumer, n int, wait time.Duration) []jetstream.Msg {
	t.Helper()
	batch, err := consumer.Fetch(n, jetstream.FetchMaxWait(wait))
	if err != nil {
		t.Fatalf("pull the owner's lane: %v", err)
	}
	var out []jetstream.Msg
	for msg := range batch.Messages() {
		out = append(out, msg)
	}
	return out
}

// marks-v-owner (5): store a wake on an owner-form lane for a session with mail of two projects,
// and read it as an identity that sees neither. Pass: the wake names only the session and the
// oldest waiting time.
func TestMarksVOwner5(t *testing.T) {
	t.Parallel()
	const sid, second = "ses_owner_wake_privacy", "P2"
	r, _ := startOwnerRig(t, RigOptions{})
	inProject, inBoth := r.Context(sid, 1, 1), r.Context(sid, 2, 1)
	registerContexts(t, r, inProject, inBoth)
	id, _ := r.Mark(t, sid, 1, 1)
	if answer := answerOf(t, r, "the owner's mark", sid, id); answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
	}
	r.Owner.Stop()

	ctx := testnats.Context(t)
	first, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"`+Project+` mail"}`))
	if err != nil {
		t.Fatalf("store %s's mail of %s: %v", sid, Project, err)
	}
	later, err := r.Rig.Senders(t, 2, second, SenderSession).Daemon(ctx, sid, []byte(`{"test":"`+second+` mail"}`))
	if err != nil {
		t.Fatalf("store %s's mail of %s: %v", sid, second, err)
	}
	r.AwaitItems(t, "the mail of both projects", inBoth, native.MarkerRegistration, CopyOf(first), CopyOf(later))
	r.AwaitItems(t, "the mail of "+Project, inProject, native.MarkerRegistration, CopyOf(first))

	reader := r.Connect(t, 1, r.Rig.Owner)
	if got := testnats.ConnAccount(t, reader); got != nativeaccounts.OwnerAccount {
		t.Fatalf("the reader connects into %s, want %s, whose identity sees neither %s nor %s", got, nativeaccounts.OwnerAccount, Project, second)
	}
	js, err := jetstream.New(reader)
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	consumer, err := js.Consumer(ctx, bus.Stream, nativeaccounts.OwnerLaneDurable(nativeaccounts.RigOwner))
	if err != nil {
		t.Fatalf("read the owner's lane durable as the owner: %v", err)
	}
	source, err := r.Ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, first)
	if err != nil {
		t.Fatalf("read %s's oldest waiting mail at %d: %v", sid, first, err)
	}
	firstAt := source.Time
	var wakes int
	testwait.Until(t, "a wake of "+sid+" on the owner's lane, read as the owner", func() (int, bool) {
		for _, msg := range laneOf(t, consumer, 16, time.Second) {
			if err := msg.Ack(); err != nil {
				t.Fatalf("acknowledge the lane message as the owner: %v", err)
			}
			var top map[string]json.RawMessage
			if err := json.Unmarshal(msg.Data(), &top); err != nil {
				t.Fatalf("the lane message %q does not decode: %v", msg.Data(), err)
			}
			raw, ok := top[native.LaneKindMarkedMail]
			if !ok {
				continue
			}
			var wake map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wake); err != nil {
				t.Fatalf("the wake %q does not decode: %v", raw, err)
			}
			if got := slices.Sorted(maps.Keys(top)); !slices.Equal(got, []string{native.LaneKindMarkedMail, "v"}) {
				t.Errorf("the wake %s holds the fields %v, want the version and the wake alone", msg.Data(), got)
			}
			if got := slices.Sorted(maps.Keys(wake)); !slices.Equal(got, []string{"oldest_waiting_at", "session"}) {
				t.Errorf("the wake %s names %v, want the session and the oldest waiting time alone", msg.Data(), got)
			}
			if got := slices.Sorted(maps.Keys(msg.Headers())); !slices.Equal(got, []string{native.HeaderNatsMsgID}) {
				t.Errorf("the wake %s is stored with the headers %v, want its Nats-Msg-Id alone", msg.Data(), msg.Headers())
			}
			for _, leak := range []string{Project, second, inProject.Ctx, inBoth.Ctx} {
				if strings.Contains(string(msg.Data()), leak) || strings.Contains(msg.Headers().Get(native.HeaderNatsMsgID), leak) {
					t.Errorf("the wake %s, %v names %q, which an identity that sees neither project may not learn", msg.Data(), msg.Headers(), leak)
				}
			}
			m, err := native.DecodeLaneMessage(msg.Data())
			if err != nil || m.MarkedMail == nil || m.MarkedMail.Session != sid {
				t.Errorf("the wake %s decodes as %+v, %v; want a wake of %s", msg.Data(), m, err, sid)
				continue
			}
			if at := m.MarkedMail.OldestWaitingAt; at.Before(firstAt.Add(-time.Second)) || at.After(time.Now()) {
				t.Errorf("the wake names the oldest waiting time %v, want the time of %s's oldest waiting mail, stored at %v", at, sid, firstAt)
			}
			wakes++
		}
		return wakes, wakes > 0
	})
}

// marks-v-owner (6): mark a session every one of whose contexts names no owner. Pass: the mark is
// refused not_owner and creates no record.
func TestMarksVOwner6(t *testing.T) {
	t.Parallel()
	const sid = "ses_owner_no_owner"
	r, _ := startOwnerRig(t, RigOptions{})
	registerContexts(t, r,
		r.Heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, []string{Project}, "", 0)),
		r.Heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopeNone, false, nil, "", 0)))

	id, _ := r.Mark(t, sid, 1, 1)
	refusedNotOwner(t, "a session whose every context names no owner", answerOf(t, r, "the owner's mark", sid, id))
	requireNoMarkState(t, r, "after the refusal", sid)
}
