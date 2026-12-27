package nativeclient_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The library's own encode and decode paths of each wire form it sends or receives, held to that
// form's shared vector (go-v-library-codecs): a request goes out as the session's loop carries out
// its effect (nativeclient.Apply) and its body is compared byte for byte with the vector, and an
// answer is the vector's own text put on the request's reply subject, which the session decodes or
// refuses. No test here builds a vector's value with the contracts' codecs, so a codec swapped for
// a mutant in listenerwire changes what the library writes and reads, and the vector does not
// move with it.

// vectorDirs are the two directories of shared vector files.
var (
	nativeVectorDir  = filepath.Join("..", "..", "contracts", "fixtures", "envoy-native")
	catchupVectorDir = filepath.Join("..", "listenerwire", "testdata", "catchup")
)

// vectorRow is row name of list in the shared vector file at path, by its fields.
func vectorRow(t *testing.T, path, list, name string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the vectors: %v", err)
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("%s holds no JSON object: %v", path, err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(file[list], &rows); err != nil {
		t.Fatalf("%s holds no list %s: %v", path, list, err)
	}
	for _, row := range rows {
		var rowName string
		if json.Unmarshal(row["name"], &rowName) == nil && rowName == name {
			return row
		}
	}
	t.Fatalf("%s's list %s holds no row %q", path, list, name)
	return nil
}

// vectorText is field of row name of list in the shared vector file at path, a JSON string.
func vectorText(t *testing.T, path, list, name, field string) string {
	t.Helper()
	var text string
	if err := json.Unmarshal(vectorRow(t, path, list, name)[field], &text); err != nil {
		t.Fatalf("row %q of %s's %s holds no text %s: %v", name, path, list, field, err)
	}
	return text
}

// catchupVector is the value of the valid catch-up vector name of wire type typeName.
func catchupVector(t *testing.T, typeName, name string) string {
	t.Helper()
	return vectorText(t, filepath.Join(catchupVectorDir, typeName+".json"), "valid", name, "value")
}

// nativeVector is field of row name of list in the native vector file file.
func nativeVector(t *testing.T, file, list, name, field string) string {
	t.Helper()
	return vectorText(t, filepath.Join(nativeVectorDir, file+".json"), list, name, field)
}

// sameBody fails t unless the session sent body p as want, the form's shared vector.
func sameBody(t *testing.T, what string, p published, want string) {
	t.Helper()
	if string(p.msg.Data) != want {
		t.Fatalf("the session sent %s as\n  %s\nwant the shared vector\n  %s", what, p.msg.Data, want)
	}
}

// applied carries out effect e on the rig's session, as if its machine had returned it, and
// returns the message the session published for it on subject, the nth there.
func (r *sessionRig) applied(e nativeclient.Effect, subject string, nth int) published {
	r.t.Helper()
	if !nativeclient.Apply(r.s, e) {
		r.t.Fatalf("the session took no %T", e)
	}
	return r.publishedOn(subject, nth)
}

// sentinels numbers the replies answerTaken puts on a token of no request.
var sentinels atomic.Uint64

// answerTaken puts body on the reply subject of request p, as the service answers p, and returns
// the refusal the session counted for it, "" for an answer it took. A reply on a token of no
// request follows it on the same connection, so the session's count of that reply, which comes
// after it has taken or refused body, says when to look.
func (r *sessionRig) answerTaken(p published, body string) string {
	r.t.Helper()
	before := r.countsOf(nativeclient.CountReplyRefused)
	sentinel := fmt.Sprintf("%s.%032x", r.replyPrefix, sentinels.Add(1))
	for _, msg := range []*nats.Msg{{Subject: p.msg.Reply, Data: []byte(body)}, {Subject: sentinel}} {
		select {
		case p.link.in <- msg:
		default:
			r.t.Fatal("the fake connection's buffer is full")
		}
	}
	awaitRecorded(r.t, "the session's count of the reply after the answer", r.counts, func(all []nativeclient.Count) (bool, bool) {
		return true, slices.ContainsFunc(all, func(c nativeclient.Count) bool {
			return c.Reason == nativeclient.CountReplyUnmatched && c.Detail == sentinel
		})
	})
	var refused []string
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountReplyRefused {
			refused = append(refused, c.Detail)
		}
	}
	if len(refused) > before {
		return refused[len(refused)-1]
	}
	return ""
}

// requireTaken fails t unless the session took body as the answer of request p.
func (r *sessionRig) requireTaken(what string, p published, body string) {
	r.t.Helper()
	if refused := r.answerTaken(p, body); refused != "" {
		r.t.Fatalf("the session refused %s, the shared vector\n  %s\nas %s", what, body, refused)
	}
}

// requireRefused fails t unless the session refused body as the answer of request p.
func (r *sessionRig) requireRefused(what string, p published, body string) {
	r.t.Helper()
	if refused := r.answerTaken(p, body); refused == "" {
		r.t.Fatalf("the session took %s, the shared vector\n  %s\nwhich its decoder refuses", what, body)
	}
}

// ownAnswer is body, an answer's shared vector, with each place it names id, the vector's request
// id, naming own instead: the id of a request the session's machine sent, so the machine takes
// body as that request's answer and acts on what the session decoded of it.
func ownAnswer(body, id, own string) string {
	return strings.ReplaceAll(body, `"`+id+`"`, `"`+own+`"`)
}

// vectorRetry is the retry_after_ms of the shared vectors' unavailable answers, 1000.
const vectorRetry = time.Second

// shortRetry gives a rig's session a Periods.Retry of a millisecond, below vectorRetry, so the
// retry an unavailable answer arms is the interval the session decoded.
func shortRetry(cfg *nativeclient.SessionConfig) {
	cfg.Periods.Retry = time.Millisecond
}

// retriesAfter fails t unless the session armed a timer for wait after its clock's moment.
func (r *sessionRig) retriesAfter(what string, wait time.Duration) {
	r.t.Helper()
	if want := r.clock.Now().Add(wait); !slices.Contains(r.clock.Armed(), want) {
		r.t.Fatalf("after %s the session's timers are armed for %v, want its retry at %v, the answer's retry_after_ms from now", what, r.clock.Armed(), want)
	}
}

// serviceSubject is the rig's context's subject of catch-up verb.
func (r *sessionRig) serviceSubject(verb listenerwire.CatchupVerb) string {
	r.t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), session, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return subject
}

// The vectors' own ids, which a request built from a vector's values carries.
const (
	vectorRequestID = "0123456789abcdef0123456789abcdef"
	vectorChange    = "5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5"
)

// vectorBinding is the binding of the catch-up vectors' retired challenge.
func vectorBinding(t *testing.T) *native.ContextBinding {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, "2026-12-19T18:37:33.314319Z")
	if err != nil {
		t.Fatal(err)
	}
	return &native.ContextBinding{
		Context:    "bc810f69d77e5d7ab656357692f81d23c30171b48dcca130b2ffd33b62d8d47a",
		Generation: "8f2c4b1d9e0a7f3c5b6d2e1a0c9f8e7d",
		Revision:   41,
		State:      "7cf445f562c0f8b328f6156ee266ced106be5c85e7ecbdaa3202f38fb6722529",
		History:    "9b0747af53831c5b69567598a883db4401637df5768a3f9f24b1cb57b4cbe79b",
		Reason:     native.ContextChallengeRetired,
		Retirement: &native.ContextRetirementPair{Seq: 977, Stream: "1f0e2d3c4b5a69788796a5b4c3d2e1f0"},
		At:         at,
	}
}

