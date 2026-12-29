import json
import re
import subprocess


def compare(inspected, actual):
    assert all(re.fullmatch(r'[0-9a-f]{40}', sha) for sha in (inspected, actual))
    if inspected == actual:
        return
    paths = ('.github/workflows/test-target.yaml', '.github/workflows/test-target-run.yaml',
             '.github/scripts/test-target.py', '.github/actions/setup-bazel')
    fields = [f's{group}{i}: object(expression:"{sha}:{path}") {{ oid }}'
              for group, sha in enumerate((inspected, actual)) for i, path in enumerate(paths)]
    query = 'query { repository(owner:"cybermonklabs",name:"legion") { ' + ' '.join(fields) + ' } }'
    command = ['/work/infra9347/bin/ghx', 'api', 'graphql', '-f', 'query=' + query]
    raw = subprocess.check_output(command, cwd='/work/src/legion', text=True)
    data = json.loads(raw[raw.index('{'):])
    assert not data.get('errors'), data.get('errors')
    entries = data['data']['repository']
    assert len(entries) == 8 and all(entries.values()), entries
    assert all(entries[f's0{i}']['oid'] == entries[f's1{i}']['oid'] for i in range(len(paths))), entries
    print(f'Actual workflow {actual} matched all four previously inspected objects at {inspected}', flush=True)
