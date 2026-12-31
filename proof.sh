#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)|_test\.go:[0-9]+: |^\s+Error( Trace)?:|Messages:|cannot use|undefined|^\s*(expected|actual)\s*:' | cut -c1-420 | head -${1:-40}; }
grant() { (cd $R/packages/envoy && go test -vet=off -count=1 -timeout 600s ./natsgrant -run "$1" -v 2>&1 | f ${2:-40}); }
callout() { (cd $R/packages/envoy && go test -vet=off -count=1 -timeout 600s ./internal/cipher/natscallout -run "$1" -v 2>&1 | f ${2:-40}); }
intake() { (cd $R/packages/daemon && go test -vet=off -count=1 -timeout 600s ./internal/intake -run "$1" -v 2>&1 | f ${2:-60}); }
OWN='^TestADaemonsOwnLoginReadsNoGitHubNotificationButTheRepositoryCaches$'
ROWS='^(TestEveryDaemonGrantRowIsAcceptedByFreshNaming|TestAScopedDaemonReadsOfGitHubTheRepositoryCacheAlone|TestEarlyFamilyExports|TestGrantsListsTheScopedDaemonGrants|TestTheStreamCarriesWhatEachOfADaemonsIntakeConsumersFilters)$'
LEVEL='^(TestLoginLevelRecord.*)$'
echo "== the change: rows and levels"; grant "$ROWS|$LEVEL|^TestProtectedConsumer" 60 | grep -vE '^\s+--- PASS'
echo "== the change: auth service"; callout "^TestDaemonDashGrantUsesTheVerifiedAccountsExchangeProjects$|$LEVEL|^TestAScopedDaemonReadsEachSubject|^TestLoginSizeMeasuresADaemon" 60
echo "== the change: live login, 5 times"; (cd packages/daemon && go test -race -vet=off -count=5 -timeout 900s ./internal/intake -run "$OWN" -v 2>&1 | f 60)
echo "== the change: neighbours"; intake '^(TestScopedDaemonFreshConnectionOpensOnlyItsGeneration|TestProtectedConsumerNamesHoldEachDaemonDurable|TestScopedDaemonIntakePreservesBacklogAndReadsNoStreamInfo|TestAStartDeletesTheConsumersOfItsEarlierReleasesAndNoOther|TestTheConsumersRunUnderTheAuthServicesDaemonGrant)$'
echo "== who may delete a reader that is left"
cat > packages/envoy/natsgrant/zz_test.go <<'G'
package natsgrant_test

import (
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestZZDelete(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"ACME"}, []string{"m"})
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"ACME"}, "a")
	if err != nil {
		t.Fatal(err)
	}
	may := func(who string, p natsgrant.Permissions) {
		for _, name := range []string{"legion-go-ACME-github", "legion-go-ACME-github~0123456789abcdefghijkl", "legion-go-ACME-dispatch-server"} {
			t.Logf("%s may delete %s: %t", who, name, !natsgrant.PassesFamily(p, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS."+name))
		}
	}
	may("wide daemon", pc.Deny(natsgrant.Daemon(), natsgrant.DaemonOwner()))
	may("own daemon login", pc.Deny(scoped, natsgrant.DaemonOwner()))
	may("shared listener", pc.Deny(natsgrant.Listener("m", nil), natsgrant.SessionListenerOwner("m")))
	for _, phase := range natsgrant.OperatorPhases() {
		may("operator "+string(phase), pc.Deny(natsgrant.Operator(phase), natsgrant.OperatorOwner(phase)))
	}
}
G
grant '^TestZZDelete$' 40; rm packages/envoy/natsgrant/zz_test.go

echo "== mutant A: the row's rights are back"
python3 - <<'P'
p='packages/envoy/natsgrant/daemon.go'; s=open(p).read(); a='\t\t{Name: name(consumernames.DaemonWake), '; assert s.count(a)==1
open(p,'w').write(s.replace(a,'\t\t{Name: name(consumernames.DaemonGitHub), Filter: contracts.GithubTopicPrefix + ">", Intake: true, Probe: true},\n'+a))
P
grant "$ROWS|$LEVEL" 40; callout "^TestDaemonDashGrantUsesTheVerifiedAccountsExchangeProjects$" 12; intake "$OWN" 40
git checkout -q -- packages/envoy/natsgrant/daemon.go

echo "== mutant B: the name leaves the protected list"
python3 - <<'P'
p='packages/envoy/consumernames/family.go'; s=open(p).read(); a='\tfor kind := range daemonKinds {\n\t\tnames'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'\tfor kind := range daemonKinds {\n\t\tif DaemonConsumerKind(kind) == DaemonGitHub {\n\t\t\tcontinue\n\t\t}\n\t\tnames'))
P
grant "$LEVEL|^TestProtectedConsumerGrantsDenyEachNameTheOwnerDoesNotOwn$" 400 | grep -E '^--- |^    --- FAIL|^(ok|FAIL)' | head -60; callout "$LEVEL" 12; intake '^TestProtectedConsumerNamesHoldEachDaemonDurable$' 12
git checkout -q -- packages/envoy/consumernames/family.go

echo "== mutant C: the wide login is refused the name"
python3 - <<'P'
p='packages/envoy/natsgrant/protected.go'; s=open(p).read(); a='\t\tif name.family == consumerDaemon {'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'\t\tif name.family == consumerDaemon && !strings.Contains(name.forms[3], "-github") {'))
P
grant "$LEVEL" 12; callout "$LEVEL" 12; intake "$OWN" 30
git checkout -q -- packages/envoy/natsgrant/protected.go

echo "== question D: the own login is no longer exempt from the name, and the wide one is"
python3 - <<'P'
p='packages/envoy/natsgrant/level.go'; s=open(p).read(); a='return builderOwner(builder, name.key)'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'return !(builder == "WithinProjects(Daemon)" && strings.Contains(name.forms[3], "-github")) && builderOwner(builder, name.key)'))
P
grant "$LEVEL" 24; callout "$LEVEL" 12
git checkout -q -- packages/envoy/natsgrant/level.go; git status --short | head -5
echo "== end"
