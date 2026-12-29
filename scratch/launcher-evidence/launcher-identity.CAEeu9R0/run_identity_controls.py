import json
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent
OLD = ROOT / 'legion-testpg.before'
NEW = Path('/work/worktrees/legion/infra9347-launcher-evidence/packages/daemon/docker/legion-testpg')


def main():
    arms = (('wrong-server', OLD, 'requested_sql', True), ('wrong-server', NEW, 'requested_sql', False),
            ('bind-holder', OLD, 'result', 'none'), ('bind-holder', NEW, 'result', None))
    receipts = []
    for case, script, field, expected in arms:
        namespace = ['unshare', '--map-root-user', '--mount', '--propagation', 'private'] if case == 'bind-holder' else []
        command = [*namespace, sys.executable, '-I', '-B', str(ROOT / 'reset_identity_controls.py'), case, str(script)]
        if case == 'wrong-server':
            command.extend(['--fixture', str(ROOT / 'wrong-server-ngyfpdsj')])
        result = subprocess.run(command, capture_output=True, text=True, timeout=260)
        print(result.stdout, end='', flush=True)
        print(result.stderr, end='', flush=True)
        rows = [json.loads(line) for line in result.stdout.splitlines() if line.startswith('{')]
        assert rows and all(row['case'] == case and row['packing'] == 'alone' for row in rows), result
        if script == OLD:
            assert result.returncode == 1 and rows[0][field] == expected, result
            assert (rows[0]['sibling_sql'] is False if case == 'wrong-server'
                    else len(rows) == 2 and all(row[field] == 'none' for row in rows)), rows
        else:
            assert result.returncode == 0, result
            if case == 'wrong-server':
                assert rows[0][field] is expected and rows[0]['sibling_sql'] is True, rows
            else:
                assert len(rows) == 2 and all(row[field] == str(row['holder']) for row in rows), rows
        receipts.extend({'arm': 'before' if script == OLD else 'after', **row} for row in rows)
    (ROOT / 'local-identity-controls.json').write_text(json.dumps(receipts, indent=2) + '\n')
    print('verified wrong-server red and green and both bind mount orientations', flush=True)


if __name__ == '__main__':
    main()
