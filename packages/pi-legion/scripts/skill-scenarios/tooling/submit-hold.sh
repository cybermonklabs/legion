#!/usr/bin/env bash
# submit-hold.sh: the trusted submitter that `rebuild.ts stage` runs after its upload, with the
# staged bundle's URI in SKILL_REBUILD_INPUT (packages/pi-legion/scripts/skill-scenarios/README.md,
# "Rebuild a recorded case"). stage-world.sh names it after `--`.
#
# A world's c bundles serve several cells (each control cell, then the head cell), and each cell is
# 2c runs over all c bundles, so no one Job can be a case's submitter. So this submitter keeps the
# staged bundle: a server-side rewrite inside the storage service copies the staged object to the
# held name HOLD_NAME, with both generations as preconditions, checks that the copy's md5, crc32c and
# size are the staged object's, appends both objects' generations, hashes and sizes and the source
# case file's sha256 to the held list HOLD_LOG, and returns. rebuild.ts then deletes its own upload
# and records the deletion. The cell Jobs read the held copy (job.sh --case), and
# `stage-world.sh release` deletes it once every cell of its world has ended.
#
# The held name is written only at the generation HOLD_REPLACE_GENERATION, which stage-world.sh
# takes from the held list: 0 for a name the list holds no live copy of, so the rewrite writes it
# only where no object exists, else the generation the list recorded, so the rewrite replaces only
# that copy. A held name that another writer replaced or created since refuses (HTTP 412) and is
# left as it is.
#
# Inputs (README.md, "Inputs"): SKILL_REBUILD_INPUT, SKILL_REBUILD_STAGING_PREFIX,
# SKILL_TOOL_HELD_PREFIX, HOLD_NAME, HOLD_LOG, HOLD_WORLD, HOLD_CASE, HOLD_REPLACE_GENERATION and
# HOLD_SOURCE_SHA256, each checked before the first call. Each token goes from the metadata server
# into this process alone and reaches curl on fd 3.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=submit-hold
# shellcheck source=lib.sh
. "$here/lib.sh"

