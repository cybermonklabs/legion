#!/usr/bin/env bash
# Runs inside the oracle Job (oracle-job.sh embeds this file). For one commit of a public repository it
# clones the full history anonymously, checks out the commit, builds a fresh full stock CodeGraph
# index with `codegraph init --yes --local-only .`, and runs each fixture command against it
# (run-commands.mjs). It then builds a second fresh index of the same commit at another path and
# runs the commands again, once on that index and once on the first index copied to that path, to
# show whether the answers depend on the build or on the checkout's path. It uploads one results.tgz
# to the build I/O bucket: out/infra/<run>/<pod>/results.tgz.
#
# Environment (set by oracle-job.sh): ORACLE_REPO (owner/name), ORACLE_COMMIT (40 hex), ORACLE_REF
# (a ref that holds the commit, or empty), ORACLE_RUN, ORACLE_IMAGE, ORACLE_BUCKET (empty: keep
# results.tgz and upload nothing), ORACLE_FIXTURE_JSON, ORACLE_RUNNER_MJS; ORACLE_ROOT (default
# /scratch/oracle) for a local trial on a small repository.
#
# As the service does, every git call, the build and the queries run with GIT_CONFIG_NOSYSTEM=1 and
# GIT_CONFIG_GLOBAL=/dev/null (no system or global excludes file or filter changes the file set), and
# the checkout's directory is named after the repository, as `git clone` names it.
set -uo pipefail
: "${ORACLE_REPO:?}" "${ORACLE_COMMIT:?}" "${ORACLE_REF?}" "${ORACLE_RUN:?}" "${ORACLE_IMAGE:?}" "${ORACLE_BUCKET?}"
: "${ORACLE_FIXTURE_JSON:?}" "${ORACLE_RUNNER_MJS:?}"

root=${ORACLE_ROOT:-/scratch/oracle}
out=$root/out
mkdir -p "$out" "$root/tmp" "$root/home"
export TMPDIR=$root/tmp GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
log=$out/job.log

now_ms() { date +%s%3N; }

fail() {
  printf 'oracle-error: %s\n' "$*" >&2
  exit 1
}

# One fresh full build in $1 (a checkout), output in $out/build-$2.*; prints its time in ms on fd 3.
build_index() {
  local tree=$1 tag=$2 home start end rc
  home=$(mktemp -d "$TMPDIR/build-home.XXXXXX")
  start=$(now_ms)
  (cd "$tree" && HOME=$home "$engine" init --yes --local-only .) >"$out/build-$tag.stdout" 2>"$out/build-$tag.stderr"
  rc=$?
  end=$(now_ms)
  rm -rf -- "$home"
  printf 'build %s: exit %s in %s ms; index %s bytes; cgroup memory.peak %s\n' "$tag" "$rc" "$((end - start))" \
    "$(du -sb "$tree/.codegraph" 2>/dev/null | cut -f1)" "$(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo unread)"
  for stream in stdout stderr; do
    printf 'build %s %s, last lines:\n' "$tag" "$stream"
    tr '\r' '\n' <"$out/build-$tag.$stream" | grep -v '^[[:space:]]*$' | tail -n 4
  done
  [[ $rc -eq 0 ]] || fail "build $tag exited $rc"
  [[ -s "$tree/.codegraph/codegraph.db" ]] || fail "build $tag left no .codegraph/codegraph.db"
  (cd "$tree" && HOME=$TMPDIR "$engine" status --path "$tree") >"$out/status-$tag.txt" 2>&1 || true
  printf '%s' "$((end - start))" >&3
}

checkout() {
  local tree=$1 source=$2
  git clone --quiet --no-checkout "$source" "$tree" || return 1
  git -C "$tree" remote set-url origin "$url" || return 1
  if ! git -C "$tree" cat-file -e "$ORACLE_COMMIT^{commit}" 2>/dev/null; then
    git -C "$tree" fetch --quiet origin "$ORACLE_COMMIT" ||
      { [[ -n "$ORACLE_REF" ]] && git -C "$tree" fetch --quiet origin "$ORACLE_REF"; } || return 1
  fi
  git -C "$tree" checkout --quiet --detach "$ORACLE_COMMIT" || return 1
  [[ $(git -C "$tree" rev-parse HEAD) == "$ORACLE_COMMIT" ]] || return 1
  [[ $(git -C "$tree" rev-parse --is-shallow-repository) == false ]] || return 1
  [[ -z $(git -C "$tree" status --porcelain --untracked-files=all) ]] || return 1
}

