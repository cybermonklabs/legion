set -euo pipefail
S="$TMPDIR/impl/compare"; P="$S/packages/envoy/internal/dispatch/pmdoc"; L="$TMPDIR/impl/planted"; B="$TMPDIR/impl/built"
rm -rf "$L" "$P/gen-planted"; mkdir -p "$L"
plant() {
  python3 -I - "$P/$2" "$L/$1-$2" "$3" "$4" <<'PY'
import sys
src,dst,a,b=sys.argv[1:]; s=open(src).read(); assert s.count(a)==1,(s.count(a),a); open(dst,'w').write(s.replace(a,b))
PY
  printf '{"Replace":{"%s":"%s"}}' "$P/$2" "$L/$1-$2" > "$L/$1.json"
  (cd "$P" && GOWORK=off GOFLAGS=-p=1 GOMAXPROCS=2 go test -tags testhooks -overlay "$L/$1.json" -c -o "$L/$1.test" .)
}
run() {
  local name=$1 gen=$2 head=$3 status=0
  echo "=== $name"
  PMDOC_DIFF_SHARDS=1 bash "$P/$gen/differential.sh" --base-build "$B/base" --head-test "$head" --out "$L/$name" 2>&1 | cut -c1-260 || status=${PIPESTATUS[0]}
  echo "exit=$status"
}
plant reader parse.go 'Level: Some(float64(current.Level))' 'Level: Some(float64(min(current.Level, 3)))'
plant writer escape.go $'	case \'`\':\n		return true\n	case \'~\':\n' $'	case \'`\':\n		return false\n	case \'~\':\n		if offset == 0 {\n			panic("planted")\n		}\n'
run reader gen "$L/reader.test"
run writer gen "$L/writer.test"
cp -a "$P/gen" "$P/gen-planted"
python3 -I - "$P/gen-planted/engine.ts" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read(); a='return { pm: engine.parseMarkdown(markdown).toJSON() };'
assert s.count(a)==1
open(p,'w').write(s.replace(a,'return { pm: JSON.parse(JSON.stringify(engine.parseMarkdown(markdown).toJSON()).replaceAll(/"level":[456]/g, \'"level":3\')) };'))
PY
run editor gen-planted "$B/head.test"
rm -rf "$P/gen-planted"
