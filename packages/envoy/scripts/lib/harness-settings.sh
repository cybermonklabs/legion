# shellcheck shell=bash
# Read just the four values written by standalone-harness.sh. Never evaluate a rig export.
harness_read_settings() {
  local lines
  lines=$(jq -er '
    [.DISPATCH_HARNESS_URL, .DISPATCH_HARNESS_TOKEN_FILE, .DISPATCH_HARNESS_READER_DSN_FILE, .DISPATCH_MCP_URL]
    | if all(.[]; type == "string" and length > 0 and (test("[\\r\\n]") | not)) then .[] else error("incomplete harness settings") end
  ' "$1") || return 1
  mapfile -t harness_values <<<"$lines"
  [[ ${#harness_values[@]} == 4 && ${harness_values[0]} =~ ^tcp://127\.0\.0\.1:[1-9][0-9]*$ &&
    ${harness_values[3]} =~ ^http://127\.0\.0\.1:[1-9][0-9]*/api/v2/mcp$ &&
    -r ${harness_values[1]} && -r ${harness_values[2]} ]] || return 1
  # shellcheck disable=SC2034 # this array belongs to the caller
  harness_settings=(DISPATCH_HARNESS_URL="${harness_values[0]}" DISPATCH_HARNESS_TOKEN_FILE="${harness_values[1]}"
    DISPATCH_HARNESS_READER_DSN_FILE="${harness_values[2]}" DISPATCH_MCP_URL="${harness_values[3]}")
}
