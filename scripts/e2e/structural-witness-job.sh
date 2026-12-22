#!/usr/bin/env bash
# The Job driver of the structural witness checks: c-structural, whose Jobs run it before a merge,
# and c-production, which runs it again after the merge at the commit production serves. It builds
# a commit of this repository in Kubernetes Jobs, each with an isolated database (the browser
# harness's own PostgreSQL, started from a copy of the image's binaries), and runs there every case
# and variant of c-structural in witness mode (packages/dispatch/e2e/README.md, "The concurrent-edit
# witness"): the rows of both witness files that `check_rows` below selects, with every
# single-writer control of the table and list classes and the deliberate-delete report rows, on one
# Dispatch process and on two, in every order and topology they hold, at the commit and at its
# merge base, the merge base being the negative control. The witness's other classes hold losses
# that other changes measure and fix, so a row of theirs fails here whatever this change does. It
# then compares the two sides' controls with that README's compare-controls.ts and judges the run
# from what each Job uploaded.
#
# Each side and process count is split into shards by Playwright's own `--fully-parallel --shard
# <i>/<n>`, one Job a shard, and each Job runs the commands of the README's "Merge-base controls and
# ordinary edits", with `--reporter=list,json` so the run can be counted:
#
#   - first the observer and store-gate controls alone (`--grep 'witness control:(observer|
#     store-gate)'`) on its topology; a Job whose control fails collects nothing, as the README
#     says;
#   - then its shard of the witness file's rows, with `--workers=1 --max-failures=0`, so a row that
#     fails stops no other one.
#
# After its controls and again after its rows, each Job copies the witness records they wrote into
# its results, each copy a step of its own in its statuses (controls-records, collect-records). A
# failed copy leaves no whole set of records: the Job could not run unless one of its controls or
# rows failed, and the row coverage and the comparison below read its collected records as absent.
#
# Before its checkout, each Job copies the image's PostgreSQL 18 (/usr/lib/postgresql/18 and
# /usr/share/postgresql/18) to /work/pg, appends
# shared_preload_libraries = 'pg_textsearch' to the copy's postgresql.conf.sample where the image's
# lacks it, proves the copy with an initdb, and runs the harness from the copy (DISPATCH_E2E_PG_BIN),
# a step of its own in its statuses (postgres). The harness's initdb writes each cluster's
# postgresql.conf from that sample, and Dispatch's migrations create the pg_textsearch extension,
# which fails unless the server preloads its library; the copy leaves the image's installation as
# it is. The step refuses an image with no pg_textsearch library, and a sample that already sets
# shared_preload_libraries without it, which the appended line would override. It writes appended
# or present to postgres-preload, which the Job's verdict.json records.
#
# The head side runs the README's head commands on the commit's own build: a step of its own
# (head-build) builds the commit's server as e2e/run-server.sh would at the harness's start, `go
# build -tags testhooks ./cmd/dispatch` in packages/envoy, and the harness takes it as
# DISPATCH_E2E_SERVER_BIN, so that build and its Go module downloads run under a step's time
# budget and not inside the harness's wait for the server's port. The base side builds the merge
# base's server and dashboard with packages/envoy/scripts/build-dispatch-build.sh --commit <base>
# from the commit's checkout, and runs the commit's harness against them with
# DISPATCH_E2E_WITNESS_MERGE_BASE=1, DISPATCH_E2E_SERVER_BIN and DISPATCH_E2E_SERVER_WEB_DIST, as
# the README's merge-base commands do, so each row asserts what main does. Both sides give their
# servers the one-second registry heartbeat of the witness's Bazel targets
# (DISPATCH_TEST_PROCESS_HEARTBEAT=1s), so each row's wait for a pass of the schema-admission
# re-check is a live window of 3 seconds, not the default's 15.
# Each Job also lists every row of its file with Playwright's `--list`, and the rows Playwright
# gives its own shard, with `--list --fully-parallel --shard <i>/<n>`, which its rows must match;
# the rows of all the shards' listings, each once, must be the file's, so the shards together run
# each row. A head-side Job that skips a row fails the run. On the base side the deliberate-delete
# report rows (`witness c-report:`) skip themselves, since the merge base has no reporter to
# measure: a base-side Job fails the run when it skips any other row, or runs one of the report rows
# its listing holds.
# After both sides of a process count have run, this driver runs `bun
# packages/dispatch/e2e/witness/compare-controls.ts <head records> <merge-base records>` from its
# worktree of the commit (below) over the records the Jobs uploaded. Where neither side's records
# of a --grep run hold a record compare-controls.ts compares, the run counts that comparison as not
# run, which neither passes nor fails it (exit 4 below).
#
# Every row (--rows all), for c-ordinary: each Job runs every row of its witness file, not the
# check's rows alone, and a row that fails does not fail its Job. For each process count the driver
# lists each row that the merge base's Jobs passed (Playwright's status expected) and the head's did
# not, prints a line `  regression: <processes> process(es): <title> passes at the merge base and
# is <status> at the head` for each and then `  regressions: <count>`, records them in summary.json
# as regressions, and fails the run on any. A row that fails on both sides is no regression. The two
# sides' rows match on the title without the ` [main: <class>]` that the merge base's run adds to
# each; a row of the merge base that matches no row of the head is printed as `  unmatched row:
# <processes> process(es): <title> is <status> at the merge base, and the head has no row of that
# title`, then `  unmatched rows: <count>`, recorded in summary.json as unmatched, and makes the
# run one that could not run. A row the merge base classes `lost as at main` or `lost to a limit`
# asserts there the result main gave, measured or recorded (row-expectation.ts), so where it fails
# at the merge base, main there no longer gives the result the table holds, and the head's row of
# it is judged against a stale result: it is printed as `  stale result: <processes> process(es):
# <title> is <status> at the merge base, whose class asserts the result main gives there`, then
# `  stale results: <count>`, recorded in summary.json as stale with its class, and makes the run
# one that could not run. A row the merge base classes `recorded only` holds the merge base to
# no result of its own, so its pass there says only that its run met no error, and such a row and
# the head's row of its title are judged by their witness records instead: compare-rows.ts, run
# from the worktree of the commit (below), with each side's record, the one the row's last result
# attaches, gives each pair its verdict and says how. The head's row is a regression, whatever
# either row's status, where its record holds anything the merge base's does not, in its
# judgement's lost, duplicated or extra, in its errors, or in the order of the case's words on a
# surface both records hold, or, where it holds no judgement, where it failed; that line names what
# differs, and summary.json records each part that differs. A merge-base row of that class with no
# record or no judgement in it, and a head row that passed with none, cannot be judged: each is
# printed as `  unjudged row: <processes> process(es): <title> is <status> at the merge base,
# <why>` or `... at the head, <why>, and recorded only at the merge base`, then `  unjudged rows:
# <count>`, recorded in summary.json as unjudged with why, and makes the run one that could not
# run, as does a count whose compare-rows.ts did not run, exited other than 0, or printed other
# than one verdict of a kind this driver reads for each pair. A process count is judged only where
# every shard of both sides kept its rows' report and their records; otherwise it prints
# `  <processes> process(es): not judged, since ...`, and the row coverage gives the run its
# verdict, 3 where such a shard reached no verdict. The controls, the row coverage, the comparisons
# and every other guard hold as in a run of the check's rows, and it reads pinned cache objects
# alone as a check run does, but it is no check run: it holds no row to its expectation, so
# c-structural counts none. Its verdict line reads `<verdict> (not c-structural's run: --rows all
# judges each row against the merge base; regressions: <count>)` where it has no --grep. It takes
# both sides.
#
# Every result depends on this file's bytes, so it runs only from a checkout of the commit it
# builds: it refuses to run, a dry run too, when its checkout's HEAD is not --commit, when the file
# that runs is not committed there, or when its `git hash-object` differs from its blob there, and
# summary.json records the repository (the checkout's origin, as <owner>/<name>), the path, the
# commit, the blob and the hash of the file that ran. Everything after this header is one group,
# which bash reads whole before it runs any of it, so the bytes that run are those it hashed at its
# start, though the file be rewritten in place in the hours it runs. It also refuses a checkout
# where `git status --porcelain --untracked-files=all` lists a file, tracked or not, under the
# paths of checkout_paths below (packages/dispatch, packages/contracts, packages/test-fixtures,
# packages/proof-editor and scripts/e2e), from which the harness, the spec's modules, the scripts
# they start, compare-controls.ts, compare-rows.ts and the modules they import come; in a jj
# workspace git's HEAD is the working copy's parent while the working copy can hold edits. Past its
# start nothing the driver runs comes from those files: that proof is the record c-structural
# requires that the run came from a checkout of the commit. summary.json records the list once,
# under checkout, as the paths of both that proof and each Job's. It refuses a TMPDIR inside the
# checkout, where its own directory, which holds the worktree below and its install, would go into
# a commit.
#
# compare-controls.ts, and under --rows all compare-rows.ts, run from no checkout that anyone works
# in. At its start, before any Job, the driver makes a worktree of --commit in its own temporary
# directory (`git worktree add --detach`, with the repository's hooks off, so a post-checkout hook
# writes nothing into it), runs `bun install --frozen-lockfile --ignore-scripts` there, and runs
# them from it alone; it removes the worktree at its exit, whatever the exit. It keeps the install's
# output in its own directory, prints its last 40 lines where it fails, and copies it into --out as
# compare-install.log once the run writes --out, so a run refused before its Jobs leaves --out as it
# found it. So an edit of the checkout while the Jobs run, a `jj new` or `jj rebase` that moves its
# HEAD, measure-merge-base.ts writing witness/merge-base-results.ts, which expectations.ts imports,
# an untracked file of the checkout, such as a root bunfig.toml whose preload bun would run, and a
# file its index marks assume-unchanged or skip-worktree reach no comparison. It refuses to run
# where the worktree cannot be made, the install fails, or either script does not load there (run
# with no arguments, each loads the modules it imports statically and prints its usage; the
# Markdown engine compare-rows.ts reads with starts at its first Markdown read, so a pair whose
# Markdown it cannot read is unjudged), and, under --rows all, a commit that holds no
# compare-rows.ts. Right before each comparison and each run of compare-rows.ts it checks the
# worktree again: its HEAD must be --commit, each script's `git hash-object` its blob there, and
# `git status --porcelain --untracked-files=all` must list no file of it; where one of these does
# not hold, that comparison or judgement could not run. summary.json records the worktree's path
# and commit, each script with its blob and hash, for each comparison when the worktree was checked
# and, where the check failed, why, and, under --rows all, each count's run of compare-rows.ts
# (compare_rows): its pairs, its exit, and why it fell short. The one other program bun runs for
# the driver, the HMAC of each Job's seal, runs from the driver's own directory, so no bunfig.toml
# where the driver started preloads into it.
#
# A Job holds no checkout of this file: the script each Job runs is the text of the blobs at
# --commit of scripts/e2e/lib/host-tools.sh, scripts/e2e/lib/dispatch-driver.sh and
# scripts/e2e/lib/structural-witness-cache.sh, read with `git cat-file blob` and not from the
# checkout's files, followed by the heredoc IN_JOB_SCRIPT below. The second's
# dispatch_driver_isolate_work puts every home, cache and temporary file of the Job on its own
# volume before its first step, and links the image's bun, bunx and python3 with the first's
# host_tools; the third holds the cache's functions. This driver writes them all into the Job's
# command, and the Job clones the commit from that same repository on GitHub. The driver records
# the sha256 of the text it wrote, each Job records the sha256 of the text it ran and the commits
# it cloned and built, and a Job whose record differs fails the run. After its builds and before
# its first `playwright test`, each Job proves that no file of its checkout under the paths of
# checkout_paths, which the driver gives it as SWJ_CHECKOUT_PATHS, is other than the commit's (`git
# update-index -q --really-refresh`, then `git diff-index --quiet <commit>` for tracked files and
# `git ls-files --others --exclude-standard` for untracked ones), a step of its own in its statuses
# (checkout-unchanged) that ends the Job, as could not run, where one is: the harness, the spec's
# modules and the scripts they start come from there, and the Job's installs and builds run code
# that could write them. Files git ignores, as node_modules and the builds' output are, are not in
# that proof. It then records the `git hash-object` of the files of its checkout it names
# (script-hashes): the Playwright config, e2e/run-server.sh, which starts each Dispatch process,
# its witness file and, on the base side, build-dispatch-build.sh. A Job whose hash of one of them
# differs from that file's blob at --commit fails the run. summary.json lists, under scripts, each
# of these files with its repository, path, commit, blob and the hash of the file that ran: this
# driver's for compare-controls.ts, in its worktree, the blob for each library, and each Job's for
# the files it names.
#
# Each Job's last act seals its results: beside the results object it uploads results.sig, the
# generation of its final upload, that upload's sha256 and an HMAC-SHA256 of its part, that
# generation and that sha256 under a key this driver drew for that Job alone and gave it in its
# environment, and it logs that generation. Every Job may write every results object, so the
# driver reads only the generation a seal names that verifies under the part's own key, checks
# its sha256, and unpacks it only where every member is a file or a directory; a part whose seal
# is missing or does not verify, or whose object fails a check, could not run. So no Job can pass
# off its own or made-up results as another Job's. A seal proves nothing about the code that ran
# in the Job itself: that code, its install scripts and the code under test among it, can read
# the Job's own key.
#
# Inputs. Every value private to a deployment is an input and never a literal here: this
# repository is public, and its deployment's namespace, bucket, kubeconfig, compute class, labels,
# annotations and image are in that deployment's own declaration.
#
#   --commit <40 hex>               required: the commit to build and run, whose harness both sides
#                                   run; this checkout's HEAD.
#   --base <40 hex>                 the merge base, the negative control: an ancestor of the commit.
#                                   The default is `git merge-base` of the commit and the
#                                   repository's default branch, read from a fetch of their history
#                                   without trees. A commit already in that branch's history, as a
#                                   serving commit after a merge is, is its own merge base, so it is
#                                   refused without --base, naming why: c-production names the merge
#                                   base of the pull request it checks.
#   --image <ref>@sha256:<64 hex>   required: the image every Job runs, by digest, never by tag.
#   --namespace <namespace>         required: the namespace the Jobs run in.
#   --kubeconfig <path>             required: the kubeconfig of the API server that admits the Jobs,
#                                   a MultiKueue manager or a cluster. Every kubectl call of this
#                                   driver uses it and nothing else.
#   --results gs://<bucket>/<prefix>
#                                   required: where each Job uploads its results, as
#                                   <prefix>/<run>/<side>-<processes>-<shard>/results.tgz, with its
#                                   pod's own Google identity.
#   --node-selector <key=value>[,…] required: the compute class the Jobs' pods select.
#   --cache gs://<bucket>/<prefix>  the shared dependency cache the Jobs read and write, with their
#                                   pods' own Google identity; unset by default, where every Job
#                                   fetches its dependencies from the network. "The cache" below
#                                   says what it holds and which of its objects each run reads.
#   --cache-pin <object>=<generation>:<sha256>
#                                   repeatable, with --cache: a bun-cache-<16 hex>.tar.zst or
#                                   playwright-chromium-<version>.tar.zst object the Jobs read only
#                                   at that generation and only with that sha256.
#   --out <directory>               required: where the results are downloaded and summary.json is
#                                   written; absent or empty, and outside this checkout, whose jj
#                                   working copy would take the files into a commit.
#   --label <key=value>             repeatable: a label on each Job and on its pod template, as the
#                                   namespace's admission requires.
#   --annotation <key=value>        repeatable: an annotation on both, the same way.
#   --managed-by <controller>       spec.managedBy of each Job, as a MultiKueue manager's admission
#                                   requires (kueue.x-k8s.io/multikueue); unset by default.
#   --runtime-class <name>          the pods' runtimeClassName (default gvisor).
#   --cpu <quantity>                the container's CPU request (default 4).
#   --cpu-limit <quantity>          its CPU limit (default 8).
#   --memory <quantity>             its memory, request and limit (default 8Gi).
#   --deadline <seconds>            activeDeadlineSeconds of each Job and of its pod template
#                                   (default 10800, over 600 and at most 43200).
#   --queue-wait <seconds>          how long a Job may wait in the queue before it starts (default
#                                   10800, at most 43200); one that has not started by then is a Job
#                                   that started no pod.
#   --shards-one <n>                the Jobs of each side's one-process file (default 3).
#   --shards-two <n>                the Jobs of each side's two-process file (default 6).
#   --sides <side>[,<side>]         head, base or both (default head,base).
#   --rows all                      runs every row of both witness files, not the check's rows
#                                   alone, for c-ordinary; the run fails on a row that passes at
#                                   the merge base and fails at the head, and is no check run
#                                   ("Every row" below).
#   --grep <regex>                  narrows the selected rows of a smoke run; the controls run
#                                   whole. summary.json records it and says that such a run is no
#                                   check run.
#   --dry-run                       render every manifest, validate each with a server-side dry
#                                   run, create nothing, and exit.
#
# Fixed here: one container of the image, /bin/bash running the in-Job script; no service account
# token; uid, gid and fsGroup 1000, no privilege escalation, every capability dropped and the
# RuntimeDefault seccomp profile; an 11Gi emptyDir at /work, inside 12Gi of ephemeral storage;
# a new pod only after the cluster stops one (a pod condition DisruptionTarget, such as a Spot
# reclaim on --node-selector's Spot class), at most 3 times, with podReplacementPolicy Failed; the
# Job fails at once when the check container exits nonzero, so a check that fails by itself never
# runs again, while a stopped pod's rows, which reached no verdict, all run again in the new pod;
# ttlSecondsAfterFinished 86400; a checkpoint of the results every 300 seconds while the rows run;
# and a time budget for each step of a Job, which ends 600 seconds before --deadline counted from
# the start of its script (the Job reads --deadline as SWJ_DEADLINE). Kubernetes counts the Job's
# own deadline from the Job's start, so the budget ends before that deadline by 600 seconds less
# the time the pod took to start, and after it for a pod that replaces a stopped one. Each step
# runs in the background, in a process group of its own: at the budget's end the Job stops the
# group (TERM, then KILL 5 seconds later), records the step's status as timeout and ends its
# script, whose last checkpoint uploads that step's log. A pod stopped at the Job's deadline takes
# the TERM within a second while a step runs, or else once the checkpoint in progress ends, whose
# token request and upload have 5 and 20 seconds at most; the TERM trap then stops the step and
# uploads its results and their seal the same way. Where a stalled upload spent 20 of the pod's 30
# seconds of grace, the stop's 5 seconds and an ordinary upload of each still fit in them. The two
# builds that download Go modules, head-build and base-build, first fetch the modules they compile,
# in up to three attempts of 120 seconds each, since go build retries no stalled module fetch: where
# none ends, the build does not run and its step records 124, or 137 where the last attempt was
# killed. Each also ends after 900 seconds of its own, and records 124 there; either way the Job
# ends at once and could not run. Each build's log stamps every line of its output with the time of
# day, go naming each package it compiles (GOFLAGS -v), and says how long the build ran, or had run
# when the bound stopped it. The install runs a second time where the first failed after a native
# module's prebuilt download timed out.
#
# The cache: with --cache, each Job reads and writes three kinds of object under its prefix, each
# named by what fixes its contents, in a layout other tools of these checks share:
#   legion-<commit>.tar.zst  repo/, a depth-1 repository of the commit with every blob, checked out
#   bun-cache-<the first 16 hex of the sha256 of bun.lock>.tar.zst
#                            bun-cache/, BUN_INSTALL_CACHE_DIR after an install from that bun.lock
#   playwright-chromium-<the playwright-core version bun.lock pins>.tar.zst
#                            the contents of PLAYWRIGHT_BROWSERS_PATH after `playwright install chromium`
# A step of its own restores each before the fetch it saves (cache-checkout, cache-bun,
# cache-browsers, and on the base side cache-base-checkout and, where the merge base's bun.lock
# differs, cache-base-bun), and where none was restored the step of the same name with -save
# writes it after that fetch, if it is still absent. Every build account can replace a cache
# object, so a Job uses a checkout object, in any run, only once its content is checked: it holds
# the commit, files and directories alone and no file of more than one link, git fsck --full
# --strict finds every object it holds sound and the commit's tree whole, and the checkout is made
# from hard links to those objects alone, with no fetch from GitHub. A run of both sides without
# --grep, a check run or a run of every row, uses a bun-cache or playwright-chromium object only
# where --cache-pin names it: the Job reads the pinned generation alone and checks its sha256, and
# reads no unpinned one, so it fetches that dependency from npm or Playwright instead. Any other run
# reads unpinned objects too, and a Job that used one writes no object from then on. So a pin's
# sha256 comes only from a Job's or a session's own build from upstream, by its own install or
# download, never from reading an object already in the cache; the driver cannot tell where a pin
# came from, so summary.json records every pin. An object over 2 GiB, one that holds no member, or
# one whose members hold over 6 GiB, by the sizes tar lists or by the bytes tar writes when it
# extracts them to a pipe that counts them, is rejected before it is unpacked; so is a checkout
# object whose files hold over 6 GiB or whose objects inflate to over 6 GiB. Each command a cache
# step runs on an object, its files or bun.lock ends after 300 seconds, and the object is then
# rejected. The installers still run after a restore, fetching only what it lacks. A cache step
# that fails to read, write or unpack an object, or rejects one, still passes, and the Job fetches
# from the network. The prefix should be one whose objects expire, since each commit adds a
# checkout object; a Job writes an expired object again. Each Job's verdict.json, and summary.json
# for the run, name every object a Job used, wrote or rejected: its path, its generation and
# sha256, and whether it was pinned, content-checked, unpinned, written or rejected.
#
# What --out holds once the run ends: manifests/<part>.json, each Job's manifest as created;
# jobs/<part>/, its results.sig and the generation of its results.tgz that the seal names, and
# what that holds (statuses, the log of each step, rows.json and shard-rows.json from `--list`,
# controls-report.json and collect-report.json from Playwright's JSON reporter, the witness records
# under results/, the script it ran, the commits it cloned, script-hashes, postgres-preload and,
# with --cache, cache-objects) beside verdict.json, this driver's reading of them;
# compare/<processes>.txt, compare-controls.ts's output; compare-install.log, the output of the
# install in the worktree compare-controls.ts runs from, copied there once the run writes --out
# (a run refused before its Jobs writes nothing to --out); and summary.json: the commit, the base,
# this driver's and the in-Job script's provenance, each file's provenance under scripts, the proof
# of each checkout under checkout, the image and its postgres step, every Job's name, results
# object and its sealed generation, each shard's counts and failing and skipped titles and the
# skips it may not make, the controls' verdicts, the rows of each side and process count, each
# comparison's output and exit status, why a row count or a comparison falls short or a comparison
# did not run, the row selection (row_selection, all where --rows all) and, where --rows all, each
# row that regresses at the head from the merge base (regressions), each row of the merge base that
# matches no row of the head (unmatched), each row of the merge base that asserts main's result
# and fails there (stale), each row of class recorded only that could not be judged, with why
# (unjudged), and each count's run of compare-rows.ts, with its pairs, exit and why it fell short
# (compare_rows), the grep, the cache, and the start and end times.
#
# Needs: a kubeconfig (--kubeconfig) whose identity may create, read and delete Jobs in the
# namespace (--namespace); kubectl, jq, git that reaches GitHub, gcloud with read access to the
# results bucket, tar, sha256sum, setsid, timeout, and bun at the commit's .bun-version, which
# installs every workspace of the commit in the driver's worktree of it for compare-controls.ts and
# reaches the npm registry for what its install cache lacks, with room in TMPDIR, outside the
# checkout, for that worktree and its node_modules (about 0.55 GB and 1.45 GB, as du counted them
# in a Legion pod); the script run unchanged from a checkout of this repository at --commit; the
# image by digest (--image), holding bash, git, curl 8.4.0 or later (an older one lets a body of
# unknown length past --max-filesize), jq, tar, bun, bunx, python3, go, PostgreSQL 18 in
# /usr/lib/postgresql/18 and /usr/share/postgresql/18 with pg_textsearch's library and extension
# files (each Job adds the preload in a copy of it, as above) and Chromium's libraries, and, with
# --cache, zstd and a tar that runs it, whose pods reach GitHub, the npm registry, Go's module
# proxy, Playwright's browser download and the metadata server of a Google identity that may write
# the results prefix (--results) and read and create objects under --cache; and the deployment's
# compute class, labels and annotations (--node-selector, --label, --annotation); it starts 18
# gVisor Jobs by default, each up to three hours, and nothing of its own.
#
# Exit statuses:
#
#   0  every control passed and skipped nothing in every Job, every row passed in every Job (where
#      --rows all, every row that passed at the merge base passed at the head, but a row the merge
#      base classes recorded only, whose head's record held a judgement and nothing the merge
#      base's did not; every row of the merge base matched one of the head, passed there where of
#      class lost as at main or lost to a limit, and recorded a judgement where recorded only) and
#      none skipped but, on the base side, exactly the report rows its listing holds, every Job kept
#      its witness records, every shard's record is the commit and script this driver named, the
#      shards together ran every row each file lists, and compare-controls.ts exited 0 for each
#      process count. summary.json says whether the run is a check run: one with --grep, with one
#      side alone or with --rows all is not, and structural-witness-production.sh refuses each. A
#      run of both sides without --grep, with --cache, uses content-checked checkout objects and
#      pinned bun and Chromium objects alone.
#   1  the Jobs ran and a row, a control or a comparison failed, a control skipped, a row skipped
#      that its Job may not skip or a report row ran on the base side, or a Job's record names
#      another commit or script than this driver's, or a file of its checkout that it ran differs
#      from its blob at the commit; where --rows all, a row that fails fails the run only where it
#      passed at the merge base, other than one the merge base classes recorded only, which fails
#      it where its record holds what the merge base's does not (an entry of its judgement's lists,
#      an error, or another order of its words on a surface both records hold), failed or passed,
#      or where it failed with no judgement; and a report of the rows that holds an error outside
#      its rows fails it too. A controls or rows report that ran no test and holds an error
#      is never one: it says the harness did not start, which is a 2 or, where each of its errors
#      is a wait that ran out, a 3.
#   2  the harness could not run: a usage error, a missing input, a checkout whose HEAD is not
#      --commit, this file not committed there or changed, one of the libraries each Job's script
#      begins with (job_libraries below) or compare-controls.ts not committed there, or under
#      --rows all compare-rows.ts, a checkout whose git status lists a file under the paths
#      compare-controls.ts and the harness come from, a TMPDIR inside the checkout, a worktree of
#      --commit that could not be made, whose install failed or from which compare-controls.ts or
#      compare-rows.ts does not load, a comparison or a judgement of rows whose worktree was no
#      longer --commit's when it would have run, a manifest the namespace refused, a Job that
#      started no pod, a Job that stopped before its controls or its rows other than at its
#      deadline or its time budget (a build that did not end within its own bound, or whose module
#      fetch ran out of every attempt, or whose installs or builds changed a file of its checkout
#      under those paths, among them), a
#      Job whose controls or rows wrote no report, or a report that ran no test and holds an error
#      other than a wait that ran out, a Job whose listing of its rows or of its shard failed, a Job
#      that could not keep its witness records, a base-side Job that listed no rows, a shard whose
#      rows finished other than the rows Playwright's listing of its shard gives it, shards whose
#      listings of their shards do not hold the file's rows, a Job of a check run or of a run of
#      every row whose record names a cache object it used neither content-checked nor at its pin,
#      missing results, or results whose seal is missing or does not verify under the Job's key, or
#      whose sealed generation could not be read, differs from the sha256 its seal names or holds a
#      member that is neither a file nor a directory, whatever the Job's deadline: none of a Job's
#      own records can be read without its seal, so a Job stopped at its deadline before it sealed
#      its results is a 2, not a 3; or shards that together did not run every row or a comparison
#      without every shard's records, for a cause other than a Job that reached no verdict; or,
#      where --rows all, a row of the merge base that matches no row of the head, a row of the
#      merge base of class lost as at main or lost to a limit that fails there, a row of class
#      recorded only that cannot be judged (no record or no judgement at the merge base, or none at
#      the head where that row passed), or a count whose compare-rows.ts exited other than 0 or
#      printed other than one verdict of a known kind for each pair.
#      Nothing is proved either way.
#   3  a Job reached no verdict, as its sealed results say: its controls or its rows had not
#      finished by its deadline, one of its steps reached its time budget, or the harness of its
#      controls or rows did not start within its own wait, so their report ran no test and holds
#      no other error. The rows such Jobs did not run, and a comparison their records are missing
#      from, count here too where every other shard ran exactly the rows Playwright gave it.
#      Nothing is proved either way.
#   4  a --grep run whose rows, controls and Jobs all passed as for 0, and whose comparisons that
#      ran passed, but where compare-controls.ts compares no record of a process count, since
#      neither side's records hold one it compares or each they hold is a row main cannot produce,
#      so that comparison counts as not run (exit null in summary.json, with the reason
#      "compare-controls compares no record of either side: they hold none it compares, or only
#      rows main cannot produce"). The run proves its rows alone, and summary.json's verdict is
#      "rows only", never "pass". Without --grep such records are a failed comparison, a 1.
#
# A run with more than one of these exits 1 where anything failed, else 2 where anything could not
# run, else 3 where a Job reached no verdict, else 4; summary.json gives each Job's own verdict and
# reasons. Read the verdict from the Jobs' own statuses and Playwright reports, never from a Job's
# phase: a Job is Failed whenever its script exits nonzero, as it does on a failed row as well as on
# a broken build, and Complete says only that its container exited 0.
#
# This script is synchronous, runs for as long as its slowest Job (hours with the defaults), and its
# clean-up, which deletes every Job of the run, is a trap, so a role that runs it from its own bash
# tool runs it detached, the way docs/kubernetes.md, "Running a workload in the cluster from a
# role", sets out: the tool kills a call that runs past its timeout faster than any trap runs. Run
# it with --dry-run first:
#
#   log=$(mktemp "${TMPDIR:-/tmp}/structural-witness.XXXXXX")
#   flock "$log" setsid -f bash scripts/e2e/structural-witness-job.sh \
#     --commit <sha> --image <ref>@sha256:<digest> --namespace <namespace> \
#     --kubeconfig <path> --results gs://<bucket>/<prefix> --node-selector <key=value> \
#     --label <key=value> … --annotation <key=value> … --out <directory> \
#     > "$log" 2>&1 < /dev/null
#   flock "$log" cat "$log"     # waits for the run to end, then prints everything it printed

