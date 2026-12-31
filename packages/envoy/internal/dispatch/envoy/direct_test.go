package envoy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// standInSessions answers each operation with err, and without one with what it holds.
type standInSessions struct {
	err     error
	present map[string]presence.SessionPresence
	read    func() (listenerwire.SendsResolveAnswer, error)
	roles   listenerwire.SessionsRolesAnswer
	reads   int
}

func (s *standInSessions) Follows(context.Context, string) ([]listenerwire.InterestRow, error) {
	return nil, s.err
}

func (s *standInSessions) Unfollow(context.Context, string, []string, listenerwire.UnfollowAsker) ([]string, error) {
	return nil, s.err
}

func (s *standInSessions) Read(context.Context, listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	s.reads++
	if s.read != nil {
		return s.read()
	}
	return listenerwire.SendsResolveAnswer{}, s.err
}

func (s *standInSessions) Successors(context.Context, string) (listenerwire.SessionSuccessors, error) {
	return listenerwire.SessionSuccessors{}, s.err
}

func (s *standInSessions) Roles(context.Context) (listenerwire.SessionsRolesAnswer, error) {
	return s.roles, s.err
}

func (s *standInSessions) Present(_ context.Context, ids []string) (map[string]presence.SessionPresence, error) {
	if s.err != nil {
		return nil, s.err
	}
	held := map[string]presence.SessionPresence{}
	for _, id := range ids {
		held[id] = presence.SessionPresence{SessionID: id, Entries: s.present[id].Entries}
	}
	return held, nil
}

// EverySession refuses no request, since it asks no endpoint.
func (s *standInSessions) EverySession(context.Context) ([]presence.SessionPresence, error) {
	if outage := (*envoybus.ErrUnavailable)(nil); errors.As(s.err, &outage) {
		return nil, s.err
	}
	var all []presence.SessionPresence
	for _, held := range s.present {
		all = append(all, held)
	}
	return all, nil
}

