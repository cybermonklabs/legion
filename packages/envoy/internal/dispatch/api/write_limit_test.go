package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// send is the next part of a body that is still arriving, as a client on a slow link sends it.
func (b *heldBackBody) send(part []byte) {
	b.t.Helper()
	if _, err := b.connection.Write(part); err != nil {
		b.t.Fatalf("send %d more bytes of the body: %v", len(part), err)
	}
}

// dispatch://INFRA-179, review 6's finding 5. The server bounds what a caller's request spends
// WAITING for a slot of the write limit (docs.WriteWaitBound, measured from the request's start),
// and a slot that is free is no wait at all. With the bound wrapped around every acquire, a
// request's second transaction was refused SERVICE_BUSY once the request had been alive fifteen
// seconds, though all 48 slots stood free and nothing would have waited for anything.
//
// The request is taken past the bound by its mark rather than by the clock: its second
// transaction runs under the request's context marked as begun that long ago
// (docs.CallerRequestSinceForTest), which is what the bound is measured from.
func TestASecondTransactionTakesAFreeSlotPastTheRequestsWaitBound(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	// A live caller's request has a Done channel; a context with none reads as the server's own
	// work, which the bound leaves alone (docs.BoundWriteWait).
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
	free := served.writes.semaphore().TryAcquire(apiWriteLimit)
	if free {
		served.writes.semaphore().Release(apiWriteLimit)
	}
	second, err := served.begin(later)
	t.Logf("%s into the request, with all %d slots free=%t: the second transaction answered %v", spent, apiWriteLimit, free, err)
	if !free {
		t.Fatalf("the test wanted every one of the %d slots free before the second transaction", apiWriteLimit)
	}
	if err != nil {
		t.Fatalf("a second transaction %s into the request was refused with every slot free: %v", spent, err)
	}
	if err := second.Rollback(later); err != nil {
		t.Fatalf("roll the second transaction back: %v", err)
	}
}

// dispatch://INFRA-179, review 6's finding 6. The deadline a body is read under is an idle one:
// a body that is slow but always arriving is read to its end, however long the whole of it takes,
// while a body that stops arriving is cut. One absolute deadline at the first read cut this
// write - 41 bytes, three at a time every 150 ms, 2.0 s in all against a 1 s drain bound - and
// answered it 400 INVALID_JSON, blaming the caller's JSON for a read the server ended.
func TestABodyThatArrivesSlowlyButSteadilyIsReadToItsEnd(t *testing.T) {
	// Not parallel: a wall-clock bound, each 150 ms pause between parts held well inside the
	// drainReadLimit of a second, which a machine loaded by the package's parallel tests can miss.
	const drainLimit = time.Second
	const part, pause = 3, 150 * time.Millisecond
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.drainReadLimit = drainLimit
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	issue := createArtifactIssue(t, handler)
	body := []byte(`{"body":"` + strings.Repeat("a", 30) + `"}`)
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("X-Dispatch-User", "alice")
	started := time.Now()
	held := sendPartOfBody(t, server.Listener.Addr().String(), "/api/v1/issues/"+issue.Key+"/messages", header, len(body), body[:part])
	for sent := part; sent < len(body); sent += part {
		time.Sleep(pause)
		held.send(body[sent:min(sent+part, len(body))])
	}
	response, answer := held.answer()
	elapsed := time.Since(started)
	t.Logf("a %d-byte body sent %d bytes every %s, under a drain bound of %s, was answered %d %s after %s",
		len(body), part, pause, drainLimit, response.StatusCode, answer, elapsed.Round(time.Millisecond))
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("a body that was always arriving was answered %d %s, want 201", response.StatusCode, answer)
	}
	if elapsed < drainLimit {
		t.Fatalf("the body arrived whole in %s, inside the %s bound, so this run says nothing about a body that outlasts it", elapsed, drainLimit)
	}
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

// stoppingBody is a body whose parts arrive one a read, each a pause after the read asked for it,
// and which then fails as a connection past its read deadline does (stoppedBody). It records when
// each read began, and when each read that brought bytes returned them. The pause keeps every
// deadline a read sets apart from the one before it, however coarse the clock.
type stoppingBody struct {
	parts    [][]byte
	pause    time.Duration
	began    []time.Time
	returned []time.Time
}

func (b *stoppingBody) Read(p []byte) (int, error) {
	b.began = append(b.began, time.Now())
	if len(b.parts) == 0 {
		return stoppedBody{}.Read(p)
	}
	time.Sleep(b.pause)
	n := copy(p, b.parts[0])
	if b.parts[0] = b.parts[0][n:]; len(b.parts[0]) == 0 {
		b.parts = b.parts[1:]
	}
	b.returned = append(b.returned, time.Now())
	return n, nil
}

func (b *stoppingBody) Close() error { return nil }