// Each catch-up request the session sends goes out as its shared vector's text, and each answer's
// shared vector is taken as that request's answer: the tail check, the read, the inherited read,
// the registration, a follow and an unfollow, the retirement and the dead letter, with the
// catch-up gap, the challenge, the context commit answer and the context refusal they carry; and a
// challenge whose members, or its binding's, come in another order or padded with white space is
// taken as its canonical text, whose binding the next registration acknowledges. An optional member
// of an answer, which a body's decoder passes over when it finds it under no name it reads, is held
// by what the session's machine does with its decoded value, the vector being the answer of a
// request the machine sent: the restore's restored_through bounds the context's activation, an
// unavailable answer's retry_after_ms times its retry, and a registration result's accounted_at is
// the watermark the context takes. Each subtest is one form, and fails when that form's codec in
// listenerwire writes or reads a member the vector holds under another name. Catches: a library
// that writes or reads any of them through a codec of its own, or through no codec at all, whose
// output the swap leaves where the vector is.
func TestTheLibraryCodecsOfTheCatchupRequestsAndAnswers(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *sessionRig {
		t.Helper()
		return startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	}

	t.Run("CatchupTailRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbTail)
		r.publishedOn(subject, 1)
		p := r.applied(nativeclient.SendTail{Context: r.ctx, Request: listenerwire.CatchupTailRequest{RequestID: vectorRequestID}}, subject, 2)
		sameBody(t, "the tail request", p, catchupVector(t, "CatchupTailRequest", "the request id"))
		report := listenerwire.CatchupProgressReport{{Session: "ses_p1", LastSeq: 17}, {Session: "ses_p2", LastSeq: 42}}
		p = r.applied(nativeclient.SendTail{Context: r.ctx, Request: listenerwire.CatchupTailRequest{RequestID: vectorRequestID, Progress: &report}}, subject, 3)
		sameBody(t, "a heartbeat's tail request with its progress report", p, catchupVector(t, "CatchupTailRequest", "a heartbeat's progress report of two predecessors"))
	})

	t.Run("CatchupTailAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbTail)
		r.publishedOn(subject, 1)
		for i, name := range []string{
			"the identity, tail and time",
			"a registered result with its registration",
			"an identity a restore created, with restored_through below the tail",
			"unavailable",
			"retired",
			"a retired challenge with its retirement pair and generation_seen",
			"an unknown challenge with generation_seen",
		} {
			p := r.applied(nativeclient.SendTail{Context: r.ctx, Request: listenerwire.CatchupTailRequest{RequestID: vectorRequestID}}, subject, i+2)
			r.requireTaken("the tail answer "+name, p, catchupVector(t, "CatchupTailAnswer", name))
		}

		// The vectors' restore, as the answer of the session's own tail check: a new identity at tail
		// 55 whose restored_through is 40, with the registration that the context's position holds.
		// Once the host holds the stream_replaced gap the view reads the new stream from read_seq 0.
		// The restore kept that registration's marker at 1 and another at 40, and fan-out's rebuild
		// stores it again at 41, before the rebuild_complete at 42: the marker activates the context
		// only above restored_through, at 41.
		const (
			restored, through = "fedcba9876543210fedcba9876543210", 40
			// The vectors' registration, whose stream is the digest of this identity.
			vectorRegistration, vectorSource = 4210, "abcdefgh"
		)
		registered := activatedPosition(contextID(t, "scope-o"), 2)
		registered.RegistrationSeq, registered.RegistrationStream = vectorRegistration, registrationStreamOf(vectorSource)
		marker := registrationMarkerHeader(restored, vectorRegistration)
		marker[native.HeaderSourceStreamID] = []string{vectorSource}
		r = startSessionRig(t, registered, nil)
		p := r.requestOf(listenerwire.CatchupVerbTail, 1)
		r.requireTaken("the tail answer of a restore", p, ownAnswer(catchupVector(t, "CatchupTailAnswer", "an identity a restore created, with restored_through below the tail"), vectorRequestID, r.tailRequest(p)))
		read := r.catchupRequest(r.requestOf(listenerwire.CatchupVerbCatchup, 1))
		if read.ReadSeq == nil || *read.ReadSeq != 0 || read.MailboxStreamID != restored {
			t.Fatalf("after the restore's tail answer the session read %+v, want its merged view under %s from read_seq 0", read, restored)
		}
		last := uint64(0)
		for _, m := range []struct {
			seq    uint64
			header map[string][]string
		}{{1, marker}, {through, marker}, {through + 1, marker}, {through + 2, rebuildMarkerHeader(restored)}} {
			seq := m.seq
			r.frame(serviceFrame(t, m.header, r.mailbox, seq, restored, read.RequestID, last, nil))
			last = seq
			testwait.Until(t, "the marker passed", func() (nativeclient.ContextView, bool) {
				v, err := r.s.View(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				return v, v.ReadSeq >= seq
			})
			if point, known := r.activation(); known != (seq > through) || (known && point != through+1) {
				t.Fatalf("after the marker at %d the activation is (%d, %t), want the first marker of the pair above the vector's restored_through %d", seq, point, known, through)
			}
		}

		// The vectors' unavailable answer to the session's own tail check.
		r = startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), shortRetry)
		p = r.requestOf(listenerwire.CatchupVerbTail, 1)
		r.requireTaken("the tail answer unavailable", p, ownAnswer(catchupVector(t, "CatchupTailAnswer", "unavailable"), vectorRequestID, r.tailRequest(p)))
		r.retriesAfter("the tail answer unavailable", vectorRetry)
	})

	t.Run("CatchupCatchupRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbCatchup)
		seq, read := uint64(1186), uint64(1042)
		p := r.applied(nativeclient.SendCatchup{Context: r.ctx, Request: listenerwire.CatchupCatchupRequest{RequestID: vectorRequestID, MailboxSeq: &seq}}, subject, 1)
		sameBody(t, "an own-mailbox read", p, catchupVector(t, "CatchupCatchupRequest", "an own-mailbox read"))
		p = r.applied(nativeclient.SendCatchup{Context: r.ctx, Request: listenerwire.CatchupCatchupRequest{RequestID: vectorRequestID, MailboxStreamID: "n7Kd2pQwZr9xLmTa", ReadSeq: &read}}, subject, 2)
		sameBody(t, "a merged-view read", p, catchupVector(t, "CatchupCatchupRequest", "a merged-view read"))
	})

	t.Run("CatchupCatchupAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbCatchup)
		seq := uint64(1180)
		for i, name := range []string{"a read to its tail with no gap", "a retention gap", "unavailable"} {
			p := r.applied(nativeclient.SendCatchup{Context: r.ctx, Request: listenerwire.CatchupCatchupRequest{RequestID: vectorRequestID, MailboxSeq: &seq}}, subject, i+1)
			r.requireTaken("the read's answer "+name, p, catchupVector(t, "CatchupCatchupAnswer", name))
		}

		// The vectors' unavailable answer to the session's own connect read.
		r = startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), shortRetry)
		r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 2)
		p := r.requestOf(listenerwire.CatchupVerbCatchup, 1)
		r.requireTaken("the read's answer unavailable", p, ownAnswer(catchupVector(t, "CatchupCatchupAnswer", "unavailable"), vectorRequestID, r.catchupRequest(p).RequestID))
		r.retriesAfter("the read's answer unavailable", vectorRetry)
	})

	t.Run("CatchupInheritedRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbInherited)
		p := r.applied(nativeclient.SendInherited{Context: r.ctx, Request: listenerwire.CatchupInheritedRequest{
			Request:  "0f1e2d3c4b5a69788796a5b4c3d2e1f0",
			Progress: native.ProgressReport{{Session: "ses_p1", LastSeq: 17}, {Session: "ses_p2", LastSeq: 42}},
		}}, subject, 1)
		sameBody(t, "an inherited read", p, catchupVector(t, "CatchupInheritedRequest", "a read from the start of the chain, reporting two predecessors"))
		p = r.applied(nativeclient.SendInherited{Context: r.ctx, Request: listenerwire.CatchupInheritedRequest{
			Request:  "1a2b3c4d5e6f708192a3b4c5d6e7f809",
			Progress: native.ProgressReport{{Session: "ses_p1", LastSeq: 17}},
			From:     "ses_p3",
		}}, subject, 2)
		sameBody(t, "an inherited read that goes on", p, catchupVector(t, "CatchupInheritedRequest", "a read that goes on from the predecessor the answer before named"))
	})

	t.Run("CatchupInheritedAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbInherited)
		for i, name := range []string{"two covered predecessors, each with the last sequence sent", "a page that names the predecessor to go on from", "unavailable"} {
			p := r.applied(nativeclient.SendInherited{Context: r.ctx, Request: listenerwire.CatchupInheritedRequest{Request: "0f1e2d3c4b5a69788796a5b4c3d2e1f0", Progress: native.ProgressReport{}}}, subject, i+1)
			r.requireTaken("the inherited read's answer "+name, p, catchupVector(t, "CatchupInheritedAnswer", name))
		}

		// The vectors' unavailable answer to the session's own inherited read, which a tail answer
		// naming predecessor mail starts.
		r = startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), shortRetry)
		tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
		answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Result: &listenerwire.CatchupTailResult{
			MailboxStreamID: streamA, TailSeq: 2, TailAt: r.clock.Now(), PredecessorMail: true, Registration: tailRegistration(streamA, r.clock.Now()),
		}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
		p := r.requestOf(listenerwire.CatchupVerbInherited, 1)
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedRequest](p.msg.Data)
		if err != nil {
			t.Fatalf("the inherited read does not decode: %v", err)
		}
		r.requireTaken("the inherited read's answer unavailable", p, ownAnswer(catchupVector(t, "CatchupInheritedAnswer", "unavailable"), "0f1e2d3c4b5a69788796a5b4c3d2e1f0", req.Request))
		r.retriesAfter("the inherited read's answer unavailable", vectorRetry)
	})

	t.Run("ContextChallengeReportKey", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		p := r.requestOf(listenerwire.CatchupVerbTail, 1)
		body := catchupVector(t, "CatchupTailAnswer", "a retired challenge with its retirement pair and generation_seen")
		r.requireTaken("the tail check's retired challenge", p, strings.Replace(body, `"`+vectorRequestID+`"`, `"`+memberText(t, p.msg.Data, "request_id")+`"`, 1))
		gap := r.hostCall(1).gap
		want := nativeVector(t, "context-records", "challenge_record_keys", "a retired binding", "key")
		if gap == nil || gap.Kind != nativeclient.GapContextRetired || gap.RecordKey != want || gap.RetirementSeq != 977 {
			t.Fatalf("the host's first call is the gap %+v, want context_retired at 977 keyed by the vector's record key %s", gap, want)
		}
	})

	t.Run("CatchupContextCreation", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		p := r.requestOf(listenerwire.CatchupVerbTail, 1)
		created := sha256.Sum256([]byte(catchupVector(t, "CatchupContextCreation", "a creation record")))
		body := catchupVector(t, "CatchupTailAnswer", "an unknown challenge with generation_seen")
		empty := sha256.Sum256(nil)
		body = strings.Replace(body, `"`+hex.EncodeToString(empty[:])+`"`, `"`+hex.EncodeToString(created[:])+`"`, 1)
		r.requireTaken("the tail check's unknown challenge over a creation record", p, strings.Replace(body, `"`+vectorRequestID+`"`, `"`+memberText(t, p.msg.Data, "request_id")+`"`, 1))
		// The host answers the question known, so the challenge's report follows it; a challenge the
		// library does not take for a missing head gets that report with no question before it.
		if g := r.hostCall(1).gap; g == nil || g.Kind != nativeclient.GapContextUnknown {
			t.Fatalf("the host's first call is %+v, want the challenge's context_unknown report", r.hostCall(1))
		}
		asked := r.host.questions.all()
		if len(asked) != 1 || asked[0].context != r.ctx || asked[0].seen == nil || !asked[0].seen.Equal(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)) {
			t.Fatalf("before the report the host was asked %+v, want one question over context %s with the challenge's generation_seen", asked, r.ctx)
		}
	})

	t.Run("CatchupRegisterRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbRegister)
		p := r.applied(nativeclient.SendRegistration{Context: r.ctx, Request: listenerwire.CatchupRegisterRequest{
			RequestID: vectorRequestID, Change: vectorChange, Scope: "projects", Projects: []string{"INFRA", "LEGION"},
			Topics: []string{"notifications.agent.INFRA.ses_a", "notifications.dispatch.issue.INFRA.INFRA-12.>", "notifications.github.cybermonklabs.legion.*.workflow_run.completed"},
		}}, subject, 1)
		sameBody(t, "a registration", p, catchupVector(t, "CatchupRegisterRequest", "a registration of three topics"))
		p = r.applied(nativeclient.SendRegistration{Context: r.ctx, Request: listenerwire.CatchupRegisterRequest{
			RequestID: vectorRequestID, Change: "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b", Scope: "projects", Projects: []string{"INFRA", "LEGION"},
			Topics: []string{"notifications.agent.INFRA.ses_a"}, Acknowledges: vectorBinding(t),
		}}, subject, 2)
		sameBody(t, "an acknowledged registration", p, catchupVector(t, "CatchupRegisterRequest", "a registration that acknowledges a retired challenge's binding"))
	})

	t.Run("CatchupRegisterResult", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		p := r.applied(nativeclient.SendRegistration{Context: r.ctx, Request: listenerwire.CatchupRegisterRequest{
			RequestID: vectorRequestID, Change: vectorChange, Scope: "projects", Projects: []string{"INFRA"}, Topics: []string{originTopic},
		}}, r.serviceSubject(listenerwire.CatchupVerbRegister), 1)
		r.requireTaken("the registration's result", p, catchupVector(t, "CatchupRegisterResult", "a first registration with no watermark"))

		// The vectors' registration whose sources all hold a watermark, as the result of the
		// session's own first registration, whose change id is the vectors', on the identity its tail
		// check named: the context takes the result's pair and its first watermark, accounted_seq
		// 1010 at its accounted_at.
		change, err := hex.DecodeString(vectorChange)
		if err != nil {
			t.Fatal(err)
		}
		r = startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) {
			cfg.Random = io.MultiReader(bytes.NewReader(change), rand.Reader)
		})
		const identity = "n7Kd2pQwZr9xLmTa"
		tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
		answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Result: &listenerwire.CatchupTailResult{
			MailboxStreamID: identity, TailSeq: 1186, TailAt: r.clock.Now(), Registration: tailRegistration(identity, r.clock.Now()),
		}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
		r.requireTaken("the result of the session's registration", r.requestOf(listenerwire.CatchupVerbRegister, 1), catchupVector(t, "CatchupRegisterResult", "a registration whose sources all hold a watermark"))
		accountedAt := time.Date(2026, 12, 11, 22, 37, 0, 123456789, time.UTC)
		v, err := r.s.View(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if !v.Registered || v.RegistrationSeq != 4210 || v.MailboxStreamID != identity || v.AccountedSeq != 1010 || !v.AccountedAt.Equal(accountedAt) {
			t.Fatalf("after the registration's result the context holds %+v, want registration 4210 with the result's watermark 1010 at %v under %s", v, accountedAt, identity)
		}
	})

	t.Run("ContextChallenge", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbRegister)
		for i, name := range []string{"a retired challenge, with the generation's stored time", "an unknown challenge before the generation's key exists"} {
			p := r.applied(nativeclient.SendRegistration{Context: r.ctx, Request: listenerwire.CatchupRegisterRequest{
				RequestID: vectorRequestID, Change: vectorChange, Scope: "projects", Projects: []string{"INFRA"}, Topics: []string{originTopic},
			}}, subject, i+1)
			r.requireTaken("the registration's challenge "+name, p, nativeVector(t, "context-records", "challenges", name, "value"))
		}
	})

	t.Run("CatchupFollowRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		p := r.applied(nativeclient.SendFollow{Context: r.ctx, Request: listenerwire.CatchupFollowRequest{
			RequestID: vectorRequestID, Change: vectorChange, Topics: []string{"notifications.team.alpha"},
		}}, r.serviceSubject(listenerwire.CatchupVerbFollow), 1)
		sameBody(t, "a follow", p, catchupVector(t, "CatchupFollowRequest", "one topic"))
	})

	t.Run("CatchupUnfollowRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		p := r.applied(nativeclient.SendUnfollow{Context: r.ctx, Request: listenerwire.CatchupUnfollowRequest{
			RequestID: vectorRequestID, Change: vectorChange, Topics: []string{"notifications.team.alpha"},
		}}, r.serviceSubject(listenerwire.CatchupVerbUnfollow), 1)
		sameBody(t, "an unfollow", p, catchupVector(t, "CatchupUnfollowRequest", "one topic"))
	})

	t.Run("ContextCommitAnswerAndRefusal", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbFollow)
		follow := nativeclient.SendFollow{Context: r.ctx, Request: listenerwire.CatchupFollowRequest{RequestID: vectorRequestID, Change: vectorChange, Topics: []string{"notifications.team.alpha"}}}
		commit := nativeVector(t, "context-records", "commit_answers", "a follow's commit answer, naming the registration in force", "value")
		r.requireTaken("a follow's commit answer", r.applied(follow, subject, 1), strings.Replace(commit, `"0a1b2c3d4e5f60718293a4b5c6d7e8f9"`, `"`+vectorChange+`"`, 1))
		for i, name := range []string{"refused as too_many_topics", "refused as unavailable", "refused as unknown"} {
			r.requireTaken("a follow's refusal "+name, r.applied(follow, subject, i+2), nativeVector(t, "context-records", "refusals", name, "value"))
		}
	})

	t.Run("CatchupRetireRequest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		p := r.applied(nativeclient.SendRetirement{Context: r.ctx, Request: listenerwire.CatchupRetireRequest{RequestID: vectorRequestID, Change: vectorChange}},
			r.serviceSubject(listenerwire.CatchupVerbRetire), 1)
		sameBody(t, "a retirement", p, catchupVector(t, "CatchupRetireRequest", "the request id and the change id"))
		r.requireTaken("the retirement's commit answer", p, nativeVector(t, "context-records", "commit_answers", "a registration's commit answer, its cut its registration_seq", "value"))
	})

	t.Run("CatchupDeadLetterRequestAndAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbDeadLetter)
		p := r.applied(nativeclient.SendDeadLetter{Context: r.ctx, Request: listenerwire.CatchupDeadLetterRequest{
			RequestID: vectorRequestID, MailboxStreamID: "m4Hs8vBnYe2cXqRu", MailboxSeq: 1187, StoredAt: time.Date(2026, 12, 25, 16, 13, 20, 117206123, time.UTC), Reason: "agent_input_refused", Detail: "role_mailbox",
		}}, subject, 1)
		sameBody(t, "a dead letter", p, catchupVector(t, "CatchupDeadLetterRequest", "an agent-input refusal with its case"))
		r.requireTaken("the dead letter's answer", p, catchupVector(t, "CatchupDeadLetterAnswer", "the dead letter's sequence"))
		p = r.applied(nativeclient.SendDeadLetter{Context: r.ctx, Request: listenerwire.CatchupDeadLetterRequest{RequestID: vectorRequestID, MailboxStreamID: "m4Hs8vBnYe2cXqRu", MailboxSeq: 1, StoredAt: time.Date(2026, 12, 25, 16, 13, 20, 117206123, time.UTC), Reason: "host_refused"}}, subject, 2)
		sameBody(t, "a dead letter with no detail", p, catchupVector(t, "CatchupDeadLetterRequest", "a refusal with no detail"))
		r.requireTaken("the dead letter's refusal", p, catchupVector(t, "CatchupDeadLetterAnswer", "copy_not_found"))
	})

	t.Run("ContextPartAnswerAndManifest", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject := r.serviceSubject(listenerwire.CatchupVerbFollow)
		topics := make([]string, listenerwire.CatchupTopicsMax)
		for i := range topics {
			topics[i] = fmt.Sprintf("notifications.team.t%d.", i)
			topics[i] += strings.Repeat("x", listenerwire.CatchupTopicMaxBytes-len(topics[i]))
		}
		change := "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
		if !nativeclient.Apply(r.s, nativeclient.SendFollow{Context: r.ctx, Request: listenerwire.CatchupFollowRequest{RequestID: vectorRequestID, Change: change, Topics: topics}}) {
			t.Fatal("the session took no follow")
		}
		answer := nativeVector(t, "context-records", "part_answers", "no item stored", "value")
		for n := 1; ; n++ {
			p := r.publishedOn(subject, n)
			if len(p.msg.Data) == 0 || p.msg.Data[0] == '{' {
				want := nativeVector(t, "context-records", "manifests", "a follow's manifest", "value")
				if got, wanted := memberNames(t, p.msg.Data), memberNames(t, []byte(want)); !slices.Equal(got, wanted) {
					t.Fatalf("the follow's manifest %s names %q, want the shared vector's %q", p.msg.Data, got, wanted)
				}
				return
			}
			stored := fmt.Sprintf(`"stored":%d`, partItems(t, p.msg.Data))
			r.requireTaken(fmt.Sprintf("the answer of part %d", n), p, strings.Replace(answer, `"stored":0`, stored, 1))
		}
	})

	t.Run("ContextChallengeOrders", func(t *testing.T) {
		t.Parallel()
		for _, name := range vectorNames(t, "context-records", "challenge_orders") {
			value := nativeVector(t, "context-records", "challenge_orders", name, "value")
			want := memberRaw(t, []byte(nativeVector(t, "context-records", "challenge_orders", name, "canonical")), "challenge")
			if got := acknowledged(t, "the registration's challenge "+name, value); got != want {
				t.Fatalf("after the challenge %s the session acknowledged\n  %s\nwant the binding of the challenge's canonical text\n  %s", name, got, want)
			}
		}
	})

	t.Run("ContextBindingOrders", func(t *testing.T) {
		t.Parallel()
		for _, name := range vectorNames(t, "context-records", "binding_orders") {
			value := nativeVector(t, "context-records", "binding_orders", name, "value")
			canonical := nativeVector(t, "context-records", "binding_orders", name, "canonical")
			challenge := ""
			for _, c := range vectorNames(t, "context-records", "challenges") {
				if text := nativeVector(t, "context-records", "challenges", c, "value"); strings.Contains(text, canonical) {
					challenge = strings.Replace(text, canonical, value, 1)
					break
				}
			}
			if challenge == "" {
				t.Fatalf("no challenge vector carries the binding %s", canonical)
			}
			if got := acknowledged(t, "a registration's challenge whose binding is "+name, challenge); got != canonical {
				t.Fatalf("after a challenge whose binding is %s the session acknowledged\n  %s\nwant the binding's canonical text\n  %s", name, got, canonical)
			}
		}
	})
}

