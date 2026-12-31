# shellcheck shell=bash

# shellcheck disable=SC2034 # each caller uses the one its rig prints
DEV_STACK_BANNER=("dev-stack: ready." "  Press Ctrl-C to stop every process and drop both databases.")
# shellcheck disable=SC2034
DEV_BROKER_BANNER=("dev-broker: ready." "  drives both through dispatch api, as its header says.")
# shellcheck disable=SC2034
DEV_AIRLOCK_BANNER=("dev-airlock: ready." "  airlock's stack and the one to export.")

rig_banner_block() {
  _rig_banner_first="$2" _rig_banner_last="$3" awk '
    $0 == ENVIRON["_rig_banner_first"] { firsts++; if (!whole) { inside = 1; block = "" } }
    inside { block = block $0 "\n" }
    inside && $0 == ENVIRON["_rig_banner_last"] { whole = 1; inside = 0 }
    END { if (firsts > 1) exit 3; if (whole) printf "%s", block }
  ' "$1" 2>/dev/null || [ "$?" -ne 3 ] || return 3
}

rig_banner_lines() {
  rig_banner_block "$@" && return 0
  echo "rig-banner: $1 holds the line '$2' more than once, and no rig prints its banner twice, so no banner of it is read" >&2
  return 3
}

rig_banner_complete() {
  local _rig_banner_block
  _rig_banner_block="$(rig_banner_block "$@")" || return 0
  [ -n "$_rig_banner_block" ]
}

rig_banner_exports() {
  local _rig_banner_lines
  _rig_banner_lines="$(rig_banner_lines "$@")" || return
  [ -n "$_rig_banner_lines" ] || return 0
  printf '%s\n' "$_rig_banner_lines" | sed -n 's/^\(  export [A-Z][A-Z_0-9]*=.*\)$/\1/p'
}

_rig_banner_decode() {
  local _rig_banner_log="$1" _rig_banner_name="$2" _rig_banner_word="$3" _rig_banner_suffix="" _rig_banner_inner _rig_banner_stripped
  if [ "$_rig_banner_name" = PATH ] && [ "${_rig_banner_word%':$PATH'}" != "$_rig_banner_word" ]; then
    _rig_banner_word="${_rig_banner_word%':$PATH'}"
    _rig_banner_suffix=":$PATH"
  fi
  if [ "${#_rig_banner_word}" -ge 2 ] && [ "${_rig_banner_word#\'}" != "$_rig_banner_word" ] && [ "${_rig_banner_word%\'}" != "$_rig_banner_word" ]; then
    _rig_banner_inner="${_rig_banner_word#\'}"
    _rig_banner_inner="${_rig_banner_inner%\'}"
    if [ "${_rig_banner_inner#*\'}" = "$_rig_banner_inner" ]; then
      _rig_banner_banner_value="${_rig_banner_inner}${_rig_banner_suffix}"
      return 0
    fi
  elif [ "${#_rig_banner_word}" -ge 2 ] && [ "${_rig_banner_word#\"}" != "$_rig_banner_word" ] && [ "${_rig_banner_word%\"}" != "$_rig_banner_word" ]; then
    _rig_banner_inner="${_rig_banner_word#\"}"
    _rig_banner_inner="${_rig_banner_inner%\"}"
    case "$_rig_banner_inner" in
      *'"'* | *'$'* | *'`'* | *'\'*) ;;
      *)
        _rig_banner_banner_value="${_rig_banner_inner}${_rig_banner_suffix}"
        return 0
        ;;
    esac
  fi
  _rig_banner_stripped="${_rig_banner_word//\\?/x}"
  case "$_rig_banner_stripped" in
    '~'* | *':~'* | *' '* | *$'\t'* | *"'"* | *'"'* | *'$'* | *'`'* | *';'* | *'&'* | *'|'* | *'<'* | *'>'* | *'('* | *')'* | *'\'*)
      echo "rig-banner: $_rig_banner_log: $_rig_banner_name was left out: its value is not a plain, quoted, or printf %q word" >&2
      return 1
      ;;
  esac
  # shellcheck disable=SC2162 # read without -r undoes the backslash escapes printf %q wrote
  IFS= read _rig_banner_banner_value <<<"$_rig_banner_word"
  _rig_banner_banner_value="${_rig_banner_banner_value}${_rig_banner_suffix}"
}

rig_banner_value() {
  local _rig_banner_exports _rig_banner_banner_line _rig_banner_banner_name _rig_banner_banner_value
  _rig_banner_exports="$(rig_banner_exports "$1" "$2" "$3")" || return
  while IFS= read -r _rig_banner_banner_line; do
    [ -n "$_rig_banner_banner_line" ] || continue
    _rig_banner_banner_name="${_rig_banner_banner_line#  export }"
    _rig_banner_banner_name="${_rig_banner_banner_name%%=*}"
    [ "$_rig_banner_banner_name" = "$4" ] || continue
    if _rig_banner_decode "$1" "$_rig_banner_banner_name" "${_rig_banner_banner_line#*=}"; then
      printf '%s' "$_rig_banner_banner_value"
    fi
    return 0
  done <<<"$_rig_banner_exports"
}

rig_banner_read() {
  local _rig_banner_exports _rig_banner_banner_line _rig_banner_banner_name _rig_banner_banner_value
  _rig_banner_exports="$(rig_banner_exports "$@")" || return
  while IFS= read -r _rig_banner_banner_line; do
    [ -n "$_rig_banner_banner_line" ] || continue
    _rig_banner_banner_name="${_rig_banner_banner_line#  export }"
    _rig_banner_banner_name="${_rig_banner_banner_name%%=*}"
    if [ "$_rig_banner_banner_name" = PATH ] && [ -n "${RIG_BANNER_SKIP_PATH:-}" ]; then
      continue
    fi
    _rig_banner_decode "$1" "$_rig_banner_banner_name" "${_rig_banner_banner_line#*=}" || continue
    case $_rig_banner_banner_name in
      [A-Z]*)
        printf -v "$_rig_banner_banner_name" '%s' "$_rig_banner_banner_value"
        [ -z "${RIG_BANNER_EXPORT:-}" ] || export "${_rig_banner_banner_name?}"
        ;;
    esac
  done <<<"$_rig_banner_exports"
}

rig_banner_export() {
  RIG_BANNER_EXPORT=1 rig_banner_read "$@"
}

# rig_banner_brokers LOG reads the broker lines dev-airlock.sh wrote to LOG. It writes them again
# after a roll, so the last line of each broker is the one that counts.
# shellcheck disable=SC2034 # each array is the caller's to read
rig_banner_brokers() {
  local _rig_banner_lines
  _rig_banner_lines="$(awk '/^  broker [0-9]+: *api / { n = $2 + 0; line[n] = $0; if (n > last) last = n } END { for (n = 1; n <= last; n++) print line[n] }' "$1")"
  mapfile -t BROKER_API_ADDRS < <(sed -n 's/^  broker [0-9]*: *api \([^,]*\),.*/\1/p' <<<"$_rig_banner_lines")
  mapfile -t BROKER_PROXY_ADDRS < <(sed -n 's/^  broker [0-9]*:.*proxy \([^,]*\),.*/\1/p' <<<"$_rig_banner_lines")
  mapfile -t BROKER_PIDS < <(sed -n 's/^  broker [0-9]*:.*pid \([0-9]*\),.*/\1/p' <<<"$_rig_banner_lines")
  mapfile -t BROKER_LOGS < <(sed -n 's/^  broker [0-9]*:.*, pid [0-9]*, log \(.*\)$/\1/p' <<<"$_rig_banner_lines")
}
