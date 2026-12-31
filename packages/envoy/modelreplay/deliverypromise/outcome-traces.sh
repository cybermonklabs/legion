#!/usr/bin/env bash
set -euo pipefail

generator=$PWD/$1 quint=$2 home=$PWD/${3%/*} jq=$PWD/$4 model=$5 seed=$6 samples=$7 steps=$8
shift 8
[[ $quint == /* ]] || quint=$PWD/$quint
case "$model" in
  /*|..|../*|*/..|*/../*)
    printf 'outcome-traces.sh: model path must stay within the working directory: %s\n' "$model" >&2
    exit 1
    ;;
esac
model_dir=${model%/*}
[[ $model_dir != "$model" ]] || model_dir=.
unset CDPATH LD_LIBRARY_PATH LD_PRELOAD TAR_OPTIONS
export LC_ALL=C
if [[ -n ${TMPDIR:-} && $TMPDIR != /* ]]; then
  export TMPDIR=$PWD/$TMPDIR
fi
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

for archive in "$@"; do
  module=${archive##*/}
  module=${module%.tar}
  work=$scratch/$module
  mkdir -p -- "$work/raw" "$work/$model_dir"
  "$jq" -Rsej --arg module "$module" '
    def comment: "//[^\n]*|/\\*[\\s\\S]*?\\*/";
    . as $source
    | ("[[:space:]]|" + comment) as $trivia
    | [match(
        comment + "|\"(?:[^\"\\\\]|\\\\.)*\"|"
        + "\\bmodule\\b(?:" + $trivia + ")+(?<name>[A-Za-z_][A-Za-z_0-9:]*)"
        + "(?:" + $trivia + ")*\\{";
        "g"
      ) | {offset, name: .captures[0].string} | select(.name != null)] as $headers
    | [range(0; $headers | length) as $i
       | $headers[$i]
       | select(.name == "promise" or .name == $module)
       | {name, text: $source[.offset : $headers[$i + 1].offset]}]
    | if (map(.name) | sort) == (["promise", $module] | sort)
      then map(.text) | join("")
      else error("expected one promise module and one \($module) module")
      end
  ' "$model" >"$work/$model"
  (
    cd -- "$work"
    "$generator" --quint="$quint" --home="$home" --model="$model" --module="$module" \
      --seed="$seed" --traces=1 --samples="$samples" --steps="$steps" --out="$work/raw" \
      --record="$work/options.txt"
  )
  traces=("$work"/raw/trace_*.itf.json)
  if [[ ${#traces[@]} -ne 1 || ${traces[0]} != "$work/raw/trace_0.itf.json" || ! -s ${traces[0]} ]]; then
    printf 'outcome-traces.sh: %s wrote an empty trace or did not write exactly one trace_0.itf.json\n' "$module" >&2
    exit 1
  fi
  "$jq" -csje '
    if length == 1 and (.[0]["#meta"] | has("description") and has("timestamp"))
    then .[0] | .["#meta"].description = "Created by Quint" | .["#meta"].timestamp = 0
    else error("expected one trace with a #meta description and timestamp")
    end
  ' "${traces[0]}" >"$work/trace_0.itf.json"
  tar --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner --mode=0644 \
    -cf "$PWD/$archive" -C "$work" options.txt trace_0.itf.json
done
