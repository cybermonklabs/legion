#!/usr/bin/env bash
# Runs inside the oracle Job (oracle-job.sh embeds this file). For one commit it clones the full
# history from GitHub, checks out the commit, builds a fresh full stock CodeGraph index with
# `codegraph init --yes --local-only .` in an empty .codegraph directory made first, chooses the
# commit's fixture from its first-parent diff and that index (make-sample.mjs), and runs each
# fixture command against the index (run-commands.mjs).
# It then builds a second fresh index of the same commit at another path and runs the commands
# again, once on that index and once on the first index copied to that path, to show whether the
# answers depend on the build or on the checkout's path (verification v21 c-r36: a difference
# between two fresh builds makes the check UNKNOWN).
#
# Two output routes:
#   - public repository (ORACLE_PRIVATE empty): the clone is anonymous, and one results.tgz with the
#     answers in bytes goes to the build I/O bucket, out/infra/<run>/<pod>/results.tgz.
#   - private repository (ORACLE_PRIVATE=1): the clone uses the pod's own GitHub credential, which
#     `git credential fill` gives (the session pods' route). The answers, the fixture's argv, the
#     build's output and everything else that holds the repository's paths, symbols or source stay
#     in $root/private on the pod's own disk. The output holds only SHA-256 digests, byte counts,
#     exit statuses, times and counts (result.json, sample-public.json): it is printed to the pod
#     log as base64 chunks with its SHA-256, and nothing is uploaded (rulings 102 and 145).
#
# Environment (set by oracle-job.sh): ORACLE_REPO (owner/name), ORACLE_COMMIT (40 hex), ORACLE_REF
# (a ref that holds the commit, or empty), ORACLE_RUN, ORACLE_IMAGE, ORACLE_BUCKET (empty: keep
# results.tgz and upload nothing), ORACLE_PRIVATE (1 for the private route), ORACLE_RUNNER_MJS and
# ORACLE_SAMPLER_MJS (the two Node programs), ORACLE_FIXTURE_JSON (optional extra fixed commands);
# ORACLE_ROOT (default /scratch/oracle), ORACLE_MAX_SYMBOLS (default 4).
#
# As the service does, every git call, the build and the queries run with GIT_CONFIG_NOSYSTEM=1 and
# GIT_CONFIG_GLOBAL=/dev/null (no system or global excludes file or filter changes the file set), and
# the checkout's directory is named after the repository, as `git clone` names it.
set -uo pipefail
: "${ORACLE_REPO:?}" "${ORACLE_COMMIT:?}" "${ORACLE_REF?}" "${ORACLE_RUN:?}" "${ORACLE_IMAGE:?}" "${ORACLE_BUCKET?}"
: "${ORACLE_RUNNER_MJS:?}" "${ORACLE_SAMPLER_MJS:?}"
private=${ORACLE_PRIVATE:-}

root=${ORACLE_ROOT:-/scratch/oracle}
out=$root/out
priv=$root/private
mkdir -p "$out" "$priv" "$root/tmp" "$root/home"
chmod 700 "$priv"
log=$out/job.log

# The clone credential of the private route: read once with the pod's own git configuration, then
# given to the clone's git alone, in its environment (never a command line or a file).
clone_header=''
if [[ -n $private ]]; then
  token=$(printf 'protocol=https\nhost=github.com\npath=%s.git\n\n' "$ORACLE_REPO" | git credential fill 2>/dev/null |
    sed -n 's/^password=//p')
  [[ -n $token ]] && clone_header="Authorization: Basic $(printf 'x-access-token:%s' "$token" | base64 -w0)"
  unset token
fi
unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS
for var in "${!GIT_CONFIG_KEY_@}" "${!GIT_CONFIG_VALUE_@}"; do unset "$var"; done
export TMPDIR=$root/tmp GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null

now_ms() { date +%s%3N; }

fail() {
  printf 'oracle-error: %s\n' "$*" >&2
  exit 1
}

# An empty .codegraph directory in checkout $1, in place of anything the commit tracks there:
# stock init prints "Already initialized" and exits 0 on a tracked database, which would then
# stand for a fresh build, and it follows a tracked symlink out of the checkout. rm removes a
# symlink itself, never what it points to; mkdir without -p fails on anything left there.
fresh_index_dir() {
  local dir=$1/.codegraph
  rm -rf -- "$dir" && mkdir -- "$dir" && [[ -d $dir && ! -L $dir ]]
}

