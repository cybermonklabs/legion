//go:build natslive

package markcheck

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	vrReadWait     = 12 * time.Second
	vrDecodeWait   = 8 * time.Second
	vrRetireWithin = time.Minute
	vrSetupWait    = 45 * time.Second
	vrOwnerRetry   = 10 * time.Second
	// vrEndRetryLast is the longest fan-out's end step waits on its retry list before it tries a
	// held end again, and so reads that end's undecoded heads again.
	vrEndRetryLast = time.Minute
	vrReadPoll     = 50 * time.Millisecond
)

func vrWithin[T any](t *testing.T, what string, d time.Duration, read func() (T, bool)) T {
	t.Helper()
	for until := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		got, ok := read()
		if ok {
			return got
		}
		if time.Now().After(until) {
			t.Fatalf("%s: it did not hold within %s; last read: %+v", what, d, got)
		}
	}
}

func vrRegister(t *testing.T, r *Rig, contexts ...*fanouttest.HeadContext) {
	t.Helper()
	for _, c := range contexts {
		c.Register()
	}
	for _, c := range contexts {
		vrWithin(t, "the registration marker in "+c.SID+"/"+c.Ctx+"'s mailbox", vrSetupWait, func() ([]string, bool) {
			items := r.Items(t, c)
			return items, slices.Contains(items, native.MarkerRegistration)
		})
	}
}

func vrAuthority(binding uint64, readOnly bool, projects ...string) native.ContextAuthority {
	return native.NewContextAuthority(native.ProjectScopePerson, readOnly, projects, nativeaccounts.RigOwner, binding)
}

func vrProjects(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("P%02d", i+1)
	}
	return out
}

func vrMark(t *testing.T, r *Rig, sid string, binding, n uint64, host, title string) (string, uint64) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("draw a publication id: %v", err)
	}
	id := hex.EncodeToString(b[:])
	body, err := native.EncodeMarkSource(native.MarkSource{
		Owner: nativeaccounts.RigOwner, Session: sid, PublicationID: id, Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding,
		Host: &host, Title: &title,
	})
	if err != nil {
		t.Fatalf("encode the mark of %s at N %d: %v", sid, n, err)
	}
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	js, err := jetstream.New(r.Owner.Conn())
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
	if err != nil || ack.Stream != bus.Stream || ack.Duplicate {
		t.Fatalf("store the mark of %s at N %d: %+v, %v", sid, n, ack, err)
	}
	return id, ack.Sequence
}

// vrText is a record's host or title as a failure names it: quoted, or absent where nil.
func vrText(s *string) string {
	if s == nil {
		return "absent"
	}
	return fmt.Sprintf("%q", *s)
}

func vrApplied(t *testing.T, r *Rig, what, sid, id string) LaneAnswer {
	t.Helper()
	for until := time.Now().Add(vrSetupWait); ; time.Sleep(100 * time.Millisecond) {
		if answers := r.AnswersTo(t, sid, id); len(answers) > 0 {
			if answers[0].Applied == nil {
				t.Fatalf("%s: the mark %s of %s is answered %+v, want applied", what, id, sid, answers[0].MarkAnswer)
			}
			return answers[0]
		}
		if time.Now().After(until) {
			rec, found := r.Record(t, sid)
			t.Fatalf("%s: fan-out did not answer the mark %s of %s within %s; the session's record %+v (found %t), its answers on the lane %+v",
				what, id, sid, vrSetupWait, rec, found, r.AnswersOf(t, nativeaccounts.RigOwner, sid))
		}
	}
}

func vrAnswerWithin(t *testing.T, r *Rig, what, sid, id string, d time.Duration) LaneAnswer {
	t.Helper()
	for until := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		if answers := r.AnswersTo(t, sid, id); len(answers) > 0 {
			return answers[0]
		}
		if time.Now().After(until) {
			rec, found := r.Record(t, sid)
			t.Fatalf("%s: fan-out did not answer the mark %s of %s within %s; the session's record %+v (found %t), its answers on the lane %+v",
				what, id, sid, d, rec, found, r.AnswersOf(t, nativeaccounts.RigOwner, sid))
		}
	}
}

func vrStanding(t *testing.T, r *Rig, what, sid string, binding, n uint64) native.MarkRecord {
	t.Helper()
	return vrWithin(t, what+": "+sid+"'s record standing at binding "+fmt.Sprint(binding)+" and N "+fmt.Sprint(n), vrSetupWait, func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, ok && rec.Ended == nil && rec.BindingGeneration == binding && rec.N == n
	})
}

func vrEnded(t *testing.T, r *Rig, what, sid, endCase string, binding uint64) native.MarkRecord {
	t.Helper()
	return vrWithin(t, what+": "+sid+"'s record of binding "+fmt.Sprint(binding)+" ended ("+endCase+")", vrSetupWait, func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, sid)
		return rec, ok && rec.BindingGeneration == binding && rec.Ended != nil && rec.Ended.Case == endCase
	})
}

func vrMarkTime(t *testing.T, r *Rig, sid string, p uint64) time.Time {
	t.Helper()
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	for _, msg := range r.Messages(t, bus.Stream, subject) {
		if msg.Sequence == p {
			return msg.Time
		}
	}
	t.Fatalf("ENVOY_NOTIFICATIONS holds no mark of %s at %d", sid, p)
	return time.Time{}
}

func vrRequireMarkedAt(t *testing.T, r *Rig, what, sid string, rec native.MarkRecord, p uint64) {
	t.Helper()
	stored := vrMarkTime(t, r, sid, p)
	if rec.Source.Seq != p || !rec.MarkedAt.Equal(stored) {
		t.Errorf("%s: %s's record holds marked_at %s at the source position %d, want the JetStream timestamp %s of the mark message at %d",
			what, sid, rec.MarkedAt.Format(time.RFC3339Nano), rec.Source.Seq, stored.Format(time.RFC3339Nano), p)
	}
}

func vrRequireVisibility(t *testing.T, what string, rec native.MarkRecord, known bool, projects []string) {
	t.Helper()
	v := rec.StoredVisibility
	switch {
	case !known && v != nil && v.Known:
		t.Errorf("%s: the record's visibility is %+v, want unknown", what, *v)
	case known && (v == nil || !v.Known || !slices.Equal(v.Projects, projects)):
		t.Errorf("%s: the record's visibility is %+v, want the list %q", what, v, projects)
	}
}

func vrEndAnswer(t *testing.T, r *Rig, what, sid string, within time.Duration, holds func(native.EndAnswer) bool) LaneEnd {
	t.Helper()
	for until := time.Now().Add(within); ; time.Sleep(100 * time.Millisecond) {
		answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid)
		for _, a := range answers {
			if holds(a.EndAnswer) {
				return a
			}
		}
		if time.Now().After(until) {
			t.Fatalf("%s: fan-out's end answers to %s within %s are %+v, none of the one wanted", what, sid, within, answers)
		}
	}
}

func vrEndedAs(endCase string, n uint64) func(native.EndAnswer) bool {
	return func(a native.EndAnswer) bool { return a.Ended != nil && a.Ended.Case == endCase && a.Ended.N == n }
}

func vrOwnerEnd(t *testing.T, r *Rig, sid, kind string, binding, n uint64) {
	t.Helper()
	if _, err := r.Owner.End(testnats.Context(t), sid, kind, binding, n); err != nil {
		t.Fatalf("the owner's end (%s) of %s at binding %d and N %d: %v", kind, sid, binding, n, err)
	}
}