# The rest of this file is one group, which bash reads whole before it runs any of it. Bash reads
# the later commands of a script file only as it reaches them, and this one runs for hours, so a
# rewrite of the file in place while it runs would otherwise change what runs after the hash of the
# file that runs is taken below.
{
set -euo pipefail

poll=30                   # how often the wait reads the Jobs' conditions
margin=900                # past a Job's deadline, for its last status to reach the manager
job_ttl=86400             # after it finishes; docs/kubernetes.md allows 86400
work_volume=11Gi          # the emptyDir at /work: both checkouts, both builds, caches, records
ephemeral_storage=12Gi    # the container's disk, which holds that volume
prefix=structural-witness-
run_label_key=structural-witness-run
part_label_key=structural-witness-part

commit=""
base=""
image=""
namespace=""
kubeconfig=""
results=""
cache=""
cache_pins=()
node_selector=""
out=""
labels=()
annotations=()
managed_by=""
runtime_class=gvisor
cpu=4
cpu_limit=8
memory=8Gi
deadline=10800
queue_wait=10800
shards_one=3
shards_two=6
sides=head,base
# The rows c-structural runs, by their titles: the header-row deletes (T-api-delete-row,
# T-menu-delete-type, the promotion table repair makes after a delete that promotes no row, and the
# deliberate deletes of the last body row) and T-two-header-deletes, and every list case (K-tab,
# K-shift-tab, K-set-markup, K-markdown-replace, their moves, retypes and deliberate deletes), each
# with its variants; every single-writer control of the table and list classes, which c-ordinary
# compares with the merge base's; and the deliberate-delete report rows (c-report).
check_rows='witness (control:T-|control:K-|T-(api-delete|menu-delete|two-header|repair-promote)|K-|c-report:)'
row_selection=check
grep_rows=""
grep_given=0
dry_run=0

structural_witness_usage() {
  cat << 'USAGE'
usage: scripts/e2e/structural-witness-job.sh --commit <40 hex> [--base <40 hex>]
         --image <ref>@sha256:<64 hex> --namespace <namespace> --kubeconfig <path>
         --results gs://<bucket>/<prefix> --node-selector <key=value>[,<key=value>…]
         --out <directory> [--cache gs://<bucket>/<prefix> [--cache-pin <object>=<generation>:<sha256>]…]
         [--label <key=value>]… [--annotation <key=value>]… [--managed-by <controller>]
         [--runtime-class <name>] [--cpu <quantity>] [--cpu-limit <quantity>]
         [--memory <quantity>] [--deadline <seconds>] [--queue-wait <seconds>]
         [--shards-one <n>] [--shards-two <n>] [--sides head,base] [--rows all] [--grep <regex>]
         [--dry-run]

  --commit         the commit to build and run, this checkout's HEAD; both sides run its witness
                   harness.
  --base           its merge base; the default is git merge-base of the commit and the default
                   branch, refused when that is the commit itself.
  --image          the image every Job runs, by digest.
  --namespace      the namespace the Jobs run in.
  --kubeconfig     the kubeconfig every kubectl call of this driver uses.
  --results        gs://<bucket>/<prefix>, where each Job uploads its results.
  --node-selector  the compute class the pods select.
  --out            where the results and summary.json go: absent or empty, outside this checkout.
  --cache          gs://<bucket>/<prefix>, the shared dependency cache the Jobs read and write.
  --cache-pin      a bun-cache or playwright-chromium object of the cache, read only at that
                   generation and only with that sha256; repeatable. A check run, or a run of
                   every row, reads no other.
  --label          a label on each Job and on its pod template; repeatable.
  --annotation     an annotation on each Job and on its pod template; repeatable.
  --managed-by     spec.managedBy of each Job, as a MultiKueue manager requires.
  --runtime-class  the pods' runtimeClassName (default gvisor).
  --cpu            the container's CPU request (default 4).
  --cpu-limit      its CPU limit (default 8).
  --memory         its memory, request and limit (default 8Gi).
  --deadline       activeDeadlineSeconds of each Job and its pod, over 600 and at most 43200
                   (default 10800); each step's budget ends 600 seconds before it.
  --queue-wait     how long a Job may wait to start, at most 43200 (default 10800).
  --shards-one     Jobs for each side's one-process file (default 3).
  --shards-two     Jobs for each side's two-process file (default 6).
  --sides          head, base or head,base (default head,base).
  --rows all       runs every row of both witness files; the run fails on a row that passes at
                   the merge base and fails at the head, and is no check run.
  --grep           narrows the selected rows of a smoke run, which is no check run.
  --dry-run        render every manifest, validate each with a server-side dry run, create
                   nothing, and exit.

The values of --image, --namespace, --kubeconfig, --results, --node-selector, --cache and of the
labels and annotations are the deployment's own; this public repository carries none of them.

exit statuses: 0 every row, control and comparison passed; 1 the Jobs ran and one failed; 2 the
harness could not run and nothing is proved; 3 a Job reached no verdict before its deadline, a
step's time budget or its harness's wait to start ran out; 4 a --grep run passed, but neither
side's records of a process count hold a record compare-controls.ts compares, so it compared
nothing there: the run proves its rows alone.
USAGE
}

structural_witness_refuse() {
  echo "structural-witness-job: $*" >&2
  echo >&2
  structural_witness_usage >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift; continue ;;
    -h | --help) structural_witness_usage; exit 0 ;;
    --*=*) option=${1%%=*}; value=${1#*=}; shift ;;
    --*) [ $# -ge 2 ] || structural_witness_refuse "$1 takes a value"; option=$1; value=$2; shift 2 ;;
    *) structural_witness_refuse "unknown argument $1" ;;
  esac
  case "$option" in
    --commit) commit=$value ;;
    --base) base=$value ;;
    --image) image=$value ;;
    --namespace) namespace=$value ;;
    --kubeconfig) kubeconfig=$value ;;
    --results) results=$value ;;
    --cache) cache=$value ;;
    --cache-pin) cache_pins+=("$value") ;;
    --node-selector) node_selector=$value ;;
    --out) out=$value ;;
    --label) labels+=("$value") ;;
    --annotation) annotations+=("$value") ;;
    --managed-by) managed_by=$value ;;
    --runtime-class) runtime_class=$value ;;
    --cpu) cpu=$value ;;
    --cpu-limit) cpu_limit=$value ;;
    --memory) memory=$value ;;
    --deadline) deadline=$value ;;
    --queue-wait) queue_wait=$value ;;
    --shards-one) shards_one=$value ;;
    --shards-two) shards_two=$value ;;
    --sides) sides=$value ;;
    --rows)
      [ "$value" = all ] || structural_witness_refuse "--rows $value: the one selection --rows takes is all"
      row_selection=all
      ;;
    --grep) grep_rows=$value; grep_given=1 ;;
    *) structural_witness_refuse "unknown option $option" ;;
  esac
done

# ---------------------------------------------------------------------------------------------
# The inputs, each checked before anything is read or created, so a mistyped one is a refusal here
# and not a Job that the scheduler never places or that builds for an hour and then fails.
# ---------------------------------------------------------------------------------------------
sha_shape='^[0-9a-f]{40}$'
[ -n "$commit" ] || structural_witness_refuse "no --commit: name the commit to build and run, as 40 lowercase hex digits"
[[ $commit =~ $sha_shape ]] || structural_witness_refuse "--commit $commit is not 40 lowercase hex digits"
if [ -n "$base" ]; then
  [[ $base =~ $sha_shape ]] || structural_witness_refuse "--base $base is not 40 lowercase hex digits"
  [ "$base" != "$commit" ] || structural_witness_refuse "--base equals --commit: a commit compared with itself is no negative control"
fi
# A digest and nothing else: a tag is mutable, and a run on an image nobody can name again proves
# nothing (docs/kubernetes.md, "Pin by digest").
digest_shape='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
[ -n "$image" ] || structural_witness_refuse "no --image: name the image the Jobs run, by digest"
[[ $image =~ $digest_shape ]] || structural_witness_refuse "the image $image is not a digest reference <ref>@sha256:<64 hex>"
kubernetes_name='^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'
[ -n "$namespace" ] || structural_witness_refuse "no --namespace: name the namespace the Jobs run in"
[[ $namespace =~ $kubernetes_name ]] || structural_witness_refuse "the namespace $namespace is no Kubernetes name"
[ -n "$kubeconfig" ] || structural_witness_refuse "no --kubeconfig: name the kubeconfig of the API server that admits the Jobs"
if [ ! -f "$kubeconfig" ] || [ ! -r "$kubeconfig" ]; then
  structural_witness_refuse "the kubeconfig $kubeconfig is no readable file"