func TestDirectTellsAnOutageFromAnAbsence(t *testing.T) {
	t.Parallel()
	asker := Asker{SessionID: "s1"}
	methods := map[string]func(context.Context, *Direct) error{
		"Sessions": func(ctx context.Context, d *Direct) error { _, err := d.Sessions(ctx); return err },
		"SessionsByID": func(ctx context.Context, d *Direct) error {
			_, err := d.SessionsByID(ctx, []string{"s1"})
			return err
		},
		"ListInterests": func(ctx context.Context, d *Direct) error { _, err := d.ListInterests(ctx, "t"); return err },
		"Session":       func(ctx context.Context, d *Direct) error { _, err := d.Session(ctx, "s1"); return err },
		"SessionPlugin": func(ctx context.Context, d *Direct) error { _, _, err := d.SessionPlugin(ctx, "s1"); return err },
		"SessionIncludingStopped": func(ctx context.Context, d *Direct) error {
			_, err := d.SessionIncludingStopped(ctx, "s1")
			return err
		},
		"LiveMoveRegistration": func(ctx context.Context, d *Direct) error { _, err := d.LiveMoveRegistration(ctx, "s1"); return err },
		"StoppedMoveOwner":     func(ctx context.Context, d *Direct) error { _, err := d.StoppedMoveOwner(ctx, "s1"); return err },
		"StoppedMoveRegistration": func(ctx context.Context, d *Direct) error {
			_, err := d.StoppedMoveRegistration(ctx, "s1")
			return err
		},
		"Successors": func(ctx context.Context, d *Direct) error { _, err := d.Successors(ctx, "s1"); return err },
		"Interest":   func(ctx context.Context, d *Direct) error { _, err := d.Interest(ctx, "s1", "t"); return err },
		"Unsubscribe": func(ctx context.Context, d *Direct) error {
			_, err := d.Unsubscribe(ctx, "s1", []string{"t"}, asker)
			return err
		},
	}
	lists := []string{"Sessions", "SessionsByID", "ListInterests"}
	unavailable := func(reason string, cause error) error {
		return &envoybus.ErrUnavailable{Reason: reason, RetryAfter: 2500 * time.Millisecond, Err: cause}
	}
	for name, ask := range methods {
		for _, row := range []struct {
			name      string
			err       error
			also      error
			outage    bool
			refilling bool
		}{
			{"no answer", unavailable(listenerwire.DispatchUnavailableFailed, io.ErrUnexpectedEOF), nil, true, false},
			{"its caller's end", unavailable(listenerwire.DispatchUnavailableFailed, context.Canceled), context.Canceled, true, false},
			{"busy", unavailable(listenerwire.DispatchUnavailableBusy, errors.New("too many requests")), nil, true, false},
			{"refilling", unavailable(listenerwire.DispatchUnavailableRefilling, errors.New("the list is refilling")), nil, true, slices.Contains(lists, name)},
			{"a refused request", &envoybus.ErrBadRequest{Words: "session_id is invalid"}, nil, false, false},
			{"a request past the limit", bus.ErrTooLarge, nil, false, false},
		} {
			t.Run(name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				var logs logtest.Buffer
				direct := NewDirect(New("", withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), &standInSessions{err: row.err})
				var err error
				accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					err = ask(r.Context(), direct)
					if !accesslog.TimingOf(r.Context()).CalledOutside() {
						t.Error("the request is not noted to have called Envoy")
					}
				}), nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/r", nil))
				if errors.Is(err, ErrNotFound) || err == nil {
					t.Fatalf("err = %v, want a failure that says nothing of the session", err)
				}
				var refilling *RefillingError
				if row.refilling {
					if !errors.As(err, &refilling) || refilling.RetryAfter != "3" || errors.Is(err, ErrUnavailable) {
						t.Fatalf("err = %v, want a RefillingError alone that asks for 3 seconds", err)
					}
					return
				}
				if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUnreachable) != row.outage || errors.Is(err, ErrRefilling) {
					t.Errorf("err = %v (ErrUnreachable %t), want ErrUnavailable, and ErrUnreachable %t", err, errors.Is(err, ErrUnreachable), row.outage)
				}
				if row.also != nil && !errors.Is(err, row.also) {
					t.Errorf("err = %v, want it to be %v too", err, row.also)
				}
				if lines := strings.Count(logs.String(), "level=ERROR"); (lines == 1) == row.outage {
					t.Errorf("Dispatch logged %d errors, want one for a refusal and none for an outage:\n%s", lines, logs.String())
				}
			})
		}
	}
}

