#!/usr/bin/env bash
set -euo pipefail

usage() {
  [ -z "${1:-}" ] || echo "listener-floor-census-judge.sh: $1" >&2
  echo "usage: listener-floor-census-judge.sh --mode <pre|post> --floor-commit <40-hex-commit> --repo <git-dir> <census-record.json>" >&2
  exit 2
}

mode=""
floor_commit=""
repo=""
record=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --mode) [ "$#" -ge 2 ] || usage "--mode takes pre or post"; mode=$2; shift 2 ;;
    --floor-commit) [ "$#" -ge 2 ] || usage "--floor-commit takes a 40-hex commit id"; floor_commit=$2; shift 2 ;;
    --repo) [ "$#" -ge 2 ] || usage "--repo takes a git repository path"; repo=$2; shift 2 ;;
    -h | --help) usage ;;
    -*) usage "unknown option $1" ;;
    *)
      [ -z "$record" ] || usage "expected one census record file, got extra argument $1"
      record=$1
      shift
      ;;
  esac
done

case "$mode" in
  pre | post) ;;
  *) usage "--mode must be pre or post" ;;
esac
[[ $floor_commit =~ ^[0-9a-f]{40}$ ]] || usage "--floor-commit $floor_commit is not a 40-hex lowercase commit id"
[ -n "$repo" ] || usage "--repo <git-dir> is required"
[ -d "$repo" ] || usage "--repo $repo is not a directory"
[ -n "$record" ] || usage "census record file is required"
[ -f "$record" ] && [ -r "$record" ] || usage "cannot read census record $record"

for tool in jq git; do
  command -v "$tool" >/dev/null 2>&1 || usage "$tool is required and is not on PATH"
done

git_clean() {
  env \
    -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE -u GIT_OBJECT_DIRECTORY \
    -u GIT_ALTERNATE_OBJECT_DIRECTORIES -u GIT_COMMON_DIR -u GIT_NAMESPACE \
    -u GIT_CONFIG_PARAMETERS -u GIT_CONFIG_COUNT \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ALLOW_PROTOCOL=file \
    git --no-replace-objects "$@"
}

git_clean -C "$repo" rev-parse --git-dir >/dev/null 2>&1 || usage "--repo $repo is not a git repository"
[ "$(git_clean -C "$repo" cat-file -t "${floor_commit}^{commit}" 2>/dev/null || true)" = commit ] ||
  usage "--floor-commit $floor_commit is not a commit in $repo"

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly judge_jq="$here/lib/listener-floor-census-judge.jq"

if ! jq -e -s 'length == 1 and (.[0] | type) == "object"' "$record" >/dev/null 2>&1; then
  echo "HOLD: record is not one JSON object"
  exit 1
fi

builds_json='{}'
mapfile -t callout_builds < <(
  jq -r '
    def has_unreadable_chars: test("[[:cntrl:]]") or contains("\ufffd");
    def legion_build:
      if type != "string" or has_unreadable_chars then null
      else split(" ") as $w
        | (if ($w | length) > 1 and $w[-1] == "privacy-required" then $w[-2] else $w[-1] // "" end) as $t
        | if ($t | test("^legion@[0-9a-f]{40}$")) then $t else null end
      end;
    [
      .census.lines[]?
      | select(type == "object" and .leg == "census" and (.out | type) == "string")
      | .out | split("\n")[] | select(length > 0) | try fromjson catch empty
      | select(type == "object" and (.data | type) == "object" and (.data.connections | type) == "array")
      | .data.connections[]
      | select(type == "object"
          and ((.authorized_user | type) != "string" or (.authorized_user | test("^(listener|webhook-listener|edge-listener)/") | not))
          and (.name | type) == "string"
          and (.name | test("^envoy-broker-callout($|[[:space:][:cntrl:]])")))
      | .name | legion_build | strings
    ] | unique[]' "$record" 2>/dev/null || true
)

if [ "${#callout_builds[@]}" -gt 0 ]; then
  entries=()
  for token in "${callout_builds[@]}"; do
    sha=${token#legion@}
    if [ "$(git_clean -C "$repo" cat-file -t "${sha}^{commit}" 2>/dev/null || true)" != commit ]; then
      relation=missing
      detail="is no commit of the repository"
    elif [ "$sha" = "$floor_commit" ]; then
      relation=equal
      detail="is the floor commit"
    elif git_clean -C "$repo" merge-base --is-ancestor "$floor_commit" "$sha" 2>/dev/null; then
      relation=above
      detail="is above the floor commit"
    elif git_clean -C "$repo" merge-base --is-ancestor "$sha" "$floor_commit" 2>/dev/null; then
      relation=below
      detail="is below the floor commit"
    else
      relation=unrelated
      detail="is neither an ancestor nor a descendant of the floor commit"
    fi
    entries+=("$(jq -cn --arg k "$token" --arg r "$relation" --arg d "$detail" '{key: $k, value: {relation: $r, detail: $d}}')")
  done
  builds_json=$(printf '%s\n' "${entries[@]}" | jq -cs 'from_entries')
fi

judgement=$(jq -L "$here/lib" \
  --arg mode "$mode" \
  --arg floor_commit "$floor_commit" \
  --argjson builds "$builds_json" \
  -f "$judge_jq" "$record")

jq -r '.lines[]' <<<"$judgement"
[ "$(jq -r '.verdict' <<<"$judgement")" = pass ]
