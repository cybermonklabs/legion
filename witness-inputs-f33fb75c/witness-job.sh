# LINUX-3830's input file for LINUX-3425's two-build writer witness (scratch, never committed).
# Run from the repository root of a checkout of LINUX-3830's head as `bash witness-job.sh`, with
# zz_witness_seeds_test.go, zz-witness-writings.test.ts and witness-assemble.py beside this script.
# It takes the 59 texts of the switch-probe branch, reads each with this checkout's pmdoc.Parse
# (the seeds; cgo, so with the clang and libc++ CI pins), writes each seed with both browser writers
# here and in a worktree at the earlier build, and joins them into $out/witness-inputs.json. Each
# step logs its exit to $out/status.txt, and the first step that fails ends the run.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=${WITNESS_OUT:-/work/out}
work=${WITNESS_WORK:-/work/tmp/witness}
mkdir -p "$out" "$work"
previous=${WITNESS_PREVIOUS:-bd820770ac4475b2a67483b2efa509722a8e97ec}
probe_branch=legion/LINUX-3830.switch-probe
texts_path=packages/proof-editor/tests/zz-write-probe-texts.json
# The git blob of the 59 texts this input file is made of, so a later push to the branch cannot
# change them unseen.
texts_blob=b790e8d4ab374e605e54c2356c7cb83ce9861641
pmdoc=packages/envoy/internal/dispatch/pmdoc
code=0

say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() {
  rm -f "$pmdoc/zz_witness_seeds_test.go" packages/proof-editor/tests/zz-witness-writings.test.ts
  say "done exit $code"
  (cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
  exit "$code"
}
step() {
  local label=$1
  shift
  "$@"
  local status=$?
  say "$label exit $status"
  if [ "$status" -ne 0 ]; then
    code=$status
    finish
  fi
}

head=$(git rev-parse HEAD)
say "head=$head previous=$previous"
for f in witness-job.sh zz_witness_seeds_test.go zz-witness-writings.test.ts witness-assemble.py; do
  cp "$here/$f" "$out/$f"
done

fetch_probe() {
  git fetch -q --depth 1 origin "$probe_branch" || return
  local blob
  blob=$(git rev-parse "FETCH_HEAD:$texts_path") || return
  say "switch-probe at $(git rev-parse FETCH_HEAD), texts blob $blob"
  [ "$blob" = "$texts_blob" ] &&
    git show "FETCH_HEAD:$texts_path" > "$out/texts.json" &&
    git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > "$work/zz-fetch-llvm.sh"
}
step "switch-probe texts (blob $texts_blob)" fetch_probe

llvm=$work/legion-llvm
fetch_llvm() {
  sed "s#/tmp/legion-llvm#$llvm#g" "$work/zz-fetch-llvm.sh" > "$work/fetch-llvm.sh" &&
    bash "$work/fetch-llvm.sh" > "$out/llvm.log" 2>&1
}
step llvm fetch_llvm
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'

bun_install() { # <tree> <label>
  (cd "$1" && bun install --frozen-lockfile) > "$out/install-$2.log" 2>&1
}
step "current install" bun_install . current
engine_bundle() {
  bun packages/proof-editor/scripts/build-engine-bundle.ts > "$out/engine-current.log" 2>&1 &&
    say "engine bundle sha256 $(sha256sum packages/envoy/internal/dispatch/mdengine/engine.js | cut -c1-16)"
}
step "current engine bundle" engine_bundle

seeds() {
  cp "$here/zz_witness_seeds_test.go" "$pmdoc/" &&
    (cd packages/envoy && WITNESS_TEXTS="$out/texts.json" WITNESS_SEEDS="$out/seeds.jsonl" go test -count=1 -timeout 30m -v -run '^TestZZWitnessSeeds$' ./internal/dispatch/pmdoc/) > "$out/go-seeds.log" 2>&1
}
step "current go seeds" seeds

writings() { # <tree> <label>
  cp "$here/zz-witness-writings.test.ts" "$1/packages/proof-editor/tests/" &&
    (cd "$1/packages/proof-editor" && WITNESS_SEEDS="$out/seeds.jsonl" WITNESS_WRITINGS="$out/writings-$2.jsonl" bun test tests/zz-witness-writings.test.ts) > "$out/bun-$2.log" 2>&1
}
step "current bun writers" writings . current

worktree() {
  git fetch -q --depth 1 origin "$previous" &&
    git worktree add -q --detach "$work/previous" "$previous" &&
    [ "$(git -C "$work/previous" rev-parse HEAD)" = "$previous" ]
}
step "previous worktree" worktree
step "previous install" bun_install "$work/previous" previous
step "previous bun writers" writings "$work/previous" previous

assemble() {
  python3 "$here/witness-assemble.py" --texts "$out/texts.json" --seeds "$out/seeds.jsonl" \
    --previous-commit "$previous" --previous "$out/writings-previous.jsonl" \
    --current-commit "$head" --current "$out/writings-current.jsonl" \
    --out "$out/witness-inputs.json" > "$out/assemble.log" 2>&1
  local status=$?
  while IFS= read -r line; do say "$line"; done < "$out/assemble.log"
  return "$status"
}
step assemble assemble
finish
