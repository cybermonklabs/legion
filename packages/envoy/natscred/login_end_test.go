package natscred_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
)

const listenerAccount = "system:serviceaccount:example-ns:example-listener"

func startListenerHub(t *testing.T, share func() float64) *testnatscallout.Hub {
	t.Helper()
	return testnatscallout.Start(t, "listener/example-hub/*="+listenerAccount, func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		caller, err := readPlatformToken(raw)
		return caller.Account.Address, false, caller.IssuedAt, caller.Expiry, err
	}, func(_ testing.TB, deps *natscallout.Deps) { deps.LoginShare = share })
}

// serviceTokenFile is the token file of a service, which put replaces as the kubelet does.
type serviceTokenFile string

func newServiceTokenFile(t *testing.T, token string) serviceTokenFile {
	t.Helper()
	file := serviceTokenFile(filepath.Join(t.TempDir(), "token"))
	file.put(t, token)
	return file
}

func (f serviceTokenFile) put(t *testing.T, token string) {
	t.Helper()
	next := string(f) + ".next"
	require.NoError(t, os.WriteFile(next, []byte(token), 0o600))
	require.NoError(t, os.Rename(next, string(f)))
}

func (f serviceTokenFile) dial(t *testing.T, hub *testnatscallout.Hub, name string) *nats.Conn {
	t.Helper()
	conn, err := bus.Dial(name, []string{hub.URL()}, func(variable string) (string, bool) {
		return string(f), variable == natscred.ServiceTokenFileEnvVar
	})
	require.NoError(t, err, "the hub refused %s:\n%s", name, hub.ServiceLog())
	t.Cleanup(conn.Close)
	return conn
}

func presentations(hub *testnatscallout.Hub, token string) int {
	return len(slices.DeleteFunc(hub.Tokens(), func(each string) bool { return each != token }))
}

func TestCopiesWhoseTokensEndTogetherSignInApartAndARunningRequestIsAnswered(t *testing.T) {
	t.Parallel()
	const tokenLeft = 5 * time.Minute
	drawn := make(chan float64, 2)
	drawn <- 3 / tokenLeft.Seconds()
	drawn <- 5 / tokenLeft.Seconds()
	close(drawn)
	hub := startListenerHub(t, func() float64 {
		if share, first := <-drawn; first {
			return share
		}
		return 1
	})
	now := time.Now()
	first, later := platformToken(listenerAccount, now.Add(tokenLeft)), platformToken(listenerAccount, now.Add(time.Hour))
	file := newServiceTokenFile(t, first)
	copies := []*nats.Conn{file.dial(t, hub, "one"), file.dial(t, hub, "other")}
	ended := make([]<-chan nats.Status, len(copies))
	for i, conn := range copies {
		ended[i] = conn.StatusChanged(nats.RECONNECTING)
	}

	const subject = "notifications.agent.ses_login_end"
	admin := hub.Admin(t)
	taken, err := admin.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, admin.Flush())
	type answer struct {
		message *nats.Msg
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		message, err := copies[0].RequestWithContext(testwait.Context(t), subject, nil)
		answered <- answer{message, err}
	}()
	request, err := taken.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)

	file.put(t, later)
	ends := make([]int64, len(copies))
	for i := range copies {
		_, ok := testwait.Within(ended[i], 15*time.Second)
		require.True(t, ok, "the hub did not end the login of copy %d after the share that the auth service drew", i)
		ends[i] = time.Now().Unix()
	}
	require.NotEqual(t, ends[0], ends[1], "both copies were away in one second")
	testwait.Eventually(t, "both copies to sign in with the later token", func() bool {
		return presentations(hub, later) >= len(copies) && copies[0].IsConnected() && copies[1].IsConnected()
	})
	require.Equal(t, len(copies), presentations(hub, later), "a copy signed in while its login lasted")
	require.NoError(t, copies[0].FlushWithContext(testwait.Context(t)))
	require.NoError(t, request.Respond([]byte("the answer")))
	got := testwait.Receive(t, "the answer to the request that waited", answered)
	require.NoError(t, got.err, "the request that waited while the token was renewed")
	require.Equal(t, "the answer", string(got.message.Data))
}

func TestAServiceComesBackOnceItsExpiredTokenIsReplaced(t *testing.T) {
	t.Parallel()
	hub := startListenerHub(t, nil)
	file := newServiceTokenFile(t, platformToken(listenerAccount, time.Now().Add(3*time.Second)))
	conn := file.dial(t, hub, "listener")
	testwait.Eventually(t, "two sign-ins with the expired token to be refused", func() bool { return hub.Refused(t, "token_not_live") >= 2 })
	require.False(t, conn.IsConnected(), "the hub kept a login past its token's expiry")
	require.False(t, conn.IsClosed(), "the service gave up")

	later := platformToken(listenerAccount, time.Now().Add(time.Hour))
	file.put(t, later)
	testwait.Eventually(t, "the service to come back with the later token", conn.IsConnected)
	require.Equal(t, 1, presentations(hub, later))
}
