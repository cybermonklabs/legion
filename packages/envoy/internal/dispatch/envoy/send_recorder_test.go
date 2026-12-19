package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// detachedTransport sends each request on a context its caller's end does not reach, so a send
// stays in flight after its context ends, until the listener answers.
type detachedTransport struct{ http.RoundTripper }

func (d detachedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return d.RoundTripper.RoundTrip(request.WithContext(context.WithoutCancel(request.Context())))
}

// A client given WithSendRecorder lists each send it makes on a context that carries a
// SendRecorder, with that context's error. Once a context that stands for a hook's child of a
// request's context is cancelled, a send made on a descendant of it reads context.Canceled while
// it is still in flight, and goes on reading so once it has returned, as does a send the cancel
// itself returned; a send made on context.WithoutCancel of it reads live, and once it has
// returned live it is no longer listed. A send whose own deadline ended it reads that deadline's
// error, not the cancel's. A client without the option lists none of its sends.
func TestASendRecorderListsEachSendInFlightWithItsContextsError(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	reached := make(chan string, 4)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var send listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
			t.Errorf("decode the send: %v", err)
		}
		reached <- send.IdempotencyKey
		select {
		case <-release:
			_, _ = w.Write([]byte(`{"event_id":"e1","recipient":"s1"}`))
		case <-r.Context().Done():
		}
	}))
	defer listener.Close()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	recorder := new(SendRecorder)
	hooked, cancelHooked := context.WithCancel(RecordSendsIn(context.Background(), recorder))
	defer cancelHooked()
	descendant, endDescendant := context.WithCancel(hooked)
	defer endDescendant()
	atGiveUp := WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t)))
	recording := New(listener.URL, WithSendRecorder(), atGiveUp, sendIdentity(t))
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	holding := New(listener.URL, WithSendRecorder(), atGiveUp, sendIdentity(t),
		WithHTTPClient(&http.Client{Transport: detachedTransport{transport}}))
	send := func(client *Client, ctx context.Context, key string) <-chan error {
		answered := make(chan error, 1)
		go func() {
			_, err := client.Send(ctx, SendInput{TargetSession: "s1", Message: "held", IdempotencyKey: key})
			answered <- err
		}()
		return answered
	}
	pastDeadline, endPastDeadline := context.WithDeadline(hooked, time.Now().Add(-time.Second))
	defer endPastDeadline()
	testwait.Receive(t, "the send past its own deadline to return", send(recording, pastDeadline, "own-deadline:steer"))
	inFlight := send(holding, descendant, "in-flight:steer")
	returned := send(recording, descendant, "returned:steer")
	live := send(recording, context.WithoutCancel(hooked), "live:steer")
	unrecorded := send(New(listener.URL, atGiveUp, sendIdentity(t)), descendant, "unrecorded:steer")
	for range 4 {
		testwait.Receive(t, "a send to reach the listener", reached)
	}

	cancelHooked()
	for what, answered := range map[string]<-chan error{"the recorded send": returned, "the unrecorded send": unrecorded} {
		if err := testwait.Receive(t, what+" on the cancelled context to return", answered); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s on a descendant of the cancelled context returned %v, want the cancel's error", what, err)
		}
	}
	byKey := func(a, b RecordedSend) int { return strings.Compare(a.Key, b.Key) }
	equal := func(a, b RecordedSend) bool { return a.Key == b.Key && a.Err == b.Err }
	want := []RecordedSend{
		{Key: "in-flight:steer", Err: context.Canceled},
		{Key: "live:steer"},
		{Key: "own-deadline:steer", Err: context.DeadlineExceeded},
		{Key: "returned:steer", Err: context.Canceled},
	}
	if listed := slices.SortedFunc(slices.Values(recorder.Sends()), byKey); !slices.EqualFunc(listed, want, equal) {
		t.Fatalf("with the hooked context cancelled, the recorder lists %+v, want %+v", listed, want)
	}

	released = true
	close(release)
	for what, answered := range map[string]<-chan error{"the send held in flight": inFlight, "the live send": live} {
		if err := testwait.Receive(t, what+" to be answered", answered); err != nil {
			t.Fatalf("%s returned %v, want its answer", what, err)
		}
	}
	want = slices.DeleteFunc(want, func(send RecordedSend) bool { return send.Key == "live:steer" })
	if listed := slices.SortedFunc(slices.Values(recorder.Sends()), byKey); !slices.EqualFunc(listed, want, equal) {
		t.Fatalf("with the held sends answered, the recorder lists %+v, want %+v", listed, want)
	}
}
