//go:build natslive

package scan_test

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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

// answerWithin is fan-out's answer to sid's mark of publication id id, failing the test where none
// comes within d.
func (w *marksWorld) answerWithin(t *testing.T, what, sid, id string, d time.Duration) native.MarkAnswer {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if a, _, ok := w.answerTo(t, sid, id); ok {
			return a
		}
	}
	t.Fatalf("%s: fan-out did not answer the mark %s of %s within %v", what, id, sid, d)
	return native.MarkAnswer{}
}

// startNoHead is a marks world whose partition 0 runs through a proxy with marks on, cfg changed by
// change first where not nil.
func startNoHead(t *testing.T, change func(*marksWorld, *scan.Config)) (*marksWorld, *testnats.Proxy) {
	t.Helper()
	w := startMarksWorld(t, fanouttest.Options{})
	cfg := w.marksConfig("fanout-a", marksOn())
	if change != nil {
		change(w, &cfg)
	}
	p, proxy := w.startVia(t, cfg, nil)
	awaitGate(t, p)
	return w, proxy
}

// recordsInfo is the subject of a STREAM.INFO of envoy_context_records, which a listing sends.
const recordsInfo = "$JS.API.STREAM.INFO." + store.ContextRecordsStream

// A mark of a session with no head anywhere is refused not_owner only once the leader's listing of
// the session's head keys confirms none: while that listing does not answer, the mark gets no
// answer, and the owner's retry is refused once it does.
func TestANoHeadRefusalNeedsTheLeadersListing(t *testing.T) {
	t.Parallel()
	w, proxy := startNoHead(t, nil)
	sid := w.sessionIn(t, "ses_no_head", 0)
	refused := proxy.RefuseRequests(recordsInfo, native.ContextHeadKeyToken+"."+sid+".")
	id, _ := w.mark(t, sid, 1, 1)
	w.requireNoAnswer(t, "while the leader's listing of the session's head keys does not answer", sid, id, 2*time.Second)
	refused.Release()
	if refused.Requests() == 0 {
		t.Fatalf("the mark of %s with no head anywhere made no listing of its head keys", sid)
	}
	if answer := w.markAnswered(t, sid, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Fatalf("once the listing answers no head, the retry is answered %+v, want refused: not_owner", answer)
	}
}

// A mark of a session whose live head the heads view lacks gets no answer while the leader's
// listing of its head keys is answered by a member that knows no leader, while it reaches no
// responder, and once the leader's lists that head; the owner's retry applies once the view holds
// the head.
func TestANoHeadRefusalWaitsForAHeadTheViewLacks(t *testing.T) {
	t.Parallel()
	var omit atomic.Bool
	var lacked string
	w, proxy := startNoHead(t, func(w *marksWorld, cfg *scan.Config) {
		lacked = w.sessionIn(t, "ses_lacked", 0)
		cfg.Omit = func(subject string, _ uint64) bool {
			return omit.Load() && strings.HasPrefix(subject, native.ContextPrefix+lacked+".")
		}
	})
	omit.Store(true)
	c := w.owned(t, lacked, ctxN(1), 1)
	filter := native.ContextHeadKeyToken + "." + lacked + "."
	rewritten := proxy.RewriteAnswers(recordsInfo, filter, leaderless(t))
	id, _ := w.mark(t, lacked, 1, 1)
	w.requireNoAnswer(t, "while a member that knows no leader answers the listing of a head the view lacks", lacked, id, 2*time.Second)
	rewritten.Release()
	if rewritten.Rewritten() == 0 {
		t.Fatalf("the mark of %s, whose head the view lacks, made no listing of its head keys", lacked)
	}
	unreached := proxy.StaleAnswers(recordsInfo, filter, testnats.UntilReleased, noResponders)
	id, _ = w.mark(t, lacked, 1, 1)
	w.requireNoAnswer(t, "while the listing of a head the view lacks reaches no responder", lacked, id, 2*time.Second)
	unreached.Release()
	if unreached.Requests() == 0 {
		t.Fatalf("the retry of %s made no listing of its head keys", lacked)
	}
	id, _ = w.mark(t, lacked, 1, 1)
	w.requireNoAnswer(t, "once the leader's listing names the head the view lacks", lacked, id, 2*time.Second)
	omit.Store(false)
	c.Follow("notifications.team.alpha")
	if answer := w.markAnswered(t, lacked, 1, 1); answer.Applied == nil {
		t.Fatalf("once the view holds the head, the retry is answered %+v, want applied", answer)
	}
}

// After envoy_context_records is restored from an older snapshot under a new identity, the fence
// of the old identity's no-head listing is dropped, so the next mark of a session with no head is
// refused at once from the restored bucket's lower sequence (CR35).
func TestANoHeadListingDropsItsFenceAtANewIdentity(t *testing.T) {
	t.Parallel()
	var snap fanouttest.BucketSnapshot
	w, _ := startNoHead(t, func(w *marksWorld, _ *scan.Config) {
		w.owned(t, w.sessionIn(t, "ses_bystander", 0), ctxN(1), 1)
		snap = fanouttest.SnapshotBucket(t, w.ops, native.ContextRecordsBucket)
		w.owned(t, w.sessionIn(t, "ses_bystander_late", 0), ctxN(1), 1)
	})
	sid := w.sessionIn(t, "ses_no_head", 0)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Fatalf("before the restore the mark is answered %+v, want refused: not_owner", answer)
	}
	fanouttest.RestoreBucket(t, w.ops, native.ContextRecordsBucket, snap, 0, "context-records-restored", "context-records-recovery")
	id, _ := w.mark(t, sid, 1, 2)
	answer := w.answerWithin(t, "after the restore under a new identity", sid, id, 10*time.Second)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Fatalf("after the restore under a new identity the mark is answered %+v, want refused: not_owner at once", answer)
	}
}
