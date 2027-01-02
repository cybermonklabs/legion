# shellcheck shell=bash

legion_model_selectors() {
  awk -v q="'" '
    function emit(s, f) {
      gsub(/^[ \t]+|[ \t]+$/, "", s)
      f = substr(s, 1, 1)
      if (length(s) >= 2 && (f == "\"" || f == q) && substr(s, length(s), 1) == f) s = substr(s, 2, length(s) - 2)
      if (s != "") print s
    }
    FNR == 1 { front = ($0 == "---"); key = ""; next }
    !front { next }
    $0 == "---" { front = 0; next }
    key != "" && /^[ \t]+-[ \t]*/ { item = $0; sub(/^[ \t]+-[ \t]*/, "", item); sub(/(^|[ \t]+)#.*$/, "", item); emit(item); next }
    /^[^ \t#][^:]*:/ {
      name = $0
      sub(/:.*/, "", name)
      key = (name == "model" || name == "fallback_models") ? name : ""
      if (key == "") next
      value = $0
      sub(/^[^:]*:[ \t]*/, "", value)
      sub(/(^|[ \t]+)#.*$/, "", value)
      if (value ~ /^\[/) { sub(/^\[/, "", value); sub(/\][ \t]*$/, "", value) }
      n = split(value, parts, ",")
      for (i = 1; i <= n; i++) emit(parts[i])
      next
    }
  ' "$@"
}

legion_models_table() {
  local url=$1 token=$2
  shift 2
  legion_model_selectors "$@" | jq -nR --arg url "$url" --arg token "$token" '
    def bare: if test(":(off|minimal|low|medium|high|xhigh|max)$") then sub(":[a-z]+$"; "") else . end;
    [inputs | bare] as $sel
    | {api: "anthropic-messages", base_url: $url, token_file: $token, account: "kit", api_version: "2023-06-01"} as $p
    | ([$sel[] | select(test("^[^/@ ]+/[^ ]+$")) | split("/")[0]] + ["mock"] | unique) as $providers
    | ([$sel[] | select(test("^@[^/@ ]+$")) | ltrimstr("@")] + [$sel[] | select(test("^[^/@ ]+$"))] + ["default"] | unique) as $roles
    | {providers: ($providers | map({key: ., value: $p}) | from_entries),
       roles: ($roles | map({key: ., value: ["mock/mock-model"]}) | from_entries)}'
}
