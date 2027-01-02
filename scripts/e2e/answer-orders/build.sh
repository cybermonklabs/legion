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
#   legiond in DIR/stock; the stock modes install them over DIR/legion/bin. Every staged
#   executable's SHA-256 goes to DIR/answer-orders-manifest.json. It needs go, git, python3 and tar.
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
  tar -xzf "$archive" -C "$dir/stock" --no-same-owner
  for name in legion legiond; do
    found=$(find "$dir/stock" -type f -name "$name" | head -n 1)
    [[ -n $found ]] || { echo "build.sh: the stock archive holds no $name" >&2; exit 1; }
    [[ $found == "$dir/stock/$name" ]] || mv "$found" "$dir/stock/$name"
  done
  python3 -I "$here/verify_stock.py" "$archive" --installed-dir "$dir/stock"
fi
case $mode in
  route | stock-interoperability | refusal-control)
    [[ -n $archive ]] || { echo "build.sh: --mode $mode runs the stock pair and needs --stock-archive" >&2; exit 2; }
    cp -p "$dir/stock/legion" "$dir/stock/legiond" "$dir/legion/bin/" ;;
esac

python3 -I - "$dir" "$mode" <<'EOF'
import hashlib, json, pathlib, sys
dir, mode = pathlib.Path(sys.argv[1]), sys.argv[2]
def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None
names = ['legion/bin/legion', 'legion/bin/legiond', 'built/legion', 'built/legiond', 'stock/legion', 'stock/legiond',
         'bin/dispatch', 'controls/dispatch', 'bin/listener', 'successor/driver.test', 'legion/answer-orders/driver.test',
         'successor/legion-toolwrap', 'legion/answer-orders/legion-toolwrap']
manifest = {'mode': mode, 'commit': (dir / 'commit').read_text().strip(),
            'successor': (dir / 'successor/commit').read_text().strip() if (dir / 'successor/commit').is_file() else None,
            'sha256': {name: digest(dir / name) for name in names if digest(dir / name)}}
(dir / 'answer-orders-manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
print(json.dumps(manifest, indent=2))
EOF