fi
# structural_witness_gs_url <option> <url>: the gs://<bucket>/<prefix> URL an option names, with no
# trailing slash, in gs_url, its bucket in gs_bucket and its prefix in gs_prefix; or a refusal
# naming the option.
structural_witness_gs_url() {
  local option=$1
  gs_url=${2%/}
  [[ $gs_url =~ ^gs://([a-z0-9][-a-z0-9_.]{1,220}[a-z0-9])/(.+)$ ]] ||
    structural_witness_refuse "$option $gs_url is not gs://<bucket>/<prefix>"
  gs_bucket=${gs_url#gs://}
  gs_bucket=${gs_bucket%%/*}
  gs_prefix=${gs_url#gs://"$gs_bucket"/}
  [[ $gs_prefix =~ ^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$ ]] ||
    structural_witness_refuse "the prefix $gs_prefix of $option holds a character other than letters, digits, -, _, . and /"
  case "/$gs_prefix/" in
    */./* | */../*) structural_witness_refuse "the prefix $gs_prefix of $option holds a . or .. segment" ;;
  esac
}
[ -n "$results" ] || structural_witness_refuse "no --results: name gs://<bucket>/<prefix>, where the Jobs upload their results"
structural_witness_gs_url --results "$results"
bucket=$gs_bucket
results_prefix=$gs_prefix
cache_bucket=""
cache_prefix=""
if [ -n "$cache" ]; then
  structural_witness_gs_url --cache "$cache"
  cache=$gs_url
  cache_bucket=$gs_bucket
  cache_prefix=$gs_prefix
fi
[ -n "$node_selector" ] || structural_witness_refuse "no --node-selector: the namespace's admission requires the deployment's compute class"
[ -n "$out" ] || structural_witness_refuse "no --out: name the directory the results are downloaded to"
[[ $runtime_class =~ ^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$ ]] || structural_witness_refuse "--runtime-class $runtime_class is no Kubernetes name"
if [ -n "$managed_by" ]; then
  if ! [[ $managed_by =~ ^[A-Za-z0-9]([-A-Za-z0-9_./]*[A-Za-z0-9])?$ ]] || [ "${#managed_by}" -gt 63 ]; then
    structural_witness_refuse "--managed-by $managed_by is no controller name of at most 63 characters"
  fi
fi
cpu_shape='^([0-9]+(\.[0-9]+)?|[0-9]+m)$'
[[ $cpu =~ $cpu_shape ]] || structural_witness_refuse "--cpu $cpu is no CPU quantity"
[[ $cpu_limit =~ $cpu_shape ]] || structural_witness_refuse "--cpu-limit $cpu_limit is no CPU quantity"
[[ $memory =~ ^[0-9]+(\.[0-9]+)?(Ki|Mi|Gi|Ti|k|M|G|T)?$ ]] || structural_witness_refuse "--memory $memory is no quantity"
[[ $deadline =~ ^[1-9][0-9]*$ ]] || structural_witness_refuse "--deadline $deadline is no whole number of seconds"
[ "$deadline" -le 43200 ] || structural_witness_refuse "--deadline $deadline is over 43200, the longest docs/kubernetes.md allows a workload"
[ "$deadline" -gt 600 ] || structural_witness_refuse "--deadline $deadline leaves no step a budget: each step ends 600 seconds before the deadline"
[[ $queue_wait =~ ^[1-9][0-9]*$ ]] || structural_witness_refuse "--queue-wait $queue_wait is no whole number of seconds"
[ "$queue_wait" -le 43200 ] || structural_witness_refuse "--queue-wait $queue_wait is over 43200"
for shards in "$shards_one" "$shards_two"; do
  if ! [[ $shards =~ ^[1-9][0-9]*$ ]] || [ "$shards" -gt 64 ]; then
    structural_witness_refuse "a shard count, $shards, is no whole number from 1 to 64"
  fi
done
run_head=0
run_base=0
IFS=, read -r -a side_list <<< "$sides"
for side in "${side_list[@]}"; do
  case "$side" in
    head) run_head=1 ;;
    base) run_base=1 ;;
    *) structural_witness_refuse "--sides names $side; a side is head or base" ;;
  esac
done
[ $((run_head + run_base)) -gt 0 ] || structural_witness_refuse "--sides names no side"
[ "$row_selection" != all ] || [ "$run_head$run_base" = 11 ] ||
  structural_witness_refuse "--rows all judges each row of the head against the merge base's, so it runs both sides: leave --sides out"
if [ "$grep_given" -eq 1 ]; then
  [ -n "$grep_rows" ] || structural_witness_refuse "--grep is empty; leave it out to run every selected row"
  [[ ! $grep_rows =~ [[:cntrl:]] ]] || structural_witness_refuse "--grep holds a control character"
fi
# The one pattern each Job hands Playwright's --grep: the check's rows, or every row where
# --rows all, and, in a smoke run, only those that --grep also matches.
if [ "$row_selection" = all ]; then
  job_grep=$grep_rows
else
  job_grep=$check_rows
  [ "$grep_given" -eq 0 ] || job_grep="^(?=.*(?:$check_rows))(?=.*(?:$grep_rows))"
fi

# structural_witness_map_add <JSON object> <key> <value>: the object with one more member.
structural_witness_map_add() { jq -c --arg k "$2" --arg v "$3" '. + {($k): $v}' <<< "$1"; }

command -v jq > /dev/null 2>&1 || structural_witness_refuse "no jq on PATH: the manifests, the verdict and summary.json are written with it"

# Each pin names a bun-cache or playwright-chromium object of the cache with the one generation and
# sha256 a Job may read of it, as {generation, sha256}. A checkout object takes none: each Job
# checks its content instead. A pin of that shape splits at its one = and its one :, so its parts
# are cut from it rather than read from BASH_REMATCH, whose words the settings scan of
# scripts/e2e/lib/start-settings.test.ts cannot follow.
cache_pin_shape='^(bun-cache-[0-9a-f]{16}|playwright-chromium-[0-9A-Za-z.+-]+)\.tar\.zst=[1-9][0-9]*:[0-9a-f]{64}$'
cache_pins_json='{}'
for cache_pin in "${cache_pins[@]}"; do
  [ -n "$cache" ] || structural_witness_refuse "--cache-pin $cache_pin without --cache, which names the cache it pins an object of"
  [[ $cache_pin =~ $cache_pin_shape ]] ||
    structural_witness_refuse "--cache-pin $cache_pin is not <object>=<generation>:<sha256> of a bun-cache-<16 hex>.tar.zst or playwright-chromium-<version>.tar.zst object; a checkout object is checked by its content and takes no pin"
  cache_pin_object=${cache_pin%%=*}
  cache_pin_generation=${cache_pin#*=}
  cache_pin_generation=${cache_pin_generation%%:*}
  [ "$(jq -r --arg k "$cache_pin_object" 'has($k)' <<< "$cache_pins_json")" = false ] ||
    structural_witness_refuse "--cache-pin names $cache_pin_object twice"
  cache_pins_json=$(jq -c --arg k "$cache_pin_object" --arg g "$cache_pin_generation" --arg s "${cache_pin##*:}" \
    '. + {($k): {generation: $g, sha256: $s}}' <<< "$cache_pins_json")
done
# The pins as SWJ_CACHE_PINS gives them each Job: <object>=<generation>:<sha256>, space-separated.
cache_pins_env=$(jq -r 'to_entries | map("\(.key)=\(.value.generation):\(.value.sha256)") | join(" ")' <<< "$cache_pins_json")

# The compute class, as the nodeSelector map. Each pair is checked rather than pasted. A key given
# twice, of the selector, the labels or the annotations, is refused: which of the two the manifest
# kept would be a guess.
qualified='^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$'
label_value='^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$'
selector_json='{}'
declare -A seen=()
IFS=, read -r -a selector_pairs <<< "$node_selector"
for pair in "${selector_pairs[@]}"; do
  [[ $pair == *=* ]] || structural_witness_refuse "the node selector entry $pair is no key=value pair"
  [[ ${pair%%=*} =~ $qualified ]] || structural_witness_refuse "the node selector key ${pair%%=*} is no label key"
  [[ ${pair#*=} =~ $label_value ]] || structural_witness_refuse "the node selector value ${pair#*=} is no label value"
  [ -z "${seen["selector:${pair%%=*}"]:-}" ] || structural_witness_refuse "the node selector key ${pair%%=*} is given twice"
  seen["selector:${pair%%=*}"]=1
  selector_json=$(structural_witness_map_add "$selector_json" "${pair%%=*}" "${pair#*=}")
done
[ "$selector_json" != '{}' ] || structural_witness_refuse "the node selector named no pair"

# The labels and annotations, each on the Job and on its pod template.
labels_json='{}'
annotations_json='{}'
for pair in "${labels[@]}"; do
  [[ $pair == *=* ]] || structural_witness_refuse "the label $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || structural_witness_refuse "the label key $key is no label key"
  if [ "$key" = "$run_label_key" ] || [ "$key" = "$part_label_key" ]; then
    structural_witness_refuse "the label $key is this driver's own"
  fi
  if ! [[ ${pair#*=} =~ $label_value ]] || [ "${#pair}" -gt $((${#key} + 64)) ]; then
    structural_witness_refuse "the label value of $key is no label value: at most 63 letters, digits, -, _ and ."
  fi
  [ -z "${seen["label:$key"]:-}" ] || structural_witness_refuse "the label $key is given twice"
  seen["label:$key"]=1
  labels_json=$(structural_witness_map_add "$labels_json" "$key" "${pair#*=}")
done
for pair in "${annotations[@]}"; do
  [[ $pair == *=* ]] || structural_witness_refuse "the annotation $pair is no key=value pair"
  key=${pair%%=*}
  [[ $key =~ $qualified ]] || structural_witness_refuse "the annotation key $key is no annotation key"
  [ -z "${seen["annotation:$key"]:-}" ] || structural_witness_refuse "the annotation $key is given twice"
  seen["annotation:$key"]=1
  annotations_json=$(structural_witness_map_add "$annotations_json" "$key" "${pair#*=}")
done

for tool in kubectl git gcloud bun tar sha256sum setsid timeout; do
  command -v "$tool" > /dev/null 2>&1 || structural_witness_refuse "no $tool on PATH"
done

# ---------------------------------------------------------------------------------------------
# Provenance. The file that runs must be the blob that its checkout's HEAD holds, byte for byte, and
# that HEAD must be --commit, so the bytes that judge the run are the commit's that the Jobs build.
# ---------------------------------------------------------------------------------------------
self=$(readlink -f -- "${BASH_SOURCE[0]}")
repo_root=$(git -C "$(dirname -- "$self")" rev-parse --show-toplevel 2> /dev/null) ||
  structural_witness_refuse "$self is in no git checkout, so no commit holds the bytes that run"
driver_path=$(realpath --relative-to="$repo_root" -- "$self")
driver_commit=$(git -C "$repo_root" rev-parse --verify --quiet HEAD) || structural_witness_refuse "the checkout $repo_root has no HEAD commit"
driver_blob=$(git -C "$repo_root" rev-parse --verify --quiet "$driver_commit:$driver_path") ||
  structural_witness_refuse "$driver_path is not committed at HEAD ($driver_commit): a run of a driver that no commit holds proves nothing; commit it and run it from that checkout"
driver_hash=$(git -C "$repo_root" hash-object -- "$self")
[ "$driver_hash" = "$driver_blob" ] ||
  structural_witness_refuse "the file that runs, $self, hashes to $driver_hash, not to its blob $driver_blob at HEAD ($driver_commit): run it unchanged from the commit that holds it"
[ "$driver_commit" = "$commit" ] ||
  structural_witness_refuse "the checkout's HEAD is $driver_commit, not --commit $commit: run the driver from a checkout of the commit it builds"
origin=$(git -C "$repo_root" remote get-url origin 2> /dev/null) ||
  structural_witness_refuse "the checkout $repo_root has no remote origin, so the repository the Jobs clone is unknown"
repository=${origin%/}
repository=${repository%.git}
[[ $repository =~ ^(https://github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)$ ]] ||
  structural_witness_refuse "the checkout's origin $origin is no GitHub repository, which the Jobs clone the commit from"
repository=${repository#https://github.com/}
repository=${repository#git@github.com:}
repository=${repository#ssh://git@github.com/}
repository_url=https://github.com/$repository.git

out=$(realpath -m -- "$out")
case "$out/" in
  "$repo_root"/*) structural_witness_refuse "--out $out is inside the checkout $repo_root, whose jj working copy would take the results into a commit" ;;
esac
if [ -e "$out" ]; then
  [ -d "$out" ] || structural_witness_refuse "--out $out is not a directory"
  [ -z "$(ls -A -- "$out")" ] || structural_witness_refuse "--out $out is not empty; name a directory of this run's own"
fi

compare_script=packages/dispatch/e2e/witness/compare-controls.ts
rows_script=packages/dispatch/e2e/witness/compare-rows.ts
# The scripts that run from the worktree below, each {path, blob, label}, where label names it on
# the banner, and, once the worktree is checked, hash: compare-controls.ts, and compare-rows.ts,
# which judges the rows of a run of every row that the merge base classes recorded only, so only
# such a run needs it.
worktree_scripts_json='[]'
# structural_witness_worktree_script <path> <label> <what no commit holds without it>
structural_witness_worktree_script() {
  local blob
  blob=$(git -C "$repo_root" rev-parse --verify --quiet "$commit:$1") ||
    structural_witness_refuse "$1 is not committed at $commit, so no commit holds $3"
  worktree_scripts_json=$(jq -c --arg path "$1" --arg blob "$blob" --arg label "$2" \
    '. + [{path: $path, blob: $blob, label: $label}]' <<< "$worktree_scripts_json")
}
structural_witness_worktree_script "$compare_script" comparison "the comparison this driver runs"
[ "$row_selection" != all ] ||
  structural_witness_worktree_script "$rows_script" "row verdicts" "the judgement of the rows the merge base records only"

# The libraries each Job's script begins with, in this order, before its checkout could hold them:
# host_tools, with which the drivers' one isolation of homes, caches and inherited settings
# (dispatch_driver_isolate_work) links bun, bunx and python3; that isolation, which must hold from
# the Job's first step; and the cache's functions, whose restores run before the Job's checkout.
# The script holds each one's blob at the commit, read from git and not from the checkout's file,
# which can change after this start.
job_libraries=(scripts/e2e/lib/host-tools.sh scripts/e2e/lib/dispatch-driver.sh scripts/e2e/lib/structural-witness-cache.sh)
job_library_blobs=()
job_libraries_json='[]'
for path in "${job_libraries[@]}"; do
  library_blob=$(git -C "$repo_root" rev-parse --verify --quiet "$commit:$path") ||
    structural_witness_refuse "$path is not committed at $commit, so no commit holds a library each Job's script begins with"
  job_library_blobs+=("$library_blob")
  job_libraries_json=$(jq -c --arg path "$path" --arg blob "$library_blob" '. + [{path: $path, blob: $blob}]' <<< "$job_libraries_json")
done

# The files of its checkout each Job runs, which IN_JOB_SCRIPT's script-hashes step hashes: each is
# held to its blob at the commit.
job_config=packages/dispatch/e2e/playwright.config.ts
job_server=packages/dispatch/e2e/run-server.sh
job_spec_one=packages/dispatch/e2e/concurrent-witness.e2e.ts
job_spec_two=packages/dispatch/e2e/concurrent-witness.multiprocess.e2e.ts
job_builder=packages/envoy/scripts/build-dispatch-build.sh
declare -A file_blob=()
job_files_json='[]'
for path in "$job_config" "$job_server" "$job_spec_one" "$job_spec_two" "$job_builder"; do
  file_blob[$path]=$(git -C "$repo_root" rev-parse --verify --quiet "$commit:$path") ||
    structural_witness_refuse "$path is not committed at $commit, so no commit holds a file the Jobs run"
  job_files_json=$(jq -c --arg path "$path" --arg blob "${file_blob[$path]}" '. + [{path: $path, blob: $blob}]' <<< "$job_files_json")
done
# structural_witness_files_of <side> <processes>: the files a Job of that side and process count
# runs from its checkout, as its script-hashes step names them.
structural_witness_files_of() {
  local spec=$job_spec_one
  [ "$2" = 1 ] || spec=$job_spec_two
  printf '%s\n' "$job_config" "$job_server" "$spec"
  [ "$1" != base ] || printf '%s\n' "$job_builder"
}

# The paths the harness, the spec's modules, the scripts they start, compare-controls.ts and the
# modules it imports come from, to which each Job holds its own checkout (SWJ_CHECKOUT_PATHS).
# Past this start nothing this driver runs comes from this checkout's files there: the comparison
# runs from a worktree of the commit, and each Job's script from the commit's blobs. c-structural
# counts a run only where summary.json shows that the checkout it ran from held no file there,
# tracked or not, other than the commit's; in a jj workspace git's HEAD is the working copy's
# parent while the working copy can hold edits.
checkout_paths=(packages/dispatch packages/contracts packages/test-fixtures packages/proof-editor scripts/e2e)
checkout_status=$(git -C "$repo_root" status --porcelain --untracked-files=all -- "${checkout_paths[@]}") ||
  structural_witness_refuse "git status failed in $repo_root, so whether its files are $commit's is unknown"
[ -z "$checkout_status" ] ||
  structural_witness_refuse "git status lists files under ${checkout_paths[*]} in $repo_root that are not $commit's:"$'\n'"$(head -n 20 <<< "$checkout_status")"$'\n'"run the driver from a checkout with none"
checkout_paths_json=$(printf '%s\n' "${checkout_paths[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')

# The driver's own directory, which holds the worktree and its install (about 2 GB), is outside
# the checkout for the reason --out is.
work_parent=$(realpath -m -- "${TMPDIR:-/tmp}")
case "$work_parent/" in
  "$repo_root"/*) structural_witness_refuse "TMPDIR $work_parent is inside the checkout $repo_root, whose jj working copy would take the driver's worktree and its install into a commit: set TMPDIR outside it" ;;
esac
work=$(mktemp -d "$work_parent/structural-witness-job.XXXXXX")
run_id=""
created_any=0
compare_tree=""

# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
structural_witness_cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP                        # this shell ignores any further stop
  set +e
  # Each kubectl runs under `setsid -w`, in a session of its own, out of this group: kubectl dies of
  # a SIGTERM it inherited ignored, and its waits catch SIGINT and SIGHUP too.
  if [ "$created_any" -eq 1 ]; then
    echo "== cleanup: deleting the Jobs of run $run_id ($run_selector)"
    setsid -w kubectl --kubeconfig "$kubeconfig" -n "$namespace" delete jobs -l "$run_selector" \
      --ignore-not-found --timeout=300s ||
      {
        echo "cleanup: the delete failed; list and delete them with kubectl -n <namespace> delete jobs -l $run_selector"
        [ "$status" -ne 0 ] || status=2
      }
    setsid -w kubectl --kubeconfig "$kubeconfig" -n "$namespace" get jobs -l "$run_selector"
  fi
  if [ -n "$compare_tree" ] && [ -e "$compare_tree" ]; then
    git -C "$repo_root" worktree remove --force "$compare_tree" ||
      echo "cleanup: git worktree remove --force $compare_tree failed; once it is gone, git -C $repo_root worktree prune drops its record"
  fi
  rm -rf -- "$work"
  echo "structural-witness-job: exit $status"
  exit "$status"
}
trap structural_witness_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# compare-controls.ts, compare-rows.ts and every module they import run from a worktree of the
# commit that this driver makes in its own directory and removes at its exit, never from the
# checkout, which may change in the hours the Jobs run (the header says how). The install runs no
# install script: what they import, the workspace's own modules, which the install links, and the
# files of the dependencies those import, loads without one. Its log stays in the driver's own
# directory until the run writes --out, so that a refused run leaves --out as it found it.
compare_tree=$work/commit
compare_install_log=$work/compare-install.log
git -C "$repo_root" -c core.hooksPath=/dev/null worktree add -q --detach "$compare_tree" "$commit" > "$work/worktree-add.log" 2>&1 || {
  cat "$work/worktree-add.log" >&2
  structural_witness_refuse "git worktree add --detach of $commit failed in $repo_root, so compare-controls.ts has no tree of the commit to run from"
}
compare_tree_at=$(date -u +%FT%TZ)
if ! (cd "$compare_tree" && bun install --frozen-lockfile --ignore-scripts) > "$compare_install_log" 2>&1; then
  tail -n 40 "$compare_install_log" >&2
  structural_witness_refuse "bun install --frozen-lockfile --ignore-scripts failed in the worktree of $commit; its last 40 lines are above"
fi

# compare-controls.ts and compare-rows.ts with no arguments load every module they import statically
# and then print their usage and exit 2, so a worktree that cannot load them is refused before any
# Job starts. The Markdown engine compare-rows.ts reads with (markdownTree in surfaces.ts) starts
# only at its first Markdown read, so a worktree whose engine cannot start passes here, and each
# pair whose Markdown it could not read is unjudged.
while IFS=$'\t' read -r script _; do
  script_rc=0
  (cd "$compare_tree" && bun "$script") > "$work/script-usage" 2>&1 || script_rc=$?
  if [ "$script_rc" -ne 2 ] || ! grep -q "^usage: bun e2e/witness/${script##*/}" "$work/script-usage"; then
    cat "$work/script-usage" >&2
    structural_witness_refuse "bun $script does not load in the worktree of $commit (exit $script_rc)"
  fi
done < <(jq -r '.[] | [.path, .blob] | @tsv' <<< "$worktree_scripts_json")

# structural_witness_tree_fault: why the worktree is no longer the commit's tree for the comparison
# and the judgement of the rows to run from, or nothing: its HEAD is another commit,
# compare-controls.ts or compare-rows.ts is not its blob there, or git status lists a file of it;
# the install's node_modules are files git ignores.
structural_witness_tree_fault() {
  local head hash status script blob
  head=$(git -C "$compare_tree" rev-parse --verify --quiet HEAD) || head=""
  if [ "$head" != "$commit" ]; then
    echo "the worktree $compare_tree has HEAD [$head], not $commit"
    return 0
  fi
  while IFS=$'\t' read -r script blob; do
    hash=$(git -C "$compare_tree" hash-object -- "$compare_tree/$script" 2> /dev/null) || hash=""
    if [ "$hash" != "$blob" ]; then
      echo "$script in the worktree $compare_tree hashes to [$hash], not to its blob $blob at $commit"
      return 0
    fi
  done < <(jq -r '.[] | [.path, .blob] | @tsv' <<< "$worktree_scripts_json")
  status=$(git -C "$compare_tree" status --porcelain --untracked-files=all 2>&1) || {
    echo "git status failed in the worktree $compare_tree: ${status//$'\n'/; }"
    return 0
  }
  status=$(head -n 20 <<< "$status")
  [ -z "$status" ] || echo "git status lists files of the worktree $compare_tree that are not $commit's: ${status//$'\n'/; }"
}
tree_fault=$(structural_witness_tree_fault)
[ -z "$tree_fault" ] || structural_witness_refuse "after its install, $tree_fault"
while IFS=$'\t' read -r script _; do
  worktree_scripts_json=$(jq -c --arg path "$script" \
    --arg hash "$(git -C "$compare_tree" hash-object -- "$compare_tree/$script")" \
    'map(if .path == $path then . + {hash: $hash} else . end)' <<< "$worktree_scripts_json")
done < <(jq -r '.[] | [.path, .blob] | @tsv' <<< "$worktree_scripts_json")

# ---------------------------------------------------------------------------------------------
# The in-Job script. Each Job's command writes this text to /work/job.sh and runs it, after the text
# of the libraries that hold host_tools, the drivers' shared isolation and the cache's functions
# (job_libraries above); the text is this file's own bytes, so the blob above pins it too.
# ---------------------------------------------------------------------------------------------
IFS= read -r -d '' job_script << 'IN_JOB_SCRIPT' || true
# shellcheck shell=bash disable=SC2317 # the EXIT trap runs structural_witness_finish, and structural_witness_step runs the functions it names
# The script each Job of scripts/e2e/structural-witness-job.sh runs, written into the Job's command
# by that driver, whose header says what the run proves, after the text of
# scripts/e2e/lib/host-tools.sh, scripts/e2e/lib/dispatch-driver.sh and
# scripts/e2e/lib/structural-witness-cache.sh. It clones the commit, builds it and, on the base
# side, the merge base's server and dashboard, lists the rows of its witness file and of its shard,
# records the hash of each file of its checkout that it runs, runs the observer and store-gate
# controls, then its shard of the rows, and uploads its statuses, logs, Playwright reports and
# witness records to the results object the driver names, after every step; it seals the last of
# those uploads with results.sig. The rest of the script is one group, which bash reads whole
# before it runs any of it, so that a step that rewrote /work/job.sh in place would change none of
# the steps after it.
{
set -uo pipefail
: "${SWJ_REPOSITORY_URL:?}" "${SWJ_COMMIT:?}" "${SWJ_BASE:?}" "${SWJ_SIDE:?}" "${SWJ_PROCESSES:?}"
: "${SWJ_SHARD:?}" "${SWJ_SHARDS:?}" "${SWJ_GREP?}" "${SWJ_BUCKET:?}" "${SWJ_OBJECT:?}" "${SWJ_DEADLINE:?}"
# The paths checkout-unchanged holds to the commit, the driver's checkout_paths.
read -r -a CHECKOUT_PATHS <<< "${SWJ_CHECKOUT_PATHS:?}"
# The key of this Job's seal, out of the environment its steps inherit, so that no step's log or
# report can carry it into the results, which every other Job may read.
SEAL_KEY=${SWJ_SEAL_KEY:?}
unset SWJ_SEAL_KEY
SWJ_CACHE_BUCKET=${SWJ_CACHE_BUCKET:-}
SWJ_CACHE_PREFIX=${SWJ_CACHE_PREFIX:-}
SWJ_CACHE_PINS=${SWJ_CACHE_PINS:-}
SWJ_CACHE_READ_UNPINNED=${SWJ_CACHE_READ_UNPINNED:-0}
W=/work
OUT=$W/out
SRC=$W/src
BASE_SRC=$W/base-src
BASE_BUILD=$W/base-build
HEAD_BUILD=$W/head-build
mkdir -p "$OUT"
# Every home, cache and temporary file on the Job's own volume, and no database URL or process
# selection the image sets: the drivers' one isolation, whose text the driver writes ahead of this
# script. The harness runs initdb and pg_ctl from pg_bin, so each row's database is a cluster of the
# copy the postgres step makes below, whose sample preloads pg_textsearch, and Dispatch's migrations
# can create the extension. CI would give each row a retry, which turns a failed row into a flaky
# pass.
out=$W pg_bin=$W/pg/usr/lib/postgresql/18/bin dispatch_driver_isolate_work
unset CI

# Both requests have a time limit, so a stalled one ends and the TERM trap runs after it. The
# largest results object of a full run was 2.9 MB (run 20261218T123513Z-e7f25a2a), which 20
# seconds carries at 146 kB/s; the token comes from the node's metadata server in milliseconds.
# With them, a TERM that meets a stalled upload still leaves the trap's stop, final checkpoint and
# seal inside the pod's 30 seconds of grace: 20 s, then at most 5 s of stop, then one ordinary
# upload of the results and one of their seal.
structural_witness_token() {
  curl -fsS --max-time 5 -H 'Metadata-Flavor: Google' \
    http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token |
    jq -er .access_token
}
# structural_witness_storage_curl <curl argument...>: curl with the pod's own token as its bearer,
# in a header read from a descriptor, so the token is in no argument.
structural_witness_storage_curl() {
  local tok
  tok=$(structural_witness_token) || return 1
  curl -H @/dev/fd/3 "$@" 3< <(printf 'Authorization: Bearer %s\n' "$tok")
}
structural_witness_storage_name() { # structural_witness_storage_name <object>: its name as a URL component
  printf '%s' "$1" | jq -sRr @uri
}
# structural_witness_upload <file> <object>: the file as the object, with the pod's own Google
# identity, and the storage's answer, which names the generation it wrote, in $W/upload-answer.
structural_witness_upload() {
  structural_witness_storage_curl -fsS --max-time 20 -X POST -H 'Content-Type: application/octet-stream' --data-binary @"$1" \
    "https://storage.googleapis.com/upload/storage/v1/b/$SWJ_BUCKET/o?uploadType=media&name=$(structural_witness_storage_name "$2")" > "$W/upload-answer"
}
# tar exits 1 when a file grew while it read it, as a running step's log does; the archive is
# still whole, and that log is taken whole by a later checkpoint.
structural_witness_checkpoint() {
  local rc=0
  tar -C "$OUT" --warning=no-file-changed -czf "$W/results.tgz" . || rc=$?
  [ "$rc" -le 1 ] && structural_witness_upload "$W/results.tgz" "$SWJ_OBJECT"
}
# Every Job may write every results object, so the driver reads only the generation that this
# Job's seal names: <generation> <sha256> <HMAC-SHA256 of "<part> <generation> <sha256>" under
# SEAL_KEY>, which only this Job and the driver hold.
SEAL_OBJECT=${SWJ_OBJECT%/*}/results.sig
# structural_witness_seal: results.sig for the checkpoint that just uploaded, beside the results,
# and its generation in the log.
structural_witness_seal() {
  local generation sha mac
  generation=$(jq -er '.generation | select(type == "string" and test("^[1-9][0-9]*$"))' "$W/upload-answer") || return 1
  sha=$(sha256sum "$W/results.tgz" | cut -d ' ' -f 1) || return 1
  mac=$(SEAL_KEY=$SEAL_KEY SEAL_MESSAGE="$SWJ_SIDE-$SWJ_PROCESSES-$SWJ_SHARD $generation $sha" python3 -c \
    'import hashlib, hmac, os; print(hmac.new(os.environ["SEAL_KEY"].encode(), os.environ["SEAL_MESSAGE"].encode(), hashlib.sha256).hexdigest())') ||
    return 1
  printf '%s %s %s\n' "$generation" "$sha" "$mac" > "$W/results.sig" &&
    structural_witness_upload "$W/results.sig" "$SEAL_OBJECT" &&
    echo "the results' final upload is generation $generation of gs://$SWJ_BUCKET/$SWJ_OBJECT, sealed in gs://$SWJ_BUCKET/$SEAL_OBJECT"
}
# Each step runs in the background, in a process group of its own, so that the time budget below
# and the pod's own stop end it with everything it started, and so that the TERM trap runs within
# the wait's one-second poll: bash runs a trap only once its foreground command returns.
running=""
structural_witness_start() { # structural_witness_start <log> <command...>: the command as the running step
  local log=$1
  shift
  set -m
  "$@" > "$log" 2>&1 &
  running=$!
  set +m
}
# structural_witness_stop: TERM to the running step's process group, then KILL 5 seconds later.
# structural_witness_bounded's shell KILLs its command's group 3 seconds after the TERM, before
# this KILL, which would end that shell first and leave a command that ignores TERM running.
structural_witness_stop() {
  local waited=0
  [ -n "$running" ] || return 0
  kill -TERM -- "-$running" 2> /dev/null
  while kill -0 -- "-$running" 2> /dev/null && [ "$waited" -lt 5 ]; do
    sleep 1
    waited=$((waited + 1))
  done
  kill -KILL -- "-$running" 2> /dev/null
  wait "$running" 2> /dev/null
  running=""
}
structural_witness_finish() {
  local rc=$?
  trap - EXIT
  trap '' TERM # a second stop must not cut the final checkpoint short
  structural_witness_stop
  printf '%s\n' "$rc" > "$OUT/exit-status"
  date -u +%FT%TZ > "$OUT/ended-at"
  { structural_witness_checkpoint && structural_witness_seal; } || { echo 'the results upload or its seal failed' >&2; rc=97; }
  echo "JOB-END rc=$rc"
  exit "$rc"
}
trap structural_witness_finish EXIT
# bash is the container's first process, which ignores a signal it sets no trap for.
trap 'exit 143' TERM
date -u +%FT%TZ > "$OUT/started-at"
cp "$W/job.sh" "$OUT/job.sh"
sha256sum "$W/job.sh" | cut -d ' ' -f 1 > "$OUT/job-script.sha256"
printf '%s\n' "commit=$SWJ_COMMIT" "base=$SWJ_BASE" "side=$SWJ_SIDE" "processes=$SWJ_PROCESSES" \
  "shard=$SWJ_SHARD/$SWJ_SHARDS" "grep=$SWJ_GREP" > "$OUT/job.env"

# Every step ends BUDGET_END seconds into this script ($SECONDS), 600 seconds before a deadline
# counted from here. The Job's own deadline counts from the Job's start, which precedes this
# script's by the pod's scheduling and image pull, unseen here; the margin covers those, the stop
# of the step and the final checkpoint. Where they take longer, or where this pod replaced a
# stopped one and so starts late, the budget ends after the Job's deadline, and the pod's stop at
# that deadline runs the TERM and EXIT traps instead.
BUDGET_END=$((SWJ_DEADLINE - 600))
structural_witness_over_budget() { # structural_witness_over_budget <name>: the running step stopped, <name>=timeout in statuses, and the script ended
  structural_witness_stop
  printf '%s=timeout\n' "$1" | tee -a "$OUT/statuses"
  tail -n 40 "$OUT/$1.log"
  exit 124
}
# structural_witness_wait <name> [<seconds> <command...>]: waits for the running step, runs the
# command every <seconds> while it runs, and returns its status; at the budget's end it stops the
# step as <name> and ends the script. A step with a bound of its own (STEP_SECONDS, set by
# structural_witness_bounded_step) is stopped once it has run that long, and returns 124.
STEP_SECONDS=0
structural_witness_wait() {
  local name=$1 every=0 last=$SECONDS since=$SECONDS rc=0
  shift
  if [ $# -gt 0 ]; then
    every=$1
    shift
  fi
  while kill -0 "$running" 2> /dev/null; do
    [ "$SECONDS" -lt "$BUDGET_END" ] || structural_witness_over_budget "$name"
    if [ "$STEP_SECONDS" -gt 0 ] && [ $((SECONDS - since)) -ge "$STEP_SECONDS" ]; then
      structural_witness_stop
      echo "$name did not end within its bound of $STEP_SECONDS s, so it was stopped" >> "$OUT/$name.log"
      return 124
    fi
    sleep 1 &
    wait "$!"
    if [ "$every" -gt 0 ] && [ $((SECONDS - last)) -ge "$every" ]; then
      "$@"
      last=$SECONDS
    fi
  done
  wait "$running" || rc=$?
  running=""
  return "$rc"
}
structural_witness_step() { # structural_witness_step <name> <command...>: its own log, its status in statuses, then a checkpoint
  local name=$1 rc=0
  shift
  structural_witness_start "$OUT/$name.log" "$@"
  structural_witness_wait "$name" || rc=$?
  printf '%s=%s\n' "$name" "$rc" | tee -a "$OUT/statuses"
  [ "$rc" -eq 0 ] || tail -n 40 "$OUT/$name.log"
  structural_witness_checkpoint || echo "the checkpoint after $name failed" >&2
  return "$rc"
}
# structural_witness_bounded_step <name> <seconds> <command...>: structural_witness_step, with the
# step stopped, as 124, once it has run <seconds>.
structural_witness_bounded_step() {
  local rc=0
  STEP_SECONDS=$2
  structural_witness_step "$1" "${@:3}" || rc=$?
  STEP_SECONDS=0
  return "$rc"
}
structural_witness_clone_at() { # structural_witness_clone_at <dir> <commit> <record>: that commit alone, its blobs read at checkout
  git init -q "$1" &&
    git -C "$1" remote add origin "$SWJ_REPOSITORY_URL" &&
    git -C "$1" fetch -q --filter=blob:none --depth 1 origin "$2" &&
    git -C "$1" -c advice.detachedHead=false checkout -q FETCH_HEAD &&
    git -C "$1" rev-parse HEAD > "$OUT/$3" &&
    [ "$(cat "$OUT/$3")" = "$2" ]
}
# structural_witness_checkout <dir> <commit> <record>: where the cache restored the commit's
# checkout into <dir> whole (<dir>.restored, which structural_witness_cache_restore leaves), that
# checkout with origin named, and no fetch; else whatever <dir> holds removed, then
# structural_witness_clone_at.
structural_witness_checkout() {
  local start=$SECONDS
  if [ -f "$1.restored" ]; then
    git -C "$1" remote add origin "$SWJ_REPOSITORY_URL" &&
      git -C "$1" rev-parse HEAD > "$OUT/$3" &&
      [ "$(cat "$OUT/$3")" = "$2" ] &&
      echo "$2 is the checkout the cache restored: nothing fetched from origin"
  else
    rm -rf -- "$1" && structural_witness_clone_at "$@" && echo "fetched and checked out $2 from origin in $((SECONDS - start)) s"
  fi
}
# What build-dispatch-build.sh reads from the checkout it runs in: the commit's history, to find
# the merge base an ancestor of it and the release floor's tag an ancestor of the merge base,
# fetched without trees; and every file of the merge base, which `git archive` reads, from a
# checkout of the merge base of its own lent to the first as an alternate object store.
structural_witness_base_history() {
  git -C "$SRC" fetch -q --filter=tree:0 --unshallow origin "$SWJ_COMMIT" &&
    git -C "$SRC" fetch -q --filter=tree:0 origin '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
}
structural_witness_base_objects() {
  structural_witness_checkout "$BASE_SRC" "$SWJ_BASE" base-cloned-commit &&
    printf '%s\n' "$BASE_SRC/.git/objects" >> "$SRC/.git/objects/info/alternates"
}
# go build retries no module fetch, and waits on a stalled one for as long as it stalls. So each
# build first fetches the modules it compiles with `go list -deps ./cmd/dispatch` (101 of them,
# where `go mod download` fetches the 657 of the whole module graph), in attempts that each end
# after GO_FETCH_SECONDS, GO_FETCH_ATTEMPTS in all. An attempt keeps each module the ones before it
# fetched, so a slow fetch completes too. The real fetches took 8 to 26 s (from a head-build's
# start to its last `go: downloading` line, in the recorded runs). A fetch that fails for another
# cause is left to the build, which fetches what it lacks or reports why it cannot.
GO_FETCH_SECONDS=120
GO_FETCH_ATTEMPTS=3
# structural_witness_go_fetch: the modules of ./cmd/dispatch in the current directory fetched, or,
# where no attempt ended, the last one's status: 124 where it ran out, or 137 where it was killed,
# as by the kernel's out-of-memory killer. Each attempt runs under structural_witness_bounded
# (lib/structural-witness-cache.sh), so its bound and the step's own stop each end it with what go
# started, a git for a module the proxy does not hold among them.
structural_witness_go_fetch() {
  local attempt=1 rc
  while :; do
    rc=0
    structural_witness_bounded "$GO_FETCH_SECONDS" go list -deps ./cmd/dispatch > /dev/null || rc=$?
    case $rc in
      0) return 0 ;;
      124) echo "== the module fetch did not end within $GO_FETCH_SECONDS s (attempt $attempt of $GO_FETCH_ATTEMPTS)" ;;
      137) echo "== the module fetch was killed (attempt $attempt of $GO_FETCH_ATTEMPTS)" ;;
      *)
        echo "== the module fetch ended with status $rc, so the build fetches what it lacks"
        return 0
        ;;
    esac
    if [ "$attempt" -ge "$GO_FETCH_ATTEMPTS" ]; then
      echo "== no attempt of the module fetch ended, so the build did not run"
      return "$rc"
    fi
    attempt=$((attempt + 1))
  done
}
# structural_witness_stamped: each line of its input with the time of day before it.
structural_witness_stamped() {
  local line
  while IFS= read -r line || [ -n "$line" ]; do printf '%(%T)T %s\n' -1 "$line"; done
}
# structural_witness_timed_build <command...>: the command with -v added to GOFLAGS, so that go
# lists each package it compiles, every line of its output stamped with the time, and then how long
# it ran; where the step's stop ends it, how long it had run then. A build that hangs then reads
# apart from one that is slow: its log stops at a package and its time.
structural_witness_timed_build() {
  local rc=0 start=$SECONDS
  echo "== the build started" | structural_witness_stamped
  trap "echo \"== the build was stopped after \$((SECONDS - $start)) s\" | structural_witness_stamped; exit 143" TERM
  (export GOFLAGS="${GOFLAGS:+$GOFLAGS }-v" && "$@") 2>&1 | structural_witness_stamped || rc=$?
  trap - TERM
  echo "== the build ended with status $rc after $((SECONDS - start)) s" | structural_witness_stamped
  return "$rc"
}
BUILDER=packages/envoy/scripts/build-dispatch-build.sh
# The builder's go build runs, with GOTOOLCHAIN=auto, in an archive of the merge base, whose go.mod
# and go.sum the merge base's checkout holds.
structural_witness_base_build() {
  (cd "$BASE_SRC/packages/envoy" && export GOTOOLCHAIN=auto && structural_witness_go_fetch) &&
    (cd "$SRC" && structural_witness_timed_build "$BUILDER" --commit "$SWJ_BASE" --out "$BASE_BUILD") &&
    cp "$BASE_BUILD/COMMIT" "$OUT/base-build-commit"
}
# The commit's own server, built as e2e/run-server.sh builds it when the harness starts (`go build
# -tags testhooks ./cmd/dispatch` from packages/envoy), so that the build and the Go modules it
# downloads take a step with a time budget, not the harness's wait for the server's port.
structural_witness_head_build() {
  mkdir -p "$HEAD_BUILD" &&
    (cd "$SRC/packages/envoy" && structural_witness_go_fetch &&
      structural_witness_timed_build go build -tags testhooks -o "$HEAD_BUILD/envoy-dispatch" ./cmd/dispatch)
}
# A build step also ends at GO_BUILD_SECONDS, which holds the fetch's three attempts (390 s at most,
# KILL's 10 s included) and then the slowest of these builds in the recorded runs (a base-build of
# 233 s; head-builds took 61 to 127 s), so that whatever else stalls in it ends there too.
GO_BUILD_SECONDS=900
# structural_witness_install: bun install --frozen-lockfile, run once more where the first failed
# after prebuild-install's download of a native module's prebuilt binary timed out (better-sqlite3's,
# from GitHub). That download's 30-second idle timeout is fixed in prebuild-install's code, and the
# module's fallback, a build from source, needs make, which the image lacks. The second install
# runs the failed install script again. The log holds both installs' output.
structural_witness_install() {
  local rc=0
  bun install --frozen-lockfile 2>&1 | tee "$W/install-first.log" || rc=$?
  if [ "$rc" -ne 0 ] && grep -q 'prebuild-install warn install Request timed out' "$W/install-first.log"; then
    echo "== the install failed after a prebuilt download timed out, so it runs once more"
    rc=0
    bun install --frozen-lockfile || rc=$?
  fi
  return "$rc"
}
# structural_witness_hash_files <path>...: script-hashes, a line for each file of the checkout,
# from the repository root: its path, its blob at HEAD and the `git hash-object` of the file.
structural_witness_hash_files() {
  local path blob hash
  : > "$OUT/script-hashes" || return 1
  for path in "$@"; do
    blob=$(git -C "$SRC" rev-parse --verify --quiet "HEAD:$path") || {
      echo "$path is not committed at HEAD" >&2
      return 1
    }
    hash=$(git -C "$SRC" hash-object -- "$SRC/$path") || return 1
    printf '%s %s %s\n' "$path" "$blob" "$hash" >> "$OUT/script-hashes" || return 1
  done
}
# structural_witness_checkout_unchanged <path>...: whether every file of the checkout under the
# paths is the commit's, SWJ_COMMIT's and not HEAD's, which a step could move: no tracked file
# differs from it and no file is untracked but those git ignores. Where one is not, the log names
# each.
structural_witness_checkout_unchanged() {
  local untracked="" path
  if git -C "$SRC" update-index -q --really-refresh &&
    untracked=$(git -C "$SRC" ls-files --others --exclude-standard -- "$@") && [ -z "$untracked" ] &&
    git -C "$SRC" diff-index --quiet "$SWJ_COMMIT" -- "$@"; then
    return 0
  fi
  echo "files under $* that are not $SWJ_COMMIT's (the checkout's HEAD is $(git -C "$SRC" rev-parse HEAD)):" >&2
  git -C "$SRC" diff-index --name-status "$SWJ_COMMIT" -- "$@" >&2
  while IFS= read -r path; do
    [ -z "$path" ] || echo "?? $path" >&2
  done <<< "$untracked"
  return 1
}
# structural_witness_keep_results <label> <output directory, from packages/dispatch>: copies the
# witness records the directory holds to results/<label>, and returns nonzero when the copy failed,
# so a caller never reads a partial set as the whole one. A directory that does not exist holds no
# records, so it is a copy of nothing that succeeds; the destination is made either way, so an empty
# set is an empty directory in the results.
structural_witness_keep_results() {
  mkdir -p "$OUT/results/$1" || return 1
  [ -d "$SRC/packages/dispatch/$2" ] || return 0
  (cd "$SRC/packages/dispatch" &&
    find "$2" -name '*.json' -not -path '*/attachments/*' -exec cp --parents -t "$OUT/results/$1" {} +)
}
# The grep -Ei pattern of an uncommented line that sets shared_preload_libraries.
SWJ_PRELOAD_LINE='^[[:space:]]*shared_preload_libraries([[:space:]]|=)'
# structural_witness_preload_of <postgresql.conf>: "named" where every uncommented
# shared_preload_libraries line of the file names pg_textsearch, "other" where one does not, and
# "none" where the file holds no such line. PostgreSQL reads the setting's name in any case and the
# = after it as optional, and the last line that sets it wins.
structural_witness_preload_of() {
  local line named=0 other=0 word='(^|[^[:alnum:]_])pg_textsearch([^[:alnum:]_]|$)'
  while IFS= read -r line; do
    if [[ ${line%%#*} =~ $word ]]; then named=1; else other=1; fi
  done < <(grep -Ei "$SWJ_PRELOAD_LINE" "$1")
  if [ "$other" -eq 1 ]; then echo other; elif [ "$named" -eq 1 ]; then echo named; else echo none; fi
}
# The harness's initdb writes each cluster's postgresql.conf from the postgresql.conf.sample of the
# installation DISPATCH_E2E_PG_BIN names, and Dispatch's migrations create the pg_textsearch
# extension, which fails unless the server preloads its library. The image holds the library and
# the extension's files, but its sample may leave shared_preload_libraries commented out. So the
# Job copies the image's PostgreSQL 18 to $W/pg and adds the preload to the copy's sample alone,
# leaving the image's installation as it is. The copy keeps the usr/lib and usr/share layout, since
# a PostgreSQL binary finds its share and lib directories by their path relative to its own: the
# copied initdb reads the copied sample, and the copied server loads the copied library. A sample
# that already sets shared_preload_libraries without pg_textsearch is refused rather than
# overridden, since a line appended after it would win and drop what it names. postgres-preload in
# the results says whether the line was appended or already present, and an initdb with the
# harness's own arguments proves the copy.
structural_witness_postgres() {
  local pg_root=$W/pg pg_probe=$W/pg-probe pg_sample pg_preload
  pg_sample=$pg_root/usr/share/postgresql/18/postgresql.conf.sample
  mkdir -p "$pg_root/usr/lib/postgresql" "$pg_root/usr/share/postgresql" || return 1
  cp -a /usr/lib/postgresql/18 "$pg_root/usr/lib/postgresql/" || return 1
  cp -a /usr/share/postgresql/18 "$pg_root/usr/share/postgresql/" || return 1
  if [ ! -f "$pg_root/usr/lib/postgresql/18/lib/pg_textsearch.so" ]; then
    echo "the image's PostgreSQL 18 holds no lib/pg_textsearch.so, the library Dispatch's migrations need preloaded" >&2
    return 1
  fi
  if [ ! -f "$pg_sample" ]; then
    echo "the image's PostgreSQL 18 holds no postgresql.conf.sample, from which initdb writes each cluster's postgresql.conf" >&2
    return 1
  fi
  pg_preload=$(structural_witness_preload_of "$pg_sample")
  case "$pg_preload" in
    named) echo present > "$OUT/postgres-preload" || return 1 ;;
    none)
      printf '%s\n' "shared_preload_libraries = 'pg_textsearch'" >> "$pg_sample" || return 1
      echo appended > "$OUT/postgres-preload" || return 1
      ;;
    *)
      echo "the image's postgresql.conf.sample already sets shared_preload_libraries without pg_textsearch, and a line appended to name pg_textsearch would override it:" >&2
      grep -Ein "$SWJ_PRELOAD_LINE" "$pg_sample" >&2
      return 1
      ;;
  esac
  "$pg_root/usr/lib/postgresql/18/bin/initdb" -D "$pg_probe" -U postgres --auth=trust --no-sync -E UTF8 || {
    rm -rf -- "$pg_probe"
    return 1
  }
  pg_preload=$(structural_witness_preload_of "$pg_probe/postgresql.conf")
  if [ "$pg_preload" != named ]; then
    echo "the postgresql.conf the copy's initdb wrote has no uncommented shared_preload_libraries line naming pg_textsearch, or one not naming it; its lines setting it:" >&2
    grep -Ein "$SWJ_PRELOAD_LINE" "$pg_probe/postgresql.conf" >&2
    rm -rf -- "$pg_probe"
    return 1
  fi
  rm -rf -- "$pg_probe"
}

# The cache the header's "The cache" sets out: the settings that the functions of
# scripts/e2e/lib/structural-witness-cache.sh read, whose text comes ahead of this script. Each
# object is written only where absent (ifGenerationMatch=0), so Jobs that race write it once and
# the others' 412 is no failure. A read or write that fails, or an object rejected, leaves the Job
# to fetch from the network as it does with no cache; and the installers still run after a restore,
# so they fetch only what a restore left out, and the root package's postinstall still writes the
# files it generates. The transfers end where they stall, so none reaches the step's budget.
# cache-objects names each object the Job used, wrote or rejected, by generation and by the sha256
# of the bytes it read or wrote, since a result depends on them and every build account can
# replace them.
CACHE=$W/cache
# The largest objects of these checks hold 415 MB compressed and 1.6 GB unpacked. An object over
# CACHE_MAX_OBJECT bytes, or whose members hold over CACHE_MAX_UNPACKED bytes, by the sizes tar
# lists or by the bytes tar writes when it extracts them to a pipe that counts them, is rejected
# before it is unpacked; the count bounds what tar writes, which a sparse member's listed size does
# not. Neither bounds what a checkout object costs after: a hard link names a file again in a
# member of no size, and git inflates an object to a thousand times its stored size or more; so
# structural_witness_verify_checkout bounds those as well.
CACHE_MAX_OBJECT=$((2 * 1024 * 1024 * 1024))
CACHE_MAX_UNPACKED=$((6 * 1024 * 1024 * 1024))
# A restore of the 415 MB bun object took 18 to 30 s in all in real Jobs, and git fsck of a checkout object
# 3 to 6 s. Each command a cache step runs on an object, its files or bun.lock ends at this bound,
# and the object is then rejected, so whatever holds the command, a crafted object or a pipe that
# never drains, holds the step no longer.
CACHE_COMMAND_SECONDS=300
# The most members tar may list in an object of each kind, before anything of it is unpacked: the
# real objects hold 6 under repo/.git/objects (a checkout's packs), 75,945 (the bun cache of
# bun.lock at 18bc9ffb) and 616 (Chromium for Playwright 1.64.1). Unpacking each member costs a file
# and its time whatever its size, so an object of millions of empty files would hold the step for
# hours under the byte bound alone.
CACHE_MAX_MEMBERS_CHECKOUT=10000
CACHE_MAX_MEMBERS_BUN=250000
CACHE_MAX_MEMBERS_BROWSERS=10000
# What a Job builds after it used an unpinned object may hold that object's bytes, so from then on
# the Job writes no object.
CACHE_UNPINNED_USED=$CACHE/unpinned-used

[ -z "$SWJ_CACHE_BUCKET" ] || mkdir -p "$CACHE"
structural_witness_step postgres structural_witness_postgres || exit 2
structural_witness_cache_step checkout structural_witness_cache_checkout "$SRC" "$SWJ_COMMIT"
structural_witness_step checkout structural_witness_checkout "$SRC" "$SWJ_COMMIT" cloned-commit || exit 2
structural_witness_cache_save_step checkout structural_witness_cache_save_checkout "$SRC" "$SWJ_COMMIT"
cd "$SRC" || exit 2
structural_witness_cache_step bun structural_witness_cache_bun "$SRC"
structural_witness_step install structural_witness_install || exit 2
structural_witness_cache_save_step bun structural_witness_cache_save_bun "$SRC"
cd "$SRC/packages/dispatch" || exit 2
structural_witness_step build-contracts bun run build:contracts || exit 2
structural_witness_step build-web env DISPATCH_BUILD="$SWJ_COMMIT" bun run build:web || exit 2
if [ "$SWJ_SIDE" = base ]; then
  structural_witness_step base-history structural_witness_base_history || exit 2
  structural_witness_cache_step base-checkout structural_witness_cache_checkout "$BASE_SRC" "$SWJ_BASE"
  structural_witness_step base-objects structural_witness_base_objects || exit 2
  structural_witness_cache_save_step base-checkout structural_witness_cache_save_checkout "$BASE_SRC" "$SWJ_BASE"
  # The base's own install, in build-dispatch-build.sh, reads the same BUN_INSTALL_CACHE_DIR, which
  # already holds the head's packages where the two lockfiles are one.
  if [ -n "$SWJ_CACHE_BUCKET" ] && [ "$(structural_witness_bun_cache_name "$BASE_SRC")" != "$(structural_witness_bun_cache_name "$SRC")" ]; then
    structural_witness_cache_step base-bun structural_witness_cache_bun "$BASE_SRC"
  fi
  structural_witness_bounded_step base-build "$GO_BUILD_SECONDS" structural_witness_base_build || exit 2
  structural_witness_cache_save_step base-bun structural_witness_cache_save_bun "$BASE_SRC"
else
  structural_witness_bounded_step head-build "$GO_BUILD_SECONDS" structural_witness_head_build || exit 2
fi
structural_witness_cache_step browsers structural_witness_cache_browsers
structural_witness_step browsers bunx playwright install chromium || exit 2
structural_witness_cache_save_step browsers structural_witness_cache_save_browsers
structural_witness_step playwright-version bunx playwright --version || exit 2

# The README's environment for each side and process count, with the one-second registry heartbeat
# the witness's Bazel targets give their servers (packages/dispatch/BUILD.bazel): each row waits for
# a pass of the schema-admission re-check, which runs once a live window, three beats.
count=one
spec=e2e/concurrent-witness.e2e.ts
side_env=(DISPATCH_E2E_WITNESS=1 DISPATCH_TEST_PROCESS_HEARTBEAT=1s)
if [ "$SWJ_PROCESSES" = 2 ]; then
  count=two
  spec=e2e/concurrent-witness.multiprocess.e2e.ts
  side_env+=(DISPATCH_E2E_PROCESSES=2)
fi
if [ "$SWJ_SIDE" = base ]; then
  side_env+=(DISPATCH_E2E_WITNESS_MERGE_BASE=1 DISPATCH_E2E_SERVER_BIN="$BASE_BUILD/envoy-dispatch"
    DISPATCH_E2E_SERVER_WEB_DIST="$BASE_BUILD/web" DISPATCH_E2E_WITNESS_SOURCE_COMMIT="$SWJ_BASE")
else
  side_env+=(DISPATCH_E2E_SERVER_BIN="$HEAD_BUILD/envoy-dispatch" DISPATCH_E2E_WITNESS_SOURCE_COMMIT="$SWJ_COMMIT")
fi
side_env+=(DISPATCH_E2E_WITNESS_HARNESS_COMMIT="$SWJ_COMMIT")
grep_args=()
[ -z "$SWJ_GREP" ] || grep_args=(--grep "$SWJ_GREP")
# The rows of the file under the check's grep, and this Job's shard of them. The listing of the
# shard and the run take the one shard_selection, so the listing holds the rows the run gets.
rows_selection=(--config e2e/playwright.config.ts --project=chromium "$spec" "${grep_args[@]}")
shard_selection=("${rows_selection[@]}" --fully-parallel --shard "$SWJ_SHARD/$SWJ_SHARDS")

# After every build and before the first `playwright test`, so each check is of the bytes that run:
# the harness, the spec's modules and the scripts they start come from these paths, and the
# installs and builds ran code that could write them.
structural_witness_step checkout-unchanged structural_witness_checkout_unchanged "${CHECKOUT_PATHS[@]}" || exit 2
job_files=(packages/dispatch/e2e/playwright.config.ts packages/dispatch/e2e/run-server.sh "packages/dispatch/$spec")
[ "$SWJ_SIDE" != base ] || job_files+=("$BUILDER")
structural_witness_step script-hashes structural_witness_hash_files "${job_files[@]}" || exit 2

# Every row of the file under this environment, unsharded, which the driver sums the shards against.
structural_witness_step rows env "${side_env[@]}" PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/rows.json" bunx playwright test \
  "${rows_selection[@]}" --list --reporter=json
# The rows Playwright gives this Job's shard. It shares out groups whole, a describe of mode default
# among them, and the listing above merges the anonymous describes of one line into one suite, so
# only Playwright's own listing of the shard names them.
structural_witness_step shard-rows env "${side_env[@]}" PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/shard-rows.json" bunx playwright test \
  "${shard_selection[@]}" --list --reporter=json

# The observer and store-gate controls first; no witness is collected when either fails. Their
# records are copied as a step of their own, whose status the driver reads: a failed control stays
# a failure, and controls that passed but whose records could not be kept prove nothing.
structural_witness_step controls env "${side_env[@]}" PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/controls-report.json" bunx playwright test \
  --config=e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list,json \
  --output="e2e/test-results/witness-controls/$count" "$spec" --grep 'witness control:(observer|store-gate)'
controls=$?
structural_witness_step controls-records structural_witness_keep_results controls "e2e/test-results/witness-controls/$count"
controls_records=$?
if [ "$controls" -ne 0 ]; then
  echo 'a control failed, so no witness is collected'
  exit 1
fi
if [ "$controls_records" -ne 0 ]; then
  echo "the controls passed, but their records could not be kept (controls-records=$controls_records), so no witness is collected" >&2
  exit 2
fi

# This Job's shard of the rows, a step whose records are uploaded as they come.
collected="e2e/test-results/witness-$SWJ_SIDE/$count"
# Best effort: a record the rows are still writing can vanish before cp reads it, or be copied
# half-written; the copy after the rows, a step of its own, is the one the driver reads.
structural_witness_keep_collected() {
  structural_witness_keep_results collect "$collected" ||
    echo 'a periodic copy of the collected records failed; the copy after the rows decides' >&2
  structural_witness_checkpoint || echo 'a checkpoint failed' >&2
}
structural_witness_start "$OUT/collect.log" env "${side_env[@]}" PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/collect-report.json" bunx playwright test \
  "${shard_selection[@]}" --workers=1 --max-failures=0 --reporter=list,json --output="$collected"
collect=0
structural_witness_wait collect 300 structural_witness_keep_collected || collect=$?
printf 'collect=%s\n' "$collect" | tee -a "$OUT/statuses"
structural_witness_step collect-records structural_witness_keep_results collect "$collected"
collect_records=$?
# A failed row is a failure whatever the copy did; rows that passed but whose records could not be
# kept prove nothing.
[ "$collect" = 0 ] || exit 1
if [ "$collect_records" -ne 0 ]; then
  echo "the rows passed, but their records could not be kept (collect-records=$collect_records)" >&2
  exit 2
fi
exit 0
}
IN_JOB_SCRIPT

# The Job's command: the launcher writes the text it is handed to /work/job.sh and runs that file,
# which hashes itself into its results.
# shellcheck disable=SC2016 # $1 is the launcher's argument, expanded in the Job
launcher='set -eu
mkdir -p /work
printf "%s" "$1" > /work/job.sh
exec /bin/bash /work/job.sh'
library_text=$(for blob in "${job_library_blobs[@]}"; do git -C "$repo_root" cat-file blob "$blob" || exit 1; done) ||
  structural_witness_refuse "the blobs of ${job_libraries[*]} at $commit could not be read"
job_script=$library_text$'\n'$job_script
printf '%s' "$job_script" > "$work/job.sh"
bash -n "$work/job.sh" || structural_witness_refuse "the in-Job script IN_JOB_SCRIPT is not valid bash"
job_script_sha256=$(sha256sum "$work/job.sh" | cut -d ' ' -f 1)

# ---------------------------------------------------------------------------------------------
# The merge base, from the history of the commit and of the default branch, fetched without trees.
# ---------------------------------------------------------------------------------------------
history=$work/history
git init -q "$history"
git -C "$history" remote add origin "$repository_url"
default_ref=$(git -C "$history" ls-remote --symref origin HEAD | awk '$1 == "ref:" { print $2; exit }') ||
  structural_witness_refuse "git ls-remote --symref $repository_url HEAD failed, so the default branch is unknown"
[[ $default_ref == refs/heads/* ]] || structural_witness_refuse "$repository_url names no default branch (ls-remote --symref HEAD gave [$default_ref])"
git -C "$history" fetch -q --filter=tree:0 origin "$commit" "+$default_ref:refs/remotes/origin/default" ||
  structural_witness_refuse "the fetch of $commit and $default_ref from $repository_url failed: is $commit a commit of $repository?"
if [ -n "$base" ]; then
  base_from="--base"
  git -C "$history" merge-base --is-ancestor "$base" "$commit" 2> /dev/null ||
    structural_witness_refuse "--base $base is no ancestor of $commit in $repository; build-dispatch-build.sh builds only an ancestor of the checkout it runs from"
else
  base_from="git merge-base $commit $default_ref"
  base=$(git -C "$history" merge-base "$commit" refs/remotes/origin/default) ||
    structural_witness_refuse "$commit and $default_ref have no merge base"
  [ "$base" != "$commit" ] ||
    structural_witness_refuse "the merge base of $commit and $default_ref is $commit itself: the commit is already in the default branch's history, as a serving commit after a merge is, so it has no merge base to compare with; name the merge base of its pull request with --base"
fi

run_id=$(date -u +%Y%m%dT%H%M%SZ)-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
run_selector="structural-witness-run=$run_id"
parts=()
# Each Job's key for its seal, which this driver gives that Job alone.
declare -A part_shards=() seal_key=()
for side in head base; do
  if [ "$side" = head ] && [ "$run_head" -eq 0 ]; then continue; fi
  if [ "$side" = base ] && [ "$run_base" -eq 0 ]; then continue; fi
  for processes in 1 2; do
    shards=$shards_one
    [ "$processes" = 1 ] || shards=$shards_two
    for ((shard = 1; shard <= shards; shard++)); do
      parts+=("$side-$processes-$shard")
      part_shards["$side-$processes-$shard"]=$shards
      seal_key["$side-$processes-$shard"]=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
    done
  done
done

# structural_witness_render_manifest <part> <file>: the Job of one shard, as JSON. Every field is
# one of the rules of docs/kubernetes.md, "Running a workload in the cluster from a role", or one
# the namespace's admission requires. jq reads the in-Job script from the file it was written to,
# not from an argument, so that the settings scan of scripts/e2e/lib/start-settings.test.ts can
# read every argument of this jq, and the Job's seal key from its environment, so that no argument
# holds it.
structural_witness_render_manifest() {
  local part=$1 side processes shard
  IFS=- read -r side processes shard <<< "$part"
  SWJ_SEAL_KEY=${seal_key[$part]} jq -n \
    --arg generate_name "$prefix$part-" --arg namespace "$namespace" \
    --argjson labels "$labels_json" --argjson annotations "$annotations_json" \
    --arg run_key "$run_label_key" --arg run "$run_id" --arg part_key "$part_label_key" --arg part "$part" \
    --arg managed_by "$managed_by" --argjson deadline "$deadline" --argjson ttl "$job_ttl" \
    --arg runtime_class "$runtime_class" --argjson node_selector "$selector_json" --arg image "$image" \
    --arg cpu "$cpu" --arg cpu_limit "$cpu_limit" --arg memory "$memory" \
    --arg storage "$ephemeral_storage" --arg volume "$work_volume" \
    --arg launcher "$launcher" --rawfile script "$work/job.sh" \
    --arg repository_url "$repository_url" --arg commit "$commit" --arg base "$base" \
    --arg side "$side" --arg processes "$processes" --arg shard "$shard" --arg shards "${part_shards[$part]}" \
    --arg grep "$job_grep" --arg bucket "$bucket" --arg object "$results_prefix/$run_id/$part/results.tgz" \
    --arg checkout_paths "${checkout_paths[*]}" \
    --arg cache_bucket "$cache_bucket" --arg cache_prefix "$cache_prefix" \
    --arg cache_pins "$cache_pins_env" --arg cache_read_unpinned "$cache_read_unpinned" \
    '($labels + {($run_key): $run, ($part_key): $part}) as $all_labels
    | {
        apiVersion: "batch/v1",
        kind: "Job",
        metadata: {generateName: $generate_name, namespace: $namespace, labels: $all_labels, annotations: $annotations},
        spec: ({
          backoffLimit: 3,
          podFailurePolicy: {
            rules: [
              {action: "Count", onPodConditions: [{type: "DisruptionTarget", status: "True"}]},
              {action: "FailJob", onExitCodes: {containerName: "check", operator: "NotIn", values: [0]}}
            ]
          },
          podReplacementPolicy: "Failed",
          ttlSecondsAfterFinished: $ttl,
          activeDeadlineSeconds: $deadline,
          template: {
            metadata: {labels: $all_labels, annotations: $annotations},
            spec: {
              restartPolicy: "Never",
              automountServiceAccountToken: false,
              runtimeClassName: $runtime_class,
              activeDeadlineSeconds: $deadline,
              terminationGracePeriodSeconds: 30,
              nodeSelector: $node_selector,
              securityContext: {
                runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000, runAsNonRoot: true,
                seccompProfile: {type: "RuntimeDefault"}
              },
              volumes: [{name: "work", emptyDir: {sizeLimit: $volume}}],
              containers: [{
                name: "check",
                image: $image,
                env: ([
                  {name: "SWJ_REPOSITORY_URL", value: $repository_url},
                  {name: "SWJ_COMMIT", value: $commit},
                  {name: "SWJ_BASE", value: $base},
                  {name: "SWJ_SIDE", value: $side},
                  {name: "SWJ_PROCESSES", value: $processes},
                  {name: "SWJ_SHARD", value: $shard},
                  {name: "SWJ_SHARDS", value: $shards},
                  {name: "SWJ_GREP", value: $grep},
                  {name: "SWJ_BUCKET", value: $bucket},
                  {name: "SWJ_OBJECT", value: $object},
                  {name: "SWJ_DEADLINE", value: ($deadline | tostring)},
                  {name: "SWJ_CHECKOUT_PATHS", value: $checkout_paths},
                  {name: "SWJ_SEAL_KEY", value: $ENV.SWJ_SEAL_KEY}
                ] + (if $cache_bucket == "" then [] else [
                  {name: "SWJ_CACHE_BUCKET", value: $cache_bucket},
                  {name: "SWJ_CACHE_PREFIX", value: $cache_prefix},
                  {name: "SWJ_CACHE_PINS", value: $cache_pins},
                  {name: "SWJ_CACHE_READ_UNPINNED", value: $cache_read_unpinned}
                ] end)),
                securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: ["ALL"]}},
                volumeMounts: [{name: "work", mountPath: "/work"}],
                command: ["/bin/bash", "-c", $launcher],
                args: ["structural-witness-job", $script],
                resources: {
                  requests: {cpu: $cpu, memory: $memory, "ephemeral-storage": $storage},
                  limits: {cpu: $cpu_limit, memory: $memory, "ephemeral-storage": $storage}
                }
              }]
            }
          }
        } + (if $managed_by == "" then {} else {managedBy: $managed_by} end))
      }' > "$2"
}

structural_witness_kc() { kubectl --kubeconfig "$kubeconfig" -n "$namespace" "$@"; }

check_run=true
not_check_run=()
if [ "$grep_given" -eq 1 ]; then
  check_run=false
  not_check_run+=("--grep $grep_rows narrowed the rows: a smoke run")
fi
if [ $((run_head + run_base)) -ne 2 ]; then
  check_run=false
  not_check_run+=("only the $sides side ran, so no control was compared with the other side")
fi
# A run of every row holds no row of the check to its expectation, only to the merge base's, so it
# is c-ordinary's run and none of c-structural's.
every_row_reason="not c-structural's run: --rows all judges each row against the merge base"
if [ "$row_selection" = all ]; then
  check_run=false
  not_check_run+=("$every_row_reason")
fi
# Every build account can replace a cache object, so a run of both sides with no --grep, a check
# run or a run of every row, reads a bun or Chromium object only where --cache-pin names its
# generation and sha256; each Job checks every checkout object's content, in any run.
cache_read_unpinned=0
if [ "$grep_given" -eq 1 ] || [ $((run_head + run_base)) -ne 2 ]; then
  cache_read_unpinned=1
fi

echo "== structural-witness-job"
echo "driver:        $repository $driver_path at $driver_commit (blob $driver_blob, the file that runs hashes to $driver_hash)"
echo "in-Job script: sha256 $job_script_sha256 (${job_libraries[*]}, then the heredoc IN_JOB_SCRIPT of the driver)"
jq -r '.[] | "library:       \(.path) (blob \(.blob), which the in-Job script holds)"' <<< "$job_libraries_json"
jq -r '.[] | [.label, "\(.path) (blob \(.blob), the file that runs hashes to \(.hash))"] | @tsv' <<< "$worktree_scripts_json" |
  while IFS=$'\t' read -r label line; do printf '%-15s%s\n' "$label:" "$line"; done
echo "Job files:     $(jq -r 'map("\(.path) \(.blob)") | join(", ")' <<< "$job_files_json")"
echo "commit:        $commit"
echo "base:          $base ($base_from)"
echo "image:         $image"
echo "namespace:     $namespace"
echo "results:       gs://$bucket/$results_prefix/$run_id/<part>/results.tgz"
if [ -n "$cache" ]; then
  echo "cache:         $cache"
  echo "cache pins:    ${cache_pins_env:-none}"
  if [ "$cache_read_unpinned" -eq 1 ]; then
    echo "cache reads:   checkout objects once their content is checked, pinned objects, and unpinned ones, since the run has --grep or one side alone"
  else
    echo "cache reads:   checkout objects once their content is checked, and pinned objects alone, since the run has both sides and no --grep"
  fi
fi
echo "resources:     $cpu CPU requested, $cpu_limit CPU limit, $memory memory, deadline $deadline s, queue wait $queue_wait s"
echo "jobs:          ${#parts[@]}: ${parts[*]}"
if [ "$row_selection" = all ]; then
  echo "rows:          every row of both witness files (--rows all)"
else
  echo "rows:          $check_rows"
fi
echo "grep:          ${grep_rows:-none}"
echo "check run:     $check_run${not_check_run[*]:+ (${not_check_run[*]})}"

manifests=$work/manifests
mkdir -p "$manifests"
for part in "${parts[@]}"; do
  structural_witness_render_manifest "$part" "$manifests/$part.json"
done

if [ "$dry_run" -eq 1 ]; then
  echo
  echo "== the manifest of ${parts[0]}, rendered and not created; the others differ in SWJ_SIDE, SWJ_PROCESSES, SWJ_SHARD, SWJ_SHARDS, SWJ_OBJECT, SWJ_SEAL_KEY and the part label"
  cat "$manifests/${parts[0]}.json"
  echo
  # A server dry run runs the namespace's own admission and creates nothing.
  for part in "${parts[@]}"; do
    echo "== kubectl -n $namespace create --dry-run=server -f <the manifest of $part>"
    structural_witness_kc create --dry-run=server -o name -f "$manifests/$part.json" || {
      echo "structural-witness-job: the namespace's admission refused the manifest of $part" >&2
      exit 2
    }
  done
  echo "every manifest was admitted by a server dry run; nothing was created"
  exit 0
fi

started_at=$(date -u +%FT%TZ)
mkdir -p "$out/manifests" "$out/jobs" "$out/compare"
cp "$manifests"/*.json "$out/manifests/"
cp "$compare_install_log" "$out/compare-install.log"

# ---------------------------------------------------------------------------------------------
# The Jobs.
# ---------------------------------------------------------------------------------------------
declare -A job_name=() created_at=() started=() part_outcome=()
echo
echo "== creating ${#parts[@]} Jobs ($run_selector)"
for part in "${parts[@]}"; do
  created_any=1
  name=$(structural_witness_kc create -o jsonpath='{.metadata.name}' -f "$manifests/$part.json") || {
    echo "structural-witness-job: the create of $part was refused" >&2
    exit 2
  }
  job_name[$part]=$name
  created_at[$part]=$(date +%s)
  echo "  $part: $name"
done

# Each Job's conditions as the API server behind --kubeconfig reports them, each read bounded so a
# stalled one is a failed read and the next poll reads again. A Job queued by Kueue has not
# started; one that has started gets its deadline, from its start, plus the margin.
echo
echo "== waiting for every Job to end (each starts within $queue_wait s and ends within $deadline s and $margin s more)"
pending=${#parts[@]}
noted=$(date +%s)
while [ "$pending" -gt 0 ]; do
  declare -A job_rows=()
  listing_read=0
  if listing=$(structural_witness_kc get jobs -l "$run_selector" -o json --request-timeout=60s 2> "$work/get.err" |
    jq -r '.items[] | [.metadata.name, (.status.startTime // ""),
      ((.status.active // 0) + (.status.succeeded // 0) + (.status.failed // 0) | tostring),
      ([.status.conditions[]? | select(.status == "True") | "\(.type):\(.reason // "")"] | join(" "))] | join("|")'); then
    listing_read=1
    while IFS='|' read -r name start count job_conditions; do
      [ -n "$name" ] || continue
      job_rows[$name]="$start|$count|$job_conditions"
    done <<< "$listing"
  else
    echo "  [$(date -u +%FT%TZ)] the Jobs could not be read: $(head -c 300 "$work/get.err")"
  fi
  now=$(date +%s)
  for part in "${parts[@]}"; do
    [ -z "${part_outcome[$part]:-}" ] || continue
    name=${job_name[$part]}
    if [ -n "${job_rows[$name]+set}" ]; then
      IFS='|' read -r start count job_conditions <<< "${job_rows[$name]}"
      case " $job_conditions " in
        *" Complete:"*) part_outcome[$part]=Complete ;;
        *" Failed:"*)
          failed_reason=${job_conditions#*Failed:}
          part_outcome[$part]="Failed:${failed_reason%% *}"
          ;;
      esac
      if [ -z "${started[$part]:-}" ]; then
        if [ -n "$start" ]; then
          started[$part]=$(date -d "$start" +%s 2> /dev/null || echo "$now")
        elif [ "$count" -gt 0 ] || [ -n "${part_outcome[$part]:-}" ]; then
          started[$part]=$now
        fi
        [ -z "${started[$part]:-}" ] || echo "  [$(date -u +%FT%TZ)] $part ($name) started"
      fi
    elif [ "$listing_read" -eq 1 ]; then
      part_outcome[$part]=gone
    fi
    if [ -z "${part_outcome[$part]:-}" ]; then
      if [ -n "${started[$part]:-}" ]; then
        since=${started[$part]}
        [ "$now" -lt $((since + deadline + margin)) ] || part_outcome[$part]=no-verdict
      else
        since=${created_at[$part]}
        [ "$now" -lt $((since + queue_wait)) ] || part_outcome[$part]=no-start
      fi
    fi
    if [ -n "${part_outcome[$part]:-}" ]; then
      pending=$((pending - 1))
      echo "  [$(date -u +%FT%TZ)] $part ($name): ${part_outcome[$part]}"
    fi
  done
  unset job_rows
  if [ $((now - noted)) -ge 600 ] && [ "$pending" -gt 0 ]; then
    echo "  [$(date -u +%FT%TZ)] $pending Job(s) still running or queued"
    noted=$now
  fi
  [ "$pending" -eq 0 ] || sleep "$poll"
done

# ---------------------------------------------------------------------------------------------
# The results, each Job's own sealed upload.
# ---------------------------------------------------------------------------------------------
# Each read of a results object or its seal ends after this many seconds, so a stalled one is a
# part that could not run and not a driver that waits for ever; the largest results object of a
# full run was 2.9 MB.
transfer_seconds=300
# structural_witness_hmac <key> <message>: the HMAC-SHA256 of the message under the key, in hex, as
# each Job's structural_witness_seal computes it. bun runs from the driver's own directory, since
# it preloads what a bunfig.toml where it runs names, and the driver may run from any directory.
structural_witness_hmac() {
  (cd "$work" && SEAL_KEY=$1 SEAL_MESSAGE=$2 bun -e \
    'process.stdout.write(require("node:crypto").createHmac("sha256", process.env.SEAL_KEY).update(process.env.SEAL_MESSAGE).digest("hex"))')
}
# structural_witness_members_fault <tgz>: why the archive holds a member that is neither a file
# nor a directory, such as a link the reading of the results below would follow out of the Job's
# directory, or nothing.
structural_witness_members_fault() {
  local types
  types=$(tar -tvzf "$1" | cut -c 1 | LC_ALL=C sort -u | tr -d '\n') || {
    echo "its members could not be listed"
    return 0
  }
  [[ $types =~ ^[-d]*$ ]] || echo "it holds a member that is neither a file nor a directory (member types $types)"
}
# structural_witness_fetch <part>: the generation of the Job's results that its seal names,
# unpacked in <out>/jobs/<part>; or nothing unpacked and why, where the seal is missing or does not
# verify under the key this driver gave that Job, or that generation could not be read, has
# another sha256 than its seal names or holds a member other than a file or a directory.
structural_witness_fetch() {
  local part=$1 dir=$out/jobs/$1 at=gs://$bucket/$results_prefix/$run_id/$1 generation="" sha="" mac="" fault
  mkdir -p "$dir" || {
    echo "$dir could not be made"
    return 0
  }
  if ! timeout -k 10 "$transfer_seconds" gcloud storage cp "$at/results.sig" "$dir/results.sig" > "$dir/download.log" 2>&1; then
    echo "no seal could be read at $at/results.sig, so no results of the Job's own"
    return 0
  fi
  read -r generation sha mac < "$dir/results.sig" || true
  if ! [[ $generation =~ ^[1-9][0-9]*$ && $sha =~ ^[0-9a-f]{64}$ && $mac =~ ^[0-9a-f]{64}$ ]]; then
    echo "the seal at $at/results.sig is no <generation> <sha256> <HMAC> line"
    return 0
  fi
  if [ "$(structural_witness_hmac "${seal_key[$part]}" "$part $generation $sha")" != "$mac" ]; then
    echo "the seal at $at/results.sig does not verify under the key this driver gave the Job"
    return 0
  fi
  if ! timeout -k 10 "$transfer_seconds" gcloud storage cp "$at/results.tgz#$generation" "$dir/results.tgz" >> "$dir/download.log" 2>&1; then
    echo "generation $generation of $at/results.tgz, which the seal names, could not be read"
    return 0
  fi
  if [ "$(sha256sum "$dir/results.tgz" | cut -d ' ' -f 1)" != "$sha" ]; then
    echo "generation $generation of $at/results.tgz has another sha256 than the $sha its seal names"
    return 0
  fi
  fault=$(structural_witness_members_fault "$dir/results.tgz")
  if [ -n "$fault" ]; then
    echo "generation $generation of $at/results.tgz is not unpacked: $fault"
    return 0
  fi
  tar -xzf "$dir/results.tgz" -C "$dir" || echo "generation $generation of $at/results.tgz could not be unpacked"
}
echo
echo "== downloading the sealed results to $out/jobs"
declare -A fetch_fault=() results_generation=()
for part in "${parts[@]}"; do
  fetch_fault[$part]=$(structural_witness_fetch "$part")
  if [ -n "${fetch_fault[$part]}" ]; then
    echo "  $part: ${fetch_fault[$part]}"
  else
    generation=""
    read -r generation _ < "$out/jobs/$part/results.sig" || true
    results_generation[$part]=$generation
    echo "  $part: gs://$bucket/$results_prefix/$run_id/$part/results.tgz#$generation"
  fi
done

# structural_witness_report_of <file>: a Playwright JSON report's counts, errors and failing and
# skipped titles, or null. Each spec's records are the paths its last result attaches as its witness
# record, which the run of every row reads (structural_witness_part_rows_of).
# shellcheck disable=SC2016 # $path, $specs and $title are jq's own variables
specs_filter='def specs($path):
    ((.specs // [])[] | {title: (($path + [.title]) | map(select(. != "")) | join(" › ")),
      statuses: [.tests[]?.status], expected: [.tests[]?.expectedStatus],
      records: [.tests[]? | (.results // [])[-1] | (.attachments // [])[] | select(.name == "witness record") | .path]}),
    ((.suites // [])[] | specs($path + [.title]));
  def titles: [(.suites // [])[] | specs([.title])];
  def rows: [titles[] | .title as $title | .expected[] | $title];'
# shellcheck disable=SC2016 # $specs is jq's own variable
report_filter="$specs_filter"'
  titles as $specs
  | {expected: (.stats.expected // 0), unexpected: (.stats.unexpected // 0),
     skipped: (.stats.skipped // 0), flaky: (.stats.flaky // 0),
     errors: [(.errors // [])[] | (.message // tostring) | .[0:2000]],
     unexpected_titles: [$specs[] | select(.statuses | index("unexpected")) | .title],
     flaky_titles: [$specs[] | select(.statuses | index("flaky")) | .title],
     skipped_titles: [$specs[] | select(.statuses | index("skipped")) | .title]}'
structural_witness_report_of() {
  if [ -s "$1" ]; then jq -c "$report_filter" "$1" 2> /dev/null || echo null; else echo null; fi
}
# The rows a Job may skip: on the base side, exactly the deliberate-delete report rows its listing
# holds, which skip themselves there because the merge base has no reporter to measure
# (reportRestriction, packages/dispatch/e2e/witness/report-rows.ts); on the head side, none.
report_row_title='witness c-report:'
# structural_witness_skip_faults_of <report> <listing>: a JSON array naming each row of the report
# that skipped though the listing's report rows do not hold it, and each of those rows that the
# report holds and ran rather than skipped; /dev/null as the listing lets no row skip.
# shellcheck disable=SC2016 # $listing, $report, $title, $may_skip and $specs are jq's own variables
skip_faults_filter="$specs_filter"'
  ($listing | if length == 0 then [] else .[0] | titles | map(.title | select(contains($title))) end) as $may_skip
  | ($report[0] | titles) as $specs
  | [($specs[] | select(.statuses | index("skipped")) | .title | select(IN($may_skip[]) | not) | "skipped: \(.)"),
     ($specs[] | select(.statuses | index("skipped") | not) | .title | select(IN($may_skip[])) | "ran: \(.)")]'
structural_witness_skip_faults_of() {
  jq -nc --slurpfile report "$1" --slurpfile listing "$2" --arg title "$report_row_title" "$skip_faults_filter"
}
# structural_witness_rows_of <file>: the count of rows a `--list` report holds, or null where the
# file is empty or no JSON. A JSON value of another shape, such as an array, holds no row: it counts
# 0, which every check of the rows reads as a shortfall.
rows_filter="$specs_filter"' try (rows | length) catch 0'
structural_witness_rows_of() {
  if [ -s "$1" ]; then
    jq "$rows_filter" "$1" 2> /dev/null || echo null
  else
    echo null
  fi
}
# structural_witness_cache_record_of <file>: a Job's cache-objects as JSON, one {use, object,
# generation, sha256, reason} for each line, null where the Job wrote -; or null where the Job wrote
# no record.
cache_record_filter='[inputs | select(length > 0) | split(" ")
  | {use: .[0], object: .[1], generation: (if .[2] == "-" then null else .[2] end),
     sha256: (if .[3] == "-" then null else .[3] end), reason: (if length > 4 then .[4:] | join(" ") else null end)}]'
structural_witness_cache_record_of() {
  if [ -f "$1" ]; then jq -Rnc "$cache_record_filter" < "$1"; else echo null; fi
}
# structural_witness_cache_strays_of <record> <pins>: the objects of a cache record that a run that
# reads pinned objects alone may not use, comma-separated: each read unpinned, or read pinned at
# other than its pin.
# shellcheck disable=SC2016 # $pins is jq's own variable
cache_strays_filter='[.[] | select(.use == "unpinned"
  or (.use == "pinned" and $pins[.object | sub("^.*/"; "")] != {generation, sha256})) | .object] | join(", ")'
structural_witness_cache_strays_of() { jq -r --argjson pins "$2" "$cache_strays_filter" <<< "$1"; }
# structural_witness_off_share_of <part> <report> <shard listing>: why the report of the Job <part>
# holds other rows than Playwright's listing of its shard, or nothing where it holds those rows.
# Each counts every row, one that skips at load or as it runs too.
# shellcheck disable=SC2016 # $listing, $report, $part, $given and $ran are jq's own variables
off_share_filter="$specs_filter"'
  ($listing[0] | rows | sort) as $given | ($report[0] | rows | sort) as $ran
  | if ($ran | length) != ($given | length) then
      "shard \($part) ran \($ran | length) rows, not the \($given | length) of the listing Playwright made of its shard"
    elif $ran != $given then
      "shard \($part) ran \($ran | length) rows, not all of them in the listing Playwright made of its shard"
    else empty end'
structural_witness_off_share_of() {
  jq -nr --arg part "$1" --slurpfile report "$2" --slurpfile listing "$3" "$off_share_filter"
}
# structural_witness_unlisted_of <Job dir>...: why the rows of the listings the Jobs made of their
# shards (<Job dir>/shard-rows.json), each once among them, are not the rows of the listing of the
# file each of those Jobs made (<Job dir>/rows.json), or nothing where they are.
# shellcheck disable=SC2016 # $n, $file and $shards are jq's own variables
unlisted_filter="$specs_filter"'
  (.[:$n] | map(rows | unique) | unique) as $file
  | (.[$n:] | map(rows) | add | unique) as $shards
  | if ($file | length) != 1 then "the shards listed different rows of the file"
    elif $file[0] == $shards then empty
    else "the listings of the shards leave out \($file[0] - $shards | length) row(s) the file lists, and hold \($shards - $file[0] | length) it does not" end'
structural_witness_unlisted_of() {
  local dir files=() shard_files=()
  for dir in "$@"; do
    files+=("$dir/rows.json")
    shard_files+=("$dir/shard-rows.json")
  done
  jq -sr --argjson n "$#" "$unlisted_filter" "${files[@]}" "${shard_files[@]}"
}
# structural_witness_status_of <dir> <step>: the status the Job recorded for one step, or nothing.
structural_witness_status_of() { if [ -f "$1/statuses" ]; then awk -v key="$2" 'index($0, key "=") == 1 { value = substr($0, length(key) + 2); found = 1 } END { if (found) print value }' "$1/statuses"; fi; }
structural_witness_read_file() { if [ -f "$1" ]; then tr -d '\n' < "$1"; fi; }
structural_witness_ran_of() { jq -r 'if . == null then 0 else .expected + .unexpected + .skipped + .flaky end' <<< "$1"; }
structural_witness_clean_of() { jq -r 'if . != null and .unexpected == 0 and .flaky == 0 and (.errors | length) == 0 then 1 else 0 end' <<< "$1"; }
# The jq functions `waited`, true of an error that is the harness's refusal for a start that did
# not finish inside its wait (startCheck's "did not <...> within <n> s",
# packages/dispatch/e2e/local-instance-support.ts), and `unstarted`, why a Playwright report holds
# an error but ran no test (expected, unexpected, skipped and flaky all 0): "cannot" where an error
# is any other, since could not run wins over no verdict, "late" where every error is one of those,
# and nothing where a test ran or the report holds no error. Such a report says the harness never
# started, so no test of its step passed or failed.
unstarted_def='def waited: test("^(Error: )?The Dispatch e2e harness cannot start: [^\n]* did not [^\n]* within [0-9.]+ s");
  def unstarted: if . != null and .expected + .unexpected + .skipped + .flaky == 0 and (.errors | length) > 0 then
      if any(.errors[]; waited | not) then "cannot" else "late" end
    else "" end;'
structural_witness_unstarted_of() { jq -r "$unstarted_def unstarted" <<< "$1"; }
# structural_witness_judge_unstarted <step> <report> <late|cannot>: the verdict of a step whose
# report ran no test and holds an error, as structural_witness_unstarted_of read it, quoting the
# error that decided it. It writes three locals of its caller, structural_witness_judge_part: late=1
# where the harness ran out of its wait to start (no verdict), else cannot=1 (could not run), and
# one more line in reasons.
structural_witness_judge_unstarted() {
  local error
  error=$(jq -r "$unstarted_def"' [.errors[] | select(waited | not)] + .errors | .[0] | split("\n")[0] | .[0:300]' <<< "$2")
  if [ "$3" = late ]; then
    late=1
    reasons+=("no verdict: the $1 ran no test, since the harness did not start within its wait ($error)")
  else
    cannot=1
    reasons+=("the $1 ran no test, since the harness could not start ($error)")
  fi
}

any_fail=0
any_cannot=0
any_late=0
any_rows_only=0
declare -A collected_part=() listed_part=() shard_listed_part=() ran_part=() late_part=() off_share_part=()

# structural_witness_judge_part <part>: verdict.json of one Job, from its own results, with in
# controls_verdict the verdict of its controls, which summary.json lists: pass, fail, not started,
# or null where they did not finish or left no report.
structural_witness_judge_part() {
  local part=$1 dir=$out/jobs/$1 side processes shard state late=0 cannot=0 fail=0 reasons=()
  local cloned base_cloned base_built ran_sha postgres_preload controls controls_records collect collect_records
  local controls_report collect_report rows shard_rows ran verdict path hashed ran_hash scripts='[]' skip_faults='[]' listing
  local budget_step budget_reason listed_status listing_step off_share unstarted controls_verdict="" checkout_unchanged
  IFS=- read -r side processes shard <<< "$part"
  state=${part_outcome[$part]}
  case "$state" in
    no-start) cannot=1; reasons+=("the Job did not start inside --queue-wait ($queue_wait s)") ;;
    gone) cannot=1; reasons+=("the Job was gone from the namespace before it ended") ;;
  esac
  if [ -n "${fetch_fault[$part]}" ]; then
    cannot=1
    reasons+=("${fetch_fault[$part]}")
  fi
  checkout_unchanged=$(structural_witness_status_of "$dir" checkout-unchanged)
  controls_report=$(structural_witness_report_of "$dir/controls-report.json")
  collect_report=$(structural_witness_report_of "$dir/collect-report.json")
  rows=$(structural_witness_rows_of "$dir/rows.json")
  shard_rows=$(structural_witness_rows_of "$dir/shard-rows.json")
  cloned=$(structural_witness_read_file "$dir/cloned-commit")
  base_cloned=$(structural_witness_read_file "$dir/base-cloned-commit")
  base_built=$(structural_witness_read_file "$dir/base-build-commit")
  postgres_preload=$(structural_witness_read_file "$dir/postgres-preload")
  ran_sha=$(structural_witness_read_file "$dir/job-script.sha256")
  controls=$(structural_witness_status_of "$dir" controls)
  controls_records=$(structural_witness_status_of "$dir" controls-records)
  collect=$(structural_witness_status_of "$dir" collect)
  collect_records=$(structural_witness_status_of "$dir" collect-records)
  # Each file this Job runs from its checkout, with its blob at the commit and the Job's hash of it;
  # a hash recorded by a step that passed must be that blob.
  hashed=$(structural_witness_status_of "$dir" script-hashes)
  while IFS= read -r path; do
    ran_hash=""
    [ ! -f "$dir/script-hashes" ] || ran_hash=$(awk -v path="$path" '$1 == path { print $3; exit }' "$dir/script-hashes")
    if [ "$hashed" = 0 ] && [ "$ran_hash" != "${file_blob[$path]}" ]; then
      fail=1
      reasons+=("the Job ran $path of hash [$ran_hash], not its blob ${file_blob[$path]} at $commit")
    fi
    scripts=$(jq -c --arg path "$path" --arg blob "${file_blob[$path]}" --arg hash "$ran_hash" \
      '. + [{path: $path, blob: $blob, hash_of_the_file_that_ran: (if $hash == "" then null else $hash end)}]' <<< "$scripts")
  done < <(structural_witness_files_of "$side" "$processes")
  if [ ! -f "$dir/statuses" ]; then
    case "$state" in
      no-verdict | Failed:DeadlineExceeded) late=1; reasons+=("no verdict inside the deadline, and no record of any step") ;;
      *) cannot=1; reasons+=("no results: the Job left no record of its steps") ;;
    esac
  else
    # A step the time budget ended records timeout and ends the Job's script, so it is the step the
    # Job stopped at.
    budget_step=$(awk -F= '$2 == "timeout" { print $1; exit }' "$dir/statuses")
    budget_reason="no verdict inside the deadline: $budget_step reached its time budget"
    if [ -n "$ran_sha" ] && [ "$ran_sha" != "$job_script_sha256" ]; then
      fail=1
      reasons+=("the Job ran a script of sha256 $ran_sha, not the $job_script_sha256 this driver wrote")
    elif [ -z "$ran_sha" ]; then
      cannot=1
      reasons+=("the Job recorded no sha256 of the script it ran")
    fi
    if [ "$(structural_witness_status_of "$dir" checkout)" = 0 ] && [ "$cloned" != "$commit" ]; then
      fail=1
      reasons+=("the Job cloned [$cloned], not $commit")
    fi
    if [ "$side" = base ]; then
      if [ "$(structural_witness_status_of "$dir" base-objects)" = 0 ] && [ "$base_cloned" != "$base" ]; then
        fail=1
        reasons+=("the Job cloned the merge base [$base_cloned], not $base")
      fi
      if [ "$(structural_witness_status_of "$dir" base-build)" = 0 ] && [ "$base_built" != "$base" ]; then
        fail=1
        reasons+=("the Job built the merge base [$base_built], not $base")
      fi
    fi
    # A failed listing, of the file or of the shard, leaves no rows to hold the shards to, whether
    # or not the Job reached its budget later.
    for listing_step in rows shard-rows; do
      listed_status=$(structural_witness_status_of "$dir" "$listing_step")
      if [[ $listed_status =~ ^[0-9]+$ ]] && [ "$listed_status" != 0 ]; then
        cannot=1
        reasons+=("the listing failed (the step $listing_step ended with status $listed_status)")
      fi
    done
    if [ -z "$controls" ] || [ "$controls" = timeout ]; then
      local stopped
      stopped=$(awk -F= '$2 != "0" { print $1 "=" $2; exit }' "$dir/statuses")
      if [ -n "$budget_step" ]; then
        late=1
        reasons+=("$budget_reason")
      else
        case "$state" in
          no-verdict | Failed:DeadlineExceeded) late=1; reasons+=("no verdict inside the deadline: the Job stopped before its controls${stopped:+, at $stopped}") ;;
          *) cannot=1; reasons+=("the Job stopped before its controls${stopped:+, at $stopped}") ;;
        esac
      fi
    elif [ "$controls_report" = null ]; then
      cannot=1
      reasons+=("the controls wrote no Playwright report (controls=$controls)")
    elif unstarted=$(structural_witness_unstarted_of "$controls_report") && [ -n "$unstarted" ]; then
      controls_verdict="not started"
      structural_witness_judge_unstarted controls "$controls_report" "$unstarted"
    elif [ "$controls" != 0 ] || [ "$(structural_witness_clean_of "$controls_report")" != 1 ] ||
      [ "$(jq -r '.skipped' <<< "$controls_report")" != 0 ]; then
      fail=1
      controls_verdict=fail
      reasons+=("a control failed or skipped (controls=$controls), so the Job collected no witness")
    else
      controls_verdict=pass
    fi
    # The records of the controls, and the rows, are judged only where the controls passed.
    if [ "$controls_verdict" = pass ]; then
      if [ "$controls_records" = timeout ]; then
        late=1
        reasons+=("$budget_reason")
      elif [ "$controls_records" != 0 ]; then
        cannot=1
        reasons+=("the controls passed, but the Job could not keep their records (controls-records=${controls_records:-unrecorded})")
      elif [ -z "$collect" ] || [ "$collect" = timeout ]; then
        if [ -n "$budget_step" ]; then
          late=1
          reasons+=("$budget_reason")
        else
          case "$state" in
            no-verdict | Failed:DeadlineExceeded) late=1; reasons+=("no verdict inside the deadline: the rows had not finished") ;;
            *) cannot=1; reasons+=("the Job stopped while its rows ran") ;;
          esac
        fi
      elif [ "$collect_report" = null ]; then
        cannot=1
        reasons+=("the rows wrote no Playwright report (collect=$collect)")
      elif unstarted=$(structural_witness_unstarted_of "$collect_report") && [ -n "$unstarted" ]; then
        structural_witness_judge_unstarted rows "$collect_report" "$unstarted"
      else
        ran=$(structural_witness_ran_of "$collect_report")
        ran_part[$part]=$ran
        if [ "$row_selection" = all ]; then
          # A row that fails is judged against the merge base's (the regressions below), so only
          # an error outside the rows fails the Job here.
          if [ "$(jq '.errors | length' <<< "$collect_report")" != 0 ]; then
            fail=1
            reasons+=("the rows' report holds an error outside its rows (collect=$collect)")
          fi
        elif [ "$collect" != 0 ] || [ "$(structural_witness_clean_of "$collect_report")" != 1 ]; then
          fail=1
          reasons+=("a row failed (collect=$collect); unexpected_titles and flaky_titles name each")
        fi
        # A skipped row ran nothing. The base side's listing holds the rows it may skip, so a Job
        # whose listing is unread cannot be judged.
        listing=/dev/null
        [ "$side" != base ] || listing=$dir/rows.json
        if [ "$side" = base ] && [ "$rows" = null ]; then
          cannot=1
          reasons+=("the Job wrote no listing of its rows, so which of them may skip is unknown")
        elif ! skip_faults=$(structural_witness_skip_faults_of "$dir/collect-report.json" "$listing"); then
          skip_faults='[]'
          cannot=1
          reasons+=("the Job's report or listing could not be read for its skipped rows")
        elif [ "$skip_faults" != '[]' ]; then
          fail=1
          if [ "$side" = base ]; then
            reasons+=("$(jq length <<< "$skip_faults") row(s) skipped other than the $report_row_title rows the listing holds, or ran where the merge base skips them; skip_faults names each")
          else
            reasons+=("$(jq length <<< "$skip_faults") row(s) skipped, and a head-side Job runs every row; skip_faults names each")
          fi
        fi
        if [ "$shard_rows" = null ]; then
          cannot=1
          reasons+=("the Job wrote no listing of its shard, so the rows Playwright gave it are unknown")
        elif off_share=$(structural_witness_off_share_of "$part" "$dir/collect-report.json" "$dir/shard-rows.json"); then
          [ -z "$off_share" ] || off_share_part[$part]=$off_share
        else
          cannot=1
          reasons+=("the Job's report or the listing of its shard could not be read for its share of the rows")
        fi
        # The copy after the rows is the one whole set of the Job's records. A part whose copy
        # failed, or left no status, holds no set the coverage or the comparison can read, so it
        # stays out of collected_part and both read its records as absent.
        if [ "$collect_records" = 0 ]; then
          collected_part[$part]=1
        elif [ "$collect_records" = timeout ]; then
          late=1
          reasons+=("$budget_reason")
        else
          cannot=1
          reasons+=("the Job could not keep its collected records (collect-records=${collect_records:-unrecorded}), so they count as absent")
        fi
      fi
    fi
  fi
  local cache_objects cache_strays
  cache_objects=$(structural_witness_cache_record_of "$dir/cache-objects")
  # A run's evidence rests on the bytes its Jobs used, so where it reads pinned objects alone the
  # record is held to the rule each Job keeps: no unpinned object read, and each pinned one at its
  # pin.
  if [ "$cache_read_unpinned" -eq 0 ] && [ "$cache_objects" != null ]; then
    cache_strays=$(structural_witness_cache_strays_of "$cache_objects" "$cache_pins_json")
    if [ -n "$cache_strays" ]; then
      cannot=1
      reasons+=("in a run that reads pinned objects alone the Job used cache objects neither content-checked nor read at their pin: $cache_strays")
    fi
  fi
  [ "$rows" = null ] || listed_part[$part]=$rows
  [ "$shard_rows" = null ] || shard_listed_part[$part]=1
  if [ "$fail" -eq 1 ]; then verdict=fail
  elif [ "$cannot" -eq 1 ]; then verdict="could not run"
  elif [ "$late" -eq 1 ]; then verdict="no verdict"; late_part[$part]=1
  else verdict=pass
  fi
  [ "$fail" -eq 0 ] || any_fail=1
  [ "$cannot" -eq 0 ] || any_cannot=1
  [ "$late" -eq 0 ] || any_late=1
  echo "  $part (${job_name[$part]}): $verdict${reasons[*]:+: ${reasons[*]}}"
  jq -n \
    --arg part "$part" --arg side "$side" --argjson processes "$processes" --argjson shard "$shard" \
    --argjson shards "${part_shards[$part]}" --arg job "${job_name[$part]}" \
    --arg results "gs://$bucket/$results_prefix/$run_id/$part/results.tgz" --arg state "$state" \
    --arg results_generation "${results_generation[$part]:-}" --arg checkout_unchanged "$checkout_unchanged" \
    --arg cloned "$cloned" --arg base_cloned "$base_cloned" --arg base_built "$base_built" \
    --arg postgres_preload "$postgres_preload" \
    --arg ran_sha "$ran_sha" --arg expected_sha "$job_script_sha256" --argjson scripts "$scripts" \
    --arg controls_verdict "$controls_verdict" \
    --rawfile statuses <(cat "$dir/statuses" 2> /dev/null || true) \
    --argjson rows "$rows" --argjson controls "$controls_report" --argjson collect "$collect_report" \
    --argjson skip_faults "$skip_faults" --arg verdict "$verdict" --argjson cache "$cache_objects" --args \
    '{part: $part, side: $side, processes: $processes, shard: $shard, shards: $shards, job: $job,
      results: $results, results_generation: (if $results_generation == "" then null else $results_generation end),
      job_ended: $state,
      checkout_unchanged: (if $checkout_unchanged == "" then null else $checkout_unchanged == "0" end),
      cloned_commit: (if $cloned == "" then null else $cloned end),
      base_cloned_commit: (if $base_cloned == "" then null else $base_cloned end),
      base_build_commit: (if $base_built == "" then null else $base_built end),
      postgres_preload: (if $postgres_preload == "" then null else $postgres_preload end),
      script_sha256_ran: (if $ran_sha == "" then null else $ran_sha end),
      script_matches: ($ran_sha == $expected_sha),
      scripts: $scripts,
      statuses: ($statuses | split("\n") | map(select(test("^[^=]+=")) | capture("^(?<k>[^=]+)=(?<v>.*)$") | {(.k): .v}) | add // {}),
      rows_listed: $rows, controls: $controls, collect: $collect, skip_faults: $skip_faults,
      controls_verdict: (if $controls_verdict == "" then null else $controls_verdict end),
      verdict: $verdict, reasons: $ARGS.positional}
    + (if $cache == null then {} else {cache: $cache} end)' "${reasons[@]}" > "$dir/verdict.json"
}

