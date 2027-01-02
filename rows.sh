set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
mkdir -p /work/tmp/in && tar -C /work/tmp/in -xzf fmt.tgz
for n in quiet clear relay wake held; do
  (cd /work/tmp/in/$n && find . -type f | sed 's#^\./##' | sort) > /work/tmp/files
  while read -r f; do mkdir -p $(dirname $f); cp /work/tmp/in/$n/$f $f; done < /work/tmp/files
  xargs bunx biome check --write < /work/tmp/files > /dev/null 2>&1
  xargs bunx biome check --max-diagnostics=none < /work/tmp/files > /work/tmp/o 2>&1; echo "CTL $n left exit $?"; grep -E '^packages/[^ ]+ (lint|format|assist)|^Found' /work/tmp/o | cut -c1-200 | sed 's/^/CTL    /'
  rm -rf /work/tmp/p; mkdir -p /work/tmp/p/a /work/tmp/p/b
  while read -r f; do mkdir -p /work/tmp/p/a/$(dirname $f) /work/tmp/p/b/$(dirname $f); cp /work/tmp/in/$n/$f /work/tmp/p/a/$f; cp $f /work/tmp/p/b/$f; done < /work/tmp/files
  echo "PAT $n $(cd /work/tmp/p && diff -ruN a b | gzip -9 | base64 -w0) END" | fold -w 180; echo
  git checkout -q -- . ; git clean -fdq packages
done
