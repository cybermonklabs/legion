#!/usr/bin/env bash
set -u
out=$1
shift
root=$PWD
speed=$root/packages/proof-editor/speed
bundle=$root/packages/envoy/internal/dispatch/editorengine/bundle
mkdir -p "$out"
work=$(mktemp -d)
exec > >(tee "$out/log.txt") 2>&1
step() { printf '\n### %s  %s\n' "$(date -u +%H:%M:%S)" "$*"; }

step machine
git rev-parse HEAD
grep -m1 'model name' /proc/cpuinfo
nproc
uname -a
grep MemTotal /proc/meminfo

step install
"${RT_NPM:-/work/bin/rt-npm-cache}" bun install --frozen-lockfile >"$out/install.txt" 2>&1 || { tail -20 "$out/install.txt"; exit 1; }
bun --version
go version

[ "$*" = proof ] && { step stage proof; mapfile -t cpus < <(seq "$(nproc)"); cd "$root/packages/proof-editor" && bash speed/proof.sh "$out/proof" "${#cpus[@]}"; step done; exit 0; }

step zig
zig=$work/zig
mkdir "$zig"
for from in https://ziglang.org/download/0.17.1 https://pkg.hexops.org/zig; do
  curl -sSfL -m 300 -o "$work/zig.tar.xz" "$from/zig-x86_64-linux-0.17.1.tar.xz" && break
done
echo "3581863e3cbcfd0fce0efc682ce7e9e93da96668a977791d356a26d2a7e9b17a  $work/zig.tar.xz" | sha256sum -c - || exit 1
tar -xJf "$work/zig.tar.xz" -C "$zig" --strip-components=1 || exit 1
for tool in cc c++; do
  printf '#!/bin/sh\nexec %s/zig %s -target x86_64-linux-gnu.2.36 "$@"\n' "$zig" "$tool" >"$zig/zig-$tool"
  chmod +x "$zig/zig-$tool"
done

mapfile -t cpus < <(python3 -I -c 'import os; print(*sorted(os.sched_getaffinity(0)), sep="\n")')
go_cpus=$(IFS=,; echo "${cpus[*]:0:9}")
page_cpus=$(IFS=,; echo "${cpus[*]:9}")
echo "the engine has the CPUs $go_cpus, the writers ${page_cpus:-none}"

build() {
  (cd "$root/packages/proof-editor" && bun scripts/build-engine-bundle.ts --out "$bundle/engine.js" && bun scripts/engine-answers.ts --engine "$bundle/engine.js" --out "$bundle/start.json") || return 1
  (cd "$root/packages/envoy" && PATH=$zig:$PATH CGO_ENABLED=1 CC=zig-cc CXX=zig-c++ CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -nostdlib++ -lunwind' \
    go build -tags editorengine,netgo,osusergo -o "$1" ./internal/dispatch/editorengine/speed)
}
step build
go_bin=$work/speed
build "$go_bin" || exit 1
cp "$bundle/engine.js" "$work/engine.js"
mkdir "$out/built"
cp "$go_bin" "$bundle/engine.js" "$out/built/"
ls -l "$go_bin" "$work/engine.js"

texts() { for rows in "$@"; do
  [ -e "$work/c$rows.json" ] || bun "$speed/cases.ts" --rows "$rows" --each "$([ "$rows" -ge 10000 ] && echo 12 || echo 60)" --out "$work/c$rows.json" || exit 1
done; }
list() { local all=; for rows in "$@"; do all+=,$work/c$rows.json; done; echo "${all:1}"; }
small="20 200 2000"

for stage in "$@"; do
  step "stage $stage"
  case $stage in
  one)
    texts $small
    "$go_bin" one --cases "$(list $small)" --out "$out/one.jsonl"
    ;;
  large)
    texts 10000
    "$go_bin" one --cases "$(list 10000)" --warm-for 120s --out "$out/large.jsonl"
    ;;
  flags)
    texts $small
    SPEED_V8_FLAGS= "$go_bin" one --cases "$(list $small)" --out "$out/flags.jsonl"
    ;;
  bun)
    texts $small 10000
    requests=
    for rows in $small 10000; do for form in whole window; do
      "$go_bin" dump --cases "$work/c$rows.json" --form $form --out "$work/d$rows-$form.jsonl" || exit 1
      requests+=,$work/d$rows-$form.jsonl
    done; done
    bun "$speed/bench.ts" --engine "$work/engine.js" --schema "$root/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json" --requests "${requests:1}" --out "$out/bun.jsonl"
    for rows in $small; do
      echo "window against whole, $rows blocks"
      bun "$speed/check.ts" "$work/d$rows-whole.jsonl" "$work/d$rows-window.jsonl"
    done
    ;;
  size) bun "$speed/size.ts" ;;
  proof)
    (cd "$root/packages/proof-editor" && bash speed/proof.sh "$out/proof" "${#cpus[@]}")
    ;;
  profile)
    texts 200 2000
    cp "$bundle/start.json" "$work/start.json"
    ENGINE_NAMES=1 build "$work/speed-names" || exit 1
    for rows in 200 2000; do for form in whole window; do
      "$work/speed-names" profile --cases "$work/c$rows.json" --form $form --between 5
    done; done
    ;;
  heap)
    for letters in 1 40; do
      lists=
      for rows in 2000 4000 6000 8000 10000; do
        bun "$speed/cases.ts" --rows $rows --each 9 --between 5,100 --letters $letters --out "$work/h$rows-$letters.json" || exit 1
        lists+=,$work/h$rows-$letters.json
      done
      for mib in 128 256; do
        echo "$letters letters in a batch of letters, a limit of $mib MiB"
        SPEED_HEAP_MIB=$mib "$go_bin" heap --cases "${lists:1}"
      done
    done
    ;;
  crowd | crowd-large | crowd-mixed)
    docs=
    for n in 1 2 3 4 5 6; do
      rows=200
      [ "$stage" = crowd-large ] && rows=2000
      [ "$stage$n" = crowd-mixed1 ] && rows=2000
      bun "$speed/cases.ts" --rows $rows --each 12 --between 0,1,5 --seed $((n * 101)) --out "$work/t$rows-$n.json" || exit 1
      docs+=,$work/t$rows-$n.json
    done
    bun "$speed/upload.ts" "$work/upload.json" 1000000
    crowd() {
      local name=$1
      shift
      GOMAXPROCS=9 taskset -c "$go_cpus" "$go_bin" crowd --docs "${docs:1}" --pages "$work/pages.sh" --name "$name" --out "$out/$stage-$name.jsonl" "$@" || echo "FAILED: $name"
    }
    printf '#!/bin/sh\nexec taskset -c %s bun %s/pages.ts "$@"\n' "$page_cpus" "$speed" >"$work/pages.sh"
    chmod +x "$work/pages.sh"
    for form in whole window; do
      crowd "$form-away" --form $form --away 40ms --db 10ms
      crowd "$form-away-uploads" --form $form --away 40ms --db 10ms --uploads 3 --upload "$work/upload.json"
    done
    [ "$stage" = crowd ] || continue
    for form in whole window; do
      crowd "$form" --form $form
      crowd "$form-uploads" --form $form --uploads 3 --upload "$work/upload.json"
      crowd "$form-away-db25" --form $form --away 40ms --db 25ms
      crowd "$form-before-away" --form $form --before --away 40ms --db 10ms
    done
    ;;
  *) echo "no stage $stage"; exit 2 ;;
  esac
done
step done
exit 0
