package envoy

import (
	"context"
	"slices"
	"sync"
)

// SendRecorder lists the sends (Send, PublishToRole) a client given WithSendRecorder makes on a
// context that carries the recorder (RecordSendsIn), with each one's context's error. A
// test-hooked Dispatch reads it when a request's context ends (api's reportsContextEnd), so a
// process test can tell a send that outlives its request from one that ends with it.
//
// A send is listed from before its listener call until it returns. One that returns with its
// context live is dropped then, so a send that finished is never read as one its request ended.
// One whose context ended while it was in flight stays listed, with that context's error: the
// transport can act on that end and return the send before the reader looks. What is recorded is
// the context the send was given, never the call's own window (roundTrip), whose end the client
// makes itself.
type SendRecorder struct {
	mu    sync.Mutex
	sends []*recordedSend
}

// RecordedSend is one send a SendRecorder lists: the idempotency key it carries, and the error of
// the context it was made on, nil while that context is live. A request's end gives
// context.Canceled; a deadline of the send's own context gives context.DeadlineExceeded.
type RecordedSend struct {
	Key string
	Err error
}

type recordedSend struct {
	key string
	ctx context.Context
}

type sendRecorderKey struct{}

// RecordSendsIn is ctx carrying recorder. Every context made from it carries it too, a
// context.WithoutCancel of it among them, so a send its maker detached from ctx's end is listed as
// well, and reads live.
func RecordSendsIn(ctx context.Context, recorder *SendRecorder) context.Context {
	return context.WithValue(ctx, sendRecorderKey{}, recorder)
}

// Sends is what the recorder lists now, in the order the sends began. It reads each send's context
// under the lock a send's return takes, so each send it names is either still in flight or one
// whose context had ended when it returned.
func (r *SendRecorder) Sends() []RecordedSend {
	r.mu.Lock()
	defer r.mu.Unlock()
	sends := make([]RecordedSend, len(r.sends))
	for i, send := range r.sends {
		sends[i] = RecordedSend{Key: send.key, Err: send.ctx.Err()}
	}
	return sends
}

// recordSend lists a send under key in the recorder ctx carries and returns what the send calls as
// it returns. A ctx that carries none records nothing.
func recordSend(ctx context.Context, key string) (returned func()) {
	recorder, _ := ctx.Value(sendRecorderKey{}).(*SendRecorder)
	if recorder == nil {
		return func() {}
	}
	send := &recordedSend{key: key, ctx: ctx}
	recorder.mu.Lock()
	recorder.sends = append(recorder.sends, send)
	recorder.mu.Unlock()
	return func() {
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		if ctx.Err() == nil {
			recorder.sends = slices.DeleteFunc(recorder.sends, func(listed *recordedSend) bool { return listed == send })
		}
	}
}
