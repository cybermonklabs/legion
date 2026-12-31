#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
git worktree add -q $W/old HEAD~2 && (cd $W/old/packages/envoy && go build -o $W/old-listener ./cmd/listener) && export ENVOY_LISTENER_OLD_BINARY=$W/old-listener; ls -la $W/old-listener
cd packages/envoy
cat > internal/bus/zz_test.go <<'G'
package bus

import "testing"

func BenchmarkZZStreamCaptures(b *testing.B) {
	for _, topic := range []string{"notifications.agent.ses_a", "notifications.legion.infra.wake", "notifications.envoy.github_rate._none.x", "private.PUB.notifications.legion.wake", "notifications.role.INFRA.reviewer"} {
		b.Run(topic, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				StreamCaptures(topic)
			}
		})
	}
}
G
echo "== cost, this build"; go test -vet=off -run '^$' -bench ZZStreamCaptures -benchtime 300ms -count 3 ./internal/bus 2>&1 | grep Benchmark
cp internal/bus/zz_test.go $W/old/packages/envoy/internal/bus/; echo "== cost, base"; (cd $W/old/packages/envoy && go test -vet=off -run '^$' -bench ZZStreamCaptures -benchtime 300ms -count 3 ./internal/bus 2>&1 | grep Benchmark)
echo "== C10b the public branch reads a pattern"; python3 - <<'Q'
p='internal/bus/stream.go'; s=open(p).read(); a='\t"notifications.team.>",\n'
assert s.count(a)==1; open(p,'w').write(s.replace(a,a+'\t"notifications.*.probe",\n'))
Q
go test -vet=off -count=1 ./internal/bus -v -run '^TestStreamCapturesAgreesWithTheNATSRulesOnEachStoredSubject$' 2>&1 | grep -aE '^--- |_test.go:|^(ok|FAIL)' | cut -c1-300; git checkout -q -- internal/bus/stream.go
echo "== C10c the private branch gone"; python3 - <<'Q'
p='internal/bus/stream.go'; s=open(p).read(); a='if strings.HasPrefix(subject, contracts.PrivatePrefix) {\n\t\t\tif takes'
assert s.count(a)==1; open(p,'w').write(s.replace(a,'if false {\n\t\t\tif takes'))
Q
go test -vet=off -count=1 ./internal/bus -v -run '^TestStreamCaptures' 2>&1 | grep -aE '^--- |_test.go:|^(ok|FAIL)' | cut -c1-300; git checkout -q -- internal/bus/stream.go
echo "== captures tests"; go test -vet=off -count=1 ./internal/bus -v -run '^TestStreamCaptures' 2>&1 | grep -aE '^--- |_test.go:|^(ok|FAIL)' | cut -c1-300
echo "== the released-build row, base beside base"; (cd $W/old/packages/envoy && go test -vet=off -tags 'multiprocess testhooks' -count=1 -timeout 1500s ./cmd/listener -v -run '^TestTwoBuildsTheFirstRollFromTheReleasedBuildSkipsOrDoublesNoMessage$' 2>&1 | grep -aE '^    --- FAIL|^--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: (timed|released listener has)' | cut -c1-260)
echo "== end"
