package cireconcile

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// dropHarness is a harness whose client connects through a proxy (testnats.Proxy) that can hold
// one request of the client back from the server and then cut the connection, so that request is
// lost with its connection and never lands; the client reconnects within 10 ms of a restore.
type dropHarness struct {
	*harness
	proxy *testnats.Proxy
}

// newDropHarness is a dropHarness with the listener running beside it, with ENVOY_CI_VERIFY on
// where verify holds.
func newDropHarness(t *testing.T, verify bool) *dropHarness {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	t.Cleanup(proxy.Restore)
	h := newHarnessOn(t, verdictAppID, proxy.URL(), bus.WithReconnectWait(10*time.Millisecond))
	h.verify = verify
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.startListener()
	return &dropHarness{harness: h, proxy: proxy}
}

// withholding holds back the next request the client sends on subject.
func (d *dropHarness) withholding(subject string) <-chan *testnats.Withheld {
	withheld := make(chan *testnats.Withheld, 1)
	withheld <- d.proxy.Withhold(subject, "")
	return withheld
}

// lose runs run while a hold the row armed (armed) holds back a request run sends, cuts the
// connection once the request is held, and ends the hold, which drops the held request with its
// connection and holds back nothing more. It then waits, while the cut refuses every reconnect,
// until the reconciler has logged answered at WARN naming the loss of a request with its
// connection: a call that waited for its connection never logs it, and the row gives up. It then
// restores the connection and waits for run to end.
func (d *dropHarness) lose(t *testing.T, answered string, armed <-chan *testnats.Withheld, run func()) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		run()
	}()
	withheld := testwait.Receive(t, "the request whose loss answers "+answered+" to be armed", armed)
	testwait.Receive(t, "the proxy to hold back the request whose loss answers "+answered, withheld.Held())
	d.proxy.Cut()
	withheld.Release()
	conn := d.bus.Connection()
	testwait.Until(t, "the WARN "+answered+" naming the loss while the connection is down", func() ([]map[string]any, bool) {
		lines := d.lines(answered)
		return lines, len(lines) == 1 && lines[0]["level"] == "WARN" &&
			strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error())
	})
	if conn.IsConnected() {
		t.Fatalf("the connection was back before %q was logged", answered)
	}
	d.proxy.Restore()
	testwait.Until(t, "nats.go to read the connection up once the proxy was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})
	testwait.Receive(t, "the pass whose request the drop lost to end", ended)
}

