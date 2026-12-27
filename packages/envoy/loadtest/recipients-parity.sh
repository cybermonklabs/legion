#!/usr/bin/env bash
# recipients-parity.sh: the parity run of the recipients each Dispatch write records at its commit
# against the recipients the base's outbox publishes to (README.md, "Recipient parity across two
# builds"). Run it from a checkout of the head, whose loadgen, run-step.sh and migrations every
# step uses; the base's steps build envoy-dispatch alone from the base (run-step.sh
# --dispatch-commit).
#
#   recipients-parity.sh --base REV --rate F --from-dir DIR [--manifest FILE] [--to D] [--out DIR]
#                        [--scratch-head | --base-only]
#   recipients-parity.sh --base REV --rate F --compare-only [--to D] [--out DIR]
#   recipients-parity.sh --base REV --rate F --latency writes,answers --deadline UNIX_S [--manifest FILE]
#                        [--to D] [--out DIR]
#
# --manifest: the manifest that replay-get and each replay step read (default
# replay-2026-10-26.json, which a build that holds a retired fill's migration refuses: README.md,
# "Finishing the seed's one-time fills"). The first replay under a LOADTEST_ROOT records its seed
# dump's sha256 in $LOADTEST_ROOT/parity/seed, and a replay on another seed is refused there: kept
# databases and latency evidence compare only on one seed.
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
# nothing; each acquisition is numbered monotonically under its full base/head/rate/figure/window
# identity as acquisition-<n>/ with its kind (original or six-run) registered before its producer
# runs. Original writes retain parity.json, original answers retain the polls output, and six-run
# acquisitions retain completed-inputs.txt and raw-report.txt. One recovery path validates any
# existing state.json without using it as reducer authority, then reconstructs from empty family
# state in acquisition order. state.json, raw-report.txt and public JSON/text are derived views.
# latency-figures.txt lists measurements still needed, never merely a comparative obligation.
# Public files use new temp files beside their targets and atomic publication (publish: mv -T,
# which refuses a directory at the path).
# Only a whole comparison JSON object is published to <out>/parity.json before classification.
# It exits with the comparison's status, or 1 where a record is missing or not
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
# --latency: obtain an unjudged figure or measure a breached figure again, in turn,
# with no outbox wait: writes is six whole-window replay steps (base, head, base, head, base,
# head; README.md, "Measuring a change"), answers six polls-limits.sh runs (--step base, --step
# head, ...) on the kept seed (LOADTEST_REUSE_SEED=1). --deadline is the Unix second this Job's
# pod ends at. A figure starts only where the time left holds its six runs by the normal estimates
# (writes 23,400 s, answers 28,080 s), and each run only where the time left holds it (writes
# 3,960 s, answers 4,680 s); a genuinely incomplete acquisition runs again from its first run,
# under new names. Each input path is registered before its producer starts. A durable polls
# verdict completes an answers input even while the child still runs auxiliary writes; recovery
# aggregates six completed inputs offline. An exit before the polls verdict stops the script.
# Each figure's raw comparison (`loadgen recipients-parity -remeasure`) is saved under that identity
# as raw-report.txt and published to <out>/latency-<figure>.txt unchanged. Separate conditional
# judgment (`loadgen recipients-parity -judge-latency`) updates that identity's state.json and
# publishes public JSON and raw text. Completed pass and fail results are reconstructed without
# measurement. An absolute-pass figure needs no six-run comparison.
# Incomplete or malformed evidence never passes. Exit 3 means the rest need another Job; 4 means
# a figure started first cannot finish in this Job; final exit is 0 if all pass, otherwise 1.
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
mode=evidence base_rev="" rate="" to="" to_given=false from_dir="" manifest="" out="" figures="" deadline=""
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
    --manifest) manifest=$2 ;;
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
manifest=${manifest:-$here/replay-2026-10-26.json}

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

