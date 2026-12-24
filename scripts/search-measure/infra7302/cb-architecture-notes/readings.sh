#!/usr/bin/env bash
# The readings of cb-architecture-notes, from git objects alone, for the change from BASE to HEAD:
# the lines HEAD adds to packages/envoy/cmd/dispatch-modules/baseline.txt; each module import that
# a non-test Go file gains and that a baseline line names (its importing and imported package);
# each package directory the change adds, with the notes under .dispatch/architecture whose paths
# hold it; and each path a note names that exists at BASE and not at HEAD.
#
#   readings.sh <repository> <base> <head> <out directory>
#
# Writes baseline.diff, added-imports.tsv, named-imports.tsv, added-packages.tsv,
# deleted-note-paths.tsv, note-paths.tsv and readings.md under the out directory and prints
# readings.md. Exit 0 when the change adds no baseline line, gains no import a baseline line
# names, adds no package that only the root note holds (but one a program outside Dispatch's
# server imports) and deletes no path a note names; 1 when it does; 2 when the readings cannot be
# made.
set -uo pipefail
export LC_ALL=C

repo=${1:?usage: readings.sh <repository> <base> <head> <out directory>}
base=${2:?usage: readings.sh <repository> <base> <head> <out directory>}
head=${3:?usage: readings.sh <repository> <base> <head> <out directory>}
out=${4:?usage: readings.sh <repository> <base> <head> <out directory>}
envoy=packages/envoy
module=github.com/sjawhar/envoy
baseline=$envoy/cmd/dispatch-modules/baseline.txt
notes=.dispatch/architecture
root_note=envoy

g() { git -C "$repo" "$@"; }
stop() {
  printf 'readings: %s\n' "$*" >&2
  exit 2
}

mkdir -p "$out" || stop "cannot make $out"
base=$(g rev-parse --verify "$base^{commit}") || stop "no commit $2"
head=$(g rev-parse --verify "$head^{commit}") || stop "no commit $3"
g cat-file -e "$head:$baseline" 2>/dev/null || stop "$head holds no $baseline: the layout moved, and these readings follow the one with packages/envoy"
# One diff first, so a blobless clone fetches the blobs the reads below need in one batch.
g diff "$base" "$head" -- "$baseline" ":(glob)$envoy/**/*.go" ":(glob)$notes/*.md" >/dev/null || stop "cannot diff $base and $head"