need_gs SKILL_REBUILD_STAGING_PREFIX
need_gs SKILL_TOOL_HELD_PREFIX
need SKILL_REBUILD_INPUT HOLD_NAME HOLD_LOG HOLD_WORLD HOLD_CASE HOLD_REPLACE_GENERATION HOLD_SOURCE_SHA256
src=$SKILL_REBUILD_INPUT dst=$HOLD_NAME
[[ $src == "$SKILL_REBUILD_STAGING_PREFIX"?* ]] && [[ $src =~ ^gs://[a-z0-9._-]+/[A-Za-z0-9._/-]+$ ]] && [[ $src != *..* ]] ||
  die "SKILL_REBUILD_INPUT '$src' is no object under SKILL_REBUILD_STAGING_PREFIX ($SKILL_REBUILD_STAGING_PREFIX)"
[[ $dst == "$SKILL_TOOL_HELD_PREFIX"?*.json ]] && [[ $dst =~ ^gs://[a-z0-9._-]+/[A-Za-z0-9._/-]+$ ]] && [[ $dst != *..* ]] ||
  die "HOLD_NAME '$dst' is no .json object under SKILL_TOOL_HELD_PREFIX ($SKILL_TOOL_HELD_PREFIX)"
[[ $HOLD_WORLD =~ ^W[0-9]+$ ]] || die "HOLD_WORLD '$HOLD_WORLD' is no world"
[[ $HOLD_CASE =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "HOLD_CASE '$HOLD_CASE' is no case id"
[[ $HOLD_REPLACE_GENERATION =~ ^[0-9]+$ ]] || die "HOLD_REPLACE_GENERATION '$HOLD_REPLACE_GENERATION' is no generation (0 for a new held name)"
[[ $HOLD_SOURCE_SHA256 =~ ^[0-9a-f]{64}$ ]] || die "HOLD_SOURCE_SHA256 '$HOLD_SOURCE_SHA256' is no sha256"
[ -d "$(dirname -- "$HOLD_LOG")" ] || die "HOLD_LOG '$HOLD_LOG' is in no directory"

sbucket=$(gs_bucket "$src") sname=$(gs_path "$src")
dbucket=$(gs_bucket "$dst") dname=$(gs_path "$dst")
api=$storage_api/storage/v1/b
resp=$(mktemp)
trap 'rm -f -- "$resp"' EXIT
smeta=$(gcs -f "$api/$sbucket/o/$(uri "$sname")?fields=bucket,name,generation,md5Hash,crc32c,size") ||
  die "the staged object $src cannot be read"
sgen=$(jq -r .generation <<<"$smeta")
[[ $sgen =~ ^[0-9]+$ ]] || die "the staged object $src answered no generation"

# The rewrite: one call copies an object inside one location and class; a larger copy answers
# done=false with a token for the next call, each call under the same preconditions.
rewrite="$api/$sbucket/o/$(uri "$sname")/rewriteTo/b/$dbucket/o/$(uri "$dname")?ifGenerationMatch=$HOLD_REPLACE_GENERATION&ifSourceGenerationMatch=$sgen"
rtoken='' calls=0
while :; do
  calls=$((calls + 1))
  [ "$calls" -le 100 ] || die "the rewrite of $src to $dst did not finish in 100 calls"
  code=$(gcs -o "$resp" -w '%{http_code}' -X POST -H 'Content-Length: 0' "$rewrite${rtoken:+&rewriteToken=$(uri "$rtoken")}") || code=000
  case $code in
  200) ;;
  412)
    if [ "$HOLD_REPLACE_GENERATION" = 0 ]; then
      die "the held name $dst exists, and the held list records no live copy of it (or the staged object changed): release it, or stage it from the held list that records it; nothing was replaced"
    fi
    die "the held name $dst is not at generation $HOLD_REPLACE_GENERATION, the generation the held list records (or the staged object changed): another writer replaced it; nothing was replaced"
    ;;
  *) die "the rewrite of $src to $dst answered HTTP $code: $(head -c 300 "$resp")" ;;
  esac
  [ "$(jq -r .done "$resp")" = true ] && break
  rtoken=$(jq -r '.rewriteToken // empty' "$resp")
  [ -n "$rtoken" ] || die "the rewrite of $src to $dst answered done=false with no rewrite token"
done
dmeta=$(jq -c .resource "$resp")
for field in md5Hash crc32c size; do
  [ "$(jq -r ".$field" <<<"$smeta")" = "$(jq -r ".$field" <<<"$dmeta")" ] ||
    die "the held copy's $field differs from the staged object's: $dst is not the staged bundle"
done
row=$(jq -cn --arg world "$HOLD_WORLD" --arg case "$HOLD_CASE" --arg source "$HOLD_SOURCE_SHA256" \
  --arg replaced "$HOLD_REPLACE_GENERATION" --argjson s "$smeta" --argjson d "$dmeta" --arg at "$(date -u +%FT%TZ)" \
  '{at:$at, world:$world, case:$case, source:{sha256:$source},
    staged:{uri:("gs://" + $s.bucket + "/" + $s.name), generation:$s.generation, md5:$s.md5Hash, crc32c:$s.crc32c, size:$s.size},
    held:{uri:("gs://" + $d.bucket + "/" + $d.name), generation:$d.generation, md5:$d.md5Hash, crc32c:$d.crc32c, size:$d.size},
    replaced:(if $replaced == "0" then null else $replaced end)}')
printf '%s\n' "$row" >>"$HOLD_LOG" || die "the held list $HOLD_LOG could not be written; $dst stands at generation $(jq -r .generation <<<"$dmeta")"
echo "submit-hold: held $dst generation $(jq -r .generation <<<"$dmeta"), $(jq -r .size <<<"$dmeta") bytes, md5 $(jq -r .md5Hash <<<"$dmeta")"