func vrAwaitRetirement(t *testing.T, r *Rig, what, sid, ctx string, within time.Duration) {
	t.Helper()
	for until := time.Now().Add(within); ; time.Sleep(100 * time.Millisecond) {
		got := retirementsOf(t, r, sid)
		if len(got[ctx]) > 0 {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("%s: partition 0 requested the retirements %v of %s within %s, none of %s", what, got, sid, within, ctx)
		}
	}
}

// vrReads holds the time of each answer to a read of a context's first authority part at
// envoy_context_records' leader that crosses the proxy, stamped within vrReadPoll of its arrival.
type vrReads struct {
	mu sync.Mutex
	at []time.Time
}

// vrPartReads starts stamping the answers to the reads of the first authority part of sid's context
// of auth, as the owner check and the end step read it, until the test ends. Made before the read is
// held, it also stamps the answers to the reads that the hold releases.
func vrPartReads(t *testing.T, proxy *testnats.Proxy, sid string, auth native.ContextAuthority) *vrReads {
	t.Helper()
	ctx, err := native.ContextID(sid, auth)
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	first, err := native.ContextAuthorityKey(sid, ctx, 0)
	if err != nil {
		t.Fatalf("the first authority key of %s/%s: %v", sid, ctx, err)
	}
	answers := proxy.RecordAnswers("$JS.API.STREAM.MSG.GET."+store.ContextRecordsStream, `"last_by_subj":"$KV.`+native.ContextRecordsBucket+`.`+first+`"`)
	reads := &vrReads{}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for seen := 0; ; {
			select {
			case <-done:
				return
			case <-time.After(vrReadPoll):
			}
			n, now := len(answers.Answers()), time.Now()
			reads.mu.Lock()
			for ; seen < n; seen++ {
				reads.at = append(reads.at, now)
			}
			reads.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		close(done)
		<-stopped
	})
	return reads
}

// since is the times of the answers stamped at or after from.
func (r *vrReads) since(from time.Time) []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, _ := slices.BinarySearchFunc(r.at, from, time.Time.Compare)
	return slices.Clone(r.at[i:])
}

// vrRetiredAt is the stored time of partition 0's first retirement request of sid's context ctx.
func vrRetiredAt(t *testing.T, r *Rig, sid, ctx string) (time.Time, bool) {
	t.Helper()
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(0)) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if req.SessionID == sid && req.ContextID == ctx {
			return msg.Time, true
		}
	}
	return time.Time{}, false
}

// vrRetiredAfterARead waits for partition 0's retirement request of sid's context ctx and requires it
// within vrRetireWithin of the latest read of reads answered before it since released, when the
// context's held read was released. Fan-out reads again only on the end step's retry list, so the
// wait for that read is bounded by vrEndRetryLast.
func vrRetiredAfterARead(t *testing.T, r *Rig, what, sid, ctx string, reads *vrReads, released time.Time) {
	t.Helper()
	retired := vrWithin(t, what+": partition 0's retirement request of "+sid+"/"+ctx, time.Until(released.Add(vrEndRetryLast+vrReadWait+vrRetireWithin)), func() (time.Time, bool) {
		return vrRetiredAt(t, r, sid, ctx)
	})
	var read time.Time
	for _, at := range reads.since(released) {
		if !at.After(retired.Add(2 * vrReadPoll)) {
			read = at
		}
	}
	switch {
	case read.IsZero():
		t.Errorf("%s: partition 0 requested the retirement of %s/%s at %s with no read of its parts answered since its release at %s", what, sid, ctx, retired, released)
	case retired.Sub(read) > vrRetireWithin:
		t.Errorf("%s: partition 0 requested the retirement of %s/%s %s after the read that named the end's binding, want within %s", what, sid, ctx, retired.Sub(read), vrRetireWithin)
	}
}

func vrRequireNoRetirement(t *testing.T, r *Rig, what, sid string, ctxs ...string) {
	t.Helper()
	got := retirementsOf(t, r, sid)
	for _, ctx := range ctxs {
		if len(got[ctx]) > 0 {
			t.Errorf("%s: partition 0 requested the retirement of %s/%s at %v, want none", what, sid, ctx, got[ctx])
		}
	}
}

func vrHead(t *testing.T, r *Rig, key protocol.ContextKey) listenerwire.CatchupContextHead {
	t.Helper()
	subject, err := native.ContextHeadKeySubject(key.Session, key.Context)
	if err != nil {
		t.Fatalf("the head-key subject of %s/%s: %v", key.Session, key.Context, err)
	}
	msg, err := r.Ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, subject)
	if err != nil {
		t.Fatalf("read the head key of %s/%s at the leader: %v", key.Session, key.Context, err)
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
	if err != nil {
		t.Fatalf("decode the head of %s/%s: %v", key.Session, key.Context, err)
	}
	return head
}

func vrRequireWireRegistered(t *testing.T, r *Rig, what string, key protocol.ContextKey) {
	t.Helper()
	if head := vrHead(t, r, key); head.Status != listenerwire.CatchupStatusRegistered {
		t.Errorf("%s: the head key of %s/%s reads %s, want it wire-registered", what, key.Session, key.Context, head.Status)
	}
}

func vrAwaitStatus(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext, status listenerwire.FanoutContextStatus) {
	t.Helper()
	vrWithin(t, what+": fan-out's value of "+c.SID+"/"+c.Ctx+" to read "+string(status), vrSetupWait, func() (listenerwire.FanoutContextState, bool) {
		v, ok := r.ContextValue(t, c)
		return v, ok && v.Status == status
	})
}

func vrLose(t *testing.T, r *Rig, c *fanouttest.HeadContext) {
	t.Helper()
	head := c.Head()
	head.Lost = listenerwire.CatchupLostKept
	c.Write(head)
	vrAwaitStatus(t, r, "the loss mark", c, listenerwire.FanoutContextStatusUnknown)
}

func vrRetireOwn(t *testing.T, r *Rig, c *fanouttest.HeadContext) {
	t.Helper()
	c.Retire()
	vrAwaitStatus(t, r, "the session's own retirement", c, listenerwire.FanoutContextStatusRetired)
}

func vrUntil(at time.Time) {
	time.Sleep(time.Until(at))
}

func vrEndKeyPresent(t *testing.T, r *Rig, sid string) bool {
	t.Helper()
	key, err := native.MarkEndKey(nativeaccounts.RigOwner, sid, false)
	if err != nil {
		t.Fatalf("the owner's end key of %s: %v", sid, err)
	}
	stream := "KV_" + native.EndsBucket
	msg, err := r.Ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+native.EndsBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return false
	}
	if err != nil {
		t.Fatalf("read the owner's end key of %s at the leader: %v", sid, err)
	}
	return natsgo.Header(msg.Header).Get("KV-Operation") == ""
}

func vrRecordsInfo(t *testing.T, r *Rig, key string) testnats.Answer {
	t.Helper()
	stream := store.ContextRecordsStream
	msg, err := r.Ops.Conn(stream).Request(recordsInfo, []byte(`{"subjects_filter":"$KV.`+native.ContextRecordsBucket+`.`+key+`"}`), 5*time.Second)
	if err != nil {
		t.Fatalf("read the information of %s: %v", stream, err)
	}
	return testnats.Answer{Data: msg.Data}
}

func vrMarkAll(t *testing.T, r *Rig, what string, binding uint64, sids ...string) {
	t.Helper()
	for _, sid := range sids {
		vrMarkApplied(t, r, what, sid, binding, 1)
	}
}

