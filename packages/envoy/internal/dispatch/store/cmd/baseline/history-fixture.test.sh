#!/usr/bin/env bash
set -euo pipefail

fixture=$PWD/packages/envoy/internal/dispatch/store/cmd/baseline/history-fixture.sh
downloader=$PWD/bazel/go/module-proxy.sh
pinned=$PWD/bazel/tools/go-module-pinned.sh
git=$(command -v git)
s=$(mktemp -d "${TEST_TMPDIR:-/tmp}/history-fixture.XXXXXX")
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
mkdir -p "$s/up/packages/envoy" "$s/sdk/bin"

cat > "$s/sdk/bin/go" <<'GO'
#!/usr/bin/env bash
set -euo pipefail
if [ "$STANDIN_MODE" = refuse ]; then
  echo 'go: example.com/shared@v1.0.0: Get "https://proxy.golang.org/example.com/shared/@v/v1.0.0.zip": Gateway Timeout' >&2
  exit 1
fi
zip=yes
case "$*" in
"mod download -- "*) shift 3; versions=("$@") ;;
"list -m -json -- "*) shift 4; versions=("$@"); zip=no ;;
*) echo "stand-in go: unexpected arguments: $*" >&2; exit 2 ;;
esac
for version in "${versions[@]}"; do
  at=$GOMODCACHE/cache/download/${version%@*}/@v v=${version#*@}
  mkdir -p "$at"
  if [ "$zip" = yes ]; then
    echo "$version" >> "$STANDIN_ZIPS"
    echo zip > "$at/$v.zip"
  fi
  echo "module ${version%@*}" > "$at/$v.mod"
  printf '{"Version":"%s"}\n' "$v" > "$at/$v.info"
done
GO
chmod +x "$s/sdk/bin/go"

"$git" init -q -b main "$s/up"
"$git" -C "$s/up" config uploadpack.allowFilter true
"$git" -C "$s/up" config uploadpack.allowAnySHA1InWant true
pins=()
for v in v1.0.0 v1.1.0; do
  printf 'module example.com/envoy\n' > "$s/up/packages/envoy/go.mod"
  printf 'example.com/shared v1.0.0 h1:a=\nexample.com/shared v1.0.0/go.mod h1:b=\nexample.com/fork %s h1:c=\nexample.com/fork %s/go.mod h1:d=\n' "$v" "$v" > "$s/up/packages/envoy/go.sum"
  "$git" -C "$s/up" add -A
  "$git" -C "$s/up" commit -qm "$v"
  commit=$("$git" -C "$s/up" rev-parse HEAD)
  sum=$("$git" -C "$s/up" -c tar.umask=0002 archive --format=tar "$commit" -- packages/envoy | sha256sum)
  pins+=("$commit=${sum%% *}")
done
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$s/up.insteadOf" GIT_CONFIG_VALUE_0=https://github.com/cybermonklabs/legion.git

failures=0
fail() {
  echo "FAIL: $1" >&2
  sed 's/^/  /' "$2" >&2
  failures=$((failures + 1))
}

run() {
  local mode=$1 out=$s/out-$1 status=0
  mkdir -p "$out" "$s/tmp-$mode"
  : > "$s/zips-$mode"
  STANDIN_MODE=$mode STANDIN_ZIPS=$s/zips-$mode TMPDIR=$s/tmp-$mode \
    bash "$fixture" "$git" "$s/sdk/bin/go" "$downloader" "$pinned" "$out" "$commit" 2 "${pins[@]}" > "$s/log-$mode" 2>&1 || status=$?
  echo "$status"
}

status=$(run ok)
if [ "$status" != 0 ]; then
  fail "the fixture exited $status with every source readable" "$s/log-ok"
fi
want='example.com/fork@v1.0.0
example.com/fork@v1.1.0
example.com/shared@v1.0.0'
if [ "$(LC_ALL=C sort "$s/zips-ok")" != "$want" ]; then
  fail "each zip a pinned go.sum names is downloaded once; the downloads were:" "$s/zips-ok"
fi
for zip in example.com/fork/@v/v1.0.0.zip example.com/fork/@v/v1.1.0.zip example.com/shared/@v/v1.0.0.zip; do
  if [ ! -f "$s/out-ok/goproxy/$zip" ]; then
    fail "the module proxy tree lacks $zip" "$s/log-ok"
  fi
done
if [ ! -s "$s/out-ok/repo.tar" ]; then
  fail "the fixture wrote no repo.tar" "$s/log-ok"
fi
phases=$(sed -n 's/^baseline history: \(.*\) at [0-9]*s$/\1/p' "$s/log-ok")
want_phases='fetching 2 commits of history without blobs
listing the objects of the pinned trees
fetching the blobs of the pinned trees
packing the pinned objects
checking the pinned archives
downloading the Go modules every pinned go.sum names
finished'
if [ "$phases" != "$want_phases" ]; then
  fail "the fixture names each phase as it starts, in order; its output was:" "$s/log-ok"
fi

status=$(run refuse)
if [ "$status" = 0 ]; then
  fail "the fixture exited 0 with the module source refused" "$s/log-refuse"
fi
if ! grep -A20 -F 'baseline history: downloading the Go modules every pinned go.sum names' "$s/log-refuse" | grep -qF 'Gateway Timeout'; then
  fail "a refused module source fails after the download phase line, with the cause" "$s/log-refuse"
fi

if [ "$failures" != 0 ]; then
  exit 1
fi
echo "history fixture: one download of each pinned zip, every phase named, a refused source named"
