#!/usr/bin/env bash
# legion: tool - counts the returns of the retro and the merge over a window of days from a deployed Dispatch, GitHub and the transcript store, for a person who reads them; it writes to none of them.
# Count the returns of the retro and the merge over a window of days and the projects a Legion
# daemon runs (checks `c-forward-count-history` and `v-forward-count`). The count has two phases:
#
#   bash scripts/e2e/forward-count.sh --from 2026-11-10 --to 2026-11-23 [--readings <file>]
#   bash scripts/e2e/forward-count.sh --from <release day> --days 14 --readings <readings.jsonl>
#
# `collect` reads Dispatch for each project's returns and their reasons, GitHub for each pull
# request's timeline, and the roles' own transcripts in the transcript store through `tq`. With
# `--readings` it then runs `resolve`, which writes `resolved.jsonl`, `summary.txt` for the window
# and `summary-<PROJECT>.txt` for each project, and prints the window's summary. Without it the
# run stops after `collect`, with `returns.jsonl` for the readers to read. The readers read each
# return by packages/pi-legion/scripts/skill-scenarios/rubrics/forward-count.md, the planted
# returns of `planted-for-readers.jsonl` first.
#
# Options: `--from YYYY-MM-DD` (required), `--to YYYY-MM-DD` or `--days N` (default: `--to` is
# `--from`), `--projects K1,K2,…` (default INFRA,OSSV,BET,LINUX, the projects a Legion daemon
# runs), `--reasons all|none` (default all), `--readings <file>`, `--out <dir>` (default a fresh
# directory under TMPDIR, kept and printed), and `--github-api-url <url>` (default
# https://api.github.com).
# `collect` marks any UTC day that has not ended as unknown, so running early cannot pass.
#
# Run `bun install` at the checkout's root. Run the script where you run `dispatch` by hand,
# with `bun`, `gh` signed in, `jq`, and `tq` on PATH. The transcript store's README says how to
# install `tq`. The operator Dispatch helper applies the same-server rule for file credentials.
# The default file is
# `${XDG_CONFIG_HOME:-$HOME/.config}/legion/envoy.json`. The helper writes the bearer to a mode
# 0600 file in a private temporary directory. The script deletes it at exit.
# The count reads GitHub through `gh api` without extracting a GitHub credential. In the fleet,
# `gh` routes each read to the role App of the repository the path names. No
# write of any kind reaches Dispatch or GitHub.
#
# It exits 0 when the run read what it was asked for, 1 when `collect` or `resolve` failed, and 2
# with `UNKNOWN: <reason>` when it could read nothing to judge: no credential, no `tq`, no `bun`,
# or a usage error. An empty or failed read is never a pass.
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

private=$(mktemp -d "${TMPDIR:-/tmp}/forward-count.XXXXXXXX")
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

# GitHub is read through `gh api`, which the count runs itself when the run names no token file.
# A reader's own `gh auth token` is refused in a session of this fleet ("no agent process may use
# it"), and `gh` routes each call to the role App of the repository the path names, so this run
# reads GitHub as the fleet reads it and holds no GitHub credential of its own.
# The probe is a read, never `gh auth status`: a session of this fleet has no user login of its
# own, and `gh auth status` reports that failed login while `gh api` still reads GitHub through
# the role App.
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