func vrMarkApplied(t *testing.T, r *Rig, what, sid string, binding, n uint64) LaneAnswer {
	t.Helper()
	a := vrMarkAnswered(t, r, what, sid, binding, n, 2*vrSetupWait)
	if a.Applied == nil {
		t.Fatalf("%s: the mark of %s at N %d is answered %+v, want applied", what, sid, n, a.MarkAnswer)
	}
	return a
}

// vrMarkAnswered marks sid at n and, as the owner does, marks it again at the same n each
// vrOwnerRetry until fan-out answers one of those marks; it returns that first answer.
func vrMarkAnswered(t *testing.T, r *Rig, what, sid string, binding, n uint64, within time.Duration) LaneAnswer {
	t.Helper()
	var ids []string
	for until := time.Now().Add(within); ; {
		id, _ := r.Mark(t, sid, binding, n)
		ids = append(ids, id)
		for retryAt := time.Now().Add(vrOwnerRetry); time.Now().Before(retryAt); time.Sleep(100 * time.Millisecond) {
			for _, id := range ids {
				if answers := r.AnswersTo(t, sid, id); len(answers) > 0 {
					return answers[0]
				}
			}
		}
		if time.Now().After(until) {
			rec, found := r.Record(t, sid)
			t.Fatalf("%s: fan-out answered none of the owner's marks %v of %s at N %d within %s; the session's record %+v (found %t), its answers on the lane %+v",
				what, ids, sid, n, within, rec, found, r.AnswersOf(t, nativeaccounts.RigOwner, sid))
		}
	}
}

func vrCopyTTL(t *testing.T, r *Rig, what string, c *fanouttest.HeadContext, source uint64) {
	t.Helper()
	msg := vrWithin(t, what+": the copy of "+fmt.Sprint(source)+" in "+c.SID+"/"+c.Ctx+"'s mailbox", vrSetupWait, func() (bus.SubjectMessage, bool) {
		for _, msg := range r.Copies(t, c) {
			if natsgo.Header(msg.Header).Get(native.HeaderSourceSeq) == fmt.Sprint(source) {
				return msg, true
			}
		}
		return bus.SubjectMessage{}, false
	})
	if got, want := natsgo.Header(msg.Header).Get(native.HeaderNatsTTL), r.Settings.CopyTTL.String(); got != want {
		t.Errorf("%s: the copy of %d in %s/%s carries Nats-TTL %q, want the ordinary copy TTL %q", what, source, c.SID, c.Ctx, got, want)
	}
}

// TestMarksVRecord1 is marks-v-record (1): apply a mark, answer the owner's retry of the same N, and
// update the record, reading marked_at after each step. Pass: marked_at equals the mark message's
// JetStream timestamp at its source position after every step.
func TestMarksVRecord1(t *testing.T) {
	t.Parallel()
	const sid = "ses_record_marked_at"
	r, _ := startOwnerRig(t, RigOptions{})
	vrRegister(t, r, r.Context(sid, 1, 1))

	id, p := r.Mark(t, sid, 1, 1)
	vrApplied(t, r, "the mark at N 1", sid, id)
	vrRequireMarkedAt(t, r, "after the mark at N 1 applied", sid, vrStanding(t, r, "the mark at N 1", sid, 1, 1), p)

	retry, _ := r.Mark(t, sid, 1, 1)
	vrApplied(t, r, "the owner's retry of N 1", sid, retry)
	rec, _ := r.Record(t, sid)
	vrRequireMarkedAt(t, r, "after the owner's retry of N 1", sid, rec, p)

	update, q := r.Mark(t, sid, 1, 2)
	vrApplied(t, r, "the update to N 2", sid, update)
	vrRequireMarkedAt(t, r, "after the update to N 2", sid, vrStanding(t, r, "the update to N 2", sid, 1, 2), q)
}

// TestMarksVRecord2 is marks-v-record (2), its sessions with decoded contexts: mark sessions whose
// matching contexts share one project list, share an empty list, hold two different lists, hold a
// live head whose verified decode the heads view took at an earlier revision of the same context
// id, with a later head revision of that context applied and every part read of it held, for a
// first mark; and mark sessions whose matching contexts hold 64 project keys, and 65. Pass: the
// same list, an empty list, unknown; for the earlier decode, the first mark decided from that decode
// with its list and no answered part read needed; then the 64 keys and unknown. The undecoded heads'
// runs are TestMarksVRecord2Unanswered, TestMarksVRecord2UnansweredFifthAndSixth,
// TestMarksVRecord2Undecodable and TestMarksVRecord2FencedAbsent.
func TestMarksVRecord2(t *testing.T) {
	t.Parallel()
	r, f := startOwnerRig(t, RigOptions{})
	rows := []struct {
		name, sid string
		contexts  []native.ContextAuthority
		known     bool
		projects  []string
	}{
		{"one shared list", "ses_rec_shared", []native.ContextAuthority{vrAuthority(1, false, Project, "P9"), vrAuthority(1, true, Project, "P9")}, true, []string{Project, "P9"}},
		{"a shared empty list", "ses_rec_empty", []native.ContextAuthority{vrAuthority(1, false), vrAuthority(1, true)}, true, []string{}},
		{"two different lists", "ses_rec_two_lists", []native.ContextAuthority{vrAuthority(1, false, Project), vrAuthority(1, false, Project, "P2")}, false, nil},
		{"64 project keys", "ses_rec_64_keys", []native.ContextAuthority{vrAuthority(1, false, vrProjects(64)...)}, true, vrProjects(64)},
		{"65 project keys", "ses_rec_65_keys", []native.ContextAuthority{vrAuthority(1, false, vrProjects(65)...)}, false, nil},
	}
	var contexts []*fanouttest.HeadContext
	for _, row := range rows {
		for _, auth := range row.contexts {
			contexts = append(contexts, r.Heads.ContextOf(row.sid, auth))
		}
	}

	const earlier = "ses_rec_earlier_decode"
	decoded := r.Context(earlier, 1, 1)
	vrRegister(t, r, append(contexts, decoded)...)
	release := fanouttest.BlockAuthorityPart(t, f.Proxy, protocol.ContextKey{Session: earlier, Context: decoded.Ctx})
	t.Cleanup(release)
	decoded.Follow(alpha)
	follows := decoded.Head().Follows
	vrWithin(t, "fan-out's value of "+decoded.Ctx+" to take the later head revision", vrSetupWait, func() ([]string, bool) {
		v, ok := r.ContextValue(t, decoded)
		return v.Follows, ok && slices.Equal(v.Follows, follows)
	})

	ids := map[string]string{}
	for _, row := range rows {
		ids[row.sid], _ = r.Mark(t, row.sid, 1, 1)
	}
	for _, row := range rows {
		vrApplied(t, r, row.name, row.sid, ids[row.sid])
		vrRequireVisibility(t, row.name, vrStanding(t, r, row.name, row.sid, 1, 1), row.known, row.projects)
	}

	id, _ := r.Mark(t, earlier, 1, 1)
	answer := vrAnswerWithin(t, r, "the earlier decode, every part read of "+decoded.Ctx+" held", earlier, id, vrDecodeWait)
	if answer.Applied == nil {
		t.Fatalf("the first mark beside the earlier decode is answered %+v, want applied from that decode", answer.MarkAnswer)
	}
	vrRequireVisibility(t, "the earlier decode", vrStanding(t, r, "the earlier decode", earlier, 1, 1), true, []string{Project})
}

