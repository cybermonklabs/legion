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
	"github.com/sjawhar/envoy/envoybus/roleservicetest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

const roleHoldersUnread = "dispatch: Envoy does not let Dispatch read who holds a role"

type toldRoleReads func(ctx context.Context, body []byte) (envoybus.RoleServiceAnswer, error)

func (s toldRoleReads) Read(ctx context.Context, _ string, body []byte) (envoybus.RoleServiceAnswer, error) {
	return s(ctx, body)
}

func (toldRoleReads) Holders(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error) {
	return envoybus.RoleServiceAnswer{}, errors.New("one role is looked up in the list of all")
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
	roleservicetest.Start(t, roleservicetest.At(url), roleservicetest.ByService)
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
	require.Empty(t, held.Holders)
	require.Empty(t, held.Unreadable)

	first := roleservicetest.NewSession(t, roleservicetest.At(url), session, "process-1", "INFRA").Take(t, role)
	restarted := roleservicetest.NewSession(t, roleservicetest.At(url), session, "process-2", "INFRA").Take(t, role)
	require.Greater(t, restarted, first, "the epoch of the session's next process")
	holder, err := reader.Holder(t.Context(), role)
	require.NoError(t, err)
	require.Equal(t, envoy.RoleHolder{SessionID: session, ClientInstanceID: "process-2", Epoch: restarted}, holder)
	held, err = reader.Holders(t.Context())
	require.NoError(t, err)
	require.Equal(t, map[string]string{role: session}, held.Holders)
	require.Empty(t, held.Unreadable)
	all, err := reader.ListenerServesAll(t.Context())
	require.NoError(t, err)
	require.False(t, all, "the listener serves every role")
	require.Empty(t, logged.Records())

	roleservicetest.Give(t, roleservicetest.At(url)(t), roleservicetest.ByListener)
	testwait.Until(t, "the role service to say that the listener serves every role", func() (error, bool) {
		all, err := reader.ListenerServesAll(t.Context())
		return err, all
	})
	_, err = reader.Holder(t.Context(), role)
	require.ErrorIs(t, err, envoy.ErrUnavailable, "the holder of a role that the listener serves")
}

