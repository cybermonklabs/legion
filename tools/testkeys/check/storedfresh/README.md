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
| `launch.sh` | starts the Jobs: `controls`, `arms`, `collect`, `reference`, `gotest` |
| `run.sh` | one shard inside a Job: `run.sh <shard> <shards> [in-pod\|bazel]` |
| `bazelref.sh` | the executed reference of one commit, from that commit's own test targets |
| `scriptref.py` | the part of a script target's log that belongs to one program, by import path |
| `gotestref.sh` | inside a Job: `go test -v` at each commit for the two programs no target runs |
| `gotestcollect.py` | those events, out of that Job's log and into the workdir |
| `controls.sh` | the five negative controls the check names |
| `compare.py` | the judge: `compare.py <workdir> <commits> <programs> [window.tsv]` |
| `compare_selftest.sh` | breaks the judge on purpose, 24 cases, and watches each fire |
| `filters.py` | the tests each target declares it runs, into `filters/<commit>.filters.tsv` |
| `measure.sh` | what a build Job without PostgreSQL and NATS gives for a program |
| `commits.txt`, `window.tsv` | the ten commits and their classification |
| `programs.tsv`, `labels.tsv` | every test program of packages/envoy, its variants and its targets |

A row of `labels/<commit>.labels.tsv` has five fields: the program's directory, its variant, the
targets that run it at that commit, its Go import path, and how its targets take their arguments
(`go` or `script`). The last two are what ties a name to its own program where one target runs
several, and what keeps `-test.v` away from a target that would read it as a package.

## The expected tests of a variant

They are not every name the tagged test binary lists. The check expects a key "in each build
variant that a target uses", and the inventory of `tools/inventory` says the same: the expected
tests of a Go target are the names its binary lists "mapped to the arguments, tags and shards of
the public target". So the judge takes the listed names and keeps those the row's own targets
declare they run, from `filters/<commit>.filters.tsv`:

| target | its declared filter, and where it is read |
| --- | --- |
| a Go target | the `-test.run` and `-test.skip` of its `<label>_inner` rule, from that commit's `bazel query` answer |
| a tagged wrapper | the tests of the package's `_test.go` files that `//go:build <tag>` alone constrains, which `//tools/tagged-tests` names at test time |
| `forced_order_*` | `^TestForcedOrder…$`, which `forced-order-run.sh` lists with `-test.list '^TestForcedOrder'` |
| `lastseqfault_*` | `^TestLastSeqFault`, the case each slice target's `-tests <case>/<trial>` names |
| `dispatch_build_test` with `test = X` | `^X$`: "run the one top-level test of this name" |
| `issue_create_*_test` | the test its first argument names |

Every one of these is a filter the target declares at the commit; none is read from what a run
happened to execute. A target that declares none leaves the row's expected list unmade, and the
row is incomplete and names it. A row that no target runs (the two programs of `gotestref.sh`)
expects every listed test, since `go test ./...` runs them all. `compare_selftest.sh` holds the
control of this: with one target and one world, a test the filter takes and the reference did not
report makes the row incomplete, and a listed test the filter leaves out does not.

**What is not read yet, and what would read it.** 38 labels of each commit declare their filter on
the public rule and not on the inner one, so this answer does not hold it: `go_test` keeps the args
off the inner for a sharded target and for `shared_inner` (`bazel/go/defs.bzl`, `keep_inner_args`),
and 28 targets of packages/envoy declare `shards`. `filters.py` writes those with the reason, and
every row that uses one is incomplete and names it. Two things follow from the same gap: the label
lists hold `name` and not `<name>_shard_2…<name>_shard_N`, so a reference run of them covers shard
1 alone, and a shared part has no inner at all, so it is in no list. The instrument that answers
all three is the one `tools/inventory` already uses: a rule graph of the public test rules at the
commit (`bazel query //... --output=streamed_jsonproto`), whose `args` carry `-test.run`,
`-test.skip`, `--shard <i> <n>` and `--tagged <tag>` (`bazel/casecap/go_census.py`, `go_request`).
A `--script` pod holds no Bazel, so that query belongs in a Job that installs bazelisk from the
commit's own `.github/ci-tools.yaml`, or in `--bazel` mode.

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

