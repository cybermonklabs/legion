#!/usr/bin/env bash
# Reuse proof: for each commit in COMMITS (label=sha ...), the test targets that read the edited
# inputs (tests(//...) intersect rdeps(//..., set(<edited files>))) are run once with
# --run_under=/bin/true to fill Bazel's action cache, then again after each one-file edit. A test
# whose action key an edit changed runs again; every other test is a cache hit (cachedLocally).
# The test binaries are built as for a real run, and run_under makes each test action exit 0
# without running the test, so the count is of re-keyed test actions, which is what decides a
# rerun under any cache keyed by them (CI's remote cache is). Between edits the edit is reverted
# and the set run again (base-after-*), which puts back the base key of each test the edit
# re-keyed: that run must re-run the same tests the edit did, a check on the count itself.
# Edits:
#   e1-other-row  one pin of a row no row-copy reads: gotestsum's version
#   e1-jj-row     one field of the jj row, which fixturegit's jj_rows copies (positive control)
#   e2-go-file    one envoy Go file: an unexported function appended to $E2FILE
# All commits share one output base, so a later commit rebuilds only what differs.
set -uo pipefail
OUT=/scratch/out
REPO_CACHE=/scratch/repocache
mkdir -p "$OUT" "$REPO_CACHE" "$HOME" /scratch/tmp
# The repository's .bazelrc caps the server's heap at 1 GiB; a second commit measured in one server
# ran out of it (FATAL: bazel ran out of memory, exit 33, at 15:03Z on 2026-12-20). The home rc is
# read after the workspace rc, so its -Xmx is the one the JVM keeps.
{
  echo "startup --host_jvm_args=-Xmx24g"
  echo "common --repository_cache=$REPO_CACHE"
  echo "common --jobs=48"
} >> "$HOME/.bazelrc"
up() { gcloud storage cp "$@" "$OUTPUT/" > /scratch/tmp/up.log 2>&1 || { echo "upload failed:"; cat /scratch/tmp/up.log; }; }
stamp() { echo "== $(date -u +%H:%M:%SZ) $*"; }
cd /scratch/src || exit 1
git config user.email probe@example.invalid
git config user.name probe

edit_e1_other() {
  sed -i '/^  - name: gotestsum$/,/^  - name: /s/^    version: \(.*\)$/    version: \1-probe/' .github/ci-tools.yaml
}
edit_e1_jj() {
  sed -i '/^  - name: jj$/,/^  - name: /s/^    max_time: \([0-9]*\)$/    max_time: 9\1/' .github/ci-tools.yaml
}
edit_e2() {
  printf '\n// wideInputsProbe is a one-file edit of the reuse proof.\nfunc wideInputsProbe() {}\n' >> "$E2FILE"
}

run_phase() {
  local label=$1 phase=$2
  stamp "$label $phase"
  git diff --stat | tail -3
  git diff | head -20
  bazel test --config=ci --run_under=/bin/true --keep_going --test_output=summary --noshow_progress \
    --build_event_json_file="$OUT/$label-$phase.bep.json" --target_pattern_file="$OUT/$label-tests.txt" \
    > "$OUT/$label-$phase.log" 2>&1
  echo "$label $phase bazel exit $?"
  tail -5 "$OUT/$label-$phase.log"
  python3 /scratch/count.py "$OUT/$label-$phase.bep.json" "$OUT/$label-external.txt" "$OUT/$label-tests.txt" > "$OUT/$label-$phase.count.txt"
  cat "$OUT/$label-$phase.count.txt"
  up "$OUT/$label-$phase.bep.json" "$OUT/$label-$phase.log" "$OUT/$label-$phase.count.txt"
}

# Each commit of COMMITS, then each label=sha line the queue object $QUEUE gains while the pod
# runs, until the queue holds a line `done` (the pod keeps its output base warm for them).
measure() {
  local label=$1 sha=$2
  stamp "checkout $label $sha"
  git fetch -q --depth=1 origin "$sha" && git checkout -q --detach FETCH_HEAD && git clean -fdxq || { echo "checkout $sha failed"; return; }
  git rev-parse HEAD
  [ -f "$E2FILE" ] || { echo "no $E2FILE at $label"; return; }
  bazel query --keep_going --output=label "tests(//...) intersect rdeps(//..., set(\".github/ci-tools.yaml\" \"$E2FILE\"))" \
    > "$OUT/$label-tests.txt" 2> "$OUT/$label-tests.err"
  echo "$label tests to run: exit $? $(wc -l < "$OUT/$label-tests.txt")"
  grep -E '^(ERROR|WARNING)' "$OUT/$label-tests.err" | head -10
  bazel query --keep_going --output=label "attr(tags, '\\bexternal\\b', set($(tr '\n' ' ' < "$OUT/$label-tests.txt")))" \
    > "$OUT/$label-external.txt" 2> "$OUT/$label-external.err"
  echo "$label external (never cached): exit $? $(wc -l < "$OUT/$label-external.txt")"
  up "$OUT/$label-tests.txt" "$OUT/$label-external.txt"
  run_phase "$label" base
  edit_e1_other && run_phase "$label" e1-other-row; git checkout -q -- . && run_phase "$label" base-after-e1-other-row
  edit_e1_jj && run_phase "$label" e1-jj-row; git checkout -q -- . && run_phase "$label" base-after-e1-jj-row
  edit_e2 && run_phase "$label" e2-go-file; git checkout -q -- . && run_phase "$label" base-after-e2-go-file
}

declare -A measured
for pair in $COMMITS; do
  measured[$pair]=1
  measure "${pair%%=*}" "${pair#*=}"
done
while :; do
  queue=$(gcloud storage cat "$QUEUE" 2>/dev/null || true)
  next=""
  for pair in $queue; do
    [ "$pair" = done ] && { stamp done; exit 0; }
    [ -n "${measured[$pair]:-}" ] || { next=$pair; break; }
  done
  if [ -n "$next" ]; then
    measured[$next]=1
    measure "${next%%=*}" "${next#*=}"
  else
    sleep 30
  fi
done
