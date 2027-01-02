package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

func TestTheServiceStartsWithoutTheNativeServersUnlessTheyAreUnfit(t *testing.T) {
	t.Parallel()
	_, ofLog := testnats.Start(t)
	_, others := testnats.Start(t)
	_, public := testnats.User(t)
	_, closed := testnats.StartConfig(t, testnats.GrantedUsersConfig(testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}}), []string{"-js"}, false)
	for name, row := range map[string]struct {
		url       string
		hub, open error
		status    int
		says      string
	}{
		"they are away":              {"nats://" + testport.Refused(t), nil, nil, http.StatusOK, "without the native servers"},
		"they refuse the sign-in":    {closed, nil, nil, http.StatusOK, "Authorization Violation"},
		"they give no answer":        {others, nil, context.DeadlineExceeded, http.StatusOK, context.DeadlineExceeded.Error()},
		"their build cannot be read": {others, natsversion.ErrHubUnread, nil, http.StatusOK, natsversion.ErrHubUnread.Error()},
		"their build is refused":     {others, natsversion.ErrHubNotFixed, nil, http.StatusServiceUnavailable, natsversion.ErrHubNotFixed.Error()},
		"they lack a store":          {others, nil, nats.ErrBucketNotFound, http.StatusServiceUnavailable, nats.ErrBucketNotFound.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var dials atomic.Int64
			dial := func(context.Context) (*nats.Conn, error) {
				dials.Add(1)
				return nats.Connect(row.url, nats.NoReconnect())
			}
			shifts := inMemory(ofLog, roleservice.SideService)
			shifts.Hub = func(_ context.Context, conn *nats.Conn) error {
				if conn.ConnectedUrl() == row.url {
					return row.hub
				}
				return nil
			}
			shifts.Native = &NativeServers{
				Calls: dial, Stores: dial,
				Open: func(_ context.Context, opened roleservice.Stores, _, _ *nats.Conn, _ *rolestore.Seen, _ *roleservice.Signals, _ *slog.Logger) (roleservice.Stores, func(), error) {
					if row.open != nil {
						return roleservice.Stores{}, nil, fmt.Errorf("open a store: %w", row.open)
					}
					return opened, func() {}, nil
				},
			}
			logs := &logtest.Buffer{}
			base, _, _ := runShiftsLogging(t, shifts, slog.New(slog.NewJSONHandler(logs, nil)))
			awaitReady(t, base, row.status)
			testwait.Eventually(t, "the service to look for them several times", func() bool { return dials.Load() >= 6 })

			status, body := health(t, base, "/readyz")
			require.Equal(t, row.status, status, body.Error)
			log := "1"
			if status != http.StatusOK {
				log = "0"
				require.Contains(t, body.Error, row.says)
			}
			require.Contains(t, scrape(t, base), ServersMetric+`{set="log"} `+log+"\n")
			require.Contains(t, scrape(t, base), ServersMetric+`{set="native"} 0`+"\n")
			told := logs.Lines(row.says)
			require.Equal(t, 1, strings.Count(told, "\n"), "one line says why: %s", logs)
			require.Contains(t, told, `"level":"ERROR"`)
		})
	}
}

func TestTheServiceIsNotReadyWhileTheBuildOfTheNativeServersIsRefused(t *testing.T) {
	t.Parallel()
	_, ofLog := testnats.Start(t)
	_, ofNative := testnats.Start(t)
	var refused atomic.Bool
	var last atomic.Pointer[nats.Conn]
	dial := func(context.Context) (*nats.Conn, error) {
		conn, err := nats.Connect(ofNative, nats.NoReconnect())
		last.Store(conn)
		return conn, err
	}
	shifts := inMemory(ofLog, roleservice.SideService)
	shifts.Hub = func(_ context.Context, conn *nats.Conn) error {
		if refused.Load() && conn.ConnectedUrl() == ofNative {
			return natsversion.ErrHubNotFixed
		}
		return nil
	}
	shifts.Native = &NativeServers{
		Calls: dial, Stores: dial,
		Open: func(_ context.Context, opened roleservice.Stores, _, _ *nats.Conn, _ *rolestore.Seen, _ *roleservice.Signals, _ *slog.Logger) (roleservice.Stores, func(), error) {
			return opened, func() {}, nil
		},
	}
	base, _, _ := runShifts(t, shifts)
	serves := func(set, value string) bool {
		return strings.Contains(scrape(t, base), ServersMetric+`{set="`+set+`"} `+value+"\n")
	}
	awaitReady(t, base, http.StatusOK)
	require.True(t, serves("native", "1"))

	refused.Store(true)
	last.Load().Close()
	awaitReady(t, base, http.StatusServiceUnavailable)
	_, body := health(t, base, "/readyz")
	require.Contains(t, body.Error, natsversion.ErrHubNotFixed.Error())
	require.True(t, serves("log", "1"))
	require.True(t, serves("native", "0"))

	refused.Store(false)
	awaitReady(t, base, http.StatusOK)
	testwait.Eventually(t, "the native servers to serve again", func() bool { return serves("native", "1") })
}

