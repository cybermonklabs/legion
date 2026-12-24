#!/usr/bin/env bash
# The negative controls (b) to (e) of cb-architecture-notes: each plants one change in a local
# commit on HEAD and holds readings.sh to refusing or naming it:
#   (b) one line added to baseline.txt: the readings refuse it;
#   (c) a non-test file in a package a baseline line exempts, with the import that line covers,
#       baseline.txt unchanged: the readings name the import;
#   (d) a package directory the change adds moved out of every note's paths but the root's: the
#       readings name the package;
#   (e) a file a note's paths names deleted, the note left: the readings name the path.
# Each commit is made from an index of its own that starts as HEAD's tree, so no control checks out
# the repository's files.
#
#   controls.sh <repository> <base> <head> <work directory> <out directory>
#
# Writes control-<x>.patch, control-<x>/ (the readings) and controls.tsv under the out directory,
# and prints controls.tsv. Exit 0 when each control is refused or named, 1 when one is not, 2 when
# a control cannot be planted.
set -uo pipefail
export LC_ALL=C

repo=${1:?usage: controls.sh <repository> <base> <head> <work directory> <out directory>}
base=${2:?usage: controls.sh <repository> <base> <head> <work directory> <out directory>}
head=${3:?usage: controls.sh <repository> <base> <head> <work directory> <out directory>}
work=${4:?usage: controls.sh <repository> <base> <head> <work directory> <out directory>}
out=${5:?usage: controls.sh <repository> <base> <head> <work directory> <out directory>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
envoy=packages/envoy
module=github.com/sjawhar/envoy
baseline=$envoy/cmd/dispatch-modules/baseline.txt
moved_root=$envoy/a33control
export GIT_AUTHOR_NAME=cb-architecture-notes GIT_AUTHOR_EMAIL=cb-architecture-notes@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL

g() { git -C "$repo" "$@"; }
stop() {
  printf 'controls: %s\n' "$*" >&2
  exit 2
}
mkdir -p "$work" "$out" || stop "cannot make $work and $out"
work=$(cd "$work" && pwd)

# The head's own readings name what (d) and (e) start from.
bash "$here/readings.sh" "$repo" "$base" "$head" "$out/head" >/dev/null
(($? < 2)) || stop "the readings of $head could not be made"

status=0
printf 'control\tcommit\tplanted\treadings exit\tnamed\tverdict\n' >"$out/controls.tsv"
# control <x> <planted> <expected text of readings.md> <command that plants it in the index>
control() {
  local x=$1 planted=$2 expected=$3 index=$work/index-$1 tree commit rc found verdict
  shift 3
  rm -f "$index"
  (export GIT_INDEX_FILE=$index && g read-tree "$head" && "$@") || stop "($x): cannot plant: $planted"
  tree=$(GIT_INDEX_FILE=$index g write-tree) &&
    commit=$(g commit-tree "$tree" -p "$head" -m "control ($x): $planted") || stop "($x): cannot commit"
  rm -f "$index"
  g show --format='%H %s' "$commit" >"$out/control-$x.patch"
  bash "$here/readings.sh" "$repo" "$base" "$commit" "$out/control-$x" >"$out/control-$x.log" 2>&1
  rc=$?
  found=no
  grep -qF -- "$expected" "$out/control-$x/readings.md" 2>/dev/null && found=yes
  verdict=fail
  [[ $rc == 1 && $found == yes ]] && verdict=pass
  [[ $verdict == pass ]] || status=1
  printf '(%s)\t%s\t%s\t%s\t%s\t%s\n' "$x" "$commit" "$planted" "$rc" "$found" "$verdict" >>"$out/controls.tsv"
}

# (b)
planted_line="cmd/dispatch internal/dispatch/a33control dispatch-cipher-published-only INFRA-7302"
add_line() {
  local mode blob
  mode=$(g ls-tree "$head" -- "$baseline" | cut -d' ' -f1)
  blob=$({ g show "$head:$baseline" && printf '%s\n' "$planted_line"; } | g hash-object -w --stdin) &&
    g update-index --cacheinfo "$mode,$blob,$baseline"
}
control b "the line \`$planted_line\` added to $baseline" "+$planted_line" add_line

# (c): the first baseline line whose importing package holds a non-test Go file at head.
file=""
while read -r importer imported rule key; do
  file=$(g ls-tree --name-only "$head" -- "$envoy/$importer/" | awk '/\.go$/ && !/_test\.go$/ { print; exit }')
  [[ -n $file ]] && break
done < <(g show "$head:$baseline")
[[ -n $file ]] || stop "(c): no baseline line names an importing package with a non-test Go file"
package=$(g show "$head:$file" | awk '$1 == "package" { print $2; exit }')
exempt_file=$envoy/$importer/a33_control_c.go
add_import() {
  local blob
  blob=$(printf 'package %s\n\nimport _ "%s/%s"\n' "$package" "$module" "$imported" | g hash-object -w --stdin) &&
    g update-index --add --cacheinfo "100644,$blob,$exempt_file"
}
control c "$exempt_file imports $imported, which the line \`$importer $imported $rule $key\` exempts" \
  "$importer imports $imported" add_import

# (d): the first package the change adds that a note other than the root note holds and under which
# the change adds no other package, moved under a directory no note but the root note holds.
moved=$(awk -F'\t' '$2 == "held" { print $1 }' "$out/head/added-packages.tsv" |
  awk '{ d[NR] = $0 } END { for (i = 1; i <= NR; i++) { under = 0; for (j = 1; j <= NR; j++) if (j != i && index(d[j], d[i] "/") == 1) under = 1; if (!under) { print d[i]; exit } } }')
[[ -n $moved ]] || stop "(d): the change adds no package that a note other than the root note holds"
awk -F'\t' -v d="$moved_root" '$1 != "envoy" && (d == $2 || index(d, $2 "/") == 1 || index($2, d "/") == 1) { found = 1 } END { exit !found }' "$out/head/note-paths.tsv" &&
  stop "(d): a note's paths reach $moved_root"
destination=$moved_root/${moved##*/}
move_package() {
  g ls-files -s -- "$moved/" | awk -v from="$moved" -v to="$destination" '{
      split($0, entry, "\t"); split(entry[1], meta, " "); path = entry[2]
      print "0 0000000000000000000000000000000000000000\t" path
      print meta[1] " " meta[2] "\t" to substr(path, length(from) + 1)
    }' | g update-index --index-info
}
control d "$moved moved to $destination" "\`$destination\`: NAMED" move_package

# (e): the first file a note other than the root note names that exists at base and at head.
path=""
while IFS=$'\t' read -r note path; do
  [[ $note != envoy ]] || { path=""; continue; }
  [[ $(g cat-file -t "$base:$path" 2>/dev/null) == blob && $(g cat-file -t "$head:$path" 2>/dev/null) == blob ]] && break
  path=""
done <"$out/head/note-paths.tsv"
[[ -n $path ]] || stop "(e): no note names a file that exists at base and at head"
delete_path() { g update-index --force-remove -- "$path"; }
control e "$path, which $note.md names, deleted" "\`$path\` (blob at the merge base), named by $note.md" delete_path

column -t -s $'\t' "$out/controls.tsv" 2>/dev/null || cat "$out/controls.tsv"
exit "$status"
