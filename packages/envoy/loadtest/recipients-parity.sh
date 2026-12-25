#!/usr/bin/env bash
# recipients-parity.sh: the parity run of the recipients each Dispatch write records at its commit
# against the recipients the base's outbox publishes to (README.md, "Recipient parity across two
# builds"). Run it from a checkout of the head, whose loadgen, run-step.sh and migrations every
# step uses; the base's steps build envoy-dispatch alone from the base (run-step.sh
# --dispatch-commit).
#
#   recipients-parity.sh --base REV --rate F --from-dir DIR [--to D] [--out DIR]
#                        [--scratch-head | --base-only]
#   recipients-parity.sh --base REV --rate F --compare-only [--to D] [--out DIR]
#   recipients-parity.sh --base REV --rate F --latency writes,answers --deadline UNIX_S [--to D] [--out DIR]
#
# A run, for each build, the base's first: stack.sh setup, start, replay-get --from-dir DIR (the
# replay's parts, streamed in beside the root) and replay-prepare; then one replay step,
# run-step.sh parity-base-<base sha12>-<F>-<n> --replay --rate F --dispatch-commit <base>
# --outbox-wait 15m for the base and parity-head-<head sha12>-<F>-<n> ... --outbox-wait 15m for the
# head, n the first number at which no step directory stands (first_free makes it). After each
# step it prints the outbox wait's record (meta.json replay.outbox_wait), and renames database
# dispatch, which the next step's reset would drop, to parity_base_<base sha12>_f<F x 10000> or
# parity_head_<head sha12>_f<F x 10000> (f2000 for F 0.2), recording beside it, in
# $LOADTEST_ROOT/parity/<database>.json, the base, the head, F, --to and the step's directory; the
# old record goes before the drop, and the new one is moved into place whole after the rename. A
# later run at the same base, F and --to reuses the base's database and step instead of running
# them again. Then it runs `loadgen recipients-parity` on the two databases and steps, into
# <out>/parity.txt and <out>/parity.json, removing the JSON first, once each record is its
# database's own (rec_of: one JSON object that names the database, a base's with head ""), both
# name --base, the head's names this checkout, and both hold F as given and one window, --to's where
# given, each field a JSON string equal to its value (rec_is), so a missing or null field matches
# nothing; and, in a run of a real head, polls-limits.sh <base> <head> <out>/polls-<n> for the
# answers read's time, n the first number at which no directory stands (first_free makes it).
# <out>/latency-figures.txt then names each figure whose head exceeds its limit, or that this run's
# report does not judge: writes (parity.json latency: no parity.json, no write family, or a family
# whose verdict is not within) and answers (the answers poll's verdict in
# <out>/polls-<n>/head-polls-latency.txt). Each file the script writes (a record, parity.txt,
# parity.json, which loadgen fills, latency-figures.txt, a figure's report, the latency state) goes
# into a new temp file beside it, whose content is what the script prints or reads, and is then
# moved into place whole (publish: mv -T, which refuses a directory at the path); parity.json moves
# after the script's last read of it, and only where loadgen wrote exactly one whole JSON object
# there (one_object). It exits with the comparison's status, or 1 where a record is missing or not
# this run's, where it cannot remove parity.json, or where a file it writes cannot be made or moved
# into place. It holds LOADTEST_ROOT for its whole run (common.sh), as run-series.sh does, and its
# steps, polls-limits.sh and stack.sh calls inherit the lock. The first build's prepare drops each
# database of a name the script makes (parity_base_<sha12>_f<n>, parity_head_<sha12>_f<n>,
# parity_seed_check) that has no record of its own (rec_of) naming --base, with its record; a
# database of any other name stays.
#
# The seed check, in a run of a real head (neither --scratch-head nor --base-only), after the base's
# prepare and before anything of the head: where the base's prepared template lacks the head's
# shape rule of artifact_versions.authors (public.artifact_versions_authors_refusal(jsonb)), it
# copies the template into database parity_seed_check, creates the rule there from the head's
# first guard migration (*_artifact_versions_authors_shape.up.sql), counts the versions the rule
# refuses and drops the copy; a count above 0 stops the run, naming it, since the head's read of the
# stored versions would refuse the same rows in its envoy-dispatch migrate run, which stack.sh runs
# before it starts the head's Dispatch. A template that holds the rule ran that
# read already, and is not checked.
#
# --scratch-head: a negative control's head, a scratch commit checked out here; no seed check and
# no polls. --base-only: the base's prepare and step alone (the search for F), printing the step's
# replay.saturated. --compare-only: this checkout's loadgen built alone (stack.sh build-loadgen), so
# bin/envoy-dispatch and its record, which a later stack.sh restart-dispatch starts again, stay the
# build an earlier step left; then stack.sh start and the comparison alone, on the kept databases
# and the steps their records name.
#
# --latency: where a head figure exceeds its limit, the base and the head measured again in turn,
# with no outbox wait: writes is six whole-window replay steps (base, head, base, head, base,
# head; README.md, "Measuring a change"), answers six polls-limits.sh runs (--step base, --step
# head, ...) on the kept seed (LOADTEST_REUSE_SEED=1). --deadline is the Unix second this Job's
# pod ends at. A figure starts only where the time left holds its six runs by the normal estimates
# (writes 23,400 s, answers 28,080 s), and each run only where the time left holds it (writes
# 3,960 s, answers 4,680 s); a figure stopped part way runs again from its first run, under new step
# names, in the next Job. An answers run whose polls-limits.sh exits non-zero after its polls step
# gave a verdict (an over-limit sample) is kept, and one that exits before stops the script. Each
# figure's comparison (`loadgen recipients-parity -remeasure`) goes into a new temp file, which
# alone gives the verdict and is moved onto <out>/latency-<figure>.txt before the verdict goes into
# $LOADTEST_ROOT/parity/latency-<base sha12>-<head sha12>-f<F x 10000>.json beside its steps, F as
# given and the window they measured (writes: --to; answers: LOADTEST_POLLS_DURATION as set), so a
# figure judged at the same F and window is not measured again; a comparison that gives no verdict,
# or whose report cannot be moved into place, stops the script and leaves the figure unjudged. It
# exits 3 where the rest go in a further Job, 4 where a figure it started first cannot finish in
# this Job, which goes to the architect rather than to another Job, and once every figure is
# judged, 0 where each passes and 1 where one fails.
#
# LOADTEST_REPLAY_ISSUE defaults to INFRA-639, whose file artifacts the parts are (run-step.sh
# --replay requires it). Postgres is reached through common.sh (pg_tool, as sql_dispatch reaches
# it).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"
resolve_paths
# Each build names its Dispatch itself.
unset LOADTEST_DISPATCH_COMMIT LOADTEST_DISPATCH_SRC
export LOADTEST_REPLAY_ISSUE=${LOADTEST_REPLAY_ISSUE:-INFRA-639}

