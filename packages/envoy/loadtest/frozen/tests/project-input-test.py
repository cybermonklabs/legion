import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent


def invoke(script, output, environment):
    arguments = ['fixture-job', str(output)] if script.endswith('cloudlog.sh') else [str(output)]
    return subprocess.run(['bash', str(tools / script), *arguments], env=environment,
                          text=True, capture_output=True, timeout=30)


with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    commands = work / 'bin'
    commands.mkdir()
    calls = work / 'calls.jsonl'
    fake = commands / 'fake'
    fake.write_text('''#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

name, arguments = Path(sys.argv[0]).name, sys.argv[1:]
record = {"command": name, "arguments": arguments}
body = None
if name == "curl" and "https://logging.googleapis.com/v2/entries:list" in arguments:
    body = json.load(sys.stdin)
    record["body"] = body
with open(os.environ["CALLS"], "a") as output:
    output.write(json.dumps(record) + "\\n")
if name == "curl":
    if any("metadata.google.internal" in value for value in arguments):
        print(json.dumps({"access_token": "not-a-secret-example"}))
    elif body is not None:
        mode, page = os.environ.get("MODE", "pages"), body.get("pageToken", "")
        if mode == "none":
            print('{}')
        elif body["orderBy"] == "timestamp desc":
            print(json.dumps({"nextPageToken": "pod-next"} if not page else {"entries": [{"resource": {"labels": {"pod_name": "pod-a"}}}]}))
        elif not page:
            print(json.dumps({"entries": [{"textPayload": "one"}, {"jsonPayload": {"message": "two"}}], "nextPageToken": "log-next"}))
        elif mode == "error":
            print(json.dumps({"error": {"code": 429, "status": "RESOURCE_EXHAUSTED"}}))
        else:
            print(json.dumps({"entries": [{"textPayload": "three"}]}))
    elif any("cloudquotas.googleapis.com" in value for value in arguments):
        print(json.dumps({"dimensionsInfos": [{"dimensions": {"region": "us-west1", "vm_family": "N4D"}, "details": {"value": 100}}]}))
    elif any("monitoring.googleapis.com" in value for value in arguments):
        def series(project, value):
            return {"resource": {"labels": {"project_id": project}}, "metric": {"labels": {"vm_family": "N4D"}}, "points": [{"value": {"int64Value": value}, "interval": {"endTime": "2026-01-01T00:00:00Z"}}]}
        print(json.dumps({"timeSeries": [series(os.environ["GKE_PROJECT"], 7), series("example-unrelated-project", 99)]}))
    else:
        sys.exit(96)
elif name == "gcloud":
    if arguments[:3] == ["container", "clusters", "describe"]:
        print(json.dumps({"autopilot": {"enabled": True}, "autoscaling": {"resourceLimits": []}, "nodePools": []}))
    elif arguments[:3] == ["compute", "regions", "describe"]:
        print(json.dumps({"quotas": []}))
    else:
        sys.exit(97)
elif name == "kubectl":
    print(json.dumps({"items": [], "spec": {"resourceGroups": [{"flavors": [{"name": "fixture-flavor", "resources": []}]}], "priorities": [], "clusters": []}}))
else:
    sys.exit(98)
''')
    fake.chmod(0o755)
    for name in ('curl', 'kubectl', 'gcloud'):
        (commands / name).symlink_to(fake)
    environment = {key: value for key, value in os.environ.items() if key != 'GKE_PROJECT'}
    environment.update(PATH=str(commands) + os.pathsep + os.environ['PATH'], TMPDIR=str(work), CALLS=str(calls))
    environment.pop('MODE', None)
    scripts = ('inputs/fill-jobs/cloudlog.sh', 'quotas.sh')
    for missing in (None, ''):
        rejected = {**environment}
        if missing is not None:
            rejected['GKE_PROJECT'] = missing
        for index, script in enumerate(scripts):
            output = work / ('absent-' + str(index) + ('-unset' if missing is None else '-empty'))
            result = invoke(script, output, rejected)
            assert result.returncode != 0 and 'GKE_PROJECT' in result.stderr, result.stdout + result.stderr
            assert not output.exists() and not calls.exists(), script
    for project in ('example-project-alpha', 'example-project-beta'):
        configured = {**environment, 'GKE_PROJECT': project}
        for mode in ('pages', 'error', 'none'):
            calls.unlink(missing_ok=True)
            output = work / (project + '-' + mode + '.log')
            result = invoke(scripts[0], output, {**configured, 'MODE': mode})
            records = [json.loads(line) for line in calls.read_text().splitlines()]
            bodies = [record['body'] for record in records if 'body' in record]
            assert all(body['resourceNames'] == ['projects/' + project] for body in bodies)
            assert all('fixture-job' in body['filter'] for body in bodies)
            assert not any(record['command'] != 'curl' for record in records)
            if mode == 'none':
                assert result.returncode == 1 and not output.exists(), result.stdout + result.stderr
                assert len(bodies) == 1
            else:
                assert [body.get('pageToken') for body in bodies] == [None, 'pod-next', None, 'log-next']
                assert [body['pageSize'] for body in bodies] == [1, 1, 1000, 1000]
                assert [body['orderBy'] for body in bodies] == ['timestamp desc', 'timestamp desc', 'timestamp asc', 'timestamp asc']
                expected = ['one', '{"message":"two"}']
                if mode == 'pages':
                    assert result.returncode == 0, result.stdout + result.stderr
                    expected.append('three')
                else:
                    assert result.returncode == 3 and 'RESOURCE_EXHAUSTED' in result.stderr, result.stdout + result.stderr
                assert output.read_text().splitlines() == expected
        calls.unlink()
        output = work / (project + '-quotas')
        result = invoke(scripts[1], output, configured)
        assert result.returncode == 0, result.stdout + result.stderr
        records = [json.loads(line) for line in calls.read_text().splitlines()]
        cloud = [record['arguments'] for record in records if record['command'] == 'gcloud']
        assert cloud == [['container', 'clusters', 'describe', 'dispatch', '--location', 'us-west1', '--project', project, '--format=json'],
                         ['compute', 'regions', 'describe', 'us-west1', '--project', project, '--format=json']]
        urls = [value for record in records if record['command'] == 'curl' for value in record['arguments'] if value.startswith('https://')]
        assert urls == ['https://cloudquotas.googleapis.com/v1/projects/' + project + '/locations/global/services/compute.googleapis.com/quotaInfos/CPUS-PER-VM-FAMILY-per-project-region',
                        'https://monitoring.googleapis.com/v3/projects/' + project + '/timeSeries']
        assert (output / 'family-usage.tsv').read_text() == 'N4D\t7\t2026-01-01T00:00:00Z\n'
        assert 'GCE us-west1 cpus_per_vm_family N4D limit=100 used=7 free=93' in result.stdout
        assert any(record['command'] == 'kubectl' for record in records)
    override = work / 'reader.sh'
    override.write_text('#!/usr/bin/env bash\nprintf "override-done\\n" > "$2"\n')
    override.chmod(0o755)
    for mode in ('unset', 'empty', 'configured', 'override'):
        calls.unlink(missing_ok=True)
        active = work / ('poller-' + mode)
        active.mkdir()
        (active / 'run.conf').write_text('LABEL=fixture\nKEEP_ONLY=1\n')
        (active / 'manifest.jsonl').write_text('{}\n')
        (active / 'submitted.jsonl').write_text(json.dumps({'id': 'fixture', 'job': 'fixture-job', 'log': 'cloudlog', 'end_re': '^three$' if mode != 'override' else '^override-done$'}) + '\n')
        (active / 'submitter.done').touch()
        (active / 'copy-bucket.sha256').write_text(hashlib.sha256(b'example-frozen-bucket').hexdigest() + '\n')
        before = {path.name: path.read_bytes() for path in active.iterdir()}
        settings = {**environment, 'COPY_BUCKET': 'example-frozen-bucket', 'POLL_SECONDS': '0'}
        settings.pop('CLOUDLOG', None)
        if mode == 'empty':
            settings.update(GKE_PROJECT='', CLOUDLOG='')
        elif mode == 'configured':
            settings['GKE_PROJECT'] = 'example-project-alpha'
        elif mode == 'override':
            settings['CLOUDLOG'] = str(override)
        result = subprocess.run(['bash', str(tools / 'poller.sh'), str(active)], env=settings,
                                text=True, capture_output=True, timeout=30)
        if mode in ('unset', 'empty'):
            assert result.returncode != 0 and 'GKE_PROJECT' in result.stderr, result.stdout + result.stderr
            assert not calls.exists()
            assert before == {path.name: path.read_bytes() for path in active.iterdir()}
        else:
            assert result.returncode == 0, result.stdout + result.stderr
            end = json.loads((active / 'ends/fixture-job.json').read_text())
            assert end['log']['whole'] is True
            records = [json.loads(line) for line in calls.read_text().splitlines()]
            assert any(record['command'] == 'kubectl' for record in records)
            bodies = [record['body'] for record in records if 'body' in record]
            if mode == 'configured':
                assert bodies and all(body['resourceNames'] == ['projects/example-project-alpha'] for body in bodies)
            else:
                assert not any(record['command'] in ('curl', 'gcloud') for record in records)
                assert (active / 'keep/fixture-job/pod.log').read_text() == 'override-done\n'

print('PASS project-input-test: missing project refuses before files or calls; two configured projects reach paged log bodies and quota CLI/URLs; pagination/error behavior retained')