// acknowledged answers the first registration of a session whose first change id is the vectors'
// with challenge, a challenge answer's text, and returns the binding its next registration
// acknowledges, as the session wrote it.
func acknowledged(t *testing.T, what, challenge string) string {
	t.Helper()
	change, err := hex.DecodeString(vectorChange)
	if err != nil {
		t.Fatal(err)
	}
	r := startSessionRig(t, nil, func(cfg *nativeclient.SessionConfig) {
		cfg.Random = io.MultiReader(bytes.NewReader(change), rand.Reader)
	})
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 20)
	r.requireTaken(what, r.requestOf(listenerwire.CatchupVerbRegister, 1), challenge)
	return memberRaw(t, r.requestOf(listenerwire.CatchupVerbRegister, 2).msg.Data, "acknowledges")
}

// memberRaw is the text of member name of raw, one JSON object, as raw holds it.
func memberRaw(t *testing.T, raw []byte, name string) string {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object[name] == nil {
		t.Fatalf("%s holds no member %s", raw, name)
	}
	return string(object[name])
}

// memberNames is the name of each member of raw, one JSON object, at each depth, in order, each
// array's items' named as its first item's are.
func memberNames(t *testing.T, raw []byte) []string {
	t.Helper()
	var names []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch v := v.(type) {
		case orderedObject:
			for _, m := range v {
				names = append(names, prefix+m.name)
				walk(prefix+m.name+".", m.value)
			}
		case []any:
			if len(v) > 0 {
				walk(prefix+"[].", v[0])
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	v, err := readOrdered(dec)
	if err != nil {
		t.Fatalf("%s is no JSON: %v", raw, err)
	}
	walk("", v)
	return names
}

// orderedObject is a JSON object's members in the order its text holds them.
type orderedObject []struct {
	name  string
	value any
}

// readOrdered reads one JSON value from dec, each object as an orderedObject.
func readOrdered(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		var object orderedObject
		for dec.More() {
			name, err := dec.Token()
			if err != nil {
				return nil, err
			}
			value, err := readOrdered(dec)
			if err != nil {
				return nil, err
			}
			object = append(object, struct {
				name  string
				value any
			}{name.(string), value})
		}
		_, err := dec.Token()
		return object, err
	case json.Delim('['):
		var items []any
		for dec.More() {
			item, err := readOrdered(dec)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := dec.Token()
		return items, err
	}
	return tok, nil
}

// partItems is how many items part request body carries: the vector file's layout of a part
// request, a version byte and the change id's 32 characters, then each item as its kind's byte,
// its part index and its length as unsigned 64-bit big-endian integers, and its bytes.
func partItems(t *testing.T, body []byte) int {
	t.Helper()
	rest := body[min(len(body), 33):]
	n := 0
	for len(rest) > 0 {
		if len(rest) < 17 {
			t.Fatalf("the part request ends in the middle of an item's head")
		}
		size := binary.BigEndian.Uint64(rest[9:17])
		if uint64(len(rest)-17) < size {
			t.Fatalf("the part request ends in the middle of an item's bytes")
		}
		rest = rest[17+size:]
		n++
	}
	return n
}

// Each role service request the session sends goes out as its shared vector's text, and each
// answer's shared vector is taken as that request's answer: the ordered role read with its gaps and
// with each pair of page bounds the vectors hold, a role receipt and a refusal receipt with their
// answer, and a lease read with its answer, whose fields in another order the session refuses.
// Catches: a library that writes or reads any of them through a codec of its own, or that reads a
// lease read's members in any order.
func TestTheLibraryCodecsOfTheRoleRequestsAndAnswers(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *sessionRig {
		t.Helper()
		return startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	}

	t.Run("RoleCatchupRequestAndAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject, err := native.RoleCatchupSubject(session, r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		read := nativeclient.SendRoleCatchup{Context: r.ctx, Request: native.RoleCatchupRequest{
			Request: "8c7b6a5948372615f4e3d2c1b0a99887", Project: "INFRA", Role: "legion-infra-architect", Position: 20, MaxFrames: 100, MaxBytes: 1048576,
		}}
		name := "a request from a context of the holder's session naming project INFRA and its role, at the requested position 20"
		p := r.applied(read, subject, 1)
		sameBody(t, "an ordered role read", p, nativeVector(t, "role-catchup", "requests", name, "encoded"))
		for i, name := range []string{
			"an answer naming the end of the range its page read, carrying an expired gap, a lost gap, a scalar retention gap, an expired gap at or below the requested position and the retention descriptor (10, 30]",
			"an answer of a read that sent no frame, naming the requested position, with no gap",
			"an answer of a page of expired copies alone, which sent no frame and read past the requested position",
			"unavailable with retry_after_ms 1",
			"unavailable with retry_after_ms 1000",
			"unavailable with retry_after_ms JSON_SEQUENCE_MAX",
		} {
			if i > 0 {
				p = r.applied(read, subject, i+1)
			}
			r.requireTaken("the role read's answer "+name, p, nativeVector(t, "role-catchup", "answers", name, "encoded"))
		}
	})

	t.Run("RolePageBoundsRequestAndAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject, err := native.RoleCatchupSubject(session, r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(nativeVectorDir, "role-catchup.json"))
		if err != nil {
			t.Fatal(err)
		}
		// The vectors' description of a request, which is not its wire text.
		type input struct {
			Request   string `json:"request"`
			Project   string `json:"project"`
			Role      string `json:"role"`
			Position  uint64 `json:"position,string"`
			MaxFrames int    `json:"max_frames"`
			MaxBytes  int64  `json:"max_bytes"`
		}
		type row struct {
			Name    string `json:"name"`
			Request input  `json:"request"`
			Encoded string `json:"encoded"`
		}
		var vectors struct {
			PageBounds struct {
				Requests []row `json:"requests"`
				Answers  []row `json:"answers"`
			} `json:"page_bounds"`
		}
		if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors.PageBounds.Requests) == 0 || len(vectors.PageBounds.Answers) == 0 {
			t.Fatalf("role-catchup.json holds no requests and answers of page_bounds (%v)", err)
		}
		n := 0
		read := func(in input) published {
			n++
			return r.applied(nativeclient.SendRoleCatchup{Context: r.ctx, Request: native.RoleCatchupRequest{
				Request: in.Request, Project: in.Project, Role: in.Role, Position: in.Position, MaxFrames: in.MaxFrames, MaxBytes: in.MaxBytes,
			}}, subject, n)
		}
		for _, v := range vectors.PageBounds.Requests {
			sameBody(t, "a role read "+v.Name, read(v.Request), v.Encoded)
		}
		for _, v := range vectors.PageBounds.Answers {
			r.requireTaken("the role read's answer "+v.Name, read(v.Request), v.Encoded)
		}
	})

	t.Run("RoleReceiptRequestAndAnswer", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject, err := native.RoleSessionSubject(native.RoleSessionVerbReceipt, session, r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		p := r.applied(nativeclient.SendReceipt{Context: r.ctx, Attempt: 1, Request: native.RoleReceiptRequest{
			Role: "legion-infra-controller", Project: "INFRA", ReceiptSeq: 30, HolderGeneration: 2, HolderEpoch: 7,
		}}, subject, 1)
		sameBody(t, "a role receipt", p, nativeVector(t, "role-receipt-request", "requests", "a receipt of message 30 of a project's role mailbox at the epoch pair (2, 7)", "request"))
		r.requireTaken("the receipt's answer", p, nativeVector(t, "receipts", "answers", "a new commit of receipt 30 answers success with the project's position 30", "answer"))
		p = r.applied(nativeclient.SendReceipt{Context: r.ctx, Attempt: 2, Request: native.RoleReceiptRequest{
			Role: "legion-infra-controller", Project: "INFRA", ReceiptSeq: 31, HolderGeneration: 2, HolderEpoch: 7,
			Refusal: &native.RoleReceiptRefusal{Reason: "agent_input_refused", Detail: "other_session"},
		}}, subject, 2)
		sameBody(t, "a refusal receipt", p, nativeVector(t, "role-receipt-request", "requests", "a refusal receipt of an agent-input copy for another session, naming its case", "request"))
	})

	t.Run("RoleLeaseReadRequestAndRead", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		subject, err := native.RoleSessionSubject(native.RoleSessionVerbRead, session, r.ctx)
		if err != nil {
			t.Fatal(err)
		}
		lease := nativeclient.ReadLease{Context: r.ctx, Attempt: 1, Request: native.RoleLeaseReadRequest{Role: "legion-infra-controller", Project: "INFRA"}}
		p := r.applied(lease, subject, 1)
		sameBody(t, "a lease read", p, nativeVector(t, "role-lease-read", "requests", "a read of a project's role lease", "request"))
		r.requireTaken("the lease read's answer", p, nativeVector(t, "role-lease-read", "reads", "a lease a live holder's client instance holds, served by the role service", "read"))
		p = r.applied(lease, subject, 2)
		r.requireRefused("a lease read's answer with its fields in another order", p, nativeVector(t, "role-lease-read", "reads", "the fields in another order", "read"))
	})
}

