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
  local directory patterns=() tools=() listed
  for directory in "$@"; do
    [[ -d $directory ]] || refuse "no directory ${directory}"
    patterns+=("./${directory}")
  done
  listed=$(git status --porcelain --untracked-files=no)
  [[ -z $listed ]] || refuse "the checkout differs from its commit: ${listed}"
  export GOWORK=off GIT_INDEX_FILE="$work/index"

  go list -deps -json=Dir,Module,GoFiles,CgoFiles,CFiles,CXXFiles,HFiles,SFiles,SysoFiles,EmbedFiles,IgnoredGoFiles,IgnoredOtherFiles \
    "${patterns[@]}" >"$work/packages"
  jq -r --arg root "$root/" '
    select(.Module.Main) | (.Dir | ltrimstr($root)) as $directory |
    ((.IgnoredGoFiles // []) | map(select(endswith("_test.go") | not)))[] | $directory + "/" + .' \
    "$work/packages" >"$work/ignored"
  # Go lists the files that a package embeds on this platform alone.
  listed=$(xargs -r -d '\n' grep -l '^//go:embed ' -- /dev/null <"$work/ignored") || true
  [[ -z $listed ]] || refuse "${listed//$'\n'/, } embeds files on another platform, which Go does not list here"
  jq -r --arg root "$root/" '
    select(.Module.Main) | (.Dir | ltrimstr($root)) as $directory |
    ([.GoFiles, .CgoFiles, .CFiles, .CXXFiles, .HFiles, .SFiles, .SysoFiles, .EmbedFiles, .IgnoredOtherFiles] |
      add // [])[] | $directory + "/" + .' "$work/packages" |
    LC_ALL=C sort -u - "$work/ignored" <(printf '%s\n' go.mod go.sum LICENSE) >"$work/files"
  git -c core.quotePath=false ls-tree -r HEAD |
    awk -F'\t' 'NR == FNR { want[$0]; next } $2 in want' "$work/files" - | git update-index --index-info
  git -c core.quotePath=false ls-files | LC_ALL=C sort >"$work/held"
  listed=$(LC_ALL=C comm -23 "$work/files" "$work/held")
  [[ -z $listed ]] || refuse "the packages build from ${listed//$'\n'/, }, which the checked-out commit does not hold"

  mkdir "$work/tree"
  git checkout-index --all --prefix="$work/tree/"
  cd "$work/tree"
  mapfile -t tools < <(go mod edit -json | jq -r '.Tool[]?.Path | "-droptool=" + .')
  ((${#tools[@]} == 0)) || go mod edit "${tools[@]}"
  go mod tidy
  go mod edit -json | jq -r '.Require[]? | .Path + " " + .Version' | sort >"$work/named"
  cd "$root"
  cut -d' ' -f1 "$work/named" | xargs -r go list -m -f '{{.Path}} {{.Version}}' | sort >"$work/selected"
  if ! diff "$work/selected" "$work/named" >&2; then
    refuse "the packages' go.mod names another version (>) than the checked-out commit selects (<)"
  fi
  git --work-tree="$work/tree" add --all --force -- .
  git write-tree
}

case ${1:-} in
make)
  (($# >= 3)) || usage
  branch=$2
  shift 2
  source=$(git rev-parse HEAD)
  parent=$(git ls-remote origin "refs/heads/$branch" | cut -f1)
  if [[ -n $parent ]]; then
    git fetch -q --no-tags origin "$branch"
    [[ -n $(git log -1 --format='%(trailers:key=Source,valueonly)' "$parent") ]] ||
      refuse "$branch of origin ends at ${parent}, which this script did not write"
  fi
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