# hold_seed: refuse a replay on another seed than this root's parity runs hold, and record the first.
hold_seed() {
  local seed held
  [ -f "$manifest" ] || die "--manifest: no file $manifest"
  manifest=$(cd -- "$(dirname -- "$manifest")" && pwd -P)/$(basename -- "$manifest")
  seed=$(jq -er '.seed.dump_sha256 | strings' "$manifest") || die "the manifest $manifest names no seed dump (.seed.dump_sha256)"
  [ -f "$records/seed" ] || printf '%s\n' "$seed" >"$records/seed"
  held=$(<"$records/seed")
  [ "$held" = "$seed" ] ||
    die "$records holds runs on seed dump $held, and $manifest names $seed: runs on two seeds do not compare, so use another LOADTEST_ROOT"
}
case $mode,$figures in compare-only,* | latency,answers) ;; *) hold_seed ;; esac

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
  "${build[@]}" "$stack" replay-get --manifest "$manifest" --from-dir "$from_dir"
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
  local template=$1 copy=$seed_db migration count="" missing
  missing=$(parity_sql "$template" "select to_regprocedure('public.artifact_versions_authors_refusal(jsonb)') is null") ||
    die "seed check: the shape-rule probe of $template failed, so its stored versions were not checked"
  case $missing in
    f)
      note "seed check: $template holds the shape rule already, so its own read of the stored versions ran: skipped"
      return 0
      ;;
    t) ;;
    *) die "seed check: the shape-rule probe of $template gave '$missing', not t or f" ;;
  esac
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
  local args=(--replay --rate "$rate" --manifest "$manifest")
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

compare() {
  local base_rec=$records/$base_db.json head_rec=$records/$head_db.json db rec window from base_step head_step text original rc=0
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
  if [ "$mode" = evidence ]; then
    reconcile_latency_references writes
    original=$(register_latency_acquisition "$LATENCY_DIR" original) ||
      die "the original acquisition could not be registered, so the comparison is not run"
    PARITY_JSON=$original/parity.json
  else
    PARITY_JSON=$(mktemp "$out/parity.json.XXXXXX") || {
      rm -f -- "$text"
      die "no file for the comparison's JSON could be made in $out, so the comparison is not run"
    }
  fi
  "$stack" loadgen recipients-parity -base-db "$base_db" -head-db "$head_db" -base-step "$base_step" -head-step "$head_step" \
    -out "$PARITY_JSON" >"$text" || rc=$?
  cat -- "$text"
  publish "$text" "$out/parity.txt" "the comparison's text is not published"
  if [ -e "$PARITY_JSON" ] || [ -L "$PARITY_JSON" ]; then
    [ -f "$PARITY_JSON" ] && [ -r "$PARITY_JSON" ] ||
      die "$PARITY_JSON, the comparison's JSON, is not a readable file; evidence is kept"
    if [ -s "$PARITY_JSON" ]; then
      if ! one_object "$PARITY_JSON"; then
        [ "$mode" != evidence ] ||
          die "$PARITY_JSON could not be read as one whole JSON object; evidence is kept and classification stops"
        rm -f -- "$PARITY_JSON" || die "the comparison's incomplete JSON could not be removed"
        PARITY_JSON=""
      fi
    else
      [ "$mode" = evidence ] || rm -f -- "$PARITY_JSON" || die "the comparison's empty JSON could not be removed"
      PARITY_JSON=""
    fi
  else
    PARITY_JSON=""
  fi
  note "comparison of $base_db and $head_db at F $rate and window '$window': exit $rc ($out/parity.txt, $out/parity.json)"
  return "$rc"
}

publish_json() {
  local tmp
  [ -n "$PARITY_JSON" ] || return 0
  tmp=$(mktemp "$out/parity.json.XXXXXX") || die "no file for the public comparison JSON"
  cat -- "$PARITY_JSON" >"$tmp"
  publish "$tmp" "$out/parity.json" "the comparison's JSON is not published"
  if [ "$mode" != evidence ]; then rm -f -- "$PARITY_JSON"; fi
  PARITY_JSON=""
}

# --- the latency figures measured again ---------------------------------------------------------------

