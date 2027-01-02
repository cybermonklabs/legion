package envoy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const uncheckedIdentityAnswer = `{"code":"identity_unchecked","error":"this identity token could not be checked; try again in a minute"}`

type uncheckedListener struct {
	unchecked  int
	body       string
	retryAfter string

	mu        sync.Mutex
	presented []string
	at        []time.Time
}

func (l *uncheckedListener) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	l.presented = append(l.presented, r.Header.Get("Authorization"))
	l.at = append(l.at, time.Now())
	tries := len(l.presented)
	l.mu.Unlock()
	if tries <= l.unchecked {
		retryAfter := l.retryAfter
		if retryAfter == "" {
			retryAfter = "1"
		}
		w.Header().Set("Retry-After", retryAfter)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(l.body))
		return
	}
	_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1","state":"connected"}`))
}

func (l *uncheckedListener) tries() ([]string, []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.presented...), append([]time.Time(nil), l.at...)
}

func TestACallTheListenerCouldNotCheckIsMadeAgainAfterItsRetryAfter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener-account-token")
	identity := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour))
	writeAccountToken(t, path, identity)
	send := func(t *testing.T, stand *uncheckedListener, window time.Duration) (SendResult, time.Duration, error) {
		t.Helper()
		listener := httptest.NewServer(http.HandlerFunc(stand.serve))
		t.Cleanup(listener.Close)
		client := New(listener.URL, WithAccountTokenFile(path), WithToken("shared"), WithTimeout(window),
			withLogger(slog.New(slog.DiscardHandler)))
		began := time.Now()
		result, err := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "example-role", ControllerDelivery: testDeliberateDelivery})
		return result, time.Since(began), err
	}
	onTheIdentity := func(t *testing.T, presented []string) {
		t.Helper()
		for i, authorization := range presented {
			if authorization != "Bearer "+identity {
				t.Fatalf("try %d presented %q, want every try on Dispatch's identity token and none on the shared token", i+1, authorization)
			}
		}
	}

	t.Run("answered twice then taken: delivered after two waits", func(t *testing.T) {
		stand := &uncheckedListener{unchecked: 2, body: uncheckedIdentityAnswer}
		result, took, err := send(t, stand, CallWindow)
		presented, at := stand.tries()
		t.Logf("the send ended %s after it began, on try %d", took.Round(time.Millisecond), len(presented))
		if err != nil || result.EnvelopeID != "envelope-1" {
			t.Fatalf("the send = %+v, %v after %d tries in %s; want it delivered once the listener checked the token", result, err, len(presented), took)
		}
		if len(presented) != 3 {
			t.Fatalf("the listener was tried %d times, want 3: two answered 503 and the third taken", len(presented))
		}
		onTheIdentity(t, presented)
		for i := 1; i < len(at); i++ {
			if gap := at[i].Sub(at[i-1]); gap < time.Second {
				t.Fatalf("try %d came %s after the 503 before it, want at least its Retry-After of 1s", i+1, gap)
			}
		}
		if took >= CallWindow {
			t.Fatalf("the send took %s, want it inside the client's window of %s", took, CallWindow)
		}
	})

	t.Run("answered so throughout: the call ends inside its window with the 503", func(t *testing.T) {
		const window = 3 * time.Second
		stand := &uncheckedListener{unchecked: 1 << 30, body: uncheckedIdentityAnswer}
		_, took, err := send(t, stand, window)
		presented, _ := stand.tries()
		if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrUnreachable) {
			t.Fatalf("a send the listener never checked = %v after %d tries, want ErrUnavailable and ErrUnreachable", err, len(presented))
		}
		if len(presented) < 2 || took >= window {
			t.Fatalf("the listener was tried %d times in %s, want at least twice inside the window of %s", len(presented), took, window)
		}
		onTheIdentity(t, presented)
	})

	t.Run("a 503 without the code is answered after one try", func(t *testing.T) {
		stand := &uncheckedListener{unchecked: 1, body: `{"error":"envoy: the message bus did not answer"}`}
		_, _, err := send(t, stand, CallWindow)
		if presented, _ := stand.tries(); len(presented) != 1 || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("a send a route answered 503 = %v after %d tries, want ErrUnavailable after one", err, len(presented))
		}
	})
}

