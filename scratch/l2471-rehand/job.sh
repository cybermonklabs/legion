#!/usr/bin/env bash
# LINUX-2471 re-handover rows (scratch, not product code), inside a legion-remote-test Job whose
# checkout (the current directory) is an integration head plus this directory. Builds `legion`
# from the checkout's packages/daemon, which must be the tree REHAND_DAEMON_TREE names (default:
# b4efb051's), fetches the two pinned Claude Code builds, and for each pin runs the rows without
# the bridge (rehand_native.py) and the bridge rows (rehand_bridge.py). Everything lands under
# /work/rehand/results, the --artifacts directory.
set -u
S=$(cd "$(dirname "$0")" && pwd)
W="$RUNNER_TEMP/rehand"; T="$W/tools"; R=/work/rehand/results
mkdir -p "$T" "$W/tmp" "$R"
export TMPDIR="$W/tmp"
head=$(git rev-parse HEAD); tree=$(git rev-parse HEAD:packages/daemon)
echo "rehand head $head packages/daemon tree $tree"
want=${REHAND_DAEMON_TREE:-6fe3a2269c5b4c50c828fd98acc29e1d066e233d}
[ "$tree" = "$want" ] || { echo "rehand: packages/daemon is not the tree $want"; exit 3; }
GOFLAGS=-p=2 GOMEMLIMIT=900MiB go -C packages/daemon build -buildvcs=false -o "$T/legion" ./cmd/legion || { echo "rehand build failed"; exit 3; }
python3 "$S/fetch-claude.py" "$T" || { echo "rehand Claude Code fetch failed"; exit 3; }
cp "$S/tap.py" "$S/hook.py" "$T/" && chmod 755 "$T/tap.py" "$T/hook.py"
sha256sum "$T"/legion "$T"/claude-* "$T"/tap.py "$T"/hook.py "$S"/* | tee "$R/tools.sha256"
"$T/claude-2.1.310" --version; "$T/claude-2.1.311" --version; python3 --version
export E6_TOOLS="$T" PYTHONPATH="$S"
status=0
for version in 2.1.310 2.1.311; do
  if [ "${REHAND_SKIP_NATIVE:-}" != 1 ]; then
    E6_ROOT="$R/native-$version" python3 "$S/rehand_native.py" --version "$version"
    code=$?; echo "rehand native $version exit $code"; [ "$code" = 0 ] || status=1
  fi
  for row in false-after-bound true-after-bound; do
    E6_ROOT="$R/bridge-$version" E6_BRIDGE=legion E6_DEBUG_FILE=1 python3 "$S/rehand_bridge.py" --head "$head" --version "$version" --row "$row"
    code=$?; echo "rehand bridge $version $row exit $code"; [ "$code" = 0 ] || status=1
  done
done
mkdir -p "$R/inputs" && cp "$S"/*.py "$S"/*.sh "$R/inputs/"
exit "$status"
