set -euo pipefail
# try-branch5.sh <revision> <count> <name>: new texts on a repair, against its merge base with main
S="$TMPDIR/impl/compare"; N="$TMPDIR/impl/part4"; rev=$(git -C "$S" rev-parse "$1"); count=$2; name=$3
P=packages/envoy/internal/dispatch/pmdoc; base=$(git -C "$S" merge-base "$rev" origin/main)
W="$TMPDIR/impl/try5/$name"; rm -rf "$W"; mkdir -p "$W"
built() {
  local side=$1 at=$2 key tree
  key=$(git -C "$S" ls-tree -r "$at" -- packages/proof-editor/src packages/contracts/src "$P/gen" "$P/schema" "$P/testdata" | sha256sum | cut -c1-16)
  if [ ! -s "$TMPDIR/impl/try/editors4/$key/gen/editor.js" ]; then
    tree="$W/$side-tree"; mkdir -p "$tree"
    git -C "$S" archive "$at" packages/proof-editor packages/contracts packages/design packages/test-fixtures "$P/gen" "$P/schema" "$P/testdata" | tar -x -C "$tree"
    ln -sfn "$S/node_modules" "$tree/node_modules"
    for package in packages/proof-editor packages/contracts packages/design packages/test-fixtures "$P/gen"; do
      if [ -d "$S/$package/node_modules" ]; then cp -a "$S/$package/node_modules" "$tree/$package/"; fi
    done
    jq -r '.dependencies, .devDependencies | objects | keys[]' "$tree/packages/proof-editor/package.json" | while read -r name; do
      at="$tree/packages/proof-editor/node_modules/$name"
      if [[ $name == @legion/* ]]; then
        rm -f "$at"; mkdir -p "$(dirname "$at")"; ln -sfn "$tree/packages/${name#@legion/}" "$at"
      elif [ ! -e "$at" ]; then
        stored=$(compgen -G "$S/node_modules/.bun/${name//\//+}@*/node_modules/$name" | sort | sed -n 1p || true)
        [ -n "$stored" ] || { echo "$name is not in the store" >&2; continue; }
        mkdir -p "$(dirname "$at")"; ln -sfn "$stored" "$at"; echo "linked $stored" >&2
      fi
    done
    cp "$N/$P/gen/"{args,lines,differential,headless-writer,page-window,page-writer}.ts "$tree/$P/gen/"
    bash "$N/$P/gen/editor-build.sh" "$tree" "$TMPDIR/impl/try/editors4/$key" > /dev/null
    rm -rf "$tree"
  fi
  ln -sfn "$TMPDIR/impl/try/editors4/$key" "$W/$side-editor"
  key=$(git -C "$S" ls-tree -r "$at" -- "$P" packages/envoy/internal/dispatch/blockschema packages/envoy/go.mod | grep -v "$P/gen/" | grep -E '\.go$|testdata|go\.mod' | cat - "$N/$P/differential_test.go" | sha256sum | cut -c1-16)
  if [ ! -s "$TMPDIR/impl/try/tests/$key" ]; then
    tree="$W/$side-go"; mkdir -p "$tree" "$TMPDIR/impl/try/tests"
    git -C "$S" archive "$at" packages/envoy | tar -x -C "$tree"
    cp "$N/$P/differential_test.go" "$tree/$P/"
    rm -f "$tree/$P/differential_gate_test.go"
    (cd "$tree/$P" && GOWORK=off GOFLAGS=-p=1 GOMAXPROCS=2 go test -tags testhooks -c -o "$TMPDIR/impl/try/tests/$key" .)
    rm -rf "$tree"
  fi
  mkdir -p "$W/$side-build"; ln -sfn "$TMPDIR/impl/try/tests/$key" "$W/$side-build/pmdoc.test"
}
built base "$base"; built head "$rev"
echo base > "$W/base-build/state"
echo "$name: head ${rev:0:12} against base ${base:0:12}"
cd "$N/$P"
status=0
PMDOC_DIFF_SHARDS=1 bash gen/differential.sh --base-build "$W/base-build" --base-editor "$W/base-editor" \
  --head-test "$W/head-build/pmdoc.test" --head-editor "$W/head-editor" --generated "$count" --out "$W/out" ${4:+--seed-of "$4"} || status=$?
echo "exit=$status"
