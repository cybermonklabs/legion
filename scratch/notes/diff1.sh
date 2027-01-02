#!/usr/bin/env bash
# diff1.sh <full sha> <base sha> <name>: only pmdoc's comparison with the editor, against <base sha>
exec /opt/legion-remote-test/legion-remote-test.sh --ref "$1" --owner engineering --project infra --class build-nosandbox-spot --cpus 8 --mem 32Gi --work-disk 40Gi --deadline 2400 --out "/legion/scratch/tmp/arch-7430/$3.log" --title "INFRA-7430 $3" --sh 'set -uo pipefail
export GOGC=20; base='"$2"'
. .github/scripts/ci-tools.sh; ci_tools_fetch bazel "$TMPDIR/bazel-bin" || exit 7; chmod +x "$TMPDIR/bazel-bin"
git cat-file -e "$base^{commit}" || { echo "base commit is missing"; exit 8; }
mkdir -p "$TMPDIR/base-copy"; snapshots="$TMPDIR/base-copy/snapshots"
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots" || { echo "staging failed"; exit 9; }
"$TMPDIR/bazel-bin" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --config=ci --jobs=6 --test_output=all --noshow_progress "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" //packages/envoy/internal/dispatch/pmdoc/gen:differential 2>&1 | tail -60
'
