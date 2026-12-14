# shellcheck shell=bash
# Source this file to lay a daemon driver over a tree with a different module layout.

daemon_dir() {
  local tree=$1 listing
  local -a files=()
  listing=$(mktemp) || return 1
  if ! find "$tree" -type f -path '*/internal/record/outbox.go' -print0 >"$listing"; then
    rm -f "$listing"
    printf 'could not search %s for the daemon directory\n' "$tree" >&2
    return 1
  fi
  mapfile -d '' -t files <"$listing"
  rm -f "$listing"
  if [ "${#files[@]}" -ne 1 ]; then
    printf 'expected one daemon directory in %s, found %s\n' "$tree" "${#files[@]}" >&2
    return 1
  fi
  printf '%s\n' "${files[0]%/internal/record/outbox.go}"
}

import_prefix() {
  local dir
  dir=$(daemon_dir "$1") || return 1
  prefix_of_dir "$1" "$dir"
}

prefix_of_dir() {
  local tree=$1 dir=$2 current module relative
  tree=$(cd "$tree" && pwd -P) || return 1
  dir=$(cd "$dir" && pwd -P) || return 1
  current=$dir
  while :; do
    if [ -f "$current/go.mod" ]; then
      module=$(awk '$1 == "module" {print $2; exit}' "$current/go.mod")
      case "$module" in
        \"*\") module=${module#\"}; module=${module%\"} ;;
        \`*\`) module=${module#\`}; module=${module%\`} ;;
      esac
      if [ -z "$module" ]; then
        printf 'no module directive in %s/go.mod\n' "$current" >&2
        return 1
      fi
      relative=${dir#"$current"}
      printf '%s%s\n' "$module" "$relative"
      return 0
    fi
    if [ "$current" = "$tree" ]; then
      printf 'no go.mod at or above %s within %s\n' "$dir" "$tree" >&2
      return 1
    fi
    current=${current%/*}
  done
}

lay_over_base() {
  local head=$1 base=$2 path=$3 head_dir base_dir head_prefix base_prefix
  head_dir=$(daemon_dir "$head") || return 1
  base_dir=$(daemon_dir "$base") || return 1
  head_prefix=$(prefix_of_dir "$head" "$head_dir") || return 1
  base_prefix=$(prefix_of_dir "$base" "$base_dir") || return 1
  mkdir -p "$(dirname "$base_dir/$path")" || return 1
  python3 - "$head_dir/$path" "$base_dir/$path" "$head_prefix" "$base_prefix" <<'PY'
import json
import pathlib
import re
import sys

source, destination, head, base = sys.argv[1:]
text = pathlib.Path(source).read_bytes().decode("utf-8")
if head == base:
    pathlib.Path(destination).write_bytes(text.encode("utf-8"))
    sys.exit(0)

def import_path(token):
    if token[0] == "`":
        return token[1:-1].replace("\r", "")
    data = bytearray()
    escapes = {"a": 7, "b": 8, "f": 12, "n": 10, "r": 13, "t": 9, "v": 11,
               "\\": 92, '"': 34}
    chars = token[1:-1]
    i = 0
    while i < len(chars):
        if chars[i] != "\\":
            data.extend(chars[i].encode("utf-8"))
            i += 1
            continue
        kind = chars[i + 1]
        i += 2
        if kind in escapes:
            data.append(escapes[kind])
        elif kind in "01234567":
            data.append(int(kind + chars[i:i + 2], 8))
            i += 2
        elif kind == "x":
            data.append(int(chars[i:i + 2], 16))
            i += 2
        else:
            width = 4 if kind == "u" else 8
            data.extend(chr(int(chars[i:i + width], 16)).encode("utf-8"))
            i += width
    return data.decode("utf-8")

# Read Go tokens, including comments and strings, so only import paths change.
tokens = re.finditer(
    r"""\s+|//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`|[A-Za-z_][A-Za-z_0-9]*|.""",
    text,
    re.DOTALL,
)
mode = None
changes = []
for match in tokens:
    token = match.group()
    if token.isspace() or token.startswith(("//", "/*")):
        continue
    if mode is None:
        if token == "import":
            mode = "first"
        continue
    if mode == "first" and token == "(":
        mode = "block"
        continue
    if mode == "block" and token == ")":
        mode = None
        continue
    if token.startswith(('"', '`')):
        path = import_path(token)
        if path.startswith(head + "/"):
            rewritten = base + path[len(head):]
            literal = "`" + rewritten + "`" if token[0] == "`" else json.dumps(rewritten, ensure_ascii=False)
            changes.append((match.start(), match.end(), literal))
        if mode != "block":
            mode = None
for start, end, replacement in reversed(changes):
    text = text[:start] + replacement + text[end:]
pathlib.Path(destination).write_bytes(text.encode("utf-8"))
PY
}
