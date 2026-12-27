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
| `reference.sh` | the executed reference of one commit, from that commit's own test targets |
| `bazelleg.sh`, `make_leg_refs.sh` | the leg that stages the change base in its own pod, and the refs it runs at |
| `refmap.py` | what the run reported, by program: `observe` for a target, the log by import path for a script target |
| `lists.py` | the label and filter lists of a commit, from `tools/inventory`'s plan and its census |
| `subtestnames-kind.patch` | a column that says what the source makes of a refused name, and the early return |
| `names.py` | what the source says of each subtest name a run reports; the judge and `literals.py` share it |
| `literals.py` | holds the judge's reading of every row to the string literals of the source |
| `literals_selftest.sh` | its controls: the worlds in which it must fail |
| `gotestref.sh` | inside a Job: `go test -v` at each commit for the two programs no target runs |
| `gotestcollect.py` | those events, out of that Job's log and into the workdir |
| `docker.tsv` | the five rows whose targets need a container runtime, and those targets |
| `dockerref.sh`, `dockerref.py` | start the reference of those rows on a hosted runner, and read it |
| `dockerref_selftest.sh`, `dockerref_run.tar.gz` | the reader's controls, on one stored run |
| `dockerrows.sh` | what the judge says of those five rows alone |
| `controls.sh` | the five negative controls the check names |
| `compare.py` | the judge: `compare.py <workdir> <commits> <programs> [window.tsv]` |
| `compare_selftest.sh` | breaks the judge on purpose and watches each fault fire |
| `measure.sh` | what a build Job without PostgreSQL and NATS gives for a program |
| `commits.txt`, `window.tsv` | the ten commits and their classification |
| `programs.tsv`, `labels.tsv` | every test program of packages/envoy, its variants and its targets |

A row of `labels/<commit>.labels.tsv` has five fields: the program's directory, its variant, the
targets that run it at that commit, its Go import path, and how its targets take their arguments
(`go` where `casecap` routes every one of them to an inner Go test binary, else `script`). The last
two are what ties a name to its own program where one target runs several.

## The expected tests of a variant

They are not every name the tagged test binary lists. The check expects a key "in each build
variant that a target uses", and the inventory of `tools/inventory` says the same: the expected
tests of a Go target are the names its binary lists "mapped to the arguments, tags and shards of
the public target". So the judge takes the listed names and keeps those the row's own targets
declare they run, from `filters/<commit>.filters.tsv`:

| target | its declared filter, and where it is read |
| --- | --- |
| a Go target | the tests that `bazel/casecap/census` reads from the files the target itself compiles, with its `-test.run`, `-test.skip`, shard and `--tagged` tag |
| `forced_order_*` | `^TestForcedOrder…$`, which `forced-order-run.sh` lists with `-test.list '^TestForcedOrder'` |
| `lastseqfault_*` | `^TestLastSeqFault`, the case each slice target's `-tests <case>/<trial>` names |
| `dispatch_build_test` with `test = X` | `^X$`: "run the one top-level test of this name" |
| `issue_create_*_test` | the test its first argument names |

Every one of these is a filter the target declares at the commit; none is read from what a run
happened to execute. The census is the inventory's own reader, so there is no second one here.
`lists.py` writes the pattern a target declares where that pattern gives the census's tests over the
whole package, and otherwise the names: a target whose `srcs` are a part of the package runs that
part, as `loadtest_seed_db_test` runs 7 tests of a package whose tagged binary lists 312. A target
with no answer leaves the row's expected list unmade, and the row is incomplete and names it. A row
that no target runs (the two programs of `gotestref.sh`) expects every listed test, since
`go test ./...` runs them all. `compare_selftest.sh` holds the control of this: with one target and
one world, a test the filter takes and the reference did not report makes the row incomplete, and a
listed test the filter leaves out does not.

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

