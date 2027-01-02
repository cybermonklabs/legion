#!/usr/bin/env bash
# sched.sh <branch suffix> <product> <driver commit> <matrix file>: runs schedules of a driver on a product, on GitHub's machines
# matrix file lines: name|host|base|version|env|cases|bridge commit (empty: the product's own)
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612
name=$1; P=$(git -C $W rev-parse "$2^{commit}"); V=$(git -C $W rev-parse "$3^{commit}"); M=$4; B=scratch/INFRA-8612-tester-$name; d=$T/sched-$name; mkdir -p $d
TR=$'Legion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'
export GIT_INDEX_FILE=$d/index; rm -f "$GIT_INDEX_FILE"
git -C $W read-tree "$P"
sel='(^|/)host-records[^/]*(/|$)'
{ git -C $W ls-files -- scripts/e2e | grep -E "$sel" | sed 's/^/0 0000000000000000000000000000000000000000\t/' || true
  git -C $W ls-tree -r "$V" -- scripts/e2e | awk -F'\t' -v s="$sel" '$2 ~ s {split($1,a," "); print a[1]" "a[3]"\t"$2}'; } | git -C $W update-index --index-info
git -C $W show ":scripts/e2e/lib/host-records-stack.sh" > $d/stack.sh
python3 - "$d/stack.sh" <<'K'
import sys
p=sys.argv[1]; s=open(p).read()
old='    ln -s "../../../skills/$name" "$skill"\n'; new='    [ ! -L "$source/packages/claude-envoy/skills/$name" ] || ln -s "../../../skills/$name" "$skill"\n'
if new not in s:
    assert s.count(old)==1; s=s.replace(old,new)
