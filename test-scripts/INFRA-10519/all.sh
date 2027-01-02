#!/usr/bin/env bash
# all.sh <build> <first port> [control]: the checks and the event cases at a head, one server at a time. With "control", both checks on the older build, last.
set -u
K=$(cd "$(dirname "$0")" && pwd); export RIG=${RIG:-$TMPDIR/rig-10519}; b=$1 p=$2 o=$RIG/out/$1-$2; mkdir -p "$o"
s=$RIG/builds/$b; [ -x "$s/stackout/bin/dispatch" ] && [ ! -e "$s/a.tgz" ] || { echo "the build $b is not unpacked: wait for build.sh to end"; exit 1; }
bun -e 'for (let i = +process.argv[1], e = i + 10; i < e; i++) try { Bun.listen({ hostname: "127.0.0.1", port: i, socket: { data() {} } }).stop(true) } catch { console.log("port " + i + " is taken: give another first port"); process.exit(1) }' "$p" || exit 1
r() { local n=$1; shift; timeout 1500 bun "$K/$1" "${@:2}" >"$o/$n.txt" 2>&1; echo "== $n: exit $?"; cut -c1-700 "$o/$n.txt"; }
if [ "${3:-}" != control ]; then
  r close close.mjs "close-$p" "$b" head "$p" "close_$p"
  r settings settings.mjs "settings-$p" "$b" head $((p + 4)) "settings_$p"
  r kept kept.mjs "kept-$p" "$b" head $((p + 8)) "kept_$p" grants
else
  r settings settings.mjs "settings-$p" "$b" previous "$p" "settings_$p"
  r close close.mjs "close-$p" "$b" previous $((p + 4)) "close_$p"
fi
