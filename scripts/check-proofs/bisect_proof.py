import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

COMMIT = re.compile(r'[0-9a-f]{40}\Z')
DIGEST = re.compile(r'[0-9a-f]{64}\Z')
DECISIVE_FAILURES = {'TREATMENT_RED', 'TARGET_RED', 'CONTROL_STAYS_GREEN', 'CONTROL_WRONG_FAILURE'}
TOOLCHAIN_FILES = ['.bazelversion', '.bun-version', '.github/ci-tools.yaml']
RUNNER = Path(__file__).with_name('check_proofs.py').resolve()


def find_transition(revisions, measure):
    low, high = 0, len(revisions) - 1
    observed = {}

    def probe(index):
        sha = revisions[index]
        observed[sha] = measure(sha)
        return observed[sha]

    def report(outcome, **fields):
        return {'outcome': outcome, 'observed': observed,
                'untested': [sha for sha in revisions if sha not in observed], **fields}

    if probe(low) != 'pass':
        return report('inconclusive', indeterminate_head=revisions[low])
    if probe(high) != 'fail':
        return report('inconclusive', indeterminate_head=revisions[high])
    while high - low > 1:
        middle = (low + high) // 2
        verdict = probe(middle)
        if verdict == 'pass':
            low = middle
        elif verdict == 'fail':
            high = middle
        else:
            return report('inconclusive', indeterminate_head=revisions[middle])
    return report('found', passing_head=revisions[low], failing_head=revisions[high])


def git(root, *args):
    return subprocess.check_output(['git', *args], cwd=root, text=True).strip()


def revisions_between(root, good, bad):
    history = git(root, 'rev-list', '--first-parent', bad).splitlines()
    if good == bad or good not in history:
        raise ValueError('The passing commit must precede the failing commit on its first-parent history')
    return list(reversed(history[:history.index(good) + 1]))


def test_revision(args, root, worktree, sha, scratch):
    output = args.out / 'candidates' / sha
    output.mkdir(parents=True, exist_ok=True)

    def indeterminate(reason):
        (output / 'unconfirmed.json').write_text(json.dumps({'head': sha, 'reason': reason}) + '\n')
        return None

    if git(root, 'diff', '--name-only', args.bad, sha, '--', *TOOLCHAIN_FILES):
        return indeterminate('The checked-out tool pins differ from the configured runner')
    try:
        git(worktree, 'checkout', '--quiet', '--detach', sha)
        base = git(worktree, 'rev-parse', 'HEAD^')
        snapshots = scratch / sha
        command = [sys.executable, '-I', 'bazel/stage-change-base.py', base, str(snapshots), '--fetch-missing-blobs']
        subprocess.run(command, cwd=worktree, check=True)
        if args.bun:
            subprocess.run(['bun', 'install', '--frozen-lockfile'], cwd=worktree, check=True)
        env = os.environ | {'LEGION_BASE_SHA': base, 'LEGION_BASE_SNAPSHOTS': str(snapshots)}
        env.pop('GITHUB_STEP_SUMMARY', None)
        command = [sys.executable, '-I', '-u', str(RUNNER), 'run', args.check, '--map', str(args.map),
                   '--patch-root', str(args.patch_root), '--out', str(output)]
        result = subprocess.run(command, cwd=worktree, env=env)
        receipt = json.loads((output / f'{args.check}.json').read_text())
        if receipt['head'] != sha or receipt.get('input_digest') != args.input_digest:
            return indeterminate('The proof receipt identifies different inputs')
        if (result.returncode, receipt['outcome']) == (0, 'passed'):
            return 'pass'
        if ((result.returncode, receipt['outcome']) == (1, 'failed') and receipt['reason'] in DECISIVE_FAILURES and
                all(issue['reason'] in DECISIVE_FAILURES for issue in receipt['issues'])):
            return 'fail'
        return indeterminate(receipt.get('reason') or 'No definitive proof result')
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        return indeterminate(str(error))


def summarize(check, transition):
    lines = [f'### Bisect `{check}`', '']
    if transition['outcome'] == 'found':
        lines.append(f"The proof passed at `{transition['passing_head']}` and failed at its child `{transition['failing_head']}`.")
    else:
        lines.append(f"No transition established. The isolated proof at `{transition['indeterminate_head']}` did not give the required result.")
    if transition['untested']:
        lines.extend(['', 'Untested by this bisect', '', *(f'- `{sha}`' for sha in transition['untested'])])
    return '\n'.join(lines) + '\n'


def main():
    parser = argparse.ArgumentParser(description='Find an adjacent first-parent transition for one complete check proof.')
    parser.add_argument('check')
    parser.add_argument('--good', required=True)
    parser.add_argument('--bad', required=True)
    parser.add_argument('--input-digest', required=True)
    parser.add_argument('--map', type=Path, required=True)
    parser.add_argument('--patch-root', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    parser.add_argument('--bun', action='store_true')
    args = parser.parse_args()
    if not (COMMIT.fullmatch(args.good) and COMMIT.fullmatch(args.bad) and DIGEST.fullmatch(args.input_digest)):
        parser.error('Use full commit SHA values and the receipt input digest')
    if not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_-]*', args.check):
        parser.error('Invalid check ID')
    root = Path(git(Path.cwd(), 'rev-parse', '--show-toplevel'))
    args.map, args.patch_root, args.out = args.map.resolve(), args.patch_root.resolve(), args.out.resolve()
    if args.out.is_relative_to(root) or git(root, 'rev-parse', 'HEAD') != args.bad:
        parser.error('Use the exact failing checkout and an evidence directory outside it')
    revisions = revisions_between(root, args.good, args.bad)
    with tempfile.TemporaryDirectory(prefix='bisect-check-proof-', dir=os.environ.get('RUNNER_TEMP')) as directory:
        scratch = Path(directory)
        worktree = scratch / 'src'
        git(root, 'worktree', 'add', '--quiet', '--detach', str(worktree), args.bad)
        try:
            transition = find_transition(revisions, lambda sha: test_revision(args, root, worktree, sha, scratch))
        finally:
            git(root, 'worktree', 'remove', '--force', str(worktree))
    transition.update(check_id=args.check, input_digest=args.input_digest, previous_pass=args.good, latest_failure=args.bad)
    summary = summarize(args.check, transition)
    (args.out / 'transition.json').write_text(json.dumps(transition, indent=2) + '\n')
    (args.out / 'transition.md').write_text(summary)
    if destination := os.environ.get('GITHUB_STEP_SUMMARY'):
        with Path(destination).open('a', encoding='utf-8') as stream:
            stream.write(summary)
    print(summary, end='')
    return int(transition['outcome'] != 'found')


if __name__ == '__main__':
    sys.exit(main())
