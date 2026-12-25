//go:build natslive

package scan_test

import (
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantStanding puts sid's record standing at N 1 of binding into envoy_session_marks and its copy
// into envoy_fanout, as an earlier owner's applied mark leaves them.
func (w *marksWorld) plantStanding(t *testing.T, sid string, binding uint64) native.MarkRecord {
	t.Helper()
	rec := native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: 1, PublicationID: strings.Repeat("c", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: w.notifications, Seq: 1},
		MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), StoredVisibility: &native.Visibility{Known: true, Projects: []string{project}},
		Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the standing record: %v", err)
	}
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, value)
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	if err != nil {
		t.Fatalf("encode the standing record's copy: %v", err)
	}
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, copyValue)
	return rec
}

// requireNoMarkState fails the test where sid has a record or a copy.
func (w *marksWorld) requireNoMarkState(t *testing.T, what, sid string) {
	t.Helper()
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("%s: the record of %s is %+v, want none", what, sid, rec)
	}
	if c, ok := w.copyOf(t, sid); ok {
		t.Errorf("%s: the copy of %s is %+v, want none", what, sid, c)
	}
}

// staleRecordsInfo is the answer envoy_context_records' leader gives now to a STREAM.INFO of key's
// subject, which a later read takes for stale once the stream has moved past it.
func (w *marksWorld) staleRecordsInfo(t *testing.T, key string) testnats.Answer {
	t.Helper()
	stream := store.ContextRecordsStream
	msg, err := w.ops.Conn(stream).Request("$JS.API.STREAM.INFO."+stream, []byte(`{"subjects_filter":"$KV.`+native.ContextRecordsBucket+`.`+key+`"}`), 5*time.Second)
	if err != nil {
		t.Fatalf("read the information of %s: %v", stream, err)
	}
	return testnats.Answer{Data: msg.Data}
}

// The owner check reads each live context's authority. A mark takes the record only where every
// live context names its owner, from the heads view's verified decode, kept from an earlier
// revision of the same context id with no part read, or from a leader read of the parts: one that
// names another owner or none is refused not_owner; a read that does not answer leaves the mark
// with no answer, no record and no copy until it does; parts that do not decode or that the leader
// confirms absent are refused not_owner. A higher N of the same owner and binding raises the record
// with no owner check, its visibility unknown beside a head with no decode.
func TestTheOwnerCheckReadsEachContextsAuthority(t *testing.T) {
	t.Parallel()
	t.Run("every context names the owner under two bindings", func(t *testing.T) {
		w, _ := startOwnerCheck(t)
		sid := w.sessionIn(t, "ses_two_bindings", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.owned(t, sid, ctxN(2), 2)
		if answer := w.markAnswered(t, sid, 2, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
	})
}

// ownerCheckAuthority is context 1's authority naming owner under binding.
func ownerCheckAuthority(t *testing.T, owner string, binding uint64) native.ContextAuthority {
	return native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), owner, binding)
}

// startOwnerCheck starts a marks world and its partition's owner, and waits for the gate.
func startOwnerCheck(t *testing.T) (*marksWorld, *testnats.Proxy) {
	w := startMarksWorld(t, fanouttest.Options{})
	p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
	awaitGate(t, p)
	return w, proxy
}

