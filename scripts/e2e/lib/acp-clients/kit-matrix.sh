# shellcheck shell=bash

publish() {
  local tmp
  tmp=$(mktemp "$out/.$1.XXXXXX") && cat >"$tmp" && mv "$tmp" "$out/$1"
}

rescore_all() {
  local evidence
  shopt -s nullglob
  for evidence in "$out"/*/evidence.json; do
    kit_score "$evidence" >"${evidence%/*}/rows.json.new" && mv "${evidence%/*}/rows.json.new" "${evidence%/*}/rows.json" ||
      { echo "harness-acp-clients: scoring $evidence failed" >&2 && return 1; }
  done
  shopt -u nullglob
}

publish_matrix() {
  local rows metas
  shopt -s nullglob
  rows=("$out"/*/rows.json)
  metas=("$out"/*/client.json)
  shopt -u nullglob
  jq -s 'add // []' "${rows[@]}" </dev/null | publish matrix.json
  jq -s 'add // {}' "${metas[@]}" </dev/null | publish clients.json
  publish_ranking
  publish_table
}

publish_ranking() {
  jq --slurpfile meta "$out/clients.json" '
    ($meta[0]) as $m
    | (if any(.[]; .agent == "legion" or .agent == "legion-split") then ["legion", "legion-split"] else ["omp", "claude"] end) as $ranked
    | [group_by(.client)[] | .[0].client as $c | select($m[$c].kind == "tui")
       | map(select(.agent as $a | $ranked | index($a))) as $rs
       | {client: $c, client_version: $m[$c].version, licence: $m[$c].licence, released: $m[$c].released, ranked_on: $ranked,
          agents: ($rs | map(.agent) | unique),
          pass: ($rs | map(select(.result == "PASS" and (.item | ltrimstr("C") | tonumber) <= 11)) | length),
          pass_without_c10: ($rs | map(select(.result == "PASS" and .item != "C10" and (.item | ltrimstr("C") | tonumber) <= 11)) | length),
          c8_pass: ($rs | map(select(.item == "C8" and .result == "PASS")) | length),
          c5_steer: ($rs | map(select(.item == "C5" and .observed.class? == "steer")) | length),
          open_licence: (if $m[$c].licence == "Apache-2.0" or $m[$c].licence == "MIT" then 1 else 0 end)}]
    | sort_by([.pass, .c8_pass, .c5_steer, .open_licence, .released]) | reverse
    | to_entries | map({rank: (.key + 1)} + .value)' "$out/matrix.json" | publish ranking.json
}

publish_table() {
  jq -r '
    def cell: {"PASS": "PASS", "FAIL": "**FAIL**", "UNKNOWN": "UNKNOWN", "NA": "NA"}[.] // .;
    "# ACP client matrix", "",
    "| Client | Version | Agent | " + ([range(1; 19) | "C\(.)"] | join(" | ")) + " |",
    "| --- | --- | --- | " + ([range(1; 19) | "---"] | join(" | ")) + " |",
    (group_by([.client, .agent])[] | sort_by(.item | ltrimstr("C") | tonumber)
      | "| \(.[0].client) | \(.[0].client_version) | \(.[0].agent) | " + (map(.result | cell) | join(" | ")) + " |"),
    "", "## Observed", "",
    (sort_by(.client, .agent, (.item | ltrimstr("C") | tonumber))[]
      | "- \(.client) \(.agent) \(.item) \(.result): `\(.observed | tojson)`" + (if (.evidence | length) > 0 then " (\(.evidence | join(", ")))" else "" end))
  ' "$out/matrix.json" | publish matrix.md
}

expect_differences() {
  jq -rn --slurpfile want "$1" --slurpfile got "$out/matrix.json" '
    if ($want[0] | length) == 0 then "expectation file is empty" else
      $want[0][] as $w
      | [$got[0][] | select(.client == $w.client and .agent == $w.agent and .item == $w.item)] as $matches
      | ($matches[0] // {}) as $g
      | ($w | del(.evidence, .observed) | to_entries | all(.value == $g[.key])) as $same
      | ($w.observed // {} | to_entries | all(.value == $g.observed[.key])) as $observed
      | select(($matches | length) != 1 or ($same | not) or ($observed | not))
      | "\($w.client) \($w.agent) \($w.item): expected \($w | tojson), observed \($matches | tojson)"
    end'
}