echo
echo "== each Job's verdict"
for part in "${parts[@]}"; do
  structural_witness_judge_part "$part"
done

# The shards of each side and process count must together run every row the file lists.
echo
echo "== the rows of each side and process count"
coverage=()
for side in head base; do
  for processes in 1 2; do
    group=()
    for part in "${parts[@]}"; do
      [[ $part == "$side-$processes-"* ]] && group+=("$part")
    done
    [ "${#group[@]}" -gt 0 ] || continue
    listed_values=()
    listed_dirs=()
    ran_sum=0
    late_short=0
    other_short=0
    for part in "${group[@]}"; do
      [ -z "${listed_part[$part]:-}" ] || listed_values+=("${listed_part[$part]}")
      if [ -n "${listed_part[$part]:-}" ] && [ -n "${shard_listed_part[$part]:-}" ]; then
        listed_dirs+=("$out/jobs/$part")
      fi
      if [ -n "${collected_part[$part]:-}" ]; then
        ran=${ran_part[$part]}
        ran_sum=$((ran_sum + ran))
      fi
      if [ -z "${listed_part[$part]:-}" ] || [ -z "${shard_listed_part[$part]:-}" ] || [ -z "${collected_part[$part]:-}" ]; then
        if [ -n "${late_part[$part]:-}" ]; then late_short=1; else other_short=1; fi
      fi
    done
    listed=null
    agree=1
    if [ "${#listed_values[@]}" -gt 0 ]; then
      listed=${listed_values[0]}
      for value in "${listed_values[@]}"; do
        [ "$value" = "$listed" ] || agree=0
      done
    fi
    # Each Job's listing of its own shard, from the selection its rows ran, holds the rows Playwright
    # gave it; both pass --reporter, which replaces the config's e2e/shard-reporter.ts, a placement
    # by measured time. So a shard whose rows finished must have run exactly those, whatever its
    # record copy did after; one that ran others leaves unknown the rows of a late shard beside it.
    off_share=""
    for part in "${group[@]}"; do
      off_share=${off_share_part[$part]:-}
      [ -z "$off_share" ] || break
    done
    # The rows of the shards' listings of their shards, each once, must be the rows of the file's
    # listing: counts that add up pass a shard listing that names a row another shard lists in place
    # of one no shard lists. Every group where each shard left both listings is held to it, a late
    # shard's too, since it reads the listings alone, which a shard writes before its rows run.
    unlisted=""
    if [ "${#listed_dirs[@]}" -eq "${#group[@]}" ]; then
      unlisted=$(structural_witness_unlisted_of "${listed_dirs[@]}") ||
        unlisted="the listings of the shards could not be read"
    fi
    # Every shard listed the same rows, every shard's report is read, each shard whose rows finished
    # ran the rows Playwright gave it, those rows are the file's, the file lists at least one row,
    # and the shards' rows add up to the rows it lists. A skipped row is in that sum: each Job's
    # verdict judges its skips. Where the only shards short of a listing or of collected records
    # reached no verdict, and no fault tested before them holds, the rows are unproved for want of
    # time. The sum is compared as text, so that a count that is not a number fails the comparison
    # rather than the test command.
    exhaustive=false
    coverage_reason=""
    if [ "$other_short" -eq 1 ]; then any_cannot=1; coverage_reason="a shard left no listing or no collected records"
    elif [ "$agree" -eq 0 ]; then any_cannot=1; coverage_reason="the shards listed different numbers of rows"
    elif [ -n "$unlisted" ]; then any_cannot=1; coverage_reason=$unlisted
    elif [ -n "$off_share" ]; then any_cannot=1; coverage_reason=$off_share
    elif [ "$listed" = 0 ]; then any_cannot=1; coverage_reason="the file lists no row"
    elif [ "$late_short" -eq 1 ]; then any_late=1; coverage_reason="a shard reached no verdict"
    elif [ "$ran_sum" != "$listed" ]; then any_cannot=1; coverage_reason="the shards ran $ran_sum rows, and the file lists $listed"
    else exhaustive=true
    fi
    echo "  $side, $processes process(es): listed $listed (${listed_values[*]:-unread}), ran $ran_sum in ${#group[@]} shards, exhaustive $exhaustive${coverage_reason:+, since $coverage_reason}"
    coverage+=("$(jq -cn --arg side "$side" --argjson processes "$processes" --argjson listed "$listed" \
      --argjson ran "$ran_sum" --argjson shards "${#group[@]}" --argjson exhaustive "$exhaustive" \
      --argjson each "$(printf '%s\n' "${listed_values[@]}" | jq -sc 'map(select(. != null))')" --arg reason "$coverage_reason" \
      '{side: $side, processes: $processes, rows_listed: $listed, rows_listed_by_each_shard: $each,
        rows_ran: $ran, shards: $shards, exhaustive: $exhaustive} + (if $reason == "" then {} else {reason: $reason} end)')")
  done
done

# Where --rows all, every row that passes at the merge base must pass at the head, and a row that
# fails on both sides is no finding: for each process count, the regressions are the rows the merge
# base's reports hold as passed (expected) and the head's as any other status. The merge base's run
# names each row's class after its title, ` [main: <class>]` (witnessTitle in
# packages/dispatch/e2e/witness/expectations.ts), so the two sides' rows match on the title without
# it; a row of the merge base that matches no row of the head is unmatched, and the run, which then
# cannot judge that row, could not run. A merge-base row of class `recorded only` and the head's row
# of its title are judged by their witness records instead: compare-rows.ts, run from the worktree
# of the commit as compare-controls.ts is, gives each such pair its verdict and says how.

# structural_witness_count_kept <processes>: nothing where every shard of both sides of that process
# count kept its rows' report and their records; else "late" where each shard that did not reached
# no verdict, or "short".
structural_witness_count_kept() {
  local part short=""
  for part in "${parts[@]}"; do
    [[ $part == "head-$1-"* || $part == "base-$1-"* ]] || continue
    [ -z "${collected_part[$part]:-}" ] || [ ! -d "$out/jobs/$part/results/collect" ] || continue
    if [ -n "${late_part[$part]:-}" ]; then short=${short:-late}; else short=short; fi
  done
  echo "$short"
}
# structural_witness_part_rows_of <Job dir>: one JSON array of the rows of the Job's report of its
# rows, each {key, title, status, class, records}: key the title without the merge base's
# ` [main: <class>]`, and class that class, or null; records the directory under the Job's
# results/collect of each witness record the row's last result attaches. The attachment's path is
# the record's in the Job, whose results keep the record under results/collect by its path under
# packages/dispatch; a path that is not under packages/dispatch, or whose directory there holds a
# `..`, `.` or empty segment, would leave results/collect, and stands as null.
# shellcheck disable=SC2016 # $named and $collected are jq's own variables
part_rows_filter="$specs_filter"'
  [titles[]
   | (.title | capture("^(?<key>.*?)(?: \\[main: (?<class>[^\\]]*)\\])?$")) as $named
   | {key: $named.key, title, status: .statuses[0], class: $named.class,
      records: [.records[] | (capture("/packages/dispatch/(?<dir>.+)/attachments/[^/]+$").dir // null)
        | if . != null and (split("/") | all(. != ".." and . != "." and . != "")) then "\($collected)/\(.)" else null end]}]'
structural_witness_part_rows_of() {
  jq -c --arg collected "$1/results/collect" "$part_rows_filter" "$1/collect-report.json"
}
# structural_witness_rows_found_of <processes> <head rows> <base rows>: {regressions, unmatched,
# stale, recorded} of a process count, from each side's rows, one array a Job as
# structural_witness_part_rows_of writes it: the regressions of every other class, the unmatched
# rows and the merge base's stale results, each with the line it prints, and each pair of a
# merge-base row of class `recorded only` and the head's row of its title, as compare-rows.ts reads
# them (RowPair). A merge-base row of class `lost as at main` or `lost to a limit` asserts main's
# result, measured or recorded (row-expectation.ts), so where it fails, main at this merge base no
# longer gives what the table holds, and the head's row of it is judged against nothing.
# shellcheck disable=SC2016 # $processes, $head, $base, $at_head and $pairs are jq's own variables
pairs_filter='
  def keyed($parts): [$parts[][] | {key, value: .}] | from_entries;
  keyed($head) as $at_head
  | [keyed($base)[] | {base: ., head: $at_head[.key]}] as $pairs
  | {regressions: [$pairs[] | select(.head != null and .base.class != "recorded only"
                     and .base.status == "expected" and .head.status != "expected")
       | {processes: $processes, title: .base.key, head: .head.status,
          line: "regression: \($processes) process(es): \(.base.key) passes at the merge base and is \(.head.status) at the head"}],
     unmatched: [$pairs[] | select(.head == null) | .base
       | {processes: $processes, title, base: .status,
          line: "unmatched row: \($processes) process(es): \(.title) is \(.status) at the merge base, and the head has no row of that title"}],
     stale: [$pairs[] | .base
       | select((.class | IN("lost as at main", "lost to a limit")) and .status != "expected" and .status != "skipped")
       | {processes: $processes, title, class, base: .status,
          line: "stale result: \($processes) process(es): \(.title) is \(.status) at the merge base, whose class asserts the result main gives there"}],
     recorded: [$pairs[] | select(.head != null and .base.class == "recorded only")
       | {processes: $processes, title: .base.key,
          head: (.head | {title, status, records}), base: (.base | {title, status, records})}]}'
structural_witness_rows_found_of() {
  jq -nc --argjson processes "$1" --slurpfile head "$2" --slurpfile base "$3" "$pairs_filter"
}
# A verdict missing, or of a kind the filter below does not read, would leave its pair judged clean,
# so the reader's output is refused unless it holds one verdict of a known kind for each pair.
# shellcheck disable=SC2016 # $pairs and $verdicts are jq's own variables
verdicts_check_filter='[inputs] as $verdicts
  | if ($verdicts | length) != $pairs then
      "compare-rows.ts printed \($verdicts | length) verdict(s) for \($pairs) row pair(s)"
    else
      [$verdicts[] | select(type != "object"
        or ((.kind | IN("regression", "no regression", "unjudged")) | not))]
      | if length == 0 then empty
        else "compare-rows.ts printed a verdict this driver does not read: \(.[0] | tojson | .[0:200])" end
    end'
# shellcheck disable=SC2016 # $found and $verdicts are jq's own variables
verdicts_filter='$found[0] as $found
  | {regressions: ($found.regressions + [$verdicts[] | select(.kind == "regression") | del(.kind)]),
     unmatched: $found.unmatched,
     stale: $found.stale,
     unjudged: [$verdicts[] | select(.kind == "unjudged") | del(.kind)]}'
# structural_witness_rows_run <processes> <pairs> <exit> <reason>: summary.json's record of a process
# count's run of compare-rows.ts over its pairs, whose exit is null where it did not run and whose
# reason is absent where empty.
structural_witness_rows_run() {
  jq -cn --argjson processes "$1" --argjson pairs "$2" --arg exit "$3" --arg reason "$4" \
    '{processes: $processes, pairs: $pairs, exit: (if $exit == "" then null else ($exit | tonumber) end)}
     + (if $reason == "" then {} else {reason: $reason} end)'
}
regressions='[]'
unmatched='[]'
stale='[]'
unjudged='[]'
rows_runs=()
if [ "$row_selection" = all ] && [ "$run_head" -eq 1 ] && [ "$run_base" -eq 1 ]; then
  echo
  echo "== the rows that regress at the head from the merge base"
  found=()
  for processes in 1 2; do
    # Without every shard's report and records, the other side's rows of a missing shard would read
    # as unmatched, and its own as having no record; the row coverage above already gives such a
    # count its verdict.
    case "$(structural_witness_count_kept "$processes")" in
      short)
        echo "  $processes process(es): not judged, since a shard of either side kept no report of its rows or no records of them"
        continue
        ;;
      late)
        echo "  $processes process(es): not judged, since a shard of either side reached no verdict"
        continue
        ;;
    esac
    head_parts=()
    base_parts=()
    for part in "${parts[@]}"; do
      case "$part" in
        "head-$processes-"*) head_parts+=("$part") ;;
        "base-$processes-"*) base_parts+=("$part") ;;
      esac
    done
    rows_found=$work/rows-found-$processes.json
    pairs=$out/compare/rows-$processes.json
    verdicts=$out/compare/rows-$processes.jsonl
    structural_witness_rows_found_of "$processes" \
      <(for part in "${head_parts[@]}"; do structural_witness_part_rows_of "$out/jobs/$part"; done) \
      <(for part in "${base_parts[@]}"; do structural_witness_part_rows_of "$out/jobs/$part"; done) > "$rows_found"
    jq -c '.recorded' "$rows_found" > "$pairs"
    : > "$verdicts"
    pair_count=$(jq length "$pairs")
    rows_exit=""
    rows_fault=""
    if [ "$pair_count" != 0 ]; then
      # A change of the worktree since the start would reach compare-rows.ts, so it is checked now.
      rows_fault=$(structural_witness_tree_fault)
      if [ -z "$rows_fault" ]; then
        rows_exit=0
        rows_err=$out/compare/rows-$processes.err
        (cd "$compare_tree" && bun "$rows_script" "$pairs") > "$verdicts" 2> "$rows_err" || rows_exit=$?
        if [ "$rows_exit" -ne 0 ]; then
          # Bun prints the source line of an uncaught error before the error, and its stack after.
          rows_fault="compare-rows.ts exited $rows_exit ($(grep -m 1 '^error: ' "$rows_err" || grep -m 1 . "$rows_err" || true))"
        elif ! rows_fault=$(jq -rn --argjson pairs "$pair_count" "$verdicts_check_filter" "$verdicts" 2>&1); then
          rows_fault="compare-rows.ts printed a line that is no JSON ($(head -n 1 <<< "$rows_fault"))"
        fi
      fi
      if [ -n "$rows_fault" ]; then
        any_cannot=1
        echo "  $processes process(es): the rows of class recorded only not judged, since $rows_fault"
        : > "$verdicts"
      fi
    fi
    rows_runs+=("$(structural_witness_rows_run "$processes" "$pair_count" "$rows_exit" "$rows_fault")")
    found+=("$(jq -nc --slurpfile found "$rows_found" --slurpfile verdicts "$verdicts" "$verdicts_filter")")
  done
  # The lists, with what each regression's record differs in, can outgrow one argument, so jq reads
  # them as input.
  regressions=$(printf '%s\n' "${found[@]}" | jq -sc 'map(.regressions[])')
  unmatched=$(printf '%s\n' "${found[@]}" | jq -sc 'map(.unmatched[])')
  stale=$(printf '%s\n' "${found[@]}" | jq -sc 'map(.stale[])')
  unjudged=$(printf '%s\n' "${found[@]}" | jq -sc 'map(.unjudged[])')
  jq -r '.[] | "  \(.line)"' <<< "$regressions"
  echo "  regressions: $(jq length <<< "$regressions")"
  jq -r '.[] | "  \(.line)"' <<< "$unmatched"
  echo "  unmatched rows: $(jq length <<< "$unmatched")"
  jq -r '.[] | "  \(.line)"' <<< "$stale"
  echo "  stale results: $(jq length <<< "$stale")"
  jq -r '.[] | "  \(.line)"' <<< "$unjudged"
  echo "  unjudged rows: $(jq length <<< "$unjudged")"
  [ "$regressions" = '[]' ] || any_fail=1
  [ "$unmatched" = '[]' ] || any_cannot=1
  [ "$stale" = '[]' ] || any_cannot=1
  [ "$unjudged" = '[]' ] || any_cannot=1
