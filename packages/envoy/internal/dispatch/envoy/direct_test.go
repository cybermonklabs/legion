package envoy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// standInSessions answers each operation with err, and without one with what it holds.
type standInSessions struct {
	err      error
	present  map[string]presence.SessionPresence
	read     func() (listenerwire.SendsResolveAnswer, error)
	roles    listenerwire.SessionsRolesAnswer
	reads    int
	asked    listenerwire.SendsResolveReadRequest
	resolve  func(listenerwire.SendsResolveRequest) (listenerwire.SendsResolveAnswer, error)
	resolved []listenerwire.SendsResolveRequest
	served   func() (presence.ServiceRecord, error)
}

func (s *standInSessions) Follows(context.Context, string) ([]listenerwire.InterestRow, error) {
	return nil, s.err
}

func (s *standInSessions) Unfollow(context.Context, string, []string, listenerwire.UnfollowAsker) ([]string, error) {
	return nil, s.err
}

func (s *standInSessions) Read(_ context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	s.reads, s.asked = s.reads+1, request
	if s.read != nil {
		return s.read()
	}
	return listenerwire.SendsResolveAnswer{}, s.err
}

func (s *standInSessions) Resolve(_ context.Context, request listenerwire.SendsResolveRequest, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error) {
	if limitPassed() {
		return listenerwire.SendsResolveAnswer{}, &envoybus.ErrUnavailable{Err: envoybus.ErrLimitPassed}
	}
	s.resolved = append(s.resolved, request)
	return s.resolve(request)
}

type refusedReads struct {
	*standInSessions
	err error
}

func (s refusedReads) Read(context.Context, listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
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

func (s *standInSessions) ReadServiceRecord(context.Context) (presence.ServiceRecord, error) {
	if s.served != nil {
		return s.served()
	}
	return presence.ServiceRecord{}, s.err
}

func TestDirectTellsAnOutageFromAnAbsence(t *testing.T) {
	t.Parallel()
	asker := Asker{SessionID: "s1"}
	methods := map[string]func(context.Context, *Direct) error{
		"Sessions": func(ctx context.Context, d *Direct) error { _, _, err := d.Sessions(ctx); return err },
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
	const replies = "_INBOX.direct-refusals"
	refusal := func(name string, grant testnats.Grant) error {
		seed, public := testnats.User(t)
		hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
		client, err := envoybus.ConnectDispatchSessions(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), replies, "example-dispatch")
		if err != nil {
			t.Fatalf("connect without %s: %v", name, err)
		}
		t.Cleanup(client.Close)
		_ = client.AwaitReplies(testwait.Context(t))
		_, err = client.Roles(testwait.Context(t))
		if _, refused := envoybus.ServerRefusal(err); !refused {
			t.Fatalf("control: a request without %s ends with %v, want the server's refusal in it", name, err)
		}
		return err
	}
	everything := testnats.GrantRules{Allow: []string{">"}}
	noSend := refusal("the right to send", testnats.Grant{Publish: testnats.GrantRules{Allow: []string{"example.unused"}}, Subscribe: everything})
	noReply := refusal("the right to its answers", testnats.Grant{Publish: everything, Subscribe: testnats.GrantRules{Allow: []string{"example.unused"}}})
	for name, ask := range methods {
		for _, row := range []struct {
			name      string
			err       error
			also      error
			outage    bool
			logged    bool
			refilling bool
		}{
			{"no answer", unavailable(listenerwire.DispatchUnavailableFailed, io.ErrUnexpectedEOF), nil, true, false, false},
			{"its caller's end", unavailable(listenerwire.DispatchUnavailableFailed, context.Canceled), context.Canceled, true, false, false},
			{"busy", unavailable(listenerwire.DispatchUnavailableBusy, errors.New("too many requests")), nil, true, false, false},
			{"refilling", unavailable(listenerwire.DispatchUnavailableRefilling, errors.New("the list is refilling")), nil, true, false, slices.Contains(lists, name)},
			{"no right to read the presence", unavailable(listenerwire.DispatchUnavailableFailed, &presence.Refused{Op: "read the records", Err: errors.New("permissions violation")}), nil, true, false, false},
			{"no right to send to an endpoint", noSend, nil, true, true, false},
			{"no right to an endpoint's answer", noReply, nil, true, false, false},
			{"an answer past the largest message", unavailable(listenerwire.DispatchUnavailableTooLarge, errors.New("the answer is larger than a NATS message may be")), nil, true, true, false},
			{"a refused request", &envoybus.ErrBadRequest{Words: "session_id is invalid"}, nil, false, true, false},
			{"a request past the limit", bus.ErrTooLarge, nil, false, true, false},
		} {
			t.Run(name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				var logs logtest.Buffer
				direct := NewDirect(New("", withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), &standInSessions{err: row.err}, nil, nil)
				err := ask(t.Context(), direct)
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
				if lines := strings.Count(logs.String(), "level=ERROR"); lines > 1 || (lines == 1) != row.logged {
					t.Errorf("Dispatch logged %d errors, want one: %t\n%s", lines, row.logged, logs.String())
				}
			})
		}
	}
}

