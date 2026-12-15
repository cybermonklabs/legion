#!/usr/bin/env bash
# LINUX-2471 requeue rows (scratch, not product code), inside a legion-remote-test Job whose checkout
# (the current directory) is the scratch branch. The bridge rows build `legion` from the second tree
# (--second-ref, RT_SECOND_ROOT), whose packages/daemon must be the tree RQ_DAEMON_TREE names.
# RQ_PARTS (native,bridge), RQ_VERSIONS (2.1.310,2.1.311), RQ_REPEATS (3), RQ_NATIVE_CASES (default:
# all) and RQ_BRIDGE_CASES (a,b-idle,b-fold) pick the rows. Everything lands under
# /work/requeue/results, the --artifacts directory.
set -u
S=$(cd "$(dirname "$0")" && pwd)
H=$(cd "$S/../l2471-rehand" && pwd)
W="$RUNNER_TEMP/requeue"; T="$W/tools"; R=/work/requeue/results
mkdir -p "$T" "$W/tmp" "$R"
export TMPDIR="$W/tmp"
parts=${RQ_PARTS:-native,bridge}; versions=${RQ_VERSIONS:-2.1.310,2.1.311}; repeats=${RQ_REPEATS:-3}
ncases=${RQ_NATIVE_CASES:-}; bcases=${RQ_BRIDGE_CASES:-a,b-idle,b-fold}
echo "requeue head $(git rev-parse HEAD) parts $parts versions $versions repeats $repeats"
second=none
if [[ $parts == *bridge* ]]; then
  second=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD); tree=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD:packages/daemon)
  echo "requeue bridge head $second packages/daemon tree $tree"
  [ "$tree" = "${RQ_DAEMON_TREE:-}" ] || { echo "requeue: packages/daemon is not the tree ${RQ_DAEMON_TREE:-(unset)}"; exit 3; }
  GOFLAGS=-p=2 GOMEMLIMIT=900MiB go -C "$RT_SECOND_ROOT/packages/daemon" build -buildvcs=false -o "$T/legion" ./cmd/legion || { echo "requeue build failed"; exit 3; }
fi
python3 "$H/fetch-claude.py" "$T" || { echo "requeue Claude Code fetch failed"; exit 3; }
# experiments.Case hashes hook.py into launch.json; the rows' plugin runs requeue_hook.py instead.
cp "$H/tap.py" "$H/hook.py" "$S/requeue_hook.py" "$T/" && chmod 755 "$T/tap.py" "$T/hook.py" "$T/requeue_hook.py"
sha256sum "$T"/* "$S"/* "$H"/experiments.py "$H"/fetch-claude.py 2>/dev/null | tee "$R/tools.sha256"
for version in ${versions//,/ }; do "$T/claude-$version" --version; done
python3 --version
export E6_TOOLS="$T" PYTHONPATH="$S:$H"
status=0
for version in ${versions//,/ }; do
  if [[ $parts == *native* ]]; then
    # shellcheck disable=SC2086
    E6_ROOT="$R/native-$version" python3 "$S/requeue_native.py" --version "$version" --repeats "$repeats" ${ncases//,/ }
    code=$?; echo "requeue native $version exit $code"; [ "$code" = 0 ] || status=1
  fi
  if [[ $parts == *bridge* ]]; then
    for c in ${bcases//,/ }; do
      for i in $(seq 1 "$repeats"); do
        E6_ROOT="$R/bridge-$version" E6_BRIDGE=legion E6_DEBUG_FILE=1 python3 "$S/requeue_bridge.py" --head "$second" --version "$version" --case "$c" --repeat "$i"
        code=$?; echo "requeue bridge $version $c r$i exit $code"; [ "$code" = 0 ] || status=1
      done
    done
  fi
done
mkdir -p "$R/inputs" && cp "$S"/*.py "$S"/*.sh "$R/inputs/"
