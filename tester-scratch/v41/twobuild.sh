#!/usr/bin/env bash
# twobuild.sh <base sha>: the roll of the base's real build and the head's, then control 27. The
# test compiles the head's server apart, so the control's overlay goes in GOFLAGS.
set -uo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone; BASE=$1; OUT=$N/base-${BASE:0:8}; H=$(git -C $F rev-parse --short=8 HEAD); R=$N/runs; mkdir -p $OUT $R
U=$(git --no-optional-locks -C "$LEGION_WORKSPACE" remote get-url origin); export GOMEMLIMIT=3GiB
if [ "$(cat $OUT/COMMIT 2>/dev/null)" != "$BASE" ]; then
  T=$(grep -rhoE 'legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+' $F/packages/envoy/scripts/build-dispatch-build.sh | head -1); git -C $F fetch -q --no-tags "$U" 'refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
  s=$SECONDS; bash $F/packages/envoy/scripts/build-dispatch-build.sh --commit $BASE --out $OUT >$N/logs/base-build.log 2>&1; echo "base build exit=$? secs=$((SECONDS-s)) $(cat $OUT/COMMIT 2>/dev/null)"; tail -2 $N/logs/base-build.log | cut -c1-200
fi
cd $F/packages/envoy; T1='TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold'
export GOWORK=off DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=$OUT; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT
run() { # label goflags
  s=$SECONDS; GOFLAGS="-p=2 $2" go test -tags twobuild -parallel 1 -count=1 -json -timeout 30m -run "^$T1\$" ./cmd/dispatch/ >$R/$1-$H.json 2>$R/$1-$H.stderr; c=$?
  echo "$1 at $H exit=$c secs=$((SECONDS-s)) $(jq -r 'select(.Test!=null and (.Action=="pass" or .Action=="fail" or .Action=="skip"))|.Action+":"+.Test' $R/$1-$H.json | tr '\n' ' ') $(bash scripts/database-skips.sh --report $R/$1-$H.json -run="^$T1\$" --package github.com/sjawhar/envoy/cmd/dispatch 2>&1 | tail -1)"
  jq -r 'select(.Action=="output")|.Output' $R/$1-$H.json | grep -E '_test\.go:[0-9]+:|panic: test timed' | grep -v 'cloned from' | cut -c1-300 | head -6; head -c 400 $R/$1-$H.stderr; }
run roll ""
rm -rf $N/mut27; python3 $N/mk43.py $F/packages/envoy $N/mut27 >/dev/null; python3 - $N/mut27/c27 $F/packages/envoy <<'PY'
import json,sys
d,c=sys.argv[1:]; json.dump({'Replace':{c+'/'+x:d+'/'+x for x in json.load(open(d+'/files.json'))['files']}},open(d+'/overlay.json','w'))
PY
run roll-c27 "-overlay=$N/mut27/c27/overlay.json"; rm -rf $N/mut27; git -C $F status --short | head -3; echo TWOBUILD DONE
