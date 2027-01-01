#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
readonly script="$repository/scripts/old-import-paths.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/old-import-paths-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

unset "${!GIT_@}"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CEILING_DIRECTORIES="$work"
export GIT_AUTHOR_NAME='Path test' GIT_AUTHOR_EMAIL=path-test@example.invalid
export GIT_COMMITTER_NAME='Path test' GIT_COMMITTER_EMAIL=path-test@example.invalid

repo=$work/repo
git init -q --template= -b main "$repo"
run() {
  code=0
  output=$(cd "$repo" && bash "$script" "$@" 2>&1) || code=$?
}
old=github.com/sjawhar/envoy new=github.com/cybermonklabs/legion/packages/envoy

printf 'package a\n\nimport "%s/internal/bus"\n' "$new" >"$repo/a.go"
printf 'the module was %s\n' "$old" >"$repo/fixture.txt"
mkdir "$work/failing"
printf '#!/usr/bin/env bash\n[[ $1 != diff ]] || exit 3\nexec "%s" "$@"\n' "$(command -v git)" >"$work/failing/git"
chmod +x "$work/failing/git"
git -C "$repo" add --all
git -C "$repo" commit -q -m base

echo 'a second line' >>"$repo/fixture.txt"
printf 'package b\n\nimport (\n\t"%s/a"\n\n\t"%s/zeta"\n\t"%s/internal/bus"\n)\n\nconst module = "%s"\n' \
  "$new" "$new" "$old" github.com/sjawhar/legion/daemon >"$repo/b.go"
printf 'package c\n\nimport "%s/internal/bus"\n' "$old" >"$repo/-c.go"
printf 'importpath = "github.com/sjawhar/legion/tools/x",\n' >"$repo/BUILD.bazel"
printf '%s\n' "https://$old/pull/1" "$old/infra/sdk/go/envoyinfra" "${old}x" >"$repo/kept.txt"
git -C "$repo" add --all

run HEAD
check "a checkout with old paths is refused" "$(is "$code" 1)"
check "it names each line, and no other" "$(is "$output" "$(printf '%s\n' \
  "-c.go:3: import \"$old/internal/bus\"" \
  'BUILD.bazel:1: importpath = "github.com/sjawhar/legion/tools/x",' \
  "b.go:7: 	\"$old/internal/bus\"" 'b.go:10: const module = "github.com/sjawhar/legion/daemon"' \
  'fixture.txt: names an old path at the base too, so read it yourself')")"

run --fix HEAD
check "--fix passes" "$(is "$code" 0)"
check "it sorts the import that it changed" "$(is "$(cat "$repo/b.go")" "$(printf 'package b\n\nimport (\n\t"%s/a"\n\n\t"%s/internal/bus"\n\t"%s/zeta"\n)\n\nconst module = "github.com/cybermonklabs/legion/packages/daemon"' "$new" "$new" "$new")")"
check "it takes a name that starts with a dash" "$(is "$(tail -n 1 -- "$repo/-c.go")" "import \"$new/internal/bus\"")"
check "it leaves a page, the generated SDK and a longer name" "$(is "$(cat "$repo/kept.txt")" "$(printf '%s\n' "https://$old/pull/1" "$old/infra/sdk/go/envoyinfra" "${old}x")")"
run HEAD
check "nothing is left after it" "$(is "$code:$output" "0:fixture.txt: names an old path at the base too, so read it yourself")"
PATH=$work/failing:$PATH run HEAD
check "a diff that fails is no pass" "$(is "$code" 3)"

summary old-import-paths
