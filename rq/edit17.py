d='/legion/scratch/tmp/rq/'
t=open(d+'verification.old.md').read()
a=t.index('At the head, `@@HEAD@@`:'); b=t.index('At earlier commits of this change.')
head='''At the head, `@@HEAD@@`:

| Tests | Run | Result |
|---|---|---|
| The two-build tests of this change, with v102.2.0 as the older release | `20270102T015533Z-88b19d794bef-04da` | 60 pass, 0 skips |
| The same with v91.0.0, the rollback floor | `@@F@@` | @@FR@@ |
| The same with this build on both sides | `@@Y@@` | @@YR@@ |
| The larger package tests of CI, which hold every part of `store`, `docs`, `refs` and the API groups | @@CI@@ |

'''
t=t[:a]+head+t[b:]
rows='''| The two-build tests, with v93.1.0 | `108a552325db` | `20270101T204133Z-108a552325db-d46d` | 60 pass, 0 skips |
| `refs`, `cmd/dispatch-seed`, `loadtest` with a database, the previous release on this schema, and the checks of migrations, `BUILD.bazel` files, dead code and changelog fragments | `108a552325db` | `20270101T204350Z-108a552325db-cb92` | 42 of 42 pass |
| `docs` | `108a552325db` | `20270101T205943Z-108a552325db-7d35` | 62 of 62 pass |
| `store` | `108a552325db` | `20270101T205221Z-108a552325db-88cf` | 33 of 34 pass. `TestNoMigrationWritesAgainWhatAnotherWrote` failed; `a46f126b372e` repairs it |
| `go vet`, the generated files and the syntax of the scripts | `108a552325db` | `20270101T203847Z-108a552325db-ef30` | pass |
| The two-build tests, with v90.0.0 | `cdaa9c88834a`'''
k='| The two-build tests, with v90.0.0 | `cdaa9c88834a`'; assert t.count(k)==1
t=t.replace(k,rows)
assert t.count('@@API@@\n')==1; t=t.replace('@@API@@\n','')
k='**The longest write while the ten migrations run:**'; assert t.count(k)==1
t=t.replace(k,'''@@LARGER@@

'''+k)
k='`main` was merged thirteen times.'; assert t.count(k)==1
t=t.replace(k,'`main` was merged fourteen times.')
k=' The last two merges met in lists alone: of leases, of locks, of case limits and of things to remove later.'; assert t.count(k)==1
t=t.replace(k,' The last three merges met in lists alone, of leases, of locks, of case limits and of things to remove later, and in one test of `docs`.')
open(d+'verification.md','w').write(t)
open(d+'larger.md','w').write('''The larger package tests of CI at `a46f126b372e` ([job 164751191128](https://github.com/cybermonklabs/legion/actions/runs/53202040160/job/164751191128)) passed 457 of 462. One failure came from this change, and `88b19d794bef` repairs it: with this build on both sides, `TestTextsThatNameAQuestionWrittenLaterKeepTheirLinksAcrossBuilds` ran out of time. A changed document's texts are read again by the pass that drains `refs_forms_owed` now, and the test's wake signal reached only the block-index pass. No link was missing. The signal reaches both passes now. The pass idles at most 30 s, as the block-index pass does on `main`, so the wait in production is the same.

The other four were browser tests that name no link and no queue:

- `conversation-tree-first-paint.e2e.ts:206` also failed on the branches `INFRA-8370/select-trigger-2` and `legion/INFRA-9512`.
- `issue-page-dashboard.e2e.ts:1046` also failed on `INFRA-1588/cut-3-server`.
- `ask-card-rewrite-place.e2e.ts:2619` took 1061 ms where it allows 1000 ms, and `decision-records.e2e.ts:174` read a response that the closing page had already dropped. Neither failed in 60 other failed runs of that workflow.
''')
