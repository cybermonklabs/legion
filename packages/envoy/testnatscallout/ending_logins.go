package testnatscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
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

// EndingLogins is a hub that lists one service and gives each login a two-second lifetime on the
// server's whole-second clock. The service's token outlives the test, so only the server ends the
// connection and natscred's keeper never renews it.
type EndingLogins struct {
	*Hub
	TokenFile string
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
		return endingAccount, false, issued, time.Now().Add(loginLife).Truncate(time.Second), nil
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

// Holds reports whether the hub has admitted a connection of that name and still has it, for a
// program that does not show its own. The hub also lists a login that the auth service still judges,
// under the user it presented, which the auth service's answer replaces.
func (e *EndingLogins) Holds(name string) bool {
	_, holds := e.login(name)
	return holds
}

func sameClient(connected, name string) bool {
	build, found := strings.CutPrefix(connected, name)
	return found && (build == "" || strings.HasPrefix(build, " legion@"))
}

func (e *EndingLogins) login(name string) (id uint64, holds bool) {
	connections, err := e.server.Connz()
	if err != nil {
		return 0, false
	}
	for _, connection := range connections.Conns {
		if sameClient(connection.Name, name) && !natscred.IsServiceUser(connection.AuthorizedUser) {
			id, holds = max(id, connection.Cid), true
		}
	}
	return id, holds
}

// RequireBackAfterTwoCuts fails the test unless the program's connection of that name is back after
// each of the next two logins of it that the hub ends, and logs the time from the last look that
// found it connected to the first one after the hub admitted it again, so a cut between two looks
// counts too.
func (e *EndingLogins) RequireBackAfterTwoCuts(t testing.TB, name string, connected func() bool) {
	t.Helper()
	testwait.Eventually(t, "the program's first connection", connected)
	for cut := 1; cut <= 2; cut++ {
		ending, held := testwait.Until(t, "the hub to hold the connection "+name, func() (uint64, bool) { return e.login(name) }), time.Now()
		gap := testwait.UntilPolling(t, time.Millisecond, fmt.Sprintf("the program to be connected again after the hub ended login %d", cut), func() (time.Duration, bool) {
			look, up := time.Now(), connected()
			if login, holds := e.login(name); !holds || login == ending {
				if up {
					held = look
				}
				return time.Since(held), false
			}
			back := connected()
			return time.Since(held), back
		})
		t.Logf("cut %d left the program without a connection for at most %s", cut, gap.Round(time.Millisecond))
	}
}