// TestMarksVRecord2Unanswered is marks-v-record (2), variant (u), its first four sessions: a live
// loss-mark head whose first applied head copied nothing, applied while an authority part of the
// context reads absent, then the same part bytes stored again with no commit head, and each
// operation's own part read at the leader held unanswered, never the head get and never the
// adapter's read. Send the session's first mark, release the read, whose parts name the mark's
// owner and binding, and let the owner retry the same N; send a higher N of the same owner and
// binding over a second session's standing record that holds such a head, and, with the read still
// held, let the owner retry that higher N; put the owner's end (a) of a third session's standing
// mark that holds such a head; put the owner's end (b) of a fourth session's standing mark whose
// snapshot holds such a head, a registered context of the end's binding, and a loss-mark context
// whose heads view holds a decode that names the end's binding, and release the read, once with
// parts that name the end's binding and once with parts that name another binding. Pass: no answer,
// no record and no copy for the first mark until the read is released, then the read's list on the
// retry; the higher N applied with unknown, and its retry answered from the record, fields kept,
// while the read is held; the end (a) applied and answered ended while the head stays undecoded;
// the end (b) applied and answered while the head stays undecoded, with the registered context and
// the decoded loss-mark context of its binding retired; the undecoded context's stored head stays
// wire-registered while its read is held, is retired within one minute after a read that names the
// end's binding, and is not retired after a read that names another binding. Retired is fan-out's
// retirement request: no catch-up runs in the rig to act on it.
func TestMarksVRecord2Unanswered(t *testing.T) {
	t.Parallel()
	const (
		first     = "ses_rec_u_first"
		raise     = "ses_rec_u_raise"
		endA      = "ses_rec_u_end_a"
		endBOwn   = "ses_rec_u_end_b_binding"
		endBOther = "ses_rec_u_end_b_other"
	)
	r, f := startOwnerRig(t, RigOptions{})
	registeredOf := map[string]*fanouttest.HeadContext{}
	lossOf := map[string]*fanouttest.HeadContext{}
	var contexts []*fanouttest.HeadContext
	for _, sid := range []string{raise, endA, endBOwn, endBOther} {
		registeredOf[sid] = r.Context(sid, 1, 1)
		contexts = append(contexts, registeredOf[sid])
	}
	for _, sid := range []string{endBOwn, endBOther} {
		lossOf[sid] = r.Context(sid, 3, 1)
		contexts = append(contexts, lossOf[sid])
	}
	vrRegister(t, r, contexts...)
	vrMarkAll(t, r, "the standing mark", 1, raise, endA, endBOwn, endBOther)
	for _, sid := range []string{endBOwn, endBOther} {
		vrLose(t, r, lossOf[sid])
	}

	held := func(sid string, binding uint64, projects ...string) (protocol.ContextKey, func()) {
		return fanouttest.UndecodedAuthorityHead(t, r.Ops, f.Proxy, sid, fanouttest.Unanswered, vrAuthority(binding, false, projects...))
	}
	_, releaseFirst := held(first, 1, Project, "P7")
	_, releaseRaise := held(raise, 1, Project, "P5")
	_, releaseEndA := held(endA, 1, Project, "P6")
	ownReads := vrPartReads(t, f.Proxy, endBOwn, vrAuthority(1, false, Project, "P4"))
	otherReads := vrPartReads(t, f.Proxy, endBOther, vrAuthority(2, false, Project, "P4"))
	ownKey, releaseOwn := held(endBOwn, 1, Project, "P4")
	otherKey, releaseOther := held(endBOther, 2, Project, "P4")
	for _, release := range []func(){releaseFirst, releaseRaise, releaseEndA, releaseOwn, releaseOther} {
		t.Cleanup(release)
	}

	firstID, _ := r.Mark(t, first, 1, 1)
	quietUntil := time.Now().Add(vrReadWait)

	raiseID, _ := r.Mark(t, raise, 1, 2)
	raised := vrWithin(t, "the higher N while the read is held: "+raise+"'s record raised to N 2", vrReadWait+vrDecodeWait, func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, raise)
		return rec, ok && rec.Ended == nil && rec.N == 2
	})
	vrRequireVisibility(t, "the higher N beside an undecoded head", raised, false, nil)
	if answers := r.AnswersTo(t, raise, raiseID); len(answers) > 0 && answers[0].Applied == nil {
		t.Fatalf("the higher N of %s is answered %+v, want applied", raise, answers[0].MarkAnswer)
	}
	retryID, _ := r.Mark(t, raise, 1, 2)
	if a := vrAnswerWithin(t, r, "the owner's retry of the higher N while the read is held", raise, retryID, vrDecodeWait); a.Applied == nil {
		t.Fatalf("the owner's retry of the higher N of %s is answered %+v, want applied from the record", raise, a.MarkAnswer)
	}
	if rec, _ := r.Record(t, raise); !reflect.DeepEqual(rec, raised) {
		t.Errorf("after the owner's retry of the higher N %s's record is %+v, want it kept as %+v", raise, rec, raised)
	}

	vrOwnerEnd(t, r, endA, native.MarkEndCaseA, 1, 1)
	vrEndAnswer(t, r, "the end (a) while the head stays undecoded", endA, vrReadWait+vrDecodeWait, vrEndedAs(native.MarkEndCaseA, 1))
	vrEnded(t, r, "the end (a)", endA, native.MarkEndCaseA, 1)

	for _, sid := range []string{endBOwn, endBOther} {
		vrOwnerEnd(t, r, sid, native.MarkEndCaseB, 1, 1)
	}
	for _, sid := range []string{endBOwn, endBOther} {
		vrEndAnswer(t, r, "the end (b) while the head stays undecoded", sid, vrReadWait+vrDecodeWait, vrEndedAs(native.MarkEndCaseB, 1))
		vrEnded(t, r, "the end (b)", sid, native.MarkEndCaseB, 1)
		vrAwaitRetirement(t, r, "the end (b)'s registered context", sid, registeredOf[sid].Ctx, vrReadWait+vrDecodeWait)
		vrAwaitRetirement(t, r, "the end (b)'s decoded loss-mark context", sid, lossOf[sid].Ctx, vrReadWait+vrDecodeWait)
	}

	vrUntil(quietUntil)
	if answers := r.AnswersTo(t, first, firstID); len(answers) > 0 {
		t.Fatalf("while its part read is held, fan-out answered the first mark of %s with %+v, want no answer", first, answers[0].MarkAnswer)
	}
	requireNoMarkState(t, r, "while the first mark's part read is held", first)
	for _, key := range []protocol.ContextKey{ownKey, otherKey} {
		vrRequireNoRetirement(t, r, "while the undecoded context's read is held", key.Session, key.Context)
		vrRequireWireRegistered(t, r, "while the undecoded context's read is held", key)
	}

	releaseFirst()
	releaseOwn()
	releaseOther()
	released := time.Now()
	if a := vrMarkApplied(t, r, "the owner's retry once the read is released", first, 1, 1); a.Applied == nil {
		t.Fatalf("once its part read answers, the owner's retry of %s is answered %+v, want applied", first, a.MarkAnswer)
	}
	vrRequireVisibility(t, "the first mark once the read answers", vrStanding(t, r, "the first mark", first, 1, 1), true, []string{Project, "P7"})
	if c, ok := markCopy(t, r, first); !ok || c.Record == nil || c.Record.N != 1 {
		t.Errorf("the first mark's copy is %+v (found %t), want the applied record's", c, ok)
	}
	vrRetiredAfterARead(t, r, "the undecoded context once its read names the end's binding", ownKey.Session, ownKey.Context, ownReads, released)
	vrWithin(t, "a read of "+otherKey.Session+"/"+otherKey.Context+"'s parts since its release", time.Until(released.Add(vrEndRetryLast+vrReadWait)), func() (int, bool) {
		n := len(otherReads.since(released))
		return n, n > 0
	})
	vrUntil(time.Now().Add(unanswered))
	vrRequireNoRetirement(t, r, "the undecoded context after a read that names another binding", otherKey.Session, otherKey.Context)
}