// memberText is the text of member name of raw, one JSON object, failing t where it holds none.
func memberText(t *testing.T, raw []byte, name string) string {
	t.Helper()
	var object map[string]json.RawMessage
	var text string
	if err := json.Unmarshal(raw, &object); err != nil || json.Unmarshal(object[name], &text) != nil {
		t.Fatalf("%s holds no text member %s", raw, name)
	}
	return text
}

// A send of the session's own goes out as the shared vectors say at each step: its charge request
// and its envelope's body, which the stream stores, each byte for byte as its vector once the
// request id the session drew stands in the vector's place; and each form of the charge's answer,
// the vector's text under that request id, is taken as what it says. Catches: a library that writes
// or reads a charge or an envelope through a codec of its own.
func TestTheLibraryCodecsOfASend(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	env := listenerwire.Envelope{
		EventID: "event", Source: "agent", SourceEventID: "source", Topic: "notifications.agent.INFRA.ses_b", DedupeKey: "dedupe",
		IssuedAt: 1, PayloadSummary: "message", TraceID: "trace", Sender: &listenerwire.EnvelopeSender{SessionID: "ses_a"},
	}
	n := 0
	send := func(answer string) sendResult {
		t.Helper()
		n++
		results := sendAsync(t, r.s, native.MsgIDPublicationID("00112233445566778899aabbccddeeff"), env)
		call := r.sendCall(listenerwire.CatchupVerbCharge, n)
		own := memberText(t, call.data, "request_id")
		if want := ownAnswer(catchupVector(t, "CatchupChargeRequest", "an agent's message"), vectorRequestID, own); string(call.data) != want {
			t.Fatalf("the charge went as\n  %s\nwant the shared vector, under the session's request id\n  %s", call.data, want)
		}
		call.answer <- []byte(ownAnswer(catchupVector(t, "CatchupChargeAnswer", answer), vectorRequestID, own))
		return r.sent("the send whose charge was answered "+answer, results, n)
	}

	if got := send("a counted charge"); got.err != nil || !got.sent.Counted {
		t.Fatalf("Send = %+v, %v; want a counted send", got.sent, got.err)
	}
	if got := send("an uncounted charge"); got.err != nil || got.sent.Counted {
		t.Fatalf("Send = %+v, %v; want a send that is not counted", got.sent, got.err)
	}
	stores := r.stores.all()
	if want := nativeVector(t, "envelope", "formats", "absent", "body"); len(stores) != 2 || string(stores[0].body) != want {
		t.Fatalf("the sends stored\n  %+v\nwant two, the first the shared vector\n  %s", stores, want)
	}
	for answer, want := range map[string]nativeclient.Unavailable{
		"unavailable, sender_rate_limited": {RetryAfter: 2 * time.Second, Reason: listenerwire.CatchupReasonSenderRateLimited},
		"unavailable":                      {RetryAfter: time.Second},
	} {
		var u *nativeclient.Unavailable
		if got := send(answer); !errors.As(got.err, &u) || u.Reason != want.Reason || u.RetryAfter != want.RetryAfter {
			t.Fatalf("Send = %v on the answer %q; want *Unavailable with the reason %q after %s", got.err, answer, want.Reason, want.RetryAfter)
		}
	}
	var refused *nativeclient.ChargeRefused
	if got := send("transfer_pending for a legacy sender"); !errors.As(got.err, &refused) || refused.Refusal.Code != listenerwire.CatchupRefusalTransferPending {
		t.Fatalf("Send = %v; want the refusal transfer_pending", got.err)
	}
}