func TestAShiftStartsWithoutTheNativeServersBeforeTheLastLoginEnds(t *testing.T) {
	t.Parallel()
	const life = 8 * time.Second
	_, ofLog := testnats.Start(t)
	_, ofNative := testnats.Start(t)
	untilItsEnd := func(context.Context) (*nats.Conn, error) {
		conn, err := nats.Connect(ofLog, nats.NoReconnect())
		if err == nil {
			time.AfterFunc(life, conn.Close)
		}
		return conn, err
	}
	var dials atomic.Int64
	refusesTheNext := func(context.Context) (*nats.Conn, error) {
		if dials.Add(1) > 2 {
			return nil, nats.ErrAuthorization
		}
		return nats.Connect(ofNative, nats.NoReconnect())
	}
	shifts := inMemory(ofLog, roleservice.SideService)
	shifts.Calls, shifts.Stores, shifts.Left = untilItsEnd, untilItsEnd, leaves(life)
	shifts.Native = &NativeServers{
		Calls: refusesTheNext, Stores: refusesTheNext,
		Open: func(_ context.Context, opened roleservice.Stores, _, _ *nats.Conn, _ *rolestore.Seen, _ *roleservice.Signals, _ *slog.Logger) (roleservice.Stores, func(), error) {
			return opened, func() {}, nil
		},
	}
	base, _, _ := runShifts(t, shifts)
	awaitReady(t, base, http.StatusOK)
	by, request := newSession(t, ofLog, sender, named("INFRA")), encoded(t, sendOf(t, "publish.one", named("INFRA"), nil))
	for began := time.Now(); time.Since(began) < life+time.Second; testwait.Pause(10 * time.Millisecond) {
		if _, err := by.ask(t, request); err != nil {
			t.Fatalf("%v after the first login a send hears %v", time.Since(began), err)
		}
	}
	require.Greater(t, dials.Load(), int64(2), "no later shift asked for the native servers")
}

func TestAStopWhileTheNativeServersComeBackLeavesNoConnection(t *testing.T) {
	t.Parallel()
	_, ofLog := testnats.Start(t)
	_, ofNative := testnats.Start(t)
	for _, moment := range []string{"the dial of the calls", "the dial of the stores", "the open", "the end of the open"} {
		t.Run(moment, func(t *testing.T) {
			t.Parallel()
			var back atomic.Bool
			var stop context.CancelFunc
			reaches := func(at string) {
				if at == moment {
					stop()
				}
			}
			var mu sync.Mutex
			var conns []*nats.Conn
			dials := func(at string) func(context.Context) (*nats.Conn, error) {
				return func(context.Context) (*nats.Conn, error) {
					if !back.Load() {
						return nil, errors.New("the native servers are away")
					}
					reaches(at)
					conn, err := nats.Connect(ofNative, nats.NoReconnect())
					mu.Lock()
					defer mu.Unlock()
					conns = append(conns, conn)
					return conn, err
				}
			}
			var open atomic.Int64
			shifts := inMemory(ofLog, roleservice.SideService)
			shifts.Native = &NativeServers{
				Calls: dials("the dial of the calls"), Stores: dials("the dial of the stores"),
				Open: func(_ context.Context, opened roleservice.Stores, _, _ *nats.Conn, _ *rolestore.Seen, _ *roleservice.Signals, _ *slog.Logger) (roleservice.Stores, func(), error) {
					reaches("the open")
					defer reaches("the end of the open")
					open.Add(1)
					return opened, func() { open.Add(-1) }, nil
				},
			}
			base, ends, ended := runShifts(t, shifts)
			stop = ends
			awaitReady(t, base, http.StatusOK)
			back.Store(true)
			require.NoError(t, testwait.Receive(t, "the service to stop", ended))
			require.NotEmpty(t, conns)
			for _, conn := range conns {
				require.True(t, conn.IsClosed())
			}
			require.Zero(t, open.Load(), "stores stay open")
		})
	}
}