latency_identity_dir() {
  local figure=$1 identity
  case $figure in
    writes) LATENCY_WINDOW=$to ;;
    answers) LATENCY_WINDOW=${LOADTEST_POLLS_DURATION:-} ;;
    *) die "unknown latency figure $figure" ;;
  esac
  identity=$(printf '%s\0' "$base" "$head" "$rate" "$figure" "$LATENCY_WINDOW" | sha256sum | cut -d' ' -f1) ||
    die "figure $figure: its identity digest could not be made"
  [[ $identity =~ ^[0-9a-f]{64}$ ]] || die "figure $figure: invalid identity digest"
  LATENCY_DIR=$records/latency/$identity
  mkdir -p -- "$LATENCY_DIR" || die "figure $figure: its identity directory could not be made"
}

latency_directory_entries() {
  local dir=$1 entries
  entries=$(find "$dir" -mindepth 1 -maxdepth 1 -printf '%f\n') ||
    die "latency directory entries could not be read: $dir"
  printf '%s\n' "$entries"
}

latency_acquisition_max() {
  local dir=$1 name entries n max=0
  entries=$(latency_directory_entries "$dir") || die "acquisition inventory could not be read: $dir"
  while IFS= read -r name; do
    [[ $name == acquisition-* ]] || continue
    n=${name#acquisition-}
    [[ $n =~ ^[1-9][0-9]*$ ]] || die "invalid acquisition path: $dir/$name"
    ((n <= max)) || max=$n
  done <<<"$entries"
  printf '%s\n' "$max"
}

register_latency_acquisition() {
  local dir=$1 kind=$2 acquisition tmp max
  max=$(latency_acquisition_max "$dir") || die "acquisition sequence could not be read: $dir"
  acquisition=$dir/acquisition-$((max + 1))
  mkdir -- "$acquisition" || die "no directory for acquisition: $acquisition"
  if [ "$kind" = six-run ]; then
    tmp=$(mktemp "$acquisition/completed-inputs.txt.XXXXXX") || die "no file for acquisition inputs"
    publish "$tmp" "$acquisition/completed-inputs.txt" "acquisition inputs are not registered"
  fi
  tmp=$(mktemp "$acquisition/kind.XXXXXX") || die "no file for acquisition kind"
  printf '%s\n' "$kind" >"$tmp" || die "acquisition kind could not be written"
  publish "$tmp" "$acquisition/kind" "acquisition kind is not registered"
  printf '%s\n' "$acquisition"
}

publish_latency_views() {
  local dir=$1 figure=$2 source target tmp
  for source in state.json raw-report.txt; do
    if [ ! -e "$dir/$source" ] && [ ! -L "$dir/$source" ]; then
      [ "$source" != raw-report.txt ] || rm -f -- "$out/latency-$figure.txt" ||
        die "figure $figure: stale public raw report could not be removed"
      continue
    fi
    [ -f "$dir/$source" ] && [ -r "$dir/$source" ] || die "figure $figure: unreadable public view source $dir/$source"
    case $source in
      state.json) target=$out/latency-judgment-$figure.json ;;
      raw-report.txt) target=$out/latency-$figure.txt ;;
    esac
    tmp=$(mktemp "$target.XXXXXX") || die "figure $figure: no file for its public view"
    cat -- "$dir/$source" >"$tmp"
    publish "$tmp" "$target" "figure $figure's public view is not published"
  done
}

judge_latency_input() {
  local figure=$1 prior=$2 target=$3 rc=0 verdict
  local -a previous=()
  shift 3
  [ -z "$prior" ] || previous=(-latency-initial "$prior")
  latency_identity_dir "$figure"
  "$stack" loadgen recipients-parity -judge-latency "$figure" -latency-base "$base" -latency-head "$head" \
    -latency-rate "$rate" -latency-window "$LATENCY_WINDOW" -latency-source-revision "$head" "${previous[@]}" "$@" -out "$target" || rc=$?
  one_object "$target" || die "figure $figure: invalid judgment (exit $rc)"
  verdict=$(jq -r .verdict "$target") || die "figure $figure: judgment verdict could not be read"
  case $verdict/$rc in
    pass/0 | OVER/0 | OVER/1 | unjudged/0 | unjudged/1 | fail/1) ;;
    *) die "figure $figure: judgment exit $rc disagrees with '$verdict'" ;;
  esac
}

