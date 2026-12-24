# shellcheck shell=sh
set -u

work=$(mktemp -d "${WORK_DIR:-/tmp}/census.XXXXXX")
trap 'rm -rf "$work"' EXIT

emit() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$(base64 -w 0 <"$work/out")" "$(base64 -w 0 <"$work/err")"
}

offset=0
limit=1024
pages=0
while [ "$pages" -lt 16 ]; do
  pages=$((pages + 1))
  nats req --raw --replies=0 --timeout=10s --reply-timeout=2s \
    --nkey "${CENSUS_NKEY:-}" --connection-name "${CENSUS_NAME:-}" --inbox-prefix "${CENSUS_INBOX_PREFIX:-}" \
    "\$SYS.REQ.SERVER.PING.CONNZ" "{\"offset\":$offset,\"limit\":$limit,\"auth\":true}" >"$work/census" 2>"$work/err"
  status=$?
  jq -c -R 'select(length > 0) | (fromjson? // "no JSON") | if type == "object"
    then {server: {name: .server.name, id: .server.id}, error,
          data: {total: .data.total, offset: .data.offset, limit: .data.limit,
            connections: [.data.connections[]? | {cid, name, account, lang, version, authorized_user}]}}
    else "no JSON" end' "$work/census" >"$work/out" 2>/dev/null || : >"$work/out"
  emit census "$offset" "$status"
  more=$(jq -s '[.[] | objects | select((.data.offset // 0) + (.data.connections | length) < (.data.total // 0))] | length' "$work/out" 2>/dev/null)
  [ "${more:-0}" -gt 0 ] || break
  offset=$((offset + limit - 1))
done

printf 'end\t-\t0\t\t\n'
