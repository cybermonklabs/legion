set -euo pipefail
S="$TMPDIR/impl/compare"; P="$S/packages/envoy/internal/dispatch/pmdoc"; L="$TMPDIR/impl/planted2"; B="$TMPDIR/impl/built"
rm -rf "$L" "$P/gen-planted2"; mkdir -p "$L/gen"
python3 -I - "$P/parse.go" "$L/reader-parse.go" <<'PY'
import sys
src,dst=sys.argv[1:]; s=open(src).read(); a='Level: Some(float64(current.Level))'; assert s.count(a)==1
open(dst,'w').write(s.replace(a,'Level: Some(float64(min(current.Level, 1)))'))
PY
printf '{"Replace":{"%s":"%s"}}' "$P/parse.go" "$L/reader-parse.go" > "$L/reader.json"
(cd "$P" && GOWORK=off GOFLAGS=-p=1 GOMAXPROCS=2 go test -tags testhooks -overlay "$L/reader.json" -c -o "$L/reader.test" .)
git -C "$S" archive efc50e79c9 packages/envoy/internal/dispatch/pmdoc/gen | tar -x -C "$L" --strip-components=5
cp -a "$L/gen" "$P/gen-planted2"; cp -a "$P/gen/node_modules" "$P/gen-planted2/node_modules"
run() {
  local name=$1 head=$2 status=0
  echo "=== $name"
  PMDOC_DIFF_SHARDS=1 bash "$P/gen-planted2/differential.sh" --base-build "$B/base" --head-test "$head" --out "$L/$name" > "$L/$name.out" 2>&1 || status=$?
  cut -c1-330 "$L/$name.out"
  echo "exit=$status"
}
run reader "$L/reader.test"
python3 -I - "$P/gen-planted2/engine.ts" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read(); a='return { pm: engine.parseMarkdown(markdown).toJSON() };'
assert s.count(a)==1
open(p,'w').write(s.replace(a,'return { pm: JSON.parse(JSON.stringify(engine.parseMarkdown(markdown).toJSON()).replaceAll(/"level":[2-6]/g, \'"level":1\')) };'))
PY
run editor "$B/head.test"
rm -rf "$P/gen-planted2"
