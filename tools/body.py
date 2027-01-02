import sys,pathlib
D=pathlib.Path(sys.argv[1]); s=(D/'body.old.md').read_text(); new=(D/'final').read_text().strip()
def sub(o,r):
    global s
    if s.count(o)!=1: sys.exit(f'{s.count(o)} times: {o[:80]!r}')
    s=s.replace(o,r)
def line(start,rep):
    global s
    hit=[l for l in s.split('\n') if l.startswith(start)]
    if len(hit)!=1: sys.exit(f'{len(hit)} lines start {start!r}')
    s=s.replace(hit[0],rep)
sub('- **At `4cd3f9b9`, two merges of `main` before this head:**','- **At `4cd3f9b9`, three merges of `main` before this head:**')
sub('- **At `3c0e46c0`, the merge of `main` before this one:**','- **At `3c0e46c0`, two merges of `main` before this head:**')
line('- **At this head, nothing ran before the push.**','''- **At `7d849227`, the commit before the newest merge of `main`:** `ci` passed. It repairs `398e3b78`, the merge of `main` at `2b6ad40a`, where `ci` failed: #21396 had put the file with two test helpers behind the build tag `testhooks`, and `check_run_journal_mirror_migration_test.go`, which uses them, now has that tag too.
- **At this head, nothing ran before the push.** `ci` is the first to compile it, and the larger suites have not run on it yet. The newest merge brings in `main` at `47963a60`, which holds `legion-envoy-v102.5.0`. Three files were resolved by hand, and each keeps both sides:
  - `mergewindow/evaluator_state.go`: the read of the pass state takes the new column `not_read_since` and looks for unresolved attempts in `check_run_post_attempts`.
  - `mergewindow/evaluator.go`: a publication carries the App's id and the new mark `unanswered`.
  - `store/advisorystore/rows.go`: the deferred index lock is gone, as on `main`, and `check-run-journal` stays.

  `TestARefusedCheckWriteLeavesUnansweredConflictQuestionsToThePassRetry`, which is new on `main`, now spends the hour's writes in `check_run_post_attempts`. `main` changed none of the transactions that write the four tables.''')
sub('none of the migrations that `main` (`2b6ad40a`) has after its newest baseline names','none of the migrations that `main` (`47963a60`) has after its newest baseline names')
sub('head `7d8492274acef2552d58a271743d0b3a4fefa64f`',f'head `{new}`')
(D/'body.new.md').write_text(s)
