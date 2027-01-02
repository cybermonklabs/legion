package serviceend_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/serviceend"
	"github.com/sjawhar/envoy/internal/testwait"
)

const widerThanEachBuffer = 16 << 20

type watched struct {
	cipher  *stub
	fake    *clocktest.Fake
	server  *httptest.Server
	settled chan struct{}
}

func serveWatched(t *testing.T, grace time.Duration, handler http.HandlerFunc) *watched {
	t.Helper()
	w := &watched{cipher: &stub{answer: nobodyEnded}, fake: clocktest.New(time.Now()), settled: make(chan struct{}, 8)}
	checker := serviceend.New(w.cipher, w.fake, slog.New(slog.DiscardHandler))
	w.server = httptest.NewUnstartedServer(serviceend.Running(grace, func(answer http.ResponseWriter, r *http.Request) {
		checker.Watch(r.Context(), serviceend.Service{Pod: r.Header.Get("Pod")}, time.Time{})
		handler(answer, r)
	}))
	w.server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateIdle || state == http.StateClosed {
			select {
			case w.settled <- struct{}{}:
			default:
			}
		}
	}
	serviceend.CutsEnded(w.server.Config)
	w.server.Start()
	t.Cleanup(w.server.Close)
	return w
}

func (w *watched) endLeakedPod() {
	w.fake.Advance(time.Second)
	w.cipher.says(ended(serviceend.Service{Pod: leakedPod}, time.Time{}))
	w.fake.Advance(serviceend.KeptFor)
}

type slowClient struct {
	net.Conn
	read *bufio.Reader
}

func (w *watched) dial(t *testing.T) *slowClient {
	t.Helper()
	dialer := net.Dialer{Control: func(_, _ string, raw syscall.RawConn) error {
		var refused error
		err := raw.Control(func(fd uintptr) {
			refused = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 16<<10)
		})
		return errors.Join(err, refused)
	}}
	conn, err := dialer.DialContext(t.Context(), "tcp", w.server.Listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	if at, bounded := testwait.GiveUpAt(t); bounded {
		require.NoError(t, conn.SetDeadline(at))
	}
	return &slowClient{Conn: conn, read: bufio.NewReader(conn)}
}

func (c *slowClient) send(t *testing.T, pod, size, rest string) {
	t.Helper()
	_, err := fmt.Fprintf(c, "POST /?size=%s HTTP/1.1\r\nHost: example.com\r\nPod: %s\r\n%s", size, pod, rest)
	require.NoError(t, err)
}

func (c *slowClient) answer(t *testing.T) *http.Response {
	t.Helper()
	response, err := http.ReadResponse(c.read, nil)
	require.NoError(t, err)
	return response
}

func answersOfSize(w http.ResponseWriter, r *http.Request) {
	size, _ := strconv.Atoi(r.FormValue("size"))
	w.Header().Set("Content-Length", strconv.Itoa(size))
	_, _ = w.Write(make([]byte, size))
}

func TestAnEndCutsAnAnswerThatIsStillWritten(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, pod, headers string
		says               answers
		after              time.Duration
		whole              bool
	}{
		{"the ended pod", leakedPod, "\r\n", ended(serviceend.Service{Pod: leakedPod}, time.Time{}), serviceend.KeptFor, false},
		{"the ended pod, whose connection closes after the answer", leakedPod, "Connection: close\r\n\r\n", ended(serviceend.Service{Pod: leakedPod}, time.Time{}), serviceend.KeptFor, false},
		{"another pod", soundPod, "\r\n", ended(serviceend.Service{Pod: leakedPod}, time.Time{}), serviceend.KeptFor, true},
		{"a pod after ten minutes of silence", leakedPod, "\r\n", silent, serviceend.SilenceLimit + serviceend.RunningLimit/2, true},
		{"a pod a minute after them", leakedPod, "\r\n", silent, serviceend.SilenceLimit + time.Minute, false},
	} {
		w := serveWatched(t, 0, answersOfSize)
		client := w.dial(t)
		client.send(t, c.pod, strconv.Itoa(widerThanEachBuffer), c.headers)
		response := client.answer(t)
		w.fake.Advance(time.Second)
		w.cipher.says(c.says)
		w.fake.Advance(c.after)
		body, err := io.ReadAll(response.Body)
		if whole := err == nil && len(body) == widerThanEachBuffer; whole != c.whole {
			t.Errorf("%s read %d of %d bytes and then %v, want the whole answer: %t", c.name, len(body), widerThanEachBuffer, err, c.whole)
		}
	}
}

