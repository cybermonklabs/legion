package draftstream_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

// read is one reading of a run: its draft and whether it is done.
type read struct {
	draft string
	done  bool
}

// served is a stream Serve answers on a test server of its own: Source answers reads in turn, and
// the last of them from then on; every poll of the fake ends as it is armed. served answers the
// frames the stream sent, each `<event> <data>`, and whether Serve returned.
func served(t *testing.T, bound time.Duration, reads ...read) ([]string, <-chan struct{}) {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	var (
		mu   sync.Mutex
		next int
	)
	returned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		draftstream.Serve(w, r, draftstream.Options{Poll: 200 * time.Millisecond, Bound: bound, Clock: fake},
			func(context.Context) (json.RawMessage, bool, error) {
				mu.Lock()
				defer mu.Unlock()
				r := reads[min(next, len(reads)-1)]
				next++
				return json.RawMessage(r.draft), r.done, nil
			})
	}))
	t.Cleanup(server.Close)
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type %q, want text/event-stream", got)
	}
	return frames(t, response), returned
}

// frames are the event stream's frames to its end, each `<event> <data>`.
func frames(t *testing.T, response *http.Response) []string {
	t.Helper()
	var (
		got   []string
		event string
	)
	scanner := bufio.NewScanner(response.Body)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			got = append(got, event+" "+strings.TrimPrefix(line, "data: "))
		}
	}
	return got
}

// Serve sends the whole draft so far each time it changes, and not again while it stays the same;
// a draft that goes back to null, as a new try's does, is sent too.
func TestServeSendsTheWholeDraftEachTimeItChanges(t *testing.T) {
	t.Parallel()
	got, _ := served(t, time.Minute,
		read{draft: `null`}, read{draft: `{"body":"Ship"}`}, read{draft: `{"body":"Ship"}`},
		read{draft: `{"body":"Ship it"}`}, read{draft: `null`}, read{draft: `{"body":"Hold"}`}, read{draft: `null`, done: true})
	want := []string{`draft {"body":"Ship"}`, `draft {"body":"Ship it"}`, `draft null`, `draft {"body":"Hold"}`, `end {}`}
	if !slices.Equal(got, want) {
		t.Errorf("the frames = %q, want %q", got, want)
	}
}

// A run that is already done answers one end frame, and nothing after it.
func TestServeEndsWithOneEndFrame(t *testing.T) {
	t.Parallel()
	got, returned := served(t, time.Minute, read{draft: `null`, done: true})
	if want := []string{`end {}`}; !slices.Equal(got, want) {
		t.Errorf("the frames = %q, want %q", got, want)
	}
	testwait.Receive(t, "Serve's return", returned)
}

// A run that ends with its draft cleared, or with any draft, sends no draft frame as it ends: the
// reader keeps the last draft it got until it reads the run's final state.
func TestServeSendsNoDraftOnceTheRunIsDone(t *testing.T) {
	t.Parallel()
	for _, last := range []string{`null`, `{"body":"Hold"}`} {
		got, _ := served(t, time.Minute, read{draft: `{"body":"Ship"}`}, read{draft: last, done: true})
		if want := []string{`draft {"body":"Ship"}`, `end {}`}; !slices.Equal(got, want) {
			t.Errorf("a run done with draft %s: the frames = %q, want %q", last, got, want)
		}
	}
}

// A run that never ends ends its stream at the stream's bound, with one end frame after the drafts,
// also where its draft changes at every read.
func TestServeEndsAtItsBound(t *testing.T) {
	t.Parallel()
	got, _ := served(t, time.Second, read{draft: `{"body":"Ship"}`})
	if want := []string{`draft {"body":"Ship"}`, `end {}`}; !slices.Equal(got, want) {
		t.Errorf("the frames = %q, want %q", got, want)
	}
	got, _ = served(t, 400*time.Millisecond, read{draft: `{"body":"Ship"}`}, read{draft: `{"body":"Ship it"}`}, read{draft: `{"body":"Hold"}`}, read{draft: `{"body":"Hold it"}`})
	if want := []string{`draft {"body":"Ship"}`, `draft {"body":"Ship it"}`, `end {}`}; !slices.Equal(got, want) {
		t.Errorf("a draft that changes at every read: the frames = %q, want %q", got, want)
	}
}

