#!/usr/bin/env bash
# c-import at a pushed head on the heavy-run route: the label at the head, then the label at a scratch commit on the
# head that adds one import of orbit's jetstreamext in packages/envoy/internal/dispatch/outbox (the control).
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester; W=/legion/workspaces/cybermonklabs/legion/infra-9586; H=$1; L=//packages/envoy/internal/textcheck:textcheck_orbit_imports_test
C=$T/cimport-clone; rm -rf $C; git clone -q --shared --no-checkout $W $C && cd $C && git remote set-url origin "$(git -C $W remote get-url origin)" && git fetch -q origin "$H" && git -c advice.detachedHead=false checkout -q --detach "$H" || exit 2
printf 'package outbox\n\nimport _ "github.com/synadia-io/orbit.go/jetstreamext"\n' > packages/envoy/internal/dispatch/outbox/zz_orbit_import_mutant.go
git add packages/envoy/internal/dispatch/outbox/zz_orbit_import_mutant.go && git -c user.name="INFRA-9586 tester" -c user.email="tester@legion.invalid" commit -q -m "tester scratch: c-import's control, an orbit import in the outbox (not for merge)" || exit 2
M=$(git rev-parse HEAD); timeout 600 git push -q -f origin HEAD:refs/heads/scratch/INFRA-9586-tester-cimport || exit 2
echo "control commit $M on scratch/INFRA-9586-tester-cimport (parent $H)"
"$LEGION_REMOTE_TEST" --ref "$H" --bazel "$L" --out $T/r4/cimport-head-${H:0:8}.log > $T/r4/cimport-head-${H:0:8}.stdout 2>&1; echo "head run exit=$?"
"$LEGION_REMOTE_TEST" --ref "$M" --bazel "$L" --out $T/r4/cimport-control-${H:0:8}.log > $T/r4/cimport-control-${H:0:8}.stdout 2>&1; echo "control run exit=$?"
