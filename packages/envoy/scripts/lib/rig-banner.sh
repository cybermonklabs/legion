# shellcheck shell=bash
# packages/envoy/scripts/lib/rig-banner.sh
#
# The readers of a local rig's banner. dev-stack.sh, dev-broker.sh and dev-airlock.sh each print one
# block once they are up, from its first line to its last, and print it once. The log
# a caller keeps holds other text around that block: the build, the processes' own output, and in
# dev-airlock.sh's log dev-broker.sh's whole log. A line there that looks like an export is no
# export of the banner's, and a process that prints `  export X=$(...)` runs nothing. So each
# reader takes the lines of the banner's own block alone, and only once its last line is written,
# however many writes the block took.
# A log that holds the banner's first line more than once holds a block that is not the rig's, and
# nothing tells the two apart, so such a log is refused: each reader says so, by name, on standard
# error, reads nothing and returns 3. A rig prints each value as a plain word, a single- or
# double-quoted word, or through printf %q. Each export line is decoded without eval: `''` and a
# single-quoted word with no inner `'`, or a double-quoted word with no inner `"`, `$`, backtick or
# `\`, take the text inside their quotes; an empty, plain or printf %q word is decoded with `read`
# without `-r` after refusing any unescaped shell special character or tilde expansion; on PATH
# lines, a trailing `:$PATH` appends the caller's current PATH. Any other line (such as `$'...'`,
# a command substitution, or dev-stack.sh's `<this process's own session name>` placeholder) is
# left out and named on standard error by its variable name alone, never by its value.
#
# What this does not close: a process that prints a whole fake block, the banner's exact first
# line, its exports and the banner's exact last line, before the rig prints its own banner. A reader
# that reads between the fake block's last line and the real banner's first sees one whole block,
# the fake one, and reads it; once the real banner is written, the log holds the first line twice
# and is refused.

# Each rig's banner: its first line and its last, each a whole line of the log.
# shellcheck disable=SC2034 # each caller uses the one its rig prints
DEV_STACK_BANNER=("dev-stack: ready." "  Press Ctrl-C to stop every process and drop both databases.")
# shellcheck disable=SC2034
DEV_BROKER_BANNER=("dev-broker: ready." "  drives both through dispatch api, as its header says.")
# shellcheck disable=SC2034
DEV_AIRLOCK_BANNER=("dev-airlock: ready." "  airlock's stack and the one to export.")

# rig_banner_block <log> <first> <last> prints the lines of the block in <log> that runs from the
# line that is <first> to the next line that is <last>, and nothing while that block is not whole.
# It returns 3, printing nothing, when <log> holds <first> on more than one line.
rig_banner_block() {
  FIRST="$2" LAST="$3" awk '
    $0 == ENVIRON["FIRST"] { firsts++; if (!whole) { inside = 1; block = "" } }
    inside { block = block $0 "\n" }
    inside && $0 == ENVIRON["LAST"] { whole = 1; inside = 0 }
    END { if (firsts > 1) exit 3; if (whole) printf "%s", block }
  ' "$1" 2>/dev/null || [ "$?" -ne 3 ] || return 3
}

# rig_banner_lines <log> <first> <last> is rig_banner_block, and on a refused log it says so.
rig_banner_lines() {
  rig_banner_block "$@" && return 0
  echo "rig-banner: $1 holds the line '$2' more than once, and no rig prints its banner twice, so no banner of it is read" >&2
  return 3
}

# rig_banner_complete <log> <first> <last> is true once the banner's block is whole in <log>, and once
# <log> is refused, so a caller's wait ends there and its read says why it read nothing.
rig_banner_complete() {
  local block
  block="$(rig_banner_block "$@")" || return 0
  [ -n "$block" ]
}

# rig_banner_exports <log> <first> <last> prints the block's `  export NAME=value` lines.
rig_banner_exports() {
  local lines
  lines="$(rig_banner_lines "$@")" || return
  [ -n "$lines" ] || return 0
  printf '%s\n' "$lines" | sed -n 's/^\(  export [A-Z][A-Z_0-9]*=.*\)$/\1/p'
}