type heldReader struct {
	*httptest.ResponseRecorder
	atHeader bool
	hold     func()
}

func (r heldReader) Write(p []byte) (int, error) {
	if !r.atHeader {
		defer r.hold()
	}
	return r.ResponseRecorder.Write(p)
}

func (r heldReader) Flush() {
	if r.atHeader {
		r.hold()
	}
}

type unwrapOnly struct{ http.ResponseWriter }

func (w unwrapOnly) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// A client that holds the stream gets no frame that no read permitted. The first flush sends the
// header, which waits for the rest of the request's body, so it comes before the first read. A
// client that takes a draft past the stream's bound gets the end from a read of its own: one that
// fails sends none.
//
// Controls: a stream that flushes its header with its first frame sends the draft that was read
// before the wait, as does one that finds no Flush on a writer that has Unwrap alone, which a
// request that asks for a websocket's upgrade gets; and one that sends the end of the bound with the
// draft of the same read sends it here.
func TestServeSendsNothingThatNoReadPermitted(t *testing.T) {
	t.Parallel()
	const draft, end = "event: draft\ndata: {\"body\":\"Ship\"}\n\n", "event: end\ndata: {}\n\n"
	for _, row := range []struct {
		name        string
		holdsHeader bool
		unwraps     bool
		ends        bool
		reads       int
		want        string
	}{
		{name: "the sign-in ends while the client holds the header", holdsHeader: true, ends: true, reads: 1, want: ""},
		{name: "the sign-in ends while the client holds the header, sent through a writer that has Unwrap alone", holdsHeader: true, unwraps: true, ends: true, reads: 1, want: ""},
		{name: "the sign-in ends while the client takes a draft past the bound", ends: true, reads: 2, want: draft},
		{name: "the client takes a draft past the bound and is still signed in", reads: 2, want: draft + end},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
			fake.MoveAtEachArm(t)
			ended := false
			hold := sync.OnceFunc(func() { ended = row.ends; fake.Advance(time.Minute) })
			client := heldReader{httptest.NewRecorder(), row.holdsHeader, hold}
			var writer http.ResponseWriter = client
			if row.unwraps {
				writer = unwrapOnly{client}
			}
			reads := 0
			draftstream.Serve(writer, httptest.NewRequest(http.MethodGet, "/", nil), draftstream.Options{Poll: 200 * time.Millisecond, Bound: time.Minute, Clock: fake},
				func(context.Context) (json.RawMessage, bool, error) {
					reads++
					if ended {
						return nil, false, errors.New("the reader's sign-in has ended")
					}
					return json.RawMessage(`{"body":"Ship"}`), false, nil
				})
			if got := client.Body.String(); got != row.want || reads != row.reads {
				t.Errorf("the stream read its run %d times and sent %q, want %d and %q", reads, got, row.reads, row.want)
			}
		})
	}
}

// A reader that goes ends Serve, which reads the run no more.
func TestServeEndsWhenTheReaderGoes(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	returned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		draftstream.Serve(w, r, draftstream.Options{Poll: 200 * time.Millisecond, Bound: time.Minute, Clock: fake},
			func(context.Context) (json.RawMessage, bool, error) {
				return json.RawMessage(`{"body":"Ship"}`), false, nil
			})
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil || line != "event: draft\n" {
		t.Fatalf("the first line = %q, %v, want the draft's event", line, err)
	}
	fake.AwaitArmed(t, "Serve's poll", 1)
	cancel()
	response.Body.Close()
	testwait.Receive(t, "Serve's return once the reader went", returned)
}
