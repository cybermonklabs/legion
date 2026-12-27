#!/usr/bin/env bash
set -euo pipefail
base=$1 old=$2 new=$3
out=/work/out; mkdir -p "$out/bin"
repo=https://github.com/cybermonklabs/legion
for c in "$base" "$old" "$new"; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 "$repo" "$c"; done
bash scripts/fetch-ci-tool.sh bazelisk "$out/bin/bazel"
curl -fsSL -o "$out/bin/bazel-diff" https://github.com/Tinder/bazel-diff/releases/download/v81.1.0/bazel-diff-rust-linux-amd64
echo "49fcf45491240eb414503f43fda673ffb310b05043dbf52b629f96bb1a57151e  $out/bin/bazel-diff" | sha256sum -c -
chmod +x "$out/bin/bazel-diff"
s=$(mktemp -d /work/sel.XXXXXX)
for n in base old new; do git worktree add -q --detach "$s/$n" "${!n}"; done
hashes() { "$out/bin/bazel-diff" generate-hashes --workspacePath "$s/$1" --bazelPath "$out/bin/bazel" --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$s/ob-$1" --bazelStartupOptions=--host_jvm_args=-Xmx10g --bazelCommandOptions=--config=ci --partialGraph "${@:2}" "$s/$1.json"; }
date -u +%T; hashes base; date -u +%T
for n in old new; do
  rm -rf "$s/ob-$n"; mv "$s/ob-base" "$s/ob-$n" 2>/dev/null || true
  hashes "$n" --baseHashes "$s/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
  mv "$s/ob-$n" "$s/ob-base"
  "$out/bin/bazel-diff" get-impacted-targets --startingHashes "$s/base.json" --finalHashes "$s/$n.json" --targetType Rule --output "$s/$n.txt"
  echo "SELECTED $n ${!n} $(wc -l < "$s/$n.txt")"
  date -u +%T
done
echo "== NEW"; cat "$s/new.txt"; echo "== END"
echo "== OLD by package"; sed -E 's#^@@?##; s#:.*##' "$s/old.txt" | sort | uniq -c | sort -rn | head -40
