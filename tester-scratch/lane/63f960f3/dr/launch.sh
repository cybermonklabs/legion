#!/usr/bin/env bash
# launch.sh <full head> <full main>: the drive of real listeners at that head, in one Job.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 M=$2; S=${H:0:8}; J=$W/jobs/$S; mkdir -p $J; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
python3 - $W $S <<'PY'
import hashlib,json,sys,urllib.parse,urllib.request
W,S=sys.argv[1:]; g=lambda u,d=None,h={}:json.load(urllib.request.urlopen(urllib.request.Request(u,data=d,headers=h),timeout=40))
tok=g('http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token',h={'Metadata-Flavor':'Google'})['access_token']
for f in('drive.sh','drive-remote.sh','tool.go','labelsall.sh'):
    b=open(f'{W}/dr/{f}','rb').read(); n=f'infra/INFRA-9586/tester-{S}/{f}'
    r=g('https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name='+urllib.parse.quote('in/'+n,safe=''),b,{'Authorization':'Bearer '+tok})
    open(f'{W}/jobs/{S}/{f}.ref','w').write(f"{n}#{r['generation']}@{hashlib.sha256(b).hexdigest()}\n")
PY
"$LEGION_REMOTE_TEST" --ref $H --input "drive.sh=$(cat $J/drive.sh.ref)" --input "drive-remote.sh=$(cat $J/drive-remote.sh.ref)" --input "tool.go=$(cat $J/tool.go.ref)" --input "labelsall.sh=$(cat $J/labelsall.sh.ref)" --input "labels-s3.sh=$(cat $J/labels-s3.sh.ref)" --input "s3.b64=$(cat $J/s3.b64.ref)" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/tester-proof --out $W/logs/$S-drive.log --tail 90 --sh "bash \"\$RT_INPUTS/drive-remote.sh\" $H $M" > $W/logs/$S-drive.launch 2>&1; echo "exit $?"
grep -aE '^(==|allow_batched|listener readyz| +20 20|built in|DRIVE|updated|the running|issue)|unpublished|^tester: |(S3|IMPORTS) DONE|LABELS|--- (PASS|FAIL)' $W/logs/$S-drive.log | cut -c1-220
