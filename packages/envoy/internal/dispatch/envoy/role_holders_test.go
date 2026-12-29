package envoy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/roleservicetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const roleHoldersUnread = "dispatch: Envoy does not let Dispatch read who holds a role"

type toldRoleReads struct {
	read, holders func(ctx context.Context, body []byte) (envoybus.RoleServiceAnswer, error)
}

func (s toldRoleReads) Read(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error) {
	if err := roleservicetest.CallRefusal(roleMachine, authority); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	return s.read(ctx, body)
}

func (s toldRoleReads) Holders(ctx context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error) {
	if err := roleservicetest.CallRefusal(roleMachine, authority); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	return s.holders(ctx, body)
}

func newRoleReader(t *testing.T, service envoy.RoleReadClient, clk clock.Clock) (*envoy.RoleReader, *logtest.Recorder) {
	t.Helper()
	caller, err := envoy.NewRoleCaller(roleMachine)
	require.NoError(t, err)
	logged := &logtest.Recorder{}
	return envoy.NewRoleReader(caller, service, clk, slog.New(logged)), logged
}

func TestTheRoleServiceTellsAReaderWhoHoldsARole(t *testing.T) {
	t.Parallel()
	const role, session = "INFRA.reviewer", "ses_a"
	_, url := testnats.Start(t)
	roleservicetest.Start(t, roleservicetest.At(url), roles.GroupService)
	caller, err := envoy.NewRoleCaller(roleMachine)
	require.NoError(t, err)
	client, err := envoybus.ConnectRoleService(t.Name(), []string{url}, func(string) (string, bool) { return "", false }, caller.ReplyPrefix, caller.Subject)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	reader, logged := newRoleReader(t, client, clock.Real())

	_, err = reader.Holder(t.Context(), role)
	require.ErrorIs(t, err, envoy.ErrNoRoleHolder)
	held, err := reader.Holders(t.Context())
	require.NoError(t, err)
	require.Empty(t, held)

	first := roleservicetest.NewSession(t, roleservicetest.At(url), session, "process-1", "INFRA").Take(t, role)
	restarted := roleservicetest.NewSession(t, roleservicetest.At(url), session, "process-2", "INFRA").Take(t, role)
	require.Greater(t, restarted, first, "the epoch of the session's next process")
	holder, err := reader.Holder(t.Context(), role)
	require.NoError(t, err)
	require.NotZero(t, holder.LastSeen)
	holder.LastSeen = 0
	require.Equal(t, envoy.RoleHolder{SessionID: session, State: envoy.StateLive, Epoch: restarted}, holder)
	held, err = reader.Holders(t.Context())
	require.NoError(t, err)
	require.Equal(t, []envoy.HeldRole{{Role: role, SessionID: session}}, held)
	all, err := reader.ListenerServesAll(t.Context())
	require.NoError(t, err)
	require.False(t, all, "the listener serves every role")
	require.Empty(t, logged.Records())

	roleservicetest.Give(t, roleservicetest.At(url)(t), roles.GroupListener)
	testwait.Until(t, "the role service to say that the listener serves every role", func() (error, bool) {
		all, err := reader.ListenerServesAll(t.Context())
		return err, all
	})
	_, err = reader.Holder(t.Context(), role)
	require.ErrorIs(t, err, envoy.ErrUnavailable, "the holder of a role that the listener serves")
}

func leaseReadExamples(t *testing.T) (taken, refused map[string][]byte) {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/fixtures/envoy-native/role-lease-read.json")
	require.NoError(t, err)
	var vectors struct {
		Reads []struct {
			Name    string          `json:"name"`
			Read    string          `json:"read"`
			Refused bool            `json:"refused"`
			Splice  json.RawMessage `json:"splice"`
		} `json:"reads"`
	}
	require.NoError(t, json.Unmarshal(raw, &vectors))
	taken, refused = map[string][]byte{}, map[string][]byte{}
	for _, vector := range vectors.Reads {
		switch {
		case vector.Splice != nil:
		case vector.Refused:
			refused[vector.Name] = []byte(vector.Read)
		default:
			taken[vector.Name] = []byte(vector.Read)
		}
	}
	require.NotEmpty(t, taken)
	require.NotEmpty(t, refused)
	return taken, refused
}