// A verify pass whose delete of the read request it answered (cistore's Writer.DoneReading) the
// drop of its connection lost, unlanded, answers the loss in doneReading at WARN and leaves the
// request in the bucket; the next listing of the read requests, a ReadRequestInterval on, lists it
// again, and that pass reads the head again from GitHub and deletes it. The proxy holds the
// delete back from the server and cuts the connection, refusing every reconnect until the WARN is
// logged.
//
// The control is a verify loop that lists the read requests only at its first pass (verify.go's
// ReadRequestInterval listing taken out), under which the pass a minute on reads the head no
// more.
func TestAReadRequestDeleteLostWithItsConnectionIsReadAgainByTheNextListing(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, false)
	advance := d.clockAt(d.ciClock.Now())
	pull := head(93)
	d.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	d.github.setCheckRuns(gitHubRepository, pull.sha, atHead(gitHubRepository, pull.sha, checkRun(pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-30T05:33:00Z")))
	d.writeReadRequest(pull)
	key := cistore.Key(gitHubOwner, gitHubName, strconv.FormatInt(pull.number, 10), pull.sha)

	d.lose(t, "ci verify did not delete a read request", d.withholding("$KV."+bus.CIStateBucket+".read."+key), d.verifyPass)
	if reads := d.github.sincePath(0, runsOf(pull)); len(reads) != 1 {
		t.Fatalf("the pass whose delete the drop lost read the head %d times, want once", len(reads))
	}
	if listed := d.readRequests(); len(listed) != 1 {
		t.Fatalf("after the lost delete the bucket lists the read requests %+v, want the one the delete left", listed)
	}

	advance(ReadRequestInterval)
	d.verifyPass()
	if reads := d.github.sincePath(0, runsOf(pull)); len(reads) != 2 {
		t.Fatalf("the pass a ReadRequestInterval on read the head %d times in all, want twice: the request listed again and read again", len(reads))
	}
	if listed := d.readRequests(); len(listed) != 0 {
		t.Fatalf("after the pass that read it again the bucket lists the read requests %+v, want none", listed)
	}
}

// A verify pass whose delete of the verify request it answered (cistore's Writer.DoneVerifying) the
// drop of its connection lost, unlanded, answers the loss in doneVerifying at WARN and leaves the
// request in the bucket and in the process's watch of the requests; the next verify pass lists it
// again, reads the head again and deletes it. The answer itself (MarkVerified) landed before the
// delete. The proxy holds the delete back from the server and cuts the connection, refusing every
// reconnect until the WARN is logged.
//
// The control is a DoneVerifying that takes a request out of the watch whether or not its delete
// answered (cistore's verify.go), under which the next pass lists the request no more and leaves
// it in the bucket.
func TestAVerifyRequestDeleteLostWithItsConnectionIsListedAndDeletedByTheNextPass(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, true)
	pull := head(94)
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: strconv.FormatInt(pull.number, 10), SHA: pull.sha}
	d.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	d.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	request := d.requestVerify(asked)

	d.lose(t, "ci verify did not delete a verify request", d.withholding("$KV."+bus.CIStateBucket+"."+verifyRequestKey(asked)), d.verifyPass)
	if state := d.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev < request.Revision {
		t.Fatalf("the head's record after the pass is %+v, want the answer at %d, written before the lost delete", state, request.Revision)
	}
	if !d.listing().holds(asked, request.Revision) {
		t.Fatalf("after the lost delete the watch lists %+v, want the request the delete left", d.listing())
	}
	if reads := d.github.sincePath(0, runsOf(pull)); len(reads) != 1 {
		t.Fatalf("the pass whose delete the drop lost read the head %d times, want once", len(reads))
	}

	d.verifyPass()
	if reads := d.github.sincePath(0, runsOf(pull)); len(reads) != 2 {
		t.Fatalf("the next pass read the head %d times in all, want twice: the request listed again and answered again", len(reads))
	}
	if _, err := d.ciBucket().Get(verifyRequestKey(asked)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a read of the verify request after the next pass answered %v, want it deleted", err)
	}
}

// A pass whose read of the bucket's marks (cistore's Writer.ReadMarks) lost its stream read with its
// connection answers the loss in readMarks at WARN and keeps the cursor and the newest mark the
// last read that succeeded left; the next pass reads the marks again from that cursor and finds
// the mark a webhook wrote since. The proxy holds the stream read back from the server once the
// pass has bound its writer, and cuts the connection, refusing every reconnect until the WARN is
// logged.
//
// The control is a readMarks that forgets the cursor at a read that failed (pass.go), under which
// the pass after the loss holds no cursor.
func TestAMarksReadLostWithItsConnectionKeepsItsCursorAndTheNextPassReadsOn(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, false)
	d.listHead()
	d.pass()
	cursor, markedAt := d.reconciler.markCursor, d.reconciler.markedAt
	if cursor.At.IsZero() {
		t.Fatal("the first pass read no marks, want a cursor to read on from")
	}
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
	d.post("check_run", webhookBody("check_run", run), "marks-loss")
	marked, _, ok := d.record()
	if !ok || !marked.Webhook {
		t.Fatalf("the webhook's record is %+v (held %v), want it marked", marked, ok)
	}

	open := d.reconciler.Open
	armed := make(chan *testnats.Withheld, 1)
	d.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		d.reconciler.Open = open
		armed <- d.proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "")
		return writer, err
	}
	d.lose(t, "ci reconcile did not read the webhook marks of the CI bucket", armed, func() { d.pass() })
	if d.reconciler.markCursor != cursor || !d.reconciler.markedAt.Equal(markedAt) {
		t.Fatalf("the pass whose marks read the drop lost left the cursor %+v and the newest mark %s, want %+v and %s as the last read left them",
			d.reconciler.markCursor, d.reconciler.markedAt, cursor, markedAt)
	}

	d.pass()
	if !d.reconciler.markedAt.Equal(time.UnixMilli(marked.WebhookAt)) || d.reconciler.markCursor.Revision <= cursor.Revision {
		t.Fatalf("the pass after the loss left the newest mark %s and the cursor %+v, want the webhook's mark %s read on from %+v",
			d.reconciler.markedAt, d.reconciler.markCursor, time.UnixMilli(marked.WebhookAt), cursor)
	}
}