// frameVector is row name of list in the native vector file file: the header block a frame of it
// carries, its headers and the headers a republish adds, its body, and the frame it decodes to, nil
// for one the decoder refuses.
func frameVector(t *testing.T, file, list, name string) (map[string][]string, []byte, map[string]any) {
	t.Helper()
	row := vectorRow(t, filepath.Join(nativeVectorDir, file+".json"), list, name)
	header := map[string][]string{}
	for _, field := range []string{"headers", "republish"} {
		var pairs [][2]string
		if raw, ok := row[field]; ok {
			if err := json.Unmarshal(raw, &pairs); err != nil {
				t.Fatalf("frame %q holds no header list %s: %v", name, field, err)
			}
		}
		for _, pair := range pairs {
			header[pair[0]] = append(header[pair[0]], pair[1])
		}
	}
	var body string
	if raw, ok := row["body"]; ok {
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("frame %q holds no text body: %v", name, err)
		}
	}
	var frame map[string]any
	if decoded, ok := row["frame"]; ok {
		if err := json.Unmarshal(decoded, &frame); err != nil {
			t.Fatalf("frame %q holds no decoded frame: %v", name, err)
		}
	}
	return header, []byte(body), frame
}

// vectorNames is the name of each row of list in the native vector file file.
func vectorNames(t *testing.T, file, list string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(nativeVectorDir, file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var lists map[string]json.RawMessage
	var rows []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &lists); err != nil || json.Unmarshal(lists[list], &rows) != nil {
		t.Fatalf("%s holds no list %s", file, list)
	}
	var names []string
	for _, row := range rows {
		names = append(names, row.Name)
	}
	return names
}

