set -euo pipefail
# third-main-commit.sh <count> <commit>: a scratch commit on <commit> (the third part on main) that judges main alone with new texts and prints each fault
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
G=packages/envoy/internal/dispatch/pmdoc/gen; index="$TMPDIR/impl/scratch3.index"; rm -f "$index"; export GIT_INDEX_FILE=$index; git read-tree "$2"
put() { git update-index --cacheinfo "$1,$(git hash-object -w --stdin),$2"; }
git show "$2:$G/BUILD.bazel" | sed -e "s/^    \"400\",\$/    \"$1\",/" -e 's/deadline = 60,/deadline = 280,/' -e 's/size = "small",/size = "medium",/' | put 100644 $G/BUILD.bazel
{ git show "$2:.bazelrc"; echo 'build --repo_env=GITHUB_REF=refs/heads/main'; } | put 100644 .bazelrc
git show "$2:$G/differential.sh" | python3 -I -c '
import sys
s=sys.stdin.read(); a="""bun "$gen/judge.ts" "${judge[@]}" "$out"\n"""; assert s.endswith(a)
js="""const rows=(await Bun.file(process.argv[1]).text()).split("\\n").filter(Boolean).map((l)=>JSON.parse(l)); const seen=new Map(); rows.sort((a,b)=>a.head.md.length-b.head.md.length); for(const r of rows){ const k=r.state+r.kind; seen.set(k,(seen.get(k)??0)+1); if(seen.get(k)>40) continue; console.log("@@ "+JSON.stringify([r.state,r.kind,r.head.id,r.head.md,{server:r.head.text,parse:r.head.parseRefusal.slice(0,200),refusal:r.head.refusal.slice(0,200)}]).slice(0,1500)); }"""
s=s[:-len(a)]+"status=0\n"+a[:-1]+" || status=$?\nbun -e \x27"+js+"\x27 \"$out/report.jsonl\"\nexit \"$status\"\n"
sys.stdout.write(s)' > "$TMPDIR/impl/third-differential.sh"
bash -n "$TMPDIR/impl/third-differential.sh"; put 100755 $G/differential.sh < "$TMPDIR/impl/third-differential.sh"
tree=$(git write-tree); unset GIT_INDEX_FILE; rm -f "$index"
printf 'Scratch: the third part on main alone, with %s new texts and each fault printed\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' "$1" | git commit-tree "$tree" -p "$2"