type slowPresence struct {
	*standInSessions
	cut bool
}

func (s *slowPresence) EverySession(ctx context.Context) ([]presence.SessionPresence, error) {
	synctest.Wait()
	s.cut = ctx.Err() != nil
	return nil, nil
}

func TestAListLetsNATSAnswerThePresenceReadWhereTheRolesAreAway(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sessions := &slowPresence{standInSessions: &standInSessions{err: &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}}}
		if _, _, err := NewDirect(New(""), sessions, nil, nil).Sessions(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Errorf("err = %v, want ErrUnavailable", err)
		}
		if sessions.cut {
			t.Error("the presence read was cut off, so a refusal of it would stay unknown while the roles are away")
		}
	})
}

func TestAListThatAsksAboutSeveralSessionsFailsOnce(t *testing.T) {
	t.Parallel()
	var registered []listenerwire.SessionRoles
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		registered = append(registered, listenerwire.SessionRoles{SessionID: id, Roles: []string{}})
	}
	for _, row := range []struct {
		name      string
		err       error
		refilling bool
		errors    int
	}{
		{"no answer that Dispatch can use", &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableTooLarge, Err: errors.New("the answer is larger than a NATS message may be")}, false, 1},
		{"refilling", &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableRefilling, RetryAfter: 5 * time.Second, Err: errors.New("the records are refilling")}, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var logs logtest.Buffer
			direct := NewDirect(New("", withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), refusedReads{
				standInSessions: &standInSessions{roles: listenerwire.SessionsRolesAnswer{Registered: registered}}, err: row.err,
			}, nil, nil)
			_, _, err := direct.Sessions(t.Context())
			var refilling *RefillingError
			if errors.As(err, &refilling) != row.refilling || errors.Is(err, ErrUnavailable) == row.refilling {
				t.Errorf("err = %v, want a RefillingError: %t", err, row.refilling)
			}
			if lines := strings.Count(logs.String(), "level=ERROR"); lines != row.errors {
				t.Errorf("Dispatch logged %d errors, want %d\n%s", lines, row.errors, logs.String())
			}
		})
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
			sessions := &standInSessions{
				present: map[string]presence.SessionPresence{"s1": held}, read: row.read,
				roles: listenerwire.SessionsRolesAnswer{Registered: []listenerwire.SessionRoles{{SessionID: "s1", Roles: []string{"reviewer"}}}},
			}
			direct := NewDirect(New("", WithClock(clocktest.New(now))), sessions, nil, nil)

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
			every, everyErr := row.listed, error(nil)
			if row.listed == "" {
				every = row.state
				if !errors.Is(row.err, ErrNotFound) {
					everyErr = row.err
				}
			}
			for name, list := range map[string]struct {
				read  func() ([]Session, error)
				state string
				err   error
				roles []string
			}{
				"Sessions": {func() ([]Session, error) {
					sessions, _, err := direct.Sessions(t.Context())
					return sessions, err
				}, every, everyErr, []string{"reviewer"}},
				"SessionsByID": {func() ([]Session, error) { return direct.SessionsByID(t.Context(), []string{"s1"}) }, row.listed, nil, []string{}},
			} {
				listed, err := list.read()
				var state string
				if len(listed) == 1 {
					state = listed[0].State
				}
				if !errors.Is(err, list.err) || (err == nil) != (list.err == nil) || len(listed) > 1 || state != list.state {
					t.Errorf("%s = %+v (%v), want the state %q (empty for none) and the error %v", name, listed, err, list.state, list.err)
				}
				if state != "" && !slices.Equal(listed[0].Roles, list.roles) {
					t.Errorf("%s has the roles %v, want %v", name, listed[0].Roles, list.roles)
				}
			}
		})
	}
}