// vectorMachine is a machine of session sid holding context ctx, at position, or none for nil.
func vectorMachine(t *testing.T, sid, ctx string, position *native.NativePosition) *nativeclient.Machine {
	t.Helper()
	ids := 0
	m, err := nativeclient.NewMachine(nativeclient.Config{
		Session:      sid,
		Contexts:     []nativeclient.ContextConfig{{ID: ctx, Scope: "scope-o", Projects: []string{"INFRA"}, Topics: []string{originTopic}, Position: position}},
		NewRequestID: func() string { ids++; return fmt.Sprintf("%032x", ids) },
		NewChangeID:  func() (string, error) { return drawnChange(1), nil },
	})
	if err != nil {
		t.Fatalf("NewMachine: %v", err)
	}
	return m
}

// The library takes each frame the vectors hold that the decoder takes, live or from catch-up, of a
// session or a role mailbox, copy, marker or gap, fan-out's markers, gap markers, withheld gaps,
// each retention gap item the contracts' frame builder writes, and the frames of an inherited and
// of an ordered role read among them, with no refusal of its header block or body, and refuses
// each frame the decoder refuses; and a republished copy of the session's own mailbox, its header
// block the vector's and its body the envelope vector's, reaches the host with the vector's
// publication digest, origin and envelope. Catches: a library that reads a frame's header block or
// a copy's envelope through a codec of its own, or takes a frame the decoder refuses.
func TestTheLibraryCodecsOfTheFramesItTakes(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	for _, list := range [][2]string{
		{"frames", "decodes"}, {"frames", "fanout_markers"}, {"frames", "gap_marker_decodes"}, {"frames", "withheld_gap_decodes"},
		{"inherited-read", "frames"}, {"role-catchup", "frames"},
	} {
		for _, name := range vectorNames(t, list[0], list[1]) {
			header, body, frame := frameVector(t, list[0], list[1], name)
			sid := "ses_a"
			if s, ok := frame["mailbox_session"].(string); ok {
				sid = s
			}
			effects := stepTold(vectorMachine(t, sid, ctx, nil), nativeclient.LiveMessage{Now: t0, Context: ctx, Header: header, Data: body})
			refused := slices.ContainsFunc(all[nativeclient.Count](effects), func(c nativeclient.Count) bool { return c.Reason == nativeclient.CountFrameRefused })
			if refused != (frame == nil) {
				t.Errorf("the library refused %s's %s frame %q: %t, want %t, among %s", list[0], list[1], name, refused, frame == nil, show(effects))
			}
		}
	}
	built := 0
	for _, name := range vectorNames(t, "frames", "retention_gap_item_builds") {
		header, body, _ := frameVector(t, "frames", "retention_gap_item_builds", name)
		if len(header) == 0 {
			continue
		}
		built++
		effects := stepTold(vectorMachine(t, "ses_a", ctx, nil), nativeclient.LiveMessage{Now: t0, Context: ctx, Header: header, Data: body})
		if slices.ContainsFunc(all[nativeclient.Count](effects), func(c nativeclient.Count) bool { return c.Reason == nativeclient.CountFrameRefused }) {
			t.Errorf("the library refused the retention gap item %q the contracts' frame builder writes, among %s", name, show(effects))
		}
	}
	if built == 0 {
		t.Fatal("frames.json's retention_gap_item_builds holds no frame the builder writes")
	}

	name := "a republished frame of a session copy, carrying the stored copy's Nats-TTL: 72h"
	header, _, frame := frameVector(t, "frames", "decodes", name)
	sid, mailboxCtx, stream := frame["mailbox_session"].(string), frame["mailbox_context"].(string), frame["mailbox_stream_id"].(string)
	mailbox := frame["subject"].(string)
	var last uint64
	if _, err := fmt.Sscan(frame["last_sequence"].(string), &last); err != nil {
		t.Fatal(err)
	}
	stamp, err := time.Parse(time.RFC3339Nano, header[native.HeaderNatsTimeStamp][0])
	if err != nil {
		t.Fatal(err)
	}
	now := stamp.Add(time.Second)
	m := vectorMachine(t, sid, mailboxCtx, &native.NativePosition{
		MailboxStreamID: stream, MailboxSubject: mailbox, MailboxSeq: last, RegistrationSeq: registrationSeq, RegistrationStream: registrationStream,
		ReadSeq: last, SourceStreamID: sourceStream, SourceSeq: last, AccountedSeq: last, AccountedAt: stamp, Outcome: native.OutcomeHandled, Activated: true,
	})
	tail := one[nativeclient.SendTail](t, stepTold(m, nativeclient.Subscribed{Now: now, Context: mailboxCtx}))
	read := one[nativeclient.SendCatchup](t, stepTold(m, nativeclient.TailAnswer{Now: now, Context: mailboxCtx, Answer: listenerwire.CatchupTailAnswer{
		RequestID: tail.Request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: stream, TailSeq: last, TailAt: now, Registration: tailRegistration(stream, now)},
	}}))
	stepTold(m, nativeclient.CatchupAnswer{Now: now, Context: mailboxCtx, Answer: listenerwire.CatchupCatchupAnswer{
		RequestID: read.Request.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: stream, TailSeq: last, TailAt: now, LastFrameSeq: last},
	}})
	body := nativeVector(t, "envelope", "formats", "absent", "body")
	effects := stepTold(m, nativeclient.LiveMessage{Now: now, Context: mailboxCtx, Header: header, Data: []byte(body)})
	delivered := one[nativeclient.Deliver](t, effects).Copy
	copyOf := frame["item"].(map[string]any)["copy"].(map[string]any)
	if delivered.PublicationDigest != copyOf["publication_digest"] || delivered.Origin.Subject != copyOf["origin_subject"] || delivered.Origin.Project != copyOf["origin_project"] {
		t.Fatalf("the host got copy %+v, want the vector's digest %v and origin %v of %v", delivered, copyOf["publication_digest"], copyOf["origin_subject"], copyOf["origin_project"])
	}
	if e := delivered.Envelope; e.EventID != "event" || e.Topic != "notifications.agent.INFRA.ses_b" || e.Sender == nil || e.Sender.SessionID != "ses_a" {
		t.Fatalf("the host got envelope %+v, want the envelope vector's", e)
	}
}

