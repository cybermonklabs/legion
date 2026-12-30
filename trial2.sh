#!/usr/bin/env bash
# trial2.sh <branch suffix> <product> <driver commit> <schedules...>: pod schedules on GitHub's machine; "base:" before one gives it today's release image
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612
name=$1; P=$(git -C $W rev-parse "$2^{commit}"); V=$(git -C $W rev-parse "$3^{commit}"); shift 3; B=scratch/INFRA-8612-tester-$name; d=$T/pod-$name; mkdir -p $d
tag=$(gh release list -R cybermonklabs/legion --limit 40 --json tagName --jq '[.[]|select(.tagName|test("^legion-v"))][0].tagName')
tok=$(curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull&service=ghcr.io" | jq -r .token)
dig=$(curl -fsSI -H "Authorization: Bearer $tok" -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json' "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/${tag#legion-v}" | tr -d '\r' | awk 'tolower($1)=="docker-content-digest:"{print $2}')
[[ $dig =~ ^sha256:[0-9a-f]{64}$ ]]; IMG=ghcr.io/cybermonklabs/legion-worker@$dig; echo "today's release $tag $dig"
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
export GIT_INDEX_FILE=$d/index; rm -f "$GIT_INDEX_FILE"; git -C $W read-tree "$P"
sel='(^|/)host-records[^/]*(/|$)'
{ git -C $W ls-files -- scripts/e2e | grep -E "$sel" | sed 's/^/0 0000000000000000000000000000000000000000\t/' || true
  git -C $W ls-tree -r "$V" -- scripts/e2e | awk -F'\t' -v s="$sel" '$2 ~ s {split($1,a," "); print a[1]" "a[3]"\t"$2}'; } | git -C $W update-index --index-info
git -C $W show ":scripts/e2e/host-records-pod-kind.sh" > $d/kind.sh
python3 - "$d/kind.sh" <<'K'
import sys
p=sys.argv[1]; s=open(p).read(); n=s.count('pg_isready -U postgres'); assert n==2,n
open(p,'w').write(s.replace('pg_isready -U postgres','pg_isready -h 127.0.0.1 -U postgres'))
K
git -C $W update-index --cacheinfo "100755,$(git -C $W hash-object -w $d/kind.sh),scripts/e2e/host-records-pod-kind.sh"
L=scripts/e2e/lib
for f in host-records-model.ts host-records-cut-command.ts; do git -C $W show ":$L/$f" > $d/$f; done
python3 - "$d" <<'K'
import sys
d=sys.argv[1]
def sub(f,a,b):
    p=d+'/'+f; s=open(p).read()
    if 'holdShell' in s and f.endswith('command.ts'): return
    assert s.count(a)==1,(f,a,s.count(a)); open(p,'w').write(s.replace(a,b))
if 'holdShell' not in open(d+'/host-records-model.ts').read():
    sub('host-records-model.ts','[...this.held].find(([each]) =>\n            this.working','[...this.held].find(([each]) =>\n            this.shells.has(each)\n              ? false\n              : this.working')
    sub('host-records-model.ts','  hold(marker: string): void {','  /** Keeps the shell command of `marker` from its end, and holds no request of the model that names it. */\n  holdShell(marker: string): void {\n    this.shells.add(marker);\n    this.hold(marker);\n  }\n  private readonly shells = new Set<string>();\n  hold(marker: string): void {')
    sub('host-records-cut-command.ts','  model.hold(mark);','  model.holdShell(mark);')
K
for f in host-records-model.ts host-records-cut-command.ts; do git -C $W update-index --cacheinfo "100644,$(git -C $W hash-object -w $d/$f),$L/$f"; done
C1=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$P" -m "test(e2e): the driver of ${V:0:8} on ${P:0:8} (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
python3 - "$C1" "$B" "$IMG" "$d/wf.yaml" "$@" <<'P'
import sys
c,b,img,out,*sch=sys.argv[1:]; s=open('/legion/scratch/tmp/tester/pod.yaml').read()
s=s.replace('988ba57919610cf47144b3caa79e7ba6a484cac6',c).replace('scratch/INFRA-8612-tester-pod-988ba579',b).replace('name: Early Claude pod conformance','name: Tester pod trial',1)
sel=[]
for x in sch:
    base=x.startswith('base:'); x=x.removeprefix('base:'); k,n=x.split('/'); sel.append(f'"{k} --schedule {n}'+(f' --base-image {img}' if base else '')+'"')
a='for selection in '; i=s.index(a); j=s.index('; do',i); s=s[:i]+a+' '.join(sel)+s[j:]
s=s.replace('name=${words[0]}','name=${words[2]}').replace('grep -E "^(PASS|FAIL) " "$log" || tail -n 40 "$log"','grep -E "^(PASS|FAIL|REFUSED) " "$log" || tail -n 60 "$log"')
open(out,'w').write(s)
P
git -C $W update-index --add --cacheinfo "100644,$(git -C $W hash-object -w $d/wf.yaml),.github/workflows/host-records-early-kind.yaml"
C2=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$C1" -m "ci(e2e): run pod schedules once, as a trial (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
unset GIT_INDEX_FILE; rm -f $d/index; echo "driver on product $C1, workflow $C2"
git -C $W push -f origin "$C2:refs/heads/$B" 2>&1 | tail -1; date -u +%T