// TestMarksVRecord2UnansweredFifthAndSixth is marks-v-record (2), variant (u), its fifth and sixth
// sessions, each beside a live loss-mark head whose read is held as in TestMarksVRecord2Unanswered:
// put an end (b) of an older binding over a fifth session's record that a newer binding's mark took,
// whose snapshot holds such a head and no decoded context of the older binding, then release the
// read with parts that name the newer binding; let every context of a sixth session's standing
// mark's owner and binding retire by the session's own stored retirement while the session also
// holds such a head, then release the read, once with parts that name the mark's binding and once
// with parts that name another binding. Pass: the fifth session's end gets no answer while the read
// is held and is answered stale after it; the sixth session's mark stands with no end (c) while the
// read is held, and after a read that names another binding end (c) applies and its answer is
// stored, while after a read that names the mark's binding the mark stands.
func TestMarksVRecord2UnansweredFifthAndSixth(t *testing.T) {
	t.Parallel()
	const (
		older       = "ses_rec_u_older_end"
		endCBinding = "ses_rec_u_end_c_binding"
		endCOther   = "ses_rec_u_end_c_other"
	)
	r, f := startOwnerRig(t, RigOptions{})
	newer := r.Context(older, 2, 2)
	ownOf := map[string]*fanouttest.HeadContext{endCBinding: r.Context(endCBinding, 1, 1), endCOther: r.Context(endCOther, 1, 1)}
	vrRegister(t, r, newer, ownOf[endCBinding], ownOf[endCOther])
	vrMarkAll(t, r, "the older binding's mark", 1, older, endCBinding, endCOther)
	vrMarkAll(t, r, "the newer binding's mark that takes the record", 2, older)
	vrStanding(t, r, "the newer binding's take", older, 2, 1)

	held := func(sid string, binding uint64) func() {
		_, release := fanouttest.UndecodedAuthorityHead(t, r.Ops, f.Proxy, sid, fanouttest.Unanswered, vrAuthority(binding, false, Project, "P6"))
		t.Cleanup(release)
		return release
	}
	releaseOlder := held(older, 2)
	releaseBinding := held(endCBinding, 1)
	releaseOther := held(endCOther, 2)

	vrOwnerEnd(t, r, older, native.MarkEndCaseB, 1, 1)
	for _, sid := range []string{endCBinding, endCOther} {
		vrRetireOwn(t, r, ownOf[sid])
	}
	vrUntil(time.Now().Add(unanswered))
	if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, older); len(answers) > 0 {
		t.Errorf("while the read is held, fan-out answered the older binding's end (b) of %s with %+v, want no answer", older, answers[0].EndAnswer)
	}
	for _, sid := range []string{endCBinding, endCOther} {
		if answers := r.EndAnswersOf(t, nativeaccounts.RigOwner, sid); len(answers) > 0 {
			t.Errorf("while the read is held, fan-out answered an end of %s with %+v, want none", sid, answers[0].EndAnswer)
		}
		vrStanding(t, r, "while the read is held, beside the session's own retirement", sid, 1, 1)
	}

	releaseOlder()
	releaseBinding()
	releaseOther()
	stale := vrEndAnswer(t, r, "the older binding's end (b) once the read names the newer binding", older, vrRetireWithin, func(a native.EndAnswer) bool { return a.Stale != nil || a.Ended != nil })
	if stale.Stale == nil {
		t.Errorf("once the read names the newer binding, the older binding's end (b) of %s is answered %+v, want stale", older, stale.EndAnswer)
	}
	vrStanding(t, r, "after the older binding's end (b)", older, 2, 1)
	vrEnded(t, r, "after a read that names another binding", endCOther, native.MarkEndCaseC, 1)
	vrEndAnswer(t, r, "the end (c) after a read that names another binding", endCOther, vrRetireWithin, func(a native.EndAnswer) bool { return a.Ended != nil && a.Ended.Case == native.MarkEndCaseC })
	vrUntil(time.Now().Add(unanswered))
	if rec, ok := r.Record(t, endCBinding); !ok || rec.Ended != nil {
		t.Errorf("after a read that names the mark's binding, %s's record reads %+v (found %t), want the mark standing", endCBinding, rec, ok)
	}
}

// TestMarksVRecord2Undecodable is marks-v-record (2), variant (v): the live loss-mark head's parts
// answered and failing DecodeCatchupAuthorityParts. Send the session's first mark; send a higher N
// of the same owner and binding over a second session's standing record that holds such a head; put
// the owner's end (a) of a third session's standing mark that holds such a head; put the owner's end
// (b) of a fourth session's standing mark whose snapshot holds such a head, a registered context of
// the end's binding, and a loss-mark context whose heads view holds a decode that names the end's
// binding. Pass: the first mark refused not_owner, with no record and no copy; the higher N applied
// with unknown; the end (a) applied and answered ended while the head stays undecoded; the end (b)
// applied and answered while the head stays undecoded, with the registered context and the decoded
// loss-mark context of its binding retired and the void context left as it was.
func TestMarksVRecord2Undecodable(t *testing.T) {
	t.Parallel()
	vrVoidHead(t, fanouttest.Undecodable, "ses_rec_v")
}

// TestMarksVRecord2FencedAbsent is marks-v-record (2), variant (w): the live loss-mark head's parts
// absent, with the get answering no message while the stream information that fences that absence
// is held, then released so the leader confirms the absence. Send the session's first mark and let
// the owner retry the same N; then the higher N, the end (a) and the end (b) of
// TestMarksVRecord2Undecodable. Pass: no answer while the fence is held and not_owner on the retry
// after it, with no record and no copy; the higher N applied with unknown; the end (a) applied and
// answered ended while the head stays undecoded; the end (b) applied and answered while the head
// stays undecoded, with the registered context and the decoded loss-mark context of its binding
// retired and the void context left as it was.
func TestMarksVRecord2FencedAbsent(t *testing.T) {
	t.Parallel()
	vrVoidHead(t, fanouttest.FencedAbsent, "ses_rec_w")
}

