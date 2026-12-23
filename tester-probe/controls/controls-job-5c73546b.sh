set -u
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" GOFLAGS=-p=4
echo "TESTER head $(git rev-parse HEAD)"
R='^(TestAReconcilePassAsksNothingOfAHistoryPastGitHubsCapThatItCannotRead|TestTheProcessLoadsOneHistoryAtGitHubsCapAtATime)$'
(cd packages/envoy && go test -count=1 -timeout 20m -v -run '^TestDeliveryAndTheAPIHoldOneMemoOfWholeHistories$' ./cmd/dispatch/); echo "== head cmd/dispatch row exit=$?"
(cd packages/envoy && go test -count=1 -timeout 15m -v -run "$R" ./internal/dispatch/delivery/); echo "== head delivery rows exit=$?"
cat > /work/tmp/memo-job.py <<'PYEOF'
import os, subprocess

R = '/work/src/packages/envoy/'
ROW = 'TestDeliveryAndTheAPIHoldOneMemoOfWholeHistories'

CONTROLS = [
    ("a second memo for the API's Attributor, in buildAppContext", [(
        'cmd/dispatch/startup_application.go',
        '\tbuilt.CommitHistories = startup.attributor.CommitHistories()\n',
        '\tbuilt.CommitHistories = new(api.CommitHistories)\n')]),
    ("a second memo for the API's Attributor, in api.NewDeps", [(
        'internal/dispatch/api/server.go',
        'WithMergeWindow(input.MergeWindowRepos).WithCommitHistories(input.CommitHistories),\n',
        'WithMergeWindow(input.MergeWindowRepos).WithCommitHistories(delivery.NewCommitHistories()),\n')]),
    ("no memo for Delivery's Attributor, in processAttributor", [(
        'cmd/dispatch/startup_database.go',
        '\t\tWithMergeableReadSince(mergeableReadSince).WithCommitHistories(delivery.NewCommitHistories()).\n',
        '\t\tWithMergeableReadSince(mergeableReadSince).\n')]),
]


def run(name, edits):
    saved = {}
    try:
        for path, old, new in edits:
            src = open(R + path).read()
            assert src.count(old) == 1, (path, src.count(old))
            saved[path] = src
            open(R + path, 'w').write(src.replace(old, new))
        env = dict(os.environ, DISPATCH_TEST_DATABASE_URL=os.environ['DISPATCH_TEST_DATABASE_URL'],
                   BROKER_TEST_DATABASE_URL=os.environ['DISPATCH_TEST_DATABASE_URL'])
        r = subprocess.run(['go', 'test', '-p=1', '-count=1', '-timeout', '600s', '-v', '-run', '^' + ROW + '$', './cmd/dispatch/'],
                           cwd=R, env=env, capture_output=True, text=True)
        print('== control:', name, '| exit', r.returncode, flush=True)
        for line in (r.stdout + r.stderr).splitlines():
            s = line.strip()
            if 'storetest' in s:
                continue
            if s.startswith('--- ') or '_test.go:' in s or 'build failed' in s or '.go:' in s and ('undefined' in s or 'declared' in s or 'imported' in s) or s.startswith('ok') or s.startswith('FAIL\t'):
                print('   ', s[:300], flush=True)
    finally:
        for path, src in saved.items():
            open(R + path, 'w').write(src)


for name, edits in CONTROLS:
    run(name, edits)
PYEOF
cat > /work/tmp/note-job.py <<'PYEOF'
import os, subprocess

R = '/work/src/packages/envoy/'
D = 'internal/dispatch/delivery/'
A = 'internal/dispatch/api/'

INTAKE_LOADS = (D + 'commit_history_load.go',
    '\tif deadline == nil {\n\t\treturn nil, "", fmt.Errorf("the history of PR #%d at %s...%s: %w", read.number, read.base, read.head, errPastCapNeedsResultsRead)\n\t}\n',
    '\tif deadline == nil {\n\t\tdeadline, fills = &historyDeadline{stop: context.WithoutCancel(ctx), loads: &HistoryLoads{Lifetime: context.WithoutCancel(ctx), Go: func(f func()) { go f() }, '
    'Deadline: func(c context.Context) (context.Context, context.CancelFunc) { return context.WithTimeout(c, time.Minute) }, Calls: make(chan struct{}, 64), Width: 32}}, true\n\t}\n')