func TestTheOwnerCheckReadsEachContextsAuthorityNamingAnotherOwner(t *testing.T) {
	t.Parallel()
	t.Run("one names another owner", func(t *testing.T) {
		w, _ := startOwnerCheck(t)
		sid := w.sessionIn(t, "ses_other_owner", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(2)), "another-owner", 1)).Register()
		if answer := w.markAnswered(t, sid, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
			t.Fatalf("the mark is answered %+v, want refused: not_owner", answer)
		}
		w.requireNoMarkState(t, "after the refusal", sid)
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityNamingNoOwner(t *testing.T) {
	t.Parallel()
	t.Run("one names no owner", func(t *testing.T) {
		w, _ := startOwnerCheck(t)
		sid := w.sessionIn(t, "ses_no_owner", 0)
		w.owned(t, sid, ctxN(1), 1)
		w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopeNone, false, nil, "", 0)).Register()
		if answer := w.markAnswered(t, sid, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
			t.Fatalf("the mark is answered %+v, want refused: not_owner", answer)
		}
		w.requireNoMarkState(t, "after the refusal", sid)
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityFromAnEarlierRevision(t *testing.T) {
	t.Parallel()
	t.Run("a decode from an earlier revision", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_earlier_decode", 0)
		var decided atomic.Uint64
		cfg := w.marksConfig("fanout-a", marksOn())
		cfg.OnDecided = func(d scan.Decision) {
			if strings.HasPrefix(d.Subject, native.ContextPrefix+sid+".") && d.Seq > decided.Load() {
				decided.Store(d.Seq)
			}
		}
		p, proxy := w.startVia(t, cfg, nil)
		awaitGate(t, p)
		c := w.heads.ContextOf(sid, ownerCheckAuthority(t, nativeaccounts.RigOwner, 1))
		landed := c.Register()
		testwait.Until(t, "the core's decision of the registration's head at "+strconv.FormatUint(landed, 10), func() (uint64, bool) {
			at := decided.Load()
			return at, at >= landed
		})
		release := fanouttest.BlockAuthorityPart(t, proxy, protocol.ContextKey{Session: sid, Context: c.Ctx})
		defer release()
		c.Follow(alpha)
		id, _ := w.mark(t, sid, 1, 1)
		if answer := w.answerWithin(t, "while every part read is blocked", sid, id, 8*time.Second); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied from the earlier revision's decode", answer)
		}
		rec := w.awaitRecord(t, sid, 1)
		if v := rec.StoredVisibility; v == nil || !v.Known || !slices.Equal(v.Projects, contextProjects(t, ctxN(1))) {
			t.Errorf("the record's visibility is %+v, want the decode's projects %v", v, contextProjects(t, ctxN(1)))
		}
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityOnceAPartReadAnswers(t *testing.T) {
	t.Parallel()
	t.Run("an unanswered part read", func(t *testing.T) {
		w, proxy := startOwnerCheck(t)
		sid := w.sessionIn(t, "ses_unanswered", 0)
		_, release := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, ownerCheckAuthority(t, nativeaccounts.RigOwner, 1))
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "while the part read does not answer, past the read's own wait", sid, id, 12*time.Second)
		w.requireNoMarkState(t, "while the part read does not answer", sid)
		release()
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("once the part read answers, the mark is answered %+v, want applied", answer)
		}
		rec := w.awaitRecord(t, sid, 1)
		if v := rec.StoredVisibility; v == nil || !v.Known || !slices.Equal(v.Projects, contextProjects(t, ctxN(1))) {
			t.Errorf("the record's visibility is %+v, want the read's projects %v", v, contextProjects(t, ctxN(1)))
		}
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityOfAnUndecodableVoidHead(t *testing.T) {
	t.Parallel()
	voidHeadIsRefused(t, fanouttest.Undecodable)
}

func TestTheOwnerCheckReadsEachContextsAuthorityOfAFencedAbsentVoidHead(t *testing.T) {
	t.Parallel()
	voidHeadIsRefused(t, fanouttest.FencedAbsent)
}

func voidHeadIsRefused(t *testing.T, kind fanouttest.AuthorityKind) {
	t.Run("a void head, "+kind.String(), func(t *testing.T) {
		w, proxy := startOwnerCheck(t)
		sid := w.sessionIn(t, "ses_void", 0)
		fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, kind, ownerCheckAuthority(t, nativeaccounts.RigOwner, 1))
		id, _ := w.mark(t, sid, 1, 1)
		if answer := w.answerWithin(t, "beside a void head", sid, id, 10*time.Second); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
			t.Fatalf("the mark is answered %+v, want refused: not_owner", answer)
		}
		w.requireNoMarkState(t, "after the refusal", sid)
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityExceptForAHigherN(t *testing.T) {
	t.Parallel()
	t.Run("a higher N beside a head with no decode", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_raise_unknown", 0)
		w.plantStanding(t, sid, 1)
		p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
		awaitGate(t, p)
		fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Undecodable, ownerCheckAuthority(t, nativeaccounts.RigOwner, 1))
		if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
			t.Fatalf("the higher N is answered %+v, want applied", answer)
		}
		rec := w.awaitRecord(t, sid, 2)
		if v := rec.StoredVisibility; v == nil || v.Known {
			t.Errorf("the raised record's visibility is %+v, want unknown", v)
		}
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityWithStaleLeaderInformation(t *testing.T) {
	t.Parallel()
	t.Run("a fenced absent head with stale leader information", func(t *testing.T) {
		w, proxy := startOwnerCheck(t)
		sid := w.sessionIn(t, "ses_stale_absent", 0)
		auth := ownerCheckAuthority(t, nativeaccounts.RigOwner, 1)
		ctx, err := native.ContextID(sid, auth)
		if err != nil {
			t.Fatalf("the context id of %s: %v", sid, err)
		}
		first, err := native.ContextAuthorityKey(sid, ctx, 0)
		if err != nil {
			t.Fatalf("the first authority key of %s: %v", sid, err)
		}
		stale := proxy.StaleAnswers("$JS.API.STREAM.INFO."+store.ContextRecordsStream, `"subjects_filter":"$KV.`+native.ContextRecordsBucket+`.`+first+`"`, testnats.UntilReleased, w.staleRecordsInfo(t, first))
		defer stale.Release()
		fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.FencedAbsent, auth)
		id, _ := w.mark(t, sid, 1, 1)
		w.requireNoAnswer(t, "while the leader's information of the absent part is stale", sid, id, 3*time.Second)
		w.requireNoMarkState(t, "while the leader's information of the absent part is stale", sid)
		if stale.Requests() == 0 {
			t.Errorf("the mark beside a fenced absent head sent no read of the leader's information of %s", first)
		}
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityExceptAtTheOwnersEndA(t *testing.T) {
	t.Parallel()
	t.Run("the owner's end (a) beside a head with no decode", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_end_a_unknown", 0)
		w.plantStanding(t, sid, 1)
		p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
		awaitGate(t, p)
		_, release := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, ownerCheckAuthority(t, nativeaccounts.RigOwner, 1))
		t.Cleanup(release)
		w.putOwnerEnd(t, sid, native.MarkEndCaseA, 1, 1)
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseA, 1) {
			t.Errorf("while the head stays undecoded the end (a) is answered %+v, want ended (a) at N 1", answer)
		}
		w.awaitEnded(t, sid, native.MarkEndCaseA, 1)
	})
}

func TestTheOwnerCheckReadsEachContextsAuthorityExceptAtTheOwnersEndB(t *testing.T) {
	t.Parallel()
	t.Run("the owner's end (b) beside a head with no decode", func(t *testing.T) {
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_end_b_unknown", 0)
		registered := w.owned(t, sid, ctxN(2), 1)
		w.plantStanding(t, sid, 1)
		p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
		awaitGate(t, p)
		w.awaitRegistered(t, registered)
		lost, release := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, ownerCheckAuthority(t, nativeaccounts.RigOwner, 1))
		t.Cleanup(release)
		w.putOwnerEnd(t, sid, native.MarkEndCaseB, 1, 1)
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 1) {
			t.Errorf("while the head stays undecoded the end (b) is answered %+v, want ended (b) at N 1", answer)
		}
		w.awaitEnded(t, sid, native.MarkEndCaseB, 1)
		got := testwait.Until(t, "the registered context's retirement request", func() (map[string][]uint64, bool) {
			got := w.retirementsOf(t, sid)
			return got, len(got[registered.Ctx]) > 0
		})
		if len(got[lost.Context]) > 0 {
			t.Errorf("the end (b) requested the loss-mark context's retirement %v, want it left as it was", got)
		}
	})
}

// endRetryLast is the longest the end step's retry list waits before it tries a held end again,
// and so reads its undecoded heads again.
const endRetryLast = time.Minute

// An end (b) that ended the record while a head's authority read was held stays on the retry list;
// once a read answers, a head whose parts name the end's binding is retired within a minute of that
// read, and one whose parts name another binding is left as it was.
func TestTheOwnerCheckReadsEachContextsAuthorityAfterTheOwnersEndBOnceItsReadAnswers(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	named, other := w.sessionIn(t, "ses_end_b_named", 0), w.sessionIn(t, "ses_end_b_other", 0)
	registered := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{named, other} {
		registered[sid] = w.owned(t, sid, ctxN(2), 1)
		w.plantStanding(t, sid, 1)
	}
	p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
	awaitGate(t, p)
	type undecoded struct {
		key     protocol.ContextKey
		reads   *testnats.RecordedAnswers
		release func()
	}
	heads := map[string]undecoded{}
	for sid, binding := range map[string]uint64{named: 1, other: 2} {
		w.awaitRegistered(t, registered[sid])
		auth := ownerCheckAuthority(t, nativeaccounts.RigOwner, binding)
		reads := partReads(t, proxy, sid, auth)
		key, release := fanouttest.UndecodedAuthorityHead(t, w.ops, proxy, sid, fanouttest.Unanswered, auth)
		t.Cleanup(release)
		heads[sid] = undecoded{key: key, reads: reads, release: release}
	}
	for _, sid := range []string{named, other} {
		w.putOwnerEnd(t, sid, native.MarkEndCaseB, 1, 1)
	}
	for _, sid := range []string{named, other} {
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 1) {
			t.Errorf("while the head stays undecoded the end (b) of %s is answered %+v, want ended (b) at N 1", sid, answer)
		}
		w.awaitEnded(t, sid, native.MarkEndCaseB, 1)
		got := testwait.Until(t, "the registered context's retirement request", func() (map[string][]uint64, bool) {
			got := w.retirementsOf(t, sid)
			return got, len(got[registered[sid].Ctx]) > 0
		})
		if len(got[heads[sid].key.Context]) > 0 {
			t.Errorf("while its read is held, the end (b) of %s requested the undecoded context's retirement %v, want it left as it was", sid, got)
		}
	}

	before := map[string]int{}
	for sid, h := range heads {
		before[sid] = len(h.reads.Answers())
		h.release()
	}
	released := time.Now()
	retiredWithinAMinuteOfARead(t, w, named, heads[named].key.Context, heads[named].reads, before[named], released)
	h := heads[other]
	if !testwait.Holds(endRetryLast+10*time.Second, 100*time.Millisecond, func() bool { return len(h.reads.Answers()) == before[other] }) {
		testwait.Pause(time.Second)
	}
	if got := w.retirementsOf(t, other); len(got[h.key.Context]) > 0 {
		t.Errorf("after a read that names another binding, the end (b) of %s requested the undecoded context's retirement %v, want it left as it was", other, got)
	}
}