func TestEachReadAnswerIsReadAsItIsMeant(t *testing.T) {
	t.Parallel()
	const role = "INFRA.reviewer"
	taken, refused := leaseReadExamples(t)
	answering := func(body []byte, err error) toldRoleReads {
		return toldRoleReads{read: func(_ context.Context, asked []byte) (envoybus.RoleServiceAnswer, error) {
			request, decodeErr := native.DecodeRoleLeaseReadRequest(asked)
			if want := (native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"}); decodeErr != nil || request != want {
				return envoybus.RoleServiceAnswer{}, fmt.Errorf("the read asks %+v (%v), want %+v", request, decodeErr, want)
			}
			return envoybus.RoleServiceAnswer{Headers: map[string][]string{}, Body: body}, err
		}}
	}
	requireUnread := func(t *testing.T, err error) {
		t.Helper()
		require.ErrorIs(t, err, envoy.ErrUnavailable, "an error that is tried again")
		require.ErrorIs(t, err, envoy.ErrUnreachable, "an error that is tried again")
		require.NotErrorIs(t, err, envoy.ErrNoRoleHolder)
	}

	type want struct {
		holder envoy.RoleHolder
		nobody bool
		lines  int
	}
	wants := map[string]want{
		"a lease a live holder's client instance holds": {
			holder: envoy.RoleHolder{SessionID: "ses_a", State: envoy.StateLive, LastSeen: 1798387260000, Epoch: 1798387200123456}},
		"a lease an unresponsive holder holds whose connections sent no instance id": {
			holder: envoy.RoleHolder{SessionID: "ses_b", State: envoy.StateUnresponsive, LastSeen: 1798387260000, Epoch: 1798387200123456}},
		"a lease a gone holder with no presence still holds": {
			holder: envoy.RoleHolder{SessionID: "ses_a", State: envoy.StateGone, Epoch: 1798387200123456}},
		"a released lease has no holder and the epoch of its last holder":                                                                           {nobody: true},
		"a role that nobody has claimed, ever or since its leases were lost, or whose holder's session the caller may not see in a project it sees": {nobody: true},
		"a role in a project the caller's token does not see":                                                                                       {lines: 1},
		"an unavailable read, to ask again after a second":                                                                                          {},
	}
	for name, want := range wants {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, ok := taken[name]
			require.True(t, ok, "the contract has no example of this name")
			reader, logged := newRoleReader(t, answering(body, nil), clock.Real())
			holder, err := reader.Holder(t.Context(), role)
			switch {
			case want.holder != (envoy.RoleHolder{}):
				require.NoError(t, err)
			case want.nobody:
				require.ErrorIs(t, err, envoy.ErrNoRoleHolder)
				require.NotErrorIs(t, err, envoy.ErrUnavailable)
			default:
				requireUnread(t, err)
			}
			require.Equal(t, want.holder, holder)
			require.Len(t, logged.Records(), want.lines, "the lines")
		})
	}
	t.Run("an answer that the contract refuses", func(t *testing.T) {
		t.Parallel()
		for name, body := range refused {
			reader, _ := newRoleReader(t, answering(body, nil), clock.Real())
			holder, err := reader.Holder(t.Context(), role)
			require.Empty(t, holder, name)
			requireUnread(t, err)
		}
	})
	t.Run("a bare status", func(t *testing.T) {
		t.Parallel()
		reader, _ := newRoleReader(t, toldRoleReads{read: func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
			return envoybus.RoleServiceAnswer{Headers: map[string][]string{
				micro.ErrorCodeHeader: {"500"}, micro.ErrorHeader: {"the leases cannot be read"},
			}}, nil
		}}, clock.Real())
		_, err := reader.Holder(t.Context(), role)
		requireUnread(t, err)
		require.ErrorContains(t, err, "500: the leases cannot be read")
	})
	for name, failure := range map[string]error{
		"nobody listening":  envoybus.ErrNobodyListens,
		"no connection":     envoybus.ErrReconnecting,
		"a lost connection": envoybus.ErrLostWithConnection,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader, logged := newRoleReader(t, answering(nil, failure), clock.Real())
			_, err := reader.Holder(t.Context(), role)
			requireUnread(t, err)
			require.ErrorIs(t, err, failure)
			require.Empty(t, logged.Records())
		})
	}
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		asked := make(chan struct{})
		reader, _ := newRoleReader(t, toldRoleReads{read: func(ctx context.Context, _ []byte) (envoybus.RoleServiceAnswer, error) {
			close(asked)
			<-ctx.Done()
			return envoybus.RoleServiceAnswer{}, ctx.Err()
		}}, fake)
		ended := make(chan error, 1)
		go func() {
			_, err := reader.Holder(t.Context(), role)
			ended <- err
		}()
		<-asked
		fake.Advance(envoy.CallWindow)
		requireUnread(t, testwait.Receive(t, "the read to end after the window of a call", ended))
	})
	t.Run("a name that no claim can have", func(t *testing.T) {
		t.Parallel()
		reader, _ := newRoleReader(t, toldRoleReads{}, clock.Real())
		for _, name := range []string{"", "two words", "a.b.c"} {
			_, err := reader.Holder(t.Context(), name)
			require.ErrorIs(t, err, envoy.ErrNoRoleHolder, "%q", name)
		}
	})
}

