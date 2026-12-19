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
# build ./cmd/dispatch` in packages/envoy, and the harness takes it as DISPATCH_E2E_SERVER_BIN, so
# that build and its Go module downloads run under a step's time budget and not inside the
# harness's wait for the server's port. The base side builds the merge base's server and dashboard
# with packages/envoy/scripts/build-dispatch-build.sh --commit <base> from the commit's checkout, and
# runs the commit's harness against them with DISPATCH_E2E_WITNESS_MERGE_BASE=1,
# DISPATCH_E2E_SERVER_BIN and DISPATCH_E2E_SERVER_WEB_DIST, as the README's merge-base commands do,
# so each row asserts what main does. Each Job also lists every row of its file with Playwright's
# `--list`, so the run shows that its shards together ran each one. A head-side Job that skips a row
# fails the run. On the base side the deliberate-delete report rows (`witness c-report:`) skip
# themselves, since the merge base has no reporter to measure: a base-side Job fails the run when it
# skips any other row, or runs one of the report rows its listing holds.
# After both sides of a process count have run, this driver runs `bun
# packages/dispatch/e2e/witness/compare-controls.ts <head records> <merge-base records>` from its
# own checkout over the records the Jobs uploaded.
#
# Every result depends on this file's bytes, so it runs only from a checkout of the commit it
# builds: it refuses to run, a dry run too, when its checkout's HEAD is not --commit, when the file
# that runs is not committed there, or when its `git hash-object` differs from its blob there, and
# summary.json records the repository (the checkout's origin, as <owner>/<name>), the path, the
# commit, the blob and the hash of the file that ran. It refuses compare-controls.ts, which it runs
# from the same checkout, on the same terms, and scripts/e2e/lib/dispatch-driver.sh too. A Job holds
# no checkout of this file: the script each Job runs is that library's text, whose
# dispatch_driver_isolate_work puts every home, cache and temporary file of the Job on its own
# volume before its first step, followed by the heredoc IN_JOB_SCRIPT below; this driver writes both
# into the Job's command, and the Job clones the commit from that same repository on GitHub. The
# driver records the sha256 of the text it wrote, each Job records the sha256 of the text it ran and
# the commits it cloned and built, and a Job whose record differs fails the run. After its builds and
# before its first `playwright test`, each Job also records the `git hash-object` of each file of its
# checkout that it runs, a step of its own in its statuses (script-hashes): the Playwright config,
# e2e/run-server.sh, which starts each Dispatch process, its witness file and, on the base side,
# build-dispatch-build.sh. A Job whose hash of one of them differs from that file's blob at --commit
# fails the run. summary.json lists, under scripts, each of these files with its repository, path,
# commit, blob and the hash of the file that ran: this driver's for compare-controls.ts and the
# library, and each Job's for the files it ran.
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
#                                   says what it holds and which of its objects a check run reads.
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
#   --memory <quantity>             its memory, request and limit (default 12Gi).
#   --deadline <seconds>            activeDeadlineSeconds of each Job and of its pod template
#                                   (default 10800, over 600 and at most 43200).
#   --queue-wait <seconds>          how long a Job may wait in the queue before it starts (default
#                                   10800, at most 43200); one that has not started by then is a Job
#                                   that started no pod.
#   --shards-one <n>                the Jobs of each side's one-process file (default 3).
#   --shards-two <n>                the Jobs of each side's two-process file (default 6).
#   --sides <side>[,<side>]         head, base or both (default head,base).
#   --grep <regex>                  narrows the selected rows of a smoke run; the controls run
#                                   whole. summary.json records it and says that such a run is no
#                                   check run.
#   --dry-run                       render every manifest, validate each with a server-side dry
#                                   run, create nothing, and exit.
#
# Fixed here: one container of the image, /bin/bash running the in-Job script; no service account
# token; uid, gid and fsGroup 1000, no privilege escalation, every capability dropped and the
# RuntimeDefault seccomp profile; an 18Gi emptyDir at /work, inside 20Gi of ephemeral storage;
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
# uploads its results the same way. Where a stalled upload spent 20 of the pod's 30 seconds of
# grace, the stop's 5 seconds and an ordinary upload still fit in them.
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
# from hard links to those objects alone, with no fetch from GitHub. A check run uses a bun-cache
# or playwright-chromium object only where --cache-pin names it: the Job reads the pinned
# generation alone and checks its sha256, and reads no unpinned one, so it fetches that dependency
# from npm or Playwright instead. A run that is no check run reads unpinned objects too, and a Job
# that used one writes no object from then on. So a pin's sha256 comes only from a Job's or a
# session's own build from upstream, by its own install or download, never from reading an object
# already in the cache; the driver cannot tell where a pin came from, so summary.json records every
# pin. An object over 2 GiB, or whose tar stream is over 6 GiB, is rejected; so is a checkout
# object whose files hold over 6 GiB, a sparse one counted whole, or whose objects inflate to over
# 6 GiB, and each git command that reads its objects before git fsck has checked them ends after
# 300 seconds. The installers still run after a restore, fetching only what it lacks. A cache step
# that fails to read, write or unpack an object, or rejects one, still passes, and the Job fetches
# from the network. The prefix should be one whose objects expire, since each commit adds a
# checkout object; a Job writes an expired object again. Each Job's verdict.json, and summary.json
# for the run, name every object a Job used, wrote or rejected: its path, its generation and
# sha256, and whether it was pinned, content-checked, unpinned, written or rejected.
#
# What --out holds once the run ends: manifests/<part>.json, each Job's manifest as created;
# jobs/<part>/, its results.tgz and what it holds (statuses, the log of each step, rows.json from
# `--list`, controls-report.json and collect-report.json from Playwright's JSON reporter, the witness
# records under results/, the script it ran, the commits it cloned, script-hashes,
# postgres-preload and, with --cache, cache-objects) beside verdict.json, this driver's reading of
# them; compare/<processes>.txt, compare-controls.ts's output; and summary.json: the commit, the
# base, this driver's and the in-Job script's provenance, each file's provenance under scripts, the
# image and its postgres step, every Job's name and results object, each shard's counts and failing
# and skipped titles and the skips it may not make, the controls' verdicts, the rows of each side
# and process count, each comparison's output and exit status, why a row count or a comparison
# falls short, the grep, the cache, and the start and end times.
#
# Needs: a kubeconfig (--kubeconfig) whose identity may create, read and delete Jobs in the
# namespace (--namespace); kubectl, jq, git that reaches GitHub, gcloud with read access to the
# results bucket, tar, sha256sum, setsid, and bun with this checkout's node_modules for
# compare-controls.ts; the script run unchanged from a checkout of this repository at --commit; the
# image by digest (--image), holding bash, git, curl 8.4.0 or later (an older one lets a body of
# unknown length past --max-filesize), jq, tar, bun, go, PostgreSQL 18 in /usr/lib/postgresql/18
# and /usr/share/postgresql/18 with pg_textsearch's library and extension files (each Job adds the
# preload in a copy of it, as above) and Chromium's libraries, and, with --cache, zstd and a tar
# that runs it, whose pods reach GitHub, the npm registry, Go's module proxy, Playwright's browser
# download and the metadata server of a Google identity that may write the results prefix
# (--results) and read and create objects under --cache; and the deployment's compute class,
# labels and annotations (--node-selector, --label, --annotation); it starts 18 gVisor Jobs by
# default, each up to three hours, and nothing of its own.
#
# Exit statuses:
#
#   0  every control passed and skipped nothing in every Job, every row passed in every Job and
#      none skipped but, on the base side, exactly the report rows its listing holds, every Job kept
#      its witness records, every shard's record is the commit and script this driver named, the
#      shards together ran every row each file lists, and compare-controls.ts exited 0 for each
#      process count. summary.json says whether the run is a check run: one with --grep, or with
#      one side alone, is not, and structural-witness-production.sh refuses both. A check run with
#      --cache uses content-checked checkout objects and pinned bun and Chromium objects alone.
#   1  the Jobs ran and a row, a control or a comparison failed, a control skipped, a row skipped
#      that its Job may not skip or a report row ran on the base side, or a Job's record names
#      another commit or script than this driver's, or a file of its checkout that it ran differs
#      from its blob at the commit. A controls or rows report that ran no test and holds an error
#      is never one: it says the harness did not start, which is a 2 or, where each of its errors
#      is a wait that ran out, a 3.
#   2  the harness could not run: a usage error, a missing input, a checkout whose HEAD is not
#      --commit, this file, compare-controls.ts or scripts/e2e/lib/dispatch-driver.sh not
#      committed there or changed, a manifest the namespace refused, a Job that started no pod, a
#      Job that stopped before its controls or its rows other than at its deadline or its time
#      budget, a Job whose controls or rows wrote no report, or a report that ran no test and holds
#      an error other than a wait that ran out, a Job whose listing of its rows failed, a Job that
#      could not keep its witness records, a base-side Job that listed no rows, a shard that ran
#      other than its share of the rows, a check run's Job whose record names a cache object it
#      used neither content-checked nor at its pin, missing results, or shards that together did
#      not run every row or a comparison without every shard's records, for a cause other than a
#      Job that reached no verdict. Nothing is proved either way.
#   3  a Job reached no verdict: its controls or its rows had not finished by its deadline, one of
#      its steps reached its time budget, or the harness of its controls or rows did not start
#      within its own wait, so their report ran no test and holds no other error. The rows such
#      Jobs did not run, and a comparison their records are missing from, count here too where
#      every other shard ran exactly its share. Nothing is proved either way.
#
# A run with more than one of these exits 1 where anything failed, else 2 where anything could not
# run, else 3; summary.json gives each Job's own verdict and reasons. Read the verdict from the Jobs'
# own statuses and Playwright reports, never from a Job's phase: a Job is Failed whenever its script
# exits nonzero, as it does on a failed row as well as on a broken build, and Complete says only
# that its container exited 0.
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
set -euo pipefail