# 4. The executed reference: each commit's own test targets, run at that commit, in chunks of at
#    most 200 labels (six Jobs a commit, one after the other). It needs SF_INVENTORY and SF_RULES.
$H/launch.sh reference "$RUN" "$H/labels" "$W" $(grep -v '^#' $H/commits.txt)
#    The chunk of internal/dispatch/store stores nothing that way. Run it as a script leg: the same
#    call again, which skips each chunk that has its answer.
$H/make_leg_refs.sh "$W"
SF_LEG=script SF_BAZEL_MEM=48Gi $H/launch.sh reference "$RUN" "$H/labels" "$W" $(grep -v '^#' $H/commits.txt)

# 5. The two programs no test target runs, from `go test -v` at each commit, in one Job.
$H/launch.sh gotest "$RUN" "$W" $(grep -v '^#' $H/commits.txt)

# 6. The five rows that need a container runtime: one run of test-target.yaml a commit, each with
#    the five labels of docker.tsv. At most three commits a call. Read each run when it has completed.
$H/dockerref.sh <commit> [<commit> [<commit>]]             # prints: <commit> <run id>
SF_INVENTORY=<checkout> $H/dockerref.py "$W" <commit> <run id>
$H/dockerrows.sh "$W"

# 7. The verdict.
python3 $H/compare.py "$W" $H/commits.txt $H/programs.tsv $H/window.tsv
```

Step 2 is restartable: run it again with the same ref and shard count and each Job takes back every
program an earlier Job stored, then runs only the rest. Step 3 exits 70 and says UNKNOWN if it
collected nothing, so an empty tree is never read as a clean one.

The unit of work of `arms` is one (program, variant) over all ten commits: it has its own kept
store, and nothing of it depends on another program.

The ten commits are checked out side by side, one worktree each, so a program moves between commits
without a checkout and the Go build cache is shared.

## Why the reference comes from Bazel, in chunks of labels a commit

The expected subtests are those "that an unchanged, uncached full run reports". No `--script` or
`--go` build Job can make such a run for a program that needs a service: the runner starts
PostgreSQL and NATS only for a manifest-backed Job, and `ad0ac473f84` (2026-12-24, #11787) deleted
`.github/ci-images.yaml` from `main`, so no commit of `main` since then holds one, the ten of this
window among them. Other branches add the file back and do get the servers; that does not help
here, because the reference must run **at each window commit**, which has none.
`measure.sh` reports what such a pod does give. Bazel's rules bring each target's services, so the
reference is `bazel test` **at each commit**, with the runner's own `--nocache_test_results`
(`reference.sh`). A program split into parts names every part, since a part selects its tests with
`-test.run` and only the union over its parts is the whole list.

**No test argument.** `.bazelrc` gives `--config=ci` the test environment `GO_TEST_WRAP_TESTV=1`,
so rules_go runs each Go test binary with `-test.v=test2json` and its `test.xml` holds every test
and subtest it ran: measured on two labels at `f2129c8d5a4` (run
`20261226T194236Z-f2129c8d5a47-49a7`), `alertrules_test` left 25 cases, 19 of them subtests, with
no test argument given. A `-test.v` of ours would reach a script target as one of its own
positional arguments, and `forced-order.sh` ends with usage on any `-*` it does not know.

**The labels of a commit do not fit in one Job.** The runner writes every `--bazel` label into one
argv string of the command its pod runs, three times over — the test-rule loop, the `set(…)` of its
rule query, and the `bazel test` itself (`legion-remote-test.sh`, `rt_cmd`) — and the kernel
refuses a single argument longer than 131072 bytes. The 1014 labels of `f2129c8d5a47` make 192946
bytes of it, and the first Job of the whole window, at 2026-12-26T20:40:36Z, died with
`/usr/bin/jq: Argument list too long` after 109 s, before any Job was made. So `reference.sh` cuts
the rows into chunks of at most `SF_BAZEL_LABELS` (200), one Job each with a 150Gi work disk (400 labels
fit the argument and filled 64Gi: four of those pods were evicted), run one after the other so the second chunk builds against the remote cache the first
one filled. A chunk holds whole rows, so every target of one program stays in one Job, and it keeps
its own rows in `rows.<chunk>.tsv` beside `labels.<chunk>`: the `refmap.py` of a chunk reads those
rows alone and leaves every other chunk's rows as they are. The reference of the commit is the
union over its chunks.

**One chunk needs the change base.** The targets of `//packages/envoy/internal/dispatch/store` read
`@dispatch_migrations_base`, whose rule ends the build unless `LEGION_BASE_SNAPSHOTS` names a staged
directory. A repository rule reads the Bazel client's environment, and the runner's `--bazel` mode
stages nothing and takes no variable of ours. `bazelleg.sh` stages it with the commit's own
`bazel/stage-change-base.py` and runs the same `bazel test` in a `--script` Job (`SF_LEG=script`). Such a
Job takes a script that its own ref tracks, so `make_leg_refs.sh` gives each window commit a ref: that
commit's tree with this directory laid over it, and nothing else changed.