# One fresh full build in $1 (a checkout), output in $priv/build-$2.*; prints its time in ms on fd 3.
build_index() {
  local tree=$1 tag=$2 home start end rc
  fresh_index_dir "$tree" || fail "could not make an empty .codegraph for build $tag"
  home=$(mktemp -d "$TMPDIR/build-home.XXXXXX")
  start=$(now_ms)
  (cd "$tree" && HOME=$home "$engine" init --yes --local-only .) >"$priv/build-$tag.stdout" 2>"$priv/build-$tag.stderr"
  rc=$?
  end=$(now_ms)
  rm -rf -- "$home"
  printf 'build %s: exit %s in %s ms; index %s bytes; cgroup memory.peak %s\n' "$tag" "$rc" "$((end - start))" \
    "$(du -sb "$tree/.codegraph" 2>/dev/null | cut -f1)" "$(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo unread)"
  if [[ -z $private ]]; then
    for stream in stdout stderr; do
      printf 'build %s %s, last lines:\n' "$tag" "$stream"
      tr '\r' '\n' <"$priv/build-$tag.$stream" | grep -v '^[[:space:]]*$' | tail -n 4
    done
  fi
  [[ $rc -eq 0 ]] || fail "build $tag exited $rc"
  [[ -s "$tree/.codegraph/codegraph.db" ]] || fail "build $tag left no .codegraph/codegraph.db"
  (cd "$tree" && HOME=$TMPDIR "$engine" status --path "$tree") >"$priv/status-$tag.txt" 2>&1 || true
  printf '%s' "$((end - start))" >&3
}

# The credential header, when given, goes to the clone's and the fetch's git alone, in their environment.
authed_git() {
  if [[ -n $header ]]; then
    GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.https://github.com/.extraheader GIT_CONFIG_VALUE_0=$header git "$@"
  else
    git "$@"
  fi
}

checkout() {
  local tree=$1 source=$2 header=${3:-}
  authed_git clone --quiet --no-checkout "$source" "$tree" || return 1
  git -C "$tree" remote set-url origin "$url" || return 1
  if ! git -C "$tree" cat-file -e "$ORACLE_COMMIT^{commit}" 2>/dev/null; then
    # A pull request's head is not under refs/heads of the clone; fetch the commit itself.
    authed_git -C "$tree" fetch --quiet origin "$ORACLE_COMMIT" ||
      { [[ -n "$ORACLE_REF" ]] && authed_git -C "$tree" fetch --quiet origin "$ORACLE_REF"; } || return 1
  fi
  git -C "$tree" checkout --quiet --detach "$ORACLE_COMMIT" || return 1
  [[ $(git -C "$tree" rev-parse HEAD) == "$ORACLE_COMMIT" ]] || return 1
  [[ $(git -C "$tree" rev-parse --is-shallow-repository) == false ]] || return 1
  [[ -z $(git -C "$tree" status --porcelain --untracked-files=all) ]] || return 1
}

run_fixture() { # <tree> <dir under $priv>
  "$node" "$root/run-commands.mjs" --engine "$engine" --tree "$1" --fixture "$priv/fixture.json" --out "$priv/$2" &&
    printf '%s\n' "$ORACLE_COMMIT" >"$priv/$2/commit"
}