The run ref is the head of the tool under test with this harness on it: a Job takes one `--ref`,
and the two live on separate branches. Make it with git plumbing, so neither branch is disturbed:

```bash
cd <clone>; git fetch -q origin <tool branch> infra-9656-stored-fresh
export GIT_INDEX_FILE=$(mktemp); git read-tree origin/<tool branch>
git read-tree --prefix=tools/testkeys/check/storedfresh \
  "$(git rev-parse origin/infra-9656-stored-fresh:tools/testkeys/check/storedfresh)"
RUN=$(git commit-tree "$(git write-tree)" -p origin/<tool branch> \
  -p origin/infra-9656-stored-fresh -m 'test(testkeys): the run ref of c-stored-equals-fresh')
git push -f origin "$RUN:refs/heads/infra-9656-stored-fresh-run"
```

Then, in this order. `$W` is one directory that both halves write into.

```bash
H=tools/testkeys/check/storedfresh
W=$HOME/storedfresh-run                       # not /work: it fills

# 1. The five negative controls, before any result they guard is believed.
$H/launch.sh controls "$RUN" \
  f2129c8d5a47abdca7008ca3f919157ad9c0ad33 91fc06795e922adecf7af82c96afa1c066fe5e2a \
  ./packages/envoy/internal/dispatch/push plain

# 2. The two runs of testkeys at every commit, 444 programs over 12 shards.
$H/launch.sh arms "$RUN" 12

# 3. Every finished program, out of the shards' stores and into one tree.
$H/launch.sh collect "$RUN" 12 "$W"

# 4. The executed reference: each commit's own test targets, run at that commit. Two Jobs a
#    commit, since a script target reads `-test.v` as one of its own positional arguments.
$H/launch.sh reference "$H/labels" "$W" $(grep -v '^#' $H/commits.txt)

# 5. The two programs no test target runs, from `go test -v` at each commit, in one Job.
$H/launch.sh gotest "$RUN" "$W" $(grep -v '^#' $H/commits.txt)

# 6. The verdict.
python3 $H/compare.py "$W" $H/commits.txt $H/programs.tsv $H/window.tsv
```

Step 2 is restartable: run it again with the same ref and shard count and each Job takes back every
program an earlier Job stored, then runs only the rest. Step 3 exits 70 and says UNKNOWN if it
collected nothing, so an empty tree is never read as a clean one.

The unit of work of `arms` is one (program, variant) over all ten commits: it has its own kept
store, and nothing of it depends on another program.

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
`--nocache_test_results`; `bazelref.sh` turns each target's `test.log` into the same `run.jsonl`
the judge already reads. A program split into parts names every part, since a part selects its
tests with `-test.run` and only the union over its parts is the whole list.

Two Jobs a commit, by the fifth column of the label list. A `go` target runs its test binary
through `bazel/go/wrapper.sh`, which passes its arguments on, so that Job runs with
`--test-arg -test.v`. A `script` target (`with_tools_test`, `dispatch_build_test`) runs a script
that reads its own positional arguments — `forced-order-run.sh` takes five and then its packages,
and `forced-order.sh` ends with usage on any `-*` it does not know — so that Job passes none.
Their logs are read by `scriptref.py`, which keeps the part each program wrote: one script target
runs several programs (`forced_order_linked_test` runs five, over eight shards), and a name counts
only where it is tied to its own program.

The runner refuses a label that is no test rule, and refuses the whole Job before any test runs:
the Job of 39ea9d3668e9 exited 2 at `//packages/envoy/cmd/dispatch:dispatch_basebuild`, which is
the name of a `go_tagged_inner` binary and of no target. `bazelref.sh` drops each refused label,
writes it to `refused.<kind>`, and starts the Job again.

Two programs have no test target at all, and `bazel/test-inventory.sh` excludes both by name:
`packages/envoy/alerts/check` and `packages/envoy/infra/frontdoor-tailscale/servetest`, each a
module of its own outside `go.work`. `gotestref.sh` runs `go test -v` for them in a build Job at
each commit, building the patched `tailscaled` that `servetest` needs first, as the front-door
image build does. It counts as a reference only where every test ended in a pass or a failure: a
skip leaves that name without evidence, and the program is reported incomplete and named.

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
