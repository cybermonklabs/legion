#!/usr/bin/env bash
# compile-tlc-mains.sh <directory> only|but <file>[,<file>...] [<module>...]: each module with a start and a step compiles to
# TLA+, as a search by TLC needs, in the files named or in all but those, outside the _test.qnt and _checks.qnt files.
# Quint's typecheck, tests and simulations take names that TLA+ refuses, so only the compile shows them.
# Only simulations start from the modules named at the end: Quint compiles no action that is used both in a start and
# elsewhere (QNT409), and must refuse each of them for that reason.
set -euo pipefail

[[ $# -ge 3 && ( $2 == only || $2 == but ) ]] || {
  echo "usage: compile-tlc-mains.sh <directory> only|but <file>[,<file>...] [<module that only simulations start from>...]" >&2
  exit 2
}
dir=$1 which=$2 named=",$3,"
shift 3
simulated=" $* "
work=$(mktemp -d "${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/tlc-mains.XXXXXX")
cp "$dir"/*.qnt "$work"
cd "$work"
export PATH="${JAVA_HOME:?}/bin:$PATH"

for file in ${named//,/ }; do
  [[ -f $file ]] || {
    echo "compile-tlc-mains.sh: $dir has no file $file" >&2
    exit 1
  }
done

body() { sed -n "/^module $1 {\$/,/^}\$/{//!p}" "$2"; }

mains() {
  local module text
  for module in $(sed -nE 's/^module (\w+) \{$/\1/p' "$1"); do
    text=$(body "$module" "$1")
    grep -qE '^  action init\b' <<<"$text" && grep -qE '^  action step\b' <<<"$text" || continue
    [[ $simulated == *" $module "* ]] || echo "$module"
  done
}

# Most of a compile goes to the part that the mains of one file share, so they compile as one module. Its start and its
# steps are those of any of them, so they also share each variable that they declare alike.
join() {
  local file=$1 joined=$2 main name text
  shift 2
  {
    echo "module $joined {"
    for main in "$@"; do
      body "$main" "$file"
    done | sed -nE "/ from /!s|^(  import .*)\$|\1 from \"./${file%.qnt}\"|; /^  (import|var) /p" | sort -u
    for main in "$@"; do
      text=$(body "$main" "$file" | grep -vE '^  (import|var) ')
      for name in $(sed -nE 's/^  (pure )?(val|def|action|temporal) (\w+).*/\3/p' <<<"$text"); do
        text=$(sed -E "s/\b$name\b/${main}_$name/g" <<<"$text")
      done
      echo "$text"
    done
    printf '  action init = any { %s }\n' "$(printf '%s_init, ' "$@")"
    printf '  action step = any { %s }\n' "$(printf '%s_step, ' "$@")"
    echo '}'
  } >"$joined.qnt"
}

translate() {
  "$QUINT" compile --target=tlaplus --main="$1" --invariant=true --server-endpoint="localhost:$port" --verbosity=0 "$2" \
    >"$1.tla" 2>"$1.err" && [[ $(head -c 4 "$1.tla") == ---- ]]
}

compile() {
  local module=$1 file=$2
  shift 2
  if ! translate "$module" "$file"; then
    echo "compile-tlc-mains.sh: $* of $dir: $(cat "$module.err" "$module.tla")" >&2
    return 1
  fi
  echo "$* compile to TLA+"
}

refused() {
  if translate "$1" "$2"; then
    echo "compile-tlc-mains.sh: $1 of $dir compiles to TLA+: check it with the others" >&2
    return 1
  elif ! grep -q QNT409 "$1.err"; then
    echo "compile-tlc-mains.sh: $1 of $dir is refused for another reason than QNT409: $(cat "$1.err")" >&2
    return 1
  fi
  echo "$1 is for simulations only"
}

port=8822
env JVM_ARGS="-Xmx2g -Xss16m" "$(echo "${QUINT_HOME:?}"/apalache-dist-*/apalache/bin/apalache-mc)" server --port="$port" >server.log 2>&1 &
server=$!
trap 'kill "$server"' EXIT
until (exec 3<>"/dev/tcp/localhost/$port") 2>/dev/null; do
  kill -0 "$server" 2>/dev/null || {
    echo "compile-tlc-mains.sh: the Apalache server ended: $(cat server.log)" >&2
    exit 1
  }
  sleep 0.2
done

jobs=()
for file in *.qnt; do
  [[ $file != *_test.qnt && $file != *_checks.qnt ]] || continue
  if [[ $named == *",$file,"* ]]; then [[ $which == only ]] || continue; else [[ $which == but ]] || continue; fi
  read -r -a found <<<"$(mains "$file" | tr '\n' ' ')"
  case ${#found[@]} in
    0) continue ;;
    1) compile "${found[0]}" "$file" "${found[0]}" & ;;
    *)
      join "$file" "${file%.qnt}_mains" "${found[@]}"
      compile "${file%.qnt}_mains" "${file%.qnt}_mains.qnt" "${found[@]}" &
      ;;
  esac
  jobs+=($!)
done
[[ ${#jobs[@]} -gt 0 ]] || {
  echo "compile-tlc-mains.sh: $dir has no module with a start and a step" >&2
  exit 1
}
for module in $simulated; do
  file=$(grep -lx "module $module {" ./*.qnt) || {
    echo "compile-tlc-mains.sh: $dir has no module $module" >&2
    exit 1
  }
  refused "$module" "$file" &
  jobs+=($!)
done
status=0
for job in "${jobs[@]}"; do
  wait "$job" || status=1
done
exit "$status"
