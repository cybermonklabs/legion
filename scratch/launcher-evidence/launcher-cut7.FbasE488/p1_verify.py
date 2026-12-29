import json
from pathlib import Path
import re
import runpy
import sys

root = Path(__file__).resolve().parent
reader = runpy.run_path('/work/.tmp/launcher-cut5.TPsm1mTS/race_result.py')
case_lines = reader['case_lines']
refs = json.loads((root / 'refs.json').read_text())
MOVE = 'TestPGDiskAResetMovesNothingAProcessStillHolds'
FOREIGN = 'TestPGDiskAResetWaitsForNoProcessOfAnotherMountNamespace'
GRANT = 'TestPGDiskUnderTheFloorResetsAServerThatAnswersAndNamesWhatItHeld'
EXPECT = {
    'p1a': [(MOVE, 'launcher_test_shard_8', r'testpg_disk_test\.go:660: with a process in .+ the reset moved the cluster:'),
            (GRANT, 'launcher_test_shard_3', r'testpg_disk_test\.go:423: the login .+ pg_signal_backend: "f"')],
    'p1b': [(FOREIGN, 'launcher_test', r'testpg_disk_test\.go:670: the reset waited for a process of another mount namespace:')],
}


def check(arm, case, text, failure, identity_source=None):
    lines = [line for subject, line in case_lines(text) if subject == case]
    matches = [line for line in lines if re.search(failure, line)]
    if len(matches) != 1 or not re.search(rf'(?m)^--- FAIL: {case} \(', text):
        raise ValueError(f'{case}: target assertion or FAIL verdict missing')
    if any('LC4 PLANT' in line and 'UNKNOWN' in line for line in lines):
        raise ValueError(f'{case}: plant reported UNKNOWN')
    witness = []
    if case == MOVE:
        event = re.compile(r'testpg_disk_test\.go:656: LC4 PLANT holders-none MOVED pid=(\d+) from="([^"]+)" cwd="([^"]+)" mnt="mnt:\[\d+\]" same_inode=true')
        witness = [line for line in lines if (m := event.search(line)) and int(m[1]) > 0
                   and m[3] in {m[2] + '.reset', m[2] + '.reset (deleted)'} and f'process in {m[2]} ' in matches[0]]
    elif case == FOREIGN:
        witness_line = identity_source['witness'] if identity_source else 665
        inode_text = ' same_inode=true' if identity_source else ''
        event = re.compile(rf'testpg_disk_test\.go:{witness_line}: LC4 PLANT holders-anyns COUNTED '
                           r'pid=(\d+) cwd="([^"]+)" test_mnt="(mnt:\[\d+\])" holder_mnt="(mnt:\[\d+\])"'
                           + inode_text)
        for line in lines:
            m = event.search(line)
            if m and int(m[1]) > 0 and m[3] != m[4] and any(
                    re.search(rf'reset: process {m[1]} \([^)]*\) still runs in {re.escape(m[2])} ', log) for log in lines):
                witness.append(line)
    elif case == GRANT:
        witness = [line for line in lines if 'testpg_disk_test.go:427: the reset\'s line:' in line and 'tpg_one' in line and 'tpg_two' in line]
    if len(witness) != 1:
        raise ValueError(f'{case}: found {len(witness)} matched witnesses')
    return matches[0].strip(), witness[0].strip()


def main(arm, folder=None, sha=None):
    sha = sha or refs[arm]
    identity_source = None
    expected = EXPECT[arm]
    round_name = folder.name.split('-', 1)[0] if folder else None
    if round_name in {'round7', 'round8'} and arm == 'p1b':
        identity_source = json.loads((root / f'{round_name}-p1b-source.json').read_text())
        assert identity_source['sha'] == sha
        expected = [(FOREIGN, 'launcher_test', rf'testpg_disk_test\.go:{identity_source["failure"]}: '
                     'the reset waited for a process of another mount namespace:')]
    if folder:
        proof_file, = folder.rglob('proof.json')
        proof = json.loads(proof_file.read_text())
        bundle = proof_file.parent
        prefix = '//packages/daemon/internal/launcher:'
        labels = {prefix + shard for shard in reader['SHARDS']}
        command = json.loads((bundle / 'command.json').read_text())
        assert proof['tested_sha'] == sha and f'--build_metadata=COMMIT_SHA={sha}' in command
        assert set(proof['labels']) == labels and labels <= set(command)
        results = [json.loads(line) for line in (bundle / 'bep.json').read_text().splitlines()]
        results = [r for r in results if r.get('id', {}).get('testResult', {}).get('label') in labels]
        assert len(results) == 8 and {r['id']['testResult']['label'] for r in results} == labels
        assert not any(r['testResult'].get('cachedLocally') or r['testResult'].get('executionInfo', {}).get('cachedRemotely') for r in results)
    for case, shard, failure in expected:
        if folder:
            path, = (bundle / 'test-reports').glob(f'**/{shard}/run-1-shard-1-attempt-1/test.log')
            kind = f'packed hosted {shard}'
        else:
            path = root / 'local-p1' / arm / 'test.log'
            kind = 'packed local' if arm == 'p1a' else 'alone local'
        data = path.read_text().translate({14: None, 15: None, 22: None})
        check_result = check(arm, case, data, failure, identity_source)
        print(f'{sha} {kind} {case}\n' + '\n'.join(check_result))


if __name__ == '__main__':
    try:
        main(sys.argv[1], Path(sys.argv[2]) if len(sys.argv) >= 3 else None, *sys.argv[3:])
    except (AssertionError, ValueError) as exc:
        sys.exit(f'UNKNOWN: {exc}')