register_latency_input() {
  local journal=$1 side=$2 step=$3 tmp
  tmp=$(mktemp "$journal.XXXXXX") || die "no file for registered measurement input"
  cat -- "$journal" >"$tmp" || die "measurement input journal could not be read"
  printf '%s\t%s\tpending\n' "$side" "$step" >>"$tmp" || die "measurement input could not be written"
  publish "$tmp" "$journal" "measurement input is not registered"
}

complete_latency_input() {
  local journal=$1 tmp
  tmp=$(mktemp "$journal.XXXXXX") || die "no file for completed measurement input"
  sed '$s/\tpending$/\tcomplete/' "$journal" >"$tmp" || die "measurement completion could not be written"
  publish "$tmp" "$journal" "measurement completion is not saved"
}

recover_answers_render() {
  local acquisition=$1 evidence=$2 dir=$1/head-polls tmp from rc=0
  [ -f "$dir/meta.json" ] && [ -r "$dir/meta.json" ] &&
    [ -f "$dir/summary.json" ] && [ -r "$dir/summary.json" ] &&
    [ -f "$dir/dispatch.log" ] && [ -r "$dir/dispatch.log" ] &&
    [ -f "$acquisition/routes-polls-judged.txt" ] && [ -r "$acquisition/routes-polls-judged.txt" ] ||
    die "figure answers: interrupted rendering lacks its completed poll inputs: $acquisition"
  from=$(jq -er '.window_start | strings | select(length > 0)' "$dir/meta.json") ||
    die "figure answers: interrupted rendering has invalid poll metadata"
  jq -e '.set_aside == null and (.requests.routes | type == "object" and length > 0)' "$dir/summary.json" >/dev/null ||
    die "figure answers: interrupted rendering has no completed, non-set-aside poll summary"
  tmp=$(mktemp "$evidence.XXXXXX") || die "figure answers: no file for offline rendering"
  "$stack" loadgen server-latency --log "$dir/dispatch.log" --from "$from" \
    --routes "$acquisition/routes-polls-judged.txt" --scheduled "$dir/summary.json" >"$tmp" || rc=$?
  [ -s "$tmp" ] || die "figure answers: offline rendering failed without a table (exit $rc); original evidence is kept"
  publish "$tmp" "$evidence" "figure answers' offline table is not saved"
}

polls_reached_render() {
  local verdicts=$1/verdicts.txt entries=$2 probe=0
  [[ $'\n'$entries$'\n' == *$'\nverdicts.txt\n'* ]] || return 1
  [ -f "$verdicts" ] && [ -r "$verdicts" ] || die "figure answers: poll verdicts are unreadable: $verdicts"
  grep -q '^head-cache-stats: ' "$verdicts" || probe=$?
  case $probe in
    0) return 0 ;;
    1) return 1 ;;
    *) die "figure answers: poll verdicts could not be read: $verdicts" ;;
  esac
}

replay_completed() {
  local step=$1 receipt=$1/run-exit-status status probe
  if [ -e "$receipt" ] || [ -L "$receipt" ]; then
    [ -f "$receipt" ] && [ -r "$receipt" ] || die "figure writes: producer exit is unreadable: $receipt"
    status=$(cat -- "$receipt") || die "figure writes: producer exit could not be read: $receipt"
    case $status in
      0)
        "$stack" loadgen tables "$step" || die "figure writes: completed replay rendering failed: $step"
        return 0
        ;;
      *)
        [[ $status =~ ^[1-9][0-9]{0,2}$ ]] && ((status <= 255)) ||
          die "figure writes: invalid producer exit: $receipt"
        return 1
        ;;
    esac
  fi
  if [ -e "$step/summary.json" ] || [ -L "$step/summary.json" ]; then
    die "figure writes: producer completion is unknown without its exit receipt: $step; preserve the evidence rather than repeat the measurement"
  fi
  if [ -e "$step/meta.json" ] || [ -L "$step/meta.json" ]; then
    [ -f "$step/meta.json" ] && [ -r "$step/meta.json" ] ||
      die "figure writes: producer metadata is unreadable: $step/meta.json"
    one_object "$step/meta.json" || die "figure writes: producer metadata is not one object: $step/meta.json"
    probe=0
    jq -e 'type == "object" and .end != null' "$step/meta.json" >/dev/null || probe=$?
    case $probe in
      0) die "figure writes: producer completion is unknown without its exit receipt: $step holds finalized metadata; preserve the evidence rather than repeat the measurement" ;;
      1) ;;
      *) die "figure writes: producer metadata could not be read: $step/meta.json" ;;
    esac
  fi
  return 1
}