func TestAClientWithARoleReaderNeverAsksTheListenerWhoHoldsARole(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/registry/ses_a":
			_, _ = w.Write([]byte(`{"session_id":"ses_a","title":"reviewer","state":"unresponsive","last_seen":7,"roles":["INFRA.other"]}`))
		case "/v1/registry/ses_gone":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session ses_gone"}`))
		default:
			t.Errorf("%s %s reached the listener", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(listener.Close)
	for name, holder := range map[string]struct {
		id, state string
	}{
		"a holder that does not answer now": {"ses_a", envoy.StateUnresponsive},
		"a holder that stopped":             {"ses_gone", envoy.StateGone},
	} {
		t.Run(name, func(t *testing.T) {
			reader, _ := newRoleReader(t, toldRoleReads(func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
				body, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 5,
					Holder: &native.RoleLeaseHolder{Session: holder.id, HolderState: native.HolderLive}})
				return envoybus.RoleServiceAnswer{Body: body}, err
			}), clock.Real())
			session, err := envoy.New(listener.URL, envoy.WithRoleReader(reader)).Role(t.Context(), "INFRA.reviewer")
			require.NoError(t, err)
			require.Equal(t, holder.id, session.SessionID)
			require.Equal(t, holder.state, session.State, "the state of the session's own record")
			require.Equal(t, []string{"INFRA.reviewer"}, session.Roles)
			require.EqualValues(t, 5, session.HolderEpoch)
		})
	}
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
		return func(_ context.Context, asked []byte) (envoybus.RoleServiceAnswer, error) {
			request, decodeErr := native.DecodeRoleLeaseReadRequest(asked)
			if want := (native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"}); decodeErr != nil || request != want {
				return envoybus.RoleServiceAnswer{}, fmt.Errorf("the read asks %+v (%v), want %+v", request, decodeErr, want)
			}
			return envoybus.RoleServiceAnswer{Headers: map[string][]string{}, Body: body}, err
		}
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
	const process = "0f1e2d3c4b5a69788796a5b4c3d2e1f0"
	wants := map[string]want{
		"a lease a live holder's client instance holds": {
			holder: envoy.RoleHolder{SessionID: "ses_a", ClientInstanceID: process, Epoch: 1798387200123456}},
		"a lease an unresponsive holder holds whose connections sent no instance id": {
			holder: envoy.RoleHolder{SessionID: "ses_b", Epoch: 1798387200123456}},
		"a lease a gone holder with no presence still holds": {
			holder: envoy.RoleHolder{SessionID: "ses_a", ClientInstanceID: process, Epoch: 1798387200123456}},
		"a released lease has no holder and the epoch of its last holder":                                                                           {nobody: true},
		"a role that nobody has claimed, ever or since its leases were lost, or whose holder's session the caller may not see in a project it sees": {nobody: true},
		"a role in a project the caller's token does not see":                                                                                       {lines: 1},
		"an unavailable read, to ask again after a second":                                                                                          {lines: 1},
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
			claim, err := reader.RoleClaim(t.Context(), role)
			if want.holder == (envoy.RoleHolder{}) && !want.nobody {
				requireUnread(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, roleresolution.RoleClaim{HolderSessionID: want.holder.SessionID, BoundEpoch: want.holder.Epoch}, claim)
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
		reader, _ := newRoleReader(t, toldRoleReads(func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
			return envoybus.RoleServiceAnswer{Headers: map[string][]string{
				micro.ErrorCodeHeader: {"500"}, micro.ErrorHeader: {"the leases cannot be read"},
			}}, nil
		}), clock.Real())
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
			requireLastRoleLine(t, logged, 1, "", 1, name)
		})
	}
	t.Run("no answer", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		asked := make(chan struct{})
		reader, _ := newRoleReader(t, toldRoleReads(func(ctx context.Context, _ []byte) (envoybus.RoleServiceAnswer, error) {
			close(asked)
			<-ctx.Done()
			return envoybus.RoleServiceAnswer{}, ctx.Err()
		}), fake)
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
		reader, _ := newRoleReader(t, nil, clock.Real())
		for _, name := range []string{"", "two words", "a.b.c", "-reviewer"} {
			_, err := reader.Holder(t.Context(), name)
			require.ErrorIs(t, err, envoy.ErrNoRoleHolder, "%q", name)
		}
	})
}