// lossGate is the place of one writer call of a row whose request the drop of its connection
// loses: the first call through it has the proxy hold back its request on subject, hands the row
// what the call answered while the row holds the connection cut, and returns that answer to the
// pass only once the row has restored the connection, so the pass's calls after it find the
// connection up, as they would where the outage was shorter than that call's own wait.
type lossGate struct {
	d        *dropHarness
	subject  string
	first    sync.Once
	armed    chan *testnats.Withheld
	answered chan error
	restored chan struct{}
	release  func()
}

func newLossGate(t *testing.T, d *dropHarness, subject string) *lossGate {
	t.Helper()
	g := &lossGate{d: d, subject: subject, armed: make(chan *testnats.Withheld, 1), answered: make(chan error, 1), restored: make(chan struct{})}
	g.release = sync.OnceFunc(func() { close(g.restored) })
	t.Cleanup(g.release)
	return g
}

// call makes call, gated as lossGate says where it is the gate's first.
func (g *lossGate) call(call func() error) {
	gated := false
	g.first.Do(func() {
		gated = true
		g.armed <- g.d.proxy.Withhold(g.subject, "")
	})
	err := call()
	if gated {
		g.answered <- err
		<-g.restored
	}
}

// lose runs run until its gated call has sent its request, cuts the connection once the proxy holds
// that request back and ends the hold, which drops the request with its connection, requires the
// call to answer the loss of its request with its connection while the cut refuses every
// reconnect, restores the connection, lets the call return and waits for run to end.
func (g *lossGate) lose(t *testing.T, what string, run func()) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		run()
	}()
	withheld := testwait.Receive(t, "the pass to reach "+what, g.armed)
	testwait.Receive(t, "the proxy to hold back the request of "+what, withheld.Held())
	g.d.proxy.Cut()
	withheld.Release()
	conn := g.d.bus.Connection()
	if err := testwait.Receive(t, what+", its request lost, to answer", g.answered); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s whose request the drop lost answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
	if conn.IsConnected() {
		t.Fatalf("the connection was back before %s answered", what)
	}
	g.d.proxy.Restore()
	testwait.Until(t, "nats.go to read the connection up once the proxy was restored", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})
	g.release()
	testwait.Receive(t, "the pass whose "+what+" the drop lost to end", ended)
}

// gatedWriter is the CI writer with its ClearVerifyStop or its ReadHead behind a lossGate.
type gatedWriter struct {
	Writer
	clear, read *lossGate
}

func (w *gatedWriter) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cistore.VerifyStop, stream int64) (cleared bool, err error) {
	if w.clear == nil {
		return w.Writer.ClearVerifyStop(ctx, head, stop, stream)
	}
	w.clear.call(func() error {
		cleared, err = w.Writer.ClearVerifyStop(ctx, head, stop, stream)
		return err
	})
	return cleared, err
}

func (w *gatedWriter) ReadHead(owner, repo, number, sha string) (record cistore.HeadRecord, err error) {
	if w.read == nil {
		return w.Writer.ReadHead(owner, repo, number, sha)
	}
	w.read.call(func() error {
		record, err = w.Writer.ReadHead(owner, repo, number, sha)
		return err
	})
	return record, err
}

// gate puts the writer the harness binds behind w's gates from the next pass on.
func (d *dropHarness) gate(t *testing.T, w *gatedWriter) {
	t.Helper()
	open := d.reconciler.Open
	d.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		gated := *w
		gated.Writer = writer
		return &gated, nil
	}
}