type standInRoles func() (native.RoleLeaseRead, error)

func (r standInRoles) Read(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error) {
	read, err := r()
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	body, err := native.EncodeRoleLeaseRead(read)
	return envoybus.RoleServiceAnswer{Body: body}, err
}

func TestDirectReadsTheHolderOfARoleAtTheRoleService(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	running := presence.SessionPresence{SessionID: "s1", Entries: []presence.PresenceEntry{
		{StoredAt: now, Record: &native.Presence{SessionID: "s1", Title: "Planner", Capabilities: []string{"aside"}}},
	}}
	besideANewer := presence.SessionPresence{SessionID: "s1", Entries: []presence.PresenceEntry{
		{ClientInstanceID: "process-1", StoredAt: now.Add(-time.Minute), Record: &native.Presence{SessionID: "s1", Title: "Planner", Capabilities: []string{"aside"}}},
		{ClientInstanceID: "process-2", StoredAt: now, Record: &native.Presence{SessionID: "s1", Title: "Another process", Capabilities: []string{"steer"}}},
	}}
	held := func(process string) standInRoles {
		return func() (native.RoleLeaseRead, error) {
			return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{
				Session: "s1", ClientInstanceID: process, HolderState: native.HolderLive,
			}}, nil
		}
	}
	nobody := func() (native.RoleLeaseRead, error) {
		return native.RoleLeaseRead{Result: native.LeaseResultNoLease}, nil
	}
	away := func() (native.RoleLeaseRead, error) { return native.RoleLeaseRead{}, envoybus.ErrNobodyListens }
	stopped := func() (listenerwire.SendsResolveAnswer, error) {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{SessionID: "s1", State: listenerwire.ResolvedStopped}}, nil
	}
	for _, row := range []struct {
		name    string
		read    standInRoles
		present presence.SessionPresence
		want    Session
		err     error
	}{
		{"a session that runs", held(""), running, Session{SessionID: "s1", Title: "Planner", State: StateLive, Capabilities: []string{"aside"}, HolderEpoch: 7}, nil},
		{"a session whose other process wrote its presence last", held("process-1"), besideANewer, Session{SessionID: "s1", Title: "Planner", State: StateLive, Capabilities: []string{"aside"}, HolderEpoch: 7}, nil},
		{"a session whose presence does not know the process", held("process-3"), besideANewer, Session{SessionID: "s1", Title: "Another process", State: StateLive, Capabilities: []string{"steer"}, HolderEpoch: 7}, nil},
		{"a session that stopped", held(""), presence.SessionPresence{SessionID: "s1"}, Session{SessionID: "s1", State: StateGone, HolderEpoch: 7}, nil},
		{"nobody", nobody, running, Session{}, ErrNoRoleHolder},
		{"a role service that does not answer", away, running, Session{}, ErrUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			roles := NewRoleReader(RoleCaller{}, row.read, clock.Real(), slog.New(slog.DiscardHandler))
			sessions := &standInSessions{present: map[string]presence.SessionPresence{"s1": row.present}, read: stopped}
			direct := NewDirect(New("", WithClock(clocktest.New(now))), sessions, nil, roles)
			got, err := direct.Role(t.Context(), "planner")
			if !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
				t.Fatalf("Role failed with %v, want %v", err, row.err)
			}
			if got.SessionID != row.want.SessionID || got.Title != row.want.Title || got.State != row.want.State ||
				got.HolderEpoch != row.want.HolderEpoch || !slices.Equal(got.Capabilities, row.want.Capabilities) {
				t.Errorf("Role = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestAnOldPresenceFreesNobodyWhileTheReadServiceIsAway(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	stored := func(age time.Duration) map[string]presence.SessionPresence {
		return map[string]presence.SessionPresence{"s1": {SessionID: "s1", Entries: []presence.PresenceEntry{
			{StoredAt: now.Add(-age), Record: &native.Presence{SessionID: "s1", Plugin: "pi-envoy", PluginVersion: "9.1.0"}},
		}}}
	}
	listener := func(state string) func() (listenerwire.SendsResolveAnswer, error) {
		return func() (listenerwire.SendsResolveAnswer, error) {
			return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{
				SessionID: "s1", State: state, Handoff: true,
			}}, nil
		}
	}
	record := func(since, last time.Duration) func() (presence.ServiceRecord, error) {
		return func() (presence.ServiceRecord, error) {
			return presence.ServiceRecord{Since: now.Add(-since), StoredAt: now.Add(-last), Revision: 1}, nil
		}
	}
	held := standInRoles(func() (native.RoleLeaseRead, error) {
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{Session: "s1", HolderState: native.HolderLive}}, nil
	})
	direct := func(sessions *standInSessions, logs *logtest.Buffer, on bool) *Direct {
		sessions.roles.Registered = []listenerwire.SessionRoles{{SessionID: "s1", Roles: []string{}}}
		roles := NewRoleReader(RoleCaller{}, held, clock.Real(), slog.New(slog.DiscardHandler))
		return NewDirect(New("", WithClock(clocktest.New(now)), withLogger(slog.New(slog.NewTextHandler(logs, nil)))), sessions, nil, roles, WithNativeFollowers(on))
	}

	type answer struct {
		state string
		err   error
	}
	unresponsive, gone, unavailable := answer{state: StateUnresponsive}, answer{err: ErrNotFound}, answer{err: ErrUnavailable}
	type service struct {
		name   string
		record func() (presence.ServiceRecord, error)
		on     bool
	}
	known := []service{
		{"its record is fresh", record(5*time.Minute, 90*time.Second), true},
	}
	away := []service{
		{"its record is old", record(time.Hour, 91*time.Second), true},
		{"its record gets no answer", func() (presence.ServiceRecord, error) {
			return presence.ServiceRecord{}, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: io.ErrUnexpectedEOF}
		}, true},
	}
	off := []service{{"the setting is off", record(time.Hour, 91*time.Second), false}}
	for _, row := range []struct {
		listener              string
		present               map[string]presence.SessionPresence
		known, away, settings answer
	}{
		{listenerwire.ResolvedStopped, stored(30 * time.Minute), unresponsive, unavailable, gone},
		{listenerwire.ResolvedStopped, nil, gone, unavailable, gone},
		{listenerwire.ResolvedUnknown, stored(30 * time.Minute), unresponsive, unavailable, unresponsive},
		{listenerwire.ResolvedUnknown, nil, gone, unavailable, gone},
		{listenerwire.ResolvedGone, stored(30 * time.Minute), gone, gone, gone},
		{listenerwire.ResolvedGone, nil, gone, gone, gone},
	} {
		for _, set := range []struct {
			services []service
			want     answer
			unknown  bool
		}{{known, row.known, false}, {away, row.away, true}, {off, row.settings, false}} {
			for _, service := range set.services {
				age := "an old presence"
				if row.present == nil {
					age = "no presence"
				}
				t.Run(row.listener+", "+age+", "+service.name, func(t *testing.T) {
					t.Parallel()
					var logs logtest.Buffer
					directory := direct(&standInSessions{present: row.present, read: listener(row.listener), served: service.record}, &logs, service.on)
					found, err := directory.Session(t.Context(), "s1")
					if found.State != set.want.state || !errors.Is(err, set.want.err) || (err == nil) != (set.want.err == nil) {
						t.Errorf("Session = %+v (%v), want the state %q and the error %v", found, err, set.want.state, set.want.err)
					}
					if ended := errors.Is(set.want.err, ErrNotFound); HandsOff(err) != ended {
						t.Errorf("Session hands a message off: %t, want the listener's word where the session is gone: %t", HandsOff(err), ended)
					}
					if _, _, pluginErr := directory.SessionPlugin(t.Context(), "s1"); !errors.Is(pluginErr, set.want.err) || (pluginErr == nil) != (set.want.err == nil) {
						t.Errorf("SessionPlugin failed with %v, want %v", pluginErr, set.want.err)
					}
					holder := set.want
					if errors.Is(holder.err, ErrNotFound) {
						holder = answer{state: StateGone}
					}
					if got, err := directory.Role(t.Context(), "planner"); got.State != holder.state || !errors.Is(err, holder.err) || (err == nil) != (holder.err == nil) {
						t.Errorf("Role = %+v (%v), want the state %q and the error %v", got, err, holder.state, holder.err)
					}
					listed, unknown, err := directory.Sessions(t.Context())
					if err != nil || unknown != set.unknown || len(listed) != len(row.present) {
						t.Errorf("Sessions = %+v, absence unknown: %t (%v), want %d sessions and %t", listed, unknown, err, len(row.present), set.unknown)
					}
					want := 0
					if _, unread := service.record(); unread != nil {
						want = 1
					}
					if got := strings.Count(logs.String(), "\n"); got != want {
						t.Errorf("Dispatch logged %d lines, want %d, since only a record that it cannot read is a fault to log:\n%s", got, want, logs.String())
					}
				})
			}
		}
	}

	t.Run("a presence that turns new after the record is read", func(t *testing.T) {
		t.Parallel()
		var logs logtest.Buffer
		for name, read := range map[string]func(*Direct) (string, error){
			"Session": func(d *Direct) (string, error) {
				found, err := d.Session(t.Context(), "s1")
				return found.State, err
			},
			"Sessions": func(d *Direct) (string, error) {
				listed, _, err := d.Sessions(t.Context())
				if len(listed) != 1 {
					return "", err
				}
				return listed[0].State, err
			},
		} {
			sessions := &standInSessions{present: stored(30 * time.Minute), read: listener(listenerwire.ResolvedStopped)}
			sessions.served = func() (presence.ServiceRecord, error) {
				sessions.present = stored(time.Second)
				return presence.ServiceRecord{}, nil
			}
			if state, err := read(direct(sessions, &logs, true)); state != StateLive || err != nil {
				t.Errorf("%s answers the state %q (%v), want live", name, state, err)
			}
		}
	})
}