poll=30                   # how often the wait reads the Jobs' conditions
margin=900                # past a Job's deadline, for its last status to reach the manager
job_ttl=86400             # after it finishes; docs/kubernetes.md allows 86400
work_volume=18Gi          # the emptyDir at /work: both checkouts, both builds, caches, records
ephemeral_storage=20Gi    # the container's disk, which holds that volume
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
memory=12Gi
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
         [--shards-one <n>] [--shards-two <n>] [--sides head,base] [--grep <regex>] [--dry-run]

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
                   generation and only with that sha256; repeatable. A check run reads no other.
  --label          a label on each Job and on its pod template; repeatable.
  --annotation     an annotation on each Job and on its pod template; repeatable.
  --managed-by     spec.managedBy of each Job, as a MultiKueue manager requires.
  --runtime-class  the pods' runtimeClassName (default gvisor).
  --cpu            the container's CPU request (default 4).
  --cpu-limit      its CPU limit (default 8).
  --memory         its memory, request and limit (default 12Gi).
  --deadline       activeDeadlineSeconds of each Job and its pod, over 600 and at most 43200
                   (default 10800); each step's budget ends 600 seconds before it.
  --queue-wait     how long a Job may wait to start, at most 43200 (default 10800).
  --shards-one     Jobs for each side's one-process file (default 3).
  --shards-two     Jobs for each side's two-process file (default 6).
  --sides          head, base or head,base (default head,base).
  --grep           narrows the selected rows of a smoke run, which is no check run.
  --dry-run        render every manifest, validate each with a server-side dry run, create
                   nothing, and exit.

The values of --image, --namespace, --kubeconfig, --results, --node-selector, --cache and of the
labels and annotations are the deployment's own; this public repository carries none of them.

exit statuses: 0 every row, control and comparison passed; 1 the Jobs ran and one failed; 2 the
harness could not run and nothing is proved; 3 a Job reached no verdict before its deadline, a
step's time budget or its harness's wait to start ran out.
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
if [ "$grep_given" -eq 1 ]; then
  [ -n "$grep_rows" ] || structural_witness_refuse "--grep is empty; leave it out to run every selected row"
  [[ ! $grep_rows =~ [[:cntrl:]] ]] || structural_witness_refuse "--grep holds a control character"
fi
# The one pattern each Job hands Playwright's --grep: the check's rows, and, in a smoke run, only
# those that --grep also matches.
job_grep=$check_rows
[ "$grep_given" -eq 0 ] || job_grep="^(?=.*(?:$check_rows))(?=.*(?:$grep_rows))"

# structural_witness_map_add <JSON object> <key> <value>: the object with one more member.
structural_witness_map_add() { jq -c --arg k "$2" --arg v "$3" '. + {($k): $v}' <<< "$1"; }

command -v jq > /dev/null 2>&1 || structural_witness_refuse "no jq on PATH: the manifests, the verdict and summary.json are written with it"

# Each pin names a bun-cache or playwright-chromium object of the cache with the one generation and
# sha256 a Job may read of it, as {generation, sha256}. A checkout object takes none: each Job
# checks its content instead.
cache_pin_shape='^((bun-cache-[0-9a-f]{16}|playwright-chromium-[0-9A-Za-z.+-]+)\.tar\.zst)=([1-9][0-9]*):([0-9a-f]{64})$'
cache_pins_json='{}'
for pin in "${cache_pins[@]}"; do
  [ -n "$cache" ] || structural_witness_refuse "--cache-pin $pin without --cache, which names the cache it pins an object of"
  [[ $pin =~ $cache_pin_shape ]] ||
    structural_witness_refuse "--cache-pin $pin is not <object>=<generation>:<sha256> of a bun-cache-<16 hex>.tar.zst or playwright-chromium-<version>.tar.zst object; a checkout object is checked by its content and takes no pin"
  [ "$(jq -r --arg k "${BASH_REMATCH[1]}" 'has($k)' <<< "$cache_pins_json")" = false ] ||
    structural_witness_refuse "--cache-pin names ${BASH_REMATCH[1]} twice"
  cache_pins_json=$(jq -c --arg k "${BASH_REMATCH[1]}" --arg g "${BASH_REMATCH[3]}" --arg s "${BASH_REMATCH[4]}" \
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

for tool in kubectl git gcloud bun tar sha256sum setsid; do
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
[ -f "$repo_root/$compare_script" ] || structural_witness_refuse "this checkout has no $compare_script, which compares the two sides' controls"
compare_blob=$(git -C "$repo_root" rev-parse --verify --quiet "$commit:$compare_script") ||
  structural_witness_refuse "$compare_script is not committed at $commit, so no commit holds the comparison this driver runs"
compare_hash=$(git -C "$repo_root" hash-object -- "$repo_root/$compare_script")
[ "$compare_hash" = "$compare_blob" ] ||
  structural_witness_refuse "$repo_root/$compare_script hashes to $compare_hash, not to its blob $compare_blob at $commit: run it unchanged from the commit"

# The library each Job's script begins with, for the drivers' one isolation of homes, caches and
# inherited settings (dispatch_driver_isolate_work), which must hold before the Job's first step and
# so before its checkout holds the library: it is held to its blob at the commit on the same terms.
job_library=scripts/e2e/lib/dispatch-driver.sh
job_library_blob=$(git -C "$repo_root" rev-parse --verify --quiet "$commit:$job_library") ||
  structural_witness_refuse "$job_library is not committed at $commit, so no commit holds the library each Job's script begins with"
job_library_hash=$(git -C "$repo_root" hash-object -- "$repo_root/$job_library")
[ "$job_library_hash" = "$job_library_blob" ] ||
  structural_witness_refuse "$repo_root/$job_library hashes to $job_library_hash, not to its blob $job_library_blob at $commit: run it unchanged from the commit"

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

work=$(mktemp -d "${TMPDIR:-/tmp}/structural-witness-job.XXXXXX")
# Outside the checkout on purpose, as --out is.
run_id=""
created_any=0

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
  rm -rf -- "$work"
  echo "structural-witness-job: exit $status"
  exit "$status"
}
trap structural_witness_cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# compare-controls.ts with no arguments loads every module it imports and then prints its usage
# and exits 2, so a checkout that cannot run it (no `bun install`) is refused before any Job starts.
compare_rc=0
(cd "$repo_root" && bun "$compare_script") > "$work/compare-usage" 2>&1 || compare_rc=$?
if [ "$compare_rc" -ne 2 ] || ! grep -q '^usage: bun e2e/witness/compare-controls.ts' "$work/compare-usage"; then
  cat "$work/compare-usage" >&2
  structural_witness_refuse "bun $compare_script does not load in $repo_root (exit $compare_rc); run bun install there first"
fi

