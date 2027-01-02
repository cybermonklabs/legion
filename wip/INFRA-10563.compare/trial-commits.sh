set -euo pipefail
# trial-commits.sh <count> <branch or name=commit>...: a scratch merge of each repair with part four, which prints each fault
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
PART=${PART:-pr4}; G=packages/envoy/internal/dispatch/pmdoc/gen; count=$1; shift; : > "${TRIALS:=$TMPDIR/impl/trials}"
index="$TMPDIR/impl/scratch.index"
for b in "$@"; do
  case $b in *=*) H=$(git rev-parse "${b#*=}^{commit}"); b=${b%%=*} ;; *) H=$(git rev-parse "origin/legion/INFRA-10563.$b") ;; esac
  if ! T=$(git merge-tree --write-tree --name-only "$H" $PART 2>&1); then echo "$b $H CONFLICT"; echo "$T" | sed -n 2,14p; continue; fi
  rm -f "$index"; export GIT_INDEX_FILE=$index; git read-tree "$T"
  blob=$(git show "$T:$G/BUILD.bazel" | sed -e "s/^    \"400\",\$/    \"$count\",/" -e 's/deadline = 60,/deadline = 280,/' -e 's/size = "small",/size = "medium",/' | git hash-object -w --stdin); git update-index --cacheinfo "100644,$blob,$G/BUILD.bazel"
  blob=$(git show "$T:$G/differential.sh" | python3 -I -c '
import sys
s=sys.stdin.read(); a="cat \"$out/said\"\n"; assert s.count(a)==1
s=s.replace(a,a+"""bun -e '"'"'const rows=(await Bun.file(process.argv[1]).text()).split("\\n").filter(Boolean).map((l)=>JSON.parse(l)); const key=(r)=>JSON.stringify(r.head.doc??r.head.md); rows.sort((a,b)=>(a.state===b.state?key(a).length-key(b).length:a.state<b.state?1:-1)); for(const r of rows.slice(0,500)) console.log("@@ "+JSON.stringify([r.state,r.kind,r.head.id,r.head.doc??r.head.md,{server:r.head.text,page:r.head.written?.text,refusal:r.head.refusal.slice(0,200),written:r.head.written?.refusal?.slice(0,200)}]).slice(0,1500));'"'"' "$out/report.jsonl"\n""")
sys.stdout.write(s)' | git hash-object -w --stdin); git update-index --cacheinfo "100755,$blob,$G/differential.sh"
  tree=$(git write-tree); unset GIT_INDEX_FILE; rm -f "$index"
  C=$(printf 'Scratch: the comparison of both parts on %s, with %s new texts\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' "$b" "$count" | git commit-tree "$tree" -p "$H" -p $PART)
  echo "$b $H $C $(git merge-base "$C" origin/main)" | tee -a "$TRIALS"
done
