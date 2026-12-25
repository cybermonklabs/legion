#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+rwx "$work"; rm -rf "$work"' EXIT

clean_git() {
  env -i PATH="$PATH" HOME="$work/setup-home" GIT_CONFIG_NOSYSTEM=1 git -c user.name=test -c user.email=test@example.com \
    -c protocol.file.allow=always "$@"
}

origin=$work/origin
mkdir -p "$work/setup-home" "$work/home/.config/git" "$work/bin" "$work/capture" "$origin/packages/contracts" "$origin/packages/dispatch"
clean_git init -q -b main "$origin"
printf 'const A = 1\n' >"$origin/a.go"
printf 'const R = 1\n' >"$origin/r.go"
printf 'fetched on demand\n' >"$origin/l.txt"
printf 'contracts\n' >"$origin/packages/contracts/README"
printf 'dispatch\n' >"$origin/packages/dispatch/README"
clean_git -C "$origin" add -A
clean_git -C "$origin" commit -q -m 'the commit to build'
clean_git -C "$origin" config uploadpack.allowFilter true
clean_git -C "$origin" config uploadpack.allowAnySHA1InWant true
sha=$(clean_git -C "$origin" rev-parse HEAD)

checkout=$work/checkout
clean_git clone -q --filter=blob:none --no-checkout "file://$origin" "$checkout"
clean_git -C "$checkout" config filter.caller.smudge "sed s/A/B/"
printf 'a.go filter=caller\n' >"$checkout/.git/info/attributes"
other=$(printf 'const R = 2\n' | clean_git -C "$checkout" hash-object -w --stdin)
clean_git -C "$checkout" replace -f "$(clean_git -C "$checkout" rev-parse "$sha:r.go")" "$other"
mkdir -p "$work/template/info"
printf 'a.go text eol=crlf\n' >"$work/template/info/attributes"
printf '[core]\n\tautocrlf = true\n[init]\n\ttemplateDir = %s\n[tar]\n\tumask = 0777\n' "$work/template" >"$work/home/.gitconfig"
printf '*.txt text eol=crlf\n' >"$work/home/.config/git/attributes"

cat >"$work/bin/bun" <<STUB
#!/usr/bin/env bash
if [[ "\$*" == *build:web* ]]; then
  cp -- ../../a.go ../../r.go ../../l.txt "\$CAPTURE/"
  mkdir -p web/dist/assets
  printf '<script type="module" crossorigin src="/assets/entry.js"></script>\n' >web/dist/index.html
  printf 'entry\n' >web/dist/assets/entry.js
fi
STUB
chmod +x "$work/bin/bun"

echo "the checkout is a partial clone that lacks l.txt"
lacks=true
env GIT_NO_LAZY_FETCH=1 git -C "$checkout" cat-file -e "$sha:l.txt" 2>/dev/null && lacks=false
check "the checkout holds no blob of l.txt" "$lacks"

# build <case> <what the caller sets> [VAR=value...]: builds the commit from the checkout, in the
# caller's environment and each VAR=value, and checks that each file reached the build as the commit
# stores it.
build() {
  local case=$1 what=$2 status=0 out
  shift 2
  mkdir -p "$work/capture-$case"
  echo "the build's archive holds each file as the commit stores it ($what)"
  out=$(env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work" CAPTURE="$work/capture-$case" "$@" \
    "$script_dir/build-dispatch-build.sh" --commit "$sha" --repo "$checkout" --web-only --out "$work/build-$case" 2>&1) || status=$?
  check "it builds" "$(is "$status" 0)"
  check "a.go is as committed, with no filter of the checkout or attribute of the caller's template" \
    "$(is "$(od -An -c "$work/capture-$case/a.go")" "$(printf 'const A = 1\n' | od -An -c)")"
  check "r.go is as committed, with no replace ref of the checkout" \
    "$(is "$(od -An -c "$work/capture-$case/r.go")" "$(printf 'const R = 1\n' | od -An -c)")"
  check "l.txt, which the partial clone lacked, is fetched and as committed, with no attribute or autocrlf of the caller" \
    "$(is "$(od -An -c "$work/capture-$case/l.txt")" "$(printf 'fetched on demand\n' | od -An -c)")"
  check "the build names its commit" "$(contains "$out" "built $sha ($sha) in ")"
}

build own "the caller's HOME"
build git-dir "and GIT_DIR names the checkout" GIT_DIR="$checkout/.git"
build common-dir "and GIT_COMMON_DIR names the checkout" GIT_COMMON_DIR="$checkout/.git"

echo "each build fetched l.txt into its own archive repository, not the checkout"
lacks=true
env GIT_NO_LAZY_FETCH=1 git -C "$checkout" cat-file -e "$sha:l.txt" 2>/dev/null && lacks=false
check "the checkout still holds no blob of l.txt" "$lacks"

echo "the checkout's filter, attributes and replace refs and the caller's git configuration change a plain git archive"
plain=$(cd "$checkout" && env -i PATH="$PATH" HOME="$work/home" git archive "$sha" a.go r.go | tar -xO)
check "the plain archive applies the checkout's filter" "$(contains "$plain" "const B = 1")"
check "the plain archive follows the checkout's replace ref" "$(contains "$plain" "const R = 2")"

summary "build-dispatch-build.sh archives the commit with no configuration, template, attribute or replace ref of the checkout or the caller"
