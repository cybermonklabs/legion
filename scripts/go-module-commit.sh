#!/usr/bin/env bash
# usage: scripts/go-module-commit.sh make <branch> <package directory>...
#        scripts/go-module-commit.sh check <commit>
#   make   writes one commit that holds only the Go files the packages build from, at the checked-out
#          commit, with a go.mod of what they need, and pushes it to <branch> of origin
#   check  compares <commit> with what make writes from the commit that its message names
#   exit: 0 pushed or equal, 1 refused or different (it names why), 2 a usage error
set -euo pipefail
shopt -s inherit_errexit

readonly name=go-module-commit.sh
usage() {
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}
refuse() { echo "${name}: $1" >&2; exit 1; }

root=$(git rev-parse --show-toplevel)
readonly root
cd "$root"
work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-commit.XXXXXX")
readonly work
trap 'rm -rf -- "$work"' EXIT

# Go refuses to download a module above 500 MiB, which it counts over the module's whole tree.
packages_tree() {
  local directory module prefix patterns=() tools=()
  for directory in "$@"; do
    [[ -d $directory ]] || refuse "no directory ${directory}"
  done
  export GOWORK=off GIT_INDEX_FILE="$work/index"
  module=$(cd "$1" && go env GOMOD)
  module=${module%/go.mod}
  prefix=${module#"$root"}
  prefix=${prefix#/}
  prefix=${prefix:+$prefix/}
  for directory in "$@"; do
    [[ $directory == "$prefix"* ]] || refuse "${directory} is not in the module of $1"
    patterns+=("./${directory#"$prefix"}")
  done

  (cd "$module" && go list -deps -f '{{if .Module}}{{if .Module.Main}}{{$directory := .Dir}}{{range .GoFiles}}{{$directory}}/{{.}}
{{end}}{{range .CgoFiles}}{{$directory}}/{{.}}
{{end}}{{range .IgnoredGoFiles}}{{$directory}}/{{.}}
{{end}}{{range .SFiles}}{{$directory}}/{{.}}
{{end}}{{range .EmbedFiles}}{{$directory}}/{{.}}
{{end}}{{end}}{{end}}' "${patterns[@]}") |
    awk -v root="$root/" 'NF && !/_test[.]go$/ { print substr($0, length(root) + 1) }' >"$work/files"
  printf '%s\n' "${prefix}go.mod" "${prefix}go.sum" LICENSE >>"$work/files"
  git ls-tree -r HEAD | awk -F'\t' 'NR == FNR { want[$0]; next } $2 in want' "$work/files" - |
    git update-index --index-info
  git diff --quiet || refuse "a file of the packages differs from the checked-out commit"

  mkdir "$work/tree"
  git checkout-index --all --prefix="$work/tree/"
  cd "$work/tree/$prefix"
  mapfile -t tools < <(go mod edit -json | jq -r '.Tool[]?.Path | "-droptool=" + .')
  ((${#tools[@]} == 0)) || go mod edit "${tools[@]}"
  go mod tidy
  go mod edit -json | jq -r '.Require[]? | .Path + " " + .Version' | sort >"$work/named"
  cd "$module"
  cut -d' ' -f1 "$work/named" | xargs -r go list -m -f '{{.Path}} {{.Version}}' | sort >"$work/selected"
  cd "$root"
  if ! diff "$work/selected" "$work/named" >&2; then
    refuse "the packages' go.mod names another version (>) than the checked-out commit selects (<)"
  fi
  git --work-tree="$work/tree" add --all --force -- "${prefix}."
  git write-tree
}

case ${1:-} in
make)
  (($# >= 3)) || usage
  branch=$2
  shift 2
  source=$(git rev-parse HEAD)
  parent=$(git ls-remote origin "refs/heads/$branch" | cut -f1)
  [[ -z $parent ]] || git fetch -q --no-tags origin "$branch"
  tree=$(packages_tree "$@")
  commit=$(printf 'build: the Go packages of %s that another repository imports\n\nSource: %s\nPackages: %s\n' \
    "${source:0:12}" "$source" "$*" | git commit-tree "$tree" ${parent:+-p "$parent"})
  git push -q origin "$commit:refs/heads/$branch"
  echo "commit $commit"
  echo "version v0.0.0-$(TZ=UTC git log -1 --date=format-local:%Y%m%d%H%M%S --format=%cd "$commit")-${commit:0:12}"
  ;;
check)
  (($# == 2)) || usage
  commit=$(git rev-parse --verify "$2^{commit}")
  source=$(git log -1 --format='%(trailers:key=Source,valueonly)' "$commit")
  read -ra packages < <(git log -1 --format='%(trailers:key=Packages,valueonly)' "$commit")
  [[ -n $source && ${#packages[@]} -gt 0 ]] || refuse "$commit names no source commit and packages"
  [[ $(git rev-parse HEAD) == "$source" ]] || refuse "check out $source, the source of $commit, first"
  tree=$(packages_tree "${packages[@]}")
  if [[ $tree != "$(git rev-parse "$commit^{tree}")" ]]; then
    git diff --stat "$commit" "$tree" >&2
    refuse "$commit is not what $source gives"
  fi
  echo "$commit is what $source gives"
  ;;
*) usage ;;
esac
