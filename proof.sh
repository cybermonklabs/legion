#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); cd packages/envoy
f() { grep -aE '^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)|_test\.go:[0-9]+: |^\s+Error( Trace)?:|Messages:|cannot use|undefined' | cut -c1-420 | head -${1:-40}; }
echo "== gofmt, vet"; gofmt -l natsgrant; go vet ./natsgrant; echo "exit $?"; go vet -tags testhooks ./natsgrant; echo "exit $?"
echo "== the listener's login on a real server, the name of the left reader among the rows"
go test -race -vet=off -count=3 -timeout 900s ./natsgrant -run '^TestProtectedConsumerServerListenerDaemonAndRetention$' -v 2>&1 | grep -aE 'github|^--- |^(ok|FAIL)|Error' | cut -c1-300 | head -20
cat > internal/cipher/natscallout/zz_test.go <<'G'
//go:build unix

package natscallout

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	boot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestZZOtherLogins(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	settings := serviceSettings(t, url, keys)
	var err error
	settings.Services, err = config.ParseNATSServices("daemon/-/-="+daemonAccount+" listener/example-hub/*="+listenerAccount+" webhook-listener/example-webhook/*="+webhookListenerAccount+" dispatch/example-dispatch/*=system:serviceaccount:dispatch:dispatch", boot.Settings{})
	require.NoError(t, err)
	settings.Protected = protectedInventory(t, []string{"ACME"}, []string{"example-hub", "example-webhook", "example-dispatch"})
	now := time.Now()
	token := func(account string) platformToken {
		return platformToken{account: account, issued: now, expiry: now.Add(time.Hour)}
	}
	a := newSession(t, "ses_a", 15*time.Minute)
	startServiceWith(t, settings, Deps{
		Introspect: introspector(a),
		ServiceToken: serviceTokens(map[string]platformToken{"daemon": token(daemonAccount), "listener": token(listenerAccount),
			"webhook-listener": token(webhookListenerAccount), "dispatch": token("system:serviceaccount:dispatch:dispatch")}),
		DaemonProjects: func(string, string) ([]string, bool) { return []string{"ACME"}, true },
	}, Decide)
	conns := map[string]*nats.Conn{}
	conns["session"], err = connectSession(t, url, a, make(chan error, 64))
	require.NoError(t, err)
	for _, who := range []string{"listener", "webhook-listener", "dispatch"} {
		conns[who] = connectWith(t, url, nats.UserInfo(natscred.ServiceUser, who), "").Conn
	}
	conns["own daemon login"] = connectWith(t, url, nats.UserInfo(natscred.ServiceUser, "daemon"), natsgrant.InboxPrefix(daemonAccount)).Conn
	const on = "ENVOY_NOTIFICATIONS.legion-go-ACME-github"
	for who, conn := range conns {
		for _, subject := range []string{"$JS.API.CONSUMER.CREATE." + on, "$JS.API.CONSUMER.CREATE." + on + ".notifications.github.>", "$JS.API.CONSUMER.DURABLE.CREATE." + on,
			"$JS.API.CONSUMER.MSG.NEXT." + on, "$JS.ACK." + on + ".1.1.1.1.0", "$JS.API.CONSUMER.DELETE." + on, "$JS.API.CONSUMER.PAUSE." + on, "$JS.API.CONSUMER.RESET." + on} {
			require.NoError(t, errors.Join(conn.Publish(subject, []byte("{}")), conn.FlushTimeout(5*time.Second)))
			violation := conn.LastError()
			refused := errors.Is(violation, nats.ErrPermissionViolation) && strings.Contains(violation.Error(), `"`+subject+`"`)
			t.Logf("%s refused %s: %t", who, subject, refused)
			if !refused {
				t.Errorf("%s may publish %s", who, subject)
			}
		}
	}
}
G
echo "== other logins through the auth service"; go test -vet=off -count=1 -timeout 600s ./internal/cipher/natscallout -run '^TestZZOtherLogins$' -v 2>&1 | f 60
echo "== mutant B: the name leaves the protected list"
python3 - <<'P'
p='consumernames/family.go'; s=open(p).read(); a='\tfor kind := range daemonKinds {\n\t\tnames'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'\tfor kind := range daemonKinds {\n\t\tif DaemonConsumerKind(kind) == DaemonGitHub {\n\t\t\tcontinue\n\t\t}\n\t\tnames'))
P
go test -vet=off -count=1 -timeout 900s ./natsgrant -run '^TestProtectedConsumerServerListenerDaemonAndRetention$' -v 2>&1 | f 20
go test -vet=off -count=1 -timeout 600s ./internal/cipher/natscallout -run '^TestZZOtherLogins$' -v 2>&1 | grep -aE 'may publish|^--- |^(ok|FAIL)|undefined' | cut -c1-200 | head -40
echo "== end"
