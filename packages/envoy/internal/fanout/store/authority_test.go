package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type authorityReadAccount string

func (a authorityReadAccount) Read() (string, error) { return string(a), nil }

func authorityHTTPReader(t *testing.T, clk clock.Clock, handler http.HandlerFunc) *AuthorityWriter {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/project-repositories" || r.URL.RawQuery != "project=P01" || r.Header.Get("Authorization") != "Bearer authority-account" {
			t.Errorf("authority request = %s %s with Authorization %q", r.Method, r.URL, r.Header.Get("Authorization"))
			http.Error(w, "unexpected authority request", http.StatusForbidden)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return &AuthorityWriter{
		owner:       &Owner{clock: clk},
		cfg:         AuthorityConfig{CipherURL: server.URL, CipherAccount: authorityReadAccount("authority-account")},
		client:      server.Client(),
		readTimeout: AuthorityReadTimeout,
	}
}

type authorityReadAnswer struct {
	repositories []string
	err          error
}

func beginAuthorityRead(a *AuthorityWriter, ctx context.Context) <-chan authorityReadAnswer {
	done := make(chan authorityReadAnswer, 1)
	go func() {
		repositories, err := a.read(ctx, "P01")
		done <- authorityReadAnswer{repositories: repositories, err: err}
	}()
	return done
}

func awaitAuthorityWait(t *testing.T, fake *clocktest.Fake, until time.Time, done <-chan authorityReadAnswer) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("the authority retry wait until %s", until), "the authority read", done, func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.Contains(armed, until)
	})
}

func TestAnAuthorityReadWaitsOutA503sRetryAfter(t *testing.T) {
	t.Parallel()
	outage := unreadablekeysettest.Read(t).JSONRoute
	start := time.Date(2030, 1, 1, 0, 0, 0, 250000000, time.UTC)
	for _, row := range []struct {
		name, retryAfter, body string
		wait                   time.Duration
		want                   []string
	}{
		{"seconds", "1", `{"project":"P01","repositories":["acme/recovered"]}`, time.Second, []string{"acme/recovered"}},
		{"HTTP date", "Tue, 01 Jan 2030 00:00:01 GMT", `{"project":"P01","repositories":["acme/recovered"]}`, 750 * time.Millisecond, []string{"acme/recovered"}},
		{"another project's answer", "1", `{"project":"P02","repositories":["acme/private"]}`, time.Second, nil},
		{"no repository list", "1", `{"project":"P01","repositories":null}`, time.Second, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(start)
			var attempts atomic.Int32
			a := authorityHTTPReader(t, fake, func(w http.ResponseWriter, _ *http.Request) {
				attempt := attempts.Add(1)
				if fake.Now().Before(start.Add(row.wait)) {
					if attempt != 1 {
						http.Error(w, "authority retried before Retry-After", http.StatusForbidden)
						return
					}
					outage.Asking(row.retryAfter).Write(w)
					return
				}
				fmt.Fprint(w, row.body)
			})
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			done := beginAuthorityRead(a, ctx)
			awaitAuthorityWait(t, fake, start.Add(row.wait), done)
			fake.Advance(row.wait - time.Nanosecond)
			if attempts.Load() != 1 || len(done) != 0 {
				t.Fatalf("before Retry-After: %d attempts, %d answers; want one pending attempt", attempts.Load(), len(done))
			}
			fake.Advance(time.Nanosecond)
			got := testwait.Receive(t, "the authority answer after Retry-After", done)
			if row.want == nil {
				if got.err == nil || got.repositories != nil {
					t.Fatalf("authority read = %v, %v; want no authority from %s", got.repositories, got.err, row.body)
				}
			} else if got.err != nil || !slices.Equal(got.repositories, row.want) {
				t.Fatalf("authority read = %v, %v; want %v", got.repositories, got.err, row.want)
			}
			if attempts.Load() != 2 {
				t.Errorf("authority made %d attempts; want the outage and one read after its wait", attempts.Load())
			}
		})
	}
}

