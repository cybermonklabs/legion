#!/usr/bin/env bash
# stage-world.sh: stage a world's rebuilt cases from its verified source case files with the
# rebuild tool of a checked-out head (rebuild.ts stage), or list or release the world's held copies.
#
#   stage-world.sh stage <world> [<case id>...]   stage each selected case (every one by default), one at a time
#   stage-world.sh list <world>                    print the world's held URIs, one a line, sorted
#   stage-world.sh release <world>                 delete each held copy of the world
#
# A world's cases are its verified source case files, $SKILL_TOOL_WORK/sources/<world>/*.json: the
# source JSON the case catalog and its versioned manifest name, one file for each of the world's c
# cases, each declaring its case id. Each case runs
#   bun $SKILL_TOOL_REBUILD_CHECKOUT/packages/pi-legion/scripts/skill-scenarios/rebuild.ts \
#     stage <case.json> <record dir> -- submit-hold.sh
# with the inputs the tool's README names: a libpq service file whose [rebuild] entry is the
# read-only login SKILL_TOOL_SESSION_ACCOUNT on SKILL_TOOL_SESSION_HOST:SKILL_TOOL_SESSION_PORT, in the
# session database of the case's own project (SKILL_TOOL_SESSION_DATABASE with {project} replaced by
# the project of the workspace directory its session path names); a password file holding a token
# traded for that login fresh before each case, mode 0600 in a directory of its own that the exit
# trap removes; SKILL_REBUILD_STAGING_PREFIX; and the caller's leak guard,
# LEGION_LEAK_CHECKER_MANIFEST_SHA256 and Dispatch settings, which rebuild.ts reads itself. The tool
# scans and uploads the bundle, runs submit-hold.sh, which holds a copy under
# SKILL_TOOL_HELD_PREFIX<world>/<case id>.json, and then deletes its own upload.
#
# A held name is replaced only at the generation the held list ($SKILL_TOOL_WORK/held.jsonl,
# held-cases.ts) records for it, and created only where the list records none: this script deletes
# no held copy before it stages. After each case the held list is published to the Dispatch issue
# SKILL_TOOL_DISPATCH_ISSUE as held-bundles.jsonl; a failed publication stops the staging (exit 2).
# Each case's record directory and log stay under $SKILL_TOOL_WORK/records/<world>/; this script
# prints each case's outcome, the events of its rebuild.jsonl and submit-hold.sh's own line, never
# the log, which can hold the leak guard's stderr.
#
# `list` reads every page of the world's held prefix and prints the URIs only once every page and
# its JSON have been read: a failed read exits 2 with nothing on stdout; an empty prefix prints
# nothing and exits 0. `release` lists every page of the world's held prefix, deletes each object at
# the generation the list gave, appends each successful delete to the held list, lists the prefix
# again and appends that observation (how many objects it lists, and when), publishes the held list,
# and exits 1 when a delete failed or the prefix still lists an object.
#
# Inputs (README.md, "Inputs"), each checked before the first call: SKILL_TOOL_HELD_PREFIX for every
# verb; SKILL_TOOL_WORK, SKILL_REBUILD_STAGING_PREFIX and SKILL_TOOL_DISPATCH_ISSUE for stage and
# release; and for stage SKILL_TOOL_REBUILD_CHECKOUT, SKILL_TOOL_SESSION_HOST,
# SKILL_TOOL_SESSION_PORT, SKILL_TOOL_SESSION_ACCOUNT, SKILL_TOOL_SESSION_DATABASE,
# SKILL_TOOL_SESSION_PROJECTS and LEGION_LEAK_CHECKER_MANIFEST_SHA256.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=stage-world
# shellcheck source=lib.sh
. "$here/lib.sh"
[ $# -ge 2 ] || die "usage: stage-world.sh stage|release|list <world> [<case id>...]"
verb=$1 world=$2
shift 2
case $verb in stage | release | list) ;; *) die "the verb '$verb' is no verb: stage, release or list" ;; esac
[[ $world =~ ^W[0-9]+$ ]] || die "the world '$world' is no world of the cases file"
[ "$verb" = stage ] || [ $# = 0 ] || die "$verb takes no case id"
need_gs SKILL_TOOL_HELD_PREFIX
held_prefix=$SKILL_TOOL_HELD_PREFIX$world/
hbucket=$(gs_bucket "$held_prefix") hpath=$(gs_path "$held_prefix")
api=$storage_api/storage/v1/b/$hbucket/o

if [ "$verb" = list ]; then
  items=$(gcs_items "$hbucket" "$hpath") || die "the held list of $world cannot be read"
  [ -z "$items" ] || jq -r --arg b "$hbucket" '"gs://\($b)/\(.name)"' <<<"$items" | LC_ALL=C sort
  exit 0
fi

need_work
need_gs SKILL_REBUILD_STAGING_PREFIX
[[ $SKILL_TOOL_HELD_PREFIX == "$SKILL_REBUILD_STAGING_PREFIX"?* ]] ||
  die "SKILL_TOOL_HELD_PREFIX ($SKILL_TOOL_HELD_PREFIX) is not under SKILL_REBUILD_STAGING_PREFIX ($SKILL_REBUILD_STAGING_PREFIX), where the Jobs read their cases"
need_match SKILL_TOOL_DISPATCH_ISSUE '^[A-Z][A-Z0-9]*-[0-9]+$' "Dispatch issue key"
command -v dispatch >/dev/null || die "no dispatch command on PATH: the held list's publication needs it"
hold_log=$work/held.jsonl

if [ "$verb" = release ]; then
  items=$(gcs_items "$hbucket" "$hpath") || die "the held list of $world cannot be read; nothing was deleted"
  deleted=0 failed=0
  while IFS= read -r item; do
    [ -n "$item" ] || continue
    name=$(jq -r .name <<<"$item") gen=$(jq -r .generation <<<"$item")
    code=$(gcs -o /dev/null -w '%{http_code}' -X DELETE "$api/$(uri "$name")?ifGenerationMatch=$gen") || code=000
    if [ "$code" = 204 ] || [ "$code" = 200 ]; then
      jq -cn --arg at "$(date -u +%FT%TZ)" --arg world "$world" --arg uri "gs://$hbucket/$name" --arg gen "$gen" --arg code "$code" \
        '{at:$at, world:$world, released:$uri, generation:$gen, status:($code|tonumber)}' >>"$hold_log" ||
        die "the held list $hold_log could not be written after deleting gs://$hbucket/$name"
      echo "release $world: deleted gs://$hbucket/$name generation $gen"
      deleted=$((deleted + 1))
    else
      echo "release $world: the delete of gs://$hbucket/$name at generation $gen answered HTTP $code; it is not deleted"
      failed=$((failed + 1))
    fi
  done <<<"$items"
  echo "release $world: $deleted held bundles deleted, $failed deletes failed"
  at=$(date -u +%FT%TZ)
  if left=$(gcs_items "$hbucket" "$hpath"); then
    listed=$(jq -s length <<<"$left")
    jq -cn --arg at "$at" --arg world "$world" --arg prefix "$held_prefix" --argjson listed "$listed" \
      --argjson names "$(jq -s 'map(.name)' <<<"$left")" \
      '{at:$at, world:$world, prefix:$prefix, listed:$listed, names:$names}' >>"$hold_log" ||
      die "the held list $hold_log could not be written"
    echo "release $world: $held_prefix lists $listed objects at $at"
  else
    echo "release $world: the list of $held_prefix after the release cannot be read at $at"
    listed=unread
  fi
  publish_held "$hold_log" "The held copies of the staged bundles (submit-hold.sh), and each release; newest rows: the release of $world" ||
    die "the publication of the held list to Dispatch failed after the release of $world ($work/held-upload.log)"
  [ "$failed" = 0 ] && [ "$listed" = 0 ]
  exit
fi

need_dir SKILL_TOOL_REBUILD_CHECKOUT
rebuild=$SKILL_TOOL_REBUILD_CHECKOUT/packages/pi-legion/scripts/skill-scenarios/rebuild.ts
[ -f "$rebuild" ] || die "SKILL_TOOL_REBUILD_CHECKOUT holds no rebuild tool ($rebuild)"
need LEGION_LEAK_CHECKER_MANIFEST_SHA256
need_match SKILL_TOOL_SESSION_HOST '^[A-Za-z0-9][A-Za-z0-9.:-]*$' "host name or address"
need_match SKILL_TOOL_SESSION_PORT '^[1-9][0-9]{0,4}$' "port"
need_match SKILL_TOOL_SESSION_ACCOUNT '^[a-z][a-z0-9-]*@[a-z][a-z0-9-]*\.iam\.gserviceaccount\.com$' "service account email"
need_match SKILL_TOOL_SESSION_DATABASE '^[A-Za-z0-9_]*\{project\}[A-Za-z0-9_]*$' "database name pattern holding {project}"
need_match SKILL_TOOL_SESSION_PROJECTS '^[a-z]+( [a-z]+)*$' "space-separated list of project keys in lower case"
command -v bun >/dev/null || die "no bun on PATH: the rebuild tool and held-cases.ts run under it"
cases_dir=$work/sources/$world
[ -d "$cases_dir" ] || die "no source case directory $cases_dir"

# The world's case files, by case id; each declares one valid id, and no id twice.
declare -A file_of=()
for f in "$cases_dir"/*.json; do
  [ -f "$f" ] || die "$cases_dir holds no case file"
  id=$(jq -er '.id | select(type == "string" and test("^[A-Za-z0-9][A-Za-z0-9._-]*$"))' "$f" 2>/dev/null) ||
    die "$f is unreadable or declares no valid case id"
  [ -z "${file_of[$id]:-}" ] || die "$cases_dir declares the case id $id more than once"
  file_of[$id]=$f
done
if [ $# = 0 ]; then
  mapfile -t ids < <(printf '%s\n' "${!file_of[@]}" | LC_ALL=C sort)
else
  ids=("$@")
  for id in "${ids[@]}"; do [ -n "${file_of[$id]:-}" ] || die "no source case file of $world declares the case id $id"; done
fi
# The generation the held list records for each live held copy of this world.
declare -A recorded=()
if [ -s "$hold_log" ]; then
  index=$(bun "$here/held-cases.ts" "$hold_log") || die "held-cases.ts refused the held list $hold_log"
  while IFS=$'\t' read -r _ c u g _; do
    [ -n "$c" ] && [ "$u" = "$held_prefix$c.json" ] && recorded[$c]=$g
  done <<<"$index"
fi

d=$(mktemp -d) || exit 1
trap 'rm -rf -- "$d"' EXIT
chmod 700 "$d"
# The case's session database is its project's: the project is the issue key's prefix in the
# workspace directory of its session path, .../sessions/--legion-workspaces-<owner>-<repo>-<project>-<n>--/...
service_file() {
  local proj db
  proj=$(jq -r '.session.path // empty' "$1" | sed -nE 's#.*/sessions/--legion-workspaces-[a-z0-9]+-[a-z0-9]+-([a-z]+)-[0-9]+--/.*#\1#p')
  [ -n "$proj" ] && [[ " $SKILL_TOOL_SESSION_PROJECTS " == *" $proj "* ]] || return 1
  db=${SKILL_TOOL_SESSION_DATABASE//\{project\}/$proj}
  printf '[rebuild]\nhost=%s\nport=%s\ndbname=%s\nuser=%s\nsslmode=require\n' "$SKILL_TOOL_SESSION_HOST" "$SKILL_TOOL_SESSION_PORT" \
    "$db" "${SKILL_TOOL_SESSION_ACCOUNT%.gserviceaccount.com}" >"$d/pg_service.conf"
  echo "$db"
}
# The login's token, traded with the caller's own token on stdin (never an argument) and written to
# the password file alone; a token lasts an hour, so each case gets a fresh one.
refresh_pgpass() {
  (
    umask 077
    set -o pipefail
    token | sed 's/^/Authorization: Bearer /' |
      curl -sSf -X POST -H @- -H 'Content-Type: application/json' \
        -d '{"scope":["https://www.googleapis.com/auth/sqlservice.login"]}' \
        "$iam_api/v1/projects/-/serviceAccounts/$SKILL_TOOL_SESSION_ACCOUNT:generateAccessToken" |
      jq -re '"*:*:*:*:" + .accessToken' >"$d/pgpass.new" && mv -f "$d/pgpass.new" "$d/pgpass"
  )
}

mkdir -p "$work/records/$world"
ok=0 bad=0
for id in "${ids[@]}"; do
  file=${file_of[$id]}
  hold=$held_prefix$id.json
  gen=${recorded[$id]:-0}
  source_sha=$(sha256sum <"$file") source_sha=${source_sha%% *}
  if ! db=$(service_file "$file"); then
    echo "case $id: its session path names no project of SKILL_TOOL_SESSION_PROJECTS; not staged"
    bad=$((bad + 1))
    continue
  fi
  if ! refresh_pgpass; then
    echo "case $id: the session-store token could not be traded; not staged"
    bad=$((bad + 1))
    continue
  fi
  if [ "$gen" = 0 ]; then
    echo "case $id: session store $db; $hold is new to the held list"
  else
    echo "case $id: session store $db; $hold replaces only the held list's generation $gen"
  fi
  out=$work/records/$world/$id-$(date -u +%Y%m%dt%H%M%Sz)
  t0=$(date +%s)
  HOLD_NAME=$hold HOLD_LOG=$hold_log HOLD_WORLD=$world HOLD_CASE=$id HOLD_REPLACE_GENERATION=$gen HOLD_SOURCE_SHA256=$source_sha \
    SKILL_REBUILD_PG_SERVICE_FILE=$d/pg_service.conf SKILL_REBUILD_PG_PASS_FILE=$d/pgpass \
    bun "$rebuild" stage "$file" "$out" -- "$here/submit-hold.sh" >"$out.log" 2>&1
  rc=$?
  events=$(jq -r '.event + (if .result then ":" + (.result|tostring) else "" end)' "$out/rebuild.jsonl" 2>/dev/null | paste -sd' ')
  said=$(grep -m1 -o 'submit-hold: .*' "$out.log")
  echo "case $id: exit $rc in $(($(date +%s) - t0)) s; events: ${events:-none}; ${said:-submit-hold said nothing}"
  if [ "$rc" = 0 ] && [[ $said == "submit-hold: held "* ]]; then ok=$((ok + 1)); else bad=$((bad + 1)); fi
  # Each copy is on Dispatch as it is written, so a lost pod cannot lose what to delete.
  if [ -s "$hold_log" ]; then
    publish_held "$hold_log" "The held copies of the staged bundles (submit-hold.sh), and each release; newest row after case $id" ||
      die "the publication of the held list to Dispatch failed after case $id ($work/held-upload.log): staging stops"
  fi
done
echo "stage $world: $ok held, $bad not held"
[ "$bad" = 0 ]
