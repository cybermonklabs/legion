#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2086,SC2329
set -euo pipefail

scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/dispatch-export-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

mkdir "$work/bin" "$work/tmp"
printf 'export-token\n' >"$work/token"
export TMPDIR="$work/tmp" PATH="$work/bin:$PATH"
export DISPATCH_URL=http://dispatch.test/ DISPATCH_TOKEN_FILE="$work/token"
export SERVER="$work/server.json" ANSWER="$work/answer.jq"

cat >"$ANSWER" <<'JQ'
($target | split("?")) as [$path, $search]
| (($search // "") | split("&") | map(split("=") | {key: .[0], value: .[1]}) | from_entries) as $query
| ($query.limit // "50" | tonumber) as $limit
| ($query.offset // "0" | tonumber) as $offset
| $server[0] as {$lists, $later, $totals, $items}
| if $lists[$path] and $limit > 200 then 400, {code: "INVALID_QUERY"}
  elif $lists[$path] then
    ((if $offset > 0 then $later[$path] else null end) // $lists[$path]
     | map(select($query.project == null or .project == $query.project))
     | map(select($query.after == null or .seq > ($query.after | tonumber)))
     | map(select($query.before == null or .seq < ($query.before | tonumber)))
     | if $query.before != null and $query.sort != "seq" then reverse else . end) as $rows
    | 200, {items: $rows[$offset:$offset + $limit], total: ($totals[$path] // ($rows | length)), $limit, $offset}
  elif $items[$path] then 200, $items[$path]
  else 404, {code: "NOT_FOUND"} end
JQ
cat >"$work/bin/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
target=${*: -1}
while (($# > 1)); do
  case $1 in
    -D) headers=$2 ;;
    -o) body=$2 ;;
  esac
  shift
done
printf 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n\r\n' >"$headers"
jq -n -r --arg target "${target#http://dispatch.test}" --slurpfile server "$SERVER" -f "$ANSWER" | {
  read -r status
  cat >"$body"
  printf '%s' "$status"
}
SH
chmod +x "$work/bin/curl"

jq -n '
  def at($minute): 1767225600 + 60 * $minute | todate;
  def note($seq): {$seq, type: "comment.created", created_at: at(300 + $seq), payload: {}};
  def issue($project; $number): {key: "\($project)-\($number)", $project, number: $number};
  {
    lists: {
      "/api/v2/issues": ([range(1; 3) | issue("EX"; .)] + [range(1; 451) | issue("BIG"; .)]),
      "/api/v2/projects": ([range(100; 300) | {key: "A\(.)"}] + [{key: "EX"}]),
      "/api/v2/artifacts/spec-1/versions": [range(1; 204) | {number: ., created_at: at(.)}],
      "/api/v2/issues/EX-1/events": [{seq: 1, type: "issue.created", created_at: at(0), payload: {title: "First", status: "triage"}}],
      "/api/v2/issues/EX-2/events": ([{seq: 1, type: "issue.created", created_at: at(300), payload: {title: "Second", status: "triage"}}]
        + [range(2; 205) | note(.)]
        + [{seq: 205, type: "issue.updated", created_at: at(505), payload: {title: "Second, renamed", status: "triage", changed: ["title"]}},
           {seq: 206, type: "issue.updated", created_at: at(900), payload: {title: "Renamed after the read", status: "done", changed: ["title"]}}]),
      "/api/v2/issues/EX-2/messages": ([range(1; 205) | {id: "m\(.)", body: "note", created_at: at(300 + .), deleted_at: null, replies: []}]
        + [{id: "m205", body: "Duplicate of EX-1", created_at: at(600), deleted_at: null,
            replies: [{id: "r1", body: "Folded into EX-3", created_at: at(601), deleted_at: null}]}])
    },
    later: {}, totals: {},
    items: ({
      "/api/v2/issues/EX-1": {key: "EX-1", project: "EX", title: "First", status: "triage", parent: null, last_seq: 1,
        created_at: at(0), updated_at: at(203), closed_at: null, primary_artifact_id: "spec-1", artifacts: [{id: "spec-1"}, {id: "notes"}]},
      "/api/v2/issues/EX-2": {key: "EX-2", project: "EX", title: "Second, renamed", status: "done", parent: null, last_seq: 205,
        created_at: at(300), updated_at: at(700), closed_at: at(700), primary_artifact_id: null, artifacts: []}
    } + ([range(1; 204) | {key: "/api/v2/artifacts/spec-1/versions/\(.)", value: {number: ., markdown: "text \(.)"}}] | from_entries))
  }' >"$work/whole.json"

failed=0
expect() {
  if [[ $2 == "$3" ]]; then
    printf 'PASS: %s\n' "$1"
  else
    printf 'FAIL: %s: got %q, want %q\n' "$1" "$2" "$3" >&2
    sed 's/^/  stderr: /' "$work/stderr" >&2
    failed=1
  fi
}
server() { jq "$@" "$work/whole.json" >"$SERVER"; }
run() {
  status=0
  rm -f "$work/out"
  "$@" >"$work/stdout" 2>"$work/stderr" || status=$?
}
rows() { [[ ! -e $work/out ]] || jq -c "$1" "$work/out"; }
issue_keys() {
  bash -c 'set -euo pipefail; . "$1"; dispatch_export_open keys; list_issue_keys "$2" "$3"' _ \
    "$scripts/lib/dispatch-export.sh" "$1" "$work/out"
}
recall() { bash "$scripts/related-recall.sh" EX "$work/out"; }
replay() { bash "$scripts/near-copy-replay.sh" EX "$work/out" --from 2026-01-01T03:22:30Z --to 2026-01-02T00:00:00Z; }

server .
run issue_keys BIG
expect 'issue list of three pages: read whole, in its order' "$status $(cksum <"$work/out")" "0 $(seq -f 'BIG-%.0f' 450 | cksum)"
run recall
expect 'related-recall: exits 0' "$status" 0
expect 'related-recall: the pair its closing message names, past page one of messages and projects' \
  "$(rows 'select(.record == "pair") | [.closed, .survivor, .wording, .direction]')" '["EX-2","EX-1","duplicate of","forward"]'
expect 'related-recall: the spec version of the filing, past page one' \
  "$(rows 'select(.record == "issue" and .key == "EX-1") | [.spec, .spec_versions[].markdown]')" '["text 203","text 203"]'
expect 'related-recall: a rename past page one, and none after the issue was read' \
  "$(rows 'select(.record == "issue" and .key == "EX-2") | [.title_versions[].title]')" '["Second","Second, renamed"]'
run replay
expect 'near-copy-replay: exits 0' "$status" 0
expect 'near-copy-replay: the versions of the window' \
  "$(rows 'select(.record == "issue" and .key == "EX-1") | [.spec_versions[].number]')" '[1,202,203]'
expect 'near-copy-replay: a rename past page one, and none after the issue was read' \
  "$(rows 'select(.record == "issue" and .key == "EX-2") | [.title_history[].title]')" '["Second","Second, renamed"]'

refuses() {
  local list=$1 what=$2
  shift 2
  run "$@"
  expect "$what: stops" "$([[ $status != 0 ]] && echo yes)" yes
  expect "$what: names the list" "$(grep -cF "GET $list" "$work/stderr")" 1
  expect "$what: writes no export" "$([[ -e $work/out ]] && echo written)" ''
}
while read -r list path reader; do
  server --arg path "$path" '.totals[$path] = (.lists[$path] | length) + 1'
  refuses "$list" "$reader, $list ends short of its total" $reader
done <<'EOF'
/issues?project=BIG /api/v2/issues issue_keys BIG
/projects /api/v2/projects recall
/artifacts/spec-1/versions /api/v2/artifacts/spec-1/versions recall
/issues/EX-2/messages /api/v2/issues/EX-2/messages recall
/issues/EX-2/events /api/v2/issues/EX-2/events recall
/issues/EX-2/events /api/v2/issues/EX-2/events replay
EOF
server '.later["/api/v2/issues"] = (.lists["/api/v2/issues"] | [.[202]] + .)'
refuses '/issues?project=BIG' 'issue list that grows between its pages' issue_keys BIG
server '.later["/api/v2/issues"] = (.lists["/api/v2/issues"] | [.[202]] + .[:202] + .[203:])'
refuses '/issues?project=BIG' 'issue list whose order changes between its pages' issue_keys BIG
server '.later["/api/v2/issues"] = (.lists["/api/v2/issues"] | map(select(.key != "BIG-1")) + [{key: "BIG-451", project: "BIG", number: 451}])'
refuses '/issues?project=BIG' 'issue list that loses a row and gains another between its pages' issue_keys BIG
exit "$failed"