[ $# -ge 1 ] || usage
mode=evidence base_rev="" rate="" to="" to_given=false from_dir="" out="" figures="" deadline=""
set_mode() {
  [ "$mode" = evidence ] || die "$1 and --$mode do not go together"
  mode=${1#--}
}
while [ $# -gt 0 ]; do
  case $1 in
    --scratch-head | --base-only | --compare-only)
      set_mode "$1"
      shift
      continue
      ;;
  esac
  [ $# -ge 2 ] || die "$1 needs a value"
  case $1 in
    --base) base_rev=$2 ;;
    --rate) rate=$2 ;;
    --to)
      to=$2
      to_given=true
      ;;
    --from-dir) from_dir=$2 ;;
    --out) out=$2 ;;
    --latency)
      set_mode --latency
      figures=$2
      ;;
    --deadline) deadline=$2 ;;
    *) die "unknown flag '$1'" ;;
  esac
  shift 2
done
[ -n "$base_rev" ] || die "--base is required"
[[ $rate =~ ^(0(\.[0-9]+)?|1(\.0+)?)$ ]] && awk -v f="$rate" 'BEGIN { exit !(f > 0) }' ||
  die "--rate takes F, more than 0 and at most 1, not '$rate'"
case $mode in
  evidence | scratch-head | base-only)
    [ -n "$from_dir" ] || die "--from-dir is required: the directory the replay's parts were streamed into"
    [ -d "$from_dir" ] || die "--from-dir $from_dir is not a directory"
    from_dir=$(cd -- "$from_dir" && pwd -P)
    ;;
  latency)
    [[ $deadline =~ ^[0-9]+$ ]] || die "--latency needs --deadline, the Unix second this Job ends at"
    [ -n "${figures//,/}" ] || die "--latency takes writes, answers or both"
    for figure in ${figures//,/ }; do
      case $figure in writes | answers) ;; *) die "--latency takes writes, answers or both, not '$figure'" ;; esac
    done
    ;;
