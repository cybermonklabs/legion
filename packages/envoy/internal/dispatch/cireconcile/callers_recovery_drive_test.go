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
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newLossHarness is a harness whose reconcile alone sends requests on the connection at uri, so
// the request a test holds back there is the reconcile's: the listener has a connection of its
// own, and the writer's verify watch checks its stream on no timer.
func newLossHarness(t *testing.T, uri string) *harness {
	t.Helper()
	h := newHarnessOn(t, verdictAppID, uri, bustest.Held(t, bus.WithReconnectWait(10*time.Millisecond))...)
	h.listenerBus = bustest.HeldClient(t, testnats.URL(t))
	h.reconciler.Open = h.openWriter(h.ciClock.Now, kvwatch.WithStreamProbeInterval(0))
	return h
}

type dropHarness struct {
	*harness
	proxy *testnats.Proxy
}

func newDropHarness(t *testing.T, verify bool) *dropHarness {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	t.Cleanup(proxy.Restore)
	h := newLossHarness(t, proxy.URL())
	h.verify = verify
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.startListener()
	return &dropHarness{harness: h, proxy: proxy}
}

func (d *dropHarness) withholding(subject string) <-chan *testnats.Withheld {
	withheld := make(chan *testnats.Withheld, 1)
	withheld <- d.proxy.Withhold(subject, "")
	return withheld
}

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

type gatedWriter struct {
	Writer
	clear, read, carry, retire, hold *lossGate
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

func (w *gatedWriter) CarriesHead(owner, repo, number, sha string) (carriage cistore.Carriage, err error) {
	if w.carry == nil {
		return w.Writer.CarriesHead(owner, repo, number, sha)
	}
	w.carry.call(func() error {
		carriage, err = w.Writer.CarriesHead(owner, repo, number, sha)
		return err
	})
	return carriage, err
}

func (w *gatedWriter) RetireVerify(ctx context.Context, request contracts.CIVerifyRequest) (outcome cistore.Retirement, revision uint64, err error) {
	if w.retire == nil {
		return w.Writer.RetireVerify(ctx, request)
	}
	w.retire.call(func() error {
		outcome, revision, err = w.Writer.RetireVerify(ctx, request)
		return err
	})
	return outcome, revision, err
}

func (w *gatedWriter) MarkHeld(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (marked bool, err error) {
	if w.hold == nil {
		return w.Writer.MarkHeld(ctx, head, revision, stream)
	}
	w.hold.call(func() error {
		marked, err = w.Writer.MarkHeld(ctx, head, revision, stream)
		return err
	})
	return marked, err
}

func (d *dropHarness) runningSuite() contracts.CIVerifyRequest {
	d.t.Helper()
	d.listHead()
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	running := checkSuite(901, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z")
	running["latest_check_runs_count"] = 1
	d.github.setCheckRuns(gitHubRepository, headSHA, run)
	d.github.setCheckSuites(gitHubRepository, headSHA, running)
	d.post("check_run", webhookBody("check_run", run), "running-suite")
	return d.waitForRequest(0)
}

func (d *dropHarness) stopped() {
	d.t.Helper()
	request := d.runningSuite()
	d.github.setPull(gitHubRepository, 7, "closed", headSHA)
	d.makeProofTTLOld()
	d.verifyPass()
	d.requireProofStop(request)
	d.requireProofRequestGone(request)
	d.github.setPull(gitHubRepository, 7, "open", headSHA)
	d.github.setCheckSuites(gitHubRepository, headSHA)
}

func TestARetirementLostWithItsConnectionKeepsTheRequestForALaterVerifyPass(t *testing.T) {
	t.Parallel()
	key := cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA)
	for _, row := range []struct {
		name, warned string
		retire       func(d *dropHarness)
		later        func(d *dropHarness)
	}{
		{
			"an obsolete episode (finishRetirement)", "ci verify did not retire an obsolete episode",
			func(d *dropHarness) { d.github.setPull(gitHubRepository, 7, "closed", headSHA) },
			func(d *dropHarness) { d.advanceSummaryTo(d.ciClock.Now().Add(verifyCurrentnessInterval)) },
		},
		{
			"a former head's episode (verifyFormer)", "ci verify did not end the episode of a former head; it tries again at its next pass",
			func(d *dropHarness) { d.push(gitHubRepository, 7, headSHA, head(8).sha) },
			func(*dropHarness) {},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDropHarness(t, true)
			request := d.runningSuite()
			row.retire(d)
			behind := head(9)
			d.seedHead(gitHubRepository, behind.number, behind.sha, "closed", longAgo)
			d.requestVerify(contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: strconv.FormatInt(behind.number, 10), SHA: behind.sha})
			retire := newLossGate(t, d, "$JS.API.DIRECT.GET.KV_"+bus.CIStateBucket+".$KV."+bus.CIStateBucket+"."+key)
			d.gate(t, &gatedWriter{retire: retire})

			retire.lose(t, "the retirement's record read", d.verifyPass)
			if reads := d.github.sincePath(0, runsOf(behind)); len(reads) != 0 {
				t.Fatalf("the verify pass whose retirement the drop lost went on and read the head behind it %d times, want the pass ended", len(reads))
			}
			if lines := d.lines(row.warned); len(lines) != 1 || lines[0]["level"] != "WARN" ||
				!strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("the verify pass logged %v, want one WARN naming %q", lines, bus.ErrRequestLostWithConnection)
			}
			if state, _, _ := d.record(); state.VerifyStopped != "" {
				t.Fatalf("the retirement whose record read the drop lost stopped the record %+v", state)
			}
			if !d.listing().holds(request.Head, request.Revision) {
				t.Fatalf("after the lost retirement the watch lists %+v, want request %d kept", d.listing(), request.Revision)
			}

			row.later(d)
			d.verifyPass()
			d.requireProofStop(request)
			d.requireProofRequestGone(request)
		})
	}
}

