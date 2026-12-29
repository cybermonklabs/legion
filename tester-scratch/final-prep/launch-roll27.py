import base64,json,os,shlex,subprocess,sys
from pathlib import Path
head,base=sys.argv[1:3]
work=Path('/legion/scratch/tmp/infra9586-tester-next-XAoNBp'); folder=work/'final'/head[:8]; folder.mkdir(parents=True,exist_ok=True)
script=work/'roll-join.py'; remote='/work/tmp/roll-join.py'; payload=base64.b64encode(script.read_bytes()).decode()
command='set -euo pipefail; mkdir -p /work/tmp; printf %s '+shlex.quote(payload)+' | base64 -d > '+remote+'; python3 '+remote+' '+shlex.quote(head)+' '+shlex.quote(base)
args=['/opt/legion-remote-test/legion-remote-test.sh','--ref',head,'--class','build-nosandbox-spot','--cpus','8','--mem','24Gi','--work-disk','60Gi','--artifacts','/work/tester-proof','--small-artifacts','--title','INFRA-9586 joined roll and control27 once','--out',str(folder/'roll27.log'),'--tail','80','--sh',command]
(folder/'roll27.command.json').write_text(json.dumps(args,indent=2)); print('START roll27',head,base,flush=True)
with (folder/'roll27.launch').open('w') as output:
    result=subprocess.run(args,env=dict(os.environ,LEGION_REMOTE_TEST_SRC_BUNDLE='off'),stdout=output,stderr=subprocess.STDOUT)
print('END roll27',result.returncode,folder/'roll27.launch',flush=True)
raise SystemExit(result.returncode)
