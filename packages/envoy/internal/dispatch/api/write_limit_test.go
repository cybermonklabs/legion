package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The server bounds what a caller's request spends WAITING for a slot of the
// write limit (docs.WriteWaitBound, measured from the request's start), and a slot that is free is
// no wait at all. A bound wrapped around every acquire would refuse a request's second
// transaction SERVICE_BUSY once the request had been alive fifteen seconds, though all 48 slots
// stood free and nothing would wait for anything.
//
// The request is taken past the bound by its mark rather than by the clock: its second
// transaction runs under the request's context marked as begun that long ago
// (docs.CallerRequestSinceForTest), which is what the bound is measured from.
func TestASecondTransactionTakesAFreeSlotPastTheRequestsWaitBound(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	// A caller's request, marked as routeContext marks it: the mark is what the bound is measured
	// from (docs.BoundWriteWait).
	request, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := docs.WithCallerRequest(request)
	first, err := served.begin(ctx)
	if err != nil {
		t.Fatalf("the request's first transaction: %v", err)
	}
	if err := first.Rollback(ctx); err != nil {
		t.Fatalf("roll the first transaction back: %v", err)
	}
	spent := docs.WriteWaitBound + 500*time.Millisecond
	later := docs.CallerRequestSinceForTest(request, spent)
	free := freeWriteSlots(&served.writes)
	second, err := served.begin(later)
	t.Logf("%s into the request, with %d of the %d slots free: the second transaction answered %v", spent, free, apiWriteLimit, err)
	if free != apiWriteLimit {
		t.Fatalf("the test wanted every one of the %d slots free before the second transaction, and %d were", apiWriteLimit, free)
	}
	if err != nil {
		t.Fatalf("a second transaction %s into the request was refused with every slot free: %v", spent, err)
	}
	if err := second.Rollback(later); err != nil {
		t.Fatalf("roll the second transaction back: %v", err)
	}
}

// The deadline a body is read under is an idle one: a body that is slow but
// always arriving is read to its end, however long the whole of it takes, while a body that stops
// arriving is cut. One absolute deadline at the first read would cut this write - 41 bytes, three
// at a time every 150 ms, 1.95 s in all against an idle deadline of 1 s - and answer it 400
// INVALID_JSON, blaming the caller's JSON for a read the server ended.
//
// The 150 ms are the body's clock's (Deps.BodyDrainClock), a fake the test moves on between parts,
// and the connection keeps each read deadline the server sets off its socket (deadlineConn). Before
// each part a read of the server's must wait on the socket, every byte sent so far read, under
// exactly the idle deadline from the fake's now (awaitWaitingAt): a deadline the last read did
// not move on fails there by value, however loaded the machine, and the body read whole is
// answered 201.
func TestABodyThatArrivesSlowlyButSteadilyIsReadToItsEnd(t *testing.T) {
	t.Parallel()
	const idleLimit = time.Second
	const part, pause = 3, 150 * time.Millisecond
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	bodyClock := clocktest.New(start)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{bodyDrainClock: bodyClock})
	served.readIdleLimit = idleLimit
	server := httptest.NewUnstartedServer(handler)
	listener := &deadlineListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	testcleanup.Add(t, server.Close)
	issue := createArtifactIssue(t, handler)
	body := []byte(`{"body":"` + strings.Repeat("a", 30) + `"}`)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Dispatch-User", "alice")
	held := sendPartOfBody(t, server.Listener.Addr().String(), "/api/v1/issues/"+issue.Key+"/messages", header, len(body), body[:part])
	conn := listener.of(t, held.connection.LocalAddr())
	sentBytes := held.sent
	for sent := part; sent < len(body); sent += part {
		conn.awaitWaitingAt(t, bodyClock.Now().Add(idleLimit), sentBytes)
		bodyClock.Advance(pause)
		next := body[sent:min(sent+part, len(body))]
		held.send(next)
		sentBytes += len(next)
	}
	response, answer := held.answer()
	elapsed := bodyClock.Now().Sub(start)
	t.Logf("a %d-byte body sent %d bytes every %s of the body's clock, under an idle deadline of %s, was answered %d %s after %s",
		len(body), part, pause, idleLimit, response.StatusCode, answer, elapsed)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("a body that was always arriving was answered %d %s, want 201", response.StatusCode, answer)
	}
	if elapsed <= idleLimit {
		t.Fatalf("the body arrived whole in %s of the body's clock, inside the %s bound, so this run says nothing about a body that outlasts it", elapsed, idleLimit)
	}
}