esac
[ -z "$deadline" ] || [ "$mode" = latency ] || die "--deadline is for --latency alone"

base=$(git -C "$SRC" rev-parse --verify --quiet "$base_rev^{commit}") || die "--base '$base_rev' names no commit in $SRC"
head=$(git -C "$SRC" rev-parse HEAD)
f4=$(awk -v f="$rate" 'BEGIN { printf "%d", f * 10000 + 0.5 }')
base_db=parity_base_${base:0:12}_f$f4
head_db=parity_head_${head:0:12}_f$f4
seed_db=parity_seed_check
lock_root "$ROOT"
records=$ROOT/parity
out=${out:-$records/results}
mkdir -p -- "$records" "$out"
out=$(cd -- "$out" && pwd -P)

# parity_psql DB PSQL_ARGS...: psql on database DB of the stack, unaligned, one value a line.
parity_psql() {
  local db=$1 bin psql port
  shift
  bin=$(pg_bindir) || exit 1
  check_pg_data "$bin"
  psql=$(pg_tool "$bin" psql) || exit 1
  port=$(jq -er .ports.postgres "$ROOT/stack.json") || die "$ROOT/stack.json names no .ports.postgres"
  env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$ROOT/home" TMPDIR="$ROOT/tmp" PGOPTIONS="$harness_pgoptions" \
    "$psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$port" -U postgres -d "$db" "$@"
}
parity_sql() { parity_psql "$1" -c "$2"; }

database_exists() { [ "$(parity_sql postgres "select count(*) from pg_database where datname = '$1'")" = 1 ]; }

# rec_is REC FIELD VALUE: whether record REC's FIELD is a JSON string equal to VALUE; a missing,
# null or non-string field equals no VALUE.
rec_is() { jq -e --arg f "$2" --arg v "$3" '.[$f] | type == "string" and . == $v' "$1" >/dev/null; }

# one_object FILE: whether FILE holds exactly one JSON value, an object; jq -e alone judges a file's
# last value, and a partial file is no value.
one_object() { jq -se 'length == 1 and (.[0] | type == "object")' "$1" >/dev/null; }

# rec_of REC DB: whether REC is DB's record as keep_database writes it: one JSON object (one_object,
# which rec_is relies on), whose database is DB and, where DB is a base's, whose head is "".
rec_of() {
  [ -f "$1" ] && one_object "$1" && rec_is "$1" database "$2" &&
    { [[ $2 != parity_base_* ]] || rec_is "$1" head ""; }
}

# publish TMP TARGET CONSEQUENCE: move TMP, a temp file made beside TARGET, onto TARGET whole. mv -T
# refuses a directory at TARGET rather than moving TMP into it; a failed move stops the script,
# naming CONSEQUENCE.
publish() { mv -fT -- "$1" "$2" || die "$1 could not be moved onto $2: $3"; }

