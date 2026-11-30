package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// With every slot of the write limit held, three callers meet it three
// ways. A write whose caller does not resolve takes nothing and is answered its own 401
// (holdWriteLimit). A transaction of a caller's request waits for a slot only while the request
// is inside docs.WriteWaitBound from its start, and is then refused 503 SERVICE_BUSY
// (writeLimiter.take), so the caller has its patience left for the retry rather than being left
// waiting until its client gives up. Work of the server's own that a request hands on takes the
// caller's mark off where it starts (store.WithoutCallerWriteDeadline) and waits on its own
// context alone, so it takes the first slot given back however far past the bound its request is.
//
// The request is taken near the bound by its mark (docs.CallerRequestSinceForTest), so the test
// waits a fraction of a second rather than the bound's fifteen.
func TestATransactionThatFindsEverySlotHeldIsRefusedAtTheRequestsWaitBound(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	slots := served.writes.semaphore()
	if !slots.TryAcquire(apiWriteLimit) {
		t.Fatalf("the test could not hold all %d slots of the write limit", apiWriteLimit)
	}
	held := int64(apiWriteLimit)
	t.Cleanup(func() { slots.Release(held) })

	// A write whose caller does not resolve is probed against nothing (holdWriteLimit): with every
	// slot held it is answered its own 401, which tells its caller to sign in, and not the 503 that
	// tells it to retry the same call.
	for _, caller := range []struct{ name, authorization string }{
		{"a write that names no caller", ""},
		{"a write whose bearer resolves to nobody", "Bearer no-such-token"},
	} {
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/TEST-1/messages", map[string]string{"body": "x"}, "")
		if caller.authorization != "" {
			request.Header.Set("Authorization", caller.authorization)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s, with every slot held, was answered %d %s, want its own 401", caller.name, response.Code, response.Body.String())
		}
	}

	// The caller's own context stays live until the test ends, so only the server's bound can end
	// the wait: a wait that bound does not end gives no answer, and the test fails at its deadline.
	request, cancel := context.WithCancel(context.Background())
	defer cancel()
	const left = 300 * time.Millisecond
	marked := time.Now()
	caller := docs.CallerRequestSinceForTest(request, docs.WriteWaitBound-left)
	type opened struct {
		tx  pgx.Tx
		err error
	}
	answered := make(chan opened, 1)
	go func() {
		tx, err := served.begin(caller)
		answered <- opened{tx, err}
	}()
	answer := testwait.Receive(t, "the answer to a caller's transaction that found every slot held", answered)
	refused := time.Now()
	t.Logf("with every slot held and %s of the request's wait bound left, the transaction was answered %v %s after the mark",
		left, answer.err, refused.Sub(marked).Round(time.Millisecond))
	if answer.err == nil {
		_ = answer.tx.Rollback(context.Background())
		t.Fatalf("a transaction was opened with every one of the %d slots held", apiWriteLimit)
	}
	if !errors.Is(answer.err, errWriteLimitFull) {
		t.Fatalf("the transaction that found every slot held was refused %v, want %v", answer.err, errWriteLimitFull)
	}
	if request.Err() != nil {
		t.Fatalf("the caller's request ended (%v): the refusal must be the server's bound", request.Err())
	}
	// The bound falls no earlier than left after the mark, so a refusal before then did not wait.
	if refused.Before(marked.Add(left)) {
		t.Fatalf("the transaction was refused %s after the mark, before the %s its request's wait bound had left: it did not wait for a slot",
			refused.Sub(marked), left)
	}

	// The server's own work, handed on by a request already past the bound, waits for a slot, and
	// takes the first one given back.
	detached := store.WithoutCallerWriteDeadline(context.WithoutCancel(docs.CallerRequestSinceForTest(request, docs.WriteWaitBound+time.Second)))
	own := make(chan error, 1)
	go func() {
		tx, err := served.begin(detached)
		if err == nil {
			err = tx.Rollback(context.Background())
		}
		own <- err
	}()
	// Nothing can answer it while every slot is held; a refusal that comes before the slot is given
	// back fails here, and one that comes later fails below.
	select {
	case err := <-own:
		t.Fatalf("the detached continuation did not wait for a slot: it was answered %v with every slot held", err)
	case <-time.After(left):
	}
	slots.Release(1)
	held--
	if err := testwait.Receive(t, "the detached continuation's transaction once a slot is given back", own); err != nil {
		t.Fatalf("the detached continuation, given a slot, was answered %v", err)
	}
}