retire_latency_acquisition() {
  local dir=$1 disposition=$2 tmp
  tmp=$(mktemp "$dir/disposition.XXXXXX") || die "no file for acquisition disposition: $dir"
  printf '%s\n' "$disposition" >"$tmp" || die "acquisition disposition could not be written: $dir"
  publish "$tmp" "$dir/disposition" "the acquisition is not retired"
}

aggregate_latency() {
  local figure=$1 dir=$2 superseded=$3 entries=$4 side step status extra expected=base count=0 tmp rc=0 complete=true verdict probe disposition journal
  local -a bases=() heads=()
  [[ $'\n'$entries$'\n' != *$'\nraw-report.txt\n'* ]] || return 0
  if [[ $'\n'$entries$'\n' == *$'\ndisposition\n'* ]]; then
    [ -f "$dir/disposition" ] && [ -r "$dir/disposition" ] ||
      die "figure $figure: unreadable acquisition disposition: $dir"
    disposition=$(cat -- "$dir/disposition") || die "figure $figure: acquisition disposition could not be read: $dir"
    case $disposition in
      incomplete | superseded) return 0 ;;
      *) die "figure $figure: invalid acquisition disposition: $dir" ;;
    esac
  fi
  if ((superseded)); then
    retire_latency_acquisition "$dir" superseded
    return 0
  fi
  [ -f "$dir/completed-inputs.txt" ] && [ -r "$dir/completed-inputs.txt" ] ||
    die "figure $figure: registered acquisition inputs are unavailable: $dir/completed-inputs.txt"
  journal=$(cat -- "$dir/completed-inputs.txt") ||
    die "figure $figure: registered acquisition inputs could not be read: $dir/completed-inputs.txt"
  if [ -n "$journal" ]; then
    while IFS=$'\t' read -r side step status extra; do
      [ "$side" = "$expected" ] && [ -n "$step" ] && [ -z "$extra" ] &&
        { [ "$status" = pending ] || [ "$status" = complete ]; } ||
        die "figure $figure: malformed acquisition input journal"
      case $side in
        base) bases+=("$step") expected=head ;;
        head) heads+=("$step") expected=base ;;
      esac
      [ -d "$step" ] || {
        [ "$status" = pending ] && [ "$figure" = answers ] && [ -d "${step%/*}" ] ||
          die "figure $figure: registered measurement input is missing: $step"
      }
      if [ "$figure" = answers ]; then
        verdict=${step%/*}/verdicts.txt
        if [ -e "$verdict" ] || [ -L "$verdict" ]; then
          [ -f "$verdict" ] && [ -r "$verdict" ] || die "figure answers: poll verdict is unreadable: $verdict"
          probe=0
          grep -q "^$side-polls: " "$verdict" || probe=$?
          case $probe in
            0) ;;
            1)
              [ "$status" != complete ] || die "figure answers: completed poll verdict is missing: $step"
              complete=false
              ;;
            *) die "figure answers: poll verdict could not be read: $verdict" ;;
          esac
        else
          [ "$status" != complete ] || die "figure answers: completed poll verdict is missing: $step"
          complete=false
        fi
      elif [ "$status" != complete ]; then
        if ! replay_completed "$step"; then complete=false; fi
      fi
      count=$((count + 1))
    done <<<"$journal"
  fi
  ((count <= 6)) || die "figure $figure: acquisition input journal holds too many runs"
  if ((count != 6)) || ! $complete; then
    retire_latency_acquisition "$dir" incomplete
    return 0
  fi
  tmp=$(mktemp "$dir/raw-report.txt.XXXXXX") || die "figure $figure: no file for offline aggregation"
  "$stack" loadgen recipients-parity -remeasure "$figure" -remeasure-base "$(
    IFS=,
    printf '%s' "${bases[*]}"
  )" \
    -remeasure-head "$(
      IFS=,
      printf '%s' "${heads[*]}"
    )" >"$tmp" || rc=$?
  cat -- "$tmp"
  case $rc/$(tail -n 1 -- "$tmp") in
    0/PASS | [1-9]*/FAIL*) ;;
    *) die "figure $figure: offline aggregation gave no verdict (exit $rc); completed inputs are kept" ;;
  esac
  publish "$tmp" "$dir/raw-report.txt" "figure $figure's offline report is not saved"
}

