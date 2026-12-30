#!/usr/bin/env bash
# people-reva-importers.sh BASE: the tests of each importer of the changed packages but cmd/cipherd and internal/dispatch/api, one line for each; each package that fails is run in BASE as well, and the names of the failed tests are compared
set -uo pipefail
export GOMAXPROCS=8
M=github.com/sjawhar/envoy
own=(internal/cipher/oauthwire internal/cipher/oauth internal/cipher/sessionpath internal/cipher/sessionlist internal/cipher/natscallout internal/login/people internal/login/people/rights cmd/cipherd)
here=$PWD out=$(mktemp -d)
git cat-file -e "$1^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$1"
git worktree add -q --detach "$out/base" "$1" || exit 2
echo "IMPORTERS_TREE $(git rev-parse HEAD) IMPORTERS_BASE $(git -C "$out/base" rev-parse HEAD)"
mapfile -t P < <(go -C packages/envoy list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
  awk -v want="$(printf '%s\n' "${own[@]/#/$M/}")" 'BEGIN{n=split(want,w,"\n"); for(i=1;i<=n;i++) k[w[i]]=1} {for(i=1;i<=NF;i++) if($i in k){print $1; break}}' |
  grep -vx "$M/internal/dispatch/api" | grep -vxF "$(printf '%s\n' "${own[@]/#/$M/}")")
echo "IMPORTERS_COUNT ${#P[@]}"
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 25m "${P[@]}" >"$out/all" 2>&1; echo "IMPORTERS_EXIT $?"
grep -E '^(ok|FAIL|\?)[[:space:]]+github' "$out/all" | cut -c1-160
mapfile -t F < <(grep -E '^FAIL[[:space:]]+github' "$out/all" | awk '{print $2}')
failed() { go -C "$1/packages/envoy" test -tags testhooks -count=1 -timeout 25m "$2" 2>&1 | grep -oE -- '--- FAIL: [^ ]+' | sort -u; }
for package in "${F[@]}"; do
  failed "$here" "$package" >"$out/now"; failed "$out/base" "$package" >"$out/before"
  echo "COMPARED $package: $(wc -l <"$out/now") failed tests now, $(wc -l <"$out/before") in the base"
  diff "$out/before" "$out/now" && echo "SAME $package"
done