// A body still arriving when its caller's write-request bound passes is cut there and refused 503
// BODY_TOO_SLOW, and nothing of the request runs: the bound is the ceiling of the body's read
// wherever it comes before the minute from the first read (deadlinedBody), so a write whose body
// would arrive whole only past the bound, with no time left for its locks and its document work,
// ends at the bound with the refusal the page ends a write on. A read that ignored the bound would
// take this body whole a few seconds past it, and the edit would then be refused 503
// DOC_SERVICE_UNAVAILABLE at its first lock, the refusal whose contract is that the caller sends
// the same call again; the test then fails naming the code it got.
//
// The body arrives over a connection of its own, since a recorder takes no read deadline and
// bounds nothing. The request is taken near its bound by its mark rather than by the clock: the
// edit route is mounted alone with the two layers that read its body, the drain around the write
// limit as routeHandler builds them, inside a mark of the request as begun the bound less left ago
// (markedSince), where routeContext would mark it begun now. The body goes a few bytes at a time,
// never silent for anything near its idle deadline, so it is still arriving when the bound passes
// and would arrive whole seconds after it. The answer must come no earlier than left after the
// body began, which the bound alone gives, and while the test still had bytes of the body to send:
// one that came after the whole body was sent proves nothing of a body the bound cut, and fails
// saying so.
func TestABodyStillArrivingAtTheWriteRequestBoundIsAnsweredBodyTooSlow(t *testing.T) {
	// Not parallel: a wall-clock bound, the answer due at the write-request bound while the body
	// still has seconds of bytes to send, which a machine loaded by the package's parallel tests
	// can push past the body's last bytes.
	const (
		// left is what is left of the bound when the route marks the request.
		left = 3 * time.Second
		// The body goes part bytes every pause after its first part, which goes with the head.
		part, pause = 2, 250 * time.Millisecond
	)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	_, artifactID := seedCancelledWriteIssue(t, handler, served)
	before := databaseFingerprint(t, database)
	nearItsBound := serveRouteAlone(t, served, editRoute, func(row apiRoute) http.HandlerFunc {
		return markedSince(docs.WriteRequestBound - left)(served.drainBeforeAnswer(row, served.holdWriteLimit(row.Handler)))
	})
	server := httptest.NewServer(nearItsBound)
	testcleanup.Add(t, server.Close)

	edit := editRequest(t, artifactID)
	body, err := io.ReadAll(edit.Body)
	if err != nil {
		t.Fatalf("read the edit's body: %v", err)
	}
	// whole is when the body's last part goes, after its first.
	whole := time.Duration((len(body)-1)/part) * pause
	type answered struct {
		response *http.Response
		body     []byte
		err      error
	}
	answers := make(chan answered, 1)
	started := time.Now()
	held := sendPartOfBody(t, server.Listener.Addr().String(), edit.URL.Path, edit.Header, len(body), body[:part])
	go func() {
		response, err := http.ReadResponse(held.reader, nil)
		if err != nil {
			answers <- answered{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answers <- answered{response: response, body: read, err: err}
	}()
	// The body goes on arriving until the answer comes; sent is how much of it went before then.
	sent, got, answeredEarly := part, answered{}, false
	for sent < len(body) && !answeredEarly {
		select {
		case got = <-answers:
			answeredEarly = true
		case <-time.After(pause):
			next := min(sent+part, len(body))
			held.send(body[sent:next])
			sent = next
		}
	}
	if !answeredEarly {
		got = testwait.Receive(t, "the edit's answer once its whole body was sent", answers)
	}
	elapsed := time.Since(started)
	if got.err != nil {
		t.Fatalf("read the edit's answer: %v", got.err)
	}
	unsent, code, answer := len(body)-sent, refusalCode(got.body), strings.TrimSpace(string(got.body))
	t.Logf("an edit marked %s short of its write-request bound, whose %d-byte body went %d bytes every %s to arrive whole %s in, was answered %d %s after %s with %d bytes of it unsent",
		left, len(body), part, pause, whole, got.response.StatusCode, answer, elapsed.Round(time.Millisecond), unsent)
	if got.response.StatusCode != http.StatusServiceUnavailable || code != apicode.BodyTooSlow.V1Name() {
		t.Fatalf("an edit whose body was still arriving at its write-request bound was answered %d %s, want 503 %s: %s",
			got.response.StatusCode, code, apicode.BodyTooSlow.V1Name(), answer)
	}
	if !strings.Contains(answer, "after the request arrived") {
		t.Fatalf("the refusal of a body its write-request bound cut names another deadline: %s", answer)
	}
	if elapsed < left {
		t.Fatalf("the edit was answered %s after its body began, before the %s left of its write-request bound when the route marked it: something other than that bound cut its body", elapsed, left)
	}
	if unsent == 0 {
		t.Fatalf("the edit was answered %s in, after its whole body was sent, so this run proves nothing of a body its write-request bound cut", elapsed)
	}
	assertUnchanged(t, "an edit whose body its write-request bound cut", before, databaseFingerprint(t, database))
}

// deadlineRecorder is an answer's writer whose connection records every read deadline set on it
// (http.ResponseController.SetReadDeadline), in the order they were set.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	set []time.Time
}

func (d *deadlineRecorder) SetReadDeadline(at time.Time) error {
	d.set = append(d.set, at)
	return nil
}

// stoppingBody is a body whose parts arrive one a read, and which then fails as a connection past
// its read deadline does (stoppedBody). It records when each read began, and when each read that
// brought bytes returned them, on clock where the server reads its deadlines off that fake (the
// body's clock, Deps.BodyDrainClock), which each read that brings bytes moves on by pause, so every
// deadline a read sets stands apart from the one before it; with no clock it records the wall
// clock and moves nothing.
type stoppingBody struct {
	parts    [][]byte
	clock    *clocktest.Fake
	pause    time.Duration
	began    []time.Time
	returned []time.Time
}

// now is the time a read is recorded at: clock's, or the wall clock's where there is none.
func (b *stoppingBody) now() time.Time {
	if b.clock == nil {
		return time.Now()
	}
	return b.clock.Now()
}

func (b *stoppingBody) Read(p []byte) (int, error) {
	b.began = append(b.began, b.now())
	if len(b.parts) == 0 {
		return stoppedBody{}.Read(p)
	}
	if b.clock != nil {
		b.clock.Advance(b.pause)
	}
	n := copy(p, b.parts[0])
	if b.parts[0] = b.parts[0][n:]; len(b.parts[0]) == 0 {
		b.parts = b.parts[1:]
	}
	b.returned = append(b.returned, b.now())
	return n, nil
}

func (b *stoppingBody) Close() error { return nil }

// At the bounds the deployment runs with - no readIdleLimit - a write's body
// is read under an idle deadline bodyIdleLimit after its last bytes, which every read that brings
// more moves on, beneath a ceiling at the caller's write-request bound, docs.WriteRequestBound
// after the route marked its request (routeContext), which comes before bodyDrainLimit after the
// first read: a body that stops arriving is refused BODY_STALLED, and one never silent for
// bodyIdleLimit is read on to the bound and refused BODY_TOO_SLOW naming it. An idle deadline a
// minute ahead under that 45 s ceiling would leave the ceiling's instant as every deadline the
// route sets, so a stalled body and a steady one would both be cut 45 s in and refused
// BODY_TOO_SLOW, and BODY_STALLED would be unreachable at the deployed bounds.
//
// The deadlines are read where the route sets them rather than waited out: a message is served in
// process through its whole route, over a writer whose connection records every read deadline set
// on it, which each writer the route wraps it in hands on to http.ResponseController (the access
// log's, the /api/v1 Link writer's, the compression layer's and the drain's Unwrap). Its body sends
// three parts, each a moment of the body's clock (Deps.BodyDrainClock, a fake the body moves on as
// it reads) after the one before, and then fails as a connection past its deadline does. The
// ceiling is read the same way under an idle deadline set past it: readIdleLimit moves the idle
// deadline alone, so every deadline the route sets is then the ceiling's. That bound is marked on
// the wall clock (docs.WithCallerRequest), so that row records its reads on the wall clock, and the
// fake is first moved up to the wall clock's now, which keeps a minute from the first read past
// the bound.
// TestABodyThatArrivesSlowlyButSteadilyIsReadToItsEnd and
// TestARefusalOfACutBodyKeepsTheHeadersEveryAnswerCarries read and cut bodies over a socket.
func TestAtTheDeployedBoundsABodysIdleDeadlineFollowsItsBytesUnderTheWriteRequestBound(t *testing.T) {
	t.Parallel()
	bodyClock := clocktest.New(time.Now())
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{bodyDrainClock: bodyClock})
	if served.readIdleLimit != 0 {
		t.Fatalf("readIdleLimit = %s, want the deployment's zero", served.readIdleLimit)
	}
	issue := createArtifactIssue(t, handler)
	// serve posts a message whose body stops after three parts, and answers the writer the route
	// answered it through, the body's record of its reads, and when the request was sent, each on
	// clock, or on the wall clock where clock is nil.
	serve := func(t *testing.T, clock *clocktest.Fake) (*deadlineRecorder, *stoppingBody, time.Time) {
		t.Helper()
		body := &stoppingBody{parts: [][]byte{[]byte(`{"body":"`), []byte("a"), []byte("a")}, clock: clock, pause: 20 * time.Millisecond}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", body)
		request.ContentLength = 100
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		writer := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		sent := body.now()
		handler.ServeHTTP(writer, request)
		t.Logf("answered %d %s, under read deadlines set %v after the request was sent", writer.Code, strings.TrimSpace(writer.Body.String()), sinceEach(sent, writer.set))
		if len(writer.set) == 0 {
			t.Fatal("the route set no read deadline on the connection: a writer it wraps the connection's in does not hand on http.ResponseController's SetReadDeadline")
		}
		return writer, body, sent
	}
	t.Run("the idle deadline, moved on by every read that brings bytes", func(t *testing.T) {
		writer, body, sent := serve(t, bodyClock)
		if writer.Code != http.StatusServiceUnavailable || refusalCode(writer.Body.Bytes()) != apicode.BodyStalled.V1Name() || !strings.Contains(writer.Body.String(), bodyIdleLimit.String()) {
			t.Errorf("a message whose body stopped arriving was answered %d %s, want 503 %s naming its %s idle deadline", writer.Code, writer.Body.String(), apicode.BodyStalled.V1Name(), bodyIdleLimit)
		}
		if first, earliest, latest := writer.set[0], sent.Add(bodyIdleLimit), body.began[0].Add(bodyIdleLimit); first.Before(earliest) || first.After(latest) {
			t.Errorf("the first read's deadline is %s after the request was sent, want the %s idle deadline from that read: between %s and %s",
				first.Sub(sent), bodyIdleLimit, earliest.Sub(sent), latest.Sub(sent))
		}
		// One deadline as the first read begins, and one after each read that brought bytes.
		if len(writer.set) != len(body.returned)+1 {
			t.Fatalf("the route set %d read deadlines over %d reads that brought bytes, want one at the first read and one after each of those", len(writer.set), len(body.returned))
		}
		for read, at := range writer.set[1:] {
			earliest, latest := body.returned[read].Add(bodyIdleLimit), body.began[read+1].Add(bodyIdleLimit)
			if at.Before(earliest) || at.After(latest) || !at.After(writer.set[read]) {
				t.Errorf("the deadline after read %d is %s after the request was sent, want it moved on to %s after that read's bytes: between %s and %s",
					read+1, at.Sub(sent), bodyIdleLimit, earliest.Sub(sent), latest.Sub(sent))
			}
		}
	})
	t.Run("the ceiling, the caller's write-request bound, read under an idle deadline past it", func(t *testing.T) {
		served.readIdleLimit = 2 * bodyDrainLimit
		testcleanup.Add(t, func() { served.readIdleLimit = 0 })
		if now := time.Now(); now.After(bodyClock.Now()) {
			bodyClock.Set(now)
		}
		writer, body, sent := serve(t, nil)
		if answer := writer.Body.String(); writer.Code != http.StatusServiceUnavailable || refusalCode(writer.Body.Bytes()) != apicode.BodyTooSlow.V1Name() ||
			!strings.Contains(answer, "after the request arrived") || !strings.Contains(answer, docs.WriteRequestBound.String()) {
			t.Errorf("a message whose body stopped arriving under an idle deadline past the ceiling was answered %d %s, want 503 %s naming the caller's %s write-request bound",
				writer.Code, answer, apicode.BodyTooSlow.V1Name(), docs.WriteRequestBound)
		}
		// The route marks the request as it serves it (routeContext), after it was sent and before
		// the body's first read, so the bound stands docs.WriteRequestBound after a moment between
		// the two, before bodyDrainLimit after that read.
		ceiling := writer.set[0]
		if earliest, latest := sent.Add(docs.WriteRequestBound), body.began[0].Add(docs.WriteRequestBound); ceiling.Before(earliest) || ceiling.After(latest) {
			t.Errorf("the ceiling is %s after the request was sent, want the caller's write-request bound, %s after the route marked the request: between %s and %s",
				ceiling.Sub(sent), docs.WriteRequestBound, earliest.Sub(sent), latest.Sub(sent))
		}
		// Every later read finds the deadline at the ceiling already and leaves it there, so the
		// route sets it once (deadlinedBody.Read re-arms only below the ceiling).
		if len(writer.set) != 1 || len(body.began) < 2 {
			t.Errorf("the route set %d deadlines over %d reads, want the ceiling set once at the first read and held through the rest",
				len(writer.set), len(body.began))
		}
	})
}

