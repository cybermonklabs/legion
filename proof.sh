#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; W=$(mktemp -d)
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
v() { echo "== vet $1 $2 $3"; (cd "$1" && go vet $2 $3 2>&1) | grep -vE '^#|downloading' | cut -c1-260 | head -20; echo "exit ${PIPESTATUS[0]}"; }
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: |cannot use|undefined|DATA RACE|no test files' | grep -v 'no test files' | cut -c1-330 | head -${1:-50}; }
echo "== gofmt [$(gofmt -l packages/envoy/natsgrant packages/envoy/consumernames packages/envoy/internal/cipher/natscallout packages/daemon/internal/intake packages/daemon/internal/daemon | tr '\n' ' ')]"
v packages/envoy "" ./...; v packages/envoy "-tags testhooks" ./...; v packages/daemon "" ./...; v packages/daemon "-tags e2e" "./internal/daemon ./internal/intake"; v packages/envoy/infra "" ./...
echo "== envoy, race"; (cd packages/envoy && go test -race -vet=off -count=1 -timeout 1800s ./natsgrant/... ./natslevel/... ./consumernames/... ./natslayout/... ./internal/cipher/natscallout/... ./internal/testnats/... 2>&1) | f 60
echo "== intake, race"; (cd packages/daemon && go test -race -vet=off -count=1 -timeout 1800s ./internal/intake 2>&1) | f
echo "== the daemon's tests of its login"; T=$(cd packages/daemon/internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+' servicetoken_test.go nats_permissions_test.go | sed 's/func //' | paste -sd'|'); (cd packages/daemon && go test -vet=off -count=1 -timeout 1500s ./internal/daemon -run "^($T)\$" -v 2>&1) | grep -aE '^--- (PASS|FAIL|SKIP)|^(ok|FAIL|panic)' | sed -E 's/ \([0-9.]+s\)//' | sort | uniq -c
echo "== infra"; (cd packages/envoy/infra && go test -vet=off -count=1 -timeout 1800s ./core ./gcp ./census ./render/... 2>&1) | f 40
echo "== control: the row is back"
python3 - <<'P'
p='packages/envoy/natsgrant/daemon.go'; s=open(p).read()
a='		{Name: name(consumernames.DaemonWake), Filter: bus.LegionWakeTopic'; assert s.count(a)==1
open(p,'w').write(s.replace(a,'		{Name: name(consumernames.DaemonGitHub), Filter: contracts.GithubTopicPrefix + ">", Intake: true, Probe: true},\n'+a))
P
(cd packages/envoy && go test -vet=off -count=1 ./natsgrant ./internal/cipher/natscallout -run 'TestAScopedDaemonReadsOfGitHubTheRepositoryCacheAlone|TestDaemonDashGrantUsesTheVerifiedAccountsExchangeProjects' 2>&1) | f 12; (cd packages/daemon && go test -vet=off -count=1 ./internal/intake -run '^TestADaemonsOwnLoginReadsNoGitHubNotificationButTheRepositoryCaches$' 2>&1) | f 24; git checkout -q -- packages/envoy/natsgrant/daemon.go
echo "== control: the name leaves the protected list"
python3 - <<'P'
import re
p='packages/envoy/consumernames/family.go'; s=open(p).read()
i=s.index('func DaemonDurables('); j=s.index('for kind := range daemonKinds {\n',i)+len('for kind := range daemonKinds {\n')
open(p,'w').write(s[:j]+'		if DaemonConsumerKind(kind) == DaemonGitHub {\n			continue\n		}\n'+s[j:])
P
(cd packages/envoy && go test -vet=off -count=1 -timeout 900s ./natsgrant ./internal/cipher/natscallout 2>&1) | f 16; (cd packages/daemon && go test -vet=off -count=1 ./internal/intake -run '^TestProtectedConsumerNamesHoldEachDaemonDurable$' 2>&1) | f 8
echo "== end"
