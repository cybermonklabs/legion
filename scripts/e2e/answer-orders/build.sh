#!/usr/bin/env bash
# usage: scripts/e2e/answer-orders/build.sh DIR --mode MODE [--successor-head SHA] [--stock-archive FILE]
#   Readies DIR, which scripts/e2e/agent-system-build.sh made from this checkout, for one matrix of
#   scripts/e2e/answer-orders.ts (scripts/e2e/docs/answer-orders.md):
#     MODE route                   only the stock pair, to prove the Job route (no Dispatch overlay)
#     MODE release-qualification   DIR/bin/dispatch  -tags answergate (the gate observer alone)
#                                  DIR/controls/dispatch -tags answergate,answercontrols
#     MODE stock-interoperability  DIR/bin/dispatch  -tags answergate,answerfixture
#     MODE refusal-control         DIR/bin/dispatch  -tags answergate
#   --successor-head builds PR #22620's TestMessageTurnRepliesAtTheOrigin into DIR/successor/driver.test
#   and its legion-toolwrap from that commit, and puts both where every pod sees them,
#   /opt/legion/answer-orders/.
#   --stock-archive checks the stock 60b21e0b archive with verify_stock.py and puts its legion and
#   legiond in DIR/stock, and builds the plugins of /opt/legion (pi-envoy, pi-legion, pi-dispatch,
#   claude-envoy) from that commit into DIR/stock/plugins, as the stock worker image packs them; the
#   stock modes install both over DIR/legion, and DIR/built keeps what agent-system-build.sh made.
#   Every staged executable's SHA-256 goes to DIR/answer-orders-manifest.json, and each plugin's name,
#   version and declared contract to DIR/plugins.json. It needs go, git, python3, tar, jq and bun.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
here="$root/scripts/e2e/answer-orders"
usage() { sed -n '/^# usage: /,/^set /{/^#/s/^# \{0,1\}//p}' "$0" >&2; exit 2; }
[[ $# -ge 3 && $2 == --mode ]] || usage
dir=$(cd "$1" && pwd) mode=$3
shift 3
successor='' archive=''
while [[ $# -gt 0 ]]; do
  case $1 in
    --successor-head) successor=$2; shift 2 ;;
    --stock-archive) archive=$2; shift 2 ;;
    *) usage ;;
  esac
done
[[ -f $dir/commit ]] || { echo "build.sh: $dir is not what agent-system-build.sh made" >&2; exit 2; }
export CGO_ENABLED=0 GOTOOLCHAIN=auto

# The stock pair's plugins come from the stock commit. The stock daemon's image probe holds pi-legion
# to its own daemon API contract, so each plugin is packed as the stock worker image packs it
# (packages/daemon/docker/worker.Dockerfile at 60b21e0b): omp.extensions names the bundle, and
# pi-legion declares the contract that scripts/daemon-contract.sh gives at that commit. A contract
# other than the stock legion's own (`legion version --contracts`) stops the build: no number is
# written by hand.
stock_commit=60b21e0bf664d9aa0462f15d411f9545a5ffaed1
plugin_names=(pi-envoy pi-legion pi-dispatch claude-envoy)
stock_plugins() { # OUT
  local out=$1 src scratch want got
  src=$(mktemp -d) scratch=$(mktemp -d)
  git -C "$root" cat-file -e "$stock_commit^{commit}" 2>/dev/null || git -C "$root" fetch -q origin "$stock_commit"
  git -C "$root" worktree add --detach "$src/legion" "$stock_commit" >/dev/null
  (cd "$src/legion" && bun install --frozen-lockfile >/dev/null && bun packages/contracts/scripts/gen-api.ts >/dev/null)
  got=$(bash "$src/legion/scripts/daemon-contract.sh")
  want=$("$dir/stock/legion" version --contracts | sed -n 's/^contract \([0-9][0-9]*\)$/\1/p')
  [[ -n $want && $got == "$want" ]] ||
    { echo "build.sh: scripts/daemon-contract.sh at $stock_commit gives ${got:-nothing}, and the stock legion speaks ${want:-no contract}" >&2; exit 1; }
  pack() { # PACKAGE BUNDLE
    local name=${1##*/}
    mkdir -p "$out/$name" "$scratch/$name"
    cp "$src/legion/$1/package.json" "$scratch/$name.json"
    jq --arg entry "$2" --argjson contract "$got" \
      '.omp.extensions = [$entry] | if .name == "@sjawhar/pi-legion" then .legion.daemonApiVersion = $contract else . end' \
      "$scratch/$name.json" >"$src/legion/$1/package.json"
    (cd "$src/legion/$1" && bun pm pack --quiet --destination "$scratch/$name" >/dev/null)
    tar -xzf "$scratch/$name"/*.tgz -C "$out/$name" --strip-components=1
  }
  pack packages/pi-envoy dist/envoy.js
  pack packages/pi-legion dist/legion.js
  pack plugins/pi-dispatch dist/extension.js
  (cd "$src/legion/packages/claude-envoy" && bun scripts/build.ts --out "$out/claude-envoy" >/dev/null)
  git -C "$root" worktree remove --force "$src/legion"
  rm -rf "$src" "$scratch"
  echo "answer-orders build: the plugins of $stock_commit (contract $got) -> $out"
}

dispatch() { # OUT TAGS
  mkdir -p "$(dirname "$1")"
  go -C "$root/packages/envoy" build -tags "$2" -o "$1" ./cmd/dispatch
  echo "answer-orders build: dispatch -tags $2 -> $1"
}

case $mode in
  route) ;;
  release-qualification | stock-interoperability | refusal-control)
    python3 -I "$here/overlay/apply_overlay.py" "$root" ;;
  *) usage ;;
esac
case $mode in
  release-qualification)
    dispatch "$dir/bin/dispatch" answergate
    dispatch "$dir/controls/dispatch" answergate,answercontrols ;;
  stock-interoperability) dispatch "$dir/bin/dispatch" answergate,answerfixture ;;
  refusal-control) dispatch "$dir/bin/dispatch" answergate ;;
esac

if [[ -n $successor ]]; then
  tree=$(mktemp -d)
  git -C "$root" worktree add --detach "$tree/successor" "$successor" >/dev/null
  mkdir -p "$dir/successor"
  go -C "$tree/successor/packages/daemon" test -c -o "$dir/successor/driver.test" ./internal/agentsession/driver
  # The test's TestMain builds legion-toolwrap unless LEGION_TEST_TOOLWRAP names one, and a pod has no Go.
  go -C "$tree/successor/packages/daemon" build -o "$dir/successor/legion-toolwrap" ./cmd/legion-toolwrap
  git -C "$root" rev-parse "$successor" >"$dir/successor/commit"
  git -C "$root" worktree remove --force "$tree/successor"
  # Every pod of the copy sees DIR/legion/<part> at /opt/legion/<part> (agent-system.ts builtOver), so
  # the successor can run in the live holder's own pod, with that pod's credential.
  mkdir -p "$dir/legion/answer-orders"
  cp -p "$dir/successor/driver.test" "$dir/successor/legion-toolwrap" "$dir/legion/answer-orders/"
  echo "answer-orders build: successor $(cat "$dir/successor/commit") -> $dir/successor/driver.test"
fi

# The pair that agent-system-build.sh built stays in DIR/built; DIR/legion/bin holds the pair that runs.
mkdir -p "$dir/built"
for name in legion legiond; do [[ -f $dir/built/$name ]] || cp -p "$dir/legion/bin/$name" "$dir/built/$name"; done
if [[ -n $archive ]]; then
  mkdir -p "$dir/stock"
  tar -tzvf "$archive" >"$dir/stock-members.txt"
  tar -xzf "$archive" -C "$dir/stock" --no-same-owner
  for name in legion legiond; do
    found=$(find "$dir/stock" -type f -name "$name" | head -n 1)
    [[ -n $found ]] || { echo "build.sh: the stock archive holds no $name" >&2; exit 1; }
    [[ $found == "$dir/stock/$name" ]] || mv "$found" "$dir/stock/$name"
  done
  python3 -I "$here/verify_stock.py" "$archive" --installed-dir "$dir/stock"
  stock_plugins "$dir/stock/plugins"
fi
case $mode in
  route | stock-interoperability | refusal-control)
    [[ -n $archive ]] || { echo "build.sh: --mode $mode runs the stock pair and needs --stock-archive" >&2; exit 2; }
    cp -p "$dir/stock/legion" "$dir/stock/legiond" "$dir/legion/bin/"
    # DIR/built/plugins keeps the built plugins, for the built pair's route leg.
    mkdir -p "$dir/built/plugins"
    for name in "${plugin_names[@]}"; do
      [[ -e $dir/built/plugins/$name ]] || mv "$dir/legion/$name" "$dir/built/plugins/$name"
      rm -rf "${dir:?}/legion/$name" && cp -R "$dir/stock/plugins/$name" "$dir/legion/$name"
    done ;;
esac
# What each plugin declares, where it runs and where it was kept.
for place in legion built/plugins stock/plugins; do
  for name in "${plugin_names[@]}"; do
    if [[ -f $dir/$place/$name/package.json ]]; then
      jq -c --arg place "$place/$name" '{place:$place, name, version, contract:(.legion.daemonApiVersion // null)}' "$dir/$place/$name/package.json"
    fi
  done
done | jq -s . >"$dir/plugins.json"

python3 -I - "$dir" "$mode" <<'EOF'
import hashlib, json, pathlib, sys
dir, mode = pathlib.Path(sys.argv[1]), sys.argv[2]
def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None
names = ['legion/bin/legion', 'legion/bin/legiond', 'built/legion', 'built/legiond', 'stock/legion', 'stock/legiond',
         'bin/dispatch', 'controls/dispatch', 'bin/listener', 'successor/driver.test', 'legion/answer-orders/driver.test',
         'successor/legion-toolwrap', 'legion/answer-orders/legion-toolwrap',
         # agent-system-build.sh builds these from this checkout for every pair; the stock archive pins
         # only legion and legiond (verify_stock.py).
         'legion/bin/legion-harness', 'legion/bin/legion-toolwrap', 'legion/bin/agent-secrets', 'legion/bin/legion-carry']
manifest = {'mode': mode, 'commit': (dir / 'commit').read_text().strip(),
            'successor': (dir / 'successor/commit').read_text().strip() if (dir / 'successor/commit').is_file() else None,
            'sha256': {name: digest(dir / name) for name in names if digest(dir / name)}}
(dir / 'answer-orders-manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
print(json.dumps(manifest, indent=2))
EOF