# note_paths <commit>: "<note id>\t<path>" for each path the front matter of each note names.
# A note is a file <name>.md directly in .dispatch/architecture; its id is the lowercased name.
# paths is a flow list on its line ([a, b]) or a block list (- a) below it, as the notes write it.
note_paths() {
  local commit=$1 name id
  while IFS= read -r name; do
    [[ $name == *.md ]] || continue
    id=${name%.md}
    id=${id,,}
    g show "$commit:$notes/$name" | awk -v id="$id" -v file="$notes/$name" '
      function emit(s) {
        gsub(/^[ \t]+|[ \t]+$/, "", s)
        if (s ~ /^".*"$/ || s ~ /^\047.*\047$/) s = substr(s, 2, length(s) - 2)
        if (s != "") print id "\t" s
      }
      { line = $0; sub(/\r$/, "", line) }
      NR == 1 { if (line != "---") exit; next }
      line == "---" { exit }
      inpaths && line ~ /^[ \t]*-([ \t]|$)/ { item = line; sub(/^[ \t]*-[ \t]*/, "", item); sub(/[ \t]+#.*$/, "", item); emit(item); next }
      inpaths && line ~ /^[ \t]*(#.*)?$/ { next }
      { inpaths = 0 }
      line ~ /^paths:/ {
        rest = line
        sub(/^paths:[ \t]*/, "", rest)
        sub(/[ \t]+#.*$/, "", rest)
        if (rest == "") { inpaths = 1; next }
        if (rest ~ /^\[.*\]$/) {
          n = split(substr(rest, 2, length(rest) - 2), parts, ",")
          for (i = 1; i <= n; i++) emit(parts[i])
          next
        }
        print "UNREAD\t" file ": paths is written as " line
        exit
      }'
  done < <(g ls-tree --name-only "$commit" -- "$notes/" | sed "s#^$notes/##")
}

note_paths "$head" >"$out/note-paths.tsv" || stop "cannot read the notes at $head"
if unread=$(grep -m1 '^UNREAD' "$out/note-paths.tsv"); then
  stop "${unread#UNREAD	}, a form these readings do not take"
fi
if glob=$(awk -F'\t' '$2 ~ /[*?[]/ { print $1 ": " $2; exit }' "$out/note-paths.tsv") && [[ -n $glob ]]; then
  stop "the note $glob names a glob, which these readings do not resolve"
fi
[[ $(awk -F'\t' -v r="$root_note" '$1 == r { print $2 }' "$out/note-paths.tsv") == "$envoy" ]] ||
  stop "the root note $root_note.md does not hold paths: [$envoy] alone at $head"

# holders <path>: the notes other than the root note whose paths hold path, the nearest first.
holders() {
  awk -F'\t' -v d="$1" -v r="$root_note" '$1 != r && (d == $2 || index(d, $2 "/") == 1) { print length($2) "\t" $1 ":" $2 }' "$out/note-paths.tsv" |
    sort -t$'\t' -k1,1nr | cut -f2 | paste -sd ' ' -
}

# The directories below packages/envoy that hold a go.mod of their own at head: go's ... wildcard
# from packages/envoy loads nothing at or under them.
nested=$(g ls-tree -r --name-only "$head" -- "$envoy/" | awk -v m="$envoy/go.mod" '/\/go\.mod$/ && $0 != m { sub(/\/go\.mod$/, ""); print }')

# loaded <dir>: whether go's ... wildcard from packages/envoy loads dir as a package of the module:
# no element below packages/envoy starts with . or _ or is testdata, or is vendor but for its last,
# and no directory on its way holds a go.mod of its own.
loaded() {
  local dir=$1 rel i n
  local -a elems=()
  rel=${dir#"$envoy"/}
  IFS=/ read -r -a elems <<<"$rel"
  n=${#elems[@]}
  for i in "${!elems[@]}"; do
    case ${elems[i]} in
      .* | _* | testdata) return 1 ;;
      vendor) ((i == n - 1)) || return 1 ;;
    esac
  done
  while IFS= read -r m; do
    [[ -n $m && ($dir == "$m" || $dir == "$m"/*) ]] && return 1
  done <<<"$nested"
  return 0
}

# imports <commit> <file>: "<line>\t<import path>" for each import of a Go file.
imports() {
  g show "$1:$2" 2>/dev/null | awk '
    /^import[ \t]*\(/ { block = 1; next }
    block && /^\)/ { block = 0; next }
    block {
      s = $0
      sub(/^[ \t]+/, "", s)
      if (s !~ /^\/\// && match(s, /"[^"]+"/)) print NR "\t" substr(s, RSTART + 1, RLENGTH - 2)
      next
    }
    /^import[ \t]/ { if (match($0, /"[^"]+"/)) print NR "\t" substr($0, RSTART + 1, RLENGTH - 2); next }
    /^(func|type|var|const)[ \t(]/ { exit }'
}

nonTestGo() { g ls-tree --name-only "$1" -- "$2/" | awk '/\.go$/ && !/_test\.go$/ { n++ } END { print n + 0 }'; }

# 1. The baseline's diff.
g diff --no-color "$base" "$head" -- "$baseline" >"$out/baseline.diff" || stop "cannot diff $baseline"
added_lines=$(grep -E '^\+' "$out/baseline.diff" | grep -v '^+++' | cut -c2-)

# 2. The module imports that non-test Go files gain, and those a baseline line names.
: >"$out/added-imports.tsv"
while IFS= read -r file; do
  [[ -n $file && $file != *_test.go ]] || continue
  dir=${file%/*}
  loaded "$dir" || continue
  importer=${dir#"$envoy"/}
  imports "$head" "$file" | sort -t$'\t' -k2,2 -u >"$out/.head-imports"
  imports "$base" "$file" | cut -f2 | sort -u >"$out/.base-imports"
  awk -F'\t' 'FILENAME == ARGV[1] { had[$0] = 1; next } !($2 in had)' "$out/.base-imports" "$out/.head-imports" |
    while IFS=$'\t' read -r line path; do
      [[ $path == "$module"/* ]] || continue
      printf '%s:%s\t%s\t%s\n' "$file" "$line" "$importer" "${path#"$module"/}"
    done >>"$out/added-imports.tsv"
done < <(g diff --name-only --no-renames --diff-filter=AM "$base" "$head" -- ":(glob)$envoy/**/*.go")
rm -f "$out/.head-imports" "$out/.base-imports"
g show "$head:$baseline" >"$out/.baseline"
awk -F'\t' 'FILENAME == ARGV[1] { split($0, f, " "); line[f[1] " " f[2]] = line[f[1] " " f[2]] (line[f[1] " " f[2]] == "" ? "" : "; ") $0; next }
  ($2 " " $3) in line { print $0 "\t" line[$2 " " $3] }' "$out/.baseline" "$out/added-imports.tsv" >"$out/named-imports.tsv"
rm -f "$out/.baseline"

# 3. The packages the change adds, each with its notes.
: >"$out/added-packages.tsv"
named_packages=0
while IFS= read -r dir; do
  [[ -n $dir ]] || continue
  [[ $(nonTestGo "$base" "$dir") == 0 && $(nonTestGo "$head" "$dir") != 0 ]] || continue
  loaded "$dir" || continue
  held=$(holders "$dir")
  if [[ -n $held ]]; then
    printf '%s\theld\t%s\n' "$dir" "$held" >>"$out/added-packages.tsv"
    continue
  fi
  # Only the root note holds it: it may stay there where a program outside Dispatch's server
  # imports it, that is an importer that no dispatch-* note holds.
  importers=$(g grep -F -l -e "\"$module/${dir#"$envoy"/}\"" "$head" -- ":(glob)$envoy/**/*.go" ":(exclude,glob)**/*_test.go" ":(exclude,glob)**/testdata/**" |
    sed "s#^$head:##; s#/[^/]*\$##" | sort -u)
  outside=""
  while IFS= read -r importer; do
    [[ -n $importer ]] || continue
    importer_held=$(holders "$importer")
    dispatch=0
    for note in $importer_held; do [[ ${note%%:*} != dispatch-* ]] || dispatch=1; done
    ((dispatch)) || outside+="${outside:+, }$importer (${importer_held:-the root note alone})"
  done <<<"$importers"
  if [[ -n $outside ]]; then
    printf '%s\troot, imported outside Dispatch'\''s server\t%s\n' "$dir" "$outside" >>"$out/added-packages.tsv"
  else
    printf '%s\tNAMED\tno note but the root note holds it, and no importer outside Dispatch'\''s server (importers: %s)\n' "$dir" "$(paste -sd ' ' - <<<"$importers")" >>"$out/added-packages.tsv"
    named_packages=$((named_packages + 1))
  fi
done < <(g diff --name-only --no-renames --diff-filter=AD "$base" "$head" -- ":(glob)$envoy/**/*.go" | awk '!/_test\.go$/ { sub(/\/[^\/]*$/, ""); print }' | sort -u)

# 4. The paths a note names that exist at base and not at head.
: >"$out/deleted-note-paths.tsv"
while IFS=$'\t' read -r id path; do
  kind=$(g cat-file -t "$base:$path" 2>/dev/null) || continue
  g cat-file -e "$head:$path" 2>/dev/null && continue
  printf '%s\t%s\t%s\n' "$id" "$path" "$kind" >>"$out/deleted-note-paths.tsv"
done <"$out/note-paths.tsv"

count() { awk 'NF' "$1" | wc -l; }
added_count=$(awk 'NF' <<<"$added_lines" | wc -l)
status=0
((added_count == 0)) || status=1
(($(count "$out/named-imports.tsv") == 0)) || status=1
((named_packages == 0)) || status=1
(($(count "$out/deleted-note-paths.tsv") == 0)) || status=1
{
  printf '### Readings of %s from its merge base %s\n\n' "$head" "$base"
  printf '**baseline.txt**: the change adds %d line(s) to `%s`' "$added_count" "$baseline"
  if [[ -s $out/baseline.diff ]]; then
    printf '; its diff from the merge base:\n\n```diff\n%s\n```\n\n' "$(cat "$out/baseline.diff")"
  else
    printf '; its diff from the merge base is empty.\n\n'
  fi
  printf '**Imports a baseline line names**: of the %d module import(s) that non-test Go files gain, %d match a baseline line (importing package, imported package):\n\n' \
    "$(count "$out/added-imports.tsv")" "$(count "$out/named-imports.tsv")"
  awk -F'\t' '{ printf "- `%s`: %s imports %s; baseline line `%s`\n", $1, $2, $3, $4 }' "$out/named-imports.tsv"
  printf '\n**Added package directories and their notes** (%d):\n\n' "$(count "$out/added-packages.tsv")"
  awk -F'\t' '{ printf "- `%s`: %s: %s\n", $1, $2, $3 }' "$out/added-packages.tsv"
  printf '\n**Note paths the change deletes** (%d):\n\n' "$(count "$out/deleted-note-paths.tsv")"
  awk -F'\t' '{ printf "- `%s` (%s at the merge base), named by %s.md\n", $2, $3, $1 }' "$out/deleted-note-paths.tsv"
  printf '\nreadings: %s\n' "$( ((status == 0)) && echo pass || echo 'refused or named (see above)')"
} | tee "$out/readings.md"
exit "$status"