// sinceEach is how long after since each of instants stands.
func sinceEach(since time.Time, instants []time.Time) []time.Duration {
	after := make([]time.Duration, len(instants))
	for i, at := range instants {
		after[i] = at.Sub(since)
	}
	return after
}

// A request holds a slot of the write limit while it has a transaction open
// and at no other time, so a body still arriving holds nothing: 48 signed-in callers whose bodies
// stop after the headers - the whole of the limit - leave every slot free, and a further signed-in
// write lands while they stall. A slot taken at the request's entry would let those 48 hold all 48
// slots, and every other write would be refused 503 SERVICE_BUSY until their bodies' deadlines ran
// out.
//
// Each stalled request is proved to be inside the body read, and not merely dialled, by the 100
// Continue net/http writes at the body's first read (Expect: 100-continue), and each is answered
// at its own deadline by the refusal that names it (deadlinedBody).
func TestSignedInCallersWhoseBodiesStallHoldNoWriteSlot(t *testing.T) {
	// Not parallel: a wall-clock bound, the further write landing inside the 5 s readIdleLimit
	// after the first body stalled, which a machine loaded by the package's parallel tests can miss.
	const idleLimit = 5 * time.Second
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.readIdleLimit = idleLimit
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	issue := createArtifactIssue(t, handler)
	target := "/api/v1/issues/" + issue.Key + "/messages"
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Dispatch-User", "alice")
	header.Set("Expect", "100-continue")
	stalled := make([]*heldBackBody, apiWriteLimit)
	var stalling time.Time
	for index := range stalled {
		stalled[index] = sendPartOfBody(t, server.Listener.Addr().String(), target, header, 100_000, nil)
		interim, _ := stalled[index].answer()
		if interim.StatusCode != http.StatusContinue {
			t.Fatalf("the %dth stalled write was answered %d before it sent a byte; want the 100 Continue its handler's first read writes", index, interim.StatusCode)
		}
		if index == 0 {
			stalling = time.Now()
		}
	}
	landing := time.Now()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, server.URL+target, strings.NewReader(`{"body":"the write that must still land"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	landed, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("the write made while %d bodies stalled: %v", len(stalled), err)
	}
	answer, err := io.ReadAll(landed.Body)
	if err != nil {
		t.Fatalf("read the answer's body: %v", err)
	}
	landed.Body.Close()
	t.Logf("with %d signed-in callers stalled inside their body reads, a further signed-in write was answered %d %s after %s",
		len(stalled), landed.StatusCode, answer, time.Since(landing).Round(time.Millisecond))
	if landed.StatusCode != http.StatusCreated {
		t.Fatalf("a signed-in write made while %d stalled bodies were in flight was answered %d %s, want 201", len(stalled), landed.StatusCode, answer)
	}
	if waited := time.Since(stalling); waited >= idleLimit {
		t.Fatalf("the write landed %s after the first body stalled, past the %s those bodies are cut at, so this run says nothing about what a stalled body holds", waited, idleLimit)
	}
	for index, body := range stalled {
		refused, refusal := body.answer()
		if refused.StatusCode != http.StatusServiceUnavailable || refusalCode(refusal) != apicode.BodyStalled.V1Name() {
			t.Fatalf("the %dth stalled body was answered %d %s, want 503 %s at its deadline", index, refused.StatusCode, refusal, apicode.BodyStalled.V1Name())
		}
		if !body.closedByServer() {
			t.Fatalf("the connection of the %dth stalled body was still open after its answer", index)
		}
	}
}

// stoppedBody is a connection whose read deadline has passed: every read of it fails as net's
// does.
type stoppedBody struct{}

func (stoppedBody) Read([]byte) (int, error) {
	return 0, &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}
}

func (stoppedBody) Close() error { return nil }

// A body read is bounded by two deadlines - the idle one, idleBound after the last bytes to
// arrive, and the ceiling over it, the earlier of bodyDrainLimit after the first read and the
// caller's write-request bound where the request carries one - and the refusal names the one that
// ended it, and of the ceiling which of those two it stood at, so a caller is told whether to
// resend the body or to send it faster, and what cut it. The lengths here are chosen so that each
// deadline is the first a read meets: an idle deadline short of the ceiling, and ones past it,
// which the ceiling stands in for - at the minute for a request with no bound or with one past the
// minute, and at the bound where that comes first, a bound already past at the first read
// included, which cuts that read at once however short the idle deadline. Each case's body takes
// its deadlines off a fake clock standing at the test's now, and each case reads the deadline its
// first read set on the connection (deadlineRecorder) and wants that instant exactly: the idle
// deadline or the minute past that now, or the bound where the bound cuts. A ceiling that ignored
// the bound, or took the later of the two, sets another.
func TestABodyCutByADeadlineNamesWhichOfTheTwoEndedIt(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, cut := range []struct {
		name        string
		idle, whole time.Duration
		// bound is the caller's write-request bound, the zero time for a request that carries none.
		bound time.Time
		code  apicode.Code
		// names is what the refusal's message names, and byBound whether the bound cut the body;
		// ahead is how far past the first read the deadline it set stands where the bound did not.
		names   string
		byBound bool
		ahead   time.Duration
	}{
		{name: "a body that stopped arriving meets the idle deadline", idle: time.Second, whole: bodyDrainLimit,
			code: apicode.BodyStalled, names: time.Second.String(), ahead: time.Second},
		{name: "a trickle meets the minute where the request carries no bound", idle: bodyDrainLimit + time.Second, whole: bodyDrainLimit,
			code: apicode.BodyTooSlow, names: bodyDrainLimit.String(), ahead: bodyDrainLimit},
		{name: "a trickle meets the minute before a bound past it", idle: bodyDrainLimit + time.Second, whole: bodyDrainLimit, bound: now.Add(2 * bodyDrainLimit),
			code: apicode.BodyTooSlow, names: bodyDrainLimit.String(), ahead: bodyDrainLimit},
		{name: "a trickle meets the caller's write-request bound before the minute", idle: bodyDrainLimit + time.Second, whole: bodyDrainLimit, bound: now.Add(docs.WriteRequestBound),
			code: apicode.BodyTooSlow, names: docs.WriteRequestBound.String(), byBound: true},
		{name: "a bound already past at the first read cuts it at once", idle: time.Second, whole: bodyDrainLimit, bound: now.Add(-time.Second),
			code: apicode.BodyTooSlow, names: docs.WriteRequestBound.String(), byBound: true},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			writer := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			body := &deadlinedBody{ReadCloser: stoppedBody{}, writer: writer, clock: clocktest.New(now), idle: cut.idle, whole: cut.whole, bound: cut.bound}
			if _, err := body.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("the read answered %v, want net's own deadline error", err)
			}
			refusal := body.cutBy()
			if refusal == nil {
				t.Fatal("a read the deadline ended left no refusal")
			}
			if refusal.code != cut.code || refusal.code.Status() != http.StatusServiceUnavailable {
				t.Fatalf("the refusal is %s (%q), want %s at 503", refusal.code, refusal.message, cut.code)
			}
			if !strings.Contains(refusal.message, cut.names) || strings.Contains(refusal.message, "after the request arrived") != cut.byBound {
				t.Fatalf("the refusal says %q, want it to name %s and the caller's write-request bound only where that bound cut the body (%t)", refusal.message, cut.names, cut.byBound)
			}
			if len(writer.set) != 1 {
				t.Fatalf("the read set %d deadlines, want the one its first read sets", len(writer.set))
			}
			want := now.Add(cut.ahead)
			if cut.byBound {
				want = cut.bound
			}
			if got := writer.set[0]; !got.Equal(want) {
				t.Fatalf("the first read set its deadline %s past its start, want %s", got.Sub(now), want.Sub(now))
			}
		})
	}
}

// The refusal put in place of the 400 a write's decode makes of a body a
// deadline cut (drainingWriter) keeps the headers every answer of this server carries: the nosniff,
// both Vary values and, on /api/v1, the version's own (versionHeaders). A replacement that emptied
// the whole header before it wrote would answer a caller whose body stopped arriving with neither
// the sniffing protection nor the Vary a cache between it and Dispatch needs. The body is cut for
// real: a message whose first bytes arrive and whose rest never does, over a connection of its
// own, under an idle deadline of a second.
func TestARefusalOfACutBodyKeepsTheHeadersEveryAnswerCarries(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.readIdleLimit = time.Second
	server := httptest.NewServer(servedAsV1(handler))
	testcleanup.Add(t, server.Close)
	issue := createArtifactIssue(t, handler)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Dispatch-User", "alice")
	held := sendPartOfBody(t, server.Listener.Addr().String(), "/api/v1/issues/"+issue.Key+"/messages", header, 100, []byte(`{"body":"a`))
	response, answer := held.answer()
	if response.StatusCode != http.StatusServiceUnavailable || refusalCode(answer) != apicode.BodyStalled.V1Name() {
		t.Fatalf("a message whose body stopped arriving was answered %d %s, want 503 %s", response.StatusCode, answer, apicode.BodyStalled.V1Name())
	}
	requireEveryAnswersHeaders(t, response.Header, "the 503 of a body that stopped arriving")
}

// The slot a write holds is the one its transaction takes: server.begin takes
// one for every transaction it opens, at the pool's door, and the pool gives it back as that
// transaction ends (store's trackedTx), so a
// request that opens two in turn holds one at a time and never none while one of them is open. A
// release kept in the request's context would be spent by the first transaction's commit and leave
// every later transaction of that request outside the limit - adviceReadTx on an issue create, and
// the detached deliveries a broadcast and a comment make, which keep the request's context - so
// that neither the cap of 48 API transactions nor the 16 connections kept free for the room
// workers' appends would hold.
//
// The limit's free slots are counted around each transaction. Ending one gives its slot back
// exactly once: the rollback every handler defers after a commit that landed releases nothing
// further, where a second release, with every other slot free as here, would panic, as the
// semaphore's Release of more than it holds does (store's trackedTx, writeLimiter.Take).
func TestEachTransactionOfARequestHoldsOneSlotAndGivesItBackOnce(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := t.Context()
	requireFreeWriteSlots(t, &served.writes, apiWriteLimit, "before the request has a transaction")
	for _, transaction := range []struct {
		name string
		// end is how the request ends this transaction: a commit, or the rollback a handler
		// defers after a commit that landed, which gives nothing back a second time.
		end func(tx pgx.Tx) error
	}{
		{
			name: "the request's first transaction, committed",
			end:  func(tx pgx.Tx) error { return tx.Commit(ctx) },
		},
		{
			name: "its second, committed and then rolled back",
			end: func(tx pgx.Tx) error {
				if err := tx.Commit(ctx); err != nil {
					return err
				}
				// pgx answers a rollback of a committed transaction ErrTxClosed, which every
				// handler's deferred rollback meets and ignores; what matters here is that the
				// slot is given back once.
				if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
					return err
				}
				return nil
			},
		},
	} {
		tx, err := served.begin(ctx)
		if err != nil {
			t.Fatalf("%s: %v", transaction.name, err)
		}
		requireFreeWriteSlots(t, &served.writes, apiWriteLimit-1, "while "+transaction.name+" is open")
		if err := transaction.end(tx); err != nil {
			t.Fatalf("ending %s: %v", transaction.name, err)
		}
		requireFreeWriteSlots(t, &served.writes, apiWriteLimit, "once "+transaction.name+" has ended")
	}
}

// freeWriteSlots is how many slots of the API's write limit stand free, counted by taking them
// one at a time and giving every one back, so the reading holds nothing of its own and disturbs
// no caller's slot.
func freeWriteSlots(limiter *writeLimiter) int {
	free := limiter.semaphore()
	taken := 0
	for free.TryAcquire(1) {
		taken++
	}
	free.Release(int64(taken))
	return taken
}

// requireFreeWriteSlots fails t unless want slots of limiter stand free when it is called, which
// when names (freeWriteSlots). It goes on with the test, so a later check that names the cause
// of a wrong count still runs.
func requireFreeWriteSlots(t *testing.T, limiter *writeLimiter, want int, when string) {
	t.Helper()
	if free := freeWriteSlots(limiter); free != want {
		t.Errorf("%s, the write limit has %d of its %d slots free, want %d", when, free, apiWriteLimit, want)
	}
}

// A caller whose request ends while its transaction waits for a slot of the write limit, every
// slot held, is answered the 503 SERVICE_BUSY the server's own wait bound answers, and its request
// line reads 499 where that one's reads 503: the caller gave up, and the server shed nothing.
// writeLimiter.Take joins the request's own end to the refusal, which accesslog.ClosedByClient
// reads, and the refusal it joins is still the one writeHandlerError answers. Each row is a read
// whose handler opens a transaction through server.begin, as inClosureRead does: a GET passes no
// entry probe (holdWriteLimit), so it meets the limit at its transaction alone.
//
// The caller closes its request once the handler is about to open the transaction, so the close
// lands while the transaction waits for a slot or as it starts to wait, and either way the
// semaphore's Acquire answers the request's end. The server's bound is met by the transaction's
// context, marked as begun docs.WriteWaitBound ago (docs.CallerRequestSinceForTest), so no row
// waits it out.
func TestACallerThatGivesUpWaitingForASlotIsLoggedAs499(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	const readRoute = "GET /api/v1/projects"
	var route apiRoute
	for _, row := range served.routes() {
		if row.Method+" "+row.Pattern == readRoute {
			route = row
		}
	}
	if route.Pattern == "" {
		t.Fatalf("the server serves no %s", readRoute)
	}
	slots := served.writes.semaphore()
	if !slots.TryAcquire(apiWriteLimit) {
		t.Fatalf("the test could not hold all %d slots of the write limit", apiWriteLimit)
	}
	testcleanup.Add(t, func() { slots.Release(apiWriteLimit) })
	for _, row := range []struct {
		name string
		// gaveUp is whether the caller closes its request while the transaction waits; the
		// server's bound ends the wait of a caller that does not.
		gaveUp bool
		// line is the status the request's access-log line reads.
		line int
	}{
		{name: "the caller gave up waiting", gaveUp: true, line: accesslog.StatusClientClosed},
		{name: "the server's wait bound ended the wait", line: http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			opening := make(chan struct{})
			route.Handler = func(w http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				if !row.gaveUp {
					ctx = docs.CallerRequestSinceForTest(ctx, docs.WriteWaitBound)
				}
				close(opening)
				tx, err := served.begin(ctx)
				if err != nil {
					served.writeHandlerError(w, r, err)
					return
				}
				_ = tx.Rollback(context.Background())
				w.WriteHeader(http.StatusNoContent)
			}
			handler := served.routeHandler(route)
			request, closeRequest := context.WithCancel(context.Background())
			defer closeRequest()
			response := httptest.NewRecorder()
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				read := httptest.NewRequestWithContext(request, http.MethodGet, "/api/v1/projects", nil)
				read.Header.Set("X-Dispatch-User", "alice")
				handler.ServeHTTP(response, read)
			}()
			testwait.Receive(t, "the read's handler to open its transaction", opening)
			if row.gaveUp {
				closeRequest()
			}
			testwait.Receive(t, "the answer to a read whose transaction found every slot held", answered)
			if response.Code != http.StatusServiceUnavailable || refusalCode(response.Body.Bytes()) != apicode.ServiceBusy.V1Name() {
				t.Fatalf("a read whose transaction found every slot held was answered %d %s, want 503 %s",
					response.Code, response.Body.String(), apicode.ServiceBusy.V1Name())
			}
			if lines := accessLines(t, logged); len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf(" status=%d ", row.line)) {
				t.Fatalf("request lines %q, want one with status=%d", lines, row.line)
			}
			if faults := errorLines(logged); len(faults) != 0 {
				t.Fatalf("a read refused for a full write limit wrote level=ERROR lines:\n%s", strings.Join(faults, "\n"))
			}
		})
	}
}

