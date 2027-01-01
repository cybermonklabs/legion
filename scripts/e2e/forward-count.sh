#!/usr/bin/env bash
set -euo pipefail

usage="usage: scripts/e2e/forward-count.sh --from YYYY-MM-DD [--to YYYY-MM-DD | --days N] [--projects K1,K2] [--reasons all|none] [--readings FILE] [--out DIR] [--github-api-url URL]"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-read.sh
. "$root/scripts/e2e/lib/dispatch-read.sh"

from=""
to=""
days=""
projects="INFRA,OSSV,BET,LINUX"
reasons="all"
readings=""
out=""
github_api="https://api.github.com"
while [ "$#" -gt 0 ]; do
  case $1 in
    --from | --to | --days | --projects | --reasons | --readings | --out | --github-api-url)
      [ "$#" -ge 2 ] && [[ -n $2 && $2 != --* ]] ||
        read_unknown "$1 needs a value. $usage"
      case $1 in
        --from) from=$2 ;;
        --to) to=$2 ;;
        --days) days=$2 ;;
        --projects) projects=$2 ;;
        --reasons) reasons=$2 ;;
        --readings) readings=$2 ;;
        --out) out=$2 ;;
        --github-api-url) github_api=$2 ;;
      esac
      shift 2
      ;;
    -h | --help)
      echo "$usage"
      exit 0
      ;;
    *) read_unknown "$1 is no option of this script. $usage" ;;
  esac
done

[[ $from =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || read_unknown "--from takes a day as YYYY-MM-DD. $usage"
if [ -n "$days" ]; then
  [ -z "$to" ] || read_unknown "--to and --days do not go together. $usage"
  [[ $days =~ ^[0-9]+$ ]] && ((10#$days >= 1)) ||
    read_unknown "--days takes a whole number of days of at least 1. $usage"
  to=$(date -u -d "$from + $((10#$days - 1)) days" +%Y-%m-%d) || read_unknown "this machine's date cannot read --from $from"
fi
[ -n "$to" ] || to=$from
[[ $to =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || read_unknown "--to takes a day as YYYY-MM-DD. $usage"
case $reasons in
  all | none) ;;
  *) read_unknown "--reasons takes all or none. $usage" ;;
esac
[ -z "$readings" ] || [ -f "$readings" ] || read_unknown "--readings names $readings, which is no file"

for tool in bun gh jq tq; do
  command -v "$tool" >/dev/null || read_unknown "no $tool is on PATH, so nothing was read"
done

private=$(mktemp -d -p /dev/shm forward-count.XXXXXXXX) ||
  read_unknown "could not make a private directory in /dev/shm for the Dispatch token, so nothing was read"
trap 'rm -rf "$private"' EXIT

token_file="$private/dispatch-token"
if resolved=$(bun "$root/scripts/e2e/lib/operator-dispatch.ts" "$token_file"); then
  url=$(jq -r '.url // empty' <<<"$resolved")
  if [ -z "$url" ]; then
    read_unknown "$(jq -r '.notice // "no Dispatch is configured"' <<<"$resolved")"
  fi
else
  reason=$(jq -r '.error // empty' <<<"$resolved" 2>/dev/null) || reason=''
  read_unknown "the operator's Dispatch: ${reason:-lib/operator-dispatch.ts failed}"
fi
unset DISPATCH_TOKEN

gh api rate_limit --jq '.resources.core.limit' >/dev/null 2>&1 ||
  read_unknown "gh api answered nothing: run gh auth login, or run this where gh reads a role App"

[ -n "$out" ] || out=$(mktemp -d "${TMPDIR:-/tmp}/forward-count-out.XXXXXXXX")
mkdir -p "$out"

program="$root/packages/pi-legion/scripts/forward-count/forward-count.ts"
echo "== collect"
echo "   $projects, $from to $to, reasons $reasons, transcripts tq, Dispatch $url, GitHub through gh api ($github_api)"
bun "$program" collect \
  --dispatch-url "$url" --token-file "$token_file" \
  --github-api-url "$github_api" \
  --projects "$projects" --from "$from" --to "$to" \
  --transcripts tq --reasons "$reasons" --out "$out"
echo "ok collect ($out/returns.jsonl)"

if [ -z "$readings" ]; then
  echo "forward count: collected $(wc -l <"$out/returns.jsonl") returns into $out/returns.jsonl; the readers read them, and $out/planted-for-readers.jsonl first, by packages/pi-legion/scripts/skill-scenarios/rubrics/forward-count.md; give --readings <file> to resolve them"
  exit 0
fi

echo "== resolve"
bun "$program" resolve --out "$out" --readings "$readings"
echo "ok resolve ($out/resolved.jsonl, $out/summary.txt)"
echo "forward count: $out"
