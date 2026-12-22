#!/usr/bin/env bash
# Runs INFRA-9065's c-exclusive-by-type census at a commit and judges it:
#   fallback-census.sh --ref H --mode pre-r6|kept-facts --out DIR [--exclude TEST,...] [--timeout 150m]
#     [--deadline 12000] [--step-bytes 48000]
# It lists every test of ./internal/daemon, ./internal/workflow, ./internal/admit and ./internal/api
# of packages/daemon at H (go test -list, in a temporary worktree of H), and runs each package
# whole with go test -count=1 in build Jobs of scripts/e2e/daemon-go-job.sh, each with its own
# PostgreSQL and NATS in the build farm, never in the issue pod. A package whose list of tests is
# longer than --step-bytes runs in several Jobs at once, one part of the list each. Every Job sets
# LEGION_FALLBACK_CENSUS to its artifacts directory (/scratch/out/artifacts, which
# lib/daemon-go-job-run.sh makes before the tests start and uploads after them), so each test
# binary there writes its census-<pid>.tsv (internal/store/census.go): one line for each fact that
# intake.ApplyFact commits. Then scripts/e2e/fallback-census-judge.sh reads the census and the
# result of each Job. A Job's result is `ok` when its go test exited 0 and its log carries the
# package's own pass event, else what ended it.
#
# --exclude names tests that are not run, each a test some package lists, for a test the build
# farm cannot run: the farm has no Docker, so the daemon tests that start an nkey-authorized NATS
# through it (internal/daemon/natsseed_test.go) fail there. The census is then not of the whole
# package, so the RESULT line names each test left out, and DIR's excluded.tsv lists them.
#
# DIR receives tests/<package>.txt (the tests run), excluded.tsv, migrations.txt (the migration files
# at H, from which the judge detects whether H runs R6's kept facts, and fails where that disagrees
# with --mode, which the caller names: pre-r6 for a head without them, kept-facts for one with them),
# jobs/<package>-<n>/ and jobs/<package>-<n>.log (each Job's output and log), results.tsv and
# census.tsv (what the judge read), and judge.txt (its mode, table and verdict). It prints the
# judge's output, then
# `RESULT c-exclusive-by-type <pass|fail|unknown> <verdict>` and `VERDICT <pass|fail|unknown>`, and
# exits 0 only for a pass. Needs what daemon-go-job.sh needs (git with origin/main, jq, python3,
# kubectl, gcloud, LEGION_BUILD_JOB_SETTINGS, OMP_SESSION_ID), and the go of packages/daemon/go.mod
# to list tests.
set -euo pipefail
ref='' out='' mode='' timeout=60m deadline=7200 step_bytes=48000
excludes=()
refuse() { echo "fallback-census: $*" >&2; exit 2; }
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || refuse "$1 needs a value"
  case "$1" in
    --ref) ref=$2 ;; --out) out=$2 ;; --mode) mode=$2 ;; --timeout) timeout=$2 ;; --deadline) deadline=$2 ;; --step-bytes) step_bytes=$2 ;;
    --exclude) IFS=, read -r -a names <<< "$2"; excludes+=("${names[@]}") ;;
    *) refuse "unknown flag: $1" ;;
  esac
  shift 2
done
[ -n "$ref" ] && [ -n "$out" ] || refuse '--ref and --out are required'
case "$mode" in pre-r6|kept-facts) ;; *) refuse '--mode must be pre-r6 or kept-facts' ;; esac
[[ $step_bytes =~ ^[1-9][0-9]*$ ]] && [ "$step_bytes" -le 100000 ] || refuse '--step-bytes must be a whole number up to 100000'
for name in "${excludes[@]}"; do [[ $name =~ ^Test[A-Za-z0-9_]*$ ]] || refuse "--exclude takes test names: $name"; done
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
ref=$(git -C "$root" rev-parse --verify "$ref^{commit}" 2>/dev/null) || refuse 'ref is not a commit'
if [ -e "$out" ] || [ -L "$out" ]; then
  [ -d "$out" ] || refuse "--out is not a directory: $out"
  [ -z "$(find -L "$out" -mindepth 1 -maxdepth 1 -print -quit)" ] || refuse "--out is not empty: $out"
fi
mkdir -p "$out/tests" "$out/jobs"
out=$(cd "$out" && pwd)
module=$(git -C "$root" show "$ref:packages/daemon/go.mod" | awk '$1 == "module" {print $2; exit}')
[ -n "$module" ] || refuse "no module line in packages/daemon/go.mod at $ref"
packages=(daemon workflow admit api)