# ---------------------------------------------------------------------------------------------
# The in-Job script. Each Job's command writes this text to /work/job.sh and runs it, after the text
# of the library that holds the drivers' shared isolation (job_library below); the text is this
# file's own bytes, so the blob above pins it too.
# ---------------------------------------------------------------------------------------------
IFS= read -r -d '' job_script << 'IN_JOB_SCRIPT' || true
# shellcheck shell=bash disable=SC2317 # the EXIT trap runs structural_witness_finish, and structural_witness_step runs the functions it names
# The script each Job of scripts/e2e/structural-witness-job.sh runs, written into the Job's command
# by that driver, whose header says what the run proves, after the text of
# scripts/e2e/lib/dispatch-driver.sh. It clones the commit, builds it and, on the base side, the
# merge base's server and dashboard, lists the rows of its witness file, records the hash of each
# file of its checkout that it runs, runs the observer and store-gate controls, then its shard of
# the rows, and uploads its statuses, logs, Playwright reports and witness records to the results
# object the driver names, after every step.
set -uo pipefail
: "${SWJ_REPOSITORY_URL:?}" "${SWJ_COMMIT:?}" "${SWJ_BASE:?}" "${SWJ_SIDE:?}" "${SWJ_PROCESSES:?}"
: "${SWJ_SHARD:?}" "${SWJ_SHARDS:?}" "${SWJ_GREP?}" "${SWJ_BUCKET:?}" "${SWJ_OBJECT:?}" "${SWJ_DEADLINE:?}"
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
# With them, a TERM that meets a stalled upload still leaves the trap's stop and final checkpoint
# inside the pod's 30 seconds of grace: 20 s, then at most 5 s of stop, then one ordinary upload.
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
structural_witness_upload() { # structural_witness_upload <file>: the file as the results object, with the pod's own Google identity
  structural_witness_storage_curl -fsS --max-time 20 -X POST -H 'Content-Type: application/octet-stream' --data-binary @"$1" \
    "https://storage.googleapis.com/upload/storage/v1/b/$SWJ_BUCKET/o?uploadType=media&name=$(structural_witness_storage_name "$SWJ_OBJECT")" > /dev/null
}
# tar exits 1 when a file grew while it read it, as a running step's log does; the archive is
# still whole, and that log is taken whole by a later checkpoint.
structural_witness_checkpoint() {
  local rc=0
  tar -C "$OUT" --warning=no-file-changed -czf "$W/results.tgz" . || rc=$?
  [ "$rc" -le 1 ] && structural_witness_upload "$W/results.tgz"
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
structural_witness_stop() { # structural_witness_stop: TERM to the running step's process group, then KILL 5 seconds later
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
  structural_witness_checkpoint || { echo 'the results upload failed' >&2; rc=97; }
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
# step as <name> and ends the script.
structural_witness_wait() {
  local name=$1 every=0 last=$SECONDS rc=0
  shift
  if [ $# -gt 0 ]; then
    every=$1
    shift
  fi
  while kill -0 "$running" 2> /dev/null; do
    [ "$SECONDS" -lt "$BUDGET_END" ] || structural_witness_over_budget "$name"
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
structural_witness_clone_at() { # structural_witness_clone_at <dir> <commit> <record>: that commit alone, its blobs read at checkout
  git init -q "$1" &&
    git -C "$1" remote add origin "$SWJ_REPOSITORY_URL" &&
    git -C "$1" fetch -q --filter=blob:none --depth 1 origin "$2" &&
    git -C "$1" -c advice.detachedHead=false checkout -q FETCH_HEAD &&
    git -C "$1" rev-parse HEAD > "$OUT/$3" &&
    [ "$(cat "$OUT/$3")" = "$2" ]
}
# structural_witness_checkout <dir> <commit> <record>: where the cache restored the commit's
# checkout into <dir>, that checkout with origin named, and no fetch; else structural_witness_clone_at.
structural_witness_checkout() {
  local start=$SECONDS
  if [ -d "$1/.git" ]; then
    git -C "$1" remote add origin "$SWJ_REPOSITORY_URL" &&
      git -C "$1" rev-parse HEAD > "$OUT/$3" &&
      [ "$(cat "$OUT/$3")" = "$2" ] &&
      echo "$2 is the checkout the cache restored: nothing fetched from origin"
  else
    structural_witness_clone_at "$@" && echo "fetched and checked out $2 from origin in $((SECONDS - start)) s"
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
BUILDER=packages/envoy/scripts/build-dispatch-build.sh
structural_witness_base_build() {
  (cd "$SRC" && "$BUILDER" --commit "$SWJ_BASE" --out "$BASE_BUILD") &&
    cp "$BASE_BUILD/COMMIT" "$OUT/base-build-commit"
}
# The commit's own server, built as e2e/run-server.sh builds it when the harness starts (`go build
# ./cmd/dispatch` from packages/envoy), so that the build and the Go modules it downloads take a step
# with a time budget, not the harness's wait for the server's port.
structural_witness_head_build() {
  mkdir -p "$HEAD_BUILD" && (cd "$SRC/packages/envoy" && go build -o "$HEAD_BUILD/envoy-dispatch" ./cmd/dispatch)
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

# The cache the header's "The cache" sets out. Each object is written only where absent
# (ifGenerationMatch=0), so Jobs that race write it once and the others' 412 is no failure. A read
# or write that fails, or an object rejected, leaves the Job to fetch from the network as it does
# with no cache; and the installers still run after a restore, so they fetch only what a restore
# left out, and the root package's postinstall still writes the files it generates. The transfers
# end where they stall, so none reaches the step's budget. cache-objects names each object the Job
# used, wrote or rejected, by generation and by the sha256 of the bytes it read or wrote, since a
# result depends on them and every build account can replace them.
CACHE=$W/cache
# The largest objects of these checks hold 415 MB compressed and 1.6 GB unpacked. An object over
# CACHE_MAX_OBJECT bytes, or whose tar stream is over CACHE_MAX_UNPACKED bytes, is rejected before
# it is unpacked. The stream does not bound what a checkout object costs once it is unpacked: a
# hard link names a file again, and a sparse member makes a file of any size, each in a few hundred
# bytes of it, and git inflates an object to a thousand times its stored size or more; so
# structural_witness_verify_checkout bounds those as well.
CACHE_MAX_OBJECT=$((2 * 1024 * 1024 * 1024))
CACHE_MAX_UNPACKED=$((6 * 1024 * 1024 * 1024))
# git fsck of a checkout object takes 3 to 6 s in a Job; each git command that reads a checkout
# object's objects before they are checked ends at this bound, so an object crafted to be slow to
# read holds its step no longer.
CACHE_CHECK_SECONDS=300
# What a Job builds after it used an unpinned object may hold that object's bytes, so from then on
# the Job writes no object.
CACHE_UNPINNED_USED=$CACHE/unpinned-used
structural_witness_cache_curl() { # structural_witness_cache_curl <curl argument...>: structural_witness_storage_curl with the cache's limits, printing the HTTP status
  structural_witness_storage_curl -sS --max-time 1800 --speed-limit 1000000 --speed-time 60 -w '%{http_code}' "$@"
}
structural_witness_cache_exists() { # structural_witness_cache_exists <name>: 0 where the object exists, 1 where it does not, 2 where the read failed
  local code
  code=$(structural_witness_cache_curl -o /dev/null \
    "https://storage.googleapis.com/storage/v1/b/$SWJ_CACHE_BUCKET/o/$(structural_witness_storage_name "$SWJ_CACHE_PREFIX/$1")") || return 2
  case "$code" in
    200) return 0 ;;
    404) return 1 ;;
    *) return 2 ;;
  esac
}
structural_witness_cache_get() { # structural_witness_cache_get <name> <file> [<generation>]: 0 with the object, at that generation where one is given, in <file> and its generation in <file>.generation, 1 where it is absent, 2 where the read failed, 3 where it is over CACHE_MAX_OBJECT bytes
  local code rc=0
  code=$(structural_witness_cache_curl --max-filesize "$CACHE_MAX_OBJECT" -D "$2.headers" -o "$2" \
    "https://storage.googleapis.com/storage/v1/b/$SWJ_CACHE_BUCKET/o/$(structural_witness_storage_name "$SWJ_CACHE_PREFIX/$1")?alt=media${3:+&generation=$3}") || rc=$?
  if [ "$rc" -ne 0 ]; then
    rm -f -- "$2"
    # 63 is curl's exit for a body over --max-filesize.
    [ "$rc" -ne 63 ] || return 3
    return 2
  fi
  case "$code" in
    200) tr -d '\r' < "$2.headers" | awk -F ': ' 'tolower($1) == "x-goog-generation" { print $2 }' > "$2.generation" &&
      [ -s "$2.generation" ] || return 2 ;;
    404) rm -f -- "$2"; return 1 ;;
    *) echo "reading $1 answered $code" >&2; rm -f -- "$2"; return 2 ;;
  esac
}
structural_witness_cache_put() { # structural_witness_cache_put <name> <file>: 0 with its generation in <file>.generation where this Job wrote it, 1 where it was there already, 2 where the write failed
  local code
  code=$(structural_witness_cache_curl -o "$2.put" -X POST -H 'Content-Type: application/octet-stream' -T "$2" \
    "https://storage.googleapis.com/upload/storage/v1/b/$SWJ_CACHE_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$(structural_witness_storage_name "$SWJ_CACHE_PREFIX/$1")") || return 2
  case "$code" in
    200) jq -er .generation "$2.put" > "$2.generation" || return 2 ;;
    412) return 1 ;;
    *) echo "writing $1 answered $code: $(head -c 300 "$2.put")" >&2; return 2 ;;
  esac
}
structural_witness_cache_record() { # structural_witness_cache_record <use> <name> <file> [<reason>]: its line in cache-objects, with - for a generation or sha256 the Job did not get
  local generation=- sha256=-
  [ ! -s "$3.generation" ] || generation=$(cat "$3.generation")
  [ ! -f "$3" ] || sha256=$(sha256sum "$3" | cut -d ' ' -f 1)
  printf '%s %s %s %s%s\n' "$1" "$SWJ_CACHE_PREFIX/$2" "$generation" "$sha256" "${4:+ $4}" >> "$OUT/cache-objects"
}
structural_witness_cache_pin_of() { # structural_witness_cache_pin_of <name>: the <generation>:<sha256> --cache-pin gives the object, or status 1 where it gives none
  local pin pins
  read -r -a pins <<< "$SWJ_CACHE_PINS"
  for pin in "${pins[@]}"; do
    [ "${pin%%=*}" != "$1" ] || { printf '%s\n' "${pin#*=}"; return 0; }
  done
  return 1
}
# structural_witness_cache_restore <name> <directory> <absent marker> <commit> [tar argument...]:
# the object unpacked into a directory of its own, then moved into <directory>, whose entries stay
# where both hold one. A checkout object, whose <commit> is given, is used once
# structural_witness_verify_checkout has made the commit's checkout from it, and is recorded as
# content-checked. A dependency, whose <commit> is empty, is read at its pin's generation alone and
# must have its sha256 where --cache-pin names it, and is recorded as pinned; an unpinned one is
# read only where SWJ_CACHE_READ_UNPINNED is 1, and is recorded as unpinned. An object over
# CACHE_MAX_OBJECT bytes, or whose tar stream is over CACHE_MAX_UNPACKED bytes, is rejected, as is
# any object read and not restored. Wherever no object is restored the marker is made, so the step
# after the fetch writes the object if it is absent.
structural_witness_cache_restore() {
  local name=$1 dir=$2 marker=$3 commit=$4 archive=$CACHE/$1 unpack=$CACHE/unpack rc=0 start=$SECONDS
  local use=unpinned pin="" generation="" sha256="" reason="" unpacked step entry
  shift 4
  if [ -n "$commit" ]; then
    use=content-checked
  elif pin=$(structural_witness_cache_pin_of "$name"); then
    use=pinned generation=${pin%%:*} sha256=${pin#*:}
    echo "$name is pinned at generation $generation, sha256 $sha256"
  elif [ "$SWJ_CACHE_READ_UNPINNED" != 1 ]; then
    echo "$name is not read: a check run reads it only where --cache-pin pins it, so the Job fetches from the network"
    : > "$marker"
    return 0
  fi
  structural_witness_cache_get "$name" "$archive" "$generation" || rc=$?
  case "$rc" in
    0)
      echo "read $name, generation $(cat "$archive.generation"), $(du -m "$archive" | cut -f 1) MiB, in $((SECONDS - start)) s"
      rm -rf -- "$unpack" "$unpack".*
      step=$SECONDS
      if [ -n "$generation" ] && [ "$(cat "$archive.generation")" != "$generation" ]; then
        reason="its generation $(cat "$archive.generation") is not the pinned $generation"
      elif [ -n "$sha256" ] && [ "$(sha256sum "$archive" | cut -d ' ' -f 1)" != "$sha256" ]; then
        reason="its sha256 is not the pinned $sha256"
      else
        unpacked=$(zstd -dc -- "$archive" 2> /dev/null | head -c "$((CACHE_MAX_UNPACKED + 1))" | wc -c || true)
        if [ "$unpacked" -gt "$CACHE_MAX_UNPACKED" ]; then
          reason="it unpacks to over $CACHE_MAX_UNPACKED bytes"
        elif ! { mkdir -p "$unpack" "$dir" && tar -C "$unpack" --zstd -xf "$archive" "$@"; }; then
          reason="it does not unpack"
        else
          echo "unpacked $name, $unpacked bytes, in $((SECONDS - step)) s"
          [ -z "$commit" ] || structural_witness_verify_checkout "$unpack" "$commit" || reason="it fails its check"
        fi
      fi
      if [ -z "$reason" ]; then
        while IFS= read -r -d '' entry; do
          [ -e "$dir/${entry##*/}" ] || mv -- "$entry" "$dir/"
        done < <(find "$unpack" -mindepth 1 -maxdepth 1 -print0)
        structural_witness_cache_record "$use" "$name" "$archive"
        [ "$use" != unpinned ] || : > "$CACHE_UNPINNED_USED"
        echo "restored $name into $dir in $((SECONDS - start)) s"
      else
        structural_witness_cache_record rejected "$name" "$archive" "$reason"
        echo "$name is rejected, since $reason: fetching from the network, and the object stays as it is"
        : > "$marker"
      fi
      rm -rf -- "$unpack" "$unpack".*
      ;;
    1)
      if [ -n "$generation" ]; then
        structural_witness_cache_record rejected "$name" "$archive" "the pinned generation $generation is absent"
        echo "$name has no generation $generation: fetching from the network"
      else
        echo "$name is absent: fetching from the network, and a step after the fetch writes it"
      fi
      : > "$marker"
      ;;
    3)
      structural_witness_cache_record rejected "$name" "$archive" "it is over $CACHE_MAX_OBJECT bytes"
      echo "$name is rejected, since it is over $CACHE_MAX_OBJECT bytes: fetching from the network, and the object stays as it is"
      : > "$marker"
      ;;
    *)
      [ -z "$generation" ] || structural_witness_cache_record rejected "$name" "$archive" "reading the pinned generation $generation failed"
      echo "reading $name failed after $((SECONDS - start)) s: fetching from the network"
      ;;
  esac
  rm -f -- "$archive" "$archive".*
  return 0
}
# structural_witness_cache_save <name> <directory> <top>: the directory packed under <top>/, its
# bare contents where <top> is ., and written as the object where it is still absent and this Job
# has used no unpinned object.
structural_witness_cache_save() {
  local name=$1 dir=$2 top=$3 archive=$CACHE/$1 rc=0 start=$SECONDS
  if [ -f "$CACHE_UNPINNED_USED" ]; then
    echo "$name is not written: this Job used an unpinned cache object, and what it built since may hold that object's bytes"
    return 0
  fi
  if structural_witness_cache_exists "$name"; then
    echo "$name is there already, so this Job does not write it"
    return 0
  fi
  # Only member names change: a symbolic link keeps the target it names.
  if ! tar -C "$dir" --transform "flags=rh;s,^\\.,$top," --zstd -cf "$archive" .; then
    echo "packing $name failed, so it is not written"
    rm -f -- "$archive"
    return 0
  fi
  echo "packed $name, $(du -m "$archive" | cut -f 1) MiB, in $((SECONDS - start)) s"
  start=$SECONDS
  structural_witness_cache_put "$name" "$archive" || rc=$?
  case "$rc" in
    0)
      structural_witness_cache_record written "$name" "$archive"
      echo "wrote $name, generation $(cat "$archive.generation"), in $((SECONDS - start)) s"
      ;;
    1) echo "another Job wrote $name first" ;;
    *) echo "writing $name failed after $((SECONDS - start)) s" ;;
  esac
  rm -f -- "$archive" "$archive".*
  return 0
}
# structural_witness_verify_checkout <dir> <commit>: 0 where <dir>, which holds the .git/objects of
# a checkout object, then holds <commit>'s checkout made from them alone. A real object store holds
# files and directories alone, each file of one link, so anything else is a rejected object: a
# symbolic link could lead the check into the objects of another checkout of this Job, a FIFO named
# like a loose object holds git fsck at its open, and a file of many links is one file a copy writes
# out once for each. The files' apparent size, which counts a sparse file whole, and the size their
# objects inflate to are each held to CACHE_MAX_UNPACKED, and each git command that reads those
# objects before git fsck has checked them ends at CACHE_CHECK_SECONDS. A fresh repository takes
# hard links to the packs and loose objects and nothing else, so no byte of them is written again,
# names the commit as HEAD and as its one shallow commit, and checks out the commit's tree once git
# fsck has checked every object against its hash and found that tree whole; git fsck failing is a
# rejected object. The object's index, files, config, hooks and refs are never unpacked: any of them
# could carry other bytes than the commit's past a check of HEAD, or run a command.
structural_witness_verify_checkout() {
  local dir=$1 commit=$2 fresh=$1.verified step=$SECONDS entry size rc=0
  entry=$(find "$dir" ! -type f ! -type d -print -quit) || { echo "the object's files cannot all be read"; return 1; }
  [ -z "$entry" ] || { echo "the object holds an entry that is neither a file nor a directory: $entry"; return 1; }
  entry=$(find "$dir" -type f -links +1 -print -quit) || { echo "the object's files cannot all be read"; return 1; }
  [ -z "$entry" ] || { echo "the object holds a file of more than one link: $entry"; return 1; }
  size=$(du -s --apparent-size --block-size=1 -- "$dir" | cut -f 1) || { echo "the object's files cannot all be read"; return 1; }
  [ "$size" -le "$CACHE_MAX_UNPACKED" ] || { echo "the object's files hold $size bytes, over $CACHE_MAX_UNPACKED"; return 1; }
  git init -q "$fresh" &&
    { [ ! -d "$dir/.git/objects/pack" ] ||
      find "$dir/.git/objects/pack" -maxdepth 1 -type f \( -name '*.pack' -o -name '*.idx' \) -exec cp -l -t "$fresh/.git/objects/pack/" -- {} +; } &&
    find "$dir/.git/objects" -mindepth 1 -maxdepth 1 -type d -name '[0-9a-f][0-9a-f]' -exec cp -R -l -t "$fresh/.git/objects/" -- {} + ||
    { echo "the object's objects could not be linked into a fresh repository"; return 1; }
  # --foreground keeps git in the step's process group, which the step's time budget stops.
  size=$(timeout --foreground "$CACHE_CHECK_SECONDS" git -C "$fresh" cat-file --batch-all-objects --batch-check='%(objectsize)' |
    awk '{ size += $1 } END { printf "%.0f\n", size }') || { echo "listing the object's objects failed, or did not end within $CACHE_CHECK_SECONDS s"; return 1; }
  [ "$size" -le "$CACHE_MAX_UNPACKED" ] || { echo "the object's objects inflate to $size bytes, over $CACHE_MAX_UNPACKED"; return 1; }
  printf '%s\n' "$commit" > "$fresh/.git/shallow" &&
    git -C "$fresh" update-ref --no-deref HEAD "$commit" || { echo "the object holds no commit $commit"; return 1; }
  timeout --foreground "$CACHE_CHECK_SECONDS" git -C "$fresh" fsck --full --strict --no-dangling --no-progress > "$fresh.fsck" 2>&1 || rc=$?
  if [ "$rc" -eq 124 ]; then
    echo "git fsck --full --strict did not end within $CACHE_CHECK_SECONDS s"
    return 1
  elif [ "$rc" -ne 0 ]; then
    head -n 20 "$fresh.fsck"
    echo "git fsck --full --strict failed after $((SECONDS - step)) s"
    return 1
  fi
  echo "git fsck --full --strict passed in $((SECONDS - step)) s"
  step=$SECONDS
  git -C "$fresh" read-tree --reset -u HEAD || { echo "checking out the tree of $commit failed"; return 1; }
  echo "checked out the tree of $commit from the checked objects in $((SECONDS - step)) s"
  rm -rf -- "$dir" && mv -- "$fresh" "$dir"
}
structural_witness_cache_checkout() { # structural_witness_cache_checkout <marker> <dir> <commit>
  structural_witness_cache_restore "legion-$3.tar.zst" "$2" "$1" "$3" --strip-components=1 repo/.git/objects
}
structural_witness_cache_save_checkout() { structural_witness_cache_save "legion-$2.tar.zst" "$1" repo; }
structural_witness_bun_cache_name() { # structural_witness_bun_cache_name <dir>: the bun cache object for the bun.lock in <dir>
  local sum
  sum=$(sha256sum "$1/bun.lock") || return 1
  printf 'bun-cache-%s.tar.zst' "${sum:0:16}"
}
structural_witness_cache_bun() { # structural_witness_cache_bun <marker> <dir>: the bun cache for the bun.lock in <dir>, into BUN_INSTALL_CACHE_DIR
  local name
  name=$(structural_witness_bun_cache_name "$2") || { echo "$2/bun.lock cannot be read, so no bun cache is restored"; return 0; }
  structural_witness_cache_restore "$name" "$BUN_INSTALL_CACHE_DIR" "$1" "" --strip-components=1
}
structural_witness_cache_save_bun() {
  local name
  name=$(structural_witness_bun_cache_name "$1") || return 0
  structural_witness_cache_save "$name" "$BUN_INSTALL_CACHE_DIR" bun-cache
}
# structural_witness_browsers_name: the browsers' object, named by the one playwright-core version
# bun.lock pins, which fixes the browser builds `playwright install` fetches.
structural_witness_browsers_name() {
  local pins
  pins=$(grep -o '"playwright-core@[^"]*"' "$SRC/bun.lock" | sort -u) || return 1
  [ "$(printf '%s\n' "$pins" | wc -l)" = 1 ] || return 1
  pins=${pins#\"playwright-core@}
  printf 'playwright-chromium-%s.tar.zst' "${pins%\"}"
}
structural_witness_cache_browsers() { # structural_witness_cache_browsers <marker>
  local name
  name=$(structural_witness_browsers_name) || { echo "bun.lock pins no one playwright-core version, so the browsers are not restored"; return 0; }
  structural_witness_cache_restore "$name" "$PLAYWRIGHT_BROWSERS_PATH" "$1" ""
}
structural_witness_cache_save_browsers() {
  local name
  name=$(structural_witness_browsers_name) || return 0
  structural_witness_cache_save "$name" "$PLAYWRIGHT_BROWSERS_PATH" .
}
# structural_witness_cache_step <label> <restore command...>: with --cache, the step cache-<label>,
# which gives the restore its marker, $CACHE/<label>.absent, as its first argument.
structural_witness_cache_step() {
  local label=$1
  shift
  [ -z "$SWJ_CACHE_BUCKET" ] || structural_witness_step "cache-$label" "$1" "$CACHE/$label.absent" "${@:2}"
}
# structural_witness_cache_save_step <label> <save command...>: the step cache-<label>-save, where
# cache-<label> made its marker.
structural_witness_cache_save_step() {
  local label=$1
  shift
  [ ! -f "$CACHE/$label.absent" ] || structural_witness_step "cache-$label-save" "$@"
}

[ -z "$SWJ_CACHE_BUCKET" ] || mkdir -p "$CACHE"
structural_witness_step postgres structural_witness_postgres || exit 2
structural_witness_cache_step checkout structural_witness_cache_checkout "$SRC" "$SWJ_COMMIT"
structural_witness_step checkout structural_witness_checkout "$SRC" "$SWJ_COMMIT" cloned-commit || exit 2
structural_witness_cache_save_step checkout structural_witness_cache_save_checkout "$SRC" "$SWJ_COMMIT"
cd "$SRC" || exit 2
structural_witness_cache_step bun structural_witness_cache_bun "$SRC"
structural_witness_step install bun install --frozen-lockfile || exit 2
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
  structural_witness_step base-build structural_witness_base_build || exit 2
  structural_witness_cache_save_step base-bun structural_witness_cache_save_bun "$BASE_SRC"
else
  structural_witness_step head-build structural_witness_head_build || exit 2
fi
structural_witness_cache_step browsers structural_witness_cache_browsers
structural_witness_step browsers bunx playwright install chromium || exit 2
structural_witness_cache_save_step browsers structural_witness_cache_save_browsers
structural_witness_step playwright-version bunx playwright --version || exit 2

# The README's environment for each side and process count.
count=one
spec=e2e/concurrent-witness.e2e.ts
side_env=(DISPATCH_E2E_WITNESS=1)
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

# After every build and before the first `playwright test`, so each hash is of the bytes that run.
job_files=(packages/dispatch/e2e/playwright.config.ts packages/dispatch/e2e/run-server.sh "packages/dispatch/$spec")
[ "$SWJ_SIDE" != base ] || job_files+=("$BUILDER")
structural_witness_step script-hashes structural_witness_hash_files "${job_files[@]}" || exit 2

# Every row of the file under this environment, unsharded, which the driver sums the shards against.
structural_witness_step rows env "${side_env[@]}" PLAYWRIGHT_JSON_OUTPUT_NAME="$OUT/rows.json" bunx playwright test \
  --config e2e/playwright.config.ts --project=chromium --list --reporter=json "$spec" "${grep_args[@]}"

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
  --config e2e/playwright.config.ts --project=chromium --workers=1 --max-failures=0 --reporter=list,json \
  --fully-parallel --shard "$SWJ_SHARD/$SWJ_SHARDS" --output="$collected" "$spec" "${grep_args[@]}"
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
IN_JOB_SCRIPT

# The Job's command: the launcher writes the text it is handed to /work/job.sh and runs that file,
# which hashes itself into its results.
# shellcheck disable=SC2016 # $1 is the launcher's argument, expanded in the Job
launcher='set -eu
mkdir -p /work
printf "%s" "$1" > /work/job.sh
exec /bin/bash /work/job.sh'
job_script=$(cat -- "$repo_root/$job_library")$'\n'$job_script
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
declare -A part_shards=()
for side in head base; do
  if [ "$side" = head ] && [ "$run_head" -eq 0 ]; then continue; fi
  if [ "$side" = base ] && [ "$run_base" -eq 0 ]; then continue; fi
  for processes in 1 2; do
    shards=$shards_one
    [ "$processes" = 1 ] || shards=$shards_two
    for ((shard = 1; shard <= shards; shard++)); do
      parts+=("$side-$processes-$shard")
      part_shards["$side-$processes-$shard"]=$shards
    done
  done
done

# structural_witness_render_manifest <part> <file>: the Job of one shard, as JSON. Every field is
# one of the rules of docs/kubernetes.md, "Running a workload in the cluster from a role", or one
# the namespace's admission requires.
structural_witness_render_manifest() {
  local part=$1 side processes shard
  IFS=- read -r side processes shard <<< "$part"
  jq -n \
    --arg generate_name "$prefix$part-" --arg namespace "$namespace" \
    --argjson labels "$labels_json" --argjson annotations "$annotations_json" \
    --arg run_key "$run_label_key" --arg run "$run_id" --arg part_key "$part_label_key" --arg part "$part" \
    --arg managed_by "$managed_by" --argjson deadline "$deadline" --argjson ttl "$job_ttl" \
    --arg runtime_class "$runtime_class" --argjson node_selector "$selector_json" --arg image "$image" \
    --arg cpu "$cpu" --arg cpu_limit "$cpu_limit" --arg memory "$memory" \
    --arg storage "$ephemeral_storage" --arg volume "$work_volume" \
    --arg launcher "$launcher" --arg script "$job_script" \
    --arg repository_url "$repository_url" --arg commit "$commit" --arg base "$base" \
    --arg side "$side" --arg processes "$processes" --arg shard "$shard" --arg shards "${part_shards[$part]}" \
    --arg grep "$job_grep" --arg bucket "$bucket" --arg object "$results_prefix/$run_id/$part/results.tgz" \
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
                  {name: "SWJ_DEADLINE", value: ($deadline | tostring)}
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
# Every build account can replace a cache object, so a check run reads a bun or Chromium object
# only where --cache-pin names its generation and sha256; each Job checks every checkout object's
# content, in any run.
cache_read_unpinned=0
[ "$check_run" = true ] || cache_read_unpinned=1

echo "== structural-witness-job"
echo "driver:        $repository $driver_path at $driver_commit (blob $driver_blob, the file that runs hashes to $driver_hash)"
echo "in-Job script: sha256 $job_script_sha256 ($job_library, then the heredoc IN_JOB_SCRIPT of the driver)"
echo "library:       $job_library (blob $job_library_blob, the file that runs hashes to $job_library_hash)"
echo "comparison:    $compare_script (blob $compare_blob, the file that runs hashes to $compare_hash)"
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
    echo "cache reads:   checkout objects once their content is checked, pinned objects, and unpinned ones, since this is no check run"
  else
    echo "cache reads:   checkout objects once their content is checked, and pinned objects alone, since this is a check run"
  fi
fi
echo "resources:     $cpu CPU requested, $cpu_limit CPU limit, $memory memory, deadline $deadline s, queue wait $queue_wait s"
echo "jobs:          ${#parts[@]}: ${parts[*]}"
echo "rows:          $check_rows"
echo "grep:          ${grep_rows:-none}"
echo "check run:     $check_run${not_check_run[*]:+ (${not_check_run[*]})}"

manifests=$work/manifests
mkdir -p "$manifests"
for part in "${parts[@]}"; do
  structural_witness_render_manifest "$part" "$manifests/$part.json"
done

if [ "$dry_run" -eq 1 ]; then
  echo
  echo "== the manifest of ${parts[0]}, rendered and not created; the others differ in SWJ_SIDE, SWJ_PROCESSES, SWJ_SHARD, SWJ_SHARDS, SWJ_OBJECT and the part label"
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

# Each Job's conditions as the API server behind --kubeconfig reports them. A Job queued by Kueue
# has not started; one that has started gets its deadline, from its start, plus the margin.
echo
echo "== waiting for every Job to end (each starts within $queue_wait s and ends within $deadline s and $margin s more)"
pending=${#parts[@]}
noted=$(date +%s)
while [ "$pending" -gt 0 ]; do
  declare -A job_rows=()
  listing_read=0
  if listing=$(structural_witness_kc get jobs -l "$run_selector" -o json 2> "$work/get.err" |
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
# The results, each Job's own upload.
# ---------------------------------------------------------------------------------------------
echo
echo "== downloading the results to $out/jobs"
for part in "${parts[@]}"; do
  dir=$out/jobs/$part
  mkdir -p "$dir"
  object="gs://$bucket/$results_prefix/$run_id/$part/results.tgz"
  if gcloud storage cp "$object" "$dir/results.tgz" > "$dir/download.log" 2>&1; then
    tar -xzf "$dir/results.tgz" -C "$dir" || echo "  $part: the results could not be unpacked"
    echo "  $part: $object"
  else
    rm -f -- "$dir/results.tgz"
    echo "  $part: no results at $object"
  fi
done

# structural_witness_report_of <file>: a Playwright JSON report's counts, errors and failing and
# skipped titles, or null.
# shellcheck disable=SC2016 # $path and $specs are jq's own variables
specs_filter='def specs($path):
    ((.specs // [])[] | {title: (($path + [.title]) | map(select(. != "")) | join(" › ")),
      statuses: [.tests[]?.status], expected: [.tests[]?.expectedStatus]}),
    ((.suites // [])[] | specs($path + [.title]));
  def titles: [(.suites // [])[] | specs([.title])];'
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
rows_filter="$specs_filter"' try ([titles[].expected[]] | length) catch 0'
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
# structural_witness_cache_strays_of <record> <pins>: the objects of a cache record that a check run
# may not use, comma-separated: each read unpinned, or read pinned at other than its pin.
# shellcheck disable=SC2016 # $pins is jq's own variable
cache_strays_filter='[.[] | select(.use == "unpinned"
  or (.use == "pinned" and $pins[.object | sub("^.*/"; "")] != {generation, sha256})) | .object] | join(", ")'
structural_witness_cache_strays_of() { jq -r --argjson pins "$2" "$cache_strays_filter" <<< "$1"; }
# structural_witness_shared_of <report> <listing>: "<shared> <ran>": how many of the listing's tests
# Playwright's shard split shares out, and how many of those the report ran. The split counts the
# tests the listing does not skip at load, or every test where it skips them all; a row that skips
# itself as it runs, as the base side's report rows do, still counts.
# shellcheck disable=SC2016 # $listing, $report, $l, $r, $tests, $static and $skipped are jq's own variables
shared_filter="$specs_filter"'
  ($listing[0] | titles) as $l
  | ([$l[].expected[]] | length) as $tests
  | [$l[] | select(.expected | index("skipped")) | .title] as $static
  | ([$l[].expected[] | select(. == "skipped")] | length) as $skipped
  | ($report[0] | titles) as $r
  | if $skipped == $tests then "\($tests) \([$r[].expected[]] | length)"
    else "\($tests - $skipped) \([$r[] | select(.title | IN($static[]) | not) | .expected[]] | length)" end'
structural_witness_shared_of() {
  jq -nr --slurpfile report "$1" --slurpfile listing "$2" "$shared_filter"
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
declare -A collected_part=() listed_part=() ran_part=() late_part=() shared_part=()

# structural_witness_judge_part <part>: verdict.json of one Job, from its own results.
structural_witness_judge_part() {
  local part=$1 dir=$out/jobs/$1 side processes shard state late=0 cannot=0 fail=0 reasons=()
  local cloned base_cloned base_built ran_sha postgres_preload controls controls_records collect collect_records
  local controls_report collect_report rows ran verdict path hashed ran_hash scripts='[]' skip_faults='[]' listing
  local budget_step budget_reason listed_status shared unstarted
  IFS=- read -r side processes shard <<< "$part"
  state=${part_outcome[$part]}
  case "$state" in
    no-start) cannot=1; reasons+=("the Job did not start inside --queue-wait ($queue_wait s)") ;;
    gone) cannot=1; reasons+=("the Job was gone from the namespace before it ended") ;;
  esac
  controls_report=$(structural_witness_report_of "$dir/controls-report.json")
  collect_report=$(structural_witness_report_of "$dir/collect-report.json")
  rows=$(structural_witness_rows_of "$dir/rows.json")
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
    # A failed listing leaves no row count to hold the shards to, whether or not the Job reached
    # its budget later.
    listed_status=$(structural_witness_status_of "$dir" rows)
    if [[ $listed_status =~ ^[0-9]+$ ]] && [ "$listed_status" != 0 ]; then
      cannot=1
      reasons+=("the listing failed (rows=$listed_status)")
    fi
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
      structural_witness_judge_unstarted controls "$controls_report" "$unstarted"
    elif [ "$controls" != 0 ] || [ "$(structural_witness_clean_of "$controls_report")" != 1 ] ||
      [ "$(jq -r '.skipped' <<< "$controls_report")" != 0 ]; then
      fail=1
      reasons+=("a control failed or skipped (controls=$controls), so the Job collected no witness")
    elif [ "$controls_records" = timeout ]; then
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
      if [ "$collect" != 0 ] || [ "$(structural_witness_clean_of "$collect_report")" != 1 ]; then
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
      if [ "$rows" != null ]; then
        if shared=$(structural_witness_shared_of "$dir/collect-report.json" "$dir/rows.json"); then
          shared_part[$part]=$shared
        else
          cannot=1
          reasons+=("the Job's report or listing could not be read for its share of the rows")
        fi
      fi
      # The copy after the rows is the one whole set of the Job's records. A part whose copy failed,
      # or left no status, holds no set the coverage or the comparison can read, so it stays out of
      # collected_part and both read its records as absent.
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
  local cache_objects cache_strays
  cache_objects=$(structural_witness_cache_record_of "$dir/cache-objects")
  # A check run's evidence rests on the bytes its Jobs used, so the record is held to the rule each
  # Job keeps: no unpinned object read, and each pinned one at its pin.
  if [ "$check_run" = true ] && [ "$cache_objects" != null ]; then
    cache_strays=$(structural_witness_cache_strays_of "$cache_objects" "$cache_pins_json")
    if [ -n "$cache_strays" ]; then
      cannot=1
      reasons+=("in a check run the Job used cache objects neither content-checked nor read at their pin: $cache_strays")
    fi
  fi
  [ "$rows" = null ] || listed_part[$part]=$rows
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
    --arg cloned "$cloned" --arg base_cloned "$base_cloned" --arg base_built "$base_built" \
    --arg postgres_preload "$postgres_preload" \
    --arg ran_sha "$ran_sha" --arg expected_sha "$job_script_sha256" --argjson scripts "$scripts" \
    --rawfile statuses <(cat "$dir/statuses" 2> /dev/null || true) \
    --argjson rows "$rows" --argjson controls "$controls_report" --argjson collect "$collect_report" \
    --argjson skip_faults "$skip_faults" --arg verdict "$verdict" --argjson cache "$cache_objects" --args \
    '{part: $part, side: $side, processes: $processes, shard: $shard, shards: $shards, job: $job,
      results: $results, job_ended: $state,
      cloned_commit: (if $cloned == "" then null else $cloned end),
      base_cloned_commit: (if $base_cloned == "" then null else $base_cloned end),
      base_build_commit: (if $base_built == "" then null else $base_built end),
      postgres_preload: (if $postgres_preload == "" then null else $postgres_preload end),
      script_sha256_ran: (if $ran_sha == "" then null else $ran_sha end),
      script_matches: ($ran_sha == $expected_sha),
      scripts: $scripts,
      statuses: ($statuses | split("\n") | map(select(test("^[^=]+=")) | capture("^(?<k>[^=]+)=(?<v>.*)$") | {(.k): .v}) | add // {}),
      rows_listed: $rows, controls: $controls, collect: $collect, skip_faults: $skip_faults,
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
    ran_sum=0
    late_short=0
    other_short=0
    for part in "${group[@]}"; do
      [ -z "${listed_part[$part]:-}" ] || listed_values+=("${listed_part[$part]}")
      if [ -n "${collected_part[$part]:-}" ]; then
        ran=${ran_part[$part]}
        ran_sum=$((ran_sum + ran))
      fi
      if [ -z "${listed_part[$part]:-}" ] || [ -z "${collected_part[$part]:-}" ]; then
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
    # Playwright 1.64.1 gives shard i of n floor(T/n) of the T tests it shares out, and one more to
    # each of the first T mod n shards (filterForShard in playwright/lib/runner/index.js). The Jobs'
    # --reporter=list,json replaces the config's reporters, e2e/shard-reporter.ts among them, which
    # would place rows by measured time instead, so that split is the one that runs. Each row of
    # the witness files is a test group of its own (no serial suite, no beforeAll or afterAll), so a
    # shard whose rows finished ran exactly that share, whatever its record copy did after; one that
    # ran another count ran other rows than its own, and the rows of a late shard beside it are
    # unknown. Playwright moves a group whole to the shard of its first row, so a group across two
    # shards' ranges puts at least two shards off their share: could not run, unless each of them
    # reached no verdict before its rows finished, which reads as no verdict, never a pass. A group
    # inside them changes no share.
    off_share=""
    for part in "${group[@]}"; do
      [ -n "${shared_part[$part]:-}" ] || continue
      read -r shared shard_ran <<< "${shared_part[$part]}"
      shard=${part##*-}
      n=${part_shards[$part]}
      share=$((shared / n))
      [ "$shard" -gt $((shared % n)) ] || share=$((share + 1))
      if [ "$shard_ran" -ne "$share" ]; then
        off_share="shard $part ran $shard_ran of the $shared rows Playwright shares out, not its share of $share"
        break
      fi
    done
    # Every shard listed the same rows, every shard's report is read, each shard whose rows finished
    # ran its share, the file lists at least one row, and the shards' rows add up to the rows it
    # lists. A skipped row is in that sum: each Job's verdict judges its skips. Where the only
    # shards short of a listing or of collected records reached no verdict, the rows are unproved
    # for want of time, not for a fault.
    exhaustive=false
    reason=""
    if [ "$late_short" -eq 0 ] && [ "$other_short" -eq 0 ] && [ "$agree" -eq 1 ] && [ -z "$off_share" ] &&
      [ "$listed" -gt 0 ] && [ "$ran_sum" -eq "$listed" ]; then
      exhaustive=true
    elif [ "$late_short" -eq 1 ] && [ "$other_short" -eq 0 ] && [ "$agree" -eq 1 ] && [ -z "$off_share" ] &&
      { [ "$listed" = null ] || [ "$listed" -gt 0 ]; }; then
      any_late=1
      reason="a shard reached no verdict"
    else
      any_cannot=1
      if [ "$other_short" -eq 1 ]; then reason="a shard left no listing or no collected records"
      elif [ "$agree" -eq 0 ]; then reason="the shards listed different numbers of rows"
      elif [ -n "$off_share" ]; then reason=$off_share
      elif [ "$listed" = 0 ]; then reason="the file lists no row"
      else reason="the shards ran $ran_sum rows, and the file lists $listed"
      fi
    fi
    echo "  $side, $processes process(es): listed $listed (${listed_values[*]:-unread}), ran $ran_sum in ${#group[@]} shards, exhaustive $exhaustive${reason:+, since $reason}"
    coverage+=("$(jq -cn --arg side "$side" --argjson processes "$processes" --argjson listed "$listed" \
      --argjson ran "$ran_sum" --argjson shards "${#group[@]}" --argjson exhaustive "$exhaustive" \
      --argjson each "$(printf '%s\n' "${listed_values[@]}" | jq -sc 'map(select(. != null))')" --arg reason "$reason" \
      '{side: $side, processes: $processes, rows_listed: $listed, rows_listed_by_each_shard: $each,
        rows_ran: $ran, shards: $shards, exhaustive: $exhaustive} + (if $reason == "" then {} else {reason: $reason} end)')")
  done
done

# compare-controls.ts over each process count's head and merge-base records, the collection runs'
# alone (the README compares witness-head/<n> with witness-base/<n>, never the controls' runs).
comparisons=()
if [ "$run_head" -eq 1 ] && [ "$run_base" -eq 1 ]; then
  echo
  echo "== compare-controls.ts, from $repo_root"
  for processes in 1 2; do
    missing_late=0
    missing_other=0
    for side in head base; do
      mkdir -p "$out/compare/$side-$processes"
      for part in "${parts[@]}"; do
        [[ $part == "$side-$processes-"* ]] || continue
        if [ -n "${collected_part[$part]:-}" ] && [ -d "$out/jobs/$part/results/collect" ]; then
          ln -s "$out/jobs/$part/results/collect" "$out/compare/$side-$processes/$part"
        elif [ -n "${late_part[$part]:-}" ]; then
          missing_late=1
        else
          missing_other=1
        fi
      done
    done
    reason=""
    if [ "$missing_other" -eq 1 ]; then
      any_cannot=1
      reason="a shard of either side left no collected records"
    elif [ "$missing_late" -eq 1 ]; then
      any_late=1
      reason="a shard of either side reached no verdict"
    fi
    if [ -n "$reason" ]; then
      echo "  $processes process(es): not run, since $reason"
      comparisons+=("$(jq -cn --argjson processes "$processes" --arg reason "$reason" \
        '{processes: $processes, exit: null, output: null, reason: $reason}')")
      continue
    fi
    compare_exit=0
    (cd "$repo_root" && bun "$compare_script" "$out/compare/head-$processes" "$out/compare/base-$processes") \
      > "$out/compare/$processes.txt" 2>&1 || compare_exit=$?
    [ "$compare_exit" -eq 0 ] || any_fail=1
    echo "  $processes process(es): exit $compare_exit, $(grep -vc ': same$' "$out/compare/$processes.txt" || true) line(s) not same; $out/compare/$processes.txt"
    comparisons+=("$(jq -cn --argjson processes "$processes" --argjson exit "$compare_exit" \
      --arg head "$out/compare/head-$processes" --arg base "$out/compare/base-$processes" \
      --rawfile output "$out/compare/$processes.txt" \
      '{processes: $processes, head: $head, base: $base, exit: $exit, output: $output}')")
  done
fi

if [ "$any_fail" -eq 1 ]; then run_verdict=fail; run_exit=1
elif [ "$any_cannot" -eq 1 ]; then run_verdict="could not run"; run_exit=2
elif [ "$any_late" -eq 1 ]; then run_verdict="no verdict"; run_exit=3
else run_verdict=pass; run_exit=0
fi
ended_at=$(date -u +%FT%TZ)

jq -n \
  --arg repository "$repository" --arg driver_path "$driver_path" --arg driver_commit "$driver_commit" \
  --arg driver_blob "$driver_blob" --arg driver_hash "$driver_hash" --arg script_sha "$job_script_sha256" \
  --arg compare_script "$compare_script" --arg compare_blob "$compare_blob" --arg compare_hash "$compare_hash" \
  --arg job_library "$job_library" --arg job_library_blob "$job_library_blob" --arg job_library_hash "$job_library_hash" \
  --argjson job_files "$job_files_json" \
  --arg commit "$commit" --arg base "$base" --arg base_from "$base_from" --arg image "$image" \
  --arg postgres "each Job's postgres step copies the image's PostgreSQL 18 (/usr/lib/postgresql/18 and /usr/share/postgresql/18) to /work/pg, appends shared_preload_libraries = 'pg_textsearch' to the copy's postgresql.conf.sample where the image's lacked it, and runs the harness's Postgres from the copy's bin; each Job's postgres_preload in its verdict says appended or present, or is null where the step wrote neither" \
  --arg run "$run_id" --arg results "gs://$bucket/$results_prefix/$run_id" --arg sides "$sides" \
  --argjson shards_one "$shards_one" --argjson shards_two "$shards_two" \
  --arg grep "$grep_rows" --argjson grep_given "$grep_given" --argjson check_run "$check_run" \
  --arg check_rows "$check_rows" --arg job_grep "$job_grep" \
  --argjson not_check_run "$(printf '%s\n' "${not_check_run[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')" \
  --arg started_at "$started_at" --arg ended_at "$ended_at" \
  --slurpfile jobs <(for part in "${parts[@]}"; do cat "$out/jobs/$part/verdict.json"; done) \
  --argjson coverage "$(printf '%s\n' "${coverage[@]}" | jq -sc '.')" \
  --argjson comparisons "$(if [ "${#comparisons[@]}" -gt 0 ]; then printf '%s\n' "${comparisons[@]}" | jq -sc '.'; else echo '[]'; fi)" \
  --arg verdict "$run_verdict" --argjson exit "$run_exit" \
  --arg cache "$cache" --argjson cache_pins "$cache_pins_json" --argjson cache_read_unpinned "$cache_read_unpinned" \
  "$unstarted_def"'{check_run: $check_run, not_a_check_run_because: $not_check_run,
    verdict: $verdict, exit: $exit,
    commit: $commit, base: $base, base_from: $base_from,
    driver: {repository: $repository, path: $driver_path, commit: $driver_commit, blob: $driver_blob,
             hash_of_the_file_that_ran: $driver_hash},
    in_job_script: {repository: $repository, path: $driver_path, commit: $driver_commit,
                    within: "the heredoc IN_JOB_SCRIPT, after the text of \($job_library)", sha256_written: $script_sha},
    scripts: ([{repository: $repository, path: $compare_script, commit: $commit, blob: $compare_blob,
                ran_in: "the checkout this driver runs from", hash_of_the_file_that_ran: $compare_hash},
               {repository: $repository, path: $job_library, commit: $commit, blob: $job_library_blob,
                ran_in: "the script each Job runs, which begins with its text", hash_of_the_file_that_ran: $job_library_hash}]
              + [$job_files[] as $file | {repository: $repository, path: $file.path, commit: $commit, blob: $file.blob,
                  ran_in: "the checkout of each Job that runs it",
                  hash_of_the_file_that_ran: ([$jobs[] | .part as $part | (.scripts // [])[] | select(.path == $file.path)
                    | {($part): .hash_of_the_file_that_ran}] | add // {})}]),
    image: $image, run: $run, results: $results, sides: ($sides | split(",")),
    postgres: {step: "postgres", description: $postgres, copy: "/work/pg"},
    shards: {one_process: $shards_one, two_processes: $shards_two},
    check_rows: $check_rows, job_grep: $job_grep,
    grep: (if $grep_given == 1 then $grep else null end),
    started_at: $started_at, ended_at: $ended_at,
    jobs: $jobs,
    controls: [$jobs[] | {part, job, controls: (if .controls == null or .statuses.controls == "timeout" then null
      elif (.controls | unstarted) != "" then "not started"
      elif .statuses.controls == "0" and .controls.unexpected == 0 and .controls.flaky == 0 and .controls.skipped == 0 and (.controls.errors | length) == 0 then "pass"
      else "fail" end)}],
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
else
  echo "$run_verdict (no check run: ${not_check_run[*]})"
fi
exit "$run_exit"