# ensure_started: stack.sh start, once, so Postgres answers the lookups below; a pod that ran an
# earlier Job of the stretch finds its root on the PVC with nothing running.
started=false
ensure_started() {
  $started && return 0
  "$stack" start
  started=true
}

# drop_other_bases: drop each database of a name the script makes (parity_base_<sha12>_f<n>,
# parity_head_<sha12>_f<n>, the seed check's copy) that has no record of its own (rec_of) naming this
# run's base (rec_is), its name quoted. The listing is read whole first, so a failed one stops the
# script rather than dropping none.
dropped=false
drop_other_bases() {
  local dbs db rec
  $dropped && return 0
  dbs=$(parity_sql postgres "select datname from pg_database where datname ~ '^parity_(base|head)_[0-9a-f]{12}_f[0-9]+\$' or datname = '$seed_db' order by datname") ||
    die "the parity databases could not be listed, so none of another base is dropped"
  while IFS= read -r db; do
    [ -n "$db" ] || continue
    rec=$records/$db.json
    if rec_of "$rec" "$db" && rec_is "$rec" base "$base"; then
      continue
    fi
    parity_sql postgres "drop database if exists \"${db//\"/\"\"}\"" >/dev/null
    rm -f -- "$rec"
    note "dropped database $db: it has no record of its own that names base $base"
  done <<<"$dbs"
  dropped=true
}

# prepare_build [REV]: setup (envoy-dispatch from REV, else this checkout), start, replay-get from
# --from-dir and replay-prepare. Sets TEMPLATE to the build's prepared template.
prepare_build() {
  local -a build=()
  [ -z "${1:-}" ] || build=(env "LOADTEST_DISPATCH_COMMIT=$1")
  "${build[@]}" "$stack" setup
  "${build[@]}" "$stack" start
  started=true
  drop_other_bases
  "${build[@]}" "$stack" replay-get --from-dir "$from_dir"
  "${build[@]}" "$stack" replay-prepare
  TEMPLATE=dispatch_replay_$(jq -er '.dispatch_binary_sha256[0:16]' "$ROOT/bin/envoy-dispatch.json")
}