reconcile_latency_references() {
  local figure=$1 dir tmp reference expected_size acquisition kind size
  latency_identity_dir "$figure"
  dir=$LATENCY_DIR
  local references=""
  if [ -e "$dir/state.json" ] || [ -L "$dir/state.json" ]; then
    tmp=$(mktemp "$dir/validate.XXXXXX") || die "figure $figure: no file for snapshot validation"
    rm -f -- "$tmp"
    judge_latency_input "$figure" "$dir/state.json" "$tmp"
    rm -f -- "$tmp"
    references=$(jq -r '.evidence_sizes | to_entries[] | [.key, (.value | tostring)] | @tsv' "$dir/state.json") ||
      die "figure $figure: retained evidence references could not be read"
    while IFS=$'\t' read -r reference expected_size; do
      [ -n "$reference" ] || continue
      [[ $reference == "$dir"/acquisition-*/* ]] ||
        die "figure $figure: retained evidence is outside its acquisition namespace: $reference"
      acquisition=${reference%/*}
      [ -d "$acquisition" ] && [ -f "$acquisition/kind" ] && [ -r "$acquisition/kind" ] ||
        die "figure $figure: classified acquisition directory or kind is unavailable: $acquisition"
      kind=$(cat -- "$acquisition/kind") || die "figure $figure: classified acquisition kind could not be read"
      case $kind/${reference##*/} in
        original/parity.json | original/head-polls-latency.txt | six-run/raw-report.txt) ;;
        *) die "figure $figure: classified evidence no longer matches its acquisition kind: $reference" ;;
      esac
      [ -f "$reference" ] && [ -r "$reference" ] ||
        die "figure $figure: classified evidence is unavailable: $reference"
      size=$(wc -c <"$reference") || die "figure $figure: classified evidence could not be read: $reference"
      [ "$size" = "$expected_size" ] || die "figure $figure: classified evidence size changed: $reference"
    done <<<"$references"
  fi
  LATENCY_REFERENCES=$references
}