// A pass whose read of a head's record before its writes (cistore's Writer.ReadHead, the record's
// direct get) lost its request with its connection answers the loss in takeUpHead by leaving the
// writes unjudged (pass.go's judged): it writes what GitHub answered and names no repair, though
// its writes made the record. The pass runs beside a listener that marks records, after the
// process's start read. The proxy holds the read back from the server and cuts the connection,
// refusing every reconnect until the read has answered.
//
// The control is a takeUpHead that judges the writes against a read that failed (pass.go's
// judged taken as true), under which the pass names a repair of a record it could not read.
func TestAHeadReadLostWithItsConnectionLeavesThePassWritesUnjudged(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, false)
	d.besideAListenerThatMarksRecords()
	pull := head(95)
	d.listHeads(pull)
	d.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"))
	key := cistore.Key(gitHubOwner, gitHubName, strconv.FormatInt(pull.number, 10), pull.sha)
	read := newLossGate(t, d, "$JS.API.DIRECT.GET.KV_"+bus.CIStateBucket+".$KV."+bus.CIStateBucket+"."+key)
	d.gate(t, &gatedWriter{read: read})

	read.lose(t, "the head's record read", d.pass)
	if state := d.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.Checks["ci-ok"].Conclusion != "success" {
		t.Fatalf("the head's record after the pass is %+v, want ci-ok's success the pass wrote", state)
	}
	if d.logged("ci reconcile repaired a head's CI record") {
		t.Fatalf("the pass whose read of the record before its writes the drop lost named a repair:\n%s", d.logs)
	}
}

// A pass whose clear of a stopped head's verify stop (cistore's Writer.ClearVerifyStop) lost its
// write with its connection, unlanded, answers the loss in reactivateHead at WARN, takes it as no
// refusal of the clear, and leaves the stopped head on the unrecorded heads' wait: the passes each
// Interval do not take the head up again until that wait has run out, and the take-up then clears
// the stop. The head is stopped as a retirement of its episode stops it, by Dispatch's verify
// pass, with its last observation the bucket's TTL old so the listener claims it no more, and its
// pull request is then open at the head again. The proxy holds the clear's write back from the
// server and cuts the connection, refusing every reconnect until the clear has answered.
//
// The control is a reactivateHead that takes a clear's error for a refusal of the clear
// (pass.go), under which the next pass takes the head up again at once.
func TestAVerifyStopClearLostWithItsConnectionIsClearedByTheTakeUpAfterTheUnrecordedWait(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, true)
	h := d.harness
	h.listHead()
	settlements := h.subscribe()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	running := checkSuite(901, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z")
	running["latest_check_runs_count"] = 1
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, running)
	h.post("check_run", webhookBody("check_run", run), "running-suite")
	h.github.setPull(gitHubRepository, 7, "closed", headSHA)
	request := h.waitForRequest(0)
	h.makeProofTTLOld()
	h.verifyPass()
	stopped := h.requireProofStop(request)
	h.requireProofRequestGone(request)

	h.github.setPull(gitHubRepository, 7, "open", headSHA)
	h.github.setCheckSuites(gitHubRepository, headSHA)
	clear := newLossGate(t, d, "$KV."+bus.CIStateBucket+"."+cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA))
	d.gate(t, &gatedWriter{clear: clear})
	start := h.ciClock.Now()
	wait := unrecordedRetryAfter(1)
	h.advanceSummaryTo(start)
	clear.lose(t, "the clear of the stop", h.pass)
	if lines := h.lines("ci reconcile did not reactivate a stopped head"); len(lines) != 1 || lines[0]["level"] != "WARN" ||
		!strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("reactivateHead logged %v, want one WARN naming %q", lines, bus.ErrRequestLostWithConnection)
	}
	if after, _, _ := h.record(); after.VerifyStopped == "" {
		t.Fatalf("the clear whose write the drop lost left the record %+v, want the stop it did not clear", after)
	}
	var takeUps []time.Duration
	for at := Interval; at <= wait; at += Interval {
		h.advanceSummaryTo(start.Add(at))
		whole := h.github.countPath(checkRunsPath)
		h.pass()
		if h.github.countPath(checkRunsPath) != whole {
			takeUps = append(takeUps, at)
		}
	}
	if want := []time.Duration{wait}; !reflect.DeepEqual(takeUps, want) {
		t.Fatalf("passes each %s after the lost clear took the head up at %v, want once, at the unrecorded wait %v", Interval, takeUps, wait)
	}
	if got := len(h.lines(verifyReactivated)); got != 1 {
		t.Fatalf("the take-up after the wait logged %d reactivations, want 1", got)
	}
	restored, _, _ := h.record()
	want := stopped
	want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
	if !reflect.DeepEqual(restored, want) {
		t.Fatalf("the clear after the wait changed more than the three stop fields:\nwant %+v\n got %+v", want, restored)
	}
	h.noSettlement(settlements, "after the clear and before an answer of the new episode")
}