func vrVoidHead(t *testing.T, kind fanouttest.AuthorityKind, prefix string) {
	first, raise, endA, endB := prefix+"_first", prefix+"_raise", prefix+"_end_a", prefix+"_end_b"
	r, f := startOwnerRig(t, RigOptions{})
	registeredOf := map[string]*fanouttest.HeadContext{}
	var contexts []*fanouttest.HeadContext
	for _, sid := range []string{raise, endA, endB} {
		registeredOf[sid] = r.Context(sid, 1, 1)
		contexts = append(contexts, registeredOf[sid])
	}
	loss := r.Context(endB, 3, 1)
	vrRegister(t, r, append(contexts, loss)...)
	vrMarkAll(t, r, "the standing mark", 1, raise, endA, endB)
	vrLose(t, r, loss)

	auth := vrAuthority(1, false, Project, "P8")
	var fence *testnats.ReplacedAnswers
	if kind == fanouttest.FencedAbsent {
		ctx, err := native.ContextID(first, auth)
		if err != nil {
			t.Fatalf("the context id of %s: %v", first, err)
		}
		part, err := native.ContextAuthorityKey(first, ctx, 0)
		if err != nil {
			t.Fatalf("the first authority key of %s: %v", first, err)
		}
		fence = f.Proxy.StaleAnswers(recordsInfo, `"subjects_filter":"$KV.`+native.ContextRecordsBucket+`.`+part+`"`, testnats.UntilReleased, vrRecordsInfo(t, r, part))
		t.Cleanup(fence.Release)
	}
	void := map[string]protocol.ContextKey{}
	for _, sid := range []string{first, raise, endA, endB} {
		void[sid], _ = fanouttest.UndecodedAuthorityHead(t, r.Ops, f.Proxy, sid, kind, auth)
	}

	firstID, _ := r.Mark(t, first, 1, 1)
	var refused LaneAnswer
	if kind == fanouttest.FencedAbsent {
		requireNoAnswer(t, r, "while the fence of the absent parts is held", first, firstID)
		requireNoMarkState(t, r, "while the fence of the absent parts is held", first)
		if fence.Requests() == 0 {
			t.Errorf("the first mark of %s sent no read of the leader's information that fences its absent part", first)
		}
		fence.Release()
		refused = vrMarkAnswered(t, r, "the owner's retry once the fence is released", first, 1, 1, vrSetupWait)
	} else {
		refused = vrAnswerWithin(t, r, "the first mark beside a void head", first, firstID, vrReadWait)
	}
	refusedNotOwner(t, "the first mark beside a void head", refused)
	requireNoMarkState(t, r, "after the refusal", first)

	raiseID, _ := r.Mark(t, raise, 1, 2)
	vrRequireVisibility(t, "the higher N beside a void head", vrStanding(t, r, "the higher N beside a void head", raise, 1, 2), false, nil)
	if answers := r.AnswersTo(t, raise, raiseID); len(answers) > 0 && answers[0].Applied == nil {
		t.Fatalf("the higher N of %s is answered %+v, want applied", raise, answers[0].MarkAnswer)
	}

	vrOwnerEnd(t, r, endA, native.MarkEndCaseA, 1, 1)
	vrEndAnswer(t, r, "the end (a) beside a void head", endA, vrDecodeWait, vrEndedAs(native.MarkEndCaseA, 1))
	vrEnded(t, r, "the end (a)", endA, native.MarkEndCaseA, 1)

	vrOwnerEnd(t, r, endB, native.MarkEndCaseB, 1, 1)
	vrEndAnswer(t, r, "the end (b) beside a void head", endB, vrDecodeWait, vrEndedAs(native.MarkEndCaseB, 1))
	vrEnded(t, r, "the end (b)", endB, native.MarkEndCaseB, 1)
	vrAwaitRetirement(t, r, "the end (b)'s registered context", endB, registeredOf[endB].Ctx, vrDecodeWait)
	vrAwaitRetirement(t, r, "the end (b)'s decoded loss-mark context", endB, loss.Ctx, vrDecodeWait)
	vrUntil(time.Now().Add(unanswered))
	vrRequireNoRetirement(t, r, "the void context beside the end (b)", endB, void[endB].Context)
	if head := vrHead(t, r, void[endB]); head.Status != listenerwire.CatchupStatusRegistered || head.Lost != listenerwire.CatchupLostKept {
		t.Errorf("the void context's head reads %s with lost %q after the end (b), want it left as it was", head.Status, head.Lost)
	}
}

// TestMarksVRecord3 is marks-v-record (3): let a new mark of a session take its ended record. Pass:
// the new mark sets marked_at, the display fields and visibility anew.
func TestMarksVRecord3(t *testing.T) {
	t.Parallel()
	const sid = "ses_record_new_mark"
	r, _ := startOwnerRig(t, RigOptions{})
	vrRegister(t, r, r.Context(sid, 1, 1), r.Context(sid, 2, 2))

	id, p := vrMark(t, r, sid, 1, 1, "host-first", "the first mark")
	vrApplied(t, r, "the first mark", sid, id)
	rec := vrStanding(t, r, "the first mark", sid, 1, 1)
	vrRequireMarkedAt(t, r, "the first mark", sid, rec, p)
	vrRequireVisibility(t, "the first mark", rec, true, []string{Project})
	vrOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, 1)
	vrEnded(t, r, "the owner's end (a)", sid, native.MarkEndCaseA, 1)

	id, q := vrMark(t, r, sid, 2, 1, "host-second", "the second mark")
	vrApplied(t, r, "the new mark over the ended record", sid, id)
	rec = vrStanding(t, r, "the new mark over the ended record", sid, 2, 1)
	vrRequireMarkedAt(t, r, "the new mark over the ended record", sid, rec, q)
	if !reflect.DeepEqual(rec.Host, new("host-second")) || !reflect.DeepEqual(rec.Title, new("the second mark")) {
		t.Errorf("the new mark's record names host %s and title %s, want the new mark's %q and %q", vrText(rec.Host), vrText(rec.Title), "host-second", "the second mark")
	}
	vrRequireVisibility(t, "the new mark over the ended record", rec, true, []string{Project, "P2"})
}

