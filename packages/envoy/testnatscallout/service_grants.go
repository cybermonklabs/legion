package testnatscallout

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	identityboot "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// ServiceGrants is what the auth service grants each kind of service whose entry names the machine machineID.
func ServiceGrants(t testing.TB, machineID string) map[string]natsgrant.Permissions {
	t.Helper()
	now := time.Now()
	granted := map[string]natsgrant.Permissions{}
	for _, kind := range config.NATSServiceKinds() {
		for _, scope := range []string{"*", "EXAMPLE"} {
			services, err := config.ParseNATSServices(string(kind)+"/"+machineID+"/"+scope+"="+endingAccount, identityboot.Settings{})
			if err != nil {
				continue
			}
			token := func(context.Context, string) (identity.Caller, error) {
				return identity.Caller{Account: services[0].Account, IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
			}
			decision, err := Decide(t.Context(), Deps{ServiceToken: token}, services, Request{User: natscred.ServiceUser, Password: "token", Received: time.Now()})
			if err != nil {
				t.Fatalf("testnatscallout: the grant of %s: %v", services[0].Text, err)
			}
			granted[string(kind)] = decision.Grant
		}
	}
	return granted
}