LOAD_ON_STARTER = (D + 'commit_history_load.go',
    '\t\tloads.Go(func() { m.runLoad(loads, load, read) })\n',
    '\t\tloads.Go(func() { own := *loads; own.Lifetime = ctx; m.runLoad(&own, load, read) })\n')
FETCH_ON_CALLER = (A + 'results_comparison.go',
    '\t\tfetching, end = c.server.clock().WithTimeout(context.WithoutCancel(fetching), c.server.gitHubDeadline()+keepFetchedBound)\n',
    '\t\tfetching, end = c.server.clock().WithTimeout(fetching, c.server.gitHubDeadline()+keepFetchedBound)\n')

CREDITS = 'TestAResultsReadCreditsAHistoryPastGitHubsCapFromItsOldestCommits'
CUT = 'TestACutWritersReadLeavesItsLoadOfAHistoryPastGitHubsCapReading'


def run(name, edits, pkg, row, timeout):
    saved = {}
    try:
        for path, old, new in edits:
            src = open(R + path).read()
            assert src.count(old) == 1, (path, src.count(old))
            saved[path] = src
            open(R + path, 'w').write(src.replace(old, new))
        env = dict(os.environ, DISPATCH_TEST_DATABASE_URL=os.environ['DISPATCH_TEST_DATABASE_URL'],
                   BROKER_TEST_DATABASE_URL=os.environ['DISPATCH_TEST_DATABASE_URL'])
        r = subprocess.run(['go', 'test', '-count=1', '-timeout', timeout, '-v', '-run', '^' + row + '$', './' + pkg],
                           cwd=R, env=env, capture_output=True, text=True)
        print('== control:', name, '|', row, '| exit', r.returncode, flush=True)
        for line in (r.stdout + r.stderr).splitlines():
            s = line.strip()
            if 'storetest' in s:
                continue
            if s.startswith('--- ') or '_test.go:' in s or 'build failed' in s or 'cannot' in s or 'undefined' in s or s.startswith('ok') or s.startswith('FAIL\t'):
                print('   ', s[:300], flush=True)
    finally:
        for path, src in saved.items():
            open(R + path, 'w').write(src)


run('an intake that starts a load', [INTAKE_LOADS], D, CREDITS, '300s')
run('a fetch on its caller\'s context', [FETCH_ON_CALLER], A, CUT, '600s')
run('a fetch on its caller\'s context and a load on its starter\'s context', [FETCH_ON_CALLER, LOAD_ON_STARTER], A, CUT, '600s')
PYEOF
python3 /work/tmp/memo-job.py; echo "== memo controls exit=$?"
python3 /work/tmp/note-job.py; echo "== note controls exit=$?"
D=packages/envoy/internal/dispatch/delivery
python3 - "$D/commit_history.go" <<'CTL_EOF'
import sys
p=sys.argv[1]; t=open(p).read()
old=' || errors.Is(err, errNoCountPastCap) || errors.Is(err, errPastCapNeedsResultsRead)\n'
assert t.count(old)==1, 'control anchor'
open(p,'w').write(t.replace(old,' || errors.Is(err, errNoCountPastCap)\n'))
CTL_EOF
echo "== control: a refusal at the cap taken for that read alone"; git diff -U0 -- $D/commit_history.go
(cd packages/envoy && go test -count=1 -timeout 15m -v -run '^TestAReconcilePassAsksNothingOfAHistoryPastGitHubsCapThatItCannotRead$' ./internal/dispatch/delivery/); echo "== reconcile control exit=$?"
git checkout -- $D/commit_history.go
git status --porcelain | head -5
exit 0