// TestACallWhoseCallerLeavesBetweenItsTriesWarnsOfNothing ends the caller while its call waits for the next try, and
// while it waits for the token. A list says that its caller left. A send never reads as one that may have landed.
func TestACallWhoseCallerLeavesBetweenItsTriesWarnsOfNothing(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc((&uncheckedListener{unchecked: 1 << 30, body: uncheckedIdentityAnswer}).serve))
	t.Cleanup(listener.Close)
	minting, release := make(chan struct{}, 8), make(chan struct{})
	metadata := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		minting <- struct{}{}
		<-release
	}))
	t.Cleanup(metadata.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
	path, _ := identityTokenFile(t)
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, wait := range []struct {
		name     string
		identity Option
		reached  func(*testing.T, *clocktest.Fake)
	}{
		{"the pause after an unchecked identity", WithAccountTokenFile(path), func(t *testing.T, fake *clocktest.Fake) {
			t.Helper()
			fake.AwaitArmedAt(t, "the pause before the next try", start.Add(time.Second))
		}},
		{"the wait for the Google identity token", WithGoogleIdentity("envoy-listener"), func(t *testing.T, _ *clocktest.Fake) {
			t.Helper()
			testwait.Receive(t, "the mint to reach the metadata server", minting)
		}},
	} {
		for _, call := range []struct {
			name string
			list bool
			make func(context.Context, *Client) error
		}{
			{"the list of agents", true, func(ctx context.Context, client *Client) error {
				_, err := client.Sessions(ctx)
				return err
			}},
			{"the list of subscribers", true, func(ctx context.Context, client *Client) error {
				_, err := client.ListInterests(ctx, "")
				return err
			}},
			{"a send", false, func(ctx context.Context, client *Client) error {
				_, err := client.Send(ctx, SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "example-role", ControllerDelivery: testDeliberateDelivery})
				return err
			}},
		} {
			t.Run(call.name+", "+wait.name, func(t *testing.T) {
				fake := clocktest.New(start)
				var logs logtest.Buffer
				client := New(listener.URL, wait.identity, WithToken("shared"), WithClock(fake), withLogger(slog.New(slog.NewTextHandler(&logs, nil))))
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				ended := make(chan error, 1)
				go func() { ended <- call.make(ctx, client) }()
				wait.reached(t, fake)
				leave()
				err := testwait.Receive(t, "the call to end", ended)
				if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrReceiptTimeout) {
					t.Errorf("the call ends with %v, want ErrUnavailable and no ErrReceiptTimeout", err)
				}
				if call.list && !errors.Is(err, context.Canceled) {
					t.Errorf("the list ends with %v, want it to say that its caller left", err)
				}
				if logs.String() != "" {
					t.Errorf("the caller's leaving was logged:\n%s", logs.String())
				}
			})
		}
	}
}

func TestARetryAfterTooLongForTheWindowEndsTheCallAfterOneTry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener-account-token")
	writeAccountToken(t, path, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
	const window = 3 * time.Second
	for _, retryAfter := range []string{"9300000000", "9223372036"} {
		t.Run("Retry-After: "+retryAfter, func(t *testing.T) {
			stand := &uncheckedListener{unchecked: 1 << 30, body: uncheckedIdentityAnswer, retryAfter: retryAfter}
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				testwait.Span(t, time.Second, "each answer takes time of the call's window, so a client that tries again until the window's end is seen in the time the call took")
				stand.serve(w, r)
			}))
			t.Cleanup(listener.Close)
			client := New(listener.URL, WithAccountTokenFile(path), WithToken("shared"), WithTimeout(window),
				withLogger(slog.New(slog.DiscardHandler)))
			ctx, cancel := context.WithTimeout(context.Background(), 2*window)
			defer cancel()
			began := time.Now()
			_, err := client.Send(ctx, SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "example-role", ControllerDelivery: testDeliberateDelivery})
			took := time.Since(began)
			presented, _ := stand.tries()
			if len(presented) != 1 || !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrUnreachable) || took >= window {
				t.Fatalf("a send answered 503 with Retry-After: %s = %v after %d tries in %s, want ErrUnavailable and ErrUnreachable after one try, inside the window of %s",
					retryAfter, err, len(presented), took, window)
			}
		})
	}
}

func TestA503WhoseBodyReadFailsAsksForNoRetryAndKeepsTheError(t *testing.T) {
	for _, row := range []struct{ name, read string }{
		{"cut short", `{"code":"identity_un`},
		{"the whole answer, then the failure", uncheckedIdentityAnswer},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Retry-After": {"1"}},
				Body:       io.NopCloser(io.MultiReader(strings.NewReader(row.read), iotest.ErrReader(io.ErrUnexpectedEOF))),
			}
			if wait, unchecked := identityUnchecked(response, nil); unchecked || wait != 0 {
				t.Fatalf("identityUnchecked = %s, %v, want 0, false: a body that could not be read asks for no retry", wait, unchecked)
			}
			read, err := io.ReadAll(response.Body)
			if string(read) != row.read || !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("the body put back reads %q, %v, want %q and then %v", read, err, row.read, io.ErrUnexpectedEOF)
			}
		})
	}
}