recover_latency() {
  local figure=$1 dir acquisition kind evidence flag tmp reference expected_size size max=0 n index last_six=0
  local prior="" latest_raw="" references
  local -a inputs=() flags=() kinds=() entries=()
  reconcile_latency_references "$figure"
  dir=$LATENCY_DIR
  references=$LATENCY_REFERENCES
  max=$(latency_acquisition_max "$dir") || die "figure $figure: acquisition sequence could not be read"
  for ((n = 1; n <= max; n++)); do
    acquisition=$dir/acquisition-$n
    [ -d "$acquisition" ] || die "figure $figure: acquisition directory is missing: $acquisition"
    entries[n]=$(latency_directory_entries "$acquisition") ||
      die "figure $figure: acquisition entries could not be read: $acquisition"
    [[ $'\n'${entries[n]}$'\n' == *$'\nkind\n'* ]] || continue
    [ -f "$acquisition/kind" ] && [ -r "$acquisition/kind" ] ||
      die "figure $figure: acquisition kind is unreadable: $acquisition/kind"
    kind=$(cat -- "$acquisition/kind") || die "figure $figure: acquisition kind could not be read"
    case $kind in
      original | six-run) ;;
      *) die "figure $figure: invalid acquisition kind '$kind' in $acquisition" ;;
    esac
    kinds[n]=$kind
    if [ "$kind" = six-run ]; then last_six=$n; fi
  done
  for ((n = 1; n <= max; n++)); do
    acquisition=$dir/acquisition-$n
    kind=${kinds[n]:-}
    [ -n "$kind" ] || continue
    case $kind/$figure in
      original/writes) evidence=$acquisition/parity.json flag=-latency-parity ;;
      original/answers) evidence=$acquisition/head-polls-latency.txt flag=-latency-answers-report ;;
      six-run/*)
        aggregate_latency "$figure" "$acquisition" "$((n < last_six))" "${entries[n]}"
        entries[n]=$(latency_directory_entries "$acquisition") ||
          die "figure $figure: acquisition entries could not be read: $acquisition"
        evidence=$acquisition/raw-report.txt flag=-latency-report
        ;;
      *) die "figure $figure: invalid acquisition kind '$kind' in $acquisition" ;;
    esac
    if [[ $'\n'${entries[n]}$'\n' != *$'\n'"${evidence##*/}"$'\n'* ]]; then
      [ "$kind/$figure" = original/answers ] && polls_reached_render "$acquisition" "${entries[n]}" || continue
      recover_answers_render "$acquisition" "$evidence"
    fi
    [ -f "$evidence" ] && [ -r "$evidence" ] || die "figure $figure: evidence is unreadable: $evidence"
    if [ "$kind" = original ]; then
      size=$(wc -c <"$evidence") || die "figure $figure: original evidence could not be read: $evidence"
      if [ "$figure" = answers ] && ((size == 0)); then
        recover_answers_render "$acquisition" "$evidence"
      elif [ "$figure" = writes ]; then
        ((size > 0)) || continue
        one_object "$evidence" || die "figure writes: original is corrupt or could not be read: $evidence"
      fi
    fi
    inputs+=("$evidence")
    flags+=("$flag")
    [ "$kind" != six-run ] || latest_raw=$evidence
  done
  while IFS=$'\t' read -r reference expected_size; do
    [ -n "$reference" ] || continue
    evidence=""
    for tmp in "${inputs[@]}"; do
      if [ "$reference" = "$tmp" ]; then
        evidence=$tmp
        break
      fi
    done
    [ "$evidence" = "$reference" ] ||
      die "figure $figure: classified evidence was not recovered: $reference"
  done <<<"$references"
  for index in "${!inputs[@]}"; do
    tmp=$(mktemp "$dir/judgment.XXXXXX") || die "figure $figure: no file for reconstruction"
    rm -f -- "$tmp"
    judge_latency_input "$figure" "$prior" "$tmp" "${flags[index]}" "${inputs[index]}"
    [ -z "$prior" ] || rm -f -- "$prior"
    prior=$tmp
  done
  if [ -z "$prior" ]; then
    prior=$(mktemp "$dir/judgment.XXXXXX") || die "figure $figure: no file for empty classification"
    rm -f -- "$prior"
    judge_latency_input "$figure" "" "$prior"
  fi
  publish "$prior" "$dir/state.json" "figure $figure's derived state is not published"
  LATENCY_COMPARED=false
  if [ -n "$latest_raw" ]; then
    LATENCY_COMPARED=true
    tmp=$(mktemp "$dir/raw-report.txt.XXXXXX") || die "figure $figure: no file for the current raw view"
    cat -- "$latest_raw" >"$tmp"
    publish "$tmp" "$dir/raw-report.txt" "figure $figure's current raw view is not published"
  else
    rm -f -- "$dir/raw-report.txt"
  fi
  publish_latency_views "$dir" "$figure"
}