func TestAStartReadLostWithItsConnectionLeavesTheHeadUnjudged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject  string
		verify         bool
		setup          func(d *dropHarness)
		requireReadNow func(t *testing.T, d *dropHarness)
	}{
		{
			"the record's direct get",
			"$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket + ".$KV." + bus.CIStateBucket + "." + cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA),
			false,
			func(d *dropHarness) {
				d.listHead()
				run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")
				d.github.setCheckRuns(gitHubRepository, headSHA, run)
				d.post("check_run", webhookBody("check_run", run), "start-read")
			},
			func(t *testing.T, d *dropHarness) {
				if read := d.ciReadSHA(gitHubRepository, 7); read != headSHA {
					t.Fatalf("after the lost start read the pass stamped the head read at %q, want %q", read, headSHA)
				}
			},
		},
		{
			"a stopped record's stream read",
			"$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket,
			true,
			func(d *dropHarness) { d.stopped() },
			func(t *testing.T, d *dropHarness) {
				if state, _, _ := d.record(); state.VerifyStopped != "" || len(d.lines(verifyReactivated)) != 1 {
					t.Fatalf("after the lost start read the pass left the record %+v with %d reactivations, want the stop cleared once",
						state, len(d.lines(verifyReactivated)))
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newDropHarness(t, row.verify)
			row.setup(d)
			read := newLossGate(t, d, row.subject)
			d.gate(t, &gatedWriter{read: read})

			read.lose(t, "the start read's "+row.name, d.pass)
			summary := startSummary(t, d.harness)
			wantStartCounts(t, summary, 0, 0, 0, false)
			wantStartMissing(t, d.harness)
			if failure, _ := summary["error"].(string); summary != nil && !strings.Contains(failure, bus.ErrRequestLostWithConnection.Error()) {
				t.Errorf("the start summary names the error %q, want the loss %q", failure, bus.ErrRequestLostWithConnection)
			}
			row.requireReadNow(t, d)
		})
	}
}

func TestAStoppedHeadsStreamReadLostWithItsConnectionLeavesThePassWritesUnjudged(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, true)
	d.pass()
	d.stopped()
	d.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"),
		checkRun(2, "ci-lint", "completed", "success", otherApp, "2026-11-22T00:06:00Z"))
	read := newLossGate(t, d, "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket)
	d.gate(t, &gatedWriter{read: read})
	d.advanceSummaryTo(d.ciClock.Now())

	read.lose(t, "the stopped head's stream read", d.pass)
	if state, _, ok := d.record(); !ok || state.Checks["ci-lint"].Conclusion != "success" {
		t.Fatalf("the head's record after the pass is %+v, want ci-lint's success the pass wrote", state)
	}
	if d.logged(repairedLine) {
		t.Fatalf("the pass whose stream read of the stopped record the drop lost named a repair:\n%s", d.logs)
	}
}