# guard_migration: the head's first migration of the shape guard on artifact_versions.authors.
guard_migration() {
  local files=("$SRC"/packages/envoy/internal/dispatch/store/migrations/*_artifact_versions_authors_shape.up.sql)
  [ -f "${files[0]}" ] ||
    die "seed check: $SRC holds no migration *_artifact_versions_authors_shape.up.sql to read the head's rule from"
  ((${#files[@]} == 1)) || die "seed check: $SRC holds ${#files[@]} migrations *_artifact_versions_authors_shape.up.sql, not one"
  printf '%s\n' "${files[0]}"
}

# seed_check TEMPLATE: the seed check (header) on the base's prepared template.
seed_check() {
  local template=$1 copy=$seed_db migration count=""
  if [ "$(parity_sql "$template" "select to_regprocedure('public.artifact_versions_authors_refusal(jsonb)') is null")" != t ]; then
    note "seed check: $template holds the shape rule already, so its own read of the stored versions ran: skipped"
    return 0
  fi
  migration=$(guard_migration)
  parity_sql postgres "drop database if exists $copy" >/dev/null
  parity_sql postgres "create database $copy template $template" >/dev/null
  if parity_psql "$copy" -1 -f "$migration" >/dev/null; then
    count=$(parity_sql "$copy" "select count(*) from public.artifact_versions where public.artifact_versions_authors_refusal(authors) is not null") || count=""
  fi
  parity_sql postgres "drop database $copy" >/dev/null
  [ -n "$count" ] || die "seed check: the head's rule ($migration) could not be created or read in a copy of $template"
  ((count == 0)) ||
    die "seed check: $count artifact versions of the base's template $template hold authors the head's rule refuses ($migration), so the head's envoy-dispatch migrate run would refuse them; the head is not prepared"
  note "seed check: the head's rule refuses no artifact version of $template"
}

# first_free PATH: PATH-<n>, which it makes as an empty directory, n the first number at which mkdir
# finds nothing, so no other call takes it; run-step.sh, which refuses a step directory that holds a
# step, and polls-limits.sh take it. A mkdir that fails where nothing stands stops the script.
first_free() {
  local n=1 err
  until err=$(mkdir -- "$1-$n" 2>&1); do
    [ -e "$1-$n" ] || [ -L "$1-$n" ] || die "$err"
    n=$((n + 1))
  done
  printf '%s-%s\n' "$1" "$n"
}

# next_step PREFIX: the step name PREFIX-<n> whose step directory first_free gives.
next_step() {
  local dir
  dir=$(first_free "$ROOT/runs/$1") && basename -- "$dir"
}

# replay_step NAME FLAGS...: one run-step.sh replay step at F (and --to); sets STEP_DIR.
replay_step() {
  local name=$1
  shift
  local args=(--replay --rate "$rate")
  [ -z "$to" ] || args+=(--to "$to")
  "$here/run-step.sh" "$name" "${args[@]}" "$@"
  STEP_DIR=$ROOT/runs/$name
}

# keep_database DB STEP_DIR HEAD: rename database dispatch, which STEP_DIR's step left, to DB and
# record it. DB's old record goes before the drop and the new one is moved into place whole after
# the rename, so a run stopped between the two leaves DB with no record, which kept refuses.
keep_database() {
  local rec=$records/$1.json tmp
  rm -f -- "$rec"
  parity_sql postgres "drop database if exists $1" >/dev/null
  parity_sql postgres "alter database dispatch rename to $1" >/dev/null
  tmp=$(mktemp "$rec.XXXXXX") || die "no file for the record of $1 could be made in $records, so $1 has no record and no run reuses it"
  jq -n --arg db "$1" --arg step "$2" --arg base "$base" --arg head "$3" --arg rate "$rate" --arg to "$to" \
    '{database: $db, base: $base, head: $head, rate: $rate, to: $to, step: $step}' >"$tmp"
  publish "$tmp" "$rec" "$1 has no record, so no run reuses it"
  note "kept the step's database as $1 ($2)"
}

# kept DB: DB's record is its own (rec_of) and holds this run's base, F and --to (rec_is) and a step
# whose directory is there, and DB is there.
kept() {
  local rec=$records/$1.json step
  rec_of "$rec" "$1" && rec_is "$rec" base "$base" && rec_is "$rec" rate "$rate" && rec_is "$rec" to "$to" &&
    step=$(jq -er '.step | strings' "$rec") && [ -d "$step" ] && ensure_started && database_exists "$1"
}

print_wait() { note "outbox wait of $1: $(jq -c '.replay.outbox_wait // "none"' "$1/meta.json")"; }

# compare: loadgen recipients-parity on the kept base and head, by their records, once the records
# are this run's (header); answers its exit status. Its text goes into a new temp file, which is
# printed and then published onto <out>/parity.txt; its JSON goes into another, PARITY_JSON, which
# the caller reads and then publishes (publish_json). Where loadgen wrote anything but exactly one
# whole JSON object there (one_object), PARITY_JSON is removed and left empty, as if loadgen wrote
# none.
compare() {
  local base_rec=$records/$base_db.json head_rec=$records/$head_db.json db rec window from base_step head_step text rc=0
  for db in "$base_db" "$head_db"; do
    rec=$records/$db.json
    [ -f "$rec" ] || die "no record of database $db in $records: run its step first"
    rec_of "$rec" "$db" ||
      die "$rec is not the record of $db: keep_database writes one JSON object, whose database is \"$db\" and, for a base, whose head is \"\"; a run without --compare-only steps it again"
    rec_is "$rec" rate "$rate" ||
      die "$rec holds F $(jq -c .rate "$rec"), not --rate's '$rate': its step is not this run's; a run without --compare-only steps it again"
    rec_is "$rec" base "$base" ||
      die "$rec names base $(jq -c .base "$rec"), not --base's $base: its step is not this run's; a run without --compare-only steps it again"
  done
  rec_is "$head_rec" head "$head" ||
    die "$head_rec names head $(jq -c .head "$head_rec"), not this checkout's $head: its step is not this run's; a run without --compare-only steps it again"
  if $to_given; then
    window=$to from=--to
  else
    window=$(jq -er '.to | strings' "$base_rec") ||
      die "$base_rec holds --to $(jq -c .to "$base_rec"), which names no window: its step is not this run's; a run without --compare-only steps it again"
    from="the base's record's --to, as the shell reads it"
  fi
  for rec in "$base_rec" "$head_rec"; do
    rec_is "$rec" to "$window" ||
      die "$rec holds --to $(jq -c .to "$rec"), and the comparison's window is '$window' ($from): a comparison needs one window; a run without --compare-only steps it again"
  done
  base_step=$(jq -er '.step | strings' "$base_rec") ||
    die "$base_rec names step $(jq -c .step "$base_rec"), no directory: its step is not this run's; a run without --compare-only steps it again"
  head_step=$(jq -er '.step | strings' "$head_rec") ||
    die "$head_rec names step $(jq -c .step "$head_rec"), no directory: its step is not this run's; a run without --compare-only steps it again"
  rm -f -- "$out/parity.json" || die "cannot remove $out/parity.json, an earlier comparison's, so this comparison is not run"
  text=$(mktemp "$out/parity.txt.XXXXXX") ||
    die "no file for the comparison's text could be made in $out, so the comparison is not run and its text is not published"
  PARITY_JSON=$(mktemp "$out/parity.json.XXXXXX") || {
    rm -f -- "$text"
    die "no file for the comparison's JSON could be made in $out, so the comparison is not run"
  }
  "$stack" loadgen recipients-parity -base-db "$base_db" -head-db "$head_db" -base-step "$base_step" -head-step "$head_step" \
    -out "$PARITY_JSON" >"$text" || rc=$?
  cat -- "$text"
  publish "$text" "$out/parity.txt" "the comparison's text is not published"
  note "comparison of $base_db and $head_db at F $rate and window '$window': exit $rc ($out/parity.txt, $out/parity.json)"
  if ! one_object "$PARITY_JSON"; then
    [ ! -s "$PARITY_JSON" ] ||
      note "$PARITY_JSON, the comparison's JSON, is not one whole JSON object, so it is removed and no parity.json is published"
    rm -f -- "$PARITY_JSON"
    PARITY_JSON=""
  fi
  return "$rc"
}

# publish_json: move the comparison's JSON (PARITY_JSON) onto <out>/parity.json after the script's
# last read of it, so no other run that shares --out replaces what this one reads; where compare
# left PARITY_JSON empty, parity.json stays absent.
publish_json() {
  [ -z "$PARITY_JSON" ] || publish "$PARITY_JSON" "$out/parity.json" "the comparison's JSON is not published"
}

# --- the latency figures measured again ---------------------------------------------------------------

latency_runs() {
  local state=$records/latency-${base:0:12}-${head:0:12}-f$f4.json figure need each window first="" i side now name dir rc verdict sample report tmp
  local -a bases heads failed=()
  if [ ! -f "$state" ]; then
    tmp=$(mktemp "$state.XXXXXX") || die "no file for the latency state $state could be made in $records, so no figure is measured"
    printf '{}\n' >"$tmp"
    publish "$tmp" "$state" "no figure is measured"
  fi
  for figure in ${figures//,/ }; do
    case $figure in
      writes) need=23400 each=3960 window=$to ;;
      answers) need=28080 each=4680 window=${LOADTEST_POLLS_DURATION:-} ;;
    esac
    verdict=$(jq -r --arg f "$figure" --arg r "$rate" --arg w "$window" '.[$f] | select(.rate == $r and .window == $w) | .verdict | select(. == "pass" or . == "fail")' "$state")
    if [ -n "$verdict" ]; then
      note "figure $figure: judged $verdict at F $rate and window '$window' in an earlier Job ($state); not measured again"
      [ "$verdict" = pass ] || failed+=("$figure")
      continue
    fi
    now=$EPOCHSECONDS
    if ((now + need > deadline)); then
      note "figure $figure needs about $need s for its six runs and this Job has $((deadline - now)) s left: it goes in a further Job of the same manifest on the same PVC"
      exit 3
    fi
    first=${first:-$figure}
    json_set "$state" '.[$f] = {rate: $r, window: $w, base: [], head: [], verdict: null}' --arg f "$figure" --arg r "$rate" --arg w "$window"
    bases=() heads=()
    for i in 1 2 3; do
      for side in base head; do
        now=$EPOCHSECONDS
        if ((now + each > deadline)); then
          if [ "$first" = "$figure" ]; then
            note "figure $figure, started first in this Job with time for its six runs, cannot finish: this Job has $((deadline - now)) s left for its next run of about $each s. Stop, and tell the architect rather than start another Job"
            exit 4
          fi
          note "figure $figure stopped part way: its next run needs about $each s and this Job has $((deadline - now)) s left. A further Job runs it again from its first run"
          exit 3
        fi
        if [ "$figure" = writes ]; then
          if [ "$side" = base ]; then
            name=$(next_step "parity-lat-base-${base:0:12}-$rate")
            replay_step "$name" --dispatch-commit "$base"
          else
            name=$(next_step "parity-lat-head-${head:0:12}-$rate")
            replay_step "$name"
          fi
          dir=$STEP_DIR
        else
          name=$(first_free "$out/answers-$side")
          rc=0
          LOADTEST_REUSE_SEED=1 "$here/polls-limits.sh" "$base" "$head" "$name" --step "$side" || rc=$?
          dir=$name/$side-polls
          if ((rc != 0)); then
            sample=$(grep -m 1 "^$side-polls: " "$name/verdicts.txt" 2>/dev/null) ||
              die "figure answers: polls-limits.sh exited $rc before its $side-polls step gave a verdict (its message above says why); the figure stays unjudged"
            note "figure answers: polls-limits.sh exited $rc after its sample's verdict ($sample); the sample is kept for the comparison of the six runs"
          fi
        fi
        if [ "$side" = base ]; then bases+=("$dir"); else heads+=("$dir"); fi
        json_set "$state" '.[$f][$s] += [$d]' --arg f "$figure" --arg s "$side" --arg d "$dir"
      done
    done
    report=$out/latency-$figure.txt
    tmp=$(mktemp "$report.XXXXXX") ||
      die "figure $figure: no file for its comparison's report could be made in $out; the figure stays unjudged, and a further run measures it again"
    rc=0
    "$stack" loadgen recipients-parity -remeasure "$figure" -remeasure-base "$(
      IFS=,
      printf '%s' "${bases[*]}"
    )" -remeasure-head "$(
      IFS=,
      printf '%s' "${heads[*]}"
    )" >"$tmp" || rc=$?
    cat -- "$tmp"
    case $rc/$(tail -n 1 -- "$tmp") in
      0/PASS) verdict=pass ;;
      [1-9]*/FAIL*) verdict=fail ;;
      *) verdict="" ;;
    esac
    publish "$tmp" "$report" "figure $figure stays unjudged, and a further run measures it again"
    [ -n "$verdict" ] ||
      die "figure $figure: the comparison of its six runs gave no verdict (exit $rc, $report); the figure stays unjudged, and a further run measures it again"
    json_set "$state" '.[$f].verdict = $v' --arg f "$figure" --arg v "$verdict"
    note "figure $figure measured again: $verdict ($report)"
    [ "$verdict" = pass ] || failed+=("$figure")
  done
  ((${#failed[@]} == 0)) || die "the head fails the figures measured again: ${failed[*]} (<out>/latency-<figure>.txt in $out)"
}

# json_set FILE FILTER [JQ_ARGS...]: rewrite FILE through jq FILTER into a temp file beside it,
# published onto FILE.
json_set() {
  local file=$1 filter=$2 tmp
  shift 2
  tmp=$(mktemp "$file.XXXXXX") || die "no file to rewrite $file through could be made beside it, so it is not rewritten"
  jq "$@" "$filter" "$file" >"$tmp" && publish "$tmp" "$file" "$file is not rewritten"
}

# answers_verdict DIR: the verdict cell of the answers poll's row in the head polls step's
# server-latency report that polls-limits.sh wrote into DIR.
answers_verdict() {
  local report=$1/head-polls-latency.txt
  [ -f "$report" ] || return 0
  awk -v route='GET /api/v1/agents/{session_id}/answers' \
    'index($0, "| " route " |") == 1 { n = split($0, cell, " \\| "); v = cell[n]; sub(/ \|$/, "", v); print v }' "$report"
}

case $mode in
  compare-only)
    "$stack" build-loadgen || die "stack.sh build-loadgen failed (its message above), so no comparison is run"
    "$stack" start
    rc=0
    compare || rc=$?
    publish_json
    exit "$rc"
    ;;
  latency)
    "$stack" start
    latency_runs
    exit 0
    ;;
