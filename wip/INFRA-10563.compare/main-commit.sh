set -euo pipefail
# main-commit.sh <count>: a scratch commit on part four that judges main alone and prints each form's faults
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
G=packages/envoy/internal/dispatch/pmdoc/gen; index="$TMPDIR/impl/scratch2.index"; rm -f "$index"; export GIT_INDEX_FILE=$index; git read-tree pr4
put() { git update-index --cacheinfo "$1,$(git hash-object -w --stdin),$2"; }
git show pr4:$G/BUILD.bazel | sed -e "s/^    \"400\",\$/    \"$1\",/" -e 's/deadline = 60,/deadline = 280,/' -e 's/size = "small",/size = "medium",/' | put 100644 $G/BUILD.bazel
{ git show pr4:.bazelrc; echo 'build --repo_env=GITHUB_REF=refs/heads/main'; } | put 100644 .bazelrc
git show pr4:$G/differential.sh | python3 -I -c '
import sys
s=sys.stdin.read(); a="cat \"$out/said\"\n"; assert s.count(a)==1
js="""const rows=(await Bun.file(process.argv[1]).text()).split("\\n").filter(Boolean).map((l)=>JSON.parse(l)); const texts=(await Bun.file(process.argv[2]).text()).split("\\n").filter(Boolean).map((l)=>JSON.parse(l).id.replace(/:\\d+$/,"")); const own=(r)=>r.head.id.replace(/:\\d+$/,""); const all=Map.groupBy(texts,(t)=>t); for(const [form,drawn] of all){ if(form.startsWith("corpus")) continue; const mine=rows.filter((r)=>own(r)===form); const ids=new Set(mine.map((r)=>r.head.id)); const kinds=Map.groupBy(mine,(r)=>r.kind); const short=mine.map((r)=>JSON.stringify(r.head.doc??r.head.md)).sort((a,b)=>a.length-b.length)[0]; console.log("@@ "+JSON.stringify([form,drawn.length,ids.size,Object.fromEntries([...kinds].map(([k,v])=>[k,v.length])),short?.slice(0,300)])); }"""
s=s.replace(a,a+"bun -e \x27"+js+"\x27 \"$out/report.jsonl\" \"$corpus\"\n")
sys.stdout.write(s)' > "$TMPDIR/impl/m/main-differential.sh"
bash -n "$TMPDIR/impl/m/main-differential.sh"; put 100755 $G/differential.sh < "$TMPDIR/impl/m/main-differential.sh"
tree=$(git write-tree); unset GIT_INDEX_FILE; rm -f "$index"
printf 'Scratch: both parts on main alone, with %s new texts and a count for each form\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' "$1" | git commit-tree "$tree" -p pr4 | tee "$TMPDIR/impl/main-trial"
