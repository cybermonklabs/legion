#!/usr/bin/env bash
# people-final813-quick.sh: the changed packages, the real broker with each form of the sign-in's domain, and the red run of the check that the join had dropped
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher; F=packages/envoy/cmd/cipherd/login_database_live_test.go
go -C packages/envoy test -tags testhooks -count=1 ./internal/oidc $C/config $C/projectaccess $C/natscallout >/tmp/o.log 2>&1; rc=$?; [ $rc = 0 ] || bad=1
grep -aE '^(ok|FAIL|panic)|--- FAIL' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-400 | tail -40; echo "QUICK_PACKAGES_EXIT $rc"
cat > packages/envoy/cmd/cipherd/probe813_test.go <<'GO'
package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestProbe813SignInDomain(t *testing.T) {
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	for _, domain := range []string{"example.com", "Example.com", "example.com.", "INTRANET", " example.com ", "b\u00fccher.example", "xn--bcher-kva.example", "xn--b\u00fccher-.example"} {
		p := startBroker(t, brokerOptions{Binary: s.binary, Env: s.envWithoutAHub("BROKER_SIGNIN_DOMAIN=" + domain)})
		t.Logf("STARTS %+q at %s", domain, p.Addr)
	}
	for _, domain := range []string{"", "xn--a.example", "xn--a", "example.com,second.example", "example..com", ".example.com", "example.com..", "exa_mple.com", "-example.com", "@example.com", "https://example.com", "example.com\u3002", "example", strings.Repeat("a", 64) + ".com"} {
		exit, out := startRefusedBroker(t, s.binary, s.envWithoutAHub("BROKER_SIGNIN_DOMAIN="+domain))
		for _, refusal := range recordsWith(out, "broker: fatal", nil) {
			t.Logf("REFUSED %+q exit %d: %v", domain, exit, refusal["error"])
		}
	}
}
GO
sed -i 's/"example", strings.Repeat/strings.Repeat/' packages/envoy/cmd/cipherd/probe813_test.go
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run '^TestProbe813SignInDomain$' ./cmd/cipherd >/tmp/p.log 2>&1; rc=$?; grep -aE 'STARTS|REFUSED|^--- |^(ok|FAIL|panic)|_test\.go:[0-9]+:[0-9]+: ' /tmp/p.log | cut -c1-300; echo "QUICK_BINARY_EXIT $rc"; [ $rc = 0 ] || bad=1
rm packages/envoy/cmd/cipherd/probe813_test.go
T='^(TestACopyWithoutAHubTellsEachSessionThePathThatACopyAtTheHubTells|TestDuringARestoreACopyWithoutAHubAnswersAsACopyAtTheHub)$'
live() { go -C packages/envoy test -tags testhooks -count=1 -v -timeout 15m -run "$T" ./cmd/cipherd >/tmp/l.log 2>&1; rc=$?; grep -aE '^ *--- (PASS|FAIL)|^(ok|FAIL|panic)|was refused at the hub' /tmp/l.log | cut -c1-260; echo "QUICK_$1_EXIT $rc"; }
live GREEN; [ $rc = 0 ] || bad=1
M=packages/envoy/cmd/cipherd/main.go; cp $M /tmp/main.go; cp $F /tmp/live.go
sed -i 's/^	provider, err := oauth.New(oauth.Config{$/	if cfg.NATS.Enabled() {\n		cfg.AccessTokenSeconds = 1\n	}\n&/' $M; cmp -s $M /tmp/main.go && { echo "the red edit did not apply"; bad=1; }
live NEW_TEST_WITH_A_DEAD_TOKEN_OF_THE_HUBS_COPY; [ $rc != 0 ] || bad=1
sed -i -e '/p\.admitted(t, fromHub/d' -e 's/token, fromHub := p/token, _ := p/' $F; cmp -s $F /tmp/live.go && { echo "the old test did not come back"; bad=1; }
live OLD_TEST_WITH_A_DEAD_TOKEN_OF_THE_HUBS_COPY
cp /tmp/main.go $M; cp /tmp/live.go $F
echo "QUICK_EXIT $bad"; exit $bad