// partReads records the answer to each read of the first authority part of sid's context of auth at
// envoy_context_records' leader that crosses proxy from now on, as the owner check and the end step
// read it.
func partReads(t *testing.T, proxy *testnats.Proxy, sid string, auth native.ContextAuthority) *testnats.RecordedAnswers {
	t.Helper()
	ctx, err := native.ContextID(sid, auth)
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	first, err := native.ContextAuthorityKey(sid, ctx, 0)
	if err != nil {
		t.Fatalf("the first authority key of %s/%s: %v", sid, ctx, err)
	}
	return proxy.RecordAnswers("$JS.API.STREAM.MSG.GET."+store.ContextRecordsStream, `"last_by_subj":"$KV.`+native.ContextRecordsBucket+`.`+first+`"`)
}

// retiredWithinAMinuteOfARead waits for partition 0's retirement request of sid's context ctx and
// requires it within a minute of the latest answer before it to a read of reads past the first n,
// the reads answered once ctx's held read was released at released. Fan-out reads again only on the
// end step's retry list, so the wait for that read is bounded by endRetryLast.
func retiredWithinAMinuteOfARead(t *testing.T, w *marksWorld, sid, ctx string, reads *testnats.RecordedAnswers, n int, released time.Time) {
	t.Helper()
	var answeredAt []time.Time
	until := released.Add(endRetryLast + 10*time.Second + time.Minute)
	for ; ; time.Sleep(100 * time.Millisecond) {
		retired := len(w.retirementsOf(t, sid)[ctx]) > 0
		now := time.Now()
		for got := len(reads.Answers()); n < got; n++ {
			answeredAt = append(answeredAt, now)
		}
		switch {
		case retired && len(answeredAt) == 0:
			t.Fatalf("partition 0 requested the retirement of %s/%s with no read of its parts answered since its read was released", sid, ctx)
		case retired:
			if read := answeredAt[len(answeredAt)-1]; now.Sub(read) > time.Minute {
				t.Fatalf("partition 0 requested the retirement of %s/%s %s after the read that named the end's binding, want within a minute", sid, ctx, now.Sub(read))
			}
			return
		case now.After(until):
			t.Fatalf("partition 0 requested no retirement of %s/%s within %s of its read's release; %d reads of its parts answered since", sid, ctx, until.Sub(released), len(answeredAt))
		}
	}
}