**One row needs a script leg for another reason.** Bazel writes the report of
`formal_model_stall_notice_envoy_go_tests` (`internal/mergestate`), so its tests are in the Go test
wrapper's own record, which a `--bazel` archive does not keep. Where that row is without its three
model tests, run a label list of that one row with `SF_LEG=script SF_LEG_KEY=merge-` into a workdir of its
own that holds the commit's `legref`, and copy its `inventory/<commit>/*.run*` into `$W`.

**What the run reported is read by `tools/inventory`, not by hand.** `cli.py observe` takes the
build event file and the report of each test action and gives, for each target, its status,
whether a cache served it, how many runs it had, and each test its binary itself reported with the
attempt that produced it; `reference.sh` leaves `INVOCATION` beside the reports, as the inventory's
own gatherer does, and passes `--unreadable`. `refmap.py` maps that answer onto the programs of the
window by the label list.

One reader is kept by hand, for the rows the inventory cannot answer: a script target runs several
programs in one test (`forced_order_linked_test` runs five), `casecap` identifies no Go variant of
it, and its `test.xml` holds one case, the target itself. Its test names are in its own `test.log`,
tied to a program by the import path `test2json -p` wrote beside each event (`refmap.py`, the fifth
column of the label list).

Two things cost a whole leg, and `reference.sh` answers both the same way: it drops the label,
writes it with its reason to `refused.<chunk>`, names it in `unreadable.<chunk>.txt` — each line
starting with the label, which is how `refmap.py` ties it to the programs that target runs — and
starts the Job again. The runner refuses a label that is no test rule before any test runs: the
Job of 39ea9d3668e9 exited 2 at `//packages/envoy/cmd/dispatch:dispatch_basebuild`, the name of a
`go_tagged_inner` binary and of no target. And the runner stores nothing where the build event
file holds no result of a label: `//packages/envoy:intake_receiver_image_arm64` is incompatible
with a linux/amd64 host, and its leg of 155 tests, 152 of them passing, was thrown away for it at
23:30:35Z on 2026-12-26.

That one is known before its Job: the rule graph of the commit carries each rule's
`target_compatible_with`, so `reference.sh` drops every label of every chunk that names a
constraint the pod does not meet, and stops where the graph gives no such attribute for a label it
is about to run. Over all six chunks of all ten commits of the window that is ten labels, one a
commit, all `intake_receiver_image_arm64`, all in chunk 0.

A row that such a target shares with one that did run is still whole: `refmap.py` takes the
reference from the targets that ran and names the other as not run, but only where the reason is
the pod's platform and another target of the row ran. A missing result of any other kind, or of
every target, leaves the row without a reference.

Two programs have no test target at all, and `bazel/test-inventory.sh` excludes both by name:
`packages/envoy/alerts/check` and `packages/envoy/infra/frontdoor-tailscale/servetest`, each a
module of its own outside `go.work`. `gotestref.sh` runs `go test -v` for them in a build Job at
each commit, building the patched `tailscaled` that `servetest` needs first, as the front-door
image build does. It counts as a reference only where every test ended in a pass or a failure: a
skip leaves that name without evidence, and the program is reported incomplete and named.