func TestALiveSessionIsAnsweredWithoutTheServiceRecord(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		age     time.Duration
		records int
	}{
		{"live", 300 * time.Second, 0},
		{"not live", 301 * time.Second, 1},
	} {
		for name, read := range map[string]func(*Direct) error{
			"Session":       func(d *Direct) error { _, err := d.Session(t.Context(), "s1"); return err },
			"SessionPlugin": func(d *Direct) error { _, _, err := d.SessionPlugin(t.Context(), "s1"); return err },
			"Role":          func(d *Direct) error { _, err := d.Role(t.Context(), "planner"); return err },
		} {
			t.Run(name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				records := 0
				sessions := &standInSessions{
					present: map[string]presence.SessionPresence{"s1": {SessionID: "s1", Entries: []presence.PresenceEntry{
						{StoredAt: now.Add(-row.age), Record: &native.Presence{SessionID: "s1"}},
					}}},
					read: func() (listenerwire.SendsResolveAnswer, error) {
						return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{
							SessionID: "s1", State: listenerwire.ResolvedLive,
						}}, nil
					},
					served: func() (presence.ServiceRecord, error) {
						records++
						return presence.ServiceRecord{}, nil
					},
				}
				held := standInRoles(func() (native.RoleLeaseRead, error) {
					return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{Session: "s1", HolderState: native.HolderLive}}, nil
				})
				roles := NewRoleReader(RoleCaller{}, held, clock.Real(), slog.New(slog.DiscardHandler))
				if err := read(NewDirect(New("", WithClock(clocktest.New(now))), sessions, nil, roles, WithNativeFollowers(true))); err != nil || records != row.records {
					t.Errorf("the read ended with %v after %d reads of the service's record, want no error after %d", err, records, row.records)
				}
			})
		}
	}
}