// refusingSignIn is a sign-in that resolves nobody, counting each lookup made of it.
type refusingSignIn struct{ lookups atomic.Int32 }

func (s *refusingSignIn) Login(*http.Request) (string, error) {
	s.lookups.Add(1)
	return "", identity.ErrNoIdentity
}

// A write's caller is resolved once a request, a caller that does not resolve among them: the
// write limit's layer, the first to resolve it, carries the resolution on the request's context,
// its refusal included (holdWriteLimit, withResolvedCaller), and every layer after it and the
// handler read that. A layer that resolved such a caller again would cost each of a flood of
// writes whose credentials do not resolve one lookup more, for no other answer: the write is
// still answered the 401 its handler's own authentication gives.
func TestAWriteWhoseCallerDoesNotResolveIsResolvedOnce(t *testing.T) {
	t.Parallel()
	signIn := &refusingSignIn{}
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{identity: signIn})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newDispatchRequest(t, http.MethodPost, "/api/v1/issues/TEST-1/messages", map[string]string{"body": "x"}, ""))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("a write whose sign-in resolves nobody was answered %d %s, want its own 401", response.Code, response.Body.String())
	}
	if lookups := signIn.lookups.Load(); lookups != 1 {
		t.Fatalf("a write whose sign-in resolves nobody looked its caller up %d times, want once", lookups)
	}
}
