#!/usr/bin/env bash
# remote-check.sh <worktree> <base commit, on GitHub> <name> [<test package ./internal/...> <-run pattern>]...
# Sends the worktree's whole difference from the base (committed, changed and new files) to a runner: gofmt, production build, the API files, go vet with the three sets of tags,
# then each named test package with its pattern. EXTRA=<dir> applies <dir>/apply.py to the checkout on the runner first. Waits for the end and prints the result. Applies nothing here: the generated files come back as $TMPDIR/remote/<name>.generated.patch.
set -euo pipefail
TMPDIR=/legion/scratch/tmp; W=$1; B=$(git -C "$1" rev-parse "$2^{commit}"); N=$3; shift 3
I=$(mktemp -p $TMPDIR rc-idx.XXXXXX); cp "$(cd "$W"; git rev-parse --path-format=absolute --git-path index)" $I
(cd "$W"; export GIT_INDEX_FILE=$I; xargs -a $TMPDIR/comment-list-work/files-now.txt git add --all --; git diff --cached --binary --no-renames "$B") | xz -9e | base64 -w 200 > $TMPDIR/remote/$N.patch64; rm -f $I
[ -s $TMPDIR/remote/$N.patch64 ]
{ printf 'CAPTURE=%q\n' "${CAPTURE:-}"; cat <<'H'
set -u
export TMPDIR=/work/tmp; mkdir -p $TMPDIR; echo "on $(git rev-parse HEAD)"
H
echo "base64 -d <<'PATCH64' | xz -d > /work/tmp/own.patch"; cat $TMPDIR/remote/$N.patch64; echo PATCH64
if [ -n "${EXTRA:-}" ]; then echo "mkdir -p /work/tmp/extra; base64 -d <<'EXTRA64' | xz -d | tar -x -C /work/tmp/extra"; tar -c -C "$EXTRA" . | xz -9e | base64 -w 200; echo EXTRA64; fi
cat <<'H'
git update-index -q --really-refresh > /dev/null 2>&1; git status --porcelain --untracked-files=no | head -5; git apply --index $TMPDIR/own.patch || { echo "the patch does not apply"; echo END; exit 1; }; echo "own files: $(git diff --cached --name-only | wc -l), tree $(git write-tree)"
if [ -f $TMPDIR/extra/apply.py ]; then python3 -I $TMPDIR/extra/apply.py "$PWD" || { echo END; exit 1; }; git add -A packages; echo "with the extra step: tree $(git write-tree)"; fi
git -c user.name=t -c user.email=t@example.com commit -q --no-verify -m own; cd packages/envoy; fail=0
echo "gofmt: [$(gofmt -l internal/dispatch cmd/dispatch | tr '\n' ' ')]"
go build ./... > $TMPDIR/v.log 2>&1; s=$?; echo "production build exit $s"; grep -v '^go: downloading' $TMPDIR/v.log | tail -30 | cut -c1-300; [ $s = 0 ] || { echo END; exit 1; }
go run -tags testhooks ./cmd/dispatch openapi > $TMPDIR/v.log 2>&1; echo "openapi exit $?"; grep -v '^go: downloading' $TMPDIR/v.log | tail -8 | cut -c1-400
go test -tags testhooks -count=1 -run '^TestTheAbsentFieldsFixtureIsTheDeclarations$' ./internal/dispatch/app -update > $TMPDIR/v.log 2>&1; echo "absent fields exit $?"; grep -v '^go: downloading' $TMPDIR/v.log | tail -12 | cut -c1-400
cd ../..; git add -A packages docs; echo "generated:"; git diff --cached --stat=160 HEAD | tail -20; echo "GENERATED-BEGIN"; git diff --cached --binary --no-renames HEAD | xz -9e | base64 -w 200; echo "GENERATED-END"; git -c user.name=t -c user.email=t@example.com commit -q --no-verify --allow-empty -m generated; cd packages/envoy
for tags in "" testhooks "twobuild upkeepbuild testhooks"; do go vet -tags "$tags" ./internal/dispatch/... ./cmd/dispatch/... ./loadtest/... > $TMPDIR/v.log 2>&1; s=$?; echo "vet [$tags] exit $s"; [ $s = 0 ] || fail=1; grep -v '^go: downloading' $TMPDIR/v.log | tail -40 | cut -c1-300; done
t() { go test -tags testhooks -count=1 -v -timeout 40m -run "$2" $1 > $TMPDIR/m.log 2>&1; echo "== $1 exit $?, passed $(grep -c '^ *--- PASS' $TMPDIR/m.log), failed $(grep -c '^ *--- FAIL' $TMPDIR/m.log)"; grep -E '^ *--- FAIL|^ +[a-z_0-9]+_test\.go:[0-9]+:' $TMPDIR/m.log | cut -c1-900 | head -60; grep -v '^=== \|storetest: \|INFO\|fill completed' $TMPDIR/m.log | grep -B12 -A3 -E '^ *--- FAIL|^panic|^FAIL' | cut -c1-500 | head -90; }
[ $fail = 0 ] || { echo END; exit 1; }
if [ -n "$CAPTURE" ]; then
go test -tags testhooks -count=1 -json -run '^TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit$' ./internal/dispatch/api/tests/routes/ -args -capture-caller-answers -capture-caller-mounts="$CAPTURE" > $TMPDIR/c.log 2>&1; echo "capture exit $?"; grep -E '"Action":"(fail|output)"' $TMPDIR/c.log | grep -v 'storetest: ' | tail -12 | cut -c1-600
git -C ../.. add -A packages; echo "CAPTURED-BEGIN"; git -C ../.. diff --cached --binary --no-renames HEAD -- packages/envoy/internal/dispatch/api/testdata | xz -9e | base64 -w 200; echo "CAPTURED-END"; fi
H
while [ $# -gt 1 ]; do printf 't %q %q\n' "$1" "$2"; shift 2; done; echo 'echo END'; } > $TMPDIR/remote/$N.full.sh
[ "$(stat -c %s $TMPDIR/remote/$N.full.sh)" -lt 131072 ] || { echo "the script is over 131,072 bytes: split the change"; exit 1; }
bash -n $TMPDIR/remote/$N.full.sh; cd $TMPDIR/remote
RT_FLAGS="${RT_FLAGS:---cpus 8 --cpu-request 4 --mem 24Gi --work-disk 64Gi}" bash sh.sh $B $N $N.full.sh "INFRA-10465: type check of $N" > $N.o 2>&1 || true; tail -1 $N.o
sed -n '/^GENERATED-BEGIN/,/^GENERATED-END/p' $N.log | sed '1d;$d' | tr -d '\n\r ' | base64 -d | xz -d > $N.generated.patch || true
sed -n '/^CAPTURED-BEGIN/,/^CAPTURED-END/p' $N.log | sed '1d;$d' | tr -d '\n\r ' | base64 -d | xz -d > $N.captured.patch || true
echo "generated patch: $(grep -c '^diff --git' $N.generated.patch || true) files, $TMPDIR/remote/$N.generated.patch"
sed -n '/^on [0-9a-f]\{40\}/,/^END/p' $N.log | sed '/^GENERATED-BEGIN/,/^GENERATED-END/d;/^CAPTURED-BEGIN/,/^CAPTURED-END/d' | cut -c1-500 | head -300