esac

if [ "$mode" = evidence ] || ! kept "$base_db"; then
  prepare_build "$base"
  [ "$mode" != evidence ] || seed_check "$TEMPLATE"
fi
if kept "$base_db"; then
  note "the base's database $base_db and its step $(jq -r .step "$records/$base_db.json") are kept: reused"
else
  step=$(next_step "parity-base-${base:0:12}-$rate")
  replay_step "$step" --dispatch-commit "$base" --outbox-wait 15m
  print_wait "$STEP_DIR"
  note "replay.saturated of $STEP_DIR: $(jq -c '.replay.saturated' "$STEP_DIR/summary.json")"
  keep_database "$base_db" "$STEP_DIR" ""
fi
[ "$mode" != base-only ] || exit 0

prepare_build ""
step=$(next_step "parity-head-${head:0:12}-$rate")
replay_step "$step" --outbox-wait 15m
print_wait "$STEP_DIR"
note "replay.saturated of $STEP_DIR: $(jq -c '.replay.saturated' "$STEP_DIR/summary.json")"
keep_database "$head_db" "$STEP_DIR" "$head"

rc=0
compare || rc=$?
if [ "$mode" = evidence ]; then
  polls=$(first_free "$out/polls")
  polls_rc=0
  "$here/polls-limits.sh" "$base" "$head" "$polls" || polls_rc=$?
  note "polls-limits.sh exited $polls_rc ($polls)"
  tmp=$(mktemp "$out/latency-figures.txt.XXXXXX") ||
    die "no file for latency-figures.txt could be made in $out, so the figures to measure again are not published"
  {
    [ -n "$PARITY_JSON" ] &&
      jq -e '.latency | type == "array" and length > 0 and (map(select(.verdict != "within")) | length == 0)' "$PARITY_JSON" >/dev/null ||
      echo writes
    [ "$(answers_verdict "$polls")" = pass ] || echo answers
  } >"$tmp"
  listed=$(paste -sd, "$tmp" | sed 's/^$/none/')
  publish "$tmp" "$out/latency-figures.txt" "the figures to measure again are not published"
  note "figures the head exceeds its limit on, or that this run's reports do not judge, to measure again with --latency: $listed"
fi
publish_json
exit "$rc"
