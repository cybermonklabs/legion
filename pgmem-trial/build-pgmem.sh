#!/usr/bin/env bash
# Builds shibukawa/pgmem v1.18.2 (PostgreSQL 18.3) with pg_textsearch 1.5.1 linked in, by the
# route pgmem's README gives for an extension outside the PostgreSQL tree: pgvector's pattern in
# wasm/build.sh (pgmem-pg_textsearch.patch), then wasm/build.sh and wasm/gen-aot.sh. It then
# starts the binary with pg_textsearch preloaded, creates the extensions Dispatch's migrations
# create and runs one BM25 search, and stores the binary with rt-store as pgmem/pgmem.
#
# It runs in a legion-remote-test Job as uid 1000: the build tools the pod may lack (bison, flex,
# m4, make, xz) come from conda-forge through micromamba, Emscripten from emsdk.
set -euo pipefail
trial=$(cd "$(dirname "$0")" && pwd)
work=${PGMEM_WORK:-/work/pgmem}
jobs=${PGMEM_JOBS:-8}
mkdir -p "$work/bin" "$work/log"
cd "$work"
stamp() { echo "pgmem-trial: $(date -u +%H:%M:%SZ) $*"; }
# step NAME CMD...: runs CMD with its output in log/NAME.log, and on a failure prints its last 120
# lines, so the Job's log holds the error without the whole compile.
step() {
	local name=$1
	shift
	stamp "start $name"
	local began=$SECONDS
	if ! "$@" >"log/$name.log" 2>&1; then
		stamp "FAILED $name after $((SECONDS - began)) s; its last 120 lines:"
		tail -n 120 "log/$name.log"
		[[ -z ${RT_STORE:-} ]] || "$RT_STORE" put "log/$name.log" "pgmem/log/$name.log" || true
		exit 1
	fi
	stamp "done $name in $((SECONDS - began)) s"
}

stamp "tools on PATH: $(for t in make bison flex m4 xz python3 git curl go shasum patch psql; do printf '%s=%s ' "$t" "$(command -v "$t" || echo -)"; done)"

micromamba_sha=701f39c06f8e6a670a0e186c8479b9e5c0502a2f0cda6cef65d83bdd2875e8bd
curl -fsSL -o bin/micromamba https://github.com/mamba-org/micromamba-releases/releases/download/2.10.0-0/micromamba-linux-64
echo "$micromamba_sha  bin/micromamba" | sha256sum -c - >/dev/null
chmod +x bin/micromamba
step tools env MAMBA_ROOT_PREFIX="$work/mamba" bin/micromamba create -y -p "$work/tools" -c conda-forge \
	bison flex m4 make xz python=3.12
# internal/aot/gen.py reads the module's imports with `wasm-tools print`.
curl -fsSL -o wasm-tools.tar.gz https://github.com/bytecodealliance/wasm-tools/releases/download/v1.264.0/wasm-tools-1.264.0-x86_64-linux.tar.gz
echo "cd8f0476b2cf39b5ea938b1617cfd26b288323049ba623db111b49da718fd4a1  wasm-tools.tar.gz" | sha256sum -c - >/dev/null
tar xzf wasm-tools.tar.gz -C bin --strip-components 1 wasm-tools-1.264.0-x86_64-linux/wasm-tools
export PATH="$work/tools/bin:$work/bin:$PATH"
# wasm/build.sh checks archives with `shasum -a 256 -c -`; the pod has sha256sum.
if ! command -v shasum >/dev/null; then
	printf '#!/bin/sh\n[ "$1" = -a ] && shift 2\nexec sha256sum "$@"\n' >bin/shasum
	chmod +x bin/shasum
fi
stamp "tools now: $(for t in make bison flex m4 xz python3 shasum wasm-tools; do printf '%s=%s ' "$t" "$(command -v "$t")"; done)"

git clone -q --depth 1 --branch v1.18.2 https://github.com/shibukawa/pgmem.git pgmem
stamp "pgmem $(git -C pgmem rev-parse HEAD)"
git -C pgmem apply "$trial/pgmem-pg_textsearch.patch"
git clone -q https://github.com/emscripten-core/emsdk.git pgmem/toolchain/emsdk
git -C pgmem/toolchain/emsdk checkout -q --detach 7f4280111b8477703938110161e480c85229f710
step emsdk sh -c 'cd pgmem/toolchain/emsdk && ./emsdk install 6.0.8 && ./emsdk activate 6.0.8'
# build.sh runs wasm-opt from PATH and finds llvm-nm through em-config; gen-aot.sh takes wasm-opt
# from AOT_WASM_OPT. The emsdk_env.sh that build.sh sources takes emsdk's own directories out of
# PATH, so a wasm-opt that runs emsdk's goes into bin, which stays.
printf '#!/bin/sh\nexec %s "$@"\n' "$work/pgmem/toolchain/emsdk/upstream/bin/wasm-opt" >bin/wasm-opt
chmod +x bin/wasm-opt

step wasm sh -c "cd pgmem && JOBS=$jobs ./wasm/build.sh"
grep -E '^generated .*pgmem_modules_gen' log/wasm.log || true
export GOWORK=off GOFLAGS=-mod=mod
step aot sh -c "cd pgmem && AOT_WASM_OPT=$work/pgmem/toolchain/emsdk/upstream/bin/wasm-opt ./wasm/gen-aot.sh"
tail -n 1 log/aot.log
step binary sh -c "cd pgmem && go build -trimpath -ldflags='-s -w' -o $work/pgmem-pg_textsearch ./cmd/pgmem"
stamp "binary $(sha256sum "$work/pgmem-pg_textsearch" | cut -d' ' -f1) $(stat -c %s "$work/pgmem-pg_textsearch") bytes"

# The smoke test: the server Dispatch's tests need, pg_textsearch preloaded, as the
# pgvector-textsearch image preloads it, with compression off, as every server Dispatch runs on.
mkfifo "$work/smoke.in"
sleep 600 >"$work/smoke.in" &
holder=$!
"$work/pgmem-pg_textsearch" -database smoke -log \
	-params shared_preload_libraries=pg_textsearch,pg_textsearch.compress_segments=off \
	<"$work/smoke.in" >"$work/smoke.out" 2>"$work/log/smoke-server.log" &
server=$!
for _ in $(seq 1 300); do
	[[ -s $work/smoke.out ]] && break
	kill -0 "$server" 2>/dev/null || break
	sleep 0.2
done
stamp "ready line: $(head -n 1 "$work/smoke.out")"
dsn=$(head -n 1 "$work/smoke.out" | python3 -c 'import json,sys; print(json.load(sys.stdin)["dsn"])')
psql "$dsn" -X -v ON_ERROR_STOP=1 -e -f "$trial/smoke.sql"
kill "$holder"
wait "$server" || true
tail -n 5 "$work/log/smoke-server.log"

if [[ -n ${RT_STORE:-} ]]; then
	"$RT_STORE" put "$work/pgmem-pg_textsearch" pgmem/pgmem
	for f in log/*.log; do "$RT_STORE" put "$f" "pgmem/$f"; done
fi
stamp "built and smoke-tested"
