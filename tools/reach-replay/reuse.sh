#!/usr/bin/env bash
# Reach replay: for each base of COMMITS, how many tests of CI's test population a one-file edit
# makes Bazel run again rather than serve from its cache. README.md gives the inputs, the outputs,
# the controls and the rule for UNKNOWN; count.py judges each run.
#
# A --run_under wrapper acknowledges sharding without running the test body. The replay then
# counts re-keyed test actions, which is what decides a rerun under a cache keyed by them.
# Bazel's local action cache keeps one key per test, the last one run, so a revert runs
# again exactly the tests its edit re-keyed.
set -uo pipefail
SCRATCH=${SCRATCH:-/scratch}
SRC=$SCRATCH/src
OUT=$SCRATCH/out
REPO_CACHE=$SCRATCH/repocache
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
COUNT=$here/count.py

die() { echo "reuse.sh: $*" >&2; exit 2; }
stamp() { echo "== $(date -u +%H:%M:%SZ) $*"; }
up() {
  [ -n "${OUTPUT:-}" ] || return 0
  gcloud storage cp "$@" "$OUTPUT/" > "$SCRATCH/tmp/up.log" 2>&1 || { echo "upload failed:"; cat "$SCRATCH/tmp/up.log"; }
}

# Bash reads a script as it runs it, and each base's checkout rewrites the tree.
case "$here/" in "$SRC"/*) die "copy reuse.sh and count.py out of $SRC first" ;; esac
[ -f "$COUNT" ] || die "no count.py beside reuse.sh"
[ -n "${COMMITS:-}" ] || die "COMMITS names no base (label=sha ...)"
[[ ${JOB_NAME:-} =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || die "JOB_NAME must be the Job's name, the nonce of every edit"
[ -r "${EDITS:-}" ] || die "EDITS names no readable file"
mapfile -t edits < <(awk 'NF { sub(/[ \t\r]+$/, ""); print }' "$EDITS")
declare -A bases
labels=()
for pair in $COMMITS; do
  label=${pair%%=*} sha=${pair#*=}
  [[ $label =~ ^[A-Za-z0-9._-]+$ && $sha =~ ^[0-9a-f]{40}$ ]] || die "COMMITS entry $pair is not label=<full sha>"
  [ -z "${bases[$label]:-}" ] || die "COMMITS repeats the label $label"
  bases[$label]=$sha
  labels+=("$label")
done

mkdir -p "$OUT" "$REPO_CACHE" "$HOME" "$SCRATCH/tmp"
RUN_UNDER=$SCRATCH/reach-replay-noop
if [ "${CHECK:-}" != 1 ]; then
  cat > "$RUN_UNDER" <<'SH' || die "cannot write $RUN_UNDER"
#!/bin/sh
if [ -n "${TEST_SHARD_STATUS_FILE:-}" ]; then
  touch -- "$TEST_SHARD_STATUS_FILE"
fi
SH
  chmod +x "$RUN_UNDER" || die "cannot make $RUN_UNDER executable"
fi
# The repository's .bazelrc caps the server's heap at 1 GiB, which the population's graph outgrows.
# The home rc is read after the workspace rc, so its -Xmx is the one the JVM keeps.
{
  echo "startup --host_jvm_args=-Xmx24g"
  echo "common --repository_cache=$REPO_CACHE"
  echo "common --jobs=48"
} >> "$HOME/.bazelrc"
cd "$SRC" || die "no checkout at $SRC"

checkout() {
  git fetch -q --depth=1 origin "$1" && git checkout -q --detach FETCH_HEAD && git clean -fdxq &&
    [ "$(git rev-parse HEAD)" = "$1" ]
}

# The query .github/scripts/ci-targets/targets.py's population() asks over //... at this base, so
# the population follows that base's own rule; no route's exclusions (left_out) apply.
population_query() {
  python3 - <<'PY'
import sys
sys.path.insert(0, ".github/scripts/ci-targets")
import targets
queries = []
targets.query_xml = lambda expression: queries.append(expression) or {}
targets.population(None)
if len(queries) != 1:
    sys.exit(f"targets.population(None) asked {len(queries)} queries, not one")
print(queries[0])
PY
}

# An edit names the Job, so no cache holds a result for it from another run, and is a change the
# file's compiler keeps: a Go linker and a bundler drop code nothing reaches, so the Go edit stores
# the name from an init function and the script edit sets it on globalThis. A file read whole (a
# script, a config, a migration, a document) keeps a comment.
nonce_edit() {
  local path=$1 text
  case "${path##*/}" in
    *.go) printf -v text '\nvar reachReplayNonce string\n\nfunc init() { reachReplayNonce = "%s" }\n' "$JOB_NAME" ;;
    *.d.ts | *.d.mts | *.d.cts) printf -v text '\ndeclare const reachReplayNonce: "%s";\n' "$JOB_NAME" ;;
    *.ts | *.tsx | *.mts | *.cts | *.js | *.jsx | *.mjs | *.cjs)
      printf -v text '\nReflect.set(globalThis, "reachReplayNonce", "%s");\n' "$JOB_NAME" ;;
    *.lean) printf -v text '\ndef reachReplayNonce : String := "%s"\n' "$JOB_NAME" ;;
    *.py | *.bzl | *.star | BUILD | BUILD.bazel | *.BUILD | MODULE.bazel | *.MODULE.bazel | WORKSPACE | WORKSPACE.bazel)
      printf -v text '\n_REACH_REPLAY_NONCE = "%s"\n' "$JOB_NAME" ;;
    *.sql) printf -v text '\n-- reach-replay nonce %s\n' "$JOB_NAME" ;;
    *.sh | *.bash | *.yaml | *.yml | *.toml | *.jq | *.txt | .bazelrc | *.bazelrc | *.cfg | *.ini | *.conf | \
      Dockerfile | *.Dockerfile | *.dockerfile | Makefile | *.mk | .gitignore)
      printf -v text '\n# reach-replay nonce %s\n' "$JOB_NAME" ;;
    *.md | *.html | *.htm | *.xml | *.svg) printf -v text '\n<!-- reach-replay nonce %s -->\n' "$JOB_NAME" ;;
    *.jsonl) printf -v text '{"reachReplayNonce": "%s"}\n' "$JOB_NAME" ;;
    *.json | *.har)
      python3 - "$path" "$JOB_NAME" <<'PY'
