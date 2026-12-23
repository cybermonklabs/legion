import os
import subprocess
import sys

E = '/work/src/packages/envoy'
D = E + '/internal/dispatch/delivery/'
A = E + '/internal/dispatch/api/'
DSN = os.environ.get('DISPATCH_TEST_DATABASE_URL') or 'postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable'
env = dict(os.environ, DISPATCH_TEST_DATABASE_URL=DSN, BROKER_TEST_DATABASE_URL=DSN, GOFLAGS='-p=4')
HELD = 'TestALoadAtGitHubsCapIsHeldForTheSettleHourOnlyForAFailureOtherThanItsEnd'
TURN = 'TestTheProcessLoadsOneHistoryAtGitHubsCapAtATime'
LEAVES = 'TestAReadThatLeavesALoadLeavesItReading'
KEPT = 'TestALoadThatEndsLeavesTheNextLoadOnlyWhatItDidNotRead'
WIDTH = 'TestALoadReadsAtItsOwnWidth'
CUT = 'TestACutWritersReadLeavesItsLoadOfAHistoryPastGitHubsCapReading'
READONLY = 'TestAReadOnlyResultsReadAtGitHubsCapStartsNoLoad'
EIGHT = 'TestEightWritersWaitingOnALoadAtGitHubsCapLeaveItToRun'
SPARE = 'TestAResultsReadSparesAHistoryAtGitHubsCapItCouldNotReadForTheSettleHour'

mutants = [
    ("the read that refuses a history at the cap", D + 'commit_history.go',
     '\t\tmessages, loadID, err = options.memo.historyAtCap(ctx, read, options.fills)\n',
     '\t\tmessages, loadID, err = nil, "", fmt.Errorf("refused at the cap: %w", errHistoryTooLong)\n',
     [('delivery', 'TestAResultsReadCreditsAHistoryPastGitHubsCapFromItsOldestCommits/a_results_read', '300s')]),
    ("a refusal at the cap taken for that read alone", D + 'commit_history.go',
     ' || errors.Is(err, errNoCountPastCap) || errors.Is(err, errPastCapNeedsResultsRead)\n',
     ' || errors.Is(err, errNoCountPastCap)\n',
     [('delivery', 'TestAReconcilePassAsksNothingOfAHistoryPastGitHubsCapThatItCannotRead', '300s')]),
    ('a moment on a stamp of a history not read', D + 'pull_request_heads.go',
     '\tif HistoryNotReadYet(r.incompleteErr) {\n', '\tif false && HistoryNotReadYet(r.incompleteErr) {\n',
     [('api', 'TestAResultsReadTakesAnIssuesOwnHeadAtGitHubsCapThatAReconcileLeftToIt', '600s')]),
]

only = sys.argv[1:]
rows = {}
for mutant in mutants:
    for pkg, run, limit in mutant[4]:
        rows.setdefault(pkg, set()).add(run.split('/')[0])
for pkg, names in (sorted(rows.items()) if not only else []):
    pattern = '^(' + '|'.join(sorted(names)) + ')$'
    r = subprocess.run(['go', 'test', '-count=1', '-timeout', '40m', '-v', '-run', pattern, './internal/dispatch/' + pkg + '/'], cwd=E, env=env, capture_output=True, text=True)
    text = r.stdout + r.stderr
    top = [l for l in text.splitlines() if l.startswith('--- ') or l.startswith('ok') or l.startswith('FAIL') or 'SKIP' in l or '_test.go:' in l and 'storetest' not in l]
    print('== head:', pkg, pattern, '| exit', r.returncode, flush=True)
    print('\n'.join(x[:300] for x in top[:80]), flush=True)
for mutant in mutants:
    name, path, old, new, runs = mutant[:5]
    extra = mutant[5] if len(mutant) > 5 else None
    if only and name not in only:
        continue
    src = open(path).read()
    assert src.count(old) == 1, name
    try:
        mutated = src.replace(old, new)
        if extra:
            assert mutated.count(extra[0]) == 1, name
            mutated = mutated.replace(extra[0], extra[1])
        open(path, 'w').write(mutated)
        for pkg, run, limit in runs:
            pattern = '^' + run.replace('/', '$/') if '/' in run else '^' + run + '$'
            r = subprocess.run(['go', 'test', '-count=1', '-timeout', limit, '-v', '-run', pattern, './internal/dispatch/' + pkg + '/'],
                               cwd=E, env=env, capture_output=True, text=True)
            out = [l for l in (r.stdout + r.stderr).splitlines()
                   if (l.strip().startswith('--- FAIL') or l.strip().startswith('--- PASS') or '_test.go:' in l or 'cannot' in l or 'undefined' in l or 'declared' in l or 'panic:' in l)
                   and 'storetest' not in l and 'by a writer,' not in l and 'by a read-only' not in l and 'asked GitHub map' not in l]
            built = not any(w in (r.stdout + r.stderr) for w in ('[build failed]', '[setup failed]', 'declared and not used', 'undefined:'))
            print('== mutant:', name, '|', pkg, run, '| exit', r.returncode, '| built' if built else '| BUILD FAILED', flush=True)
            print('\n'.join(x[:300] for x in out[:14]), flush=True)
    finally:
        open(path, 'w').write(src)
