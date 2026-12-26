# c-stored-equals-fresh: the check's harness

This directory runs the check `c-stored-equals-fresh` of the Verification document of
dispatch://INFRA-9656 and decides it.
The check reads:

> **Stored analysis gives the same keys as fresh analysis, and does less work.**
> Keys for packages/envoy at ten consecutive main commits that change Go packages, with one store
> kept between them, then again at each commit by a run that can read no stored analysis, on the
> build service.

Nothing here reads what `testkeys` says about its own work.
Each answer comes from something the tool does not write.

| question | where the answer comes from |
| --- | --- |
| which names must have a key | the test binary built at the commit: the names its `-test.list` prints, and the names its own uncached run reports, with `check/subtestnames` saying which of those names the source fixes |
| which packages a run parsed or type-checked | the toolchain trace of `check/trace`, which counts `go/parser.ParseFile` and `go/types.(*Config).Check` from inside the Go toolchain |
| which stored records a run read | the `open` lines of that same trace, by the recipe in `check/trace/README.md` |
| which packages the run was allowed to analyse | `git diff --name-only` of the commit, and `go list -deps -test` of the test binary |
| whether a commit's whole diff is function bodies, and whether it changes a type | `window.tsv`, which a classifier outside this directory wrote |

## The files

| file | what it is |
| --- | --- |
| `run.sh` | the Job's entry point: `run.sh <shard> <shards>` |
| `controls.sh` | the five negative controls the check names: `controls.sh <older> <newer> <program> <variant>` |
| `compare.py` | the judge: `compare.py <workdir> <commits> <programs> [window.tsv]` |
| `commits.txt` | the ten commits of the window, oldest first |
| `programs.tsv` | every test program of packages/envoy and each build variant a target uses |
| `window.tsv` | one row per commit: whether its whole diff is function bodies, and whether it changes a type |

## How a run is made

On the build service, one Job per shard:

```bash
/opt/legion-remote-test/legion-remote-test.sh --owner sami --project infra \
  --ref <the head under test> --cpus 8 --mem 24Gi --work-disk 64Gi --deadline 43200 \
  --store-key storedfresh-<run> --artifacts /work/out/storedfresh \
  --script tools/testkeys/check/storedfresh/run.sh <shard> <shards>
```

The unit of work is one (program, variant) over all ten commits: it has its own kept store, and
nothing of it depends on another program.
A finished unit is marked under `done/` and stored at once with `rt-store`, so a pod that dies costs
the programs it was holding, not the run.
A later Job skips the finished units, and `SF_PROGRAMS` can name exactly those that are left.

The ten commits are checked out side by side, one worktree each, so a program moves between commits
without a checkout and the Go build cache is shared.

## What makes each verdict

`compare.py` follows the words of the check and nothing else.

- **Pass**: both runs hold every expected key, the two sets are identical, the analysed packages are
  as expected, and the fresh run analysed every package and read no summary.
- **Fail**: two keys differ, the kept run analysed a package outside the expected ones, the fresh
  run read a stored summary, or the fresh run did not analyse an expected package.
- **Incomplete**: a commit has no output, a run lacks an expected key, even where the two sets are
  equal, or a run has no trace; and, by the document's general rule, where an expected list cannot
  be made or an item has no evidence.

A name a run keys that is not in the expected list is a **finding**, not a verdict: none of the
check's three lists names one. The findings are counted and named at the end of the output, with the
disagreements between `check/subtestnames` and the executed run.

A program the pod cannot reach is incomplete and named. It is never dropped, and a smaller run is
never reported as a pass.

## The negative controls

`controls.sh` runs all five, before the result they guard, and fails unless each one does what the
check says it must:

| control | what must happen |
| --- | --- |
| c1 | a tool whose `lookUp` key holds `st.pkg.ID` in place of `st.inputs` takes an old summary as current, gives another key, and the row fails |
| c2 | the same tool with that line as it stands does not report that difference |
| c3 | a read-nothing run pointed at a store holding a planted summary reads it and the row fails, also where the two sets of keys are equal |
| c4 | one test's key removed from both outputs makes the row incomplete, although the keys are equal |
| c5 | one run's trace removed makes the row incomplete, although the keys are equal |

c3 reads the planted record back from the store, decoded, before the run that must not use it.
