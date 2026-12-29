from datetime import datetime
import json
import subprocess
import sys

GH = ['/work/infra9347/bin/ghx', '-R', 'cybermonklabs/legion']
REPO = '/work/src/legion'


def read_step(run, attempt, workflow):
    raw = subprocess.check_output([*GH, 'run', 'view', run, '--attempt', attempt, '--json', 'jobs,headSha'], cwd=REPO, text=True)
    metadata = json.loads(raw[raw.index('{'):])
    assert metadata['headSha'] == workflow, metadata['headSha']
    steps = [(job, step) for job in metadata['jobs'] for step in job['steps'] if step['name'] == 'Test exact labels']
    if len(steps) != 1:
        raise ValueError(f'found {len(steps)} Test exact labels steps and 0 verified case clocks')
    job, step = steps[0]
    elapsed = (datetime.fromisoformat(step['completedAt']) - datetime.fromisoformat(step['startedAt'])).total_seconds()
    step_info = {'job': job['databaseId'], 'job_conclusion': job['conclusion'], **step, 'seconds': elapsed}
    if job['status'] != 'completed' or job['conclusion'] in {'timed_out', 'cancelled'} or step['status'] != 'completed' or (
            step['conclusion'] not in {'success', 'failure'}) or not 0 < elapsed < 1200:
        raise ValueError(f'0 verified case clocks; Test exact labels did not complete within its 20-minute bound: {step_info}')
    return step_info


if __name__ == '__main__':
    try:
        print(read_step(*sys.argv[1:]))
    except ValueError as exc:
        sys.exit(f'UNKNOWN: {exc}')