main() {
  local started clone_start clone_end a b build_a_ms build_b_ms
  started=$(date -u +%FT%TZ)
  [[ $ORACLE_COMMIT =~ ^[0-9a-f]{40}$ ]] || fail "ORACLE_COMMIT is not 40 hex"
  [[ $ORACLE_REPO =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || fail "ORACLE_REPO is not owner/name"
  for tool in git curl tar gzip sha256sum du; do command -v "$tool" >/dev/null || fail "$tool missing"; done
  printf '%s' "$ORACLE_FIXTURE_JSON" >"$root/fixture.json"
  printf '%s' "$ORACLE_RUNNER_MJS" >"$root/run-commands.mjs"

  if [[ -x /opt/codegraph/libexec/codegraph ]]; then engine=/opt/codegraph/libexec/codegraph; else engine=/opt/codegraph/bin/codegraph; fi
  node=/opt/codegraph/node
  [[ -x $engine && -x $node ]] || fail "no CodeGraph at /opt/codegraph"
  printf 'oracle: repo %s commit %s ref %s run %s image %s engine %s\n' \
    "$ORACLE_REPO" "$ORACLE_COMMIT" "${ORACLE_REF:-none}" "$ORACLE_RUN" "$ORACLE_IMAGE" "$engine"
  engine_version=$(HOME=$TMPDIR "$engine" --version) || fail "codegraph --version failed"
  node_version=$("$node" --version)
  lib_sha256=$(cd /opt/codegraph && find lib -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)
  launcher_sha256=$(sha256sum "$engine" | cut -d' ' -f1)
  printf 'engine %s node %s lib-sha256 %s launcher-sha256 %s\n' "$engine_version" "$node_version" "$lib_sha256" "$launcher_sha256"

  export HOME=$root/home
  url=https://github.com/$ORACLE_REPO.git
  a=$root/a/${ORACLE_REPO#*/}
  b=$root/b/${ORACLE_REPO#*/}
  mkdir -p "$root/a" "$root/b"
  clone_start=$(now_ms)
  checkout "$a" "$url" || fail "could not check out $ORACLE_COMMIT from $url"
  clone_end=$(now_ms)
  tracked=$(git -C "$a" ls-files | wc -l)
  printf 'checkout a: %s tracked files in %s ms\n' "$tracked" "$((clone_end - clone_start))"

  build_a_ms=$(build_index "$a" a 3>&1 >&2) || exit 1
  printf '%s\n' "$ORACLE_COMMIT" >"$out/oracle-commit"
  "$node" "$root/run-commands.mjs" --engine "$engine" --tree "$a" --fixture "$root/fixture.json" --out "$out/oracle" ||
    fail "a fixture command did not run on index a"
  printf '%s\n' "$ORACLE_COMMIT" >"$out/oracle/commit"

  checkout "$b" "$a" || fail "could not check out $ORACLE_COMMIT at the second path"
  build_b_ms=$(build_index "$b" b 3>&1 >&2) || exit 1
  "$node" "$root/run-commands.mjs" --engine "$engine" --tree "$b" --fixture "$root/fixture.json" --out "$out/second-build" ||
    fail "a fixture command did not run on index b"
  printf '%s\n' "$ORACLE_COMMIT" >"$out/second-build/commit"
  mv "$b/.codegraph" "$root/b/codegraph-b"
  cp -a "$a/.codegraph" "$b/.codegraph"
  "$node" "$root/run-commands.mjs" --engine "$engine" --tree "$b" --fixture "$root/fixture.json" --out "$out/relocated" ||
    fail "a fixture command did not run on index a at path b"
  printf '%s\n' "$ORACLE_COMMIT" >"$out/relocated/commit"

  # shellcheck disable=SC2016 # the Node program reads its values from the environment
  ORACLE_STARTED=$started ORACLE_ENDED=$(date -u +%FT%TZ) ORACLE_TRACKED=$tracked \
    ORACLE_MEMORY_PEAK=$(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo unread) \
    ORACLE_CLONE_MS=$((clone_end - clone_start)) ORACLE_BUILD_A_MS=$build_a_ms ORACLE_BUILD_B_MS=$build_b_ms \
    ORACLE_ENGINE=$engine ORACLE_ENGINE_VERSION=$engine_version ORACLE_NODE_VERSION=$node_version \
    ORACLE_LIB_SHA256=$lib_sha256 ORACLE_LAUNCHER_SHA256=$launcher_sha256 ORACLE_TREE=$a ORACLE_OUT=$out ORACLE_ROOT=$root \
    "$node" --input-type=module -e '
      import { readFileSync, writeFileSync } from "node:fs";
      const e = process.env;
      const read = (dir) => JSON.parse(readFileSync(`${e.ORACLE_OUT}/${dir}/commands.json`, "utf8"));
      const oracle = read("oracle"), second = read("second-build"), relocated = read("relocated");
      const same = (other) => Object.fromEntries(oracle.map((c, i) => [c.name, other[i].stdoutSha256 === c.stdoutSha256]));
      const settings = Object.fromEntries(Object.entries(e).filter(([k]) => /^(CODEGRAPH_|DO_NOT_TRACK$|GIT_CONFIG_|LANG$|LC_|TZ$|NODE_)/.test(k)).sort());
      const result = {
        repo: `github.com/${e.ORACLE_REPO}`, commit: e.ORACLE_COMMIT, ref: e.ORACLE_REF || null, run: e.ORACLE_RUN,
        pod: e.HOSTNAME, image: e.ORACLE_IMAGE, started: e.ORACLE_STARTED, ended: e.ORACLE_ENDED,
        engine: { path: e.ORACLE_ENGINE, version: e.ORACLE_ENGINE_VERSION, node: e.ORACLE_NODE_VERSION,
          libSha256: e.ORACLE_LIB_SHA256, launcherSha256: e.ORACLE_LAUNCHER_SHA256, settings },
        build: { command: ["init", "--yes", "--local-only", "."], tree: e.ORACLE_TREE, trackedFiles: Number(e.ORACLE_TRACKED) },
        timings: { cloneMs: Number(e.ORACLE_CLONE_MS), buildMs: Number(e.ORACLE_BUILD_A_MS), secondBuildMs: Number(e.ORACLE_BUILD_B_MS),
          cgroupMemoryPeak: e.ORACLE_MEMORY_PEAK },
        fixture: JSON.parse(readFileSync(`${e.ORACLE_ROOT}/fixture.json`, "utf8")),
        commands: oracle,
        stability: { secondBuildEqual: same(second), relocatedEqual: same(relocated) },
      };
      writeFileSync(`${e.ORACLE_OUT}/oracle/result.json`, JSON.stringify(result, null, 2) + "\n");
      console.log("oracle-result-json " + JSON.stringify(result));
    ' || fail "could not write result.json"
}

upload() {
  local file=$1 object=$2 token
  token=$(curl -fsS -H 'Metadata-Flavor: Google' \
    http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token |
    /opt/codegraph/node -e 'let s="";process.stdin.on("data",d=>s+=d).on("end",()=>{const t=JSON.parse(s).access_token;if(!t)process.exit(1);process.stdout.write(t)})') ||
    return 1
  printf 'Authorization: Bearer %s' "$token" |
    curl -fsS -o /dev/null -H @- -X POST -T "$file" \
      "https://storage.googleapis.com/upload/storage/v1/b/$ORACLE_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=${object//\//%2F}"
}

status=0
main 2>&1 | tee -a "$log"
status=${PIPESTATUS[0]}
printf 'oracle-exit=%s\n' "$status" | tee -a "$log"
tar -czf "$root/results.tgz" -C "$out" . || exit 1
digest=$(sha256sum "$root/results.tgz" | cut -d' ' -f1)
object="out/infra/$ORACLE_RUN/$HOSTNAME/results.tgz"
if [[ -z $ORACLE_BUCKET ]]; then
  printf 'oracle-result=%s sha256 %s (no bucket: not uploaded)\n' "$root/results.tgz" "$digest"
elif upload "$root/results.tgz" "$object"; then
  printf 'oracle-result=gs://%s/%s sha256 %s bytes %s\n' "$ORACLE_BUCKET" "$object" "$digest" "$(stat -c %s "$root/results.tgz")"
else
  printf 'oracle-error: upload of %s failed\n' "$object"
  status=3
fi
exit "$status"
