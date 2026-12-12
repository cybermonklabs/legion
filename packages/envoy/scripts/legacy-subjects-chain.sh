#!/usr/bin/env bash
# packages/envoy/scripts/legacy-subjects-chain.sh --issue <KEY> --final-release <YYYY-MM-DDTHH:MM:SSZ>
#   -- <legacy-subjects-gate.sh arguments>
#
# Takes one reading of legacy-subjects-gate.sh and keeps the chain of readings on the Dispatch
# issue <KEY>: every reading's timestamps, its complete output and its pair's verdict, and the clean
# interval they make, which the decision to refuse the old form reads (seven clean days after the
# final release of a producer that wrote it).
#
# The chain lives on the issue alone, so each run reads it back from there: the issue's list of
# files, the document legacy-subjects-chain.md, and each reading's output file. Reading <n> is two
# files: legacy-subjects-reading-<n>.json, the gate's record, and legacy-subjects-reading-<n>.txt,
# a header (the reading, its start and end times, the gate's exit status, the record it was given
# with --since and the arguments) and then the gate's output as it printed it. The newest reading
# is the highest number any file or the document's table names, so a reading whose files are all
# gone is still counted, missing. The new reading's record goes to a directory of its own
# (mktemp -d), and the gate runs once:
#
#   legacy-subjects-gate.sh --record <new> [--since <previous record>] <gate arguments>
#
# with --since the newest reading's record when that reading is complete (a first reading or an
# open one, its record on the issue), and as a first reading otherwise. The tool then uploads the
# record and the output file, reads the issue's list of files back, judges the chain
# (lib/legacy-subjects-chain-rules.jq) and writes legacy-subjects-chain.md again, naming the version
# it replaces.
#
# A pair's verdict is the gate's alone, read from its last line and its exit status: clean only
# where it printed GATE OPEN on --since the reading before. The gate's judge keeps its own bound
# on how far apart two readings may be (a listener durable's inactive_threshold) and prints UNKNOWN
# past it. A reading counted missing (its output file, or the record that file names, is not on
# the issue), an UNKNOWN pair, an old-form name (GATE SHUT) and a gate that answered no verdict
# each restart the clean interval, and the interval starts only at a reading at or after
# --final-release.
#
# It prints the gate's output as the gate prints it, a line naming the files it wrote, a line
# naming the clean interval, and the chain's verdict alone on the last line: SEVEN CLEAN DAYS
# (exit 0) when the interval holds seven days, NOT YET (exit 4) otherwise. NOT RECORDED (exit 3)
# says the chain could not be read whole, and then the gate did not run, or that the reading was
# not written whole. A usage error exits 2 and reads nothing. Dispatch's answers are read whole or
# not at all: under Claude Code or Codex the dispatch command cuts an output past 25,000
# characters, and a file read back cut is NOT RECORDED, so run this from a plain shell.
#
# It needs bash, jq, the dispatch command (signed in, with write access to the issue) and what the
# gate needs.
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "legacy-subjects-chain.sh: $1" >&2
  echo "usage: legacy-subjects-chain.sh --issue <KEY> --final-release <YYYY-MM-DDTHH:MM:SSZ> -- <gate arguments>" >&2
  echo "  <KEY> is the Dispatch issue that keeps the chain, such as ACME-12" >&2
  echo "  --final-release is when the last producer release that writes only the new form ran in production, in UTC" >&2
  echo "  <gate arguments> are legacy-subjects-gate.sh's own but --record and --since, which this tool gives it" >&2
  exit 2
}

issue=""
final_release=""
gate_args=()
separated=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --issue) [ "$#" -ge 2 ] || usage "--issue takes a value"; issue=$2; shift 2 ;;
    --final-release) [ "$#" -ge 2 ] || usage "--final-release takes a value"; final_release=$2; shift 2 ;;
    --) shift; gate_args=("$@"); separated=1; break ;;
    *) usage "unknown argument $1" ;;
  esac
done
for tool in dispatch jq; do
  command -v "$tool" >/dev/null 2>&1 || usage "$tool is required and is not on PATH"