// TestMarksVRecord4 is marks-v-record (4), its run of three bindings: let an end (b) of one binding
// be followed by a mark of a second binding, then an end (b) of that one and a mark of a third, then
// let the second end's keep pass; then seed a late context of the second binding, registered after
// its end snapshot, with the third binding's mark standing and no other retained end (b) for the
// second binding, and pass its absence bound. Both ends are the owner's, on its end key, so the
// second names a later end on the first one's key. Pass: the record holds each earlier end beside the
// standing mark until that end's key goes or names a later end; the third binding's mark is answered
// applied with no wait; the late context remains registered past its absence bound while the
// standing mark holds, and its copies keep taking mailbox capacity with the ordinary copy TTL while
// the newer mark stands and after it ends until the context retires.
func TestMarksVRecord4(t *testing.T) {
	t.Parallel()
	const sid = "ses_rec_three_bindings"
	r, _ := startOwnerRig(t, RigOptions{})
	ctx := testnats.Context(t)
	vrRegister(t, r, r.Context(sid, 1, 1), r.Context(sid, 2, 2), r.Context(sid, 3, 3))
	keeps := func(rec native.MarkRecord, binding uint64) bool {
		return slices.ContainsFunc(rec.PriorEnds, func(e native.MarkPriorEnd) bool {
			return e.Case == native.MarkEndCaseB && e.BindingGeneration == binding
		})
	}

	vrMarkAll(t, r, "the first binding's mark", 1, sid)
	vrOwnerEnd(t, r, sid, native.MarkEndCaseB, 1, 1)
	vrEndAnswer(t, r, "the first binding's end (b)", sid, vrRetireWithin, vrEndedAs(native.MarkEndCaseB, 1))
	vrEnded(t, r, "the first binding's end (b)", sid, native.MarkEndCaseB, 1)

	vrMarkAll(t, r, "the second binding's mark", 2, sid)
	if rec := vrStanding(t, r, "the second binding's mark", sid, 2, 1); !keeps(rec, 1) {
		t.Fatalf("while the first end's key names it, the second binding's mark keeps %+v, want the first binding's end (b)", rec.PriorEnds)
	}
	vrOwnerEnd(t, r, sid, native.MarkEndCaseB, 2, 1)
	vrEndAnswer(t, r, "the second binding's end (b)", sid, vrRetireWithin, func(a native.EndAnswer) bool {
		return a.Echo.BindingGeneration == 2 && a.Ended != nil && a.Ended.Case == native.MarkEndCaseB
	})
	vrEnded(t, r, "the second binding's end (b)", sid, native.MarkEndCaseB, 2)

	third, _ := r.Mark(t, sid, 3, 1)
	if a := vrAnswerWithin(t, r, "the third binding's mark", sid, third, vrDecodeWait); a.Applied == nil {
		t.Fatalf("the third binding's mark is answered %+v, want applied", a.MarkAnswer)
	}
	rec := vrStanding(t, r, "the third binding's mark", sid, 3, 1)
	t.Logf("beside the third binding's mark the record keeps %+v", rec.PriorEnds)
	if !keeps(rec, 2) {
		t.Fatalf("while the second end's key names it, the third binding's mark keeps %+v, want the second binding's end (b)", rec.PriorEnds)
	}
	vrWithin(t, "fan-out's delete of the second end's key at its keep", r.Settings.EndKeyKeep+2*time.Minute, func() (native.MarkRecord, bool) {
		rec, _ := r.Record(t, sid)
		if !vrEndKeyPresent(t, r, sid) {
			return rec, true
		}
		if rec.Ended != nil || rec.BindingGeneration != 3 || !keeps(rec, 2) {
			t.Fatalf("while the second end's key stands the record is %+v, want the third binding's mark beside the second binding's end (b)", rec)
		}
		return rec, false
	})

	late := r.Heads.ContextOf(sid, vrAuthority(2, false, Project, "P5"))
	vrRegister(t, r, late)
	vrAwaitStatus(t, r, "the late context", late, listenerwire.FanoutContextStatusRegistered)
	bound := time.Now().Add(2 * r.Settings.AbsenceBound)
	mail, err := r.Senders.Daemon(ctx, sid, []byte(`{"test":"beside the newer mark"}`))
	if err != nil {
		t.Fatalf("send the daemon mail of %s: %v", sid, err)
	}
	vrCopyTTL(t, r, "while the newer mark stands", late, mail)
	for time.Now().Before(bound) {
		if value, kept := r.Kept(t, late); !kept {
			t.Fatalf("beside the third binding's standing mark, with no retained end (b) of binding 2, the late context reads %+v, want it registered", value)
		}
		vrRequireNoRetirement(t, r, "the late context beside the third binding's standing mark", sid, late.Ctx)
		if t.Failed() {
			t.FailNow()
		}
		time.Sleep(time.Second)
	}

	vrOwnerEnd(t, r, sid, native.MarkEndCaseA, 3, 1)
	vrEnded(t, r, "the third binding's end (a)", sid, native.MarkEndCaseA, 3)
	mail, err = r.Senders.Daemon(ctx, sid, []byte(`{"test":"after the newer mark ended"}`))
	if err != nil {
		t.Fatalf("send the daemon mail of %s: %v", sid, err)
	}
	vrCopyTTL(t, r, "after the newer mark ended", late, mail)
	vrAwaitRetirement(t, r, "the late context once the newer mark ended", sid, late.Ctx, 3*r.Settings.AbsenceBound)
}

// TestMarksVRecord4OneBinding is marks-v-record (4), its run of one binding: mark, end (a), mark,
// end (a) and mark again within EndKeyKeep. Pass: each mark of the one binding's cycles is answered
// applied, and the record holds at most one earlier end of each kind.
func TestMarksVRecord4OneBinding(t *testing.T) {
	t.Parallel()
	const sid = "ses_rec_one_binding"
	r, _ := startOwnerRig(t, RigOptions{})
	vrRegister(t, r, r.Context(sid, 1, 1))
	for n := uint64(1); n <= 3; n++ {
		id, _ := r.Mark(t, sid, 1, n)
		vrApplied(t, r, fmt.Sprintf("the mark at N %d", n), sid, id)
		rec := vrStanding(t, r, fmt.Sprintf("the mark at N %d", n), sid, 1, n)
		kinds := map[string]int{}
		for _, e := range rec.PriorEnds {
			kinds[e.Case]++
		}
		for kind, count := range kinds {
			if count > 1 {
				t.Errorf("beside the mark at N %d the record keeps %d earlier ends (%s): %+v, want at most one of each kind", n, count, kind, rec.PriorEnds)
			}
		}
		if n < 3 {
			vrOwnerEnd(t, r, sid, native.MarkEndCaseA, 1, n)
			vrEndAnswer(t, r, fmt.Sprintf("the end (a) at N %d", n), sid, vrRetireWithin, vrEndedAs(native.MarkEndCaseA, n))
			vrEnded(t, r, fmt.Sprintf("the end (a) at N %d", n), sid, native.MarkEndCaseA, 1)
		}
	}
}

var (
	vrCoreAt      = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	vrCoreTerm    = native.MarkTerm{Counter: 7, StreamID: "FANOUTCORE"}
	vrCoreHeadsAt = native.MarkPosition{StreamID: "CONTEXTSCORE", Seq: 900}
)

func vrCoreRecord(binding, n uint64, prior ...native.MarkPriorEnd) native.MarkRecord {
	return native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: n, PublicationID: fmt.Sprintf("%032x", 100*binding+n),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: "NOTIFYCORE", Seq: 100*binding + n},
		MarkedAt: vrCoreAt.Add(time.Duration(binding) * time.Hour), StoredVisibility: &native.Visibility{Known: true, Projects: []string{Project}},
		PriorEnds: prior, Version: 10 * binding, Term: vrCoreTerm,
	}
}

func vrCoreEnded(rec native.MarkRecord, endCase string) native.MarkRecord {
	rec.Ended = &native.MarkEnded{Case: endCase, N: rec.N, Applied: native.MarkPosition{StreamID: "ENDSCORE", Seq: rec.Source.Seq}, At: rec.MarkedAt.Add(time.Minute), Snapshot: native.MarkPosition{StreamID: vrCoreHeadsAt.StreamID, Seq: 100 * rec.BindingGeneration}}
	return rec
}

func vrCorePrior(binding uint64, endCase string, n uint64) native.MarkPriorEnd {
	return native.MarkPriorEnd{
		Owner: nativeaccounts.RigOwner, BindingGeneration: binding, Case: endCase, N: n,
		Snapshot: native.MarkPosition{StreamID: vrCoreHeadsAt.StreamID, Seq: 100 * binding}, At: vrCoreAt.Add(time.Duration(binding) * time.Hour),
	}
}

func vrCoreDecoded(binding uint64) marks.Decoded {
	return marks.Decoded{ContextAuthority: vrAuthority(binding, false, Project)}
}

func vrCoreMark(binding, n uint64) marks.MarkInput {
	src := native.MarkSource{Owner: nativeaccounts.RigOwner, Session: "ses_rec_core", PublicationID: fmt.Sprintf("%032x", 1000*binding+n), Actor: fanouttest.OwnerActor, N: n, BindingGeneration: binding}
	return marks.MarkInput{
		Source: src, P: native.MarkPosition{StreamID: "NOTIFYCORE", Seq: 5000 + n}, Term: vrCoreTerm, MarkedAt: vrCoreAt.Add(48 * time.Hour), MarksOn: true,
		Heads: marks.Authorities{Live: []marks.Authority{vrCoreDecoded(binding)}}, HeadsAt: vrCoreHeadsAt, OwnerEnd: marks.NoEndKey{}, Pending: marks.NotPending{},
	}
}

func vrCoreEnd(endCase string, binding, n uint64, answered bool, heads ...marks.StoredHead) marks.EndInput {
	return marks.EndInput{
		Session: "ses_rec_core", Source: marks.OwnerKey{Owner: nativeaccounts.RigOwner, End: native.MarkEnd{Kind: endCase, N: n, Actor: fanouttest.OwnerActor, BindingGeneration: binding}},
		At: vrCoreAt.Add(72 * time.Hour), Position: native.MarkPosition{StreamID: "ENDSCORE", Seq: 7000 + n}, Term: vrCoreTerm,
		Heads: heads, HeadsAt: vrCoreHeadsAt, Pending: marks.NotPending{}, Answered: answered,
	}
}

