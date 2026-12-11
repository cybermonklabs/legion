# shellcheck shell=bash
# A stopped container must carry the setting as a whole element of its Docker command.
pg_container_compression_off() {
  local command pattern='(^|\[|,)[[:space:]]*"pg_textsearch\.compress_segments=off"[[:space:]]*(,|\]|$)'
  command="$(docker container inspect -f '{{json .Config.Cmd}}' "$1")" || return 1
  [[ "$command" =~ $pattern ]]
}
