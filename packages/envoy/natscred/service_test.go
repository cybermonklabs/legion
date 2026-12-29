package natscred_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func watchReconnects(count *atomic.Int64) (<-chan struct{}, nats.Option) {
	first := make(chan struct{})
	return first, nats.ReconnectHandler(func(*nats.Conn) {
		if count.Add(1) == 1 {
			close(first)
		}
	})
}

func awaitReconnect(t *testing.T, reconnected <-chan struct{}, within time.Duration, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatalf("wait for %s: %v", what, ctx.Err())
	}
}

const stepdownAccount = "system:serviceaccount:example-ns:example-stepdown"

func userInfo(t *testing.T, option nats.Option) (string, string) {
	t.Helper()
	opts := nats.GetDefaultOptions()
	require.NoError(t, option(&opts))
	require.NotNil(t, opts.UserInfo, "the option sets no UserInfo handler")
	require.True(t, opts.IgnoreAuthErrorAbort, "the option does not retry a refused token")
	return opts.UserInfo()
}

func TestTheStepDownCredentialSendsUserStepDownAndTheReadersToken(t *testing.T) {
	require.Equal(t, "stepdown", natscred.StepDownUser)
	require.Equal(t, "service", natscred.ServiceUser)
	file := filepath.Join(t.TempDir(), "token")
	first := platformToken(stepdownAccount, time.Now().Add(time.Hour))
	require.NoError(t, os.WriteFile(file, []byte(first+"\n"), 0o600))
	reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")

	option := natscred.StepDown(reader)
	user, password := userInfo(t, option)
	require.Equal(t, natscred.StepDownUser, user)
	require.Equal(t, first, password)
	later := platformToken(stepdownAccount, time.Now().Add(50*time.Minute))
	require.NoError(t, os.WriteFile(file, []byte(later+"\n"), 0o600))
	user, password = userInfo(t, option)
	require.Equal(t, natscred.StepDownUser, user, "the next CONNECT")
	require.Equal(t, later, password, "the next CONNECT sent a token the reader no longer holds")

	t.Run("control: Service sends the user service", func(t *testing.T) {
		user, password := userInfo(t, natscred.Service(reader))
		require.Equal(t, natscred.ServiceUser, user)
		require.Equal(t, later, password)
	})
}

func TestServiceCredentialRetriesAfterRefusals(t *testing.T) {
	var asked atomic.Int64
	refuseTwice := func(_ context.Context, raw string) (identity.Caller, error) {
		if asked.Add(1) <= 2 {
			return identity.Caller{}, errors.New("the broker could not verify the token yet")
		}
		return readPlatformToken(raw)
	}
	rig := newRig(t, nil, refuseTwice)
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(platformToken(daemonAccount, time.Now().Add(time.Hour))), 0o600))
	retrying := []nats.Option{nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.ReconnectWait(50 * time.Millisecond), nats.Timeout(5 * time.Second)}

	nc, err := nats.Connect(rig.url, append(retrying, natscred.Service(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")))...)
	require.NoError(t, err)
	defer nc.Close()
	testwait.WithinPolling(t, 20*time.Second, 50*time.Millisecond, "the service's connection after two refusals", nc.IsConnected)
	require.GreaterOrEqual(t, asked.Load(), int64(3))

	t.Run("control: without IgnoreAuthErrorAbort", func(t *testing.T) {
		asked.Store(0)
		reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")
		closed := make(chan struct{})
		control, err := nats.Connect(rig.url, append(retrying,
			nats.UserInfoHandler(func() (string, string) { token, _ := reader.Read(); return natscred.ServiceUser, token }),
			nats.ClosedHandler(func(*nats.Conn) { close(closed) }))...)
		require.NoError(t, err)
		defer control.Close()
		select {
		case <-closed:
		case <-time.After(20 * time.Second):
			t.Fatalf("the control kept trying after the same refusal twice; connected: %t", control.IsConnected())
		}
		require.False(t, control.IsConnected())
	})
}

func TestIdentityNamesTheTokensAccount(t *testing.T) {
	account, err := natscred.Identity(platformToken(daemonAccount, time.Now().Add(time.Hour)))
	require.NoError(t, err)
	require.Equal(t, daemonAccount, account)
	_, err = natscred.Identity("not-a-jwt")
	require.Error(t, err)
}

// The CONNECT user check takes the users a service presents beside its platform token: service,
// stepdown, capture-read, role-service, audit-drill and audit-drill-control, the hold's census user,
// and an operator user, operator- and one account word of lower-case letters, digits and '_'. It
// takes no other name, ClickHouse's user among them, so a client naming another user never reaches
// the service entries. Which entry and which account admit a user is the auth service's to decide: a
// well-formed operator user that no step declares is refused there.
func TestTheConnectUserCheckTakesTheServiceUsers(t *testing.T) {
	t.Parallel()
	for user, want := range map[string]bool{
		"service":                 true,
		"stepdown":                true,
		"capture-read":            true,
		"Capture-read":            false,
		"role-service":            true,
		"Role-service":            false,
		"audit-drill":             true,
		"audit-drill-control":     true,
		"audit-read":              false,
		"audit-drill-":            false,
		"hold-census":             true,
		"operator-notifications":  true,
		"operator-rolesuccession": true,
		"operator-catchup_store":  true,
		"operator-nosuch":         true,
		"":                        false,
		"clickhouse":              false,
		"session":                 false,
		"operator":                false,
		"operator-":               false,
		"operator-Notifications":  false,
		"operator-a.b":            false,
		"operator-*":              false,
		"operator->":              false,
		"operator-a b":            false,
		"Operator-notifications":  false,
		"hold-census-2":           false,
		"Service":                 false,
		" service":                false,
		"stepdown ":               false,
	} {
		require.Equal(t, want, natscred.IsServiceUser(user), "IsServiceUser(%q)", user)
	}
}
