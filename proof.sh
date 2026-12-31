#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
v() { grep -aE '^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)|_test\.go:[0-9]+: |^\s+Error:|Messages:|cannot use|undefined|declared and not used|imported and not used' | cut -c1-420 | head -${1:-60}; }
cd packages/envoy
echo "== bus"; go test -vet=off -count=1 -timeout 900s ./internal/bus -v -run '^(TestStreamCarriedSubjectsAreMainsList|TestStreamCapturesReadsATopicLiterallyAndAllocatesNothing|TestStreamCapturesAgreesWithTheNATSRulesOnEachStoredSubject|TestEveryStoredSubjectPatternHasAFamily|TestEveryFamilyTheBusCarriesHasASubjectProjectRow|TestLoginLevelRecordListenerCapture|TestAStartCreatesItsRetentionDurableBeforeItWritesTheStream|TestTheMigrationListsEveryPageOfNamesAndAFailedPageFailsTheStart|TestRecordFollowsThatOverlapInPartTakeNoPrivateWake|TestAnOwningClientLeavesAStreamANewerGenerationStampedUntouched|TestReduceFilterSubjects)$' 2>&1 | v 80
echo "== listener"; go test -vet=off -tags testhooks -count=1 -timeout 900s ./cmd/listener -v -run '^(TestIsLegionWakeSubjectNamesEveryWakeSubjectAndNoOther|TestThePublishRouteRefusesEveryWakeSubject|TestEveryProjectsWakeSubjectIsRetainedByTheStream|TestAStartLeavesPrivateSubjectsOutOfClickHousesDurable|TestTheDurableAcknowledgesAPrivateProjectsWakeAndReportsNone|TestNoSessionFollowsAPrivateProjectsWake)$' 2>&1 | v 60
echo "== natsgrant"; go test -vet=off -count=1 -timeout 900s ./natsgrant -v -run '^TestHostWakeLaneServerRefusesTheHostUser$' 2>&1 | v 20
echo "== natscallout"; go test -vet=off -count=1 -timeout 900s ./internal/cipher/natscallout -v -run '^(TestTheHubAdmitsASessionThroughTheService|TestAScopedDaemonReadsEachSubjectOfItsWakesThroughItsOwnReader)$' 2>&1 | v 20
echo "== layout"; go test -vet=off -count=1 -timeout 900s ./natslayout/... 2>&1 | v 40
echo "== infra"; (cd infra && go test -vet=off -count=1 -timeout 900s ./core -v -run '^TestTheDeletesAndWakesCrossOnlyIntoTheirAccounts$' 2>&1 | v 20)
cd $R/packages/daemon
echo "== intake"; go test -vet=off -count=1 -timeout 900s ./internal/intake -v -run '^TestAScopedDaemonReadsItsPrivateWakesFromTheStreamTheListenerMakes$' 2>&1 | v 20
cd $R/packages/envoy
mut() { python3 - "$1" "$2" "$3" <<'P'
import sys
p,a,b=sys.argv[1:4]; s=open(p).read()
assert s.count(a)==1,(p,s.count(a),a)
open(p,'w').write(s.replace(a,b))
P
}
back() { (cd $R && git checkout -q -- packages && git status --short | head -3); }
t() { go test -vet=off -tags testhooks -count=1 -timeout 900s "$1" -v -run "$2" 2>&1 | v ${3:-25}; }
S=internal/bus/stream.go
echo "== C1 the stream without its row"; mut $S $'\tPrivateLegionWakeSubjects(),\n' ''
t ./natsgrant '^TestHostWakeLaneServerRefusesTheHostUser$'; t ./internal/cipher/natscallout '^TestAScopedDaemonReadsEachSubjectOfItsWakesThroughItsOwnReader$'
t ./cmd/listener '^(TestEveryProjectsWakeSubjectIsRetainedByTheStream|TestTheDurableAcknowledgesAPrivateProjectsWakeAndReportsNone)$'
(cd infra && t ./core '^TestTheDeletesAndWakesCrossOnlyIntoTheirAccounts$'); (cd $R/packages/daemon && go test -vet=off -count=1 -timeout 900s ./internal/intake -v -run '^TestAScopedDaemonReadsItsPrivateWakesFromTheStreamTheListenerMakes$' 2>&1 | v 12); back
K=$'\tif rest, private := strings.CutPrefix(topic, contracts.PrivatePrefix); private {\n\t\ttoken, wrapped, _ := strings.Cut(rest, ".")\n\t\treturn token != "" && wrapped == LegionWakeTopic\n\t}\n'
PRE=$'\t\tif !strings.HasPrefix(request.Topic, bus.NotificationTopicPrefix) {\n\t\t\trecord.refuse(w, http.StatusBadRequest, outcomeInvalidRequest, "topic must begin with "+bus.NotificationTopicPrefix, "topic")\n\t\t\treturn\n\t\t}\n'
ROUTE='^(TestIsLegionWakeSubjectNamesEveryWakeSubjectAndNoOther|TestThePublishRouteRefusesEveryWakeSubject)$'
echo "== C2 IsLegionWakeSubject does not know the private wake"; mut $S "$K" ''; t ./cmd/listener "$ROUTE"; back
echo "== C3 the route without its prefix rule"; mut cmd/listener/api.go "$PRE" ''; t ./cmd/listener "$ROUTE"; back
echo "== C4 both"; mut $S "$K" ''; mut cmd/listener/api.go "$PRE" ''; t ./cmd/listener "$ROUTE"; back
echo "== C5 the durable without its private rule"; mut cmd/listener/durable.go 'strings.HasPrefix(subject, contracts.PrivatePrefix) || bus.ListenerOwnLaneOf' 'bus.ListenerOwnLaneOf'; t ./cmd/listener '^TestTheDurableAcknowledgesAPrivateProjectsWakeAndReportsNone$'; back
echo "== C6 the registration without its prefix rule"; mut cmd/listener/session_delivery.go $'\t\tif !strings.HasPrefix(topic, bus.NotificationTopicPrefix) {\n\t\t\tleftOut' $'\t\tif false {\n\t\t\tleftOut'; t ./cmd/listener '^TestNoSessionFollowsAPrivateProjectsWake$'; back
echo "== C7 the event store takes the wake"; mut internal/bus/clickhouse_durable.go $'var clickHouseFilters = []string{\n' $'var clickHouseFilters = []string{\n\tPrivateLegionWakeSubjects(),\n'; t ./cmd/listener '^TestAStartLeavesPrivateSubjectsOutOfClickHousesDurable$'; back
echo "== C8 two private filters merge to their common prefix"; mut internal/bus/filter_subject.go 'if private || contracts.Names' 'if false && private || contracts.Names'; t ./internal/bus '^TestRecordFollowsThatOverlapInPartTakeNoPrivateWake$'; back
echo "== C9 the migration keeps subjects outside notifications."; mut $S 'return !strings.HasPrefix(subject, NotificationTopicPrefix) || slices' 'return slices'; t ./internal/bus '^TestTheMigrationListsEveryPageOfNamesAndAFailedPageFailsTheStart$'; back
echo "== C10 StreamCaptures splits"; mut $S $'func StreamCaptures(topic string) bool {\n' $'func StreamCaptures(topic string) bool {\n\tif true {\n\t\treturn subjectsCapture(streamCarriedSubjects, topic)\n\t}\n'; t ./internal/bus '^TestStreamCapturesReadsATopicLiterallyAndAllocatesNothing$' 12; back
echo "== C11 the clients cross the private wake"; mut natslayout/declared.go $'\t\tcase bus.PrivateLegionWakeSubjects():\n' $'\t\tcase "none":\n'; t ./natslayout/verify '^(TestTheClosedListHoldsOnlyCapturedFamilies|TestTheDeclaredStepsPass)$'; back
echo "== C12 a session's login reaches private subjects"; mut natsgrant/natsgrant.go $'\t\tPublish: []string{replies, contracts.AgentStreamFramesSubject(sessionID)},\n\t\tSubscribe: []string{\n' $'\t\tPublish: []string{replies, contracts.AgentStreamFramesSubject(sessionID), "private.>"},\n\t\tSubscribe: []string{\n\t\t\t"private.>",\n'; go test -vet=off -count=1 -timeout 120s ./internal/cipher/natscallout -v -run '^TestTheHubAdmitsASessionThroughTheService$' 2>&1 | v 10; back
echo "== C13 delivery_ready is a wake"; cd $R/packages/daemon; mut internal/intake/decode.go 'case ListenerWakeAgent, ListenerWakeFollowed:' 'case ListenerWakeAgent, ListenerWakeFollowed, "delivery_ready":'; go test -vet=off -count=1 -timeout 900s ./internal/intake -v -run '^TestAScopedDaemonReadsItsPrivateWakesFromTheStreamTheListenerMakes$' 2>&1 | v 12; back; cd $R/packages/envoy
echo "== end"