# _rig_banner_decode <log> <NAME> <word> decodes one banner export value into banner_value without
# eval. On a word it cannot decode to what bash would read (such as `$'...'`, a command
# substitution, or a word with an unescaped shell special character), it names <log> and <NAME> on
# standard error, never the value, and returns 1.
_rig_banner_decode() {
  local _rig_banner_log="$1" name="$2" word="$3" suffix="" inner stripped
  if [ "$name" = PATH ] && [ "${word%':$PATH'}" != "$word" ]; then
    word="${word%':$PATH'}"
    suffix=":$PATH"
  fi
  if [ "${#word}" -ge 2 ] && [ "${word#\'}" != "$word" ] && [ "${word%\'}" != "$word" ]; then
    inner="${word#\'}"
    inner="${inner%\'}"
    if [ "${inner#*\'}" = "$inner" ]; then
      banner_value="${inner}${suffix}"
      return 0
    fi
  elif [ "${#word}" -ge 2 ] && [ "${word#\"}" != "$word" ] && [ "${word%\"}" != "$word" ]; then
    inner="${word#\"}"
    inner="${inner%\"}"
    case "$inner" in
      *'"'* | *'$'* | *'`'* | *'\'*) ;;
      *)
        banner_value="${inner}${suffix}"
        return 0
        ;;
    esac
  fi
  stripped="${word//\\?/x}"
  case "$stripped" in
    '~'* | *':~'* | *' '* | *$'\t'* | *"'"* | *'"'* | *'$'* | *'`'* | *';'* | *'&'* | *'|'* | *'<'* | *'>'* | *'('* | *')'* | *'\'*)
      echo "rig-banner: $_rig_banner_log: $name was left out: its value is not a plain, quoted, or printf %q word" >&2
      return 1
      ;;
  esac
  # shellcheck disable=SC2162 # read without -r undoes the backslash escapes printf %q wrote
  IFS= read banner_value <<<"$word"
  banner_value="${banner_value}${suffix}"
}

# rig_banner_value <log> <first> <last> <NAME> prints the value of the block's first export of
# NAME, decoded without eval; nothing when the block exports no NAME or its value cannot be
# decoded (in which case NAME is named on standard error).
rig_banner_value() {
  local exports banner_line banner_name banner_value
  exports="$(rig_banner_exports "$1" "$2" "$3")" || return
  while IFS= read -r banner_line; do
    [ -n "$banner_line" ] || continue
    banner_name="${banner_line#  export }"
    banner_name="${banner_name%%=*}"
    [ "$banner_name" = "$4" ] || continue
    if _rig_banner_decode "$1" "$banner_name" "${banner_line#*=}"; then
      printf '%s' "$banner_value"
    fi
    return 0
  done <<<"$exports"
}

# rig_banner_read <log> <first> <last> sets, in the caller's shell, each NAME the block exports,
# decoded without eval in the block's order, so a later export of one NAME wins. A line whose value
# cannot be decoded, such as dev-stack.sh's `<this process's own session name>` placeholder, is
# left out and named on standard error by variable name alone. The names are set, not exported, as
# the dev-stack readers have always set them; rig_banner_export also exports each. With
# RIG_BANNER_SKIP_PATH=1, PATH lines are skipped and PATH is unchanged. On a refused log it sets
# nothing and returns 3.
rig_banner_read() {
  local exports banner_line banner_name banner_value
  exports="$(rig_banner_exports "$@")" || return
  while IFS= read -r banner_line; do
    [ -n "$banner_line" ] || continue
    banner_name="${banner_line#  export }"
    banner_name="${banner_name%%=*}"
    if [ "$banner_name" = PATH ] && [ -n "${RIG_BANNER_SKIP_PATH:-}" ]; then
      continue
    fi
    _rig_banner_decode "$1" "$banner_name" "${banner_line#*=}" || continue
    # rig_banner_exports keeps only [A-Z][A-Z_0-9]* names; this case repeats that shape so
    # scripts/e2e/lib/source-scan.ts reads that lower-case script variables such as root stay
    # untouched.
    case $banner_name in
      [A-Z]*)
        printf -v "$banner_name" '%s' "$banner_value"
        [ -z "${RIG_BANNER_EXPORT:-}" ] || export "${banner_name?}"
        ;;
    esac
  done <<<"$exports"
}

# rig_banner_export <log> <first> <last> is rig_banner_read with each NAME also exported: the
# readers of dev-broker.sh's and dev-airlock.sh's banners run the stack's clients with it.
rig_banner_export() {
  RIG_BANNER_EXPORT=1 rig_banner_read "$@"
}