// The library reads each Envoy-Mailbox-Predecessor value of frames.json's mailbox_predecessors on
// a live session copy the decoder takes: it takes the copy under each value the vector reads, and
// refuses it under each value the vector refuses. Catches: a library that finds the header or reads
// its value through a codec of its own.
func TestTheLibraryCodecsOfAMailboxPredecessorItReads(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	frames := filepath.Join(nativeVectorDir, "frames.json")
	// The header's name is the vectors', not the library's constant, so a name swapped in
	// listenerwire moves the library and not this test: the line of the largest fan-out copy header
	// block that carries the largest predecessor value.
	largest := vectorText(t, frames, "mailbox_predecessors", "the largest sequence at the latest write time", "value")
	var block [][2]string
	if err := json.Unmarshal(vectorRow(t, filepath.Join(nativeVectorDir, "budgets.json"), "header_blocks", "the largest fan-out copy header block at a context cap of 8")["headers"], &block); err != nil {
		t.Fatalf("budgets.json's header block holds no header lines: %v", err)
	}
	var predecessor string
	for _, line := range block {
		if line[1] == largest {
			predecessor = line[0]
		}
	}
	if predecessor == "" {
		t.Fatalf("budgets.json's largest fan-out copy header block carries no line of the predecessor value %q", largest)
	}
	header, _, frame := frameVector(t, "frames", "decodes", "a republished frame of a session copy, carrying the stored copy's Nats-TTL: 72h")
	for _, name := range vectorNames(t, "frames", "mailbox_predecessors") {
		row := vectorRow(t, frames, "mailbox_predecessors", name)
		var value string
		var refused bool
		if err := json.Unmarshal(row["value"], &value); err != nil {
			t.Fatalf("predecessor %q holds no text value: %v", name, err)
		}
		if raw, ok := row["refused"]; ok {
			if err := json.Unmarshal(raw, &refused); err != nil {
				t.Fatalf("predecessor %q's refused is no bool: %v", name, err)
			}
		}
		carried := maps.Clone(header)
		carried[predecessor] = []string{value}
		effects := stepTold(vectorMachine(t, frame["mailbox_session"].(string), ctx, nil), nativeclient.LiveMessage{Now: t0, Context: ctx, Header: carried})
		got := slices.ContainsFunc(all[nativeclient.Count](effects), func(c nativeclient.Count) bool { return c.Reason == nativeclient.CountFrameRefused })
		if got != refused {
			t.Errorf("the library refused a copy whose predecessor is %q (%s): %t, want %t, among %s", value, name, got, refused, show(effects))
		}
	}
}

