#!/usr/bin/env bash
# people-ends-older.sh COMMIT: the broker of COMMIT and the tree's broker beside each other on one database, and the rows that the older one writes
set -uo pipefail
export GOMAXPROCS=8
x=$(mktemp -d)
git worktree add -q --detach "$x/older" "$1" || exit 1
go -C "$x/older/packages/envoy" build -tags cipher_test_time_unit -o "$x/older-broker" ./cmd/cipherd; rc=$?
printf 'ENDS_OLDER_BUILD_EXIT %d of %s\n' "$rc" "$(git -C "$x/older" rev-parse HEAD)"; [ "$rc" = 0 ] || exit 1
export OLDER_BROKER="$x/older-broker"
cat > packages/envoy/cmd/cipherd/zz_older_release_live_test.go <<'GO'
//go:build unix

package main

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestAnOlderReleaseBesideThisOne(t *testing.T) {
	s := newEndsStand(t)
	s.databaseURL = storetest.DatabaseURL(t)
	s.env = append(s.env, "BROKER_SERVICES="+registrarService+"="+podAccount)
	this, older := s.binary, os.Getenv("OLDER_BROKER")
	start := func(binary string) *brokerProcess {
		s.binary = binary
		return s.startWithoutAHub(t, s.databaseURL)
	}
	db := connectTo(t, s.databaseURL)
	version := func() int { return countRows(t, db, `select max(version) from broker_schema_migrations`) }
	old := start(older)
	t.Logf("ENDS_OLDER the older release leaves the database at version %d", version())
	callers := s.tradeBeforeTheEnds(t, old)
	pods := podBroker{t: t, base: "http://" + old.Addr, issuer: s.cluster, key: s.key, audience: enrolmentAudience}
	logIn := func(pod string) launcher {
		key := proofKey(t)
		request, err := record.Sign(key, pods.base, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: "example-host-" + pod, Service: registrarService}}, "", "", nil, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		status, answer := pods.post("/v1/launcher-credentials/token", nil, map[string]any{"token": mintPodToken(t, s.cluster, s.key, registrarAccount, enrolmentAudience, pod), "request": request})
		var login struct {
			CredentialID string `json:"credential_id"`
		}
		pods.decode(answer, &login)
		if status != http.StatusOK || login.CredentialID == "" {
			t.Fatalf("the login of the pod %s = %d %s", pod, status, answer)
		}
		return launcher{key: key, credentialID: login.CredentialID}
	}
	logIn(endedRegistrar)
	unended := logIn(unendedRegistrar)
	pods.enroll(unended, endedPod, podAccount, "")
	pods.enroll(unended, unendedPod, podAccount, "")
	for i, caller := range callers[2:] {
		thumbprint, err := proof.Thumbprint(&caller.key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		var id string
		if err := db.QueryRow(t.Context(), `select id::text from launcher_credentials where key_thumbprint = $1`, thumbprint).Scan(&id); err != nil {
			t.Fatal(err)
		}
		pods.enrolMachine(caller.key, id, fmt.Sprintf("example-box-%d", i+1))
	}
	var rows string
	if err := db.QueryRow(t.Context(), `select jsonb_pretty(jsonb_build_object(
		'launcher_credentials', (select jsonb_agg(to_jsonb(l) order by created_at) from launcher_credentials l),
		'enrollments', (select jsonb_agg(to_jsonb(e) order by created_at) from enrollments e),
		'oauth_access_tokens', (select jsonb_agg(to_jsonb(a)) from oauth_access_tokens a)))`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("OLDER_ROWS"), []byte(rows+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	latest := start(this)
	t.Logf("ENDS_OLDER this release takes the database to version %d", version())
	s.requireDecides(t, "this release, before the ends", latest, callers, false)
	s.requireDecides(t, "the older release beside it, before the ends", old, callers, false)
	reader := accountToken(t, s.cluster, s.key, apiAccount)
	read := func(broker *brokerProcess, token string) map[string]any {
		_, answer := newPlainBroker(broker.Addr).introspect(t, token, reader)
		delete(answer, "valid_for")
		return answer
	}
	for _, caller := range callers {
		token := newLiveBroker(latest.Addr, caller.key).exchanged(t, caller.form(t))
		if was, is := read(old, token), read(latest, token); was["active"] != true || fmt.Sprint(was) != fmt.Sprint(is) {
			t.Errorf("a token that this release made for %s reads %v at the older one and %v at this one", caller.name, was, is)
		} else {
			t.Logf("ENDS_OLDER the older release reads this one's token for %s as this one does", caller.name)
		}
	}
	s.storeEnds(t)
	s.requireDecides(t, "this release", latest, callers, true)
	for _, caller := range callers {
		token := newLiveBroker(old.Addr, caller.key).exchanged(t, caller.form(t))
		if was, is := read(old, token)["active"], read(latest, token)["active"]; was != true || is != !caller.ends {
			t.Errorf("a token that the older release made for %s after the ends is live at the older one: %v, and at this one: %v", caller.name, was, is)
		} else {
			t.Logf("ENDS_OLDER the older release goes on to serve %s, and this one serves its token: %v", caller.name, is)
		}
	}
	stopBroker(t, old)
	old = start(older)
	if status, answer := newLiveBroker(old.Addr, callers[1].key).exchange(t, callers[1].form(t)); status != http.StatusOK {
		t.Errorf("a trade at an older release that starts on this one's database = %d %v", status, answer)
	}
	t.Logf("ENDS_OLDER the older release starts on the database at version %d", version())
}
GO
export OLDER_ROWS="$x/rows.json"
go -C packages/envoy test -count=1 -timeout 12m -v -run '^TestAnOlderReleaseBesideThisOne$' ./cmd/cipherd > "$x/out" 2>&1; rc=$?
grep -E 'ENDS_OLDER|^\s*[a-z_]+_test.go:[0-9]+: (a |this |the )|^#|^packages|\.go:[0-9]+:[0-9]+:|FAIL|^ok|^--- ' "$x/out" | cut -c1-600
[ "$rc" = 0 ] || tail -60 "$x/out" | cut -c1-600
echo ENDS_ROWS_BEGIN; [ -f "$x/rows.json" ] && cat "$x/rows.json"; echo ENDS_ROWS_END
printf 'ENDS_OLDER_EXIT %d\n' "$rc"; exit "$rc"
