# all2.sh <name>: the overlay on nb/base in a Job: renews the fixtures and Go's dump, then types, every editor test, Go's tests with Bun's answers, the comparison
export LEGION_REMOTE_TEST_MIRROR=$TMPDIR/re/mirror.git; cd $TMPDIR/re; name=$1
c=$2; echo "commit $c"
T=packages/envoy/internal/dispatch/doctext
cmd="/work/bin/rt-npm-cache bun install --frozen-lockfile >/dev/null 2>&1; S=/tmp/scratch; mkdir -p \$S/dump; mv packages/proof-editor/tests/scratch/* \$S/; rm -r packages/proof-editor/tests/scratch; cp \$S/given.json \$S/dump/; "
cmd+="(cd packages/envoy; echo UPDATE; go test -tags testhooks -count=1 ./internal/dispatch/doctext -run TestTheGoCopyAnswersAsTheFixturesSay -update 2>&1 | tail -3; git diff -U0 -- internal/dispatch/doctext/testdata | grep '^[-+]' | cut -c1-200 | head -60; echo FIXTURE \$(gzip -9c internal/dispatch/doctext/testdata/server-text.json | base64 -w0)); "
cmd+="cp \$S/dump_test.go $T/dump_test.go; cp \$S/given.json $T/testdata/given.json; (cd packages/envoy; go test -tags testhooks -count=1 -run TestDumpGo -v ./internal/dispatch/doctext/ > \$S/dump.txt 2>&1; grep -v DUMP \$S/dump.txt | tail -5; grep -o 'DUMP [A-Za-z0-9+/=]*' \$S/dump.txt | cut -c6- | tr -d '\n' | base64 -d | gunzip > \$S/dump/go.jsonl; wc -l \$S/dump/go.jsonl; echo GODUMP \$(gzip -9c \$S/dump/go.jsonl | base64 -w0)); rm $T/dump_test.go $T/testdata/given.json; "
cmd+="(cd packages/proof-editor; echo TYPES; bun run typecheck 2>&1 | tail -30; bun scripts/build-engine-bundle.ts --out engine.js && bun scripts/engine-answers.ts --engine engine.js --out answers/answers.json ../envoy/internal/dispatch/doctext/testdata/server-text.json; mkdir -p ../envoy/internal/dispatch/doctext/editorcode/answers; cp answers/answers.json ../envoy/internal/dispatch/doctext/editorcode/answers/; echo TESTS; timeout 1100 bun test --timeout 60000 tests 2>&1 | grep -v '^(pass)' | cut -c1-400 > /tmp/t; grep -n '(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail' /tmp/t | head -80; tail -200 /tmp/t); "
cmd+="(cd packages/envoy; echo GO; go vet -tags testhooks ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc/ ./cmd/dispatch/ 2>&1 | head -40; go test -tags testhooks -count=1 ./internal/dispatch/doctext/... 2>&1 | cut -c1-900 | head -300); "
cmd+="for p in open cell empty kinds alone; do echo \"== \$p\"; PKGS=\$PWD/packages timeout 300 bun \$S/\$p.ts 2>&1 | cut -c1-600; done; "
cmd+="export PKGS=\$PWD/packages CMP=\$S; for p in 0 1 2 3 4 5 6 7; do OUT=\$S/out\$p.json PART=\$p/8 SHOW=0 bun \$S/cmp.ts > \$S/log\$p 2>&1 & done; wait; tail -q -n 2 \$S/log*; echo CAUSES; bun \$S/merge.ts \$S/out?.json"
timeout 3000 "$LEGION_REMOTE_TEST" --ref "$c" --out "$TMPDIR/re/$name.log" --tail 5 --cpus 8 --mem 40Gi --title "INFRA-8402 the editor's reading, whole suite" --sh "$cmd" > "$name.run" 2>&1; echo "exit $?"
python3 - "$name" <<'P'
import base64,gzip,re,sys
s=open(sys.argv[1]+".log",errors="replace").read()
for word,out in (("FIXTURE","nb/server-text.json"),("GODUMP","dump/go.jsonl")):
    m=re.search(word+" ([A-Za-z0-9+/=]{100,})",s)
    if m: open(out,"wb").write(gzip.decompress(base64.b64decode(m[1]))); print(word,"written")
s=re.sub(r"\x1b\[[0-9;]*m","",s); s=re.sub(r"(FIXTURE|GODUMP) [A-Za-z0-9+/=]{100,}",r"\1",s)
open(sys.argv[1]+".txt","w").write(s)
P
tail -2 $name.run | cut -c1-200; sed -n '/^UPDATE/,/^FIXTURE/p' $name.txt | cut -c1-200 | head -50; grep -n "error TS\|^--- FAIL\|^FAIL\|^ok\|(fail)\| pass$\| fail$\|vet: \|^#\|\.go:[0-9]*:[0-9]*:" $name.txt | cut -c1-260 | head -60
sed -n '/^CAUSES/,$p' $name.txt | grep "^ *[0-9][0-9]* [a-z]" | grep -v "^ *[0-9]* \(sent\|stored\) " | cut -c1-120