fi

# structural_witness_comparison <processes> <exit> <reason> <checked at>: summary.json's record of
# the comparison of a process count, whose exit is null and whose reason and time of the check of
# its worktree are absent where empty; one that ran names both sides' records and holds its output.
structural_witness_comparison() {
  local output=$out/compare/$1.txt ran=false
  [ ! -f "$output" ] || ran=true
  jq -cn --argjson processes "$1" --arg exit "$2" --arg reason "$3" --arg checked_at "$4" \
    --argjson ran "$ran" --arg head "$out/compare/head-$1" --arg base "$out/compare/base-$1" \
    --rawfile output <(if [ "$ran" = true ]; then cat "$output"; fi) \
    '{processes: $processes} + (if $ran then {head: $head, base: $base} else {} end)
     + {exit: (if $exit == "" then null else ($exit | tonumber) end), output: (if $ran then $output else null end)}
     + (if $reason == "" then {} else {reason: $reason} end)
     + (if $checked_at == "" then {} else {worktree_checked_at: $checked_at} end)'
}
# compare-controls.ts over each process count's head and merge-base records, the collection runs'
# alone (the README compares witness-head/<n> with witness-base/<n>, never the controls' runs).
comparisons=()
if [ "$run_head" -eq 1 ] && [ "$run_base" -eq 1 ]; then
  echo
  echo "== compare-controls.ts, from the worktree $compare_tree of $commit"
  for processes in 1 2; do
    comparison_reason=""
    case "$(structural_witness_count_kept "$processes")" in
      short)
        any_cannot=1
        comparison_reason="a shard of either side left no collected records"
        ;;
      late)
        any_late=1
        comparison_reason="a shard of either side reached no verdict"
        ;;
    esac
    if [ -n "$comparison_reason" ]; then
      echo "  $processes process(es): not run, since $comparison_reason"
      comparisons+=("$(structural_witness_comparison "$processes" "" "$comparison_reason" "")")
      continue
    fi
    for side in head base; do
      mkdir -p "$out/compare/$side-$processes"
      for part in "${parts[@]}"; do
        [[ $part == "$side-$processes-"* ]] || continue
        ln -s "$out/jobs/$part/results/collect" "$out/compare/$side-$processes/$part"
      done
    done
    # A change of the worktree since the start would reach the comparison, so it is checked now.
    checked_at=$(date -u +%FT%TZ)
    tree_fault=$(structural_witness_tree_fault)
    if [ -n "$tree_fault" ]; then
      any_cannot=1
      echo "  $processes process(es): not run, since $tree_fault"
      comparisons+=("$(structural_witness_comparison "$processes" "" "$tree_fault" "$checked_at")")
      continue
    fi
    compare_exit=0
    (cd "$compare_tree" && bun "$compare_script" "$out/compare/head-$processes" "$out/compare/base-$processes") \
      > "$out/compare/$processes.txt" 2>&1 || compare_exit=$?
    # compare-controls.ts exits 3 where it compares no record: neither side's records hold one it
    # compares, as where a --grep run selects no control row, or each they hold is a row main cannot
    # produce; that comparison then proves nothing either way. A run without --grep selects every
    # control, so there such records are a failure.
    if [ "$grep_given" -eq 1 ] && [ "$compare_exit" -eq 3 ]; then
      any_rows_only=1
      comparison_reason="compare-controls compares no record of either side: they hold none it compares, or only rows main cannot produce"
      echo "  $processes process(es): not run, since $comparison_reason"
      comparisons+=("$(structural_witness_comparison "$processes" "" "$comparison_reason" "$checked_at")")
      continue
    fi
    [ "$compare_exit" -eq 0 ] || any_fail=1
    # A row main cannot produce is listed as not compared, which is no difference.
    echo "  $processes process(es): exit $compare_exit, $(grep -vc -e ': same$' -e ': not compared, ' "$out/compare/$processes.txt" || true) line(s) not same; $out/compare/$processes.txt"
    comparisons+=("$(structural_witness_comparison "$processes" "$compare_exit" "" "$checked_at")")
  done
