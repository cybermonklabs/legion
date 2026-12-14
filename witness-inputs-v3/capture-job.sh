# LINUX-3830's deletion captures for the two-build writer witness (scratch, never committed).
# Runs at the repository root of LINUX-3830's head, with the earlier build at $RT_SECOND_ROOT. For
# each tree it installs, builds the engine bundle, and runs zz_witness_deletion_test.go over the
# staged inputs; the head's run also reads the earlier build's seed writings. Each step logs its
# exit to $out/status.txt, and the first step that fails ends the run.
set -uo pipefail
out=/work/tmp/capture-out
work=/work/tmp/capture
mkdir -p "$out" "$work"
pmdoc=packages/envoy/internal/dispatch/pmdoc
code=0
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() {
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
earlier=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)
say "head=$head earlier=$earlier"
cp "$RT_INPUTS/zz_witness_deletion_test.go" "$RT_INPUTS/deletion-inputs.jsonl" "$RT_INPUTS/capture-job.sh" "$out/"

fetch_llvm() {
  git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe &&
    git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh | sed "s#/tmp/legion-llvm#$work/legion-llvm#g" > "$work/fetch-llvm.sh" &&
    bash "$work/fetch-llvm.sh" > "$out/llvm.log" 2>&1
}
step llvm fetch_llvm
export CGO_ENABLED=1 CC="$work/legion-llvm/bin/clang" CXX="$work/legion-llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'

prepare() { # <tree> <label>
  (cd "$1" && bun install --frozen-lockfile && bun packages/proof-editor/scripts/build-engine-bundle.ts) > "$out/prepare-$2.log" 2>&1 &&
    say "$2 engine bundle sha256 $(sha256sum "$1/packages/envoy/internal/dispatch/mdengine/engine.js" | cut -c1-16)" &&
    cp "$RT_INPUTS/zz_witness_deletion_test.go" "$1/$pmdoc/"
}
capture() { # <tree> <label> [foreign capture] [foreign build]
  (cd "$1/packages/envoy" && WITNESS_DELETIONS="$RT_INPUTS/deletion-inputs.jsonl" WITNESS_CAPTURE="$out/capture-$2.jsonl" \
    WITNESS_FOREIGN="${3:-}" WITNESS_FOREIGN_BUILD="${4:-}" \
    go test -count=1 -timeout 30m -v -run '^TestZZWitnessDeletions$' ./internal/dispatch/pmdoc/) > "$out/go-$2.log" 2>&1
}
step "earlier prepare" prepare "$RT_SECOND_ROOT" earlier
step "earlier capture" capture "$RT_SECOND_ROOT" earlier
step "head prepare" prepare . head
step "head capture" capture . head "$out/capture-earlier.jsonl" "$earlier"
rm -f "$RT_SECOND_ROOT/$pmdoc/zz_witness_deletion_test.go" "$pmdoc/zz_witness_deletion_test.go"
finish
