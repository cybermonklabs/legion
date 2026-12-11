#!/usr/bin/env bash
# live-check.sh <held-bundles.jsonl> [<out tsv>]: each held case's live object in storage, compared
# with the newest row of its case in the held list (held-cases.ts): its generation and its md5.
# Prints each URI that differs or cannot be read (DIFFERS ...), then one summary line, and exits 1
# when any differs. <out tsv> (by default $SKILL_TOOL_WORK/live-<UTC time>.tsv) gets one line per
# held URI: world, URI, live generation, live md5. One request at a time; the caller's
# metadata-server access token goes to curl on fd 3 and is never printed.
#
# Inputs (README.md, "Inputs"): SKILL_REBUILD_STAGING_PREFIX (held-cases.ts), and SKILL_TOOL_WORK
# when no <out tsv> is given.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=live-check.sh
# shellcheck source=lib.sh
. "$here/lib.sh"
[ $# -ge 1 ] && [ $# -le 2 ] && [ -f "$1" ] || die "usage: live-check.sh <held-bundles.jsonl> [<out tsv>]"
need_gs SKILL_REBUILD_STAGING_PREFIX
if [ $# = 2 ]; then
  out=$2
else
  need_work
  out=$work/live-$(date -u +%Y%m%dt%H%M%Sz).tsv
fi
command -v bun >/dev/null || die "no bun on PATH: held-cases.ts runs under it"
held=$(bun "$here/held-cases.ts" "$1") || die "held-cases.ts refused $1"
[ -n "$held" ] || die "$1 holds no held case"
: >"$out"
n=0 bad=0
while IFS=$'\t' read -r w c uri gen md5; do
  n=$((n + 1))
  meta=$(gcs -f "$storage_api/storage/v1/b/$(gs_bucket "$uri")/o/$(uri "$(gs_path "$uri")")?fields=generation,md5Hash") || meta='{}'
  lgen=$(jq -r '.generation // "none"' <<<"$meta" 2>/dev/null || echo none)
  lmd5=$(jq -r '.md5Hash // "none"' <<<"$meta" 2>/dev/null || echo none)
  printf '%s\t%s\t%s\t%s\n' "$w" "$uri" "$lgen" "$lmd5" >>"$out"
  [ "$lgen" = "$gen" ] && [ "$lmd5" = "$md5" ] || {
    echo "DIFFERS $w $c $uri held $gen $md5 live $lgen $lmd5"
    bad=$((bad + 1))
  }
done <<<"$held"
echo "live-check: $n held URIs of $1 checked against live storage: $bad differ; live values in $out"
[ "$bad" = 0 ]
