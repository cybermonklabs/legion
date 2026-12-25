#!/bin/bash
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
E=/legion/scratch/tmp/infra9352-tester/send/t-e0845dc1/packages/envoy; H=/legion/scratch/tmp/infra9352-tester/send/t-096ba577/packages/envoy
FILES="known_chunk_rewrites_test.go known_chunks_test.go known_test.go reap_last_seen_test.go scope_test.go"
for f in $FILES; do git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show 096ba577e1413d2e2cb7e7a8656094897d1874e4:packages/envoy/internal/session/$f > $E/internal/session/$f; done
RE='^(TestAnInterestChangeLeavesARecordItCannotReadWholeNoRecord|TestAnUnsubscribeWhileARegistrationsWriteIsHeldBringsNoRecordPastTheRetentionBack|TestAnInterestChangeWritesNoRecordWhereNoneIsAndOnlyTakesTopicsOffARecordWithNoScope|TestAChunkedKnownSessionRecordWithAMissingChunkIsNoRecordNotAPartialOne|TestAForgedKnownSessionManifestIsNoRecordAndTheNextWriteReplacesIt)$'
echo "command: cd $E && go test -race -count=1 -v -run '$RE' ./internal/session (head's five session test files over e0845dc1)" > /legion/scratch/tmp/infra9352-tester/send/r096ba577/prrows-prev.log
(cd $E && go test -race -count=1 -v -timeout 20m -run "$RE" ./internal/session) >> /legion/scratch/tmp/infra9352-tester/send/r096ba577/prrows-prev.log 2>&1; echo "prrows-prev exit=$?" >> /legion/scratch/tmp/infra9352-tester/send/r096ba577/extra.txt
for f in $FILES; do git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show e0845dc10d4d730aedc48fff902b009f40d0692a:packages/envoy/internal/session/$f > $E/internal/session/$f; done
cp $H/cmd/listener/role_handover.go /legion/scratch/tmp/infra9352-tester/send/r096ba577/role_handover.go.orig
python3 - $H/cmd/listener/role_handover.go <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
old='''	case principalUnrecorded:
		return fmt.Sprintf("the record of %s names no principal that a registration through a listener of this build recorded", replaced), nil
'''
assert s.count(old)==1
open(p,'w').write(s.replace(old,''))
PY
T='^TestARegistrationThroughAListenerWhoseKnownSessionBucketIsNotOpenIsAdmittedWithAWarning$'
echo "command: cd $H && go test -race -count=1 -v -run '$T' ./cmd/listener (role_handover.go without the principalUnrecorded refusal)" > /legion/scratch/tmp/infra9352-tester/send/r096ba577/gate-mutant.log
(cd $H && go test -race -count=1 -v -timeout 20m -run "$T" ./cmd/listener) >> /legion/scratch/tmp/infra9352-tester/send/r096ba577/gate-mutant.log 2>&1; echo "gate-mutant exit=$?" >> /legion/scratch/tmp/infra9352-tester/send/r096ba577/extra.txt
cp /legion/scratch/tmp/infra9352-tester/send/r096ba577/role_handover.go.orig $H/cmd/listener/role_handover.go
git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show 096ba577e1413d2e2cb7e7a8656094897d1874e4:packages/envoy/cmd/listener/role_handover.go | cmp -s - $H/cmd/listener/role_handover.go && echo "gate restored" >> /legion/scratch/tmp/infra9352-tester/send/r096ba577/extra.txt
