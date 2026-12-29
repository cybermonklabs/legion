#!/usr/bin/env bash
# launch-roll2.sh <full head on origin> <full base> <name>: the roll of two real builds with the id-raise case, in one Job.
set -euo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 B=$2 N=$3; S=${H:0:8}
python3 - $W $S <<'PY'
import hashlib,json,os,sys,urllib.parse,urllib.request
W,S=sys.argv[1:]; g=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=g('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']; os.makedirs(f'{W}/jobs/{S}',exist_ok=True)
for f in ('roll2-remote.sh','zz_raise.go.txt'):
    b=open(f'{W}/roll2/{f}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{f}'
    r=g('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),b,{'Authorization':'Bearer '+tok})
    open(f'{W}/jobs/{S}/{f}.ref','w').write(f"{n}#{r['generation']}@{hashlib.sha256(b).hexdigest()}\n")
PY
J=$W/jobs/$S
LEGION_REMOTE_TEST_SRC_BUNDLE=off "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-9586 #12926 two builds" --input "roll2-remote.sh=$(cat $J/roll2-remote.sh.ref)" --input "zz_raise.go.txt=$(cat $J/zz_raise.go.txt.ref)" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/tester-proof --out $W/logs/$S-roll-$N.log --tail 90 --sh "bash \"\$RT_INPUTS/roll2-remote.sh\" $H $B" > $W/logs/$S-roll-$N.launch 2>&1 || echo "exit $?"
grep -hE '^roll |^base build|the other build|sends: events|TWOBUILD|_test\.go:|stored as gs' $W/logs/$S-roll-$N.log | cut -c1-420