done
[ -n "$issue" ] || usage "--issue <KEY> is required: the chain is kept on that issue"
[[ $issue =~ ^[A-Z][A-Z0-9_]*-[1-9][0-9]*$ ]] || usage "--issue $issue is not a Dispatch issue key such as ACME-12"
[ -n "$final_release" ] || usage "--final-release is required: the clean interval starts only at a reading at or after it"
if ! [[ $final_release =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
  ! jq -en --arg t "$final_release" '$t | fromdateiso8601 | todate == $t' >/dev/null 2>&1; then
  usage "--final-release $final_release is no RFC 3339 time in UTC, YYYY-MM-DDTHH:MM:SSZ"
fi
if [ "$separated" != 1 ] || [ "${#gate_args[@]}" = 0 ]; then
  usage "the gate's arguments follow --"
fi
for arg in "${gate_args[@]}"; do
  case "$arg" in
    --record | --since) usage "$arg is this tool's to give the gate: it names the reading's own record and the one before it" ;;
  esac
done

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here issue final_release
readonly gate="$here/legacy-subjects-gate.sh"
readonly chain_document=legacy-subjects-chain.md
work=$(mktemp -d)
readonly work
trap 'rm -rf "$work"' EXIT

first_line() {
  awk 'NF {print; exit}' "$@"
}

# not_recorded WHY ends the run: the chain was not read whole, or the reading not written whole.
not_recorded() {
  echo "NOT RECORDED: $1"
  exit 3
}

# ask NAME ARG... runs dispatch ARG..., keeping its answer in $work/NAME, and ends the run naming
# the answer's first line when it fails. The dispatch command prints its refusals on its standard
# output.
ask() {
  local name=$1
  shift
  dispatch "$@" >"$work/$name" 2>"$work/$name.err" ||
    not_recorded "dispatch $1 on $issue failed: $(first_line "$work/$name" "$work/$name.err")"
}

# files: the issue's files, each name to its slug, read from the Documents block of its read
# into $work/files.json; a block the answer does not close with its next section is no list.
files() {
  ask issue read --issue "$issue" --events 1
  awk '$0 == "Documents:" {listing = 1; next}
    listing && /^- / {print; next}
    listing {closed = ($0 == "Open asks:"); exit}
    END {exit !closed}' "$work/issue" >"$work/documents" ||
    not_recorded "the read of $issue lists no whole Documents block: $(first_line "$work/issue")"
  jq -R -n '[inputs | capture("^- (?<slug>[^ ]+) \\((?<name>.+), (?<kind>[a-z]+)\\)$") | {(.name): .slug}] | add // {}' \
    "$work/documents" >"$work/files.json"
}

# read_file NAME OUT writes the bytes of the issue's file NAME to OUT: what follows the header of
# its read, whose size it must be, so a read the dispatch command cut is never taken for the file.
read_file() {
  local header size blank
  ask file doc-read --issue "$issue" --artifact "$1"
  IFS= read -r header <"$work/file" || true
  [[ $header =~ ^File\ .*,\ version\ [0-9]+,\ ([0-9,]+)\ bytes\.$ ]] ||
    not_recorded "the read of $1 on $issue is no file's: $header"
  size=${BASH_REMATCH[1]//,/}
  blank=$(awk '$0 == "" {print NR; exit}' "$work/file")
  [ -n "$blank" ] || not_recorded "the read of $1 on $issue holds no file after its header"
  tail -n "+$((blank + 1))" "$work/file" >"$2"
  [ "$(($(wc -c <"$2")))" = "$size" ] ||
    not_recorded "the read of $1 on $issue holds $(($(wc -c <"$2"))) bytes of its $size: the dispatch command cut it (under Claude Code or Codex it cuts an output past 25,000 characters); run this from a plain shell"
}

# texts writes $work/texts.json: each output file under $work/outputs, by its reading's number.
texts() {
  local outputs=("$work"/outputs/*.txt)
  if [ -e "${outputs[0]}" ]; then
    jq -R -n 'reduce inputs as $line ({}; .[input_filename | capture("(?<n>[0-9]+)\\.txt$").n] += $line + "\n")' \
      "${outputs[@]}" >"$work/texts.json"
  else
    echo '{}' >"$work/texts.json"
  fi
}

# --- the chain as the issue holds it -------------------------------------------------------------
files
token=""
echo '[]' >"$work/listed.json"
if jq -e --arg d "$chain_document" 'has($d)' "$work/files.json" >/dev/null; then
  ask chain doc-read --issue "$issue" --artifact "$chain_document"
  token=$(awk '/^Document token: sha256:[0-9a-f]+$/ {print $3; exit}' "$work/chain")
  [ -n "$token" ] || not_recorded "the read of $chain_document on $issue names no document token"
  # The readings the document's table lists, read before the token line: what follows it is
  # Dispatch's, an open thread's text among it.
  awk '/^Document token: / {exit} /^\| [1-9][0-9]* \| / {print $2}' "$work/chain" | jq -s . >"$work/listed.json"
fi
newest=$(jq -r --slurpfile listed "$work/listed.json" '[keys[] | capture("^legacy-subjects-reading-(?<n>[1-9][0-9]*)\\.(json|txt)$") | .n | tonumber] + $listed[0] | max // 0' "$work/files.json")
readonly n=$((newest + 1))

mkdir "$work/outputs"
for k in $(jq -r 'keys[] | capture("^legacy-subjects-reading-(?<n>[1-9][0-9]*)\\.txt$").n' "$work/files.json"); do
  read_file "legacy-subjects-reading-$k.txt" "$work/outputs/$k.txt"
done
texts

# The gate's judge takes only a complete reading for its --since, so after any other the reading
# is a first reading.
since_name=$(jq -n -r -L "$here/lib" --argjson newest "$newest" --slurpfile files "$work/files.json" --slurpfile texts "$work/texts.json" '
  include "legacy-subjects-chain-rules";
  readings($newest; $files[0]; $texts[0]) | last // null
  | if . != null and complete then record_name(.number) else "" end')
since=()
if [ -n "$since_name" ]; then
  mkdir "$work/since"
  read_file "$since_name" "$work/since/$since_name"
  since=(--since "$work/since/$since_name")
fi

# --- the reading ---------------------------------------------------------------------------------
mkdir "$work/reading"
readonly record_name="legacy-subjects-reading-$n.json"
readonly output_name="legacy-subjects-reading-$n.txt"
readonly record="$work/reading/$record_name"
started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
set +e
"$gate" --record "$record" ${since[@]+"${since[@]}"} "${gate_args[@]}" 2>&1 | tee "$work/reading/output"
status=${PIPESTATUS[0]}
set -e
ended=$(date -u +%Y-%m-%dT%H:%M:%SZ)
recorded=none
[ ! -s "$record" ] || recorded=$record_name
printf -v quoted '%q ' "${gate_args[@]}"
{
  printf 'legacy-subjects-chain reading %s of %s\n' "$n" "$issue"
  printf 'started: %s\nended: %s\nexit: %s\nsince: %s\nrecord: %s\narguments: %s\n\n' \
    "$started" "$ended" "$status" "${since_name:-none}" "$recorded" "${quoted% }"
  cat "$work/reading/output"
  # A file read back ends with a line feed whether or not it was stored with one.
  [ -z "$(tail -c 1 "$work/reading/output")" ] || echo
} >"$work/outputs/$n.txt"

if [ "$recorded" != none ]; then
  ask upload-record artifact --issue "$issue" --name "$record_name" --path "$record"
fi
ask upload-output artifact --issue "$issue" --name "$output_name" --path "$work/outputs/$n.txt"
texts
echo "CHAIN: reading $n is on $issue: $([ "$recorded" = none ] || echo "$record_name, ")$output_name"

# --- the chain, read back ------------------------------------------------------------------------
files
jq -n -L "$here/lib" --arg issue "$issue" --arg release "$final_release" --argjson newest "$n" \
  --slurpfile files "$work/files.json" --slurpfile texts "$work/texts.json" '
  include "legacy-subjects-chain-rules";
  chain($issue; $release; $newest; $files[0]; $texts[0])' >"$work/chain.json"
jq -j .markdown "$work/chain.json" >"$work/$chain_document"
if [ -n "$token" ]; then
  ask upload-chain artifact --issue "$issue" --name "$chain_document" --content-file "$work/$chain_document" \
    --force --precondition-json "{\"document\":\"$token\"}"
else
  ask upload-chain artifact --issue "$issue" --name "$chain_document" --content-file "$work/$chain_document"
fi
echo "CHAIN: $chain_document on $issue: $(jq -r '.markdown | split("\n")[] | select(startswith("- Clean interval: ")) | ltrimstr("- ")' "$work/chain.json")"
jq -r .line "$work/chain.json"
if jq -e .seven "$work/chain.json" >/dev/null; then exit 0; fi
exit 4
