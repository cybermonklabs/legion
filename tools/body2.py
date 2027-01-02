import sys,pathlib
D=pathlib.Path(sys.argv[1]); s=(D/'body.new.md').read_text(); new=sys.argv[2]
def sub(o,r):
    global s
    if s.count(o)!=1: sys.exit(f'{s.count(o)} times: {o[:80]!r}')
    s=s.replace(o,r)
def line(start,rep):
    global s
    hit=[l for l in s.split('\n') if l.startswith(start)]
    if len(hit)!=1: sys.exit(f'{len(hit)} lines start {start!r}')
    s=s.replace(hit[0],rep)
sub("- **Old rows:** the merge window prunes only the rows of its own check.","- **Old rows:** the merge window prunes only the rows of its own check.\n- **A stopped process:** until a later release deletes the old pair, one lock orders the writes of every installation. PostgreSQL ends a transaction that took this lock and then sends nothing for a second, in the older build too. A process that stalls for longer inside such a transaction does that write again in a later pass.")
sub("|the rollback floor, `14607803`|","|`legion-envoy-v65.6.0` (`14607803`), the rollback floor at that time|")
sub("In each case the two pairs of tables held equal rows at the end.","The rollback floor is now `legion-envoy-v91.0.0`. These runs are from an earlier head and do not include it. In each case the two pairs of tables held equal rows at the end.")
sub("With the floor build, the step-by-step comparison fails","With `v65.6.0`, the floor build of that time, the step-by-step comparison fails")
line("**Not proven:**","**Not proven:** no run with two builds has this head yet. The tester makes it, beside `legion-envoy-v91.0.0` and a newer release, and its result goes to `c-values-kept`. At `3c0e46c0`, which has the code of #15158, the tester's run beside `v90.0.0` posted no run twice and had no deadlock. It ended as failed because of a comparison in the test itself, which counts rewritten texts. The limit of 480 writes in an hour was not tried with two builds at once: `TestTheHourCountsBothPublicationJournals` covers it for this build alone, with rows that an older build wrote. Nothing here ran against the real GitHub or on production data; production held 22,569 verdicts and 396 attempts at 04:59Z on 2027-01-01, and a copy of 25,000 and 500 took under 2 s.")
sub("- **At this head, nothing ran before the push.** `ci` is the first to compile it, and the larger suites have not run on it yet. The newest merge brings in `main` at `47963a60`","@@HEAD@@\n- **At `d19378dc`, the merge of `main` before the newest one:** `ci` passed with 311 tests, every part of `delivery_test` and `advisorystore_test` among them. @@STORE@@ The merge brings in `main` at `47963a60`")
sub("- **At `7d849227`, the commit before the newest merge of `main`:**","- **At `7d849227`, before the newest merge of `main`:**")
sub("- **At `4cd3f9b9`, three merges of `main` before this head:**","- **At `4cd3f9b9`, two merges of `main` before `7d849227`:**")
sub("- **At `3c0e46c0`, two merges of `main` before this head:**","- **At `3c0e46c0`, the merge of `main` after it:**")
sub("passes with `legion-envoy-v81.0.0` and with `14607803`, at `c4288bca`. That was before #15158. The head differs from it by that BUILD line, that lock wait, the later commits","passes with `legion-envoy-v81.0.0` and with `legion-envoy-v65.6.0`, at `c4288bca`. That was before #15158. The head differs from it by that BUILD line, that lock wait, the limit of the journal's lock, the later commits")
sub("head `d19378dc82b00e583acb25e1193b94bdba278c16`",f"head `{new}`")
(D/'body.draft.md').write_text(s)