func TestAnEndLeavesAnAnswerThatItsHandlerHasFinished(t *testing.T) {
	t.Parallel()
	const finished = 128 << 10
	for name, headers := range map[string]string{"a connection that stays": "\r\n", "one that closes after the answer": "Connection: close\r\n\r\n"} {
		w := serveWatched(t, 0, answersOfSize)
		client := w.dial(t)
		client.send(t, leakedPod, strconv.Itoa(finished), headers)
		response := client.answer(t)
		testwait.Receive(t, "the server to be done with the answer", w.settled)
		w.endLeakedPod()
		if body, err := io.ReadAll(response.Body); err != nil || len(body) != finished {
			t.Errorf("on %s the service read %d of %d bytes and then %v", name, len(body), finished, err)
		}
		if asked := w.cipher.count(serviceend.Service{Pod: leakedPod}); asked != 0 {
			t.Errorf("on %s a request that was over within a second asked Cipher %d times, want none", name, asked)
		}
	}
}

func TestAnEndStopsAHandlerWhoseRequestBodyIsUnread(t *testing.T) {
	t.Parallel()
	stopped, release := make(chan struct{}), make(chan struct{})
	w := serveWatched(t, 0, func(answer http.ResponseWriter, r *http.Request) {
		defer close(stopped)
		control := http.NewResponseController(answer)
		_ = control.EnableFullDuplex()
		_ = control.Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })
	client := w.dial(t)
	client.send(t, leakedPod, "0", "Content-Length: 10\r\n\r\nabc")
	response := client.answer(t)
	w.endLeakedPod()
	testwait.Receive(t, "the handler to stop", stopped)
	if body, err := io.ReadAll(response.Body); err == nil {
		t.Errorf("the cut answer reads as a whole one of %d bytes", len(body))
	}
}

func TestAHandlerWithGraceAnswersTheEndItself(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	w := serveWatched(t, time.Second, func(answer http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Pod") == soundPod {
			return
		}
		<-r.Context().Done()
		if r.FormValue("size") != "0" {
			<-release
		}
		answer.WriteHeader(http.StatusUnauthorized)
	})
	t.Cleanup(func() { close(release) })
	prompt, late := w.dial(t), w.dial(t)
	prompt.send(t, leakedPod, "0", "\r\n")
	late.send(t, leakedPod, "1", "\r\n")
	w.fake.AwaitArmed(t, "both requests to be watched", 2)
	w.endLeakedPod()
	if status := prompt.answer(t).StatusCode; status != http.StatusUnauthorized {
		t.Errorf("the handler's own answer to the end = %d, want 401", status)
	}
	w.fake.Advance(time.Second)
	if response, err := http.ReadResponse(late.read, nil); err == nil {
		t.Errorf("a handler that has used up its grace answered %d, want a closed connection", response.StatusCode)
	}
	prompt.send(t, soundPod, "0", "\r\n")
	if status := prompt.answer(t).StatusCode; status != http.StatusOK {
		t.Errorf("the next caller on the connection of the prompt answer gets %d, want 200", status)
	}
}

func TestAnEndLeavesTheNextCallerOnTheSameConnectionAlone(t *testing.T) {
	t.Parallel()
	w := serveWatched(t, 0, answersOfSize)
	proxy := w.dial(t)
	proxy.send(t, leakedPod, "1", "\r\n")
	_, err := io.ReadAll(proxy.answer(t).Body)
	require.NoError(t, err)
	testwait.Receive(t, "the server to be done with the first answer", w.settled)
	proxy.send(t, soundPod, strconv.Itoa(widerThanEachBuffer), "\r\n")
	response := proxy.answer(t)
	w.endLeakedPod()
	if body, err := io.ReadAll(response.Body); err != nil || len(body) != widerThanEachBuffer {
		t.Errorf("the other caller read %d of %d bytes and then %v", len(body), widerThanEachBuffer, err)
	}
}
