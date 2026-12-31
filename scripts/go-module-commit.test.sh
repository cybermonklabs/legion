#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
readonly script="$repository/scripts/go-module-commit.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-commit-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

unset "${!GIT_@}"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Module test' GIT_AUTHOR_EMAIL=module-test@example.invalid
export GIT_COMMITTER_NAME='Module test' GIT_COMMITTER_EMAIL=module-test@example.invalid
export GIT_CEILING_DIRECTORIES="$work"
export GOPROXY="file://$work/proxy" GOSUMDB=off GOTOOLCHAIN=local GOFLAGS=-modcacherw
export GOCACHE="$work/gocache" GOMODCACHE="$work/gomodcache"
release=$(go env GOVERSION)
readonly release=${release#go}

dependency=$work/dependency
served=$work/proxy/example.org/d/@v
mkdir -p "$dependency" "$served"
git init -q --template= -b main "$dependency"
for version in v1.0.0 v1.1.0; do
  printf 'module example.org/d\n\ngo %s\n' "$release" | tee "$served/$version.mod" >"$dependency/go.mod"
  printf 'package d\n\nconst D = "%s"\n' "$version" >"$dependency/d.go"
  echo "{\"Version\":\"$version\"}" >"$served/$version.info"
  git -C "$dependency" add --all
  git -C "$dependency" commit -q -m "$version"
  git -C "$dependency" archive --format=zip --prefix="example.org/d@$version/" -o "$served/$version.zip" HEAD
done

mkdir "$work/lowering"
printf '#!/usr/bin/env bash\nset -e\n"%s" "$@"\n[[ "$1 $2" != "mod tidy" ]] || "%s" mod edit -require=example.org/d@v1.0.0\n' \
  "$(command -v go)" "$(command -v go)" >"$work/lowering/go"
chmod +x "$work/lowering/go"

run() {
  code=0
  output=$(cd "$repo" && bash "$script" "$@" 2>&1) || code=$?
}
pushed() { git -C "$repo.git" rev-parse refs/heads/go-module/a; }

for module in "" nested/; do
  echo "== the module at ${module:-the root}"
  repo=$work/repo${module%/}
  git init -q --bare "$repo.git"
  git init -q --template= -b main "$repo"
  git -C "$repo" remote add origin "$repo.git"
  mkdir -p "$repo/${module}a" "$repo/${module}b/data" "$repo/${module}tool"
  printf 'module example.org/m\n\ngo %s\n\ntool example.org/m/tool\n\nrequire example.org/d v1.1.0\n' \
    "$release" >"$repo/${module}go.mod"
  echo license >"$repo/LICENSE"
  echo unrelated >"$repo/unrelated.txt"
  printf 'package a\n\nimport "example.org/m/b"\n\nvar A = b.B\n' >"$repo/${module}a/a.go"
  printf 'package a\n\nimport "testing"\n\nfunc TestA(t *testing.T) {}\n' >"$repo/${module}a/a_test.go"
  printf 'package b\n\nimport (\n\t_ "embed"\n\n\t"example.org/d"\n)\n\n//go:embed data/text\nvar text string\n\nvar B = text + d.D\n' >"$repo/${module}b/b.go"
  printf '//go:build windows\n\npackage b\n' >"$repo/${module}b/b_windows.go"
  echo embedded >"$repo/${module}b/data/text"
  printf 'package main\n\nfunc main() {}\n' >"$repo/${module}tool/main.go"
  (cd "$repo/${module:-.}" && go mod tidy)
  git -C "$repo" add --all
  git -C "$repo" commit -q -m first

  run make go-module/a "${module}a"
  check "make writes the commit" "$(is "$code" 0)"
  first=$(pushed)
  check "it prints the commit's Go version" "$(contains "$output" "^version v0[.]0[.]0-[0-9]\{14\}-${first:0:12}$")"
  held=$(git -C "$repo.git" ls-tree -r --name-only "$first" | sort)
  wanted=$(printf '%s\n' LICENSE "${module}"{a/a.go,b/b.go,b/b_windows.go,b/data/text,go.mod,go.sum} | sort)
  check "it holds what the package builds from on every platform, and nothing else" "$(is "$held" "$wanted")"
  check "its go.mod names no tool" "$(is "$(git -C "$repo.git" show "$first:${module}go.mod" | grep -c '^tool' || true)" 0)"

  git -C "$repo" fetch -q origin go-module/a
  PATH=$work/lowering:$PATH run check "$first"
  check "check refuses a go.mod with another version than the source selects" "$(is "$code" 1)"
  check "and names the module" "$(contains "$output" "example.org/d v1[.]0[.]0")"
  run check "$first"
  check "check passes the commit that make wrote" "$(is "$code" 0)"

  echo '// second' >>"$repo/${module}b/b.go"
  run make go-module/a "${module}a"
  check "make refuses an uncommitted edit" "$(is "$code" 1)"
  check "and pushes nothing" "$(is "$(pushed)" "$first")"

  git -C "$repo" commit -q --all -m second
  run check "$first"
  check "check refuses a checkout of another commit than the source" "$(is "$code" 1)"

  run make go-module/a "${module}a"
  second=$(pushed)
  check "the next commit keeps the earlier one reachable" "$(is "$(git -C "$repo.git" rev-parse "$second^")" "$first")"

  git -C "$repo" fetch -q origin go-module/a
  altered=$(
    export GIT_INDEX_FILE="$work/altered"
    cd "$repo"
    git read-tree "$second"
    git update-index --cacheinfo "100644,$(echo altered | git hash-object -w --stdin),${module}a/a.go"
    git log -1 --format=%B "$second" | git commit-tree "$(git write-tree)"
  )
  run check "$altered"
  check "check refuses a commit with an altered file" "$(is "$code" 1)"
  check "and names the file" "$(contains "$output" "${module}a/a.go")"

  printf 'package a\n\nimport "example.org/absent"\n\nvar A = absent.A\n' >"$repo/${module}a/a.go"
  git -C "$repo" commit -q --all -m broken
  run make go-module/a "${module}a"
  check "make refuses a package that does not build" "$(is "$code" 1)"
  check "and leaves the branch where it was" "$(is "$(pushed)" "$second")"
done

summary go-module-commit