func TestAReadThatIsNotAllowedIsNamedOnceAMinute(t *testing.T) {
	t.Parallel()
	taken, _ := leaseReadExamples(t)
	notAllowed := taken["a role in a project the caller's token does not see"]
	for name, answer := range map[string]toldRoleReads{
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
			reader, logged := newRoleReader(t, answer, fake)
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

func TestAFailedReadAndAFailedSendCountInOneOutage(t *testing.T) {
	t.Parallel()
	const role, outage = "INFRA.reviewer", "outage"
	taken, _ := leaseReadExamples(t)
	type service struct {
		toldRoleService
		toldRoleReads
	}
	type rig struct {
		clock  *clocktest.Fake
		logged *logtest.Recorder
		send   func(outcome string)
		read   func(ctx context.Context, answer []byte, err error)
	}
	newRig := func(t *testing.T) rig {
		t.Helper()
		var sent, read envoybus.RoleServiceAnswer
		var readErr error
		fake, logged := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), &logtest.Recorder{}
		sender, reader := envoy.NewRoleClients(roleCaller(t), service{
			toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) { return sent, nil }},
			func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) { return read, readErr },
		}, fake, slog.New(logged))
		return rig{fake, logged, func(outcome string) {
			answer := native.RoleSendAnswer{Outcome: outcome}
			if outcome == native.RoleSendOutcomeStored {
				answer.EventID = "evt-stored"
			}
			sent = roleAnswer(t, answer)
			sender.Send(testwait.Context(t), roleRequest(role, "publish.waits", ""))
		}, func(ctx context.Context, answer []byte, err error) {
			read, readErr = envoybus.RoleServiceAnswer{Body: answer}, err
			_, _ = reader.Holder(ctx, role)
		}}
	}
	lease, nobody := taken["a lease a live holder's client instance holds"], taken["a released lease has no holder and the epoch of its last holder"]
	unavailable := taken["an unavailable read, to ask again after a second"]
	require.NotEmpty(t, lease)
	require.NotEmpty(t, nobody)
	require.NotEmpty(t, unavailable)

	for name, failed := range map[string]struct {
		answer []byte
		err    error
	}{
		"the service answers unavailable": {answer: unavailable},
		"the service does not answer":     {err: envoybus.ErrNobodyListens},
		"its answer cannot be read":       {answer: []byte(`{`)},
	} {
		t.Run("nothing but reads, and "+name, func(t *testing.T) {
			t.Parallel()
			rig := newRig(t)
			began := rig.clock.Now()
			rig.read(t.Context(), failed.answer, failed.err)
			requireLastRoleLine(t, rig.logged, 1, "", 1, "the first failed read")
			rig.clock.Advance(5 * time.Minute)
			rig.read(t.Context(), failed.answer, failed.err)
			line := requireLastRoleLine(t, rig.logged, 2, outage, 1, "five minutes of failed reads")
			require.True(t, began.Equal(line.attrs["since"].(time.Time)), "%v", line)
			require.Contains(t, line.attrs["error"], "the role service did not say who holds the role "+role)
			require.NotContains(t, line.attrs["error"], "listener unavailable")
		})
	}
	for name, answer := range map[string][]byte{"a lease": lease, "nobody": nobody} {
		t.Run("a read that is answered with "+name+" ends the wait of a read", func(t *testing.T) {
			t.Parallel()
			rig := newRig(t)
			rig.read(t.Context(), unavailable, nil)
			rig.clock.Advance(4 * time.Minute)
			rig.read(t.Context(), answer, nil)
			rig.clock.Advance(time.Minute)
			rig.read(t.Context(), unavailable, nil)
			requireLastRoleLine(t, rig.logged, 2, "", 1, "the failed read after the answered one")
		})
		t.Run("a read that is answered with "+name+" does not end the wait of a send", func(t *testing.T) {
			t.Parallel()
			rig := newRig(t)
			began := rig.clock.Now()
			rig.send(native.RoleSendOutcomeUnavailable)
			rig.clock.Advance(4 * time.Minute)
			rig.read(t.Context(), answer, nil)
			rig.clock.Advance(time.Minute)
			rig.send(native.RoleSendOutcomeUnavailable)
			line := requireLastRoleLine(t, rig.logged, 2, outage, 1, "five minutes in which no message was taken")
			require.True(t, began.Equal(line.attrs["since"].(time.Time)), "%v", line)
		})
	}
	t.Run("a send that is taken ends the wait of a read", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.read(t.Context(), unavailable, nil)
		rig.clock.Advance(4 * time.Minute)
		rig.send(native.RoleSendOutcomeStored)
		rig.clock.Advance(time.Minute)
		rig.read(t.Context(), unavailable, nil)
		requireLastRoleLine(t, rig.logged, 2, "", 1, "the read after the send that was taken")
	})
	t.Run("a failed read and a failed send stand in one line", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.read(t.Context(), unavailable, nil)
		rig.send(native.RoleSendOutcomeUnavailable)
		rig.clock.Advance(time.Minute)
		rig.read(t.Context(), unavailable, nil)
		requireLastRoleLine(t, rig.logged, 2, "", 2, "the next minute: the send held back and the read that it tells")
	})
	t.Run("two failed reads with no try between them are no outage", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		rig.read(t.Context(), unavailable, nil)
		rig.clock.Advance(2*retry.MaxDelay + time.Second)
		rig.read(t.Context(), unavailable, nil)
		requireLastRoleLine(t, rig.logged, 2, "", 1, "a read long after the failed one")
	})
	t.Run("a read that its caller stopped counts for nothing", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		stopped, stop := context.WithCancel(t.Context())
		stop()
		rig.read(stopped, nil, context.Canceled)
		require.Empty(t, rig.logged.Records())
	})
}