func TestAReadThatIsNotAllowedIsNamedOnceAMinute(t *testing.T) {
	t.Parallel()
	taken, _ := leaseReadExamples(t)
	notAllowed := taken["a role in a project the caller's token does not see"]
	for name, answer := range map[string]func(context.Context, []byte) (envoybus.RoleServiceAnswer, error){
		"not_allowed": func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
			return envoybus.RoleServiceAnswer{Body: notAllowed}, nil
		},
		"right_refused": func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
			return envoybus.RoleServiceAnswer{}, envoybus.ErrRefused
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			reader, logged := newRoleReader(t, toldRoleReads{read: answer}, fake)
			read := func(times int) {
				for range times {
					_, err := reader.Holder(t.Context(), "INFRA.reviewer")
					require.ErrorIs(t, err, envoy.ErrUnavailable)
				}
			}
			read(10)
			fake.Advance(time.Minute)
			read(1)
			lines := roleLines(logged)
			require.Len(t, lines, 2, "%v", lines)
			for index, count := range []int{1, 10} {
				require.Equal(t, slog.LevelError, lines[index].level)
				require.Equal(t, roleHoldersUnread, lines[index].text)
				require.Equal(t, name, lines[index].attrs["reason"])
				require.EqualValues(t, count, lines[index].attrs["count"])
				require.NotEmpty(t, lines[index].attrs["error"])
			}
		})
	}
}

type toldHolders func(ctx context.Context, role string) (envoy.RoleHolder, error)

func (h toldHolders) Holder(ctx context.Context, role string) (envoy.RoleHolder, error) {
	return h(ctx, role)
}

func (h toldHolders) Holders(context.Context) ([]envoy.HeldRole, error) {
	return nil, errors.New("one role is looked up in the list of all")
}

func TestAClientWithAReaderOfHoldersNeverAsksTheListenerForOne(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s reached the listener", r.Method, r.URL.Path)
	}))
	t.Cleanup(listener.Close)
	unread := errors.New("unread")
	client := envoy.New(listener.URL, envoy.WithRoleHolders(toldHolders(func(_ context.Context, role string) (envoy.RoleHolder, error) {
		if role != "INFRA.reviewer" {
			return envoy.RoleHolder{}, unread
		}
		return envoy.RoleHolder{SessionID: "ses_a", State: envoy.StateUnresponsive, LastSeen: 7, Epoch: 5}, nil
	})))
	session, err := client.Role(t.Context(), "INFRA.reviewer")
	require.NoError(t, err)
	require.Equal(t, envoy.Session{
		SessionID: "ses_a", Roles: []string{"INFRA.reviewer"}, Capabilities: []string{},
		LastSeen: 7, State: envoy.StateUnresponsive, HolderEpoch: 5,
	}, session)
	encoded, err := json.Marshal(session)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "poch", "the epoch is no part of a session that Dispatch answers or stores")
	_, err = client.Role(t.Context(), "INFRA.other")
	require.ErrorIs(t, err, unread)
}
