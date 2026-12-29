import json
from pathlib import Path, PurePosixPath
import sys


def inspect_paths(bundle, requested):
    if not requested:
        raise ValueError('0 requested labels')
    files = sorted(bundle.rglob('go-cases.jsonl'))
    usable = set()
    for label in sorted(requested):
        package, name = label.removeprefix('//').rsplit(':', 1)
        suffix = (PurePosixPath(package) / name / 'test.outputs/casecap/go-cases.jsonl').parts
        copies = [p for p in files if p.parts[-len(suffix):] == suffix]
        cases = 0
        complete = 0
        for copy in copies:
            data = [json.loads(line) for line in copy.read_bytes().splitlines()]
            cases += sum('case' in row for row in data)
            if data and data[-1] == {'complete': True} and any('case' in row for row in data[:-1]):
                complete += 1
        print(f'{label}: {len(copies)} clock files, {cases} raw case records, {complete} complete copies', flush=True)
        if complete:
            usable.add(label)
    print(f'{len(files)} enumerated clock files, {len(usable)} of {len(requested)} requested labels have a complete clock', flush=True)
    if missing := requested - usable:
        raise ValueError('missing a complete case-cap clock for ' + ', '.join(sorted(missing)))


if __name__ == '__main__':
    try:
        directory = Path(sys.argv[1])
        manifest, = directory.rglob('proof.json')
        proof = json.loads(manifest.read_text())
        print('Control artifact termination', proof.get('termination'), 'execution status', proof.get('execution_status'))
        inspect_paths(manifest.parent, set(proof['labels']))
    except ValueError as exc:
        sys.exit(f'UNKNOWN: {exc}')
