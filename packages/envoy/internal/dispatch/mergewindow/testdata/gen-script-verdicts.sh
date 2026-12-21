#!/usr/bin/env bash
# Writes script_verdicts.json: the answer of CI's former priority check,
# .github/scripts/priority-conflicts.sh, for each method case of origin.sh against each queued
# priority head, read from the script's own output, in the shape the lint job's Biome formatter
# keeps. CI no longer runs that check, so the script and the gh-read.sh it sources are read from
# `commit`, a commit of main that holds them.
#
# Run from anywhere in a clone that holds `commit`, after `bun install`: it formats its output with
# the Biome that bun.lock pins.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
commit=0ba29150f1a6c816d40dc334862d9d62fc20564a
biome="$root/node_modules/.bin/biome"
if [ ! -x "$biome" ]; then
  echo "gen-script-verdicts: $biome is missing, so this script cannot format its output with the Biome bun.lock pins; run bun install first" >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/temp" "$work/script"
script="$work/script/priority-conflicts.sh"
for file in priority-conflicts.sh gh-read.sh; do
  git -C "$root" show "$commit:.github/scripts/$file" > "$work/script/$file"
done
# The fixture itself is shared with NewOrigin; no verdict logic is shared.
bash "$here/origin.sh" "$work" > "$work/commits"
declare -A sha
while read -r name value; do sha[$name]=$value; done < "$work/commits"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
[ "$1 $2 $3" = 'api graphql --input' ] || exit 2
cat "$SCRIPT_VERDICT_PAGE"
GH
chmod +x "$work/bin/gh"
printf '{"pull_request":{"number":20,"base":{"ref":"main"}}}' > "$work/event.json"
about="priority-conflicts.sh at $commit; bash packages/envoy/internal/dispatch/mergewindow/testdata/gen-script-verdicts.sh"
cases=(m_conflict m_new m_far m_apart m_inside m_moved m_shared m_rename m_samename m_shortedit m_shortsame m_shortinside m_literal m_binedit m_binary m_binsame m_file m_dep)
protected=(p11 p12 p14 p15 p16 p17 p18 p19 p40 p41 p50 p60)
for case in "${cases[@]}"; do
  for p in "${protected[@]}"; do
    jq -n --arg head "${sha[$p]}" --argjson number "${p#p}" '{data:{repository:{pullRequests:{pageInfo:{hasNextPage:false,endCursor:null},nodes:[{number:$number,title:"fixture",headRefOid:$head,isInMergeQueue:true}]}}}}' > "$work/page.json"
    status=0
    env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE PATH="$work/bin:$PATH" \
      SCRIPT_VERDICT_PAGE="$work/page.json" GH_TOKEN=fixture GH_RETRY_SECONDS=0 \
      GITHUB_REPOSITORY=o/r GITHUB_SERVER_URL="file://$work/server" RUNNER_TEMP="$work/temp" \
      GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH="$work/event.json" GITHUB_SHA="${sha[$case]}" \
      GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=1 \
      GIT_CONFIG_KEY_0=protocol.file.allow GIT_CONFIG_VALUE_0=always \
      bash "$script" > "$work/out" 2> "$work/err" || status=$?
    verdict=clean
    files='[]'
    if [ "$status" -eq 1 ]; then
      verdict=conflict
      # Parse only the script's conflict diagnostic, never turn a read failure into a verdict.
      files=$(jq -eRsc 'capture("::error::pull request #20 conflicts with priority pull request #[0-9]+ \\(fixture\\) in (?<files>[^\\n]+)\\. A priority pull request merges first:").files | split(", ") | sort' "$work/err") || { cat "$work/err" >&2; exit 1; }
    elif [ "$status" -ne 0 ]; then
      cat "$work/err" >&2
      exit "$status"
    fi
    jq -nc --arg case "$case" --arg protected "$p" --arg verdict "$verdict" --argjson files "$files" --arg about "$about" '{case:$case,protected:$protected,verdict:$verdict,files:$files,about:$about}' >> "$work/rows"
    rm -rf "$work/temp"/*
  done
done
jq -s 'if length == 216 then . else error("expected 216 script verdicts") end' "$work/rows" > "$here/script_verdicts.json"
# The lint job's `biome check .` refuses any other shape (.github/scripts/check-biome-tree.sh).
(cd "$root" && "$biome" format --write --colors=off "$here/script_verdicts.json" > /dev/null)
echo 'Captured 216 script verdicts.'
