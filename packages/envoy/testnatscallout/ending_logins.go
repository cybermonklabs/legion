package testnatscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	endingAccount = "system:serviceaccount:example-ns:example-service"
	loginLife     = 2 * time.Second
	tokenLife     = 50 * time.Minute
)

// ServiceToken is an unsigned service token of account that outlives any test, issued at issued, and
// the file that holds it.
func ServiceToken(t testing.TB, account string, issued time.Time) (token, file string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"sub": account, "iat": issued.Unix(), "exp": issued.Add(tokenLife).Unix()})
	if err != nil {
		t.Fatalf("testnatscallout: write the service's token: %v", err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	token = encode([]byte(`{"alg":"none"}`)) + "." + encode(payload) + ".unsigned"
	file = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatalf("testnatscallout: write the service's token: %v", err)
	}
	return token, file
}

// EndingLogins is a hub that lists one service and ends each of its logins two seconds after it
// admits it, as the auth service ends one at its bound. The service's token outlives the test, so
// only the server ends the connection and natscred's keeper never renews it.
type EndingLogins struct {
	*Hub
	TokenFile string

	admitted atomic.Int64
}

// StartEndingLogins starts the hub. Its one service is listed as entry, a BROKER_NATS_SERVICES
// entry without its account.
func StartEndingLogins(t testing.TB, entry string) *EndingLogins {
	t.Helper()
	issued := time.Now().Truncate(time.Second)
	token, file := ServiceToken(t, endingAccount, issued)
	ending := &EndingLogins{TokenFile: file}
	ending.Hub = Start(t, entry+"="+endingAccount, func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		if raw != token {
			return "", false, time.Time{}, time.Time{}, errors.New("not the token of the hub's one service")
		}
		ending.admitted.Add(1)
		return endingAccount, false, issued, time.Now().Add(loginLife), nil
	})
	return ending
}

// Environment names the service's token file and nothing else.
func (e *EndingLogins) Environment(name string) (string, bool) {
	if name == natscred.ServiceTokenFileEnvVar {
		return e.TokenFile, true
	}
	return "", false
}

// Holds reports whether the hub has an open connection of that name, for a program that does not
// show its own.
func (e *EndingLogins) Holds(name string) bool {
	connections, err := e.server.Connz()
	if err != nil {
		return false
	}
	for _, connection := range connections.Conns {
		if connection.Name == name {
			return true
		}
	}
	return false
}

// RequireBackAfterTwoCuts fails the test unless the program is connected again after each of the
// next two logins that the hub ends, and logs how long each cut left it without a connection.
func (e *EndingLogins) RequireBackAfterTwoCuts(t testing.TB, connected func() bool) {
	t.Helper()
	testwait.Eventually(t, "the program's first connection", connected)
	for cut := 1; cut <= 2; cut++ {
		admitted := e.admitted.Load()
		var lost time.Time
		gap := testwait.UntilPolling(t, time.Millisecond, fmt.Sprintf("the program to be connected again after the hub ended login %d", cut), func() (time.Duration, bool) {
			if !connected() {
				if lost.IsZero() {
					lost = time.Now()
				}
				return time.Since(lost), false
			}
			if e.admitted.Load() == admitted || lost.IsZero() {
				return 0, false
			}
			return time.Since(lost), true
		})
		t.Logf("cut %d left the program without a connection for %s", cut, gap.Round(time.Millisecond))
	}
}