main() {
  local started clone_start clone_end a b build_a_ms build_b_ms
  started=$(date -u +%FT%TZ)
  [[ $ORACLE_COMMIT =~ ^[0-9a-f]{40}$ ]] || fail "ORACLE_COMMIT is not 40 hex"
  [[ $ORACLE_REPO =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || fail "ORACLE_REPO is not owner/name"
  for tool in git curl tar gzip sha256sum du base64; do command -v "$tool" >/dev/null || fail "$tool missing"; done
  printf '%s' "$ORACLE_RUNNER_MJS" >"$root/run-commands.mjs"
  printf '%s' "$ORACLE_SAMPLER_MJS" >"$root/make-sample.mjs"
  [[ -z $private || -n $clone_header ]] || fail "the private route needs a GitHub credential from git credential fill; none was given"

  if [[ -x /opt/codegraph/libexec/codegraph ]]; then engine=/opt/codegraph/libexec/codegraph; else engine=/opt/codegraph/bin/codegraph; fi
  node=/opt/codegraph/node
  [[ -x $engine && -x $node ]] || fail "no CodeGraph at /opt/codegraph"
  printf 'oracle: repo %s commit %s ref %s run %s image %s engine %s route %s\n' \
    "$ORACLE_REPO" "$ORACLE_COMMIT" "${ORACLE_REF:-none}" "$ORACLE_RUN" "$ORACLE_IMAGE" "$engine" "$([[ -n $private ]] && echo private || echo public)"
  engine_version=$(HOME=$TMPDIR "$engine" --version) || fail "codegraph --version failed"
  node_version=$("$node" --version)
  git_version="$(command -v git) $(git --version)"
  lib_sha256=$(cd /opt/codegraph && find lib -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1)
  launcher_sha256=$(sha256sum "$engine" | cut -d' ' -f1)
  printf 'engine %s node %s lib-sha256 %s launcher-sha256 %s git %s\n' "$engine_version" "$node_version" "$lib_sha256" "$launcher_sha256" "$git_version"

  export HOME=$root/home
  url=https://github.com/$ORACLE_REPO.git
  a=$root/a/${ORACLE_REPO#*/}
  b=$root/b/${ORACLE_REPO#*/}
  mkdir -p "$root/a" "$root/b"
  clone_start=$(now_ms)
  checkout "$a" "$url" "$clone_header" || fail "could not check out $ORACLE_COMMIT from $url"
  clone_header=''
  clone_end=$(now_ms)
  tracked=$(git -C "$a" ls-files | wc -l)
  printf 'checkout a: %s tracked files in %s ms\n' "$tracked" "$((clone_end - clone_start))"

  build_a_ms=$(build_index "$a" a 3>&1 >&2) || exit 1
  "$node" "$root/make-sample.mjs" --tree "$a" --commit "$ORACLE_COMMIT" --repo "$ORACLE_REPO" \
    --max-symbols "${ORACLE_MAX_SYMBOLS:-4}" --out "$priv/fixture.json" --public-out "$out/sample-public.json" ||
    fail "could not choose the sample"
  if [[ -n ${ORACLE_FIXTURE_JSON:-} ]]; then
    printf '%s' "$ORACLE_FIXTURE_JSON" >"$root/extra-fixture.json"
    # shellcheck disable=SC2016 # a Node program
    "$node" -e '
      const fs = require("node:fs");
      const [file, extra] = process.argv.slice(1);
      const f = JSON.parse(fs.readFileSync(file, "utf8"));
      const x = JSON.parse(fs.readFileSync(extra, "utf8"));
      f.commands.push(...x.commands.map((c) => ({ name: `fixed-${c.name}`, tool: c.tool, argv: c.argv })));
      fs.writeFileSync(file, JSON.stringify(f, null, 2) + "\n");
    ' "$priv/fixture.json" "$root/extra-fixture.json" || fail "could not add the fixed commands"
  fi
  # A public repository's argv list goes to the log at once, so the service can be asked while the second build runs.
  [[ -n $private ]] || printf 'oracle-fixture-json %s\n' \
    "$("$node" -e 'process.stdout.write(JSON.stringify(JSON.parse(require("node:fs").readFileSync(process.argv[1], "utf8"))))' "$priv/fixture.json")"
  run_fixture "$a" oracle || fail "a fixture command did not run on index a"

  checkout "$b" "$a" || fail "could not check out $ORACLE_COMMIT at the second path"
  build_b_ms=$(build_index "$b" b 3>&1 >&2) || exit 1
  run_fixture "$b" second-build || fail "a fixture command did not run on index b"
  mv "$b/.codegraph" "$root/b/codegraph-b"
  cp -a "$a/.codegraph" "$b/.codegraph"
  run_fixture "$b" relocated || fail "a fixture command did not run on index a at path b"

  # shellcheck disable=SC2016 # the Node program reads its values from the environment
  ORACLE_STARTED=$started ORACLE_ENDED=$(date -u +%FT%TZ) ORACLE_TRACKED=$tracked \
    ORACLE_MEMORY_PEAK=$(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo unread) \
    ORACLE_CLONE_MS=$((clone_end - clone_start)) ORACLE_BUILD_A_MS=$build_a_ms ORACLE_BUILD_B_MS=$build_b_ms \
    ORACLE_ENGINE=$engine ORACLE_ENGINE_VERSION=$engine_version ORACLE_NODE_VERSION=$node_version ORACLE_GIT=$git_version \
    ORACLE_LIB_SHA256=$lib_sha256 ORACLE_LAUNCHER_SHA256=$launcher_sha256 ORACLE_TREE=$a ORACLE_OUT=$out ORACLE_PRIV=$priv \
    ORACLE_PRIVATE_ROUTE=$private \
    "$node" --input-type=module -e '
      import { readFileSync, writeFileSync, mkdirSync, copyFileSync } from "node:fs";
      const e = process.env;
      const isPrivate = e.ORACLE_PRIVATE_ROUTE !== "";
      const read = (dir) => JSON.parse(readFileSync(`${e.ORACLE_PRIV}/${dir}/commands.json`, "utf8"));
      const oracle = read("oracle"), second = read("second-build"), relocated = read("relocated");
      const sameRun = (x, y) => x.stdoutSha256 === y.stdoutSha256 && x.stderrSha256 === y.stderrSha256 && x.exitCode === y.exitCode;
      const same = (other) => Object.fromEntries(oracle.map((c, i) => [c.name, other[i].name === c.name && sameRun(c, other[i])]));
      const settings = Object.fromEntries(Object.entries(e).filter(([k]) => /^(CODEGRAPH_|DO_NOT_TRACK$|GIT_CONFIG_(NOSYSTEM|GLOBAL)$|LANG$|LC_|TZ$|NODE_)/.test(k)).sort());
      const fixture = JSON.parse(readFileSync(`${e.ORACLE_PRIV}/fixture.json`, "utf8"));
      const publicFixture = JSON.parse(readFileSync(`${e.ORACLE_OUT}/sample-public.json`, "utf8"));
      const byName = Object.fromEntries(publicFixture.commands.map((c) => [c.name, c]));
      const digestsOnly = (c) => ({
        name: c.name, template: byName[c.name]?.template ?? null, argvSha256: byName[c.name]?.argvSha256 ?? null,
        exitCode: c.exitCode, signal: c.signal, error: c.error,
        stdoutBytes: c.stdoutBytes, stdoutSha256: c.stdoutSha256, stderrBytes: c.stderrBytes, stderrSha256: c.stderrSha256,
        stdoutNamesTreePath: c.stdoutNamesTreePath, ms: c.ms, repeatMs: c.repeatMs, repeatEqual: c.repeatEqual,
      });
      const result = {
        repo: `github.com/${e.ORACLE_REPO}`, commit: e.ORACLE_COMMIT, ref: e.ORACLE_REF || null, run: e.ORACLE_RUN,
        route: isPrivate ? "private: digests and byte counts only" : "public: answers in bytes",
        pod: e.HOSTNAME, image: e.ORACLE_IMAGE, started: e.ORACLE_STARTED, ended: e.ORACLE_ENDED,
        engine: { path: e.ORACLE_ENGINE, version: e.ORACLE_ENGINE_VERSION, node: e.ORACLE_NODE_VERSION, git: e.ORACLE_GIT,
          libSha256: e.ORACLE_LIB_SHA256, launcherSha256: e.ORACLE_LAUNCHER_SHA256, settings },
        build: { command: ["init", "--yes", "--local-only", "."], tree: e.ORACLE_TREE, trackedFiles: Number(e.ORACLE_TRACKED) },
        timings: { cloneMs: Number(e.ORACLE_CLONE_MS), buildMs: Number(e.ORACLE_BUILD_A_MS), secondBuildMs: Number(e.ORACLE_BUILD_B_MS),
          cgroupMemoryPeak: e.ORACLE_MEMORY_PEAK },
        sample: publicFixture.sample,
        ...(isPrivate ? { publicFixture } : { fixture }),
        commands: isPrivate ? oracle.map(digestsOnly) : oracle,
        stability: { compared: "stdout, stderr and exit status", secondBuildEqual: same(second), relocatedEqual: same(relocated) },
      };
      mkdirSync(`${e.ORACLE_OUT}/oracle`, { recursive: true });
      writeFileSync(`${e.ORACLE_OUT}/oracle/result.json`, JSON.stringify(result, null, 2) + "\n");
      writeFileSync(`${e.ORACLE_OUT}/oracle/commit`, e.ORACLE_COMMIT + "\n");
      for (const [dir, runs] of [["second-build", second], ["relocated", relocated]]) {
        mkdirSync(`${e.ORACLE_OUT}/${dir}`, { recursive: true });
        writeFileSync(`${e.ORACLE_OUT}/${dir}/digests.json`,
          JSON.stringify({ commit: e.ORACLE_COMMIT, commands: runs.map(digestsOnly) }, null, 2) + "\n");
      }
      if (!isPrivate) {
        writeFileSync(`${e.ORACLE_OUT}/fixture.json`, JSON.stringify(fixture, null, 2) + "\n");
        for (const [dir, runs] of [["oracle", oracle], ["second-build", second], ["relocated", relocated]]) {
          for (const c of runs) for (const s of ["stdout", "stderr", "exit"]) copyFileSync(`${e.ORACLE_PRIV}/${dir}/${c.name}.${s}`, `${e.ORACLE_OUT}/${dir}/${c.name}.${s}`);
          copyFileSync(`${e.ORACLE_PRIV}/${dir}/commit`, `${e.ORACLE_OUT}/${dir}/commit`);
        }
        for (const f of ["build-a.stdout", "build-a.stderr", "build-b.stdout", "build-b.stderr", "status-a.txt", "status-b.txt"]) copyFileSync(`${e.ORACLE_PRIV}/${f}`, `${e.ORACLE_OUT}/${f}`);
      }
      const unequal = Object.entries(result.stability.secondBuildEqual).filter(([, v]) => !v).length;
      console.log(`oracle-summary: sample ${result.sample.state} symbols ${result.sample.symbols} commands ${oracle.length} second-build-unequal ${unequal} relocated-unequal ${Object.values(result.stability.relocatedEqual).filter((v) => !v).length}`);
      if (!isPrivate) console.log("oracle-result-json " + JSON.stringify(result));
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
if [[ -n $private ]]; then
  # Only digests leave: refuse an output that holds an answer, a build's output or the full fixture.
  if find "$out" -type f ! -name job.log ! -name result.json ! -name sample-public.json ! -name digests.json ! -name commit | grep -q .; then
    printf 'oracle-error: the private output holds a file that is not digests; nothing is printed\n'
    exit 3
  fi
  # ...and a result.json or digests.json that carries argv or the full fixture.
  # shellcheck disable=SC2016 # a Node program
  if ! find "$out" \( -name result.json -o -name digests.json \) -print0 | xargs -0 /opt/codegraph/node -e '
      const fs = require("node:fs");
      for (const file of process.argv.slice(1)) {
        const r = JSON.parse(fs.readFileSync(file, "utf8"));
        if (r.fixture || (r.commands ?? []).some((c) => "argv" in c || "fullArgv" in c)) process.exit(1);
      }'; then
    printf 'oracle-error: the private output carries argv; nothing is printed\n'
    exit 3
  fi
fi
tar -czf "$root/results.tgz" -C "$out" . || exit 1
digest=$(sha256sum "$root/results.tgz" | cut -d' ' -f1)
bytes=$(stat -c %s "$root/results.tgz")
object="out/infra/$ORACLE_RUN/$HOSTNAME/results.tgz"
if [[ -n $private ]]; then
  chunks=$(base64 -w 3000 "$root/results.tgz" | wc -l)
  base64 -w 3000 "$root/results.tgz" | awk -v n="$chunks" '{ printf "oracle-chunk %d/%d %s\n", NR, n, $0 }'
  printf 'oracle-result=log sha256 %s bytes %s chunks %s\n' "$digest" "$bytes" "$chunks"
elif [[ -z $ORACLE_BUCKET ]]; then
  printf 'oracle-result=%s sha256 %s (no bucket: not uploaded)\n' "$root/results.tgz" "$digest"
elif upload "$root/results.tgz" "$object"; then
  printf 'oracle-result=gs://%s/%s sha256 %s bytes %s\n' "$ORACLE_BUCKET" "$object" "$digest" "$bytes"
else
  printf 'oracle-error: upload of %s failed\n' "$object"
  status=3
fi
exit "$status"