// The library reads each native position of position.json from a direct get's answer whose body
// is the vector's value: the position it holds, byte for byte as stored, with the vector's
// sequences. Catches: a library that reads a position through a codec of its own.
func TestTheLibraryCodecsOfAPositionItReads(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a context after a handled copy", "an accounted position past a copy the merged view excludes, before activation"} {
		row := vectorRow(t, filepath.Join(nativeVectorDir, "position.json"), "native", name)
		var sid, ctx, value string
		var record struct {
			MailboxSeq uint64 `json:"mailbox_seq"`
			ReadSeq    uint64 `json:"read_seq"`
		}
		for field, into := range map[string]any{"sid": &sid, "ctx": &ctx, "value": &value, "record": &record} {
			if err := json.Unmarshal(row[field], into); err != nil {
				t.Fatalf("position %q holds no %s: %v", name, field, err)
			}
		}
		key, err := native.NativePositionKeySubject(sid, ctx)
		if err != nil {
			t.Fatal(err)
		}
		msg := &nats.Msg{Data: []byte(value), Header: nats.Header{
			native.HeaderNatsStream: {"KV_" + native.PositionsBucket}, native.HeaderNatsSubject: {key},
			native.HeaderNatsSequence: {"12"}, native.HeaderNatsTimeStamp: {"2026-12-01T12:00:00Z"},
		}}
		read, err := nativeclient.PositionAnswer(key, msg)
		if err != nil || read.Position == nil || string(read.Value) != value || read.Position.MailboxSeq != record.MailboxSeq || read.Position.ReadSeq != record.ReadSeq {
			t.Fatalf("the library read position %q as %+v (%v), want the vector's at mailbox_seq %d, read_seq %d", name, read, err, record.MailboxSeq, record.ReadSeq)
		}
	}
}

// roleClaimVectors is the role claim's shared vector file.
var roleClaimVectors = filepath.Join("..", "..", "contracts", "fixtures", "role-claim.json")

// grantedClaim is an answer of roleClaimVectors that decodes, a lease grant: its name, its text,
// and the value the vector says it decodes to.
type grantedClaim struct {
	Name    string `json:"name"`
	JSON    string `json:"json"`
	Decoded *struct {
		Holder struct {
			Session          string `json:"session"`
			ClientInstanceID string `json:"client_instance_id"`
		} `json:"holder"`
		HolderGeneration uint64 `json:"holder_generation"`
		HolderEpoch      uint64 `json:"holder_epoch"`
		Projects         map[string]struct {
			HandledPosition uint64 `json:"handled_position"`
			ExpiryFloor     uint64 `json:"expiry_floor"`
		} `json:"projects"`
	} `json:"decoded"`
}

// grantedClaims is each answer of roleClaimVectors that decodes, in the file's order.
func grantedClaims(t *testing.T) []grantedClaim {
	t.Helper()
	raw, err := os.ReadFile(roleClaimVectors)
	if err != nil {
		t.Fatalf("read the role claim vectors: %v", err)
	}
	var file struct {
		Answers []grantedClaim `json:"answers"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("%s holds no list of answers: %v", roleClaimVectors, err)
	}
	granted := slices.DeleteFunc(file.Answers, func(c grantedClaim) bool { return c.Decoded == nil })
	if len(granted) == 0 {
		t.Fatalf("%s holds no answer that decodes", roleClaimVectors)
	}
	return granted
}

// holdClaim has the rig's session hold role triage in its context through HoldRole, with c's text
// naming the rig's session as its holder in place of the vector's, and fails t unless each mailbox
// c's projects name is held at c's pair with c's handled position and expiry floor.
func (r *sessionRig) holdClaim(c grantedClaim) {
	r.t.Helper()
	text := strings.ReplaceAll(c.JSON, fmt.Sprintf("%q", c.Decoded.Holder.Session), fmt.Sprintf("%q", session))
	if err := r.s.HoldRole(testwait.Context(r.t), r.ctx, "triage", []byte(text)); err != nil {
		r.t.Fatalf("HoldRole of the granted vector %q: %v; want the role it grants held", c.Name, err)
	}
	for project, p := range c.Decoded.Projects {
		v, held, err := nativeclient.SessionRoleView(testwait.Context(r.t), r.s, r.ctx, project, "triage")
		if err != nil {
			r.t.Fatalf("the session's view of %s's mailbox: %v", project, err)
		}
		if !held || v.HolderGeneration != c.Decoded.HolderGeneration || v.HolderEpoch != c.Decoded.HolderEpoch || v.Committed != p.HandledPosition || v.ExpiryFloor != p.ExpiryFloor {
			r.t.Fatalf("after HoldRole of the granted vector %q, %s's mailbox is %+v (held %t); want it held at (%d, %d) with handled position %d and expiry floor %d",
				c.Name, project, v, held, c.Decoded.HolderGeneration, c.Decoded.HolderEpoch, p.HandledPosition, p.ExpiryFloor)
		}
	}
}

// Each granted answer of role-claim.json, given to HoldRole as its text, holds the role it grants:
// each mailbox its projects name is held at its pair with its handled position and expiry floor,
// and one that names no project gives up the mailboxes that an answer of the same holder and pair
// named before it. The session holds the vector's client instance as its presence's, and the text
// names the rig's session where the vector names its holder's. Catches: a library that reads a
// claim's answer through a codec of its own, or through no codec, which a swap of one member in
// listenerwire's role claim codec leaves where the vector is; under such a swap the vector holds no
// role.
func TestTheLibraryCodecsOfAGrantedRoleClaim(t *testing.T) {
	t.Parallel()
	granted := grantedClaims(t)
	for _, c := range granted {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
				cfg.Presence.ClientInstanceID = c.Decoded.Holder.ClientInstanceID
			})
			if len(c.Decoded.Projects) > 0 {
				r.holdClaim(c)
				return
			}
			i := slices.IndexFunc(granted, func(b grantedClaim) bool {
				return len(b.Decoded.Projects) > 0 && b.Decoded.Holder == c.Decoded.Holder &&
					b.Decoded.HolderGeneration == c.Decoded.HolderGeneration && b.Decoded.HolderEpoch == c.Decoded.HolderEpoch
			})
			if i < 0 {
				t.Fatalf("role-claim.json holds no granted answer of %q's holder and pair that names a project", c.Name)
			}
			before := granted[i]
			r.holdClaim(before)
			r.holdClaim(c)
			for project := range before.Decoded.Projects {
				if v, held, err := nativeclient.SessionRoleView(testwait.Context(t), r.s, r.ctx, project, "triage"); err != nil || held {
					t.Fatalf("after HoldRole of the granted vector %q, %s's mailbox is %+v (held %t, %v); want it given up, as the answer names no project", c.Name, project, v, held, err)
				}
			}
		})
	}
}