open(p,'w').write(s)
K
git -C $W update-index --cacheinfo "100755,$(git -C $W hash-object -w $d/stack.sh),scripts/e2e/lib/host-records-stack.sh"
C1=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$P" -m "test(e2e): the driver of ${V:0:8} on ${P:0:8} (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
python3 - "$C1" "$B" "$M" "$d/wf.yaml" <<'P'
import sys,re,os
c,b,m,out=sys.argv[1:]; s=open('/legion/scratch/tmp/tester/gh/tester.yaml').read()
s=s[:s.index('\n  mutants:')]+'\n'
rows=''
for l in open(m):
    l=l.strip()
    if not l or l[0]=='#': continue
    n,h,base,ver,env,cases,bridge=(l+'|').split('|')[:7]
    rows+="          - { name: '%s', ref: '%s', host: %s, base: '%s', version: '%s', extra: '%s', cases: '%s', bridge: '%s' }\n"%(n,c,h,base,ver,env,cases,bridge)
i=s.index('        include:\n'); j=s.index('    env:\n      BASE:')
s=s[:i]+'        include:\n'+rows+s[j:]
s=re.sub(r"BASE: '[0-9a-f]{40}'","BASE: ${{ matrix.base }}\n      VERSION: ${{ matrix.version }}\n      EXTRA: ${{ matrix.extra }}",s)
s=s.replace('scratch/INFRA-8612-tester-gh',b).replace('3859ec58894f6330482b84972589cb4519ca97be',c)
s=s.replace('--host "$HOST_KIND"','--host "$HOST_KIND" ${VERSION:+--claude-version "$VERSION"}').replace('[ "${c%%/*}" = upgrade ] && base=$BASE','base=$BASE')
s=s.replace('          export TESTER_SCALE=2000\n','          for e in $EXTRA; do export "$e"; done\n')
s=s.replace('      - name: Drive the packed hosts\n',"""      - name: Build the named listener beside the current programs
        if: matrix.bridge != ''
        run: |
          b=$RUNNER_TEMP/bins; mkdir -p "$b"
          go -C packages/envoy build -o "$b/natsd" ./internal/testnats/cmd/natsd
          go -C packages/envoy build -o "$b/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
          go -C packages/envoy build -o "$b/calloutd" ./internal/testnats/cmd/calloutd
          go -C packages/envoy build -tags testhooks -o "$b/envoy-dispatch" ./cmd/dispatch
          go -C packages/envoy build -o "$b/dev-oidc-issuer" ./cmd/dev-oidc-issuer
          git fetch -q --filter=blob:none origin '${{ matrix.bridge }}'
          git worktree add --detach "$RUNNER_TEMP/bridge" '${{ matrix.bridge }}'
          test "$(git -C "$RUNNER_TEMP/bridge" rev-parse HEAD)" = '${{ matrix.bridge }}'
          go -C "$RUNNER_TEMP/bridge/packages/envoy" build -ldflags '-X main.presenceIntervalBuild=2s' -o "$b/envoy-listener" ./cmd/listener
          go -C "$RUNNER_TEMP/bridge/packages/daemon" build -o "$b/legion" ./cmd/legion
          sha256sum "$b"/*
      - name: Drive the packed hosts
""",1)
rm_stack = '            rm -rf -- "$d/stack"\n'
assert s.count(rm_stack) == 1
s = s.replace(rm_stack, """            if [ "$HOST_KIND" = pi ] && [ -f "$d/stack/pi/pi-rig.json" ]; then
              mkdir -p "$d/packed-digests"
              cp "$d/stack/pi/pi-rig.json" "$d/stack/pi/omp-version.txt" "$d/stack/pi/head/plugin.sha256" "$d/stack/binaries.sha256" "$d/packed-digests/" || status=1
              sha256sum "$d/stack/pi/head/plugin/dist/envoy.js" "$d/stack/pi/omp/bin/omp" > "$d/packed-digests/loaded.sha256" || status=1
            fi
""" + rm_stack)
if os.environ.get('TESTER_LISTENER_LINES') == '1':
    s = s.replace(rm_stack, """            for log in "$d"/stack/logs/*listener*.log "$d"/stack/logs/dispatch.log; do
              [ -f "$log" ] || continue
              { grep -h -i -E 'session_id|missing|expir|consumer|deliver|intent|warn|error' "$log" || true; } | sed -E 's/eyJ[A-Za-z0-9_.-]+/<token>/g; s/([Bb]earer )[^" ]+/\\1<token>/g; s/(token|secret|password|credential)([a-z_]*"?[=:] ?"?)[^", ]+/\\1\\2<masked>/gi' > "$d/$(basename "$log").lines" || status=1
            done
            for log in "$d"/stack/logs/build-*.log; do
              [ -s "$log" ] || continue
              { grep -v 'go: downloading' "$log" || true; } | tail -40 | cut -c1-400 > "$d/$(basename "$log").tail"
            done
""" + rm_stack)
omp_run = os.environ.get('TESTER_OMP_RUN')
if omp_run:
    assert omp_run.isdigit()
    anchor = '      - name: Build the named listener beside the current programs\n'
    assert s.count(anchor) == 1
    s = s.replace(anchor, """      - name: Fetch the unreleased Oh My Pi that the rig pins
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          d=$RUNNER_TEMP/omp-build; mkdir -p "$d"
          gh run download %s -R cybermonklabs/oh-my-pi -n mise-linux-x64 -D "$d"
          (cd "$d" && ls -la && sha256sum *.tar.gz)
          archive=$(ls "$d"/*linux-x64.tar.gz)
          test "$(grep -c . <<<"$archive")" = 1
          echo "HOST_RECORDS_PI_OMP_ARCHIVE=$archive" >> "$GITHUB_ENV"
""" % omp_run + anchor, 1).replace("permissions:\n  contents: read\n", "permissions:\n  contents: read\n  actions: read\n", 1)
qualifier = os.environ.get('TESTER_RUNNER_QUALIFIER')
if qualifier:
    body = open(qualifier).read()
    step = '      - name: Qualify this exact driver before any host starts\n        run: |\n'
    step += ''.join('          '+line+'\n' for line in body.splitlines())
    anchor = '      - name: Build the named listener beside the current programs\n'
    assert s.count(anchor) == 1
    s = s.replace(anchor, step+anchor, 1)
    s += '''      - if: always()
        uses: actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
        with:
          name: qualification-${{ matrix.name }}
          path: ${{ runner.temp }}/resume-driver-qualification/
          retention-days: 7
'''
open(out,'w').write(s)
P
git -C $W update-index --add --cacheinfo "100644,$(git -C $W hash-object -w $d/wf.yaml),.github/workflows/tester-schedules.yaml"
C2=$(git -C $W commit-tree "$(git -C $W write-tree)" -p "$C1" -m "ci(e2e): run the tester's schedules $name (INFRA-8612 tester, scratch)"$'\n\n'"$TR")
unset GIT_INDEX_FILE; rm -f $d/index; echo "driver on product $C1, workflow $C2"
if [ "${TESTER_PREPARE_ONLY:-0}" = 1 ]; then
  printf 'Prepared only: %s at %s\n' "$B" "$C2"
  exit 0
fi
git -C "$W" push origin "$C2:refs/heads/$B"; date -u +%T