func TestTheListsLogAnUnreadServiceRecordOnce(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	sessions := &standInSessions{}
	direct := NewDirect(New("", withLogger(slog.New(slog.NewTextHandler(&logs, nil)))), sessions, nil, nil, WithNativeFollowers(true))
	left, leave := context.WithCancel(t.Context())
	leave()
	unread := errors.New("the record does not decode")
	for index, list := range []struct {
		ctx    context.Context
		err    error
		logged int
	}{
		{left, context.Canceled, 0},
		{t.Context(), unread, 1},
		{t.Context(), unread, 1},
		{t.Context(), nil, 1},
		{t.Context(), unread, 2},
	} {
		sessions.served = func() (presence.ServiceRecord, error) { return presence.ServiceRecord{}, list.err }
		if _, unknown, err := direct.Sessions(list.ctx); !unknown || err != nil {
			t.Errorf("list %d: absence unknown: %t (%v), want true and no error", index, unknown, err)
		}
		if got := strings.Count(logs.String(), "level=WARN"); got != list.logged || strings.Count(logs.String(), unread.Error()) != list.logged {
			t.Errorf("list %d: %d warnings so far, want %d with the cause:\n%s", index, got, list.logged, logs.String())
		}
	}
}

type unansweredRecord struct{ *standInSessions }