// dispatch://INFRA-179, review 7. At the bounds the deployment runs with - no drainReadLimit - a
// write's body is read under an idle deadline bodyIdleLimit after its last bytes, which every read
// that brings more moves on, beneath a ceiling bodyDrainLimit after its first read: a body that
// stops arriving is refused BODY_STALLED, and one never silent for bodyIdleLimit is read on to
// the ceiling, past docs.WriteRequestBound's 45 s. With the idle deadline a minute ahead under a
// 45 s ceiling, every rearm set the ceiling's instant, so a stalled body and a steady one were
// both cut 45 s in and refused BODY_TOO_SLOW, and BODY_STALLED was unreachable at the deployed
// bounds.
//
// The deadlines are read where the route sets them rather than waited out: a message is served in
// process through its whole route, over a writer whose connection records every read deadline set
// on it, which each writer the route wraps it in hands on to http.ResponseController (the access
// log's, the /api/v1 Link writer's, the compression layer's and the drain's Unwrap). Its body sends
// three parts a moment apart and then fails as a connection past its deadline does. The ceiling is
// read the same way under an idle deadline set past it: drainReadLimit moves the idle deadline
// alone, so every deadline the route sets is then the ceiling's.
// TestABodyThatArrivesSlowlyButSteadilyIsReadToItsEnd and
// TestARefusalOfACutBodyKeepsTheHeadersEveryAnswerCarries read and cut bodies over a socket.
func TestAtTheDeployedBoundsABodysIdleDeadlineFollowsItsBytesUnderAMinutesCeiling(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	if served.drainReadLimit != 0 {
		t.Fatalf("drainReadLimit = %s, want the deployment's zero", served.drainReadLimit)
	}
	issue := createArtifactIssue(t, handler)
	// serve posts a message whose body stops after three parts, and answers the writer the route
	// answered it through, the body's record of its reads, and when the request was sent.
	serve := func(t *testing.T) (*deadlineRecorder, *stoppingBody, time.Time) {
		t.Helper()
		body := &stoppingBody{parts: [][]byte{[]byte(`{"body":"`), []byte("a"), []byte("a")}, pause: 20 * time.Millisecond}
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", body)
		request.ContentLength = 100
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		writer := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		sent := time.Now()
		handler.ServeHTTP(writer, request)
		t.Logf("answered %d %s, under read deadlines set %v after the request was sent", writer.Code, strings.TrimSpace(writer.Body.String()), sinceEach(sent, writer.set))
		if len(writer.set) == 0 {
			t.Fatal("the route set no read deadline on the connection: a writer it wraps the connection's in does not hand on http.ResponseController's SetReadDeadline")
		}
		return writer, body, sent
	}
	t.Run("the idle deadline, moved on by every read that brings bytes", func(t *testing.T) {
		writer, body, sent := serve(t)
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
	t.Run("the ceiling, read under an idle deadline past it", func(t *testing.T) {
		served.drainReadLimit = 2 * bodyDrainLimit
		t.Cleanup(func() { served.drainReadLimit = 0 })
		writer, body, sent := serve(t)
		if writer.Code != http.StatusServiceUnavailable || refusalCode(writer.Body.Bytes()) != apicode.BodyTooSlow.V1Name() || !strings.Contains(writer.Body.String(), bodyDrainLimit.String()) {
			t.Errorf("a message whose body stopped arriving under an idle deadline past the ceiling was answered %d %s, want 503 %s naming the %s ceiling", writer.Code, writer.Body.String(), apicode.BodyTooSlow.V1Name(), bodyDrainLimit)
		}
		ceiling := writer.set[0]
		if earliest, latest := sent.Add(bodyDrainLimit), body.began[0].Add(bodyDrainLimit); ceiling.Before(earliest) || ceiling.After(latest) {
			t.Errorf("the ceiling is %s after the request was sent, want %s from the first read: between %s and %s",
				ceiling.Sub(sent), bodyDrainLimit, earliest.Sub(sent), latest.Sub(sent))
		}
		for read, at := range writer.set[1:] {
			if !at.Equal(ceiling) {
				t.Errorf("the deadline after read %d is %s after the request was sent, want it held at the ceiling, %s", read+1, at.Sub(sent), ceiling.Sub(sent))
			}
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

// dispatch://INFRA-179, review 6's finding 7. A request holds a slot of the write limit while it
// has a transaction open and at no other time, so a body still arriving holds nothing: 48
// signed-in callers whose bodies stop after the headers - the whole of the limit - leave every
// slot free, and a further signed-in write lands while they stall. Taken at the request's entry
// instead, those 48 held all 48 slots and every other write was refused 503 SERVICE_BUSY until
// their bodies' deadlines ran out.
//
// Each stalled request is proved to be inside the body read, and not merely dialled, by the 100
// Continue net/http writes at the body's first read (Expect: 100-continue), and each is answered
// at its own deadline by the refusal that names it (deadlinedBody).
func TestSignedInCallersWhoseBodiesStallHoldNoWriteSlot(t *testing.T) {
	// Not parallel: a wall-clock bound, the further write landing inside the 5 s drainReadLimit
	// after the first body stalled, which a machine loaded by the package's parallel tests can miss.
	const drainLimit = 5 * time.Second
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.drainReadLimit = drainLimit
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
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
	if waited := time.Since(stalling); waited >= drainLimit {
		t.Fatalf("the write landed %s after the first body stalled, past the %s those bodies are cut at, so this run says nothing about what a stalled body holds", waited, drainLimit)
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
// arrive, and the ceiling over it, bodyDrainLimit after the first read - and the refusal names the
// one that ended it, so a caller is told whether to resend the body or to send it faster. The
// lengths here are chosen so that each deadline is the first a read meets: an idle deadline short
// of the ceiling, and one past it, which the ceiling stands in for.
func TestABodyCutByADeadlineNamesWhichOfTheTwoEndedIt(t *testing.T) {
	t.Parallel()
	for _, cut := range []struct {
		name        string
		idle, whole time.Duration
		code        apicode.Code
	}{
		{name: "a body that stopped arriving meets the idle deadline", idle: time.Second, whole: bodyDrainLimit, code: apicode.BodyStalled},
		{name: "a trickle meets the ceiling", idle: bodyDrainLimit + time.Second, whole: bodyDrainLimit, code: apicode.BodyTooSlow},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			body := &deadlinedBody{ReadCloser: stoppedBody{}, writer: httptest.NewRecorder(), idle: cut.idle, whole: cut.whole}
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
		})
	}
}

// dispatch://INFRA-179. The refusal put in place of the 400 a write's decode makes of a body a
// deadline cut (drainingWriter) keeps the headers every answer of this server carries: the nosniff,
// both Vary values and, on /api/v1, the version's own (versionHeaders). A replacement that emptied
// the whole header before it wrote answered a caller whose body stopped arriving with neither the
// sniffing protection nor the Vary a cache between it and Dispatch needs. The body is cut for
// real: a message whose first bytes arrive and whose rest never does, over a connection of its
// own, under a drain bound of a second.
func TestARefusalOfACutBodyKeepsTheHeadersEveryAnswerCarries(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.drainReadLimit = time.Second
	server := httptest.NewServer(servedAsV1(handler))
	t.Cleanup(server.Close)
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

// dispatch://INFRA-179, review 5820480859's finding 11. The slot a write holds is the one its
// transaction takes: server.begin takes one for every transaction it opens, and limitedTx gives
// it back as that transaction ends, so a request that opens two in turn holds one at a time and
// never none while one of them is open. A release kept in the request's context, which the first
// transaction's commit spent, left every later transaction of that request outside the limit -
// adviceReadTx on an issue create, and the detached deliveries a broadcast and a comment make,
// which keep the request's context - so that neither the cap of 48 API transactions nor the 16
// connections kept free for the room workers' appends held.
//
// The limit's free slots are counted around each transaction. Ending one gives its slot back
// exactly once: the rollback every handler defers after a commit that landed releases nothing
// further, where a second release would take the limit past its own size (limitedTx,
// writeLimiter.take).
func TestEachTransactionOfARequestHoldsOneSlotAndGivesItBackOnce(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := t.Context()
	if free := freeWriteSlots(t, &served.writes); free != apiWriteLimit {
		t.Fatalf("the limit has %d of its %d slots free before the request has a transaction, want all of them", free, apiWriteLimit)
	}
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
		if free := freeWriteSlots(t, &served.writes); free != apiWriteLimit-1 {
			t.Fatalf("%s holds %d of the %d slots while it is open, want exactly one",
				transaction.name, apiWriteLimit-free, apiWriteLimit)
		}
		if err := transaction.end(tx); err != nil {
			t.Fatalf("ending %s: %v", transaction.name, err)
		}
		if free := freeWriteSlots(t, &served.writes); free != apiWriteLimit {
			t.Fatalf("once %s has ended the limit has %d of its %d slots free, want all of them",
				transaction.name, free, apiWriteLimit)
		}
	}
}

// freeWriteSlots is how many slots of the API's write limit stand free, counted by taking them
// one at a time and giving every one back, so the reading holds nothing of its own and disturbs
// no caller's slot.
func freeWriteSlots(t *testing.T, limiter *writeLimiter) int {
	t.Helper()
	free := limiter.semaphore()
	taken := 0
	for free.TryAcquire(1) {
		taken++
		if taken > apiWriteLimit {
			free.Release(int64(taken))
			t.Fatalf("the limit gave out %d slots, past the %d it holds", taken, apiWriteLimit)
		}
	}
	free.Release(int64(taken))
	return taken
}