latency_runs() {
  local figure need each first="" i side now name dir rc verdict sample identity_dir state acquisition journal
  local -a failed=()
  for figure in ${figures//,/ }; do
    case $figure in
      writes) need=23400 each=3960 ;;
      answers) need=28080 each=4680 ;;
    esac
    latency_identity_dir "$figure"
    identity_dir=$LATENCY_DIR
    state=$identity_dir/state.json
    recover_latency "$figure"
    if [ -e "$state" ]; then
      verdict=$(jq -r .verdict "$state")
      case $verdict in
        pass | fail)
          note "figure $figure: $verdict at this base/head/rate/window ($state); not measured again"
          [ "$verdict" = pass ] || failed+=("$figure")
          continue
          ;;
        OVER | unjudged) ;;
        *) die "figure $figure: invalid saved classification in $state" ;;
      esac
    fi
    if $LATENCY_COMPARED; then
      failed+=("$figure")
      continue
    fi
    now=$EPOCHSECONDS
    if ((now + need > deadline)); then
      note "figure $figure needs about $need s for its six runs and this Job has $((deadline - now)) s left: it goes in a further Job of the same manifest on the same PVC"
      exit 3
    fi
    first=${first:-$figure}
    acquisition=$(register_latency_acquisition "$identity_dir" six-run) || die "figure $figure: acquisition registration failed"
    journal=$acquisition/completed-inputs.txt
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
            name=$(next_step "parity-lat-base-${base:0:12}-$rate") || die "figure writes: base input allocation failed"
          else
            name=$(next_step "parity-lat-head-${head:0:12}-$rate") || die "figure writes: head input allocation failed"
          fi
          dir=$ROOT/runs/$name
        else
          name=$(first_free "$acquisition/measurement-$side") || die "figure answers: input allocation failed"
          dir=$name/$side-polls
        fi
        register_latency_input "$journal" "$side" "$dir"
        if [ "$figure" = writes ]; then
          if [ "$side" = base ]; then
            replay_step "$name" --dispatch-commit "$base"
          else
            replay_step "$name"
          fi
        else
          rc=0
          LOADTEST_REUSE_SEED=1 "$here/polls-limits.sh" "$base" "$head" "$name" --step "$side" || rc=$?
          if ((rc != 0)); then
            sample=$(grep -m 1 "^$side-polls: " "$name/verdicts.txt") ||
              die "figure answers: polls-limits.sh exited $rc before its $side-polls step gave a verdict (its message above says why); the figure stays unjudged"
            note "figure answers: polls-limits.sh exited $rc after its sample's verdict ($sample); the sample is kept for the comparison of the six runs"
          fi
        fi
        complete_latency_input "$journal"
      done
    done
    recover_latency "$figure"
    verdict=$(jq -r .verdict "$state")
    [ "$verdict" = pass ] || failed+=("$figure")
  done
  ((${#failed[@]} == 0)) || die "the head has nonpassing latency figures: ${failed[*]} ($out/latency-judgment-<figure>.json)"
}

latency_evidence() {
  local writes_dir answers_dir polls public_polls polls_rc=0 tmp listed
  publish_json
  latency_identity_dir writes
  writes_dir=$LATENCY_DIR
  recover_latency writes
  reconcile_latency_references answers
  answers_dir=$LATENCY_DIR
  polls=$(register_latency_acquisition "$answers_dir" original) || die "original polls acquisition registration failed"
  public_polls=$(first_free "$out/polls") || die "public polls output allocation failed"
  "$here/polls-limits.sh" "$base" "$head" "$polls" || polls_rc=$?
  note "polls-limits.sh exited $polls_rc ($polls)"
  cp -a --reflink=auto -- "$polls/." "$public_polls/" ||
    die "the identity-owned polls evidence could not be copied to $public_polls"
  recover_latency answers
  tmp=$(mktemp "$out/latency-figures.txt.XXXXXX") || die "no file for latency selection"
  {
    [ "$(jq -r .verdict "$writes_dir/state.json")" = pass ] || echo writes
    [ "$(jq -r .verdict "$answers_dir/state.json")" = pass ] || echo answers
  } >"$tmp"
  listed=$(paste -sd, "$tmp" | sed 's/^$/none/')
  publish "$tmp" "$out/latency-figures.txt" "the figures needing measurement are not published"
  note "figures needing latency measurement with --latency: $listed"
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
    "$stack" build-loadgen || die "stack.sh build-loadgen failed (its message above), so no latency evidence is recovered or measured"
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
  latency_evidence
fi
publish_json
exit "$rc"