import json, sys
path, nonce = sys.argv[1], sys.argv[2]
text = open(path).read()
value = json.loads(text)
if not isinstance(value, dict):
    sys.exit("the top-level JSON value is not an object")
start = text.index("{") + 1
entry = f'"reachReplayNonce": {json.dumps(nonce)}' + ("," if value else "")
edited = text[:start] + entry + text[start:]
json.loads(edited)
open(path, "w").write(edited)
PY
      return ;;
    *) echo "no edit form for ${path##*/}"; return 1 ;;
  esac
  [ -z "$(tail -c1 "$path")" ] || echo >> "$path"
  printf '%s' "$text" >> "$path"
}

# Prints `applied`, or why the edit was not made.
apply_edit() {
  local path=$1 why
  git ls-files --error-unmatch -- "$path" > /dev/null 2>&1 || { echo "not a tracked file at the base"; return; }
  if [ -L "$path" ] || [ ! -f "$path" ]; then echo "not a regular file"; return; fi
  if ! why=$(nonce_edit "$path" 2>&1); then
    git checkout -q -- "$path"
    why=${why//$'\n'/ }
    echo "${why//$'\t'/ }"
    return
  fi
  if git diff --quiet -- "$path"; then echo "the edit changed nothing"; return; fi
  echo applied
}

phases=()
run_phase() {
  local label=$1 phase=$2 file=$OUT/$1-$2
  phases+=("$label-$phase")
  stamp "$label $phase"
  git diff --stat | tail -3
  git diff | head -20
  local started=$SECONDS rc
  bazel test --config=ci --run_under="$RUN_UNDER" --keep_going --test_output=summary --noshow_progress \
    --build_event_json_file="$file.bep.json" --target_pattern_file="$OUT/$label-population.txt" \
    > "$file.log" 2>&1
  rc=$?
  local elapsed=$((SECONDS - started))
  printf '%s\t%s\t%s\n' "$phase" "$rc" "$elapsed" >> "$OUT/$label-phases.tsv"
  echo "$label $phase bazel exit $rc elapsed ${elapsed}s"
  tail -5 "$file.log"
  python3 "$COUNT" count "$file.bep.json" "$OUT/$label-external.txt" "$OUT/$label-population.txt" > "$file.count.txt"
  head -3 "$file.count.txt"
  up "$file.bep.json" "$file.log" "$file.count.txt"
}

configure_population() {
  local label=$1 status=$2 rc labels
  if ! labels=$(paste -sd ' ' "$OUT/$label-unconfigured.txt") ||
    ! printf 'set(%s)\n' "$labels" > "$OUT/$label-compatibility.query"; then
    echo "compatibility_exit could not write query" >> "$status"
    return 1
  fi
  bazel cquery --config=ci --notool_deps --query_file="$OUT/$label-compatibility.query" \
    --output=starlark \
    --starlark:expr='("incompatible" if "IncompatiblePlatformProvider" in providers(target) else "compatible") + "\t" + str(target.label)' \
    > "$OUT/$label-compatibility.tsv" 2> "$OUT/$label-compatibility.err"
  rc=$?
  if (( rc == 0 )); then
    python3 "$COUNT" partition "$OUT" "$label" \
      > "$OUT/$label-compatibility-counts.txt" 2>> "$OUT/$label-compatibility.err"
    rc=$?
  fi
  echo "compatibility_exit $rc" >> "$status"
  if (( rc != 0 )); then
    cat "$OUT/$label-compatibility.err"
    return "$rc"
  fi
  cat "$OUT/$label-compatibility-counts.txt" "$OUT/$label-incompatible.txt"
}

measure() {
  local label=$1 sha=$2 status=$OUT/$1-status.txt n=0 number path state rc
  stamp "checkout $label $sha"
  echo "sha $sha" > "$status"
  : > "$OUT/$label-edits.tsv"
  : > "$OUT/$label-phases.tsv"
  if ! checkout "$sha"; then
    echo "checkout failed: $sha"
    echo "checkout fetch of $sha failed" >> "$status"
  elif ! population_query > "$OUT/$label-population.query" 2> "$OUT/$label-population.err"; then
    echo "checkout ok" >> "$status"
    echo "population_exit not asked: $(tail -1 "$OUT/$label-population.err")" >> "$status"
  else
    echo "checkout ok" >> "$status"
    bazel query --keep_going --output=label --query_file="$OUT/$label-population.query" \
      > "$OUT/$label-unconfigured.txt" 2>> "$OUT/$label-population.err"
    rc=$?
    if (( rc == 0 )) && [ ! -s "$OUT/$label-unconfigured.txt" ]; then rc=empty; fi
    echo "population_exit $rc" >> "$status"
    echo "$label unconfigured population: exit $rc $(wc -l < "$OUT/$label-unconfigured.txt")"
    grep -E '^(ERROR|WARNING)' "$OUT/$label-population.err" | head -10
  fi
  if grep -qx 'population_exit 0' "$status" && [ -s "$OUT/$label-unconfigured.txt" ]; then
    printf 'let p = (%s) in attr(tags, "\\bexternal\\b", %s)\n' "$(< "$OUT/$label-population.query")" "\$p" \
      > "$OUT/$label-external.query"
    bazel query --keep_going --output=label --query_file="$OUT/$label-external.query" \
      > "$OUT/$label-external-unconfigured.txt" 2> "$OUT/$label-external.err"
    rc=$?
    echo "external_exit $rc" >> "$status"
    if (( rc == 0 )); then
      configure_population "$label" "$status"
    fi
  fi
  if ! grep -qx 'compatibility_exit 0' "$status" || [ ! -s "$OUT/$label-population.txt" ]; then
    for path in "${edits[@]}"; do
      n=$((n + 1))
      printf '%02d\t%s\t%s\n' "$n" "$path" "base not measured" >> "$OUT/$label-edits.tsv"
    done
    python3 "$COUNT" summary "$OUT" "$label" > "$OUT/$label-summary.txt"
    up "$OUT/$label-summary.txt" "$status"
    return
  fi
  up "$OUT/$label-population.txt" "$OUT/$label-external.txt" \
    "$OUT/$label-incompatible.txt" "$OUT/$label-compatibility-counts.txt"

  run_phase "$label" base
  run_phase "$label" base-again
  for path in "${edits[@]}"; do
    n=$((n + 1))
    printf -v number '%02d' "$n"
    state=$(apply_edit "$path")
    printf '%s\t%s\t%s\n' "$number" "$path" "$state" >> "$OUT/$label-edits.tsv"
    if [ "$state" != applied ]; then
      echo "$label e$number $path: $state"
      continue
    fi
    run_phase "$label" "e$number"
    git checkout -q -- "$path"
    run_phase "$label" "r$number"
  done
  printf '\ntest:ci --test_env=REACH_REPLAY_NONCE=%s\n' "$JOB_NAME" >> .bazelrc
  run_phase "$label" positive
  git checkout -q -- .bazelrc
  python3 "$COUNT" summary "$OUT" "$label" > "$OUT/$label-summary.txt"
  up "$OUT/$label-summary.txt" "$OUT/$label-edits.tsv" "$OUT/$label-phases.tsv" "$status"
}

# CHECK=1: no build and no query. The bazel client prints the version the base's .bazelversion
# pins, which starts no server.
check() {
  local label=$1 sha=$2 n=0 applied=0 path state rule=ok bazel
  stamp "check $label $sha"
  if ! checkout "$sha"; then
    echo "RESULT CHECK $label $sha checkout=failed"
    return
  fi
  echo "bash $BASH_VERSION"
  git --version
  python3 --version
  # bazelisk writes its download lines to stderr; the version alone goes on stdout.
  if ! bazel=$(bazel --version 2> "$SCRATCH/tmp/bazel-version.err"); then
    bazel=failed
    cat "$SCRATCH/tmp/bazel-version.err"
  fi
  echo "bazel --version: $bazel"
  if command -v gcloud > /dev/null; then gcloud --version | head -1; fi
  echo "cpus $(nproc) cgroup-memory $(cat /sys/fs/cgroup/memory.max 2> /dev/null || echo unknown)"
  df -h "$SCRATCH" | tail -1
  if ! population_query; then rule=failed; fi
  for path in "${edits[@]}"; do
    n=$((n + 1))
    state=$(apply_edit "$path")
    echo "edit $path: $state"
    if [ "$state" = applied ]; then
      applied=$((applied + 1))
      git diff -U0 -- "$path" | grep '^+[^+]'
      git checkout -q -- "$path"
    fi
  done
  echo "RESULT CHECK $label $sha checkout=ok bazel=${bazel// /_} population-rule=$rule edits=$applied/$n"
}

for label in "${labels[@]}"; do
  if [ "${CHECK:-}" = 1 ]; then
    check "$label" "${bases[$label]}"
  else
    measure "$label" "${bases[$label]}"
  fi
done
if [ "${CHECK:-}" != 1 ]; then
  stamp "count files"
  for phase in "${phases[@]}"; do
    echo "==> $phase.count.txt <=="
    cat "$OUT/$phase.count.txt"
  done
  stamp "summaries"
  for label in "${labels[@]}"; do cat "$OUT/$label-summary.txt"; done
  for label in "${labels[@]}"; do grep -E '^(BASE|RESULT) ' "$OUT/$label-summary.txt"; done
fi
stamp "done"