func TestAnAuthorityReadKeepsItsOriginalBoundAcrossRetries(t *testing.T) {
	t.Parallel()
	outage := unreadablekeysettest.Read(t).JSONRoute
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	var attempts atomic.Int32
	a := authorityHTTPReader(t, fake, func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		switch elapsed := fake.Now().Sub(start); {
		case elapsed < time.Second:
			outage.Asking("1").Write(w)
		case elapsed < 11*time.Second:
			outage.Asking("10").Write(w)
		default:
			fmt.Fprint(w, `{"project":"P01","repositories":["acme/too-late"]}`)
		}
	})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := beginAuthorityRead(a, ctx)
	awaitAuthorityWait(t, fake, start.Add(time.Second), done)
	fake.Advance(time.Second)
	awaitAuthorityWait(t, fake, start.Add(11*time.Second), done)
	if armed := fake.Armed(); !slices.Contains(armed, start.Add(5*time.Second)) || slices.Contains(armed, start.Add(6*time.Second)) {
		t.Fatalf("the retry's deadlines = %v; want the original five-second read bound", armed)
	}
	fake.Set(start.Add(5 * time.Second))
	got := testwait.Receive(t, "the authority read at its original bound", done)
	if got.repositories != nil || !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("authority read = %v, %v; want no authority and the read's deadline", got.repositories, got.err)
	}
	if attempts.Load() != 2 {
		t.Errorf("authority made %d attempts; want two before the read bound", attempts.Load())
	}
}

func TestAnAuthorityReadEndsItsRetryWaitWithItsContext(t *testing.T) {
	t.Parallel()
	outage := unreadablekeysettest.Read(t).JSONRoute
	for _, row := range []struct {
		name       string
		callerWait time.Duration
		cancel     bool
		want       error
	}{
		{"read bound", 0, false, context.DeadlineExceeded},
		{"earlier caller deadline", 2 * time.Second, false, context.DeadlineExceeded},
		{"caller cancellation", time.Second, true, context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
			fake := clocktest.New(start)
			var attempts atomic.Int32
			a := authorityHTTPReader(t, fake, func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				if fake.Now().Before(start.Add(10 * time.Second)) {
					outage.Asking("10").Write(w)
					return
				}
				fmt.Fprint(w, `{"project":"P01","repositories":["acme/too-late"]}`)
			})
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			if row.callerWait > 0 && !row.cancel {
				var end context.CancelFunc
				ctx, end = fake.WithTimeout(ctx, row.callerWait)
				defer end()
			}
			done := beginAuthorityRead(a, ctx)
			awaitAuthorityWait(t, fake, start.Add(10*time.Second), done)
			if row.cancel {
				fake.Advance(row.callerWait)
				cancel()
			} else if row.callerWait > 0 {
				fake.Advance(row.callerWait)
			} else {
				fake.Advance(5 * time.Second)
			}
			got := testwait.Receive(t, "the authority read after its context ends", done)
			if got.repositories != nil || !errors.Is(got.err, row.want) {
				t.Fatalf("authority read = %v, %v; want no authority and %v", got.repositories, got.err, row.want)
			}
			if attempts.Load() != 1 {
				t.Errorf("authority made %d attempts; want no retry after the context ends", attempts.Load())
			}
			if armed := fake.Armed(); len(armed) != 0 {
				t.Errorf("authority left timers armed after its context ended: %v", armed)
			}
		})
	}
}

func TestAnAuthorityReadRetriesOnlyA503WithAPositiveWait(t *testing.T) {
	t.Parallel()
	outage := unreadablekeysettest.Read(t).JSONRoute
	for _, row := range []struct {
		name, retryAfter string
		status           int
	}{
		{"unauthorized", "1", http.StatusUnauthorized},
		{"forbidden", "1", http.StatusForbidden},
		{"rate limited", "1", http.StatusTooManyRequests},
		{"another server error", "1", http.StatusInternalServerError},
		{"no wait", "", http.StatusServiceUnavailable},
		{"unreadable wait", "soon", http.StatusServiceUnavailable},
		{"zero wait", "0", http.StatusServiceUnavailable},
		{"negative wait", "-1", http.StatusServiceUnavailable},
		{"past HTTP date", "Mon, 31 Dec 2029 23:59:59 GMT", http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
			var attempts atomic.Int32
			a := authorityHTTPReader(t, fake, func(w http.ResponseWriter, _ *http.Request) {
				if attempts.Add(1) == 1 {
					answer := outage.Asking(row.retryAfter)
					answer.Status = row.status
					answer.Write(w)
					return
				}
				fmt.Fprint(w, `{"project":"P01","repositories":["acme/not-authorized"]}`)
			})
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			got := testwait.Receive(t, "the terminal authority refusal", beginAuthorityRead(a, ctx))
			if got.repositories != nil || got.err == nil || attempts.Load() != 1 {
				t.Fatalf("authority read = %v, %v after %d attempts; want one failed attempt", got.repositories, got.err, attempts.Load())
			}
		})
	}
}
