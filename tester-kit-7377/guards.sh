#!/usr/bin/env bash
# H=<head>: which tests of the repository fail when a document of no issue loses its own asks, beyond the four that documents-texts.sh names.
set -uo pipefail
KITDIR=${KITDIR:-$PWD/tester-kit-7377}; O=/work/out; mkdir -p $O /work/tmp; bad=0
git cat-file -e "$H^{commit}" 2>/dev/null || git fetch -q --no-tags https://github.com/cybermonklabs/legion.git $H || { echo "PROVES NOTHING: no $H"; exit 71; }
git worktree add -q --detach /work/tmp/guard $H || exit 71; cd /work/tmp/guard; echo "INPUT head=$(git rev-parse HEAD) $(date -u +%T)"
S='?'; case "$DISPATCH_TEST_DATABASE_URL" in *\?*) S='&';; esac; export DISPATCH_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL${S}options=-c%20statement_timeout%3D0"
all() { local n=$1 p; for p in ${PACKAGES:-docs asks api/tests/documents api/tests/routes api/tests/roundtrips api/tests/search}; do f=$O/$n-${p//\//-}.log
  (cd packages/envoy && go test -count=1 -v -tags testhooks -timeout 40m -run "${TESTS:-(Ask|Decision|Copied|Block|Cut|AsOf|PastTime)}" ./internal/dispatch/$p/) > $f 2>&1; echo "RUN $n $p exit $? passed $(grep -c '^--- PASS' $f) failed $(grep -c '^--- FAIL' $f) $(date -u +%T)"; grep -aE '^--- FAIL|^panic|build failed' $f | sed "s/^/$n $p | /" | cut -c1-200 | head -20; done; }
all without-a-break
python3 "$KITDIR/docs-breaks.py" no-ask-of-a-document-of-no-issue || { echo 'PROVES NOTHING: the break does not fit'; exit 71; }
all no-ask-of-a-document-of-no-issue
echo "GUARDS_DONE bad=$bad"