fi

if [ "$any_fail" -eq 1 ]; then run_verdict=fail; run_exit=1
elif [ "$any_cannot" -eq 1 ]; then run_verdict="could not run"; run_exit=2
elif [ "$any_late" -eq 1 ]; then run_verdict="no verdict"; run_exit=3
elif [ "$any_rows_only" -eq 1 ]; then run_verdict="rows only"; run_exit=4
else run_verdict=pass; run_exit=0
fi
ended_at=$(date -u +%FT%TZ)
jq -n \
  --arg repository "$repository" --arg driver_path "$driver_path" --arg driver_commit "$driver_commit" \
  --arg driver_blob "$driver_blob" --arg driver_hash "$driver_hash" --arg script_sha "$job_script_sha256" \
  --argjson worktree_scripts "$worktree_scripts_json" \
  --argjson job_libraries "$job_libraries_json" \
  --arg compare_tree "$compare_tree" --arg compare_tree_at "$compare_tree_at" --arg install_log "$out/compare-install.log" \
  --argjson job_files "$job_files_json" --argjson checkout_paths "$checkout_paths_json" \
  --arg commit "$commit" --arg base "$base" --arg base_from "$base_from" --arg image "$image" \
  --arg postgres "each Job's postgres step copies the image's PostgreSQL 18 (/usr/lib/postgresql/18 and /usr/share/postgresql/18) to /work/pg, appends shared_preload_libraries = 'pg_textsearch' to the copy's postgresql.conf.sample where the image's lacked it, and runs the harness's Postgres from the copy's bin; each Job's postgres_preload in its verdict says appended or present, or is null where the step wrote neither" \
  --arg run "$run_id" --arg results "gs://$bucket/$results_prefix/$run_id" --arg sides "$sides" \
  --argjson shards_one "$shards_one" --argjson shards_two "$shards_two" \
  --arg grep "$grep_rows" --argjson grep_given "$grep_given" --argjson check_run "$check_run" \
  --arg check_rows "$check_rows" --arg job_grep "$job_grep" \
  --arg row_selection "$row_selection" --slurpfile regressions <(jq -c 'map(del(.line))' <<< "$regressions") \
  --slurpfile unmatched <(jq -c 'map(del(.line))' <<< "$unmatched") \
  --slurpfile stale <(jq -c 'map(del(.line))' <<< "$stale") \
  --slurpfile unjudged <(jq -c 'map(del(.line))' <<< "$unjudged") \
  --argjson not_check_run "$(printf '%s\n' "${not_check_run[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')" \
  --arg started_at "$started_at" --arg ended_at "$ended_at" \
  --slurpfile jobs <(for part in "${parts[@]}"; do cat "$out/jobs/$part/verdict.json"; done) \
  --argjson coverage "$(printf '%s\n' "${coverage[@]}" | jq -sc '.')" \
  --argjson comparisons "$(if [ "${#comparisons[@]}" -gt 0 ]; then printf '%s\n' "${comparisons[@]}" | jq -sc '.'; else echo '[]'; fi)" \
  --argjson compare_rows "$(if [ "${#rows_runs[@]}" -gt 0 ]; then printf '%s\n' "${rows_runs[@]}" | jq -sc '.'; else echo '[]'; fi)" \
  --arg verdict "$run_verdict" --argjson exit "$run_exit" \
  --arg cache "$cache" --argjson cache_pins "$cache_pins_json" --argjson cache_read_unpinned "$cache_read_unpinned" \
  '{check_run: $check_run, not_a_check_run_because: $not_check_run,
    verdict: $verdict, exit: $exit,
    commit: $commit, base: $base, base_from: $base_from,
    driver: {repository: $repository, path: $driver_path, commit: $driver_commit, blob: $driver_blob,
             hash_of_the_file_that_ran: $driver_hash},
    in_job_script: {repository: $repository, path: $driver_path, commit: $driver_commit,
                    within: "the heredoc IN_JOB_SCRIPT, after the text of \($job_libraries | map(.path) | join(", "))", sha256_written: $script_sha},
    scripts: ([$worktree_scripts[] | {repository: $repository, path, commit: $commit, blob,
                ran_in: "the worktree of the commit this driver made at its start (checkout.comparison)", hash_of_the_file_that_ran: .hash}]
              + [$job_libraries[] | {repository: $repository, path, commit: $commit, blob,
                  ran_in: "the script each Job runs, which begins with the text of the blob of each library at the commit (git cat-file blob)", hash_of_the_file_that_ran: .blob}]
              + [$job_files[] as $file | {repository: $repository, path: $file.path, commit: $commit, blob: $file.blob,
                  ran_in: "the checkout of each Job that runs it",
                  hash_of_the_file_that_ran: ([$jobs[] | .part as $part | (.scripts // [])[] | select(.path == $file.path)
                    | {($part): .hash_of_the_file_that_ran}] | add // {})}]),
    checkout: {commit: $commit, paths: $checkout_paths,
               driver: {proof: "at the start of the driver, git status --porcelain --untracked-files=all printed nothing for checkout.paths in the checkout it ran from, whose HEAD was the commit; nothing the driver ran after that start came from those files, since the comparison ran from the worktree below and each Job script from the blobs of the commit"},
               comparison: {worktree: $compare_tree, commit: $commit, made_at: $compare_tree_at, install_log: $install_log,
                            proof: "compare-controls.ts and every module it imports ran from this worktree alone, which git worktree add --detach made of the commit at the start of the driver and bun install --frozen-lockfile --ignore-scripts installed (install_log); right before each comparison (its worktree_checked_at) the worktree had the commit as its HEAD, compare-controls.ts hashed to its blob there and git status --porcelain --untracked-files=all printed nothing for it, or the comparison did not run and its reason says which of these failed"},
               jobs: {step: "checkout-unchanged",
                      proof: "the driver gave each Job checkout.paths as SWJ_CHECKOUT_PATHS; after its builds and before its first playwright test, git diff-index --quiet <commit> found no tracked file that differs from the commit, and git ls-files --others --exclude-standard no untracked file, under checkout.paths in the checkout of the Job; null where the Job recorded no such step",
                      unchanged: [$jobs[] | {part, unchanged: .checkout_unchanged}]}},
    image: $image, run: $run, results: $results, sides: ($sides | split(",")),
    postgres: {step: "postgres", description: $postgres, copy: "/work/pg"},
    shards: {one_process: $shards_one, two_processes: $shards_two},
    check_rows: $check_rows, job_grep: $job_grep,
    row_selection: $row_selection,
    regressions: (if $row_selection == "all" then $regressions[0] else null end),
    unmatched: (if $row_selection == "all" then $unmatched[0] else null end),
    stale: (if $row_selection == "all" then $stale[0] else null end),
    unjudged: (if $row_selection == "all" then $unjudged[0] else null end),
    compare_rows: (if $row_selection == "all" then $compare_rows else null end),
    grep: (if $grep_given == 1 then $grep else null end),
    started_at: $started_at, ended_at: $ended_at,
    jobs: $jobs,
    controls: [$jobs[] | {part, job, controls: .controls_verdict}],
    rows: $coverage, comparisons: $comparisons}
  + (if $cache == "" then {} else {cache: {url: $cache,
      pins: ($cache_pins | to_entries | map({object: .key} + .value)),
      unpinned_objects_allowed: ($cache_read_unpinned == 1),
      objects: [$jobs[] | .part as $part | (.cache // [])[] | {part: $part} + .]}} end)' > "$out/summary.json"

echo
echo "======== the verdict"
echo "summary: $out/summary.json"
if [ "$check_run" = true ]; then
  echo "$run_verdict (a check run)"
elif [ "$row_selection" = all ] && [ "$grep_given" -eq 0 ]; then
  echo "$run_verdict ($every_row_reason; regressions: $(jq length <<< "$regressions"))"
else
  echo "$run_verdict (no check run: ${not_check_run[*]})"
fi
exit "$run_exit"
}
