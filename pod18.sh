#!/usr/bin/env bash
# pod18.sh <joined head of B> scope [dry]: the release's schedule in a pod on that head itself, with the new daemon's taskScope beside the claim in each start command
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; D=/legion/scratch/tmp/infra8612.qSP3vY/merge
A=a42a01bc43a6fd2a63a8c226335e6c8e3605a841; B=$1
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'; G=$(git -C $W rev-parse --absolute-git-dir); L=scripts/e2e/lib
mkdir -p $T/pod18; export GIT_INDEX_FILE=$T/pod18/index
put() { git -C $W update-index --add --cacheinfo "$1,$(git -C $W hash-object -w "$2"),$3"; }
tok=$(curl -fsS --max-time 20 --retry 3 --retry-all-errors "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull&service=ghcr.io" | jq -r .token)
dig=; for tag in $(gh release list -R cybermonklabs/legion --limit 60 --json tagName --jq '.[]|select(.tagName|test("^legion-v"))|.tagName'); do
  dig=$(curl -sSI --max-time 20 --retry 3 -H "Authorization: Bearer $tok" -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json' "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/${tag#legion-v}" | tr -d '\r' | awk 'tolower($1)=="docker-content-digest:"{print $2}'); [ -n "$dig" ] && break; done
[[ $dig =~ ^sha256:[0-9a-f]{64}$ ]]; IMG=ghcr.io/cybermonklabs/legion-worker@$dig; echo "today's release $tag $dig"
make() { # <tree> <parent> <name>
  rm -f "$GIT_INDEX_FILE"; git -C $W read-tree "$1"
  (cd $D && git --git-dir="$G" --work-tree="$D" add -A -- ':(glob)scripts/e2e/**/host-records*' ':(glob)scripts/e2e/testdata/host-records-claude/**')
  if ! git -C $W grep -q --cached -e '"--reads"' -e '--reads' -- packages/claude-envoy/scripts/build.ts; then
    git -C $W show ":$L/host-records-stack.sh" | sed 's# --reads "$dest/build-reads.json"##' > $T/pod18/stack.sh; ! grep -q -- '--reads' $T/pod18/stack.sh; put 100755 $T/pod18/stack.sh $L/host-records-stack.sh
  fi
  git -C $W show ":$L/host-records-options.ts" > $T/pod18/options.ts; git -C $W show ":$L/host-records-scenarios.ts" > $T/pod18/scenarios.ts; git -C $W show ":$L/host-records-host.ts" > $T/pod18/host.ts
  python3 - <<'P'
import re
T='/legion/scratch/tmp/tester/pod18/'
def sub(f,a,b):
    s=open(T+f).read(); assert s.count(a)==1,(f,a,s.count(a)); open(T+f,'w').write(s.replace(a,b))
own='"old-launcher-saves"' in open(T+'options.ts').read()
sub('options.ts','  { case: "lost-record", name: "old-pod-saves"','  { case: "lost-record", name: "launcher-rollout", placement: ["pod"], base: true },\n  { case: "lost-record", name: "launcher-return", placement: ["pod"], base: true },\n  { case: "lost-record", name: "old-launcher-saves", placement: ["pod"] },\n  { case: "lost-record", name: "kept-volume", placement: ["pod"] },\n  { case: "lost-record", name: "kept-volume-rewritten", placement: ["pod"] },\n  { case: "lost-record", name: "kept-volume-before-the-rewrite", placement: ["pod"] },\n  { case: "lost-record", name: "kept-volume-unsaved-rewrite", placement: ["pod"] },\n  { case: "lost-record", name: "kept-volume-torn", placement: ["pod"] },\n  { case: "lost-record", name: "kept-volume-torn-and-saved", placement: ["pod"] },\n  { case: "lost-record", name: "long-unsaved", placement: ["pod"] },\n  { case: "lost-record", name: "long-unsaved-slow", placement: ["pod"] },\n  { case: "lost-record", name: "old-pod-saves"')
sub('scenarios.ts','import { pastedCards } from "./host-records-pasted-cards";','import { launcherReturn, launcherRollout } from "./host-records-launcher-rollout";\nimport { keptVolume, longUnsaved } from "./host-records-kept-volume";\nimport { oldLauncherSaves } from "./host-records-old-launcher";\nimport { pastedCards } from "./host-records-pasted-cards";')
sub('scenarios.ts','        case "old-pod-saves":','        case "launcher-rollout":\n          await launcherRollout(this, host);\n          break;\n        case "launcher-return":\n          await launcherReturn(this, host);\n          break;\n        case "kept-volume":\n          await keptVolume(this, host, "ahead");\n          break;\n        case "kept-volume-rewritten":\n          await keptVolume(this, host, "rewritten");\n          break;\n        case "kept-volume-before-the-rewrite":\n          await keptVolume(this, host, "before-the-rewrite");\n          break;\n        case "kept-volume-unsaved-rewrite":\n          await keptVolume(this, host, "unsaved-rewrite");\n          break;\n        case "kept-volume-torn":\n          await keptVolume(this, host, "torn");\n          break;\n        case "kept-volume-torn-and-saved":\n          await keptVolume(this, host, "torn-and-saved");\n          break;\n        case "long-unsaved":\n          await longUnsaved(this, host);\n          break;\n        case "long-unsaved-slow":\n          await longUnsaved(this, host, 5 * 1024 * 1024);\n          break;\n        case "old-launcher-saves":\n          await oldLauncherSaves(this, host);\n          break;\n        case "old-pod-saves":')
sc=open(T+'scenarios.ts').read()
imp='import { oldLauncherSaves } from "./host-records-old-launcher";\n'; case='        case "old-launcher-saves":\n          await oldLauncherSaves(this, host);\n          break;\n'
if sc.count(imp)==2: sc=sc.replace(imp,'',1)
if sc.count(case)==2: sc=sc.replace(case,'',1)
assert sc.count(imp)==1 and sc.count(case)==1; open(T+'scenarios.ts','w').write(sc)
if own:
    s=open(T+'options.ts').read(); l='  { case: "lost-record", name: "old-launcher-saves", placement: ["pod"] },\n'; assert s.count(l)==2; open(T+'options.ts','w').write(s.replace(l,'',1))
sub('host.ts','      claim: this.run,\n','      claim: this.run,\n      taskScope: true,\n')
sub('host.ts','  localKeeper = false;\n','  localKeeper = false;\n  /** A directory of the node that holds a pod\'s configuration, and outlives the pod. */\n  keptConfig?: string;\n')
sub('host.ts','              { name: "driver", configMap: { name } },\n','              { name: "driver", configMap: { name } },\n              ...(this.keptConfig === undefined\n                ? []\n                : [\n                    { name: "session", emptyDir: {} },\n                    { name: "kept", hostPath: { path: this.keptConfig, type: "Directory" } },\n                  ]),\n')
sub('host.ts','                  { name: "driver", mountPath: "/driver", readOnly: true },\n','                  { name: "driver", mountPath: "/driver", readOnly: true },\n                  ...(this.keptConfig === undefined\n                    ? []\n                    : [\n                        { name: "session", mountPath: "/proof/session" },\n                        { name: "kept", mountPath: "/proof/session/config" },\n                      ]),\n')
P
  for f in claude-handled pi-handled; do
    if git -C $W show ":$L/host-records-$f.ts" | grep -q digestOfWords && ! git -C $W grep -q --cached 'digestOfWords' -- packages/envoy-client/src/host; then
      git -C $W show ":$L/host-records-$f.ts" | sed -e '/^import { digestOfWords }/d' -e 's/wordsDigest: digestOfWords(/words: (/' > $T/pod18/$f.ts; put 100644 $T/pod18/$f.ts $L/host-records-$f.ts
    fi
  done
  put 100644 $T/pod18/host.ts $L/host-records-host.ts; put 100644 $T/host-records-kept-volume.ts $L/host-records-kept-volume.ts
  put 100644 $T/pod18/options.ts $L/host-records-options.ts; put 100644 $T/pod18/scenarios.ts $L/host-records-scenarios.ts; put 100644 $T/host-records-old-launcher.ts $L/host-records-old-launcher.ts; put 100644 $T/host-records-launcher-rollout.ts $L/host-records-launcher-rollout.ts
  local c1; c1=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$2" -m "test(e2e): an old pod's launcher saves nothing over its replacement, on $3 (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
  python3 - "$c1" "scratch/INFRA-8612-tester-pod-$3" "$IMG" <<'P'
import sys
c,b,img=sys.argv[1:]; K='"lost-record --schedule kept-volume%s"'; SEL={'scope':'"lost-record --schedule launcher-rollout --base-image %s"'%img,'kept-b6':' '.join(K%x for x in ('','-rewritten','-before-the-rewrite','-unsaved-rewrite','-torn','-torn-and-saved')),'release-b6':' '.join('"lost-record --schedule %s --base-image %s"'%(x,img) for x in ('launcher-rollout','launcher-return'))+' "lost-record --schedule old-launcher-saves"','torn-b3':' '.join(K%x for x in ('-torn','-torn-and-saved')),'kept-b3':' '.join(K%x for x in ('','-rewritten','-before-the-rewrite','-unsaved-rewrite'))+' "lost-record --schedule long-unsaved" "lost-record --schedule long-unsaved-slow"','long-main':' '.join(K%x for x in ('-before-the-rewrite','-unsaved-rewrite'))+' '+' '.join('"lost-record --schedule %s"'%x for x in ('long-unsaved','long-unsaved-slow')),'long-new-b':' '.join('"lost-record --schedule %s"'%x for x in ('long-unsaved','long-unsaved-slow')),'rewrite-main':' '.join(K%x for x in ('-before-the-rewrite','-unsaved-rewrite')),'kept-new-b':' '.join(K%x for x in ('','-rewritten','-before-the-rewrite','-unsaved-rewrite')),'release-new-b':' '.join('"lost-record --schedule %s --base-image %s"'%(x,img) for x in ('launcher-rollout','launcher-return'))+' "lost-record --schedule old-launcher-saves"'}; s=open('/legion/scratch/tmp/tester/pod.yaml').read()
s=s.replace('988ba57919610cf47144b3caa79e7ba6a484cac6',c).replace('scratch/INFRA-8612-tester-pod-988ba579',b).replace('name: Early Claude pod conformance','name: Tester pod trial',1)
i=s.index('      - name: Check local keeper and Claude before the image build'); j=s.index('      - name: Read candidate build stamps')
s=s[:i]+'''      - name: Build the driver's programs
        run: |
          b=$RUNNER_TEMP/startup-evidence/stack/bin; mkdir -p "$b"
          go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
          go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
          go -C packages/envoy build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
          go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
          go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
          go -C packages/daemon build -o "$b/legion" ./cmd/legion

'''+s[j:]
a='for selection in '; i=s.index(a); j=s.index('; do',i); s=s[:i]+a+''+SEL[b.rsplit('-pod-')[-1]]+''+s[j:]
s=s.replace('name=${words[0]}','name=${words[2]}').replace('grep -E "^(PASS|FAIL) " "$log" || tail -n 40 "$log"','grep -E "^(PASS|FAIL|REFUSED|LIST) " "$log" || tail -n 60 "$log"')
open('/legion/scratch/tmp/tester/pod18/wf.yaml','w').write(s)
P
  put 100644 $T/pod18/wf.yaml .github/workflows/host-records-early-kind.yaml
  local c2; c2=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$c1" -m "ci(e2e): run one pod schedule on $3 (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
  echo "$3 $c1 $c2" >> $T/pod18/refs
}
: > $T/pod18/refs
B=$(git -C $W rev-parse "$B^{commit}"); make "$B^{tree}" "$B" scope
unset GIT_INDEX_FILE
while read -r n c1 c2; do
  X=$(mktemp -d); git -C $W archive $c1 scripts packages/envoy-client packages/dispatch/e2e packages/contracts packages/pi-shared packages/claude-envoy .omp-pin | tar -x -C $X; ln -s $D/node_modules $X/node_modules
  if ! bun build --target=bun --packages=external --outdir=$X/out $X/scripts/e2e/host-records-relay.ts $X/scripts/e2e/lib/host-records-agent.ts > $X/log 2>&1; then echo "$n DOES NOT LOAD"; grep -E 'error|No matching' $X/log | head; rm -rf $X; exit 1; fi
  echo "$n loads: $(grep -c 'long-unsaved-slow' $X/out/host-records-relay.js 2>/dev/null)"; rm -rf $X
  for f in $(git -C $W grep -hoE 'from "\.\./\.\./\.\./packages/[^"]+"' $c1 -- 'scripts/e2e/lib/host-records*.ts' | sed 's/from "..\/..\/..\///;s/"//' | sort -u); do git -C $W cat-file -e $c1:$f.ts 2>/dev/null || git -C $W cat-file -e $c1:$f 2>/dev/null || echo "$n LACKS $f"; done; ${3:+echo WOULD} git -C $W push -f origin "$c2:refs/heads/scratch/INFRA-8612-tester-pod-$n" 2>&1 | tail -1; done < $T/pod18/refs
cat $T/pod18/refs; date -u +%T
