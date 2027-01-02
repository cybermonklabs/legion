set -euo pipefail
mkdir -p /work/out $TMPDIR/ff
curl -fsSL -o $TMPDIR/ff.tar.xz https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2027-01-01-12-40/ffmpeg-n8.1.4-55-g7a270aa3e4-linux64-gpl-8.1.tar.xz
echo "739b008add494213900858a797762db9391e815de48af2bdcd082545f0d8011f  $TMPDIR/ff.tar.xz" | sha256sum -c -
tar -xJf $TMPDIR/ff.tar.xz -C $TMPDIR/ff --strip-components=1
export PATH=$TMPDIR/ff/bin:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/install.log 2>&1
(cd packages/contracts && bun run gen:go && bun run gen:api) > /work/out/gen.log 2>&1
(cd packages/dispatch && bun run build:web) > /work/out/web.log 2>&1
rc=0
for name in broadcast-and-replies answer-an-ask legion-issue-journey; do
  echo "== $name"
  bun docs/site/media/walkthrough.ts $name 2>&1 | tee /work/out/$name.log || rc=1
  cp docs/site/public/media/videos/$name.* /work/out/ || true
done
cp -r docs/site/media/.work/failed-shots /work/out/ 2>/dev/null || true
exit $rc
