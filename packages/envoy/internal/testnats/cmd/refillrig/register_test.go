package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// registerEpoch is the moment each test's fake clock starts at.
var registerEpoch = time.Date(2026, time.December, 20, 7, 51, 56, 0, time.UTC)

// registration is one post the stand-in read: the session it registers, its place among that
// session's posts and among all the posts the stand-in read (each from 1), and the fake's moment
// when the stand-in read it.
type registration struct {
	session  string
	n, total int
	at       time.Time
}

// standIn serves the listener's registration route for one test: it answers each post by its
// test's answer and keeps every post it read.
type standIn struct {
	server *httptest.Server
	mu     sync.Mutex
	posts  []registration
}

// newStandIn starts a stand-in whose posts are answered by answer, on fake's moments. Its cleanup
// stops it with Shutdown before Close (docs/testing/a-fake-http-server-whose-client-gives-up-on-requests.md):
// the client of a run that stops at its first failure gives up on the posts it holds.
func newStandIn(t *testing.T, fake *clocktest.Fake, answer func(w http.ResponseWriter, r *http.Request, post registration)) *standIn {
	t.Helper()
	s := &standIn{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/interests/subscribe" {
			t.Errorf("the stand-in was sent %s %s, want POST /v1/interests/subscribe", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body struct {
			SessionID string `json:"session_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("read a registration: %v", err)
			return
		}
		s.mu.Lock()
		post := registration{session: body.SessionID, n: 1, total: len(s.posts) + 1, at: fake.Now()}
		for _, earlier := range s.posts {
			if earlier.session == post.session {
				post.n++
			}
		}
		s.posts = append(s.posts, post)
		s.mu.Unlock()
		answer(w, r, post)
	}))
	t.Cleanup(func() {
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		_ = s.server.Config.Shutdown(ended)
		s.server.Close()
	})
	return s
}

// read is every post the stand-in has read, in the order it read them.
func (s *standIn) read() []registration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.posts)
}

// of is the posts of one session, in the order the stand-in read them.
func (s *standIn) of(session string) []registration {
	var posts []registration
	for _, post := range s.read() {
		if post.session == session {
			posts = append(posts, post)
		}
	}
	return posts
}

// registrar is a registrar of the stand-in's route on fake.
func (s *standIn) registrar(fake *clocktest.Fake) registrar {
	return registrar{client: s.server.Client(), clock: fake, url: s.server.URL, log: io.Discard}
}

// answerBody is the body the stand-in answers status with.
func answerBody(status int) string {
	return fmt.Sprintf(`{"error":"the stand-in answers %d"}`, status)
}

// answerStatus answers status, with its Retry-After when retryAfter is not empty.
func answerStatus(w http.ResponseWriter, status int, retryAfter string) {
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, answerBody(status)+"\n")
}

// closeWithNoAnswer closes the post's connection before any answer is written.
func closeWithNoAnswer(t *testing.T, w http.ResponseWriter) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("take the post's connection: %v", err)
		return
	}
	_ = conn.Close()
}

func registerBody(session string) []byte {
	return fmt.Appendf(nil, `{"session_id":%q}`, session)
}

// failureOf is err as the registration failure register returns.
func failureOf(t *testing.T, err error) *registrationFailure {
	t.Helper()
	var failure *registrationFailure
	if !errors.As(err, &failure) {
		t.Fatalf("the error = %v (%T), want a *registrationFailure", err, err)
	}
	return failure
}

// gaps is how long after the first post each post came.
func gaps(posts []registration) []time.Duration {
	var since []time.Duration
	for _, post := range posts {
		since = append(since, post.at.Sub(posts[0].at))
	}
	return since
}

// The listener's bus-unavailable 503 asks the client to register again after its Retry-After
// (answerRegistration in cmd/listener/api.go). The rig sends the registration again at that moment
// and counts it. On main, the rig fails the run on that 503.
func TestARefusedRegistrationIsSentAgainAfterItsRetryAfter(t *testing.T) {
	fake := clocktest.New(registerEpoch)
	fake.MoveAtEachArm(t)
	refusedOnce := func(w http.ResponseWriter, _ *http.Request, post registration) {
		if post.n == 1 {
			answerStatus(w, http.StatusServiceUnavailable, "1")
			return
		}
		answerStatus(w, http.StatusOK, "")
	}
	s := newStandIn(t, fake, refusedOnce)
	resent, err := s.registrar(fake).register(testwait.Context(t), "ses_refill_a_0", registerBody("ses_refill_a_0"))
	if err != nil || !slices.Equal(resent, []int{http.StatusServiceUnavailable}) {
		t.Fatalf("register = %v, %v; want the 503 sent again, then taken", resent, err)
	}
	if posts := s.read(); !slices.Equal(gaps(posts), []time.Duration{0, time.Second}) {
		t.Fatalf("the stand-in read posts %v after the first, want 0 and the Retry-After's 1s", gaps(posts))
	}

	run := newStandIn(t, fake, refusedOnce)
	taken, counts, err := registerSets(testwait.Context(t), run.registrar(fake), []recordSet{{name: "a", count: 1, variant: 1}}, "", 8)
	if err != nil || taken != 1 {
		t.Fatalf("registerSets = %d taken, %v; want the one session taken", taken, err)
	}
	if got, want := resentSummary(counts), "1 sent again after a 5xx (503×1)"; got != want {
		t.Fatalf("resentSummary(%v) = %q, want %q", counts, got, want)
	}

	t.Run("a Retry-After past the window", func(t *testing.T) {
		fake := clocktest.New(registerEpoch)
		fake.MoveAtEachArm(t)
		s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, post registration) {
			if post.n == 1 {
				answerStatus(w, http.StatusServiceUnavailable, "10000000000")
				return
			}
			answerStatus(w, http.StatusOK, "")
		})
		if _, err := s.registrar(fake).register(testwait.Context(t), "ses_refill_a_0", registerBody("ses_refill_a_0")); err != nil {
			t.Fatalf("register = %v, want taken at the second send", err)
		}
		if posts := s.read(); !slices.Equal(gaps(posts), []time.Duration{0, contracts.SessionLiveWindow}) {
			t.Fatalf("the stand-in read posts %v after the first, want 0 and the live window's %s", gaps(posts), contracts.SessionLiveWindow)
		}
	})
}

// A 5xx whose Retry-After is missing, or not a whole number of seconds above 0, is sent again
// after the longest wait envoy-client draws, as registerAsTheClientDoes sends it.
func TestARefusedRegistrationWithNoUsableRetryAfterWaitsTheClientsDelay(t *testing.T) {
	for _, c := range []struct {
		name       string
		status     int
		retryAfter string
	}{
		{"a 502 with no Retry-After", http.StatusBadGateway, ""},
		{"an HTTP date", http.StatusServiceUnavailable, "Wed, 21 Oct 2026 07:28:00 GMT"},
		{"zero", http.StatusServiceUnavailable, "0"},
		{"a negative number", http.StatusServiceUnavailable, "-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := clocktest.New(registerEpoch)
			fake.MoveAtEachArm(t)
			s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, post registration) {
				if post.n == 1 {
					answerStatus(w, c.status, c.retryAfter)
					return
				}
				answerStatus(w, http.StatusOK, "")
			})
			resent, err := s.registrar(fake).register(testwait.Context(t), "ses_refill_a_0", registerBody("ses_refill_a_0"))
			if err != nil || !slices.Equal(resent, []int{c.status}) {
				t.Fatalf("register = %v, %v; want the %d sent again, then taken", resent, err, c.status)
			}
			if posts := s.read(); !slices.Equal(gaps(posts), []time.Duration{0, contracts.ListenerCallRetryDelay}) {
				t.Fatalf("the stand-in read posts %v after the first, want 0 and the client's %s", gaps(posts), contracts.ListenerCallRetryDelay)
			}
		})
	}
}

// A 4xx is a refusal the client does not send again, so it fails the registration at its first
// send. A rig that sent every status again would send this one again.
func TestARegistrationRefusedWithA4xxFailsAtOnce(t *testing.T) {
	fake := clocktest.New(registerEpoch)
	fake.MoveAtEachArm(t)
	s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, _ registration) {
		answerStatus(w, http.StatusConflict, "1")
	})
	_, err := s.registrar(fake).register(testwait.Context(t), "ses_refill_a_0", registerBody("ses_refill_a_0"))
	failure := failureOf(t, err)
	if failure.Sends != 1 || failure.Status != http.StatusConflict || failure.Answer != answerBody(http.StatusConflict) || failure.Err != nil || failure.GaveUp {
		t.Fatalf("the failure = %+v, want the 409 and its answer at the first send", failure)
	}
	if posts := s.read(); len(posts) != 1 || !fake.Now().Equal(registerEpoch) {
		t.Fatalf("the stand-in read %d posts and the fake stands at %s, want 1 post and no wait", len(posts), fake.Now())
	}
}

// A post the listener did not answer, or whose answer did not read whole, is no refusal whose
// remedy the rig knows, so it fails the registration at its first send.
func TestARegistrationTheListenerDoesNotAnswerFailsAtOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer func(t *testing.T, w http.ResponseWriter)
		cause  error
	}{
		{"a closed connection", closeWithNoAnswer, nil},
		{"a 503 whose body is cut", func(t *testing.T, w http.ResponseWriter) {
			conn, buffered, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the post's connection: %v", err)
				return
			}
			_, _ = buffered.WriteString("HTTP/1.1 503 Service Unavailable\r\nRetry-After: 1\r\nContent-Type: application/json\r\nContent-Length: 64\r\n\r\n{\"error\":\"envoy")
			_ = buffered.Flush()
			_ = conn.Close()
		}, io.ErrUnexpectedEOF},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := clocktest.New(registerEpoch)
			fake.MoveAtEachArm(t)
			s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, _ registration) {
				c.answer(t, w)
			})
			_, err := s.registrar(fake).register(testwait.Context(t), "ses_refill_a_0", registerBody("ses_refill_a_0"))
			failure := failureOf(t, err)
			if failure.Sends != 1 || failure.Status != 0 || failure.Err == nil || failure.Answer != "" || failure.GaveUp {
				t.Fatalf("the failure = %+v, want the send's error at the first send", failure)
			}
			if c.cause != nil && !errors.Is(failure.Err, c.cause) {
				t.Fatalf("the failure's error = %v, want %v", failure.Err, c.cause)
			}
			if posts := s.read(); len(posts) != 1 || !fake.Now().Equal(registerEpoch) {
				t.Fatalf("the stand-in read %d posts and the fake stands at %s, want 1 post and no wait", len(posts), fake.Now())
			}
		})
	}
}

// A session whose every registration is refused for a whole live window is no longer live to the
// listener, so the rig gives it up there, with its last answer, and sends nothing after the window.
// The last send comes at the window's end, also where the Retry-After does not divide the window.
func TestARegistrationRefusedForAWholeLiveWindowGivesUp(t *testing.T) {
	for _, c := range []struct {
		retryAfter string
		sends      int
	}{
		{"1", 301},
		{"7", 44},
	} {
		t.Run("Retry-After: "+c.retryAfter, func(t *testing.T) {
			fake := clocktest.New(registerEpoch)
			fake.MoveAtEachArm(t)
			s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, _ registration) {
				answerStatus(w, http.StatusServiceUnavailable, c.retryAfter)
			})
			resent, err := s.registrar(fake).register(testwait.Context(t), "ses_refill_a_0", registerBody("ses_refill_a_0"))
			failure := failureOf(t, err)
			if !failure.GaveUp || failure.Status != http.StatusServiceUnavailable || failure.Answer != answerBody(http.StatusServiceUnavailable) || failure.Err != nil || failure.Sends != c.sends {
				t.Fatalf("the failure = %+v, want the session given up with its last 503 after %d sends", failure, c.sends)
			}
			if len(resent) != c.sends-1 {
				t.Fatalf("register sent %d again, want %d", len(resent), c.sends-1)
			}
			posts := s.read()
			if len(posts) != c.sends || gaps(posts)[len(posts)-1] != contracts.SessionLiveWindow {
				t.Fatalf("the stand-in read %d posts, the last %s after the first; want %d, the last at the live window's end", len(posts), gaps(posts)[len(posts)-1], c.sends)
			}
			if !fake.Now().Equal(registerEpoch.Add(contracts.SessionLiveWindow)) {
				t.Fatalf("the fake stands at %s, want the live window's end %s: a wait was armed past it", fake.Now(), registerEpoch.Add(contracts.SessionLiveWindow))
			}
		})
	}
}

// The live window runs from the session's own first send: a session handed out after another
// session took two seconds is given its whole window.
func TestALaterSessionGivesUpAWholeWindowAfterItsOwnFirstSend(t *testing.T) {
	fake := clocktest.New(registerEpoch)
	fake.MoveAtEachArm(t)
	s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, post registration) {
		if post.session == sessionID("a", 0) && post.n > 2 {
			answerStatus(w, http.StatusOK, "")
			return
		}
		answerStatus(w, http.StatusServiceUnavailable, "1")
	})
	taken, _, err := registerSets(testwait.Context(t), s.registrar(fake), []recordSet{{name: "a", count: 2, variant: 1}}, "", 1)
	failure := failureOf(t, err)
	if taken != 1 || failure.SessionID != sessionID("a", 1) || !failure.GaveUp || failure.Sends != 301 {
		t.Fatalf("registerSets = %d taken, failure %+v; want the first taken and the second given up after 301 sends", taken, failure)
	}
	later := s.of(sessionID("a", 1))
	if first := later[0].at.Sub(registerEpoch); first != 2*time.Second {
		t.Fatalf("the second session's first post came %s after the run's first, want 2s", first)
	}
	if last := gaps(later)[len(later)-1]; last != contracts.SessionLiveWindow {
		t.Fatalf("the second session's last post came %s after its first, want the live window's %s", last, contracts.SessionLiveWindow)
	}
}

// Eight workers add what each sends again into one count, with no registration lost from it.
func TestTheRegisterCountsAddUpAcrossItsWorkers(t *testing.T) {
	fake := clocktest.New(registerEpoch)
	fake.MoveAtEachArm(t)
	s := newStandIn(t, fake, func(w http.ResponseWriter, _ *http.Request, post registration) {
		if post.n == 1 {
			answerStatus(w, http.StatusServiceUnavailable, "1")
			return
		}
		answerStatus(w, http.StatusOK, "")
	})
	sets := []recordSet{{name: "a", count: 50, variant: 1}, {name: "b", count: 50, variant: 1}}
	taken, resent, err := registerSets(testwait.Context(t), s.registrar(fake), sets, "", 8)
	if err != nil || taken != 100 || !maps.Equal(resent, map[int]int{http.StatusServiceUnavailable: 100}) {
		t.Fatalf("registerSets = %d taken, %v sent again, %v; want 100 taken and 100 503s sent again", taken, resent, err)
	}
}

// The first registration that fails the run ends it: no session is handed out after it, so a
// listener that refuses every registration fails the run within one live window, not at the
// target's deadline. The stand-in answers one session, x, among the first eight handed out, and
// holds every other post unanswered until the run returns, so the count of posts does not depend
// on how the goroutines are scheduled. A post past the count fails the test at once and ends every
// held post with no answer, which the rig fails at once, so a rig that hands out more sessions
// fails here and not at the test's deadline.
func TestARunStopsAtItsFirstFailure(t *testing.T) {
	x := sessionID("a", 0)
	for _, c := range []struct {
		name   string
		status int
		move   bool
		posts  int
		sends  int
		gaveUp bool
	}{
		{"a 4xx", http.StatusConflict, false, 8, 1, false},
		{"a listener that refuses everything", http.StatusServiceUnavailable, true, 308, 301, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := clocktest.New(registerEpoch)
			if c.move {
				fake.MoveAtEachArm(t)
			}
			returned, othersPosted, past := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once sync.Once
			var mu sync.Mutex
			others := 0
			s := newStandIn(t, fake, func(w http.ResponseWriter, r *http.Request, post registration) {
				if post.total > c.posts {
					t.Errorf("the stand-in read post %d (%s), past the %d of a run that stops at its first failure", post.total, post.session, c.posts)
					once.Do(func() { close(past) })
					closeWithNoAnswer(t, w)
					return
				}
				if post.session != x {
					mu.Lock()
					if others++; others == 7 {
						close(othersPosted)
					}
					mu.Unlock()
					select {
					case <-returned:
					case <-past:
					case <-r.Context().Done():
					}
					closeWithNoAnswer(t, w)
					return
				}
				if post.n == 1 {
					select {
					case <-othersPosted:
					case <-past:
						closeWithNoAnswer(t, w)
						return
					case <-r.Context().Done():
						return
					}
				}
				answerStatus(w, c.status, "1")
			})
			sets := []recordSet{{name: "a", count: 50, variant: 1}, {name: "b", count: 50, variant: 1}}
			taken, _, err := registerSets(testwait.Context(t), s.registrar(fake), sets, "", 8)
			read := len(s.read())
			close(returned)
			failure := failureOf(t, err)
			if failure.SessionID != x || failure.Status != c.status || failure.Sends != c.sends || failure.GaveUp != c.gaveUp || taken != 0 {
				t.Fatalf("registerSets = %d taken, failure %+v; want %s's %d after %d sends, given up %t, and none taken", taken, failure, x, c.status, c.sends, c.gaveUp)
			}
			if read != c.posts {
				t.Fatalf("the stand-in read %d posts by the time registerSets returned, want %d", read, c.posts)
			}
		})
	}
}