func TestACarriageLookLostWithItsConnectionLooksAgainAfterTheFailedHeadsWait(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, false)
	d.besideAListenerThatMarksRecords()
	pull := head(97)
	run := runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z")
	d.github.setCheckRuns(gitHubRepository, pull.sha, run)
	d.post("check_run", webhookFor("check_run", run, pull.number), "carriage-loss")
	d.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	carry := newLossGate(t, d, "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket)
	d.gate(t, &gatedWriter{carry: carry})
	lost := d.ciClock.Now()

	carry.lose(t, "the carriage look's stream read", d.pass)
	if lines := d.lines("ci reconcile did not read whether a head's CI record carries it"); len(lines) != 1 || lines[0]["level"] != "WARN" ||
		!strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("carriesHead logged %v, want one WARN naming %q", lines, bus.ErrRequestLostWithConnection)
	}
	if read := d.ciReadSHA(gitHubRepository, pull.number); read != "" {
		t.Fatalf("the pass whose look the drop lost stamped the head read at %q, want it unread", read)
	}
	wait := verifyRetryAfter(1)
	d.advanceSummaryTo(lost.Add(wait - time.Millisecond))
	d.pass()
	if read := d.ciReadSHA(gitHubRepository, pull.number); read != "" {
		t.Fatalf("a millisecond before the failed heads' wait %s the pass stamped the head read at %q, want it waiting", wait, read)
	}
	d.advanceSummaryTo(lost.Add(wait))
	d.pass()
	if read := d.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
		t.Fatalf("at the failed heads' wait %s the pass stamped the head read at %q, want %q", wait, read, pull.sha)
	}
}

func TestAHeldAnswerWhoseRecordReadLostItsConnectionIsWrittenAtTheHeadsNextRead(t *testing.T) {
	t.Parallel()
	d := newDropHarness(t, true)
	request := d.runningSuite()
	d.github.setPull(gitHubRepository, 7, "open", headSHA)
	hold := newLossGate(t, d, "$JS.API.DIRECT.GET.KV_"+bus.CIStateBucket+".$KV."+bus.CIStateBucket+"."+cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA))
	d.gate(t, &gatedWriter{hold: hold})
	read := d.ciClock.Now()

	hold.lose(t, "the held answer's record read", d.verifyPass)
	if lines := d.lines("ci verify did not write its held answer"); len(lines) != 1 || lines[0]["level"] != "WARN" ||
		!strings.Contains(lines[0]["error"].(string), bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the verify pass logged %v, want one WARN naming %q", lines, bus.ErrRequestLostWithConnection)
	}
	if state, _, _ := d.record(); state.VerifyHeldRev != 0 {
		t.Fatalf("the hold whose record read the drop lost wrote the hold of request %d", state.VerifyHeldRev)
	}
	lines := d.lines("ci verify held its answer: GitHub still runs a check suite of the head")
	if len(lines) != 1 {
		t.Fatalf("the verify pass logged %d held answers, want one:\n%s", len(lines), d.logs)
	}
	again, err := time.ParseDuration(lines[0]["retry_in"].(string))
	if err != nil {
		t.Fatalf("the held answer's retry_in %v: %v", lines[0]["retry_in"], err)
	}

	d.advanceSummaryTo(read.Add(again - time.Millisecond))
	d.verifyPass()
	if state, _, _ := d.record(); state.VerifyHeldRev != 0 {
		t.Fatalf("a millisecond before the head's next read %s the verify loop wrote the hold of request %d, want none", again, state.VerifyHeldRev)
	}
	d.advanceSummaryTo(read.Add(again))
	d.verifyPass()
	if state, _, _ := d.record(); state.VerifyHeldRev != request.Revision {
		t.Fatalf("at the head's next read %s the verify loop left the hold of request %d, want request %d", again, state.VerifyHeldRev, request.Revision)
	}
}