func (unansweredRecord) ReadServiceRecord(ctx context.Context) (presence.ServiceRecord, error) {
	<-ctx.Done()
	return presence.ServiceRecord{}, ctx.Err()
}

func (unansweredRecord) Read(_ context.Context, request listenerwire.SendsResolveReadRequest) (listenerwire.SendsResolveAnswer, error) {
	return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{
		SessionID: request.SessionID, State: listenerwire.ResolvedUnknown,
	}}, nil
}

func (unansweredRecord) Present(ctx context.Context, _ []string) (map[string]presence.SessionPresence, error) {
	return nil, ctx.Err()
}

func TestAListAnswersInsideItsLimitWhileTheServiceRecordDoesNot(t *testing.T) {
	t.Parallel()
	var registered []listenerwire.SessionRoles
	for index := range unrecordedReadsAtOnce + 1 {
		registered = append(registered, listenerwire.SessionRoles{SessionID: fmt.Sprintf("s%d", index), Roles: []string{}})
	}
	synctest.Test(t, func(t *testing.T) {
		const routeRosterTimeout = 2 * time.Second
		ctx, cancel := context.WithTimeout(t.Context(), routeRosterTimeout)
		defer cancel()
		sessions := unansweredRecord{&standInSessions{roles: listenerwire.SessionsRolesAnswer{Registered: registered}}}
		listed, absenceUnknown, err := NewDirect(New(""), sessions, nil, nil, WithNativeFollowers(true)).Sessions(ctx)
		if err != nil || !absenceUnknown || len(listed) != 0 {
			t.Errorf("Sessions = %+v, absence unknown: %t (%v), want no session, true and no error", listed, absenceUnknown, err)
		}
	})
}

func TestPrivateCopyRefusalIsTheEndpointsWord(t *testing.T) {
	t.Parallel()
	outage := &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: errors.New("no answer")}
	found := func(session, state string) listenerwire.SendsResolveAnswer {
		return listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeSession, Session: &listenerwire.ResolvedSession{SessionID: session, State: state}}
	}
	for name, row := range map[string]struct {
		answer listenerwire.SendsResolveAnswer
		err    error
		want   string
		fails  bool
	}{
		"its token holds the project":     {answer: found("s1", listenerwire.ResolvedLive)},
		"it does not answer":              {answer: found("s1", listenerwire.ResolvedUnresponsive)},
		"it is stopped":                   {answer: found("s1", listenerwire.ResolvedStopped)},
		"it is gone":                      {answer: found("s1", listenerwire.ResolvedGone), want: "gone"},
		"nobody knows it":                 {answer: found("s1", listenerwire.ResolvedUnknown), want: "unknown"},
		"its token lacks the project":     {answer: listenerwire.SendsResolveAnswer{Outcome: listenerwire.DispatchOutcomeOutsideProjects}, want: "outside_projects"},
		"the answer is another session's": {answer: found("s2", listenerwire.ResolvedLive), fails: true},
		"nothing answers":                 {err: outage, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sessions := &standInSessions{read: func() (listenerwire.SendsResolveAnswer, error) { return row.answer, row.err }}
			refusal, err := PrivateCopyRefusal(t.Context(), sessions, "s1", "SECRET")
			if refusal != row.want || (err != nil) != row.fails || row.err != nil && !errors.Is(err, row.err) {
				t.Errorf("PrivateCopyRefusal answered %q and %v, want %q, and an error: %t", refusal, err, row.want, row.fails)
			}
			if asked := sessions.asked; asked.ReadOnly != listenerwire.ResolveReadSend || asked.SessionID != "s1" || asked.Project == nil || *asked.Project != "SECRET" {
				t.Errorf("the endpoint was asked %+v, want the word send, the session and the project", asked)
			}
		})
	}
}