Five programs start containers, and a build Job's pod has no container runtime: there each target
dies with "Neither docker, podman nor nerdctl could be found." before any test. `test-target.yaml`
runs named targets at one commit on a hosted runner with an isolated Docker and
`--nocache_test_results`, and uploads the event file and each report, so `dockerref.sh` starts it with
the five labels of `docker.tsv`. `dockerref.py` gives that evidence to the same `observe` and
`refmap.py`. The runner is x64, so `//packages/envoy:intake_receiver_image_arm64` is named as not run
here as well.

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
check's three lists names one. The findings are counted at the end.

**The run gives the names, and the source says what each one is** (`names.py`). A name is settled at
its own site: the call of `Run` whose literal is the last part of the name.

| the name | what the row does |
| --- | --- |
| the source fixes it, and that of every subtest it is in | expects a key for it in both arms |
| the code computes its last part, or a subtest it is in | expects none: "a subtest whose name the code computes at run time has no key and runs with its parent" |
| neither is shown | is incomplete, and names it |

A name that runs with its parent is covered by the nearest test above it that has a name of its own.
Both arms must give that test a key, or the tool's reason that it has none; where one gives neither,
the row is incomplete. Each row says how many of its names run with their parent and why, and the
last lines give the totals beside the count of rows that pass.

A refused constant name that no run reports decides nothing where its test ran to a pass, and the
findings list it with its site and its reason. Where the test skipped or failed, or a subtest of it
did, the run may have stopped before the call: it shows nothing about the name, and the row is
incomplete.

What the source says of a refused name is the scanner's own answer. `subtestnames-kind.patch` changes
a copy of `check/subtestnames` in two ways, and `check/subtestnames` on the tool branch stays as it
is:

- It adds one column to the text form: `constant`, `computed`, or `opaque` where the refused place is
  no call of `Run`. A literal inside a subtest whose name the code makes is `computed` as well.
  A refused constant that the source does not write as a literal, such as `string(OpenAIChat)`, is
  printed as the string it stands for.
- A `return` that can end a function makes each later call of `Run` in it a refused one. The program
  takes such a call for one that always runs: `identitytest/contract.go` returns early for a
  provider that verifies no caller, so four constant names of `internal/cipher/identity/github`
  never run.

**The judge's reading is held to the source, over all rows.** `literals.py` does not ask the scanner.
It reads the string literals that the files of each program pass to a call of `Run`, and lists by
class each reported name that ends in one and that both arms do not key alike. It fails where a name
has no class, and where a row passes with a name that must have a key or that may come from that
literal.

A program the pod cannot reach is incomplete and named. It is never dropped, and a smaller run is
never reported as a pass.

The scanner runs over the variant's own build (`GOFLAGS=-tags=… -race`), so a tagged variant's
constant names are its own: `-tags=natslive` gives 574 names at `infra/gcp` where the plain build
gives fewer. A variant whose build it cannot read is incomplete and named: `-tags odatrace` fails
in a plain tree, since `internal/testnats` names `natsserver.MeasureEvent`, which only the hooked
nats-server copy `forced-order.sh` builds holds.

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
sound, or may be unable to fail. Each case has its fault planted on purpose, and the known-good world
stays a pass in the same run.

## The gate on the arms, the reference and gotest

Three times this check has had its arms started before the controls of the harness they ran. So
`launch.sh arms`, `reference` and `gotest` start no Job unless the five controls have fired on
**that exact run ref**: `controls.sh` stores the line `ref <40 hex>: fired 5, missed 0` under
`scored/storedfresh-controls-<ref>/controls-result.txt`, and `gated` compares the whole sha. Without
it the call prints what is missing, the command to run first, and exits 75 before any Job is made.
