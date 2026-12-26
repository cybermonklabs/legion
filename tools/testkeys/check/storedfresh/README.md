# c-stored-equals-fresh: the check's harness

This directory runs the check `c-stored-equals-fresh` of the Verification document of
dispatch://INFRA-9656 and decides it.

> **Stored analysis gives the same keys as fresh analysis, and does less work.**
> Keys for packages/envoy at ten consecutive main commits that change Go packages, with one store
> kept between them, then again at each commit by a run that can read no stored analysis, on the
> build service.

Nothing here reads what `testkeys` says about its own work. Each answer comes from something the
tool does not write.

| question | where the answer comes from |
| --- | --- |
| which names must have a key | the test binary built at the commit (`-test.list`), and the names the repository's own test targets report when they run at that commit, with `check/subtestnames` saying which of those names the source fixes and which it computes |
| which packages a run parsed or type-checked | the toolchain trace of `check/trace`, which counts `go/parser.ParseFile` and `go/types.(*Config).Check` from inside the Go toolchain |
| which stored records a run read | the `open` lines of that same trace, by the recipe in `check/trace/README.md` |
| which packages the run was allowed to analyse | `git diff --name-only` from the commit before it in the window, and `go list -deps -test` of the test binary |
| whether a commit's whole diff is function bodies, and whether it changes a type | `window.tsv`, which a classifier outside this directory wrote |

## The files

| file | what it is |
| --- | --- |
| `launch.sh` | starts the Jobs: `controls`, `arms`, `reference` |
| `run.sh` | one shard inside a Job: `run.sh <shard> <shards> [in-pod\|bazel]` |
| `bazelref.sh` | the executed reference of one commit, from that commit's own test targets |
| `controls.sh` | the five negative controls the check names |
| `compare.py` | the judge: `compare.py <workdir> <commits> <programs> [window.tsv]` |
| `compare_selftest.sh` | breaks the judge on purpose, ten cases, and watches each fire |
| `measure.sh` | what a build Job without PostgreSQL and NATS gives for a program |
| `commits.txt`, `window.tsv` | the ten commits and their classification |
| `programs.tsv`, `labels.tsv` | every test program of packages/envoy, its variants and its targets |

## The two readings of the window

"Ten consecutive main commits that change Go packages" can mean ten commits adjacent in
first-parent `main`, every one of which changes Go packages, or ten in sequence from the commits
that change Go packages, skipping the ones that change none. `commits.txt` holds a window under the
second reading: the store is keyed by content, so a commit that changes no Go package changes
nothing the store would read. The verdict names the reading it used.

Because the ten are not adjacent in `main`, `run.sh` takes each commit's changed files from **the
commit before it in the window**, not from that commit's own parent: that is what the kept store has
to catch up on.

Two conditions on the window that the text implies and a reader can miss. The analysed packages are
expected "from the second commit with the kept store", so a commit that carries the body-only or the
type-change case must not be the **oldest** of the window, where the store is empty and both arms
analyse everything. And the body-only commit edits a function body in a file that is **not** a test
file, in a package other packages import: a body edit in a `_test.go` file changes a package nothing
depends on, so it cannot show what the clause is for — a dependant served stale stored analysis.

## How a run is made

```bash
tools/testkeys/check/storedfresh/launch.sh controls <run ref> <older> <newer> <program> <variant>
tools/testkeys/check/storedfresh/launch.sh arms <run ref> <shards>
tools/testkeys/check/storedfresh/launch.sh reference <labels dir> <workdir> <commit>...
python3 tools/testkeys/check/storedfresh/compare.py <workdir> commits.txt programs.tsv window.tsv
```

The run ref is the head of the tool under test with this harness on it: a Job takes one `--ref`, and
the two live on separate branches.

The unit of work of `arms` is one (program, variant) over all ten commits: it has its own kept
store, and nothing of it depends on another program. A finished unit is marked under `done/` and
stored at once with `rt-store`, so a pod that dies costs the programs it was holding. Started again
with the same ref and shard count, a Job takes each stored program back and runs only the rest.

The ten commits are checked out side by side, one worktree each, so a program moves between commits
without a checkout and the Go build cache is shared.

## Why the reference comes from Bazel

The expected subtests are those "that an unchanged, uncached full run reports". No `--script` or
`--go` build Job can make such a run for a program that needs a service: the runner starts
PostgreSQL and NATS only for a manifest-backed Job, and `ad0ac473f84` (2026-12-24, #11787) deleted
`.github/ci-images.yaml` from `main`, so no commit of `main` since then holds one, the ten of this
window among them. Other branches add the file back and do get the servers; that does not help
here, because the reference must run **at each window commit**, which has none.
`measure.sh` reports what such a pod does give. Bazel's rules bring each
target's services, so the reference is `bazel test` **at each commit**, with the runner's own
`--nocache_test_results` and `--test_arg=-test.v`; `bazelref.sh` turns each target's `test.log` into
the same `run.jsonl` the judge already reads. A program split into parts names every part, since a
part selects its tests with `-test.run` and only the union over its parts is the whole list.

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
check's three lists names one. The findings are counted at the end, with the disagreements between
`check/subtestnames` and the executed run.

A program the pod cannot reach is incomplete and named. It is never dropped, and a smaller run is
never reported as a pass.

`check/subtestnames` takes no `-tags` and no `-race`, so for a tagged variant its source-side list
is the plain build's. The executed reference is not affected.

## The negative controls

`controls.sh` runs all five, before the result they guard, and fails unless each does what the check
says it must.

| control | what must happen |
| --- | --- |
| c1 | a tool whose `lookUp` key holds `st.pkg.ID` in place of `st.inputs` takes an old summary as current, gives another key, and the row fails |
| c2 | the same tool with that line as it stands does not report that difference |
| c3 | a read-nothing run pointed at a store holding a planted summary reads it and the row fails, also where the two sets of keys are equal |
| c4 | one test's key removed from both outputs makes the row incomplete, although the keys are equal |
| c5 | one run's trace removed makes the row incomplete, although the keys are equal |

c3 reads the planted record back from the store, decoded, before the run that must not use it.

`compare_selftest.sh` is the control of the judge itself: a judge that has never failed may be
sound, or may be unable to fail.
