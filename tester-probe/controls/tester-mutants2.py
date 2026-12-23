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
    ('a writer that holds a connection while it waits', D + 'pull_request_heads.go',
     '\t\t\thistory.messages, history.err = a.readHistory(readCtx, a.waits, client, tokenFor(readCtx, client, read.facts.Repo), messages,\n',
     '\t\t\tif held, err := pool.Acquire(readCtx); err == nil {\n\t\t\t\tdefer held.Release()\n\t\t\t}\n\t\t\thistory.messages, history.err = a.readHistory(readCtx, a.waits, client, tokenFor(readCtx, client, read.facts.Repo), messages,\n',
     [('api', EIGHT, '600s')]),
    ('a moment on a stamp of a history not read', D + 'pull_request_heads.go',
     '\tif HistoryNotReadYet(r.incompleteErr) {\n', '\tif false && HistoryNotReadYet(r.incompleteErr) {\n',
     [('delivery', HELD, '120s')]),
    ("a load's end taken as held", D + 'commit_history_load.go',
     '\tcase !commitReadRefusedForGood(readErr) && !rateLimited && ctx.Err() != nil:\n', '\tcase false && !rateLimited:\n',
     [('delivery', HELD, '120s'), ('delivery', KEPT, '120s')]),
    ('no hold', D + 'commit_history_gap.go',
     '\theld, found := m.pastCapHeld[key]\n', '\theld, found := m.pastCapHeld[key]\n\tfound = false\n',
     [('delivery', HELD, '120s'), ('api', SPARE, '300s')]),
    ('a held lasting failure written as unanswered', D + 'commit_history.go',
     '\tcase errors.As(err, &held):\n\t\treturn held.lasting\n', '\tcase errors.As(err, &held):\n\t\treturn false\n',
     [('delivery', HELD, '120s')]),
    ('no shared turn', D + 'commit_history_load.go',
     'func (m *CommitHistories) takeTurn(lifetime context.Context) error {\n\tif m == nil {\n',
     'func (m *CommitHistories) takeTurn(lifetime context.Context) error {\n\tif m != nil {\n',
     [('delivery', TURN, '120s')]),
    ('no replacing', D + 'commit_history_load.go',
     '\t\t\tother.replaced = true\n', '\t\t\tother.replaced = false\n',
     [('delivery', TURN, '120s')]),
    ("a load on its starter's context", D + 'commit_history_load.go',
     '\t\tloads.Go(func() { m.runLoad(loads, load, read) })\n',
     '\t\tloads.Go(func() { own := *loads; own.Lifetime = ctx; m.runLoad(&own, load, read) })\n',
     [('delivery', LEAVES, '120s'), ('api', CUT, '300s')]),
    ('a load that keeps nothing', D + 'commit_history_load.go',
     'func (m *CommitHistories) progressOf(key commitHistoryKey) *historyProgress {\n\tif m == nil {\n',
     'func (m *CommitHistories) progressOf(key commitHistoryKey) *historyProgress {\n\tif m != nil {\n',
     [('delivery', KEPT, '120s')]),
    ("a load at its starter's width", D + 'commit_history_load.go',
     '\tctx := WithCallSlots(githubrate.WithCaller(bounded, historyCaller), loads.Calls, loads.Width)\n',
     '\tctx := githubrate.WithCaller(bounded, historyCaller)\n',
     [('delivery', WIDTH, '60s')]),
    ('a read-only caller that starts a load', D + 'commit_history_load.go',
     '\tif !fills || loads == nil {\n', '\tif loads == nil {\n',
     [('api', READONLY + '/with_no_load_running', '300s')]),
    ('a read-only caller that joins none', D + 'commit_history_load.go',
     '\tcase load != nil && deadline != nil:\n', '\tcase load != nil && deadline != nil && false:\n',
     [('api', READONLY + '/during_a_writer', '300s')]),
    ('a load that takes a results slot', A + 'server_results_state.go',
     '\t\t\tGo:       func(load func()) { s.detached.Go(load) },\n',
     '\t\t\tGo: func(load func()) {\n\t\t\t\ts.detached.Go(func() {\n\t\t\t\t\tif s.takeResultsRead(s.lifetime) == nil {\n\t\t\t\t\t\tdefer func() { <-s.resultsReads }()\n\t\t\t\t\t\tload()\n\t\t\t\t\t}\n\t\t\t\t})\n\t\t\t},\n',
     [('api', EIGHT, '150s')]),
    ('page 1 kept before afterFirst accepts it', E + '/internal/dispatch/githubapp/pages.go',
     '\tends := false\n\tif afterFirst != nil {\n',
     '\tends := false\n\tkeep(1, first)\n\tif afterFirst != nil {\n',
     [('githubapp', 'TestACompareListingIsWholeOrFails', '60s')]),
    ('kept pages not read back', E + '/internal/dispatch/githubapp/pages.go',
     '\t\tif kept != nil {\n\t\t\tif held, found := kept.Page(base, head, page); found {\n',
     '\t\tif kept != nil && false {\n\t\t\tif held, found := kept.Page(base, head, page); found {\n',
     [('githubapp', 'TestACompareListingIsWholeOrFails', '60s'), ('delivery', KEPT, '120s')]),
    ("a comparison's kept pages not dropped where they do not add up", E + '/internal/dispatch/githubapp/pages.go',
     '\t\tif kept != nil {\n\t\t\tkept.Drop(base, head)\n\t\t}\n', '',
     [('githubapp', 'TestACompareListingIsWholeOrFails', '60s')]),
    ("a load that mints its token for the parent", D + 'commit_history_load.go',
     'tokenFor(githubrate.WithCaller(bounded, historyCaller), read.client, read.tokenRepo)', 'tokenFor(githubrate.WithCaller(bounded, historyCaller), read.client, repoFull)',
     [('delivery', 'TestALoadOfAParentsPullRequestAtGitHubsCapMintsForTheForkItIsReadThrough', '120s')]),
    ("a load that holds a failure met after its deadline ended", D + 'commit_history_load.go',
     '\tcase !commitReadRefusedForGood(readErr) && !rateLimited && ctx.Err() != nil:\n',
     '\tcase !commitReadRefusedForGood(readErr) && !rateLimited && ctx.Err() != nil && (errors.Is(readErr, context.Cause(ctx)) || errors.Is(readErr, context.Canceled) || errors.Is(readErr, context.DeadlineExceeded)):\n',
     [('delivery', KEPT, '120s')]),
    ("a whole history that need not end at the head", D + 'commit_history.go',
     '\tif len(commits) == 0 || commits[len(commits)-1].SHA != r.head {\n', '\tif len(commits) == 0 {\n',
     [('delivery', 'TestAPullRequestsWholeHistoryIsRead', '120s'), ('delivery', 'TestAHistoryPastGitHubsCapThatCannotBeShownWholeIsRefused', '120s')]),
    ("a whole history that need not hold the listed commits", D + 'commit_history.go',
     '\tfor _, sha := range r.listed {\n', '\tfor _, sha := range r.listed[:0] {\n',
     [('delivery', 'TestAPullRequestsWholeHistoryIsRead', '120s'), ('delivery', 'TestAHistoryPastGitHubsCapThatCannotBeShownWholeIsRefused', '120s')]),
    ("a comparison past the cap read with no gap", D + 'commit_history.go',
     '\tif pastCap {\n\t\tlasting :=', '\tif pastCap && false {\n\t\tlasting :=',
     [('delivery', 'TestAHistoryPastGitHubsCapIsReadWholeThroughItsGap', '120s')]),
    ("every gap comparison read whole", D + 'commit_history_gap.go',
     '\t\t\t\t\t\tif first.Total >= githubCommitCap || first.Total > unread {\n', '\t\t\t\t\t\tif false {\n',
     [('delivery', 'TestAHistoryWhoseChainsGitHubDatesBeforeItsBranchIsReadFromItsComparisonsEnds', '120s')]),
    ("ends only at the cap", D + 'commit_history_gap.go',
     '\t\t\t\t\t\tif first.Total >= githubCommitCap || first.Total > unread {\n', '\t\t\t\t\t\tif first.Total >= githubCommitCap {\n',
     [('delivery', 'TestAHistoryWhoseChainsGitHubDatesBeforeItsBranchIsReadFromItsComparisonsEnds', '120s')]),
    ("the last page from ahead_by", E + '/internal/dispatch/githubapp/pages.go',
     '\t\t\tif last, err = readPage(ctx, pages); err != nil {\n', '\t\t\tif last, err = readPage(ctx, (first.Head.AheadBy+len(first.Commits)-1)/len(first.Commits)); err != nil {\n',
     [('delivery', 'TestAHistoryWhoseChainsGitHubDatesBeforeItsBranchIsReadFromItsComparisonsEnds', '120s'), ('githubapp', 'TestACompareListingAnswersItsEndsAlone', '60s')]),
    ("ends not checked against the head", E + '/internal/dispatch/githubapp/pages.go',
     '\t\tif len(commits) == 0 || commits[len(commits)-1].SHA != head {\n', '\t\tif false {\n',
     [('githubapp', 'TestACompareListingAnswersItsEndsAlone', '60s')]),
    ("unread counted down as pages 1 answer", D + 'commit_history_gap.go',
     '\t\t\t\t\t\tif first.Total >= githubCommitCap || first.Total > unread {\n',
     '\t\t\t\t\t\tleft := unreadLeft.Add(-int64(first.Total)) + int64(first.Total)\n\t\t\t\t\t\tif first.Total >= githubCommitCap || int64(first.Total) > left {\n',
     [('delivery', 'TestARoundsComparisonsChooseAlikeWhateverOrderGitHubAnswersThemIn', '120s')],
     ('\tvar pages, next atomic.Int64\n', '\tvar pages, next, unreadLeft atomic.Int64\n\tunreadLeft.Store(int64(unread))\n')),
    ("progress held to the bound on one history", D + 'commit_history.go',
     'progressBound: 2 * readBound}', 'progressBound: readBound}',
     [('delivery', 'TestALoadThatEndsLeavesTheNextLoadOnlyWhatItDidNotRead', '120s')]),
    ("a load that mints on its lifetime alone", D + 'commit_history_load.go',
     'tokenFor(githubrate.WithCaller(bounded, historyCaller), read.client, read.tokenRepo)', 'tokenFor(bounded, read.client, read.tokenRepo)',
     [('delivery', 'TestALoadMintsItsTokensUnderTheHistoryCallerKind', '120s')]),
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