scratch=$(mktemp -d "${TMPDIR:-/tmp}/fallback-census.XXXXXXXX")
pids=()
# shellcheck disable=SC2329 # invoked by the EXIT trap
cleanup() {
  local status=$? pid
  trap - EXIT
  trap '' INT TERM HUP
  # Each daemon-go-job.sh deletes its own Job on TERM.
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null || true; done
  if [ -e "$scratch/wt/.git" ]; then git -C "$root" worktree remove --force "$scratch/wt" || true; fi
  rm -rf "$scratch"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

unknown() {
  printf 'RESULT c-exclusive-by-type unknown UNKNOWN: %s\nVERDICT unknown\n' "$1"
  exit 1
}

printf '%s\n' "${excludes[@]}" > "$scratch/excludes"
: > "$out/excluded.tsv"
git -C "$root" worktree add --detach -q "$scratch/wt" "$ref"
for pkg in "${packages[@]}"; do
  if ! go -C "$scratch/wt/packages/daemon" test -list '.*' "./internal/$pkg" > "$scratch/list-$pkg.txt" 2> "$scratch/list-$pkg.err"; then
    cat "$scratch/list-$pkg.err" >&2
    unknown "could not list the tests of ./internal/$pkg at $ref"
  fi
  awk '/^Test[A-Za-z0-9_]*$/' "$scratch/list-$pkg.txt" > "$scratch/all-$pkg.txt"
  [ -s "$scratch/all-$pkg.txt" ] || unknown "listed no test of ./internal/$pkg at $ref"
  awk 'NR == FNR { if ($0 != "") skip[$0] = 1; next } !($0 in skip)' "$scratch/excludes" "$scratch/all-$pkg.txt" > "$out/tests/$pkg.txt"
  awk -v p="./internal/$pkg" 'NR == FNR { if ($0 != "") skip[$0] = 1; next } ($0 in skip) { print p "\t" $0 }' \
    "$scratch/excludes" "$scratch/all-$pkg.txt" >> "$out/excluded.tsv"
  echo "./internal/$pkg: $(wc -l < "$out/tests/$pkg.txt") tests run, $(($(wc -l < "$scratch/all-$pkg.txt") - $(wc -l < "$out/tests/$pkg.txt"))) left out"
done
git -C "$root" worktree remove --force "$scratch/wt"
for name in "${excludes[@]}"; do
  awk -F '\t' -v n="$name" '$2 == n { found = 1 } END { exit !found }' "$out/excluded.tsv" ||
    refuse "--exclude names $name, which no package lists at $ref"
done
not_run=''
[ ! -s "$out/excluded.tsv" ] ||
  not_run=" (not run: $(awk -F '\t' '{ printf "%s%s %s", (NR > 1 ? ", " : ""), $1, $2 }' "$out/excluded.tsv"))"

# One Job a part: names joined with commas, each part at most step_bytes long.
parts=()
for pkg in "${packages[@]}"; do
  n=0
  while IFS= read -r names; do
    parts+=("$pkg-$n")
    printf '%s' "$names" > "$scratch/part-$pkg-$n"
    n=$((n + 1))
  done < <(awk -v max="$step_bytes" '
    { if (line != "" && length(line) + 1 + length($0) > max) { print line; line = "" }
      line = (line == "" ? $0 : line "," $0) }
    END { if (line != "") print line }' "$out/tests/$pkg.txt")
done
for part in "${parts[@]}"; do
  pkg=${part%-*}
  "$here/daemon-go-job.sh" --ref "$ref" --timeout "$timeout" --deadline "$deadline" \
    --env LEGION_FALLBACK_CENSUS=/scratch/out/artifacts \
    --step "packages/daemon:./internal/$pkg:$(cat "$scratch/part-$part")" \
    --out "$out/jobs/$part" > "$out/jobs/$part.log" 2>&1 &
  pids+=("$!")
  echo "started ./internal/$pkg part ${part##*-}: $out/jobs/$part.log"
done
codes=()
for i in "${!pids[@]}"; do
  if wait "${pids[$i]}"; then codes[i]=0; else codes[i]=$?; fi
done
pids=()

: > "$out/results.tsv"
: > "$out/census.tsv"
for i in "${!parts[@]}"; do
  part=${parts[$i]} code=${codes[$i]}
  pkg=${part%-*}
  dir="$out/jobs/$part"
  # The runner exits 4 for a named test that skipped. Judge the Go package's own
  # exit code and pass event, not whether every selected test emitted a pass.
  if { [ "$code" -ne 0 ] && [ "$code" -ne 1 ] && [ "$code" -ne 4 ]; } || [ ! -f "$dir/run.json" ]; then
    status="no verdict (daemon-go-job.sh exit $code)"
  else
    go_code=$(jq -r '.step_exit_codes[0]' "$dir/run.json")
    if [ "$go_code" != 0 ]; then
      status="go test exit $go_code"
    elif jq -R -n -e --arg p "$module/internal/$pkg" \
        'any(inputs | fromjson? // empty; .Action == "pass" and .Package == $p and .Test == null)' "$dir/step-1.log" > /dev/null; then
      status=ok
    else
      status='go test exit 0 with no pass event of the package'
    fi
  fi
  printf './internal/%s\t%s\n' "$pkg" "$status" >> "$out/results.tsv"
  for census in "$dir"/artifacts/census-*.tsv; do
    [ -f "$census" ] || continue
    awk -v p="./internal/$pkg" '{ print p "\t" $0 }' "$census" >> "$out/census.tsv"
  done
done

git -C "$root" ls-tree --name-only "$ref" packages/daemon/internal/store/migrations/ | awk -F / '{ print $NF }' > "$out/migrations.txt"
[ -s "$out/migrations.txt" ] || unknown "read no migration file at $ref"
bash "$here/fallback-census-judge.sh" --mode "$mode" --migrations "$out/migrations.txt" --results "$out/results.tsv" \
  < "$out/census.tsv" > "$out/judge.txt" || true
cat "$out/judge.txt"
verdict=$(tail -n 1 "$out/judge.txt")
case "$verdict" in
  PASS:*) word=pass ;;
  FAIL:*) word=fail ;;
  *) word=unknown ;;
esac
printf 'RESULT c-exclusive-by-type %s %s%s\nVERDICT %s\n' "$word" "$verdict" "$not_run" "$word"
[ "$word" = pass ]
