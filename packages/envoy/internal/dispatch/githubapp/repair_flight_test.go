package githubapp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A counted request whose flight passes its write deadline before it dials sends nothing: the
// count stands and GitHub sees no byte. A connection whose linger cannot be set to 0 sends nothing
// either.
func TestAFlightPastItsWriteDeadlineSendsNothing(t *testing.T) {
	rig := newMeterRig(t)
	if err := rig.read(t.Context()); err != nil || rig.github.total() != 1 {
		t.Fatalf("control: an unpaused flight: %v with %d arrivals, want it sent", err, rig.github.total())
	}
	rig.meter.writeWindow = 300 * time.Millisecond
	rig.meter.hooks.beforeDial = func(context.Context) { time.Sleep(400 * time.Millisecond) }
	err := rig.read(t.Context())
	if !errors.Is(err, errFlightClosed) || rig.github.total() != 1 {
		t.Fatalf("a flight paused past its write deadline answered %v with %d arrivals; want errFlightClosed and 1", err, rig.github.total())
	}
	if calls := repairCalls(t, rig.db)[meterInstallation]; calls != 2 {
		t.Fatalf("counted %d, want 2: the paused flight's count stands", calls)
	}
	rig.meter.hooks.beforeDial = nil
	rig.meter.hooks.setLinger = func(*net.TCPConn) error { return errors.New("setsockopt SO_LINGER refused") }
	if err := rig.read(t.Context()); err == nil || rig.github.total() != 1 {
		t.Fatalf("a connection whose linger was not set answered %v with %d arrivals; want an error and 1", err, rig.github.total())
	}
}

// The repair's transport dials one connection for each request and never resends a request on
// another: a connection GitHub closes without an answer is that request's failure.
func TestAConnectionClosedUnansweredIsNotResent(t *testing.T) {
	rig := newMeterRig(t)
	rig.github.answer = func(w http.ResponseWriter, r *http.Request, arrival int) bool {
		if r.URL.Path != "/r2" || arrival != 1 {
			return false
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("the fake GitHub's writer cannot hijack its connection")
			return false
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return false
		}
		_ = conn.Close()
		return true
	}
	_, _, _, _ = rig.client.Read(t.Context(), meterToken, "/r1")
	_, _, _, _ = rig.client.Read(t.Context(), meterToken, "/r2")
	if arrivals, calls := rig.github.count("/r2"), repairCalls(t, rig.db)[meterInstallation]; arrivals != 1 || calls != 2 {
		t.Fatalf("a request whose connection closed unanswered reached GitHub %d times and %d were counted; want 1 and 2", arrivals, calls)
	}
	if n := rig.github.connections(); n != 2 {
		t.Fatalf("two requests came on %d connections, want one each", n)
	}
}

// Each redirect hop the client follows is counted before it is sent, and a hop to another origin
// is refused.
func TestEachRedirectHopIsCountedAndNoneLeavesTheOrigin(t *testing.T) {
	rig := newMeterRig(t)
	away := newMeterGitHub()
	awayBase := githubtest.Server(t, githubtest.Spec{Handle: away.handle})
	rig.github.answer = func(w http.ResponseWriter, r *http.Request, _ int) bool {
		switch r.URL.Path {
		case "/moved":
			w.Header().Set("Location", githubtest.URL(r, "/final"))
			w.WriteHeader(http.StatusTemporaryRedirect)
			return true
		case "/away":
			w.Header().Set("Location", awayBase+"/stolen")
			w.WriteHeader(http.StatusFound)
			return true
		}
		return false
	}
	ctx, stops := githubreads.WithStops(t.Context())
	if _, _, _, err := rig.client.Read(ctx, meterToken, "/moved"); err != nil {
		t.Fatalf("a same-origin 307: %v", err)
	}
	if arrivals, calls := rig.github.total(), repairCalls(t, rig.db)[meterInstallation]; arrivals != 2 || calls != 2 {
		t.Fatalf("a same-origin 307 made %d arrivals and counted %d; want 2 and 2", arrivals, calls)
	}
	_, _, _, _ = rig.client.Read(ctx, meterToken, "/away")
	if n := away.total(); n != 0 {
		t.Fatalf("an off-origin 302 reached the other origin %d times, want none", n)
	}
	if stop, ok := stops.PassStop(); !ok || stop.Reason != githubreads.ReasonOffOrigin {
		t.Fatalf("the register's refusals are %v; want a pass stop %q", refusalsOf(stops), githubreads.ReasonOffOrigin)
	}
	if calls := repairCalls(t, rig.db)[meterInstallation]; calls != 3 {
		t.Fatalf("counted %d, want 3: the off-origin hop is refused before its count", calls)
	}
}
