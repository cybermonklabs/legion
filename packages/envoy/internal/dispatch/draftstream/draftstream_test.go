package draftstream_test

import (
	"bufio"
	"context"
	"encoding/json"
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

type read struct {
	draft string
	done  bool
}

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

// A run that never ends ends its stream at the stream's bound, with one end frame.
func TestServeEndsAtItsBound(t *testing.T) {
	t.Parallel()
	got, _ := served(t, time.Second, read{draft: `{"body":"Ship"}`})
	if want := []string{`draft {"body":"Ship"}`, `end {}`}; !slices.Equal(got, want) {
		t.Errorf("the frames = %q, want %q", got, want)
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

// TestTheStreamAnswersBeforeItsFirstWords holds every read back, so the run has written nothing,
// and reads that the response's head has arrived all the same.
func TestTheStreamAnswersBeforeItsFirstWords(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
	held := make(chan struct{})
	reading := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		draftstream.Serve(w, r, draftstream.Options{Poll: time.Second, Bound: time.Minute, Clock: fake},
			func(ctx context.Context) (json.RawMessage, bool, error) {
				once.Do(func() { close(reading) })
				select {
				case <-held:
				case <-ctx.Done():
				}
				return nil, true, ctx.Err()
			})
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(held) })
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	<-reading
	if response.StatusCode != http.StatusOK {
		t.Errorf("status %d, want %d", response.StatusCode, http.StatusOK)
	}
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type %q, want text/event-stream", got)
	}
}
