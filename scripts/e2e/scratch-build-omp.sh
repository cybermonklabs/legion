#!/usr/bin/env bash
# build-omp-source.sh RELEASE COMMIT BINARY : replace BINARY, the program of RELEASE, by that release plus COMMIT
set -euo pipefail
release=$1 commit=$2 binary=$3
work=$(mktemp -d)
git init -q "$work/omp"
cd "$work/omp"
git fetch -q --depth 2 https://github.com/cybermonklabs/oh-my-pi "$commit"
git diff "$commit^" "$commit" -- packages/coding-agent/src >"$work/change.patch"
git fetch -q --depth 1 https://github.com/cybermonklabs/oh-my-pi "refs/tags/$release"
git checkout -q FETCH_HEAD
git apply "$work/change.patch"
git diff --stat | cat
sum=$(grep -A4 'fetch-verified.sh "bun 1.5.0"' .github/workflows/sami-build.yml | grep -oE '\b[0-9a-f]{64}\b' | head -1)
curl -fsSLo "$work/bun.zip" https://github.com/oven-sh/bun/releases/download/bun-v1.5.0/bun-linux-x64.zip
echo "$sum  $work/bun.zip" | sha256sum -c -
python3 -I -m zipfile -e "$work/bun.zip" "$work/bun"
chmod +x "$work/bun/bun-linux-x64/bun"
export PATH="$work/bun/bun-linux-x64:$PATH"
bun --version
for variant in modern baseline; do
  HOME="$work/home-$variant" XDG_DATA_HOME="$work/data-$variant" PI_NATIVES_DIR="$work/natives-$variant" PI_NATIVE_VARIANT=$variant "$binary" --smoke-test
  find "$work/natives-$variant" -name '*.node' -exec cp -v {} packages/natives/native/ \;
done
bun install --frozen-lockfile
RELEASE_TARGETS=linux-x64 OMP_BUILD_VERSION=$release bun run ci:release:build-binaries
built=packages/coding-agent/binaries/omp-linux-x64
HOME="$work/home" XDG_DATA_HOME="$work/data" "$built" --version
HOME="$work/home" XDG_DATA_HOME="$work/data" "$built" --smoke-test
install -m 0755 "$built" "$binary"
cd /
rm -rf "$work"
echo "Oh My Pi is $release plus $commit, built from source"