func TestDirectJudgesASessionByItsPresenceAndTheEndpoint(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	const never = -time.Second
	away := func() (listenerwire.SendsResolveAnswer, error) {
		return listenerwire.SendsResolveAnswer{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}
	}
	says := func(state string) func() (listenerwire.SendsResolveAnswer, error) {
		return func() (listenerwire.SendsResolveAnswer, error) {
			return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{
				SessionID: "s1", State: state, Title: "As the endpoint has it", Capabilities: []string{"steer"}, LastSeen: now.Add(-50 * time.Minute).UnixMilli(),
			}}, nil
		}
	}
	unasked := func() (listenerwire.SendsResolveAnswer, error) {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeHandedOff}, nil
	}
	for _, row := range []struct {
		name   string
		age    time.Duration
		read   func() (listenerwire.SendsResolveAnswer, error)
		state  string
		err    error
		listed string
	}{
		{"300 seconds old", 300 * time.Second, away, StateLive, nil, StateLive},
		{"301 seconds old, and the endpoint is away", 301 * time.Second, away, "", ErrUnavailable, StateUnresponsive},
		{"30 minutes old, and the endpoint is away", 30 * time.Minute, away, "", ErrUnavailable, StateUnresponsive},
		{"30 minutes old, and the endpoint finds it live", 30 * time.Minute, says(listenerwire.ResolvedLive), StateLive, nil, StateUnresponsive},
		{"30 minutes old, and the endpoint finds it unresponsive", 30 * time.Minute, says(listenerwire.ResolvedUnresponsive), StateUnresponsive, nil, StateUnresponsive},
		{"30 minutes old, and the endpoint does not know it", 30 * time.Minute, says(listenerwire.ResolvedUnknown), StateUnresponsive, nil, StateUnresponsive},
		{"30 minutes old, and the endpoint has it stopped", 30 * time.Minute, says(listenerwire.ResolvedStopped), "", ErrNotFound, StateUnresponsive},
		{"30 minutes old, and the endpoint has it gone", 30 * time.Minute, says(listenerwire.ResolvedGone), "", ErrNotFound, StateUnresponsive},
		{"30 minutes old, and the endpoint answers as to a send", 30 * time.Minute, unasked, "", ErrUnavailable, StateUnresponsive},
		{"3600 seconds old, and the endpoint does not know it", 3600 * time.Second, says(listenerwire.ResolvedUnknown), StateUnresponsive, nil, StateUnresponsive},
		{"3601 seconds old, and the endpoint does not know it", 3601 * time.Second, says(listenerwire.ResolvedUnknown), "", ErrNotFound, ""},
		{"3601 seconds old, and the endpoint finds it unresponsive", 3601 * time.Second, says(listenerwire.ResolvedUnresponsive), StateUnresponsive, nil, ""},
		{"never there, and the endpoint finds it unresponsive", never, says(listenerwire.ResolvedUnresponsive), StateUnresponsive, nil, ""},
		{"never there, and the endpoint has it stopped", never, says(listenerwire.ResolvedStopped), "", ErrNotFound, ""},
		{"never there, and the endpoint is away", never, away, "", ErrUnavailable, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := presence.SessionPresence{SessionID: "s1"}
			if row.age != never {
				held.Entries = []presence.PresenceEntry{
					{StoredAt: now.Add(-row.age), Record: &native.Presence{SessionID: "s1", Title: "As its presence has it", Plugin: "pi-envoy", PluginVersion: "9.1.0"}},
					{StoredAt: now.Add(-row.age - time.Minute), Record: &native.Presence{SessionID: "s1", Title: "As an older process had it"}},
				}
			}
			sessions := &standInSessions{present: map[string]presence.SessionPresence{"s1": held}, read: row.read}
			direct := NewDirect(New("", WithClock(clocktest.New(now))), sessions)

			found, err := direct.Session(t.Context(), "s1")
			if found.State != row.state || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
				t.Errorf("Session = %+v (%v), want the state %q and the error %v", found, err, row.state, row.err)
			}
			if asked := row.state != StateLive || row.age > 300*time.Second; (sessions.reads == 1) != asked {
				t.Errorf("Session asked the endpoint %d times, want it asked: %t", sessions.reads, asked)
			}
			if row.err == nil {
				title := "As its presence has it"
				if row.listed == "" {
					title = "As the endpoint has it"
				}
				if found.Title != title {
					t.Errorf("Session has the title %q, want %q", found.Title, title)
				}
			}
			plugin, version, pluginErr := direct.SessionPlugin(t.Context(), "s1")
			if !errors.Is(pluginErr, row.err) || (pluginErr == nil) != (row.err == nil) {
				t.Errorf("SessionPlugin failed with %v, want %v", pluginErr, row.err)
			}
			if known := row.err == nil && row.listed != ""; (plugin == "pi-envoy" && version == "9.1.0") != known {
				t.Errorf("SessionPlugin = %q %q, want it known: %t", plugin, version, known)
			}
			for name, list := range map[string]func() ([]Session, error){
				"Sessions":     func() ([]Session, error) { return direct.Sessions(t.Context()) },
				"SessionsByID": func() ([]Session, error) { return direct.SessionsByID(t.Context(), []string{"s1"}) },
			} {
				listed, err := list()
				var state string
				if len(listed) == 1 {
					state = listed[0].State
				}
				if err != nil || len(listed) > 1 || state != row.listed {
					t.Errorf("%s = %+v (%v), want the state %q (empty for none)", name, listed, err, row.listed)
				}
			}
		})
	}
}
