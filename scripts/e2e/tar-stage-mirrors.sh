#!/usr/bin/env bash
# A scratch proof on a scratch branch that never merges. On a GitHub-hosted runner it builds the
# tar stage of packages/daemon/docker/worker.Dockerfile, as the branch holds it, twice:
#   1. with musl.libc.org and launchpad.net resolving to 192.0.2.1 (TEST-NET-1, RFC 5737, where
#      nothing answers), so each download must come from its second address and still pass the
#      stage's sha256sum --check --strict;
#   2. not at all, for the second run: the first build's tar stage already ran the patch series,
#      the suite and tar-stress.sh with the head's tar.
# Then it runs tar-stress.sh with main's tar (the worker image's tar of main) and with the head's
# tar at the run count and renamer count the stage uses, on the runner and in the stage's Alpine
# image, as c-stress's negative control and its positive run side by side.
# Run it as: gh workflow run e2e.yaml --ref <scratch branch> -f script=tar-stage-mirrors
set -uo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${TAR_STAGE_MIRRORS_EVIDENCE_DIR:-$(mktemp -d)}
mkdir -p "$evidence"
w=$(mktemp -d)
chmod 0755 "$w"
alpine=ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
stress=$root/packages/daemon/docker/tar/tar-stress.sh
dockerfile=$root/packages/daemon/docker/worker.Dockerfile
runs=$(sed -n 's|.*sh /tmp/tar/tar-stress.sh /out/tar \([0-9]*\) \([0-9]*\) .*|\1|p' "$dockerfile")
renamers=$(sed -n 's|.*sh /tmp/tar/tar-stress.sh /out/tar \([0-9]*\) \([0-9]*\) .*|\2|p' "$dockerfile")
echo "== host"
uname -a
nproc
echo "the stage's stress: $runs runs, $renamers renamers"
[ -n "$runs" ] && [ -n "$renamers" ] || { echo "the Dockerfile names no tar-stress.sh run"; exit 1; }
git -C "$root" log -1 --format='head %H'

echo "== build the tar stage with musl.libc.org and launchpad.net unreachable"
start=$SECONDS
( cd "$root" && docker buildx build --progress plain --target tar \
    --add-host musl.libc.org:192.0.2.1 --add-host launchpad.net:192.0.2.1 \
    -f packages/daemon/docker/worker.Dockerfile --load -t scratch-tar-stage . ) > "$evidence/build.log" 2>&1
build=$?
echo "build exit $build after $((SECONDS - start))s"
grep -E 'tar: .*(from|did not download|any of its addresses)|sha256sum|: OK$|apply-patches: (added|applied)|^#[0-9]+ [0-9.]+     |tar-stress: |tar-check: tar-stage' "$evidence/build.log" | sed -E 's/^#[0-9]+ [0-9.]+ //' | grep -vE '^\s*$' | head -n 200
sed -n '/apply-patches: added patch 4/,/apply-patches: applied/p' "$evidence/build.log" | sed -E 's/^#[0-9]+ [0-9.]+ //'
[ "$build" -eq 0 ] || { tail -n 150 "$evidence/build.log"; exit 1; }
id=$(docker create scratch-tar-stage) || exit 1
docker cp "$id:/out/tar" "$w/head-tar" && docker cp "$id:/out/tar.sha256" "$w/head-tar.sha256" && docker cp "$id:/out/openat2-enosys" "$w/openat2-enosys" || exit 1
docker rm "$id" > /dev/null
echo "head tar: $(sha256sum "$w/head-tar")"
cat "$w/head-tar.sha256"

echo "== main's tar"
img=cybermonklabs/legion-worker
layer=8feae26733f452bd51cfb75c86f14ecf80df3b2e9023a975bd0849cb65db872e
want_tar=b0b0adc7fb8f20d658b7be51d3b59b945de96c9e90312fd827b6badc52f72207
tok=$(curl -fsS "https://ghcr.io/token?scope=repository:$img:pull" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')
curl -fsSL -H "Authorization: Bearer $tok" -o "$w/layer.tgz" "https://ghcr.io/v2/$img/blobs/sha256:$layer" || exit 1
echo "$layer  $w/layer.tgz" | sha256sum --check --strict || exit 1
tar -xzf "$w/layer.tgz" -C "$w" usr/bin/tar && mv "$w/usr/bin/tar" "$w/main-tar" && rm -rf "$w/usr" "$w/layer.tgz"
echo "$want_tar  $w/main-tar" | sha256sum --check --strict || exit 1

export OPENAT2_ENOSYS=$w/openat2-enosys
"$OPENAT2_ENOSYS" probe
echo "== tar-stress.sh, $runs runs, $renamers renamers"
for which in main head; do
  sh "$stress" "$w/$which-tar" "$runs" "$renamers" "$which-runner" > "$evidence/$which-runner.log" 2>&1
  echo "$which on the runner: exit $?"
  grep -E '^tar-stress: ' "$evidence/$which-runner.log"
  docker run --rm -u 1000:1000 -e OPENAT2_ENOSYS=/w/openat2-enosys -v "$w:/w:ro" \
    -v "$root/packages/daemon/docker/tar:/t:ro" "$alpine" \
    sh /t/tar-stress.sh "/w/$which-tar" "$runs" "$renamers" "$which-alpine" > "$evidence/$which-alpine.log" 2>&1
  echo "$which in the tar stage's Alpine image: exit $?"
  grep -E '^tar-stress: ' "$evidence/$which-alpine.log"
done
echo "tar stage mirrors: done"