func vrCoreHead(ctx string, revision, binding uint64) marks.StoredHead {
	return marks.StoredHead{Context: ctx, Revision: revision, Wire: marks.WireRegistered, Authority: vrCoreDecoded(binding)}
}

// TestMarksVRecord4Core is marks-v-record (4) in the core: with eight entries standing, end the mark
// and mark the session once more, then replay the dropped end and every other end, and seed a late
// context of the dropped end's binding, registered after its end snapshot, with the newer mark
// standing and no other retained end (b) for that binding, and decide its absence release; decide a
// mark of an older binding against an ended record of a newer binding that keeps no entry of the
// older binding's end, the same mark against a record that keeps an entry of that binding's end (c),
// and against one that keeps that binding's end (a) and a newer end (c) of it; and a mark at
// binding_generation 0, with an N above the record's, against a standing record of a higher binding
// of the same owner. Pass: the ninth entry drops the oldest, whose replay retires nothing and is
// answered ended, and whose binding's contexts, older than the standing mark's and the late one
// alike, are never released for absence while the standing mark holds, since no retained end (b)
// proves that binding ended; every other end's replay retires only its own snapshot's contexts; the
// older binding's mark takes nothing and is answered ended, with case b and its own N where the
// record keeps no end of its binding, and with case c and that end's N where it keeps that end (c),
// also beside an older kept end (a) of that binding; and the binding-0 mark takes nothing and is
// answered stale with the record's N.
func TestMarksVRecord4Core(t *testing.T) {
	t.Parallel()
	prior := []native.MarkPriorEnd{vrCorePrior(1, native.MarkEndCaseB, 4)}
	for binding := uint64(2); binding < 2+native.MarkPriorEndsMax-1; binding++ {
		prior = append(prior, vrCorePrior(binding, native.MarkEndCaseB, binding))
	}
	const standingBinding = 2 + native.MarkPriorEndsMax
	endA, ok := marks.ApplyEnd(marks.Record{MarkRecord: vrCoreRecord(standingBinding, 1, prior...)}, vrCoreEnd(native.MarkEndCaseA, standingBinding, 1, false)).(marks.EndAct)
	if !ok || endA.Write == nil || endA.Write.Ended == nil {
		t.Fatalf("the end (a) of the mark beside eight earlier ends = %#v, want it to end the record", endA)
	}
	retake, ok := marks.ApplyMark(marks.Record{MarkRecord: *endA.Write}, vrCoreMark(standingBinding, 2)).(marks.Retake)
	if !ok {
		t.Fatalf("the mark once more over the ended record = %#v, want a Retake that waits for no entry", retake)
	}
	ninth := retake.Write
	if len(ninth.PriorEnds) != native.MarkPriorEndsMax || slices.Contains(ninth.PriorEnds, prior[0]) {
		t.Fatalf("the ninth entry: prior_ends = %+v, want %d entries without the oldest %+v", ninth.PriorEnds, native.MarkPriorEndsMax, prior[0])
	}
	if last := ninth.PriorEnds[len(ninth.PriorEnds)-1]; last.BindingGeneration != standingBinding || last.Case != native.MarkEndCaseA {
		t.Errorf("the ninth entry: the newest entry is %+v, want the standing binding's end (a)", last)
	}
	if _, err := native.EncodeMarkRecord(ninth); err != nil {
		t.Errorf("the record beside eight earlier ends does not encode: %v", err)
	}

	oldContext := vrCoreHead("ctx-dropped-old", prior[0].Snapshot.Seq-10, 1)
	lateContext := vrCoreHead("ctx-dropped-late", prior[0].Snapshot.Seq+10, 1)
	replay, ok := marks.ApplyEnd(marks.Record{MarkRecord: ninth}, vrCoreEnd(native.MarkEndCaseB, 1, 4, true, oldContext, lateContext)).(marks.EndAct)
	if !ok || replay.Write != nil || len(replay.Requests) != 0 || replay.Answer == nil || replay.Answer.Ended == nil || replay.Answer.Ended.Case != native.MarkEndCaseB || replay.Answer.Ended.N != 4 {
		t.Errorf("the dropped end's replay = %#v, want no write, no retirement and the answer ended (b) at N 4", replay)
	}
	for _, c := range []marks.StoredHead{oldContext, lateContext} {
		if from, released := marks.ReleasedBy(ninth, c.Authority); released {
			t.Errorf("beside the standing mark, the dropped binding's context %s is released for absence from %s, want it held", c.Context, from)
		}
	}
	for _, e := range ninth.PriorEnds[:len(ninth.PriorEnds)-1] {
		early := vrCoreHead(fmt.Sprintf("ctx-%d-early", e.BindingGeneration), e.Snapshot.Seq-5, e.BindingGeneration)
		after := vrCoreHead(fmt.Sprintf("ctx-%d-late", e.BindingGeneration), e.Snapshot.Seq+5, e.BindingGeneration)
		standing := vrCoreHead("ctx-standing", 950, standingBinding)
		act, ok := marks.ApplyEnd(marks.Record{MarkRecord: ninth}, vrCoreEnd(e.Case, e.BindingGeneration, e.N, true, early, after, standing)).(marks.EndAct)
		if !ok || !reflect.DeepEqual(act.Requests, []marks.Retirement{{Context: early.Context, Revision: early.Revision}}) {
			t.Errorf("the replay of binding %d's kept end (b) = %#v, want the retirement of its snapshot's context %s alone", e.BindingGeneration, act, early.Context)
		}
	}

	newer := uint64(5)
	for _, row := range []struct {
		name  string
		rec   native.MarkRecord
		ended native.MarkEndReport
	}{
		{"an ended record of a newer binding that keeps no entry of the older binding's end", vrCoreEnded(vrCoreRecord(newer, 2), native.MarkEndCaseC), native.MarkEndReport{Case: native.MarkEndCaseB, N: 7}},
		{"an ended record of a newer binding that keeps the older binding's end (c)", vrCoreEnded(vrCoreRecord(newer, 2, vrCorePrior(2, native.MarkEndCaseC, 3)), native.MarkEndCaseA), native.MarkEndReport{Case: native.MarkEndCaseC, N: 3}},
		{"an ended record of a newer binding that keeps the older binding's end (a) and a newer end (c) of it", vrCoreEnded(vrCoreRecord(newer, 2, vrCorePrior(2, native.MarkEndCaseA, 3), vrCorePrior(2, native.MarkEndCaseC, 5)), native.MarkEndCaseA), native.MarkEndReport{Case: native.MarkEndCaseC, N: 5}},
	} {
		got := marks.ApplyMark(marks.Record{MarkRecord: row.rec}, vrCoreMark(2, 7))
		if want := (marks.AnswerEnded{Ended: row.ended}); !reflect.DeepEqual(got, want) {
			t.Errorf("an older binding's mark against %s = %#v, want it to take nothing and be answered %#v", row.name, got, want)
		}
	}
	standing := vrCoreRecord(newer, 4)
	if got, want := marks.ApplyMark(marks.Record{MarkRecord: standing}, vrCoreMark(0, 9)), (marks.AnswerStale{StandingN: 4}); !reflect.DeepEqual(got, want) {
		t.Errorf("a mark at binding_generation 0 and N 9 against a standing record of binding %d at N 4 = %#v, want it to take nothing and be answered %#v", newer, got, want)
	}
}
