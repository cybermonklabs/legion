#!/usr/bin/env bash
# packages/envoy/loadtest/cluster/cluster.test.sh
#
# Run one part with `bash loadtest/cluster/cluster.test.sh <part>` or list the parts with `--parts`.
# To run every part, each alone in its own process and temporary directory, run:
# rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" || rc=1; done; [ "$rc" = 0 ]
# Each part ends by stopping and waiting for its remaining processes, then checking all its
# kubectl calls for `-n loadtest-test`.
#
# Proves cluster.sh's behaviour without a cluster and without a network (but for (h)'s fresh render,
# below, whose go fetches helm where no helm of the pinned version is on PATH): fakes `kubectl`,
# `gh`, `curl`, `go`, `git`, `uv`, `dispatch`,
# `hostname` and `sleep` on PATH. The fake kubectl records
# every call and answers from files the test writes (the run's pods, the lock ConfigMap, cpu.max,
# the errors an apply fails with), and runs the stored-order check's runner script on the fake
# runner's /work, where the fake go's envoy-dispatch prints a summary line; the fake curl answers
# registry manifest reads with a digest (or 404 for the refs the test lists) and serves the replay
# fixture's parts as Dispatch artifact downloads, the fake gh serves the production repository's
# two files and a commit's first parent, the fake git holds the commits whose trees the test lists,
# and the fake sleep returns at once from apply_manifest's 3 s wait.
#
# Asserts that: (a) every subcommand refuses a missing --namespace; (b) up refuses a commit that is
# not 40 hex, a commit with no image (naming its newest first-parent ancestor with one), a
# --pg-major other than 18 or one that differs from production's (naming both), stored-order flags it cannot
# build a checker from (a dispatch commit the git store lacks; a dispatch tree without the
# stored-order command and no --stored-order-source; a --stored-order-source beside a dispatch
# tree that has the command; a source that is not 40 hex, that the git store lacks or whose tree
# lacks INFRA-707's files; --stored-order-source with --stored-order-checker-commit), an overlay
# whose dispatch subcommand table lacks the registration's anchor, and a checker that does not
# compile (naming the dispatch commit, the source commit and the compiler's first error), and a
# --browsertype-commit that the git store does not hold or whose tree has no loadtest/browsertype
# (naming it), and a browsertype whose -help lists no -protect or no -person (naming the flag),
# each before any kubectl call creates anything and leaving no scratch directory,
# and refuses with exit 2 while the lock exists,
# naming the holder and the heartbeat's age, and past 15 min calling it stale and naming the down
# command; down refuses another run's lock; replay-prepare refuses a manifest whose seed is null and
# a seed check that failed (check.passed false, version_size_mismatches or
# anchors_outside_logged_block not 0), each before any kubectl call; (c) up, seed, step,
# replay-prepare, replay, db-size, collect, status, down and all run through to the end, and every
# kubectl call any of them makes, the background heartbeat and sampler included, carries
# `-n <namespace>`; every render of postgres.yaml that up and db-size apply passes the Postgres
# container `-c jit=off`; each step and replay writes pg-stats-before.json and pg-stats-after.json;
# up gives the copy's NATS the buckets a listener copies, on 3 replicas, through fixturebuckets
# over a port-forward of svc/nats, after a read of the lock and before the listener starts; a
# step's reset removes the fixture's marker stream with the buckets so that it makes them again;
# a step's reset looks up the nats-box pod once; loadgen, envoy-dispatch and seed.json go into the
# runner only when it does not hold them, and a step's directory is removed from the runner once
# copied back; up builds the stored-order checker from the dispatch commit's own archive with
# GOWORK=off and CGO_ENABLED=0 and records its fields (dispatch_commit, built_from, overlay_source
# null, overlay_files [], registration null, renderer_matches true) and sha256; with
# --stored-order-source it copies the source's INFRA-707 files into the dispatch tree's scratch
# copy and registers the source's stored-order entry after the table opener, recording the
# overlay; with --stored-order-checker-commit it builds wholly from that commit, warns, and records
# renderer_matches false; each step and replay then runs
# stored-order --since its window start, bounded at 7200 s, with DATABASE_URL set, the password on
# no command line and
# in no recorded file, and writes stored-order.txt and stored-order.json (a clean run's counts, a
# mismatching run's, which is no step failure, and nulls for a missing summary line); a mismatching
# run exports each mismatched or refused document's rows (one psql \copy to stdout per table in the
# Postgres pod, from database dispatch, which the fake kubectl records and answers), its issue's
# events since the window start, mismatched versions' markdown, and its start-* tables from the
# template dispatch_seed into stored-order-evidence/<artifact>/, each psql call's statement_timeout
# within the export's 600 s, a failed table reported and no step failure, stored-order.json
# evidence naming each file's rows, and collect's tar parts leave it out; a clean run exports
# nothing; all runs the check on each of its steps;
# replay-prepare downloads and verifies the parts, streams the dump into the Postgres pod,
# restores it and renames it to dispatch_replay, writing replay-prepared.json and keeping the
# manifest as replay-manifest.json; a replay's loadgen run holds -source replay -replay-rate 1
# -replay-from 0 -replay-to 39m (5m under all --profile quick), runs codepaths beside the outage
# with the run's replay-residual.md, and is left out of curves; collect runs loadgen tables
# and curves over the steps in the order they ran (meta.json start, not the directory names'
# order), loadgen codepaths in each step directory, writes STORED-ORDER.md with one row per step in
# that order and the commit, and packs and uploads curves/, TABLES.md and STORED-ORDER.md as
# phase results; all with a null-seed manifest prints one line per skipped replay phase and goes
# on, and with a seeded one runs replay r16 after soak and replay r4 after db-size and 1x-db4; all
# --profile quick runs no refinement and says so, and all --profile full, given a refine.txt with
# one factor and then an empty one, runs exactly one refinement step <factor>x; (d) up retries an
# apply the namespace's ResourceQuota race refuses ("the object has been modified") 3 s later and
# goes on, stops at once on any other apply error, naming the manifest and showing the error, and
# stops after five races in a row; (c) up reads no issuer of the cluster's, mints the copy's own
# (loadgen oidc-mint with the listener's issuer, audience and principal, its token file removed),
# applies its discovery document and key set inside the namespace before the listener and waits
# for it before the listener starts, gives Dispatch the minted token from the run's Secret, and
# checks from Dispatch's container that the listener takes a send's role mark from it; (d2) up
# stops after one send, naming the answer, when the listener answers that check 403 or 401, sends
# again every 3 s while it answers 503 and stops once a 503 outlasts the check's 120 s bound (41
# sends and 40 waits of 3 s on a fake clock, none after the deadline), naming it as a listener still
# starting or one that cannot read its issuer, makes a send that did not run again 3 s later and
# goes on, stops once such sends outlast the bound, stops at a listener that names no Dispatch
# principal, naming the setting and sending nothing, stops before any manifest when the mint fails
# or answers a token of another shape, refuses before the lock a loadgen that answers no
# oidc-mint -sub, and db-size and redeploy refuse a run whose state.json holds no oidc_key before
# they change anything; (e) every manifest
# renders with no placeholder left and every
# image by digest, and a value of the wrong shape is refused (an issuer outside the namespace or
# of another namespace among them, a token, redacted, and a session that is no label value); with
# a session, the seven pods the manifests make carry it as theorem.dev/omp-session in double
# quotes and no other object does, and with an empty one none does; (f) a container restart
# between the before and after reads writes step-failed.json with kind restart; (g) the sampler
# writes an error line with no number when its exec fails, and a numeric line when it reads; (h)
# render-nats.sh refuses its vendored chart archive with one byte changed, naming it and both
# sha256s, before it fetches a helm or writes a render, and re-renders nats.yaml from the unchanged
# archive on a PATH with no curl and no jq, with no call that bash's search of that PATH could not
# find, equal to the committed file. That render runs the helm on PATH where it answers the
# version render-nats.sh's HELM pins, as CI's .github/actions/install-helm installs it, and
# otherwise the helm row of .github/ci-tools.yaml, which this part fetches first with
# .github/scripts/fetch-ci-tool.sh, so it needs get.helm.sh, or the row's copy in ghcr.io, then;
# it fails rather than skips where that fetch fails, so that a helm pin no source serves fails CI,
# and it says it skipped the comparison on a machine the manifest holds no helm row for; and with
# no helm on PATH, render-nats.sh fetches the helm row with .github/scripts/fetch-ci-tool.sh (a
# stand-in of a copied tree here, so no network), renders with that helm, and refuses one that
# answers another version; (i) the run's residual notes are replay-residual.md's lines, then the
# seed check's anchors by placement rule (with the share on the nearest surviving block) and its
# sign-flipped versions, a count the check lacks written as "not recorded"; (j) stored-order.json
# holds the checker's fields and a clean run's and a mismatching run's counts, and nulls (never 0)
# for a missing summary line, a timeout (exit 124) and a check not run, and renderer_matches false
# after a redeploy to another commit; (k) the evidence export takes each mismatched or
# refused document once with its mismatched versions, never a clean or failed one, and counts CSV
# records past quoted line breaks; (l) a replay step's start-* tables come from dispatch_replay, and
# a step whose reset.json names no template exports none, naming each; (c) step and replay refuse
# --typing on a run without --browsertype-commit, naming it, before anything; up
# --browsertype-commit builds browsertype with the stored-order build code and records it; step
# and replay --typing start browsertype as people (-identity-header X-Dispatch-User -person
# browsertype, neither -token-file nor -session, and no token written into the runner or printed)
# with the step's
# flags before loadgen's run and stop it with SIGTERM after the stored-order commands (their order
# in the fake kubectl's log), type into the K documents loadgen plan-docs names from the step's own
# flags, run stored-order over those documents (one --artifact each) before the run over every
# document, both within the bound, and write stored-order-typed.txt, stored-order-typed.json,
# browsertype.txt and browsertype.json (with each typed document's planned versions), a peer error
# being no step failure; collect's
# STORED-ORDER.md has the typed columns and a typing column (sent updates, or none) and its curves
# leave typing steps
# out; (m) a replay's typing documents are the most-written documents of its sub-window in the
# bundle fixture, mapped through replay_ids, and a load step's are loadgen plan-docs' documents,
# with their planned versions and a warning when the Kth has fewer than 10; (n) a read-only
# kubectl exec is retried once 5 s after a dial timeout or a refused
# or reset API server connection, never after another error, and a write is never retried; (o) the
# heartbeat renews the lock only while a command of its run is alive, so an abandoned run's lock
# goes stale; (p) stored_order_summary reads a summary line that ends with `unchecked=N` and one
# without it; (q) a step whose copy-back from the runner failed is marked failed with kind
# copy_back, keeps no truncated file of the cut stream, and leaves its files in the runner;
# (r) the sampler stops with its run's heartbeat, with the kubectl exec of every role loop, and
# removes its pidfile; (s) all refuses --keep-for without --keep, cluster.sh hold holds a run
# whose commands have all ended (its heartbeat keeps patching the lock, and status shows the
# hold's expiry), and an expired hold stops it; (t) up's refusal of a stale lock names the
# holder's pod and issue and says to confirm with that issue's holder that the run is abandoned
# before the down command it then gives; (u) a run whose state.json records another PID namespace
# refuses every command that would drive it, registering nothing and starting no daemon, while
# status still reads it and down still deletes it, saying that the daemons it cannot see stop on
# their own; (v) up applies a Postgres claim of its --pg-volume, or of --source-size-gib at
# --claim-multiple with 30% free, and refuses one above what the
# namespace's quota leaves beside NATS's claims, a step that starts under the free-space
# threshold sends no load, one whose free space falls under it mid-run has its runner job stopped
# by the disk watcher, both are marked failed with kind pg_disk, and each step writes pg-disk.json
# with the volume's size, the used bytes around the load, the peak, the least free and the
# out; (w) the disk watcher and the runner-job wait of a step killed outright stop at their
# next poll, recording no failure in that step's directory and stopping no runner job, however
# little free space the volume then shows, a wait past its deadline stops no job once the lock
# names another run and the step's EXIT trap then stops no browser typing and removes no
# document list
# there, while a wait with no pid and start time still stops its job while the lock is its own
# run's; (x) a step whose heap.txt alone did not come back from the runner is no
# failed step: its summary.json is here, it says in a note and in heap-missing.txt where heap.txt
# stayed, written from what the removal then did -- the runner keeps that heap.txt with the
# step's other files removed, or every file of the step when that removal failed too -- while an
# existence check that failed removes nothing there; (y) with the lock naming another run,
# nothing of this run writes into, kills in or removes from the copy those fixed names reach:
# runner_stop and runner_step_remove (runner_exec) and typing_stop stop and remove nothing,
# runner_start, runner_put, typing_start's document list and psql_write (postgres_exec) and
# stop_copy (scale_to) refuse outright, each saying which pod or deployment it left alone, a
# command whose --run names this run is refused, naming both runs, and collect, which reads this
# pod's run directory and no pod of the copy, packs and uploads that run with such a --run,
# reading not even the lock; (z) the daemons write their pidfile without reading the lock, so
# both start although every read of the lock fails, while that same failure stops up itself at
# its first write into the copy; (aa) a guarded write, kill or removal whose every read of the
# lock fails stops after 3 tries 2 s apart, touching nothing of the copy and saying so in the
# words of that last failed read, and one whose read answers after a failed try acts; the
# replay's three long writes (the seed dump streamed into postgres-0, its pg_restore, the bundle
# into the runner) go through those guarded helpers, each with a bound of its own; (bb) a poll
# whose every read of the lock failed stops nothing and records nothing, and the disk watcher
# and the runner-job wait keep polling and read the lock again at the next one, where an answer
# has them act; (cc) copy_exec, the one option parse of runner_exec and postgres_exec, takes -t
# and -i in either order and ends at the first argument that is neither; (dd) each poll of the
# disk watcher and of the runner-job wait reads the lock once and kills by that one answer, so
# neither is refused by a second read where its own answered: the watcher records the failure
# once and stops the job, whether its read answers at the first poll or after two polls of
# failures, and the wait stops its job and then keeps polling until the job records an exit
# status, SIGKILLing once a job that ignored the TERM; and a TERM that lands while the watcher
# acts is taken, not lost, with pg_disk_watch_stop killing a watcher that outlasts its bound
# and saying which step's it was; (ee) a runner pod that stops answering exec bounds the wait
# past its deadline: no SIGTERM delivered within RUNNER_STOP_GRACE_SECONDS of the deadline, no
# SIGKILL within two of them of the SIGTERM, and no exit status read within one of them of a
# SIGKILL the pod took before it went, each end the wait non-zero, naming the runner pod and
# giving no exit status, so a whole step command whose runner pod stops answering exec ends
# non-zero within that bound and its heartbeat renews the lock no more, while a TERM that lands
# between the disk watcher's failed act and its next nap leaves it without a second act, and one
# that lands inside the watcher's read of the volume leaves it without acting at all; (ff) up
# waits for each daemon it starts until that daemon writes its pidfile, however many naps a
# loaded machine holds the daemon's start for, start_daemon ends non-zero, naming the daemon's
# end, once a daemon has ended without writing it, and a shell with job control on starts a
# daemon that lives; (gg) nats_provision makes its log before its port-forward starts, so its
# first read of the forwarded port never meets a missing file; (hh) the suite's waits end at
# Bazel's bound for the part, which the target cluster_test hands it as LEGION_PROOF_DEADLINE_MS,
# where it is set, naming their fact, and only on their fact where it is not; (ii) up labels each
# pod it makes (six manifests applied and the runner pod created) with the first of OMP_SESSION_ID,
# DISPATCH_SESSION_ID and PI_SESSION_ID that is set and not empty, names it in one note and records
# it in state.json, and the pods db-size and redeploy make later carry that session whatever
# session runs them; with none set, up says so in one note, records session null and labels no pod;
# and it refuses a session that is no Kubernetes label value, naming the variable, before it
# creates or builds anything; (jj) the sampler reads each container's memory.max into memory_max
# (digits, max, or "" on an error line, which an unreadable memory.max gives), parses a block
# captured from the copy's Dispatch into one good line of its numbers, and the quiet check reads
# lines with it; up --dispatch-memory renders Dispatch's request and limit, state.json keeps it,
# redeploy renders it again and a state.json without it renders 32Gi, and up refuses 0Gi, 97Gi and
# 21G before it creates anything; drive.yaml renders; open-docs, step --open-docs and replay
# --open-docs run loadgen open-docs in the drive's Job of the run's labels, its token on an exec's
# standard input, its report and log copied back before the Job is deleted, its container sampled
# only while the Job runs and only into the step's drive-cgroup.jsonl, never the run's
# cgroup.jsonl, so a later step's cgroup-merge reads no drive; open-docs runs open-docs-series and
# open-docs-judge with the target, writes REPORT.md and exits with the judge's status, and a step
# or a replay starts the drive after its reset and before loadgen run and stops it after the load
# and before the stored-order check, a miss being a step failure of kind open_docs; collect packs
# the phase open-docs and its curves leave the drive's steps out; (kk) up runs the probe of
# Dispatch's image and, for an image that carries envoy-dispatch migrate, production's migrate Job of
# that image with the copy's Dispatch env as the default account, sees it complete before it scales
# a server, starts the servers with DISPATCH_MIGRATE_STEP=on and waits for them on /readyz, and logs
# the Job's completion beside each pod's start, and a rollout runs the to-build's Job before it rolls
# (migrate-order); a failed Job stops up and replay-mix --rollout-at, naming its error, and
# --no-migrate-job stops on /readyz's answer (migrate-failed); an image without migrate starts as
# before, on /healthz (migrate-absent); (ll) --layout split renders dispatch of api,rooms and
# dispatch-worker of worker with their own replicas, size and pool sizes, and the Services select
# the api pods alone (layout-split); the sampler names each Dispatch pod's Deployment
# (layout-samples); replay-mix writes layout.json, puts it and cgroup.jsonl where judge-input reads,
# and logs the copy's Deployments, pods and endpoints (layout-json); (mm) replay-mix counts the
# background work at the window's start and end, --stub-embed-latency starts the stub embedder
# first, and each malformed background flag is refused (background); (nn) a split roll runs the migrate Job, then each
# Deployment one pod at a time, logs each rollout history and writes rollout.json, and
# --grace-seconds and --prestop-seconds render in each Deployment (rollout-split); (oo) in-cluster
# tenfold --seed seeds the copy's Postgres pod and restores nothing, copies at multiple 1 from the
# seed's own time, and with --seed-image the head's migrate Job completes on the older build's seed
# before any pod of the head's build is scaled; it refuses the other sources beside it (tenfold-seed);
# (pp) zstd_compress fetches the zstandard wheel in a uv call of its own on /dev/null, then
# compresses its stream with uv run --offline, and a fetch that fails or outlasts its bound ends it
# naming the wheel, with no compression run and its stream unread; (qq) each site of cluster.sh
# that scales a Dispatch Deployment above 0, sets its image or renders dispatch.yaml is a helper's,
# starts its build only after the probe of the build's image and then its migrate step, or is
# exempt with its reason, read from cluster.sh's own lines, so a new or changed site no class names
# fails, naming its line (start-sites); (rr) up starts the answerer's and the model gateway's
# stand-in, loadgen stub-chat, in the runner on every run before Dispatch, with the run's token by
# file and its certificate in ConfigMap stub-chat-cert, the copy's Dispatch answering through it in
# the endpoint form and calling its Messages route for Rewrite and Define; it answers on
# --chat-sample and --gateway-sample or after loadgen's fallbacks, which state.json keeps and each
# step's stand-ins.json names; a bad sample is refused before the lock (stand-ins); (fh) the GitHub
# fake reads the copy's open and merged heads from the copy's database through a DSN its pod
# composes from the run's address and login Secret, with no ConfigMap of them, so a copy whose list
# of heads is past 1 MiB starts (github-fake-heads); (si) up places
# Service stub-identity before any Dispatch render, the copy's Dispatch pods alone resolve
# accounts.google.com to its cluster IP, loadgen stub-identity starts in the runner before Dispatch
# with the run's client secret by file and its certificate in ConfigMap stub-identity-cert, the
# copy's Dispatch takes production's DISPATCH_SIGNIN_* settings and no header identity, and the
# runner's people sign in through the stand-in (sign-in); (mg) under
# --github-fake the copy's Dispatch runs production's merge-group cancel for the repository the fake
# serves, under production's cancel App id with a throwaway client id and key of the run's Secret
# (merge-group-cancel); (pw) replay-mix --background-multiple runs the pre-window phase's steps 0 to
# 7 in order before the window, step 3 replaying the writes and sending the webhooks M times, writes
# phase.json with state.json's stub embedder record and each api and rooms pod's stop, runs the
# webhook sender through the window at the run's multiple, stops at a failed count or sender, and
# refuses each malformed phase or sender flag (prewindow); (ss) replay-prepare
# on a build that carries migrate runs the migrate Job on the restored seed and sees it complete
# before it scales Dispatch; on 20261111210103's refusal of a seed whose project names no default
# assignee, with the column there and a null row, it logs the step's error, fills the defaults and
# runs the step once more, and a second failure, any other failure, or that refusal with nothing to
# fill stops it with the step's error (replay-prepare-migrate); (tt) copy step 2 runs the migrate
# Job on the ranking copy dispatch_rank and sees it complete before dispatch-rank, ready on /readyz,
# is scaled, and a failed one stops copy before dispatch-rank is applied (copy-rank-migrate); (uu)
# every Deployment the copy renders from dispatch.yaml, on layout split, in copy step 2, at a roll
# and for replay-mix --fleet, rolls as RollingUpdate maxSurge 1 maxUnavailable 0 (rolling-updates);
# (vv) state_set run where errexit is off stops on a failed filter with state.json as it was and no
# temporary file, and a roll stops, naming it, on a failed read of up --no-migrate-job's record or
# of the migrate Job's completion, with nothing rolled, and on a failed write of rollout.json
# (errexit-gaps); (ww) a render refusal of the migrate Job or of the probe stops the run naming the
# render, with no kubectl create called (render-refusals); (xx) all's synopsis in cluster.sh --help
# names each of up's flags all refuses and none it takes, read by running all with each (all-flags);
# (yy) run-job refuses local files whose sizes together pass the 1 MiB Kubernetes holds one
# ConfigMap's data to, naming each file and the sum, and carries files of exactly 1 MiB together
# (run-job-files-sum); (zz) replay-mix lists every pod of the run as the window opens, before loadgen
# run starts, and at its end, before any Dispatch Deployment is scaled to 0, into the step and the
# runner, gives loadgen run -step-parts pod_restarts,pg_statements,hub_store and the sampler -meta,
# puts hub-store.json into the runner before judge-input and ships it, and its pods.json gives a pod
# killed in the window, ended, the address its follower recorded, each record naming its pod
# (replay-mix-window-pods); (aaa) a render refusal of a manifest apply_manifest
# applies, of the ranking Dispatch or of a --fleet build stops the run naming the render, with no
# kubectl apply of it and no kubectl failure reported (apply-render-refusals); (bbb) up starts
# the file store's stand-in, loadgen stub-file-store, in the runner on every run before Dispatch, on
# --file-store-no-record's stated fallback, with a throwaway service account of the copy's own
# universe and its certificate in their objects, and keeps a bearer of each project of
# --legion-sample bound to the Legion stand-in alone; replay-mix rewrites the versions whose rows
# hold no bytes, starts loadgen stub-legion and names it in each project's Legion setting before the
# window's first count, and writes what every stand-in served between its reads before and after
# the run into stand-ins.json; each missing or bad flag is refused before anything is taken
# (stand-ins-legion-file-store); (ccc) the run's sampler reads each hub pod's data volume from up
# on, a claim under the store watch's 80% stop line and a failed read stop nothing, the first
# reading past it stops the run by name (each live command of the run says the pod, its use and
# its claim and exits 143, each runner job still running takes a SIGTERM) once, and the step's
# hub-store.json gives each claim's size and peak, a pod no read reached with none (hub-store);
# (ddd) with a hub claim missing 120 s after its applies, up dies naming the missing claims, their
# size and the run's sum of claims before any rollout wait (hub-claims).
set -euo pipefail

readonly -a cluster_test_parts=(refusals path all-quick all-seeded all-full typing open-docs checker-quota identity units daemons stops waits rollout runner-job cloudsql-up github-fake-up cloudsql-broker cloudsql-no-dispatch copy copy-broker copy-resumes restore copy-pod replay-mix replay-mix-pod replay-mix-fault-delay replay-mix-fault-plant replay-mix-kill replay-mix-kill-outbox-holder replay-mix-rollout replay-mix-fleet replay-mix-rollback-after-ddl replay-mix-creds run-job incluster-up incluster-replay-mix-fleet reuse reuse-foreign tenfold tenfold-reuse tenfold-github-fake github-fake-heads tenfold-seed migrate-order migrate-failed migrate-absent start-sites layout-split layout-samples layout-json stand-ins stand-ins-refusals stand-ins-legion-file-store sign-in background prewindow rollout-split merge-group-cancel
  replay-prepare-migrate copy-rank-migrate rolling-updates errexit-gaps render-refusals all-flags run-job-files-sum replay-mix-window-pods
  apply-render-refusals hub-store hub-claims scratch-sql restore-cloudsql prepare derive shape shape-base-build embed-query-delays run-job-shape)
readonly cluster_test_part=${1-}
if [ "$#" -eq 1 ] && [ "$cluster_test_part" = --parts ]; then
  printf '%s\n' "${cluster_test_parts[@]}"
  exit 0
fi
part_known=false
for part_name in "${cluster_test_parts[@]}"; do
  [ "$part_name" != "$cluster_test_part" ] || part_known=true
done
if [ "$#" -ne 1 ] || ! "$part_known"; then
  {
    printf 'Usage: bash loadtest/cluster/cluster.test.sh <part>\nParts:\n'
    printf '%s\n' "${cluster_test_parts[@]}"
    printf '%s\n' 'Run all parts, each in its own process:' \
      'rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" || rc=1; done; [ "$rc" = 0 ]'
  } >&2
  exit 2
fi

# A forked subshell's /proc/<pid>/environ shows what its process was exec'd with.
# FAKE_DIR is exported after this shell starts, so it cannot identify those subshells.
# Pass on xtrace alone so a `bash -x` run traces the part without changing its children's options.
if [ ! -v CLUSTER_TEST_MARK ]; then
  export CLUSTER_TEST_MARK=$$.$EPOCHREALTIME
  reexec_bash_opts=()
  [[ $- != *x* ]] || reexec_bash_opts=(-x)
  exec bash "${reexec_bash_opts[@]}" "$0" "$@"
fi

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly cluster=$here/cluster.sh
readonly real_path=$PATH
real_sleep=$(PATH=$real_path command -v sleep)
# Ten seconds gives the harness's processes time to finish handling TERM; only deliberate
# stand-ins should need longer.
readonly cleanup_term_seconds=10
# Not readonly: cluster.sh's functions, which (e) to (g) source, declare a local tmp.
tmp=$(mktemp -d "${TMPDIR:-/tmp}/cluster-test.XXXXXX")
readonly outer_tmpdir=${TMPDIR:-/tmp} part_tmpdir=$tmp/scratch
# A killed cluster.sh can leave temporary files behind; keep them where the part's cleanup removes them.
mkdir -m 700 -- "$part_tmpdir"
export TMPDIR=$part_tmpdir
readonly fake=$tmp/fake bin=$tmp/bin
readonly ns=loadtest-test
# The runner Job's one pod has a generated name; the fake kubectl answers get pod -l job-name=runner
# with it, cluster.sh resolves it, and every assertion that names the runner pod reads it here, so
# no part asserts the old literal "runner".
readonly runner_pod=runner-7x9kq

# own_steps: each `cluster.sh step` of this suite still running, as "PID COMMAND LINE". The command
# line alone also names the steps of another copy of this suite running from this checkout at the
# same time; only FAKE_DIR, which every command of this one inherits, tells them apart.
own_steps() {
  local pid
  while read -r pid; do
    grep -qzxF -- "FAKE_DIR=$fake" "/proc/$pid/environ" 2>/dev/null || continue
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
  done < <(pgrep -f -- "$cluster step --namespace $ns ")
}

# Expand the glob before grep forks so grep is not among the processes it reads.
# Poll again after TERM because a process can still make a call while it handles the signal.
part_processes_gone() {
  local action=$1 proc pid cmdline pending=0
  grep -lszxF -- "CLUSTER_TEST_MARK=$mark" /proc/[0-9]*/environ >"$scan" || true
  while IFS= read -r proc; do
    pid=${proc#/proc/}
    pid=${pid%/environ}
    [[ $pid != "$$" && $pid != "$check_pid" ]] || continue
    ((++pending))
    printf '%s\n' "$pid"
    if [ "$action" = term ]; then
      kill -TERM "$pid" 2>/dev/null || true
    elif [ "$action" = kill ]; then
      cmdline=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || continue
      grep -qszxF -- "CLUSTER_TEST_MARK=$mark" "$proc" || continue
      if kill -KILL "$pid" 2>/dev/null; then
        printf 'cleanup: sent KILL to pid %s after %ss of TERM grace: %s\n' \
          "$pid" "$cleanup_term_seconds" "$cmdline" >&2
      fi
    fi
  done <"$scan"
  ((pending == 0))
}

# The pidfiles and step scan stop known workloads. Other marked processes can still write
# after TERM, so wait for all of them before removing the directory they can write into.
cleanup() {
  local f pid
  for f in "$tmp"/root*/*/heartbeat.pid "$tmp"/root*/*/sampler.pid; do
    # A daemon that stopped since the glob took its pidfile with it.
    pid=$(cat -- "$f" 2>/dev/null) || continue
    kill -TERM -- "-$pid" 2>/dev/null || true
  done
  # A case that failed before its assertions could see the step end leaves the step shell (w)
  # killed, its disk watcher and its wait on the runner job behind; a cluster.sh that passes (w)
  # ends all three itself.
  while read -r pid _; do
    kill -TERM -- "$pid" 2>/dev/null || true
  done < <(own_steps)
  local mark=$CLUSTER_TEST_MARK scan=$tmp/cleanup-processes check_pid=$BASHPID
  if ! part_processes_gone term >/dev/null; then
    local action=wait now=${EPOCHREALTIME/[.,]/} deadline
    deadline=$((10#$now + cleanup_term_seconds * 1000000))
    until part_processes_gone "$action" >/dev/null; do
      now=${EPOCHREALTIME/[.,]/}
      if ((10#$now >= deadline)); then action=kill; fi
      "$real_sleep" 0.1 || true
    done
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  if [ -f "$tmp/out" ]; then
    printf -- '--- last output:\n' >&2
    cat "$tmp/out" >&2
  fi
  exit 1
}
pass() { printf 'PASS: %s\n' "$*"; }
# perm_bits PATH: PATH's permission bits in octal, without the setgid, setuid or sticky digit a
# directory made under a setgid $TMPDIR inherits (every Legion pod's is): 2700 reads 700.
perm_bits() {
  local m
  m=$(stat -c %a "$1")
  ((${#m} == 4)) && m=${m#?}
  printf '%s' "$m"
}

# The suite's one wait, scripts/e2e/lib/proof-wait.sh's wait_for, which ends at once where its fact
# can no longer come, naming the fact, through fail (above), and keeps its last poll in work; and
# its guard, proof_guard_from_env, which is Bazel's bound for the suite: the target cluster_test
# runs each part through bazel/sh/harness.sh --deadline LEGION_PROOF_DEADLINE_MS, which exports the
# part's start plus its test timeout less 30 s, and each wait gives up at that moment, naming its
# fact, before Bazel ends the part.
# Run anywhere else, with no such deadline set, the suite has no wall-time guard: each wait ends
# on its fact, and whoever runs the suite owns its hang guard. Case (hh) holds both. The
# stop_watchdog guards of cases (dd) and (ee), around calls of cluster.sh's own bounded waits, end
# at that same deadline, and there are none without it.
work=$tmp
note() { printf '%s\n' "$*"; }
# shellcheck source=scripts/e2e/lib/proof-wait.sh
source "$here/../../../../scripts/e2e/lib/proof-wait.sh"
proof_guard_from_env

mkdir -p "$fake" "$bin" "$fake/stepdir"
mkfifo "$fake/sample-hold"

cat >"$bin/kubectl" <<'EOF'
#!/usr/bin/env bash
# The fake kubectl: records each call, flags one without -n <FAKE_NS>, answers from FAKE_DIR.
set -u
printf . >>"$FAKE_DIR/kubectl-count"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
# kubectl-calls.log: one line per call, tagged with the caller's session, so a check can pair two
# calls of one cluster.sh command whatever the run's daemons (each a session of its own, setsid)
# call in between, and whatever lines one call's arguments span. Not the process group: kube and
# kube_for run kubectl under timeout, which gives each call a process group of its own. Truncated
# to stay one short write, which the kernel appends whole.
# Read the fourth field after the command name with builtins, so each call starts no parser.
# Strip through the last ") " because the command name can itself contain ") ".
IFS= read -r stat_line <"/proc/$$/stat"
IFS=' ' read -r _ _ _ call_sid _ <<<"${stat_line##*) }"
call_args=${*//$'\n'/\\n}
printf '%s\t%s\n' "$call_sid" "${call_args:0:1000}" >>"$FAKE_DIR/kubectl-calls.log"
# FAKE_TERM_ON=TEXT: the first call whose arguments hold TEXT sends SIGTERM to the cluster.sh command
# that made it, as Kubernetes does to a Job pod it deletes: the outermost cluster.sh among the
# call's ancestors, so a call of the run's daemons (each a cluster.sh of its own session) never does.
if [ -n "${FAKE_TERM_ON:-}" ] && [[ $* == *"$FAKE_TERM_ON"* ]] && [ ! -e "$FAKE_DIR/term-sent" ]; then
  : >"$FAKE_DIR/term-sent"
  term_pid=$PPID term_target=""
  while [ "${term_pid:-0}" -gt 1 ]; do
    case $(tr '\0' ' ' <"/proc/$term_pid/cmdline" 2>/dev/null) in
      *cluster.sh\ *) term_target=$term_pid ;;
    esac
    IFS= read -r stat_line <"/proc/$term_pid/stat" || break
    IFS=' ' read -r _ term_pid _ <<<"${stat_line##*) }"
  done
  [ -z "$term_target" ] || kill -TERM "$term_target"
fi
verb="" sel="" ctr="" prev="" has_ns=false seen=false cmd=()
for a in "$@"; do
  if $seen; then
    cmd+=("$a")
  elif [ "$a" = -- ]; then
    seen=true
  else
    [ "$prev" = -n ] && [ "$a" = "$FAKE_NS" ] && has_ns=true
    [ "$prev" = -l ] && sel=$a
    [ "$prev" = -c ] && ctr=$a
    if [ -z "$verb" ] && [ "$prev" != -n ] && [[ $a != -* ]]; then verb=$a; fi
  fi
  prev=$a
done
$has_ns || printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
c=${cmd[*]:-}
# JSON fixtures have no NUL bytes. read reaches EOF without dropping trailing newlines.
print_json_file() {
  local json
  {
    IFS= read -r -d '' json || :
    printf '%s' "$json"
  } <"$1"
}
# credential_reader JOB DIR LOG: the job a call that carries the copy's credentials starts here
# (runner_start -c, replay_checksum) in place of loadgen: one line per file of DIR, "JOB FILE MODE
# DIR-MODE CONTENT", appended to LOG -- what the job would read, and how the runner kept it.
# DIR-MODE is the permission bits alone: a setgid, setuid or sticky digit, which a directory made
# under a setgid $TMPDIR inherits (every Legion pod's is), is dropped, so 2700 reads 700 and 2750
# still reads 750.
# shellcheck disable=SC2016 # expanded by the runner's sh
credential_reader='d=$(stat -c %a "$2"); case $d in ????) d=${d#?} ;; esac; for f in "$2"/*; do printf "%s %s %s %s %s\n" "$1" "${f##*/}" "$(stat -c %a "$f")" "$d" "$(cat "$f")"; done >>"$3"'
# flags_name_dir DIR ARG...: every -token-file, -listener-token-file, -pg-file, -key-file and
# -client-secret-file or -secret-file of the job's command ARG... names a file in DIR, the
# directory its start claims, and there is one at least: a job whose flags named another directory
# would open no file at all.
flags_name_dir() {
  local dir=$1 prev="" a n=0
  shift
  for a in "$@"; do
    case $prev in
      -token-file | -listener-token-file | -pg-file | -dsn-file | -key-file | -client-secret-file | -secret-file)
        ((++n))
        [ "${a%/*}" = "$dir" ] || { echo "fake kubectl exec: the start claims $dir, and its job's $prev names $a" >&2; return 1; }
        ;;
    esac
    prev=$a
  done
  ((n > 0)) || { echo "fake kubectl exec: a start given credentials gives its job no -…-file flag" >&2; return 1; }
}
# The migrate step's two Jobs, migrate-probe and migrate-<deployment>, which the fake create keeps
# as FAKE_DIR/job.<name>.yaml until a delete of the Job by name removes it. job-events.log holds
# "create|poll|delete NAME LINE [END]", LINE the call's line in kubectl.log and END the end a poll
# answered ("running" while it has none), so a part orders them against the calls around them.
# An image carries envoy-dispatch migrate where FAKE_MIGRATE=carries, or where the image holds one
# of FAKE_MIGRATE_IMAGE's space-separated words; else its probe refuses migrate as an unknown
# subcommand, as an older build does. A migrate Job has no end for its first
# FAKE_MIGRATE_POLLS polls (default 0), then fails where FAKE_MIGRATE_FAIL is set, its pod's
# termination message that text, and completes otherwise. FAKE_MIGRATE_POD_GONE models
# restartPolicy OnFailure at the backoff limit: while the Job runs its pod waits in back-off, the
# attempt before holding that message, and once the Job has failed the Job controller has deleted
# the pod, so no pod and no log of it is left.
migrate_ended() {
  local polls=0
  [ ! -f "$FAKE_DIR/job.$1.polls" ] || polls=$(cat "$FAKE_DIR/job.$1.polls")
  ((polls > ${FAKE_MIGRATE_POLLS:-0}))
}
job_image() { awk '$1 == "image:" { print $2; exit }' "$FAKE_DIR/job.$1.yaml"; }
image_carries() {
  local word
  [ "${FAKE_MIGRATE:-}" != carries ] || return 0
  for word in ${FAKE_MIGRATE_IMAGE:-}; do
    [[ $1 != *"$word"* ]] || return 0
  done
  return 1
}
# migrate_fail_text: the termination message of a migrate Job that fails, or nothing for one that
# completes: FAKE_MIGRATE_FAIL's text, or, with FAKE_MIGRATE_REFUSE_NULL_DEFAULT, migration
# 20261111210103's refusal of a replay seed whose project names no default assignee, until the
# repair has filled it (once) or whatever the repair did (always).
migrate_fail_text() {
  if [ -n "${FAKE_MIGRATE_REFUSE_NULL_DEFAULT:-}" ] &&
    { [ "$FAKE_MIGRATE_REFUSE_NULL_DEFAULT" = always ] || [ ! -f "$FAKE_DIR/default-assignee-repaired" ]; }; then
    printf '%s' 'migrate: migrate database: apply migration 20261111210103: ERROR: 20261111210103 refuses: no issue of these project(s), and no person who created them, names somebody who has signed in, so they name no default assignee: LINUX. Nothing is serving while this migration runs, so name one in the database itself, then deploy again. (SQLSTATE 23502)'
  else
    printf '%s' "${FAKE_MIGRATE_FAIL:-}"
  fi
}
job_line() { wc -l <"$FAKE_DIR/kubectl.log"; }
# The scratch-instance tool's Jobs (manifests/scratch-sql.yaml), each kept by its name as
# FAKE_DIR/sq.<name>.yaml from its create until a delete of it by name. scratch_args NAME: the
# Job's args, one a line. scratch-sql-calls holds "LINE ARGS..." for each create, LINE its line in
# kubectl.log, and scratch-sql-events "create|delete NAME LINE". A verb FAKE_SCRATCH_SQL_FAIL names
# fails: its container ends with exit 1 and its log gives the reason. Any other completes, create,
# clone, set and start printing the tool's instance line, its address FAKE_SCRATCH_ADDRESS or
# 10.9.8.7 and its login Secret <NAME>-login.
scratch_args() { awk '$1 == "args:" { sub(/^ *args: */, ""); print; exit }' "$FAKE_DIR/sq.$1.yaml" | jq -r '.[]'; }
scratch_failed() { [ -n "${FAKE_SCRATCH_SQL_FAIL:-}" ] && [ "$(scratch_args "$1" | head -n1)" = "$FAKE_SCRATCH_SQL_FAIL" ]; }
case $verb in
  get)
    case "$*" in
      *" get job scratch-sql-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/sq.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        if scratch_failed "$name"; then end=Failed; else end=Complete; fi
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n}, status: {conditions: [{type: $e, status: "True"}]}}'
        ;;
      *" get job migrate-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/job.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        polls=0
        [ ! -f "$FAKE_DIR/job.$name.polls" ] || polls=$(cat "$FAKE_DIR/job.$name.polls")
        printf '%s\n' "$((polls + 1))" >"$FAKE_DIR/job.$name.polls"
        if [ "$name" = migrate-probe ]; then
          if image_carries "$(job_image "$name")"; then end=Complete; else end=Failed; fi
        elif ((polls < ${FAKE_MIGRATE_POLLS:-0})); then
          end=running
        elif [ -n "$(migrate_fail_text)" ]; then
          end=Failed
        else
          end=Complete
        fi
        printf 'poll %s %s %s\n' "$name" "$(job_line)" "$end" >>"$FAKE_DIR/job-events.log"
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n},
          status: (if $e == "running" then {active: 1} else {conditions: [{type: $e, status: "True"}]} end
            + (if $e == "Complete" then {completionTime: "2026-12-20T10:00:00Z"} else {} end))}'
        ;;
      *" get deployments,pods,endpoints -l "*)
        # replay_listing's read: a table of the fake's pods with their Deployment and api columns.
        printf 'NAME READY STATUS DEPLOYMENT API\n'
        jq -r '.items[] | "pod/\(.metadata.name) 2/2 Running \(.metadata.labels["dispatch-loadtest/deployment"] // "") \(.metadata.labels["dispatch-loadtest/api"] // "")"' "$FAKE_DIR/pods.json"
        ;;
      *"get deployment listener -o jsonpath="*ENVOY_DISPATCH_PRINCIPAL*)
        # check_dispatch_identity's read of the listener's principal: the value up applied in
        # manifests/listener.yaml, or none with FAKE_LISTENER_NO_PRINCIPAL, as a listener rendered
        # without it has.
        [ -n "${FAKE_LISTENER_NO_PRINCIPAL:-}" ] ||
          awk '$1 == "-" && $2 == "name:" && $3 == "ENVOY_DISPATCH_PRINCIPAL" { getline; print $2; exit }' "$FAKE_DIR/applied.yaml"
        ;;
      *"configmap dispatch-loadtest-lock"*)
        # FAKE_LOCK_GET_FAIL: a read of the lock fails with a refused API server connection once
        # the lock exists, so the command that takes it goes on and every read after that fails.
        # FAKE_LOCK_GET_FAIL_TIMES=N: only the first N of those reads fail (the count lives in
        # FAKE_DIR/lock-get-fails, since each call is a process of its own), and the reads after
        # them answer the lock, so a caller that reads again gets through.
        # FAKE_LOCK_GET_OK_TIMES=M: the other way round -- the first M reads after the lock
        # exists answer it (the count lives in FAKE_DIR/lock-get-oks) and every read after them
        # fails, so a caller that reads the lock twice where one read would do acts on the first
        # answer and is refused by the second.
        # FAKE_LOCK_GET_HOLD: each of those reads leaves FAKE_DIR/lock-get-started behind and goes
        # on only once the test has written FAKE_DIR/lock-get-go, so a signal the test sends once
        # the marker is there lands while the caller is inside that read, however slow the box is.
        # It waits in 0.05 s naps, which the fake sleep hands to the real one whatever
        # FAKE_FAST_SLEEP shortens, and it ends too once FAKE_DIR is gone, so a read the suite's
        # cleanup left held does not outlive it.
        if [ -n "${FAKE_LOCK_GET_FAIL:-}" ] && [ -f "$FAKE_DIR/lock.json" ]; then
          if [ -n "${FAKE_LOCK_GET_HOLD:-}" ]; then
            : >"$FAKE_DIR/lock-get-started"
            until [ -f "$FAKE_DIR/lock-get-go" ] || [ ! -d "$FAKE_DIR" ]; do sleep 0.05; done
          fi
          oks=0
          [ ! -f "$FAKE_DIR/lock-get-oks" ] || oks=$(cat "$FAKE_DIR/lock-get-oks")
          if [ -n "${FAKE_LOCK_GET_OK_TIMES:-}" ] && ((oks < FAKE_LOCK_GET_OK_TIMES)); then
            printf '%s\n' "$((oks + 1))" >"$FAKE_DIR/lock-get-oks"
            print_json_file "$FAKE_DIR/lock.json"
            exit 0
          fi
          fails=0
          [ ! -f "$FAKE_DIR/lock-get-fails" ] || fails=$(cat "$FAKE_DIR/lock-get-fails")
          if [ -z "${FAKE_LOCK_GET_FAIL_TIMES:-}" ] || ((fails < FAKE_LOCK_GET_FAIL_TIMES)); then
            printf '%s\n' "$((fails + 1))" >"$FAKE_DIR/lock-get-fails"
            echo 'The connection to the server 10.0.0.1:443 was refused - did you specify the right host or port?' >&2
            exit 1
          fi
        fi
        [ ! -f "$FAKE_DIR/lock.json" ] || print_json_file "$FAKE_DIR/lock.json"
        ;;
      # sign_in_issuer_place's read of Service stub-identity's cluster IP: FAKE_STUB_IDENTITY_IP, or
      # 10.96.0.77.
      *"get service stub-identity -o jsonpath={.spec.clusterIP}") printf '%s' "${FAKE_STUB_IDENTITY_IP-10.96.0.77}" ;;
      *jsonpath*)
        # Before "-o json", since "-o jsonpath" holds "-o json" as a substring.
        # get pod -l job-name=runner -o jsonpath: the runner Job's pod name(s), from the file
        # reset_fake writes (one per line); the two-pod refusal case writes two. Any other jsonpath
        # is print_resources', answered with the runner container's requests and limits.
        if [ "$sel" = job-name=runner ]; then
          [ ! -f "$FAKE_DIR/runner-pods" ] || cat -- "$FAKE_DIR/runner-pods"
        else
          printf '%s\trunner: requests {"cpu":"8"}, limits {"cpu":"8"}\n' "$(head -n1 "$FAKE_DIR/runner-pods" 2>/dev/null || echo runner)"
        fi
        ;;
      *"-o json"*)
        # A scratch-instance tool's Job's pod, its container ended with the tool's exit status.
        if [[ $sel == job-name=scratch-sql-* ]]; then
          name=${sel#job-name=} code=0
          ! scratch_failed "$name" || code=1
          jq -n --arg n "$name-p4k2x" --argjson c "$code" '{items: [{metadata: {name: $n},
            status: {phase: (if $c == 0 then "Succeeded" else "Failed" end), containerStatuses: [{name: "scratch-sql", state: {terminated: {exitCode: $c}}}]}}]}'
          exit 0
        fi
        # A migrate Job's pod, its container ended with FAKE_MIGRATE_FAIL's text as its termination
        # message.
        if [[ $sel == job-name=migrate-* ]]; then
          name=${sel#job-name=}
          if [ -z "${FAKE_MIGRATE_POD_GONE:-}" ]; then
            jq -n --arg n "$name-x2b7q" --arg m "$(migrate_fail_text)" '{items: [{metadata: {name: $n},
              status: {phase: "Failed", containerStatuses: [{name: "envoy-dispatch", state: {terminated: {exitCode: 1, message: $m}}}]}}]}'
          elif migrate_ended "$name"; then
            echo '{"items": []}'
          else
            jq -n --arg n "$name-x2b7q" --arg m "$(migrate_fail_text)" '{items: [{metadata: {name: $n},
              status: {phase: "Running", containerStatuses: [{name: "envoy-dispatch", state: {waiting: {reason: "CrashLoopBackOff"}},
                lastState: {terminated: {exitCode: 1, message: $m}}}]}}]}'
          fi
          exit 0
        fi
        file=$FAKE_DIR/pods.json
        if [[ $sel =~ dispatch-loadtest/role=([a-z-]+) ]]; then
          file=$FAKE_DIR/pods.role.${BASH_REMATCH[1]}.json
          [ -f "$file" ] || file=$FAKE_DIR/pods-empty.json
          if [ "${BASH_REMATCH[1]}" = drive ] && [ -n "${FAKE_DRIVE_POD_WAIT_POLLS:-}" ]; then
            polls=0
            [ ! -f "$FAKE_DIR/drive-pod-wait-polls" ] || polls=$(cat "$FAKE_DIR/drive-pod-wait-polls")
            if ((polls < FAKE_DRIVE_POD_WAIT_POLLS)); then
              printf '%s\n' "$((polls + 1))" >"$FAKE_DIR/drive-pod-wait-polls"
              file=$FAKE_DIR/pods-empty.json
            fi
          fi
        fi
        print_json_file "$file"
        ;;
      # up's wait for the hub's claims (hub_claims_wait): the claim the StatefulSet makes for each
      # pod FAKE_HUB_PVCS names (space-separated; unset, every hub pod; empty, none).
      *" get pvc -l "*" -o name")
        for p in ${FAKE_HUB_PVCS-nats-0 nats-1 nats-2}; do echo "persistentvolumeclaim/nats-js-$p"; done
        ;;
      # The drive's and the restore's pods while their Jobs last (the fake create below writes
      # each, its delete removes it).
      *"-o name"*)
        if [[ $sel == *dispatch-loadtest/role=drive ]]; then
          [ ! -f "$FAKE_DIR/pods.role.drive.json" ] || echo pod/drive-x7k2p
        elif [[ $sel == *dispatch-loadtest/role=restore ]]; then
          [ ! -f "$FAKE_DIR/pods.role.restore.json" ] || echo pod/restore-q8x4m
        fi
        ;;
      *"-o wide"*) printf 'NAME     READY   STATUS\n%s   1/1     Running\n' "$(head -n1 "$FAKE_DIR/runner-pods" 2>/dev/null || echo runner)" ;;
      *) echo "No resources found in $FAKE_NS namespace." >&2 ;;
    esac
    ;;
  create)
    input=$(cat)
    if grep -q dispatch-loadtest-lock <<<"$input"; then
      if [ -f "$FAKE_DIR/lock.json" ]; then
        echo 'Error from server (AlreadyExists): configmaps "dispatch-loadtest-lock" already exists' >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/lock.json"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: drive$' <<<"$input"; then
      # The drive's Job (manifests/drive.yaml), told from the runner's, which is a Job too, by its
      # role label: kept in created.yaml, and its one pod, drive-x7k2p, running until the Job is
      # deleted. AlreadyExists when a previous drive Job was left behind. drive-job.log holds
      # "create LINE SECONDS": the call's line in kubectl.log and its epoch second, with its
      # fraction.
      if [ -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo 'Error from server (AlreadyExists): jobs.batch "drive" already exists' >&2
        exit 1
      fi
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      jq -n '{items: [{metadata: {name: "drive-x7k2p", labels: {"dispatch-loadtest/role": "drive"}},
        spec: {nodeName: "node-2", containers: [{name: "drive", image: "example.io/x@sha256:00", resources: {}}]},
        status: {phase: "Running", containerStatuses: [{name: "drive", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.drive.json"
      printf 'create %s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "$EPOCHREALTIME" >>"$FAKE_DIR/drive-job.log"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: restore$' <<<"$input"; then
      # The restore Job (manifests/restore.yaml): kept in created.yaml, and its one pod,
      # restore-q8x4m, running until the Job is deleted, unless FAKE_RESTORE_NO_POD leaves it
      # pending. restore-job.log holds "create LINE", the call's line in kubectl.log.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      [ -n "${FAKE_RESTORE_NO_POD:-}" ] ||
        jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}},
          spec: {nodeName: "node-3", containers: [{name: "restore", image: "example.io/x@sha256:00", resources: {}}]},
          status: {phase: "Running", containerStatuses: [{name: "restore", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.restore.json"
      printf 'create %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: scratch-sql$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/sq.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/scratch-sql.yaml"
      printf '%s %s\n' "$(job_line)" "$(scratch_args "$name" | paste -sd' ')" >>"$FAKE_DIR/scratch-sql-calls"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/scratch-sql-events"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: migrate(-probe)?$' <<<"$input"; then
      # The migrate step's Jobs (manifests/migrate-probe.yaml, dispatch-migrate.yaml), kept by name;
      # AlreadyExists while an earlier one of the name is left.
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      if [ -f "$FAKE_DIR/job.$name.yaml" ]; then
        echo "Error from server (AlreadyExists): jobs.batch \"$name\" already exists" >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/job.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/jobs.yaml"
      rm -f "$FAKE_DIR/job.$name.polls"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      [ "$name" != migrate-dispatch ] || : >"$FAKE_DIR/seed-migrated"
    else
      # Every other create is the runner Job's (apply_manifest runner.yaml create -f -), kept as an
      # apply's render is kept in applied.yaml.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
    fi
    ;;
  apply)
    # FAKE_APPLY_FAIL=NAME: an apply of manifests/NAME (its first line is `# NAME: ...`) fails with
    # the first line left in FAKE_DIR/apply-errors, which it uses up. Each apply that goes through
    # adds its first line to FAKE_DIR/applies-ok.log.
    input=$(cat)
    if [ -n "${FAKE_APPLY_FAIL:-}" ] && [[ $input == "# $FAKE_APPLY_FAIL:"* ]] && [ -s "$FAKE_DIR/apply-errors" ]; then
      head -n1 "$FAKE_DIR/apply-errors" >&2
      sed -i 1d "$FAKE_DIR/apply-errors"
      exit 1
    fi
    printf '%s\n' "$input" >>"$FAKE_DIR/applied.yaml"
    printf -- '---\n' >>"$FAKE_DIR/applied.yaml"
    head -n1 <<<"$input" >>"$FAKE_DIR/applies-ok.log"
    ;;
  delete)
    if [[ " $* " == *" delete job migrate-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      if [ -f "$FAKE_DIR/job.$name.yaml" ]; then
        rm -f "$FAKE_DIR/job.$name.yaml" "$FAKE_DIR/job.$name.polls"
        printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      fi
      exit 0
    fi
    if [[ " $* " == *" delete job scratch-sql-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      rm -f "$FAKE_DIR/sq.$name.yaml"
      printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/scratch-sql-events"
      exit 0
    fi
    # The drive's Job, by the run's and the role's labels: its pod goes with it, and drive-job.log
    # holds "delete LINE SECONDS" as it holds the create.
    if [[ $sel == *,dispatch-loadtest/role=drive ]]; then
      rm -f "$FAKE_DIR/pods.role.drive.json"
      printf 'delete %s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "$EPOCHREALTIME" >>"$FAKE_DIR/drive-job.log"
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=restore ]]; then
      rm -f "$FAKE_DIR/pods.role.restore.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
      exit 0
    fi
    # FAKE_KILL_REMOVES: a pod deleted by name (replay-mix --kill-at) is gone from every listing
    # after it, as a pod no Deployment replaces is.
    if [ -n "${FAKE_KILL_REMOVES:-}" ] && [ -z "$sel" ] && [[ " $* " == *" delete pod "* ]]; then
      pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "pod") { print $(i + 1); exit } }' <<<"$*")
      for f in "$FAKE_DIR"/pods.json "$FAKE_DIR"/pods.role.*.json; do
        jq --arg p "$pod" '.items |= map(select(.metadata.name != $p))' "$f" >"$f.new" && mv -- "$f.new" "$f"
      done
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=dispatch ]]; then
      printf 'delete-dispatch %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/dispatch-delete.log"
      exit 0
    fi
    run=${sel#dispatch-loadtest/run=}
    if [ -f "$FAKE_DIR/lock.json" ] && [ "$(jq -r .data.run "$FAKE_DIR/lock.json")" = "$run" ]; then
      rm -f "$FAKE_DIR/lock.json"
    fi
    ;;
  exec)
    # FAKE_EXEC_ERRORS=FILE: an exec fails with FILE's first line, which it uses up.
    if [ -n "${FAKE_EXEC_ERRORS:-}" ] && [ -s "$FAKE_EXEC_ERRORS" ]; then
      head -n1 "$FAKE_EXEC_ERRORS" >&2
      sed -i 1d "$FAKE_EXEC_ERRORS"
      exit 1
    fi
    # FAKE_RUNNER_EXEC_FAIL=FILE: once FILE exists, every exec into the runner pod fails the way
    # kubectl answers an exec into a pod that has gone -- the reads of a job's .rc and .log and
    # the kill by its recorded pid alike, so nothing of that pod can be read or killed any more.
    if [ -n "${FAKE_RUNNER_EXEC_FAIL:-}" ] && [ -f "$FAKE_RUNNER_EXEC_FAIL" ] && [ "$ctr" = runner ]; then
      echo 'error: cannot exec into a container in a completed pod; current phase is Failed' >&2
      exit 1
    fi
    # The drive's pod, drive-x7k2p: its sampling stream gives one block of the drive's container
    # (memory.max 8Gi) and then stays open; every other exec runs here as it would there, with each
    # /work of its arguments mapped to FAKE_DIR/drive/work, which the fake cp fills. So the start
    # runs cluster.sh's own script on its standard input, and the job it starts is the run's fake
    # loadgen open-docs, whose pid, log and exit status files are the ones cluster.sh then reads and
    # signals.
    drive_re=' exec (-i )?(drive-[a-z0-9]+) -c '
    if [[ " $* " =~ $drive_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      case $c in
        "sh -c while :; do"*)
          printf 'usage_usec 2000000\nthrottled_usec 0\ncpu_max 400000 100000\nmemory_current 1073741824\ninactive_file 4096\nmemory_max 8589934592\nend\n'
          if [ -z "${FAKE_SAMPLE:-}" ]; then
            while [ -d "$FAKE_DIR" ]; do
              read -r -t 1 || :
            done <>"$FAKE_DIR/sample-hold"
          fi
          exit 0
          ;;
        *"kill -TERM"*)
          [ ! -f "$FAKE_DIR/clock" ] || cat -- "$FAKE_DIR/clock" >"$FAKE_DIR/drive-term-at"
          ;;
      esac
      mkdir -p "$FAKE_DIR/drive/work"
      "${cmd[@]//\/work/$FAKE_DIR/drive/work}"
      exit $?
    fi
    # The restore's pod, restore-q8x4m. On the copy's Postgres pod the one exec is loadgen restore
    # with the copy's DSN on its standard input: the fake records the command (restore-runs) and that
    # input (restore-stdin) in place of loadgen. FAKE_RESTORE=refuse answers as loadgen refuses a
    # changed part, naming it; otherwise it records the source as loadgen does (restore-source, which
    # the fake psql reads), its snapshot FAKE_RESTORE_SNAPSHOT or 2026-12-19T03:00:00.123456Z. A
    # script that gives psql its login (pq), the restore of a database outside the pod and the SQL
    # pod's, runs here as that pod runs it, with each /work of its arguments mapped to
    # FAKE_DIR/restore/work, its loadgen the run's fake one and its psql the fake below.
    restore_re=' exec (-i )?(restore-[a-z0-9]+) -c '
    if [[ " $* " =~ $restore_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.restore.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      if [[ $c == *"pq() {"* ]]; then
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
        mkdir -p "$FAKE_DIR/restore/work"
        "${cmd[@]//\/work/$FAKE_DIR/restore/work}"
        exit $?
      fi
      printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
      cat >"$FAKE_DIR/restore-stdin"
      if [ "${FAKE_RESTORE:-}" = refuse ]; then
        echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
        exit 1
      fi
      jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "${cmd[5]:-}" \
        '{kind: "dump", snapshot_time: $s, dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819"}' >"$FAKE_DIR/restore-source"
      echo "restore: restored the dump; the copy's source: $(cat "$FAKE_DIR/restore-source")"
      exit 0
    fi
    case $c in
      # What each stand-in served (stand_in_served, STAND_IN_SERVED_ROUTE), read from a Dispatch
      # pod: each key the stand-in at that host serves, 10 answers more at each read of that host
      # (FAKE_DIR/served-<host> counts them) and, for the file store's, FAKE_SERVED_REFUSED
      # refusals more; a host FAKE_SERVED_DOWN names is not reached.
      *"curl -fsS"*"/loadgen/served")
        served_host=${cmd[-1]#*://}
        served_host=${served_host%%[.:]*}
        if [[ " ${FAKE_SERVED_DOWN:-} " == *" $served_host "* ]]; then
          echo "curl: (7) Failed to connect to $served_host" >&2
          exit 7
        fi
        served_n=0
        [ ! -f "$FAKE_DIR/served-$served_host" ] || served_n=$(cat "$FAKE_DIR/served-$served_host")
        served_n=$((served_n + 1))
        echo "$served_n" >"$FAKE_DIR/served-$served_host"
        case $served_host in
          stub-chat) served_keys='chat model_gateway' ;;
          stub-merge-window) served_keys=merge_window ;;
          stub-identity) served_keys=identity ;;
          stub-broker) served_keys=secrets_broker ;;
          stub-embed) served_keys=embed ;;
          stub-legion) served_keys=legion ;;
          storage) served_keys=file_store ;;
          *) served_keys=unknown ;;
        esac
        jq -cn --arg keys "$served_keys" --argjson n "$served_n" --argjson r "${FAKE_SERVED_REFUSED:-0}" \
          '[$keys | split(" ")[] | {(.): {alive: true, answered: (10 * $n), refused: (if . == "file_store" then $r * $n else 0 end)}}] | add'
        ;;
      # loadgen legion-settings in the runner (stub_legion_start), which names the Legion stand-in in
      # each project's setting as a signed-in person: each run recorded in legion-settings-runs; it
      # fails, as a refused setting does, where FAKE_LEGION_SETTINGS_FAIL is set.
      *"/work/loadgen legion-settings "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/legion-settings-runs"
        if [ -n "${FAKE_LEGION_SETTINGS_FAIL:-}" ]; then
          echo 'loadgen legion-settings: naming the stand-in in LGB'"'"'s Legion setting answered 403' >&2
          exit 1
        fi
        ;;
      # The file store's stand-in's certificate, which it writes once it holds its port.
      "cat /work/stub-file-store/cert.pem") printf -- '-----BEGIN CERTIFICATE-----\nc3RvcmU=\n-----END CERTIFICATE-----\n' ;;
      # A prewarm step's poll of a fresh connection to the copy's database (# prewarm-ready), which
      # prints the time the first one was accepted; each poll's script goes into prewarm-runs.
      *"# prewarm-ready"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        date -u +%Y-%m-%dT%H:%M:%S.%3NZ
        ;;
      # loadgen hnsw-count on the DSN the runner composes, each call's script into hnsw-runs. With
      # FAKE_HNSW=refuse a count with -compare refuses, naming the index, as loadgen does one whose
      # bytes or distinct indexed values at the multiple are below 0.9 times the multiples' ratio
      # times its count at multiple 1; with FAKE_HNSW=fail-m1 the count at multiple 1 fails. The
      # count at multiple 1, prepare's on its 1x clone beside the copy's multiply, holds until the
      # copy's last step has started (copy-rank-copy in runner-starts, at most 30 s), as a graph
      # build at multiple 1 can outlast the multiply, so a count at ten times before the join comes
      # first.
      *"/work/loadgen hnsw-count "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/hnsw-runs"
        if [[ $c == *" -multiple 1 "* ]]; then
          for _ in $(seq 300); do
            ! grep -q '^copy-rank-copy ' "$FAKE_DIR/runner-starts" 2>/dev/null || break
            read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
          done
          if [ "${FAKE_HNSW:-}" = fail-m1 ]; then
            echo 'loadgen hnsw-count: reading meaning_vectors_p0_hnsw: canceling statement due to statement timeout' >&2
            exit 1
          fi
        fi
        if [ "${FAKE_HNSW:-}" = refuse ] && [[ $c == *" -compare "* ]]; then
          echo 'loadgen hnsw-count: index meaning_vectors_p0_hnsw holds 81234567 bytes at multiple 12, below 0.9 x 12 times its 9000000 bytes at multiple 1' >&2
          exit 1
        fi
        echo 'loadgen hnsw-count: 3 HNSW indexes of embeddings and of meaning_vectors partitions counted'
        ;;
      # loadgen prewarm-report, each call into prewarm-runs.
      "/work/loadgen prewarm-report "*) printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs" ;;
      # loadgen prewarm-rate of a step's prewarm-log.txt, each call into prewarm-runs; it writes its
      # -out file, and with FAKE_PREWARM_RATE_NONE exits 1, as loadgen does when no pass ended.
      "/work/loadgen prewarm-rate "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        graph_out=${c##* -out }
        mkdir -p "$FAKE_DIR/runner${graph_out%/*}"
        if [ -n "${FAKE_PREWARM_RATE_NONE:-}" ]; then
          printf '{"passes": []}\n' >"$FAKE_DIR/runner$graph_out"
          exit 1
        fi
        printf '{"passes": [{"partitions": 2}]}\n' >"$FAKE_DIR/runner$graph_out"
        ;;
      # loadgen graph-walkable on the DSN the runner composes, each call's script into graph-runs.
      # As loadgen reads its -stall-log through the wait, the fake waits up to 10 s for that file to
      # hold a line and records what it holds then, "<stall-log>: <its first line>", into
      # graph-stall-logs. It writes its -out file in the runner and gives up as loadgen does: exit 1
      # (gave_up stalled, walkable_at null) for the step FAKE_GRAPH_COLD's wait before its replay
      # and for the prewarm step FAKE_GRAPH_COLD_PREWARM's wait after its ready time, exit 3
      # (gave_up late) for the step FAKE_GRAPH_LATE's and exit 4 (gave_up stall-log) for the step
      # FAKE_GRAPH_STALL_BAD's.
      *"/work/loadgen graph-walkable "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/graph-runs"
        graph_out=${c##* -out }
        graph_out=${graph_out%%[[:space:]]*}
        mkdir -p "$FAKE_DIR/runner${graph_out%/*}"
        stall=${c##* -stall-log }
        stall=${stall%%[[:space:]]*}
        if [ "$stall" != "$c" ]; then
          for _ in $(seq 100); do
            [ ! -s "$FAKE_DIR/runner$stall" ] || break
            read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
          done
          printf '%s: %s\n' "$stall" "$(head -n1 "$FAKE_DIR/runner$stall" 2>/dev/null)" >>"$FAKE_DIR/graph-stall-logs"
        fi
        if { [ -n "${FAKE_GRAPH_COLD:-}" ] && [ "$graph_out" = "/work/steps/$FAKE_GRAPH_COLD/graphs-warm.json" ]; } ||
          { [ -n "${FAKE_GRAPH_COLD_PREWARM:-}" ] && [ "$graph_out" = "/work/steps/prewarm-$FAKE_GRAPH_COLD_PREWARM/graphs-warm-$FAKE_GRAPH_COLD_PREWARM.json" ]; }; then
          printf '{"walkable_at": null, "gave_up": "stalled"}\n' >"$FAKE_DIR/runner$graph_out"
          echo 'loadgen graph-walkable: the stall log did not grow for 30m0s: meaning_vectors_p0_hnsw is not walkable' >&2
          exit 1
        fi
        if [ -n "${FAKE_GRAPH_LATE:-}" ] && [ "$graph_out" = "/work/steps/$FAKE_GRAPH_LATE/graphs-warm.json" ]; then
          printf '{"walkable_at": null, "gave_up": "late"}\n' >"$FAKE_DIR/runner$graph_out"
          echo 'loadgen graph-walkable: the deadline passed: meaning_vectors_p0_hnsw is not walkable' >&2
          exit 3
        fi
        if [ -n "${FAKE_GRAPH_STALL_BAD:-}" ] && [ "$graph_out" = "/work/steps/$FAKE_GRAPH_STALL_BAD/graphs-warm.json" ]; then
          printf '{"walkable_at": null, "gave_up": "stall-log"}\n' >"$FAKE_DIR/runner$graph_out"
          echo "loadgen graph-walkable: reading the stall log $stall: line 2: a pass end line without its partitions" >&2
          exit 4
        fi
        printf '{"walkable_at": "%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$FAKE_DIR/runner$graph_out"
        echo 'loadgen graph-walkable: every meaning graph is walkable'
        ;;
      # loadgen neighbour-seed on the DSN the runner composes, each call's script into neighbour-runs.
      *"/work/loadgen neighbour-seed "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/neighbour-runs"
        echo 'loadgen neighbour-seed: made loadtest_neighbour_broker and loadtest_neighbour_daemons'
        ;;
      # loadgen neighbour-drive's line once its schedule starts, which the replay waits for.
      "grep -qF neighbour-drive: driving"*) ;;
      # The copy's record as the runner holds it, its multiple FAKE_COPY_MULTIPLE or 10.
      "cat /work/copy/copy.json") jq -cn --argjson m "${FAKE_COPY_MULTIPLE:-10}" '{schema: 1, copy_id: "copy-20261219T030000Z", multiple: $m}' ;;
      # shape's read of the measured replay's search p95 of its request lines, FAKE_SEARCH_P95 or 0.8 s.
      "cat /work/steps/shape/judge-input.json") jq -cn --argjson p "${FAKE_SEARCH_P95:-0.8}" '{request_line_p95: {search: $p}}' ;;
      # The count at multiple 1 in the copy's step directory, there but where FAKE_HNSW_M1_MISSING.
      "test -s /work/copy/hnsw-m1.json") [ -z "${FAKE_HNSW_M1_MISSING:-}" ] || exit 1 ;;
      # prepare's loadgen job-files of the copy's step directory: the call's arguments into
      # job-files-runs and one framed line.
      'sh -c cd /work/copy '*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        printf 'loadtest-file %s prepare.json begin 0 %s 0\nloadtest-file %s prepare.json end\n' \
          "${cmd[4]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[4]:-run}"
        ;;
      # The copy target guard (copy_guard): the runner's sh composes the DSN of DSN_DBNAME and runs
      # loadgen copy -check-target. The fake answers it in place of loadgen. FAKE_GUARD=broker
      # refuses the guard on dispatch, FAKE_RANK_GUARD=broker the one on the ranking copy
      # (DSN_DBNAME=dispatch_rank), naming broker as the guard refuses a database that still holds
      # it; any other value passes. Each call is recorded so a part sees it ran.
      *"copy -check-target"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/guard-runs"
        guard_kind=${FAKE_GUARD:-pass}
        [[ $c != *DSN_DBNAME=dispatch_rank* ]] || guard_kind=${FAKE_RANK_GUARD:-pass}
        if [ "$guard_kind" = broker ]; then
          echo 'loadgen copy: refusing Cloud SQL clone: database "broker" still exists (INFRA-7289 deletes every database but dispatch and the system ones before the copy)' >&2
          exit 1
        fi
        exit 0
        ;;
      # start --reuse-copy's completeness check (reuse_check_complete): loadgen copy -check-complete
      # reads the clone's public.loadtest_copy_progress and exits 0 only when its -copy-id is a
      # complete copy. The fake answers it in place of loadgen, recording the call with its copy-id.
      # FAKE_REUSE=foreign refuses (the copy-id is not the clone's complete copy); any other value
      # passes.
      *"copy -check-complete"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/reuse-checks"
        if [ "${FAKE_REUSE:-pass}" = foreign ]; then
          echo 'loadgen copy: copy-id is not a complete copy in public.loadtest_copy_progress (a foreign or unfinished copy)' >&2
          exit 1
        fi
        exit 0
        ;;
      # replay-mix: loadgen fleet-peers reads the copy's server_processes for fleet.json. The fake
      # records the call; its script composes the DSN but carries no credential on a command line.
      *"/work/loadgen fleet-peers"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/fleet-peers-runs"
        ;;
      # cluster.sh copy step 2: the clone's ranking through dispatch-rank. The runner reads the
      # ranking copy's DSN on standard input and runs loadgen copy -rank -rank-side clone, then
      # touches the step dir's marker so copy --resume skips it; the fake records the call and the
      # marker without running loadgen.
      *"copy -rank -rank-side clone"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/rank-clone-runs"
        : >"$FAKE_DIR/rank-clone-done"
        exit 0
        ;;
      # cluster.sh copy --resume's read of the step dir's clone-ranking marker (copy_rank_clone_done).
      'sh -c test -e "$1" sh '*)
        [ -f "$FAKE_DIR/rank-clone-done" ]
        exit $?
        ;;
      "sh -c while :; do"*)
        if [ -n "${FAKE_EXEC_FAIL:-}" ]; then
          echo 'error: unable to upgrade connection: container not found ("envoy-dispatch")' >&2
          exit 1
        elif [ -n "${FAKE_SAMPLE:-}" ]; then
          printf 'usage_usec 123456\nthrottled_usec 0\ncpu_max 1600000 100000\nmemory_current 1048576\ninactive_file 4096\nmemory_max 34359738368\nend\n'
        else
          # Keep the idle exec stream open on a read/write FIFO without a child.
          # sample_role_once sends TERM to this PID when parse_samples stops reading.
          while [ -d "$FAKE_DIR" ]; do
            read -r -t 1 || :
          done <>"$FAKE_DIR/sample-hold"
        fi
        ;;
      # A runner job's start (runner_start). One started with the copy's credentials (-c) runs the
      # runner's own script here, on the fake runner's /work with this call's standard input, so
      # the script itself writes the credentials and its job's EXIT trap removes them; the job it
      # starts is credential_reader, in place of the loadgen command the start line names.
      # FAKE_RUNNER_EXEC_FAIL_AT_START: the pod goes away once the job runs in it, so the start is
      # the last exec of the runner that answers, and a step has nothing left but its wait.
      "sh -c name="*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/runner-starts"
        if [[ ${cmd[2]} == *'read -r v'* ]]; then
          mkdir -p "$FAKE_DIR/runner/work"
          # The directory the start claims is in its script (runner_start -c DIR), and it is the
          # one the job's -…-file flags name.
          [[ ${cmd[2]} =~ secrets=\'(/work/secrets/[A-Za-z0-9._-]+)\' ]] || { echo "fake kubectl exec: a start given credentials names no directory: $c" >&2; exit 1; }
          claimed=${BASH_REMATCH[1]}
          flags_name_dir "$claimed" "${cmd[@]:5}" || exit 1
          sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "${cmd[4]}" \
            sh -c "$credential_reader" sh "${cmd[4]}" "$FAKE_DIR/runner$claimed" "$FAKE_DIR/runner-credentials" || exit $?
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_START:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        ;;
      # replay_checksum: the runner's own script too, with credential_reader and then the checksum
      # line standing in for loadgen replay-checksum.
      'sh -c secrets=$1; '*)
        if [ "${cmd[5]:-} ${cmd[6]:-}" != "/work/loadgen replay-checksum" ]; then
          echo "fake kubectl exec: unexpected command given the copy's credentials: $c" >&2
          exit 1
        fi
        flags_name_dir "${cmd[4]}" "${cmd[@]:5}" || exit 1
        mkdir -p "$FAKE_DIR/runner/work"
        sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "$FAKE_DIR/runner${cmd[4]}" \
          sh -c "$credential_reader"' && echo "{\"issues\": 1047, \"md5\": \"fakemd5\"}"' \
          sh replay-checksum "$FAKE_DIR/runner${cmd[4]}" "$FAKE_DIR/runner-credentials"
        exit $?
        ;;
      # The job a stop names (runner_stop, runner_wait's bound, typing_stop) and, in a file of
      # its own so that every exact check of runner-stops keeps reading one job name per line,
      # the job a SIGKILL names (runner_wait past its grace).
      # FAKE_RUNNER_EXEC_FAIL_AT_STOP: the pod goes away with that signal, so the stop is the
      # last exec of the runner that answers (the TERM left this pod, and nothing after it does).
      # FAKE_RUNNER_EXEC_FAIL_AT_KILL: the same at the SIGKILL alone -- the TERM is answered and
      # the job ignores it (FAKE_RC_UNTIL_KILL), the SIGKILL reaches the job, and no exec of the
      # runner answers after it, so the exit status that SIGKILL makes the job record is one no
      # read can ever bring back.
      "sh -c pid="*)
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-stops"
        if [[ ${cmd[2]} == *"kill -KILL"* ]]; then
          printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-kills"
          [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_KILL:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_STOP:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        ;;
      # replay-prepare: the dump streamed into the Postgres pod, its sha256 there, the restore.
      'sh -c cat >"$1" sh '*) cat >"$FAKE_DIR/pod-dump" ;;
      "sha256sum "*) sha256sum "$FAKE_DIR/pod-dump" ;;
      pg_restore*)
        printf '%s\n' "$c" >>"$FAKE_DIR/restores"
        rm -f "$FAKE_DIR/seed-migrated"
        ;;
      "rm -f /var/lib/postgresql/copy/replay-seed.dump") ;;
      # runner_has: the runner's file (FAKE_DIR/runner, which cp fills) when it passes the test.
      'sh -c test "$1" "$2" && sha256sum "$2" sh '*)
        f=$FAKE_DIR/runner${cmd[5]}
        test "${cmd[4]}" "$f" && sha256sum "$f" || exit 1
        ;;
      # A step's directory and copy-meta file, removed from the runner once copied back, and the
      # same with heap.txt left behind when that file alone did not come back.
      # FAKE_HEAP_KEEP_REMOVE_FAIL: that second removal fails, so every file of the step stays.
      "rm -rf /work/steps/"*) ;;
      'sh -c rm -f "/work/meta/'*)
        if [ -n "${FAKE_HEAP_KEEP_REMOVE_FAIL:-}" ]; then
          echo 'error: unable to upgrade connection: container not found ("runner")' >&2
          exit 1
        fi
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-heap-kept"
        ;;
      # Browser typing: the step's document list removed from the runner when typing stops. No
      # call writes a credential of the copy there, so a token write would reach the catch-all
      # below and fail the call.
      "rm -f /work/typing/"*) ;;
      # A replay step: the runner's directories, the bundle copied in and verified there.
      "sh -c rm -rf /work/bundle"*) ;;
      "tar -C /work -xf -") cat >/dev/null ;;
      "/work/loadgen replay-verify-bundle "*) echo '{"files": 28}' ;;
      # check_dispatch_identity: the listener's answer to Dispatch's send marked with a role no
      # claim can name, which is the 400 naming the role, or FAKE_IDENTITY_ANSWER's (its body and
      # status, as IDENTITY_PROBE_SCRIPT prints them). The status EXIT is a send that did not run:
      # its body goes to standard error as kubectl's or curl's words, and the call exits 7. The
      # container the call names goes into identity-probes, and the fake clock's second, where a
      # test made FAKE_DIR/clock, into identity-probe-times.
      'sh -c printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" |'*)
        printf '%s\n' "$ctr" >>"$FAKE_DIR/identity-probes"
        [ ! -f "$FAKE_DIR/clock" ] || cat -- "$FAKE_DIR/clock" >>"$FAKE_DIR/identity-probe-times"
        # FAKE_DIR/identity-answers: answers used up first, one a line, "STATUS BODY".
        if [ -s "$FAKE_DIR/identity-answers" ]; then
          first=$(head -n1 "$FAKE_DIR/identity-answers")
          sed -i 1d "$FAKE_DIR/identity-answers"
          answer_status=${first%% *} answer_body=${first#* }
        elif [ -n "${FAKE_IDENTITY_ANSWER:-}" ]; then
          answer_status=${FAKE_IDENTITY_ANSWER##*$'\n'} answer_body=${FAKE_IDENTITY_ANSWER%$'\n'*}
        else
          answer_status=400 answer_body='{"error":"role \"-identity-probe\" is no role a claim can name","expected":["role"]}'
        fi
        if [ "$answer_status" = EXIT ]; then
          printf '%s\n' "$answer_body" >&2
          exit 7
        fi
        printf '%s\n%s' "$answer_body" "$answer_status"
        ;;
      # A build with the migrate step answers /readyz: ready, or, with FAKE_READYZ_MISSING, not ready
      # with the migrations it waits for.
      *"/readyz")
        if [ -n "${FAKE_READYZ_MISSING:-}" ]; then
          printf '{"ready":false,"missing":["migrations"]}\n'
        else
          printf '{"ready":true,"missing":[]}\n'
        fi
        ;;
      *"/healthz")
        # outbox_publisher is true only for FAKE_OUTBOX_HOLDER's pod (the exec names the pod right
        # after "exec "), so replay-mix --kill outbox-holder finds the lease holder by its /healthz.
        oh_pub=false
        [ -z "${FAKE_OUTBOX_HOLDER:-}" ] || [[ " $* " != *" exec ${FAKE_OUTBOX_HOLDER} "* ]] || oh_pub=true
        printf '{"ok":true,"nats":true,"schema_version":121,"outbox_publisher":%s}\n' "$oh_pub"
        # FAKE_QUIET: two good reads of an idle Dispatch, 40 s apart, after any quiet check's start.
        if [ -n "${FAKE_QUIET:-}" ] && [ -f "$FAKE_DIR/lock.json" ]; then
          for at in 2099-01-01T00:00:00.000000Z 2099-01-01T00:00:40.000000Z; do
            printf '{"at":"%s","role":"dispatch","pod":"dispatch-5d9c","container":"envoy-dispatch","usage_usec":5000000,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1048576,"inactive_file":0,"memory_max":"34359738368","error":""}\n' \
              "$at" >>"$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$FAKE_DIR/lock.json")/cgroup.jsonl"
          done
        fi
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream info ENVOY_NOTIFICATIONS --json")
        if [ -f "$FAKE_DIR/stream-not-ready" ]; then
          rm -- "$FAKE_DIR/stream-not-ready"
          echo "nats: stream not found" >&2
          exit 1
        fi
        echo '{"config":{"num_replicas":3}}'
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream info "*" --json") echo '{"config":{"num_replicas":3}}' ;;
      # The fixture's marker stream is listed while the fake fixturebuckets has made it and no stream
      # rm has removed it since.
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream ls --names")
        echo ENVOY_NOTIFICATIONS
        [ ! -f "$FAKE_DIR/fixture-marker" ] || echo ENVOY_TEST_FIXTURE
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream rm ENVOY_TEST_FIXTURE -f") rm -f "$FAKE_DIR/fixture-marker" ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 kv ls --names") echo interests ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 "*) ;;
      # replay-prepare's move of an older seed's id map out of the schema loadtest. With
      # FAKE_REPLAY_OLD_IDS the restored seed holds loadtest.replay_ids and loadtest.replay_anchors
      # and no public.loadtest_replay_ids until the move has run (replay-ids-move.sql, its
      # statements, one line a run), and the move leaves no schema loadtest. Above the catch-all of
      # public.loadtest_replay_ids below, which the first read names too.
      *"to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null"*)
        if [ -n "${FAKE_REPLAY_OLD_IDS:-}" ] && [ ! -f "$FAKE_DIR/replay-ids-move.sql" ]; then echo t; else echo f; fi
        ;;
      *"alter table loadtest.replay_ids set schema public"*) printf '%s\n' "${cmd[-1]}" >>"$FAKE_DIR/replay-ids-move.sql" ;;
      *"to_regnamespace('loadtest') is null"*) if [ -f "$FAKE_DIR/replay-ids-move.sql" ]; then echo t; else echo f; fi ;;
      *"public.loadtest_replay_ids"*) cat "$FAKE_DIR/replay-ids" ;;
      *"datname = 'dispatch_seed'"*) if [ -f "$FAKE_DIR/seeded" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_seed"*) : >"$FAKE_DIR/seeded" ;;
      *"datname = 'dispatch_replay'"*) if [ -f "$FAKE_DIR/replay-template" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_replay"*) : >"$FAKE_DIR/replay-template" ;;
      *"drop database if exists dispatch_replay"*) rm -f "$FAKE_DIR/replay-template" ;;
      *"to_regclass('pg_catalog.pg_stat_checkpointer')"*) echo f ;;
      *pg_stat_bgwriter*) echo '{"at": "2026-10-28T12:00:00+00:00", "bgwriter": {"buffers_clean": 0, "maxwritten_clean": 0}}' ;;
      *"select version()"*) echo 'PostgreSQL 18.6 (fake)' ;;
      *"show all"*) echo 'max_connections|800|Sets the maximum number of concurrent connections.' ;;
      *"max(version)"*) echo 121 ;;
      # The seed's counts: every key of common.sh's SEED_COUNTS_SQL (FAKE_DIR/seed-counts.sql) is
      # answered only for exactly that query, so a cluster.sh that counts less than stack.sh does
      # writes a seed.meta.json that lacks those counts; any other json_build_object read gets the
      # short object.
      *json_build_object*)
        if [ "${cmd[-1]}" = "$(<"$FAKE_DIR/seed-counts.sql")" ]; then
          echo '{"projects": 4, "issues": 1000, "comments": 2000, "artifacts": 300, "artifact_versions": 900, "ref_targets": 20, "ref_target_versions": 60, "ref_sources": 5, "artifact_refs": 40, "events": 8000}'
        else
          echo '{"projects": 4, "issues": 1000}'
        fi
        ;;
      # The stored-order evidence export: each table's CSV (a quoted field holding a line break and
      # quotes, so a record is not a line), doc_checkpoints with no row and failing for
      # 22222222-..., the issue's events, version 7's markdown as base64, and from a template
      # database (dispatch_seed or dispatch_replay) one doc_updates row and no row of the others.
      *"-d dispatch_"*"\\copy (select * from doc_updates "*) printf 'artifact_id,version,update\nfake,1,\\x01\n' ;;
      *"-d dispatch_"*"\\copy (select * from "*) printf 'artifact_id\n' ;;
      *"\\copy (select * from doc_checkpoints where artifact_id = '22222222-"*)
        echo 'ERROR:  canceling statement due to statement timeout' >&2
        exit 1
        ;;
      *"\\copy (select * from doc_checkpoints "*) printf 'artifact_id,ceiling,state\n' ;;
      *"\\copy (select * from artifacts "*) printf 'id,name\nfake,"a ""quoted""\nname"\n' ;;
      *"\\copy (select * from artifact_versions "*) printf 'number,markdown\n1,"# One\n\nbody"\n7,"# Seven ""x"""\n' ;;
      *"\\copy (select * from doc_updates "*) printf 'version,update\n1,\\x01\n2,\\x02\n3,\\x03\n' ;;
      *"\\copy (select * from doc_snapshots "*) printf 'artifact_id,name,version,state\nfake,main,3,\\x03\n' ;;
      *"\\copy (select e.* from events e "*) printf 'id,issue_key,seq,type,payload\n1,LGA-1,1,doc.updated,"{""a"":\n1}"\n2,LGA-1,2,doc.updated,{}\n' ;;
      *"encode(convert_to(markdown, 'UTF8'), 'base64')"*"number = 7 "*) printf '# Seven "x"\n\nbody\n' | base64 ;;
      # replay-prepare's migration 20261111210103 repair checks and statement. With
      # FAKE_MIGRATE_REFUSE_NULL_DEFAULT the restored seed is older than 0116, whose column the migrate
      # step adds, so the column is there only once a migrate Job of Dispatch has been created since
      # the seed's restore (seed-migrated).
      *"column_name = 'default_assignee'"*)
        if [ -n "${FAKE_REPLAY_NULL_DEFAULT:-}" ] && { [ -z "${FAKE_MIGRATE_REFUSE_NULL_DEFAULT:-}" ] || [ -f "$FAKE_DIR/seed-migrated" ]; }; then
          echo 1
        fi
        ;;
      *"select string_agg(key, ', ' order by key) from projects where default_assignee is null"*)
        [ -z "${FAKE_REPLAY_NULL_DEFAULT:-}" ] || [ -f "$FAKE_DIR/default-assignee-repaired" ] || echo LINUX
        ;;
      *"update projects set default_assignee = (select lower(email) from people order by email limit 1) where default_assignee is null"*)
        printf '%s\n' "${cmd[-1]}" >"$FAKE_DIR/default-assignee-repair.sql"
        : >"$FAKE_DIR/default-assignee-repaired"
        ;;
      *"select lower(email) from people order by email limit 1"*)
        [ -z "${FAKE_REPLAY_NULL_DEFAULT:-}" ] || [ "$FAKE_REPLAY_NULL_DEFAULT" = EMPTY ] || printf '%s\n' "$FAKE_REPLAY_NULL_DEFAULT"
        ;;
      # The restore's reads of what it loaded: the source loadgen restore recorded (none before a
      # restore), and the database's size, FAKE_RESTORED_BYTES or 10 GiB.
      *"select record::text from loadtest_restore.source"*)
        [ -f "$FAKE_DIR/restore-source" ] || { echo 'ERROR:  relation "loadtest_restore.source" does not exist' >&2; exit 1; }
        cat "$FAKE_DIR/restore-source"
        ;;
      *"select pg_database_size('dispatch')"*) echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
      psql*) ;;
      *cpuinfo*) printf 'model name\t: Fake CPU @ 2.00GHz\n' ;;
      # Dispatch's container keeps its 16-core limit; Postgres's reads FAKE_DIR/cpu.max.
      "cat /sys/fs/cgroup/cpu.max") if [ "$ctr" = envoy-dispatch ]; then echo '1600000 100000'; else cat "$FAKE_DIR/cpu.max"; fi ;;
      # The Postgres data volume (pg_disk). FAKE_PG_DF_SEQ names a file of `size used avail`
      # lines, one per read, the last repeated; with none, a 100Gi volume a tenth used.
      # FAKE_PG_DF_DELAY=S: this read takes a while -- it leaves FAKE_DIR/pg-df-started behind
      # and answers once the test has written FAKE_DIR/pg-df-go, or S seconds have passed. It
      # waits in 0.05 s naps, which the fake sleep hands to the real one whatever
      # FAKE_FAST_SLEEP shortens, so a signal sent once the marker is there lands while the
      # caller is inside this exec, with every other sleep of its loop still fast.
      "df -B1 --output=size,used,avail /var/lib/postgresql/copy")
        if [ -n "${FAKE_PG_DF_DELAY:-}" ]; then
          : >"$FAKE_DIR/pg-df-started"
          df_until=$((EPOCHSECONDS + FAKE_PG_DF_DELAY))
          until [ -f "$FAKE_DIR/pg-df-go" ] || ((EPOCHSECONDS >= df_until)); do sleep 0.05; done
        fi
        df_line='107374182400 10737418240 96636764160'
        if [ -n "${FAKE_PG_DF_SEQ:-}" ] && [ -s "$FAKE_PG_DF_SEQ" ]; then
          df_line=$(head -n1 "$FAKE_PG_DF_SEQ")
          [ "$(wc -l <"$FAKE_PG_DF_SEQ")" -le 1 ] || sed -i 1d "$FAKE_PG_DF_SEQ"
        fi
        printf '%s %s %s\n%s\n' 1B-blocks Used Avail "$df_line"
        ;;
      # A hub pod's data volume (hub_store_read): busybox df -Pk's header and one line, in KiB.
      # FAKE_HUB_DF_DIR=DIR holds, for each pod, a file DIR/<pod> of `size used` KiB lines, one a
      # read, the last repeated; a pod with none answers a 114Gi volume a tenth used.
      # FAKE_HUB_DF_FAIL=POD: that pod's read fails as an exec into a gone container does.
      "df -Pk /data")
        hub_pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "exec") { print $(i + 1); exit } }' <<<"$*")
        if [ "$hub_pod" = "${FAKE_HUB_DF_FAIL:-}" ]; then
          echo "error: unable to upgrade connection: container not found (\"nats\") in $hub_pod" >&2
          exit 1
        fi
        hub_line='119537664 11953766'
        hub_seq=${FAKE_HUB_DF_DIR:-}/$hub_pod
        if [ -n "${FAKE_HUB_DF_DIR:-}" ] && [ -s "$hub_seq" ]; then
          hub_line=$(head -n1 "$hub_seq")
          [ "$(wc -l <"$hub_seq")" -le 1 ] || sed -i 1d "$hub_seq"
        fi
        read -r hub_size hub_used <<<"$hub_line"
        printf 'Filesystem           1024-blocks    Used Available Capacity Mounted on\n/dev/sdb %s %s %s %s%% /data\n' \
          "$hub_size" "$hub_used" "$((hub_size - hub_used))" "$((hub_used * 100 / hub_size))"
        ;;
      # The runner jobs that have recorded no exit status (hub_store_stop), one name a line from
      # FAKE_DIR/runner-running, none where it is absent.
      'sh -c for p in /work/logs/*.pid; '*) cat -- "$FAKE_DIR/runner-running" 2>/dev/null || true ;;
      # browsertype's exit status (FAKE_TYPING_RC, default 0) and its peer lines: with exit 1, a
      # third peer that failed to connect.
      "cat /work/logs/typing-"*.rc) echo "${FAKE_TYPING_RC:-0}" ;;
      "cat /work/logs/typing-"*.log)
        printf 'artifact=a peer=0 sent=40 skipped=1 errors=0 error=""\nartifact=a peer=1 sent=38 skipped=0 errors=0 error=""\n'
        [ "${FAKE_TYPING_RC:-0}" = 0 ] || printf 'artifact=b peer=0 sent=0 skipped=0 errors=1 error="websocket: bad handshake"\n'
        ;;
      # The stub embedder's, the answerer's and the sign-in's stand-ins' certificates, which each
      # writes once it holds its port, and the secrets broker's stand-in's log line that it serves,
      # which it writes then too. FAKE_STAND_IN_DOWN names a stand-in that never takes its port, so
      # it writes none.
      "cat /work/stub-embed/"*"/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-embed ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\nZmFrZQ==\n-----END CERTIFICATE-----\n'
        ;;
      "cat /work/stub-chat/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-chat ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\nY2hhdA==\n-----END CERTIFICATE-----\n'
        ;;
      "cat /work/stub-identity/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-identity ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\naWRlbnRpdHk=\n-----END CERTIFICATE-----\n'
        ;;
      "grep -qF loadgen stub-broker: serving http:// /work/logs/stub-broker.log") [ "${FAKE_STAND_IN_DOWN:-}" != stub-broker ] || exit 1 ;;
      "cat /work/logs/"*.rc)
        # FAKE_RC_UNTIL_STOP: the job has no exit status until something stops it (the disk
        # watcher), as a job that still runs has none. At most 200 reads, so a watcher that never
        # fires fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_STOP:-}" ] && [ ! -s "$FAKE_DIR/runner-stops" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-polls" ] || polls=$(cat "$FAKE_DIR/rc-polls")
          if [ "$polls" -lt 200 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_UNTIL_KILL: the job ignores the SIGTERM, so it records no exit status until a
        # SIGKILL reaches it (runner-kills), which is what the runner's sh wrapper does. The
        # wait polls the file on while the grace it gives the TERM runs out, so the cap here is
        # 2000 reads, again so that a wait that never kills fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_KILL:-}" ] && [ ! -s "$FAKE_DIR/runner-kills" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-kill-polls" ] || polls=$(cat "$FAKE_DIR/rc-kill-polls")
          if [ "$polls" -lt 2000 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-kill-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_FAIL_JOB=NAME: the runner job NAME records exit status 1.
        if [ -n "${FAKE_RC_FAIL_JOB:-}" ] && [ "$c" = "cat /work/logs/$FAKE_RC_FAIL_JOB.rc" ]; then
          echo 1
          exit 0
        fi
        # FAKE_COPY_FULL_FAIL_ONCE: cluster.sh copy's multiply (job copy-multiply) records a
        # non-zero exit once, so copy --resume re-runs it; later reads of its .rc pass.
        if [ -n "${FAKE_COPY_FULL_FAIL_ONCE:-}" ] && [ "$c" = "cat /work/logs/copy-multiply.rc" ] && [ ! -f "$FAKE_DIR/copy-full-failed" ]; then
          : >"$FAKE_DIR/copy-full-failed"
          echo 1
        else
          echo 0
        fi
        ;;
      "cat /work/logs/"*) echo 'fake runner log' ;;
      "cat /work/seed.json") echo '{"projects": ["LGA"]}' ;;
      # loadgen pr-subscribers' record (replay_pr_subscribers_start), which the job writes once the
      # listener has taken its sessions. FAKE_PR_SUBSCRIBERS_DOWN: a job that registers none.
      "test -s /work/steps/"*"/pr-subscribers.json") [ -z "${FAKE_PR_SUBSCRIBERS_DOWN:-}" ] || exit 1 ;;
      # loadgen pr-heads' list of the copy's heads, which github_fake_start reads for the fake's
      # -repos: two of repositories production's merge window does not name, and one of one it
      # does. FAKE_SEEDED_HEADS_EMPTY: a copy that holds no head. FAKE_SEEDED_HEADS_LARGE: 12,000
      # heads of acme/widgets, a list past 1 MiB.
      "cat /work/copy/seeded-heads.json")
        if [ -n "${FAKE_SEEDED_HEADS_EMPTY:-}" ]; then
          echo '{"multiple": 10, "written": 0, "heads": []}'
        elif [ -n "${FAKE_SEEDED_HEADS_LARGE:-}" ]; then
          jq -cn '{multiple: 10, written: 12000, heads: [range(1; 12001) | {repo: "acme/widgets", number: ., sha: ("0000000000000000000000000000000000000000" + tostring | .[-40:]), state: "open", check_runs: 1, seeded: true}]}'
        else
          echo '{"multiple": 10, "written": 3, "heads": [{"repo": "acme/widgets", "number": 7, "sha": "1111111111111111111111111111111111111111", "state": "open", "check_runs": 3, "seeded": false}, {"repo": "acme/gears", "number": 9, "sha": "2222222222222222222222222222222222222222", "state": "merged", "check_runs": 2, "seeded": true}, {"repo": "cybermonklabs/legion", "number": 11, "sha": "3333333333333333333333333333333333333333", "state": "open", "check_runs": 1, "seeded": true}]}'
        fi
        ;;
      "tar -C /work/steps/"*)
        # Each step's meta.json starts now, so the steps' start order is the order they ran.
        jq --arg start "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" '.start = $start' "$FAKE_DIR/stepdir/meta.json" >"$FAKE_DIR/meta.tmp"
        mv "$FAKE_DIR/meta.tmp" "$FAKE_DIR/stepdir/meta.json"
        # FAKE_COPY_BACK_FAIL: the stream is cut mid-file and the exec fails, as the API server's
        # cut of a 1 GB heap.txt once did. meta.json is whole and summary.json is padded with
        # incompressible bytes, so the cut falls inside it.
        if [ -n "${FAKE_COPY_BACK_FAIL:-}" ]; then
          cutdir=$FAKE_DIR/cut-stepdir
          rm -rf "$cutdir" && mkdir -p "$cutdir"
          cp "$FAKE_DIR/stepdir/meta.json" "$cutdir/meta.json"
          { printf '{"config": {"step": "fake"}, "pad": "'; head -c 100000 /dev/urandom | base64 -w0; printf '"}\n'; } >"$cutdir/summary.json"
          tar -C "$cutdir" -czf - ./meta.json ./summary.json | head -c 20000
          echo 'error: unable to upgrade connection: error dialing backend: EOF' >&2
          exit 1
        fi
        # The copy-back streams everything but heap.txt, compressed; heap.txt comes separately.
        tar -C "$FAKE_DIR/stepdir" --exclude=./heap.txt -czf - .
        ;;
      # FAKE_HEAP_EXISTS_FAIL: the read of whether the runner holds heap.txt fails, on an error
      # kube_read does not retry.
      "sh -c if test -f "*)
        if [ -n "${FAKE_HEAP_EXISTS_FAIL:-}" ]; then
          echo 'error: unable to upgrade connection: container not found ("runner")' >&2
          exit 1
        fi
        if [ -f "$FAKE_DIR/stepdir/heap.txt" ]; then echo yes; else echo no; fi
        ;;
      # FAKE_HEAP_COPY_FAIL: the heap.txt stream alone fails (every try), while every other file
      # of the step came back in the stream above.
      "gzip -1 -c /work/steps/"*)
        if [ -n "${FAKE_HEAP_COPY_FAIL:-}" ]; then
          echo 'error: unable to upgrade connection: error dialing backend: EOF' >&2
          exit 1
        fi
        gzip -1 -c "$FAKE_DIR/stepdir/heap.txt"
        ;;
      # The step's prewarm log (replay_prewarm_stream_start), in the fake runner's /work: made empty
      # before the wait, then appended to by each Dispatch pod's stream with this call's standard
      # input.
      "touch /work/"*) mkdir -p "$FAKE_DIR/runner${cmd[1]%/*}" && : >>"$FAKE_DIR/runner${cmd[1]}" ;;
      "sh -c cat >>/work/"*) cat >>"$FAKE_DIR/runner${cmd[2]#cat >>}" ;;
      chmod* | mkdir*) ;;
      # The stored-order check: the runner's own script, on the fake runner's /work (where cp put
      # the fake envoy-dispatch), with this call's standard input and its exit status.
      "sh -c IFS= read -r DATABASE_URL;"*)
        sh -c "${cmd[2]//\/work\//$FAKE_DIR/runner/work/}" "${cmd[@]:3}"
        exit $?
        ;;
      # replay-mix: loadgen judge-input assembles the step's files in the runner. The fake records
      # the call and succeeds in place of loadgen.
      "/work/loadgen judge-input "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/judge-input-runs"
        if [ -n "${FAKE_JUDGE_INPUT_FAIL:-}" ]; then
          echo 'loadgen judge-input: summary.json: no such file' >&2
          exit 1
        fi
        ;;
      # replay-mix: loadgen job-files writes the step's framed files to the runner's standard output,
      # which cluster.sh forwards to the Job's log. The fake records the call and prints one framed
      # line that holds no credential, so a part can prove no Secret value reaches the Job's log.
      'sh -c cd "/work/steps/'*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        printf 'loadtest-file %s judge-input.json begin 0 %s 0\nloadtest-file %s judge-input.json end\n' \
          "${cmd[5]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[5]:-run}"
        ;;
      # replay-mix: copy.json, the census and the rankings copied into the runner's step dir.
      'sh -c d=/work/steps/'*) ;;
      # replay-mix: the stub embedder's log copied into the step directory, where judge-input reads
      # it; each copy a line of runner-cps.
      "cp /work/logs/stub-embed-"*) printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/runner-cps" ;;
      *)
        echo "fake kubectl exec: unexpected command: $c" >&2
        exit 1
        ;;
    esac
    ;;
  # A probe's log: migrate's usage for an image that carries envoy-dispatch migrate, else the
  # refusal of a build before it; a migrate Job's log: its failure, or its completion line.
  logs)
    case " $* " in
      # A scratch-instance tool's Job's log: the reason it failed, or its progress and, for create,
      # clone, set and start, its instance line, its tier, edition and zone the call's own. create and
      # clone name the instance as the tool does, the test's prefix, PART and a suffix of their own.
      *" job/scratch-sql-"*)
        for a in "$@"; do [[ $a != job/scratch-sql-* ]] || name=${a#job/}; done
        mapfile -t sq < <(scratch_args "$name")
        if scratch_failed "$name"; then
          printf 'scratch tool: %s %s: waiting for the operation\n' "${sq[0]}" "${sq[1]}"
          printf 'scratch tool: %s %s: Cloud SQL refused the operation: quota exceeded for the tier\n' "${sq[0]}" "${sq[1]}"
          exit 0
        fi
        case ${sq[0]} in
          create) inst=loadtest-clone-${sq[1]}-$FAKE_SCRATCH_SUFFIX ;;
          set | start) inst=${sq[1]} ;;
          clone) inst=loadtest-clone-${sq[2]}-$FAKE_SCRATCH_SUFFIX ;;
          *)
            printf 'scratch tool: %s %s: done\n' "${sq[0]}" "${sq[1]}"
            exit 0
            ;;
        esac
        tier=db-custom-32-212992 edition=ENTERPRISE zone=us-west1-b disk=PD_SSD prev=""
        for a in "${sq[@]}"; do
          [ "$prev" != --tier ] || tier=$a
          [ "$prev" != --edition ] || edition=$a
          [ "$prev" != --zone ] || zone=$a
          [ "$prev" != --storage-type ] || disk=$a
          prev=$a
        done
        # prepare's 1x clone (PART ending in -m1) answers an address of its own.
        addr=${FAKE_SCRATCH_ADDRESS:-10.9.8.7}
        [[ ${sq[0]} != clone || ${sq[2]} != *-m1 ]] || addr=10.9.8.11
        printf 'scratch tool: %s %s: done\n' "${sq[0]}" "$inst"
        printf 'instance %s\n' "$(jq -cn --arg n "$inst" --arg a "$addr" --arg t "$tier" --arg e "$edition" --arg z "$zone" --arg d "$disk" '{name: $n,
          secret: ($n + "-login"), address: $a, databaseVersion: "POSTGRES_18", zone: $z, tier: $t, edition: $e,
          availabilityType: "ZONAL", dataDiskType: $d, dataDiskSizeGb: "7000", dataDiskProvisionedIops: null,
          dataDiskProvisionedThroughput: null, dataCacheEnabled: false, databaseFlags: []}')"
        ;;
      *" job/migrate-probe "*)
        if image_carries "$(job_image migrate-probe)"; then
          echo 'Usage: envoy-dispatch migrate [--help] | migrate wait [--timeout <duration>]'
        else
          echo 'envoy-dispatch: unknown subcommand "migrate"; the subcommands are backfill-block-ids, census, stored-order, and envoy-dispatch with no argument serves'
        fi
        ;;
      *" job/migrate-"*)
        for a in "$@"; do [[ $a != job/migrate-* ]] || name=${a#job/}; done
        if [ -n "${FAKE_MIGRATE_POD_GONE:-}" ] && migrate_ended "$name"; then
          echo 'error: timed out waiting for the condition' >&2
          exit 1
        fi
        text=$(migrate_fail_text)
        if [ -n "$text" ]; then echo "$text"; else echo 'migrate: completed release build fake'; fi
        ;;
      # A Dispatch pod's followed log (-f), which ends here once printed: the lines of its
      # meaning-vector prewarm, one in each build's words, among its other lines.
      *" -c envoy-dispatch -f ")
        printf '%s\n' 'time=2026-12-22T10:00:00Z level=INFO msg="http: GET /readyz 200"' \
          'time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"' \
          'time=2026-12-22T10:00:02Z level=INFO msg="outbox: published 12"' \
          'time=2026-12-22T10:00:03Z level=INFO msg="dispatch: meaning vector prewarm session read 3 partitions"'
        ;;
      *) echo 'fake log line' ;;
    esac
    ;;
  # A port-forward: the lines kubectl prints once it listens, on the port this fake always takes,
  # and then held until it is killed, as kubectl holds one.
  port-forward)
    printf 'Forwarding from 127.0.0.1:14222 -> 4222\nForwarding from [::1]:14222 -> 4222\n'
    exec tail -f /dev/null
    ;;
  cp)
    # A copy into the runner lands under FAKE_DIR/runner, where runner_has reads it, one into the
    # drive's pod under FAKE_DIR/drive, where that pod's execs run, and one into the restore's pod
    # under FAKE_DIR/restore.
    case $5 in
      drive-*:*) dst=$FAKE_DIR/drive${5#*:} ;;
      restore-*:*) dst=$FAKE_DIR/restore${5#*:} ;;
      *) dst=$FAKE_DIR/runner${5#*:} ;;
    esac
    mkdir -p "${dst%/*}" && cp "$4" "$dst"
    ;;
  rollout)
    if [ -n "${FAKE_REPLAY_NULL_DEFAULT:-}" ] && [[ " $* " == *" rollout status deployment/dispatch "* ]] && [ ! -f "$FAKE_DIR/default-assignee-repaired" ]; then
      echo 'error: timed out waiting for the condition' >&2
      exit 1
    fi
    # FAKE_READYZ_MISSING: a Dispatch pod that is never ready, as a build with the migrate step is on
    # a database the step did not migrate.
    if [ -n "${FAKE_READYZ_MISSING:-}" ] && [[ " $* " == *" rollout status deployment/dispatch"* ]]; then
      echo 'error: timed out waiting for the condition' >&2
      exit 1
    fi
    if [[ " $* " == *" rollout history deployment/"* ]]; then
      args="$*"
      printf 'deployment.apps/%s\nREVISION  CHANGE-CAUSE\n1         <none>\n2         <none>\n' "${args##*deployment/}"
    fi
    ;;
  scale | set | wait | patch) ;;
  *)
    echo "fake kubectl: unexpected call: $*" >&2
    exit 1
    ;;
esac
exit 0
EOF

cat >"$bin/gh" <<'EOF'
#!/usr/bin/env bash
# The fake gh: the production repository's two files and each commit's first parent.
printf '%s\n' "$*" >>"$FAKE_DIR/gh.log"
case $* in
  *contents/dispatch/main.go*) printf 'const (\n\tdatabaseVersion = "POSTGRES_%s"\n)\n' "${FAKE_PROD_MAJOR:-18}" ;;
  *contents/dispatch/Pulumi.prod.yaml*) printf 'config:\n  example:listenerImage: ghcr.io/cybermonklabs/legion/envoy@sha256:%064d\n' 1 ;;
  "api repos/cybermonklabs/legion/commits/"*)
    c=${2##*/}
    awk -v c="$c" '$1 == c { print $2 }' "$FAKE_DIR/parents"
    ;;
  *)
    echo "fake gh: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/curl" <<'EOF'
#!/usr/bin/env bash
# The fake curl: a registry manifest read answers 200 with a digest, or 404 for a ref listed in
# FAKE_DIR/missing-refs; a token read answers a token; a Dispatch artifact version download (-o
# OUT) writes FAKE_DIR/parts/<slug>, after it reads the bearer header from its standard input; the
# metadata server's project id answers example-project to a read that sends Metadata-Flavor:
# Google (FAKE_METADATA_FAIL: it cannot be reached, curl's exit 7).
printf '%s\n' "$*" >>"$FAKE_DIR/curl.log"
url=${*: -1}
case $url in
  */token\?*) echo '{"token": "anonymous"}' ;;
  */api/v1/issues/*/artifacts/*/versions/*)
    cat >/dev/null
    out="" prev=""
    for a in "$@"; do
      [ "$prev" = -o ] && out=$a
      prev=$a
    done
    slug=${url#*/artifacts/}
    cp "$FAKE_DIR/parts/${slug%%/versions/*}" "$out" || exit 22
    ;;
  */manifests/*)
    ref=${url##*/manifests/}
    if grep -qxF -- "$ref" "$FAKE_DIR/missing-refs" 2>/dev/null; then
      printf 'HTTP/2 404 \r\n\r\n'
    elif [[ $ref == sha256:* ]]; then
      printf 'HTTP/2 200 \r\ndocker-content-digest: %s\r\n\r\n' "$ref"
    else
      printf 'HTTP/2 200 \r\ndocker-content-digest: sha256:%s\r\n\r\n' "$(printf '%s' "$url" | sha256sum | cut -c1-64)"
    fi
    ;;
  http://metadata.google.internal/computeMetadata/v1/project/project-id)
    [[ " $* " == *" -H Metadata-Flavor: Google "* ]] || {
      echo "fake curl: a metadata server read without Metadata-Flavor: Google: $*" >&2
      exit 22
    }
    [ -z "${FAKE_METADATA_FAIL:-}" ] || exit 7
    echo example-project
    ;;
  *)
    echo "fake curl: unexpected call: $*" >&2
    exit 22
    ;;
esac
EOF

cat >"$bin/go" <<'EOF'
#!/usr/bin/env bash
# The fake go: `go build -o PATH ./loadtest` writes a fake loadgen to PATH, `go build ... -o PATH
# ./cmd/dispatch`, in a directory that holds cmd/dispatch/storedorder.go, a fake envoy-dispatch,
# with GOWORK and CGO_ENABLED recorded in FAKE_DIR/go-dispatch.log, the tree's storedorder.go files
# in FAKE_DIR/go-dispatch-tree.log and its cmd/dispatch/subcommands.go copied to
# FAKE_DIR/go-subcommands.go (or, with FAKE_DISPATCH_BUILD_ERROR set, go's errors and exit 1), and
# `go build ... -o PATH ./loadtest/browsertype`, in a directory that holds loadtest/browsertype, a
# fake browsertype, recorded so in FAKE_DIR/go-browsertype.log.
printf '%s\n' "$*" >>"$FAKE_DIR/go.log"
out=""
prev=""
for a in "$@"; do
  [ "$prev" = -o ] && out=$a
  prev=$a
done
[ "${1:-}" = build ] && [ -n "$out" ] || {
  echo "fake go: unexpected call: $*" >&2
  exit 1
}
if [ "${*: -1}" = ./loadtest/browsertype ]; then
  [ -d loadtest/browsertype ] || {
    echo "fake go: $PWD holds no loadtest/browsertype" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-browsertype.log"
  # Its -help lists -protect and -person and names LOADTEST_SIGN_IN_ISSUER, as the driver that signs
  # its peers in does; FAKE_BT_NO_PROTECT=1 builds one without -protect, as the driver before that
  # fix, FAKE_BT_NO_PERSON=1 one without -person, as the driver before it connected as people, and
  # FAKE_BT_NO_SIGN_IN=1 one that names no sign-in, as the driver that names its people in a header.
  if [ -n "${FAKE_BT_NO_PROTECT:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -peers int"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  elif [ -n "${FAKE_BT_NO_PERSON:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  elif [ -n "${FAKE_BT_NO_SIGN_IN:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  else
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; echo "with LOADTEST_SIGN_IN_ISSUER set"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  fi
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./internal/testnats/cmd/fixturebuckets ]; then
  cat >"$out" <<'FIXTUREBUCKETS'
#!/usr/bin/env bash
# The fake fixturebuckets: as the real one, it leaves a server that holds the fixture's marker
# stream (FAKE_DIR/fixture-marker, which the fake nats-box lists and removes) as it is, and on any
# other makes the buckets and the marker. Each call is one line of FAKE_DIR/fixturebuckets.log:
# what it did and its arguments.
if [ -f "$FAKE_DIR/fixture-marker" ]; then
  printf 'kept %s\n' "$*" >>"$FAKE_DIR/fixturebuckets.log"
else
  : >"$FAKE_DIR/fixture-marker"
  printf 'provisioned %s\n' "$*" >>"$FAKE_DIR/fixturebuckets.log"
fi
FIXTUREBUCKETS
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./cmd/dispatch ]; then
  [ -f cmd/dispatch/storedorder.go ] || {
    echo "fake go: $PWD holds no cmd/dispatch/storedorder.go" >&2
    exit 1
  }
  if [ -n "${FAKE_DISPATCH_BUILD_ERROR:-}" ]; then
    printf '%s\n' '# github.com/sjawhar/envoy/cmd/dispatch' 'cmd/dispatch/storedorder.go:42:9: undefined: docs.CheckStoredOrder' \
      'cmd/dispatch/storedorder.go:57:2: undefined: docs.StoredOrderReport' >&2
    exit 1
  fi
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-dispatch.log"
  find . -name storedorder.go | sort >"$FAKE_DIR/go-dispatch-tree.log"
  rm -f -- "$FAKE_DIR/go-subcommands.go"
  [ ! -f cmd/dispatch/subcommands.go ] || cp cmd/dispatch/subcommands.go "$FAKE_DIR/go-subcommands.go"
  cat >"$out" <<'DISPATCH'
#!/usr/bin/env bash
# The fake envoy-dispatch: stored-order records its arguments and DATABASE_URL, then answers as
# FAKE_STORED_ORDER says: clean (the default), mismatch or nosummary.
printf 'args %s\nDATABASE_URL %s\n' "$*" "${DATABASE_URL:-}" >>"$FAKE_DIR/stored-order.log"
case ${FAKE_STORED_ORDER:-clean} in
  clean)
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 base=4 updates_checked=9 updates_skipped=3 versions_checked=2 versions_skipped=1 mismatches=0'
    echo 'stored-order: 22222222-2222-4222-8222-222222222222 base=0 updates_checked=5 updates_skipped=0 versions_checked=1 versions_skipped=0 mismatches=0'
    echo 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0'
    ;;
  mismatch)
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 base=4 updates_checked=9 updates_skipped=3 versions_checked=2 versions_skipped=1 mismatches=2'
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 class update=9 stored=false expected=true'
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 version number=7 doc_update_version=9 stored_md5=0cc175b9c0f1b6a831c399e269772661 stored_length=12 fold_md5=92eb5ffee6ae2fec3ad71c777531578f fold_length=13'
    echo 'stored-order: 22222222-2222-4222-8222-222222222222 base=0 updates_checked=0 updates_skipped=0 versions_checked=0 versions_skipped=0 mismatches=0 refused="no stored class"'
    echo 'stored-order: 33333333-3333-4333-8333-333333333333 base=1 updates_checked=2 updates_skipped=0 versions_checked=1 versions_skipped=0 mismatches=0'
    echo 'stored-order: documents=3 clean=1 mismatched=1 refused=1 failed=0'
    exit 1
    ;;
  nosummary)
    echo 'stored-order: open database: failed to connect: connection refused' >&2
    exit 1
    ;;
esac
DISPATCH
  chmod +x "$out"
  exit 0
fi
cat >"$out" <<'LOADGEN'
#!/usr/bin/env bash
# up's check that loadgen mints (loadgen_mints): oidc-mint -h prints the usage loadgen's own does,
# or, with FAKE_LOADGEN_NO_MINT, the refusal of a loadgen from before oidc-mint. It goes into
# mint-help.log alone, so loadgen.log keeps one line per run of a subcommand.
if [ "$*" = "oidc-mint -h" ]; then
  printf '%s\n' "$*" >>"$FAKE_DIR/mint-help.log"
  if [ -n "${FAKE_LOADGEN_NO_MINT:-}" ]; then
    printf 'loadgen: unknown command "oidc-mint"\n' >&2
    exit 2
  fi
  echo 'usage: loadgen oidc-mint -issuer <url> -audience <aud> -lifetime <duration> -sub <subject>=<file> [-sub <subject>=<file>]...' >&2
  exit 0
fi
printf '%s\n' "$*" >>"$FAKE_DIR/loadgen.log"
if [ "${FAKE_LOADGEN_FAIL:-}" = "$1" ]; then
  echo "fake loadgen: $1 failed" >&2
  exit 1
fi
out="" prev=""
for a in "$@"; do
  [ "$prev" = -out ] && out=$a
  prev=$a
done
case $1 in
  # The stand-ins' -describe: the answer time each applies, the sample's day and source, its count
  # of lines and a fixed p50 and p95, or the fallback at -latency (loadgen's default where none is
  # given) for -no-record's words; stub-chat's, of its two routes, by the key stand-ins.json names
  # each by.
  stub-chat | stub-merge-window | stub-broker | stub-embed | stub-identity)
    declare -A given=()
    prev=""
    for a in "$@"; do
      case $prev in -sample | -gateway-sample | -no-record | -gateway-no-record | -latency | -gateway-latency) given[$prev]=$a ;; esac
      prev=$a
    done
    # answer PREFIX DEFAULT: the answer time of one route, its flags named with PREFIX.
    answer() {
      if [ -n "${given[-$1sample]:-}" ]; then
        jq -c '{answer_time: "sample", day, source, answers: (.lines | length), p50_seconds: 1.2, p95_seconds: 3.4}' "${given[-$1sample]}"
      else
        jq -cn --arg l "${given[-$1latency]:-$2}" --arg w "${given[-$1no-record]:-no sample was given}" '{answer_time: "fallback", latency: $l, why: $w}'
      fi
    }
    case $1 in
      stub-chat)
        chat=$(answer "" 1s) && model_gateway=$(answer gateway- 5s) || exit 1
        printf '{"chat":%s,"model_gateway":%s}\n' "$chat" "$model_gateway"
        ;;
      stub-embed) answer "" 0s || exit 1 ;;
      *) answer "" 1s || exit 1 ;;
    esac
    ;;
  # The Legion daemons' stand-in's -describe: its sample's answer time (its count of lines and a
  # fixed p50 and p95) and each project its lines name, at fixed rates; and the file store's: the
  # fallback of -latency (1s unless given) for -no-record's words.
  stub-legion)
    sample="" prev=""
    for a in "$@"; do
      [ "$prev" != -sample ] || sample=$a
      prev=$a
    done
    jq -c '{legion: {answer_time: "sample", day, source, answers: (.lines | length), p50_seconds: 1.2, p95_seconds: 2.4},
      projects: ([.lines[] | capture("project=(?<p>[A-Z][A-Z0-9]+)").p] | unique | map({project: ., events_per_day: 86400, whole_reads_per_day: 2, issues: 100}))}' "$sample" || exit 1
    ;;
  stub-file-store)
    why="" latency=1s prev=""
    for a in "$@"; do
      [ "$prev" != -no-record ] || why=$a
      [ "$prev" != -latency ] || latency=$a
      prev=$a
    done
    jq -cn --arg w "$why" --arg l "$latency" '{answer_time: "fallback", latency: $l, why: $w}'
    ;;
  # The fake plan-docs: the seed's spec documents, each with the planned versions
  # FAKE_PLAN_VERSIONS names (whitespace-separated, in the seed's order; 100 for the rest), most
  # versions first, the first -top of them; with -json the objects, else one artifact id per line.
  plan-docs)
    seed="" top=20 json=false prev=""
    for a in "$@"; do
      case $prev in
        -seed) seed=$a ;;
        -top) top=$a ;;
      esac
      [ "$a" != -json ] || json=true
      prev=$a
    done
    jq -r --argjson top "$top" --argjson json "$json" --arg counts "${FAKE_PLAN_VERSIONS:-}" '
      ($counts | split(" ") | map(select(. != "") | tonumber)) as $c
      | [.issues[] | .artifact_id] | to_entries
      | map(($c[.key] // 100) as $v | {artifact: .value, edits: ($v - ($v / 3 | floor)), uploads: ($v / 3 | floor), versions: $v})
      | sort_by(-.versions, .artifact) | .[:$top]
      | if $json then tojson else map(.artifact) | .[] end' "$seed"
    ;;
  # pod-cpu: the database's CPU of the step's window, written as <step>/db-cpu.json (C1's shape,
  # the pod's source), from the samples file it is given, which it records in pod-cpu.log.
  pod-cpu)
    step="" samples="" prev=""
    for a in "$@"; do
      case $prev in
        -step) step=$a ;;
        -samples) samples=$a ;;
      esac
      prev=$a
    done
    printf '%s %s\n' "$step" "$samples" >>"$FAKE_DIR/pod-cpu.log"
    [ -n "$step" ] && echo '{"source": "pod", "metric": "pod/postgres-0/postgres cpu usage over cpu limit", "instance": "postgres-0", "limit_cores": 32, "points": [0.1], "samples": 12}' >"$step/db-cpu.json"
    ;;
  # The target guard and the restore as the restore's pod runs them (the fake kubectl runs its
  # script here): each a line of FAKE_DIR/pod-calls, "guard DB [restore-create]" or "restore", DB
  # the database its -dsn-file names. As the guard does, it refuses database postgres but under
  # -restore-create, and under it a server that holds dispatch (FAKE_DIR/cloudsql-dispatch-db,
  # which the fake psql's create database makes), naming it. restore records the source as the
  # fake kubectl's does, or, with FAKE_RESTORE=refuse, refuses a changed part.
  copy)
    dsn="" create="" prev=""
    for a in "$@"; do
      [ "$prev" != -dsn-file ] || dsn=$a
      [ "$a" != -restore-create ] || create=" restore-create"
      prev=$a
    done
    db=$(sed -n 's/.* dbname=\([a-z_]*\) .*/\1/p' "$dsn")
    printf 'guard %s%s\n' "$db" "$create" >>"$FAKE_DIR/pod-calls"
    if [ "$db" = postgres ] && [ -z "$create" ]; then
      echo 'loadgen copy: refusing Cloud SQL target: current_database() is "postgres", want "dispatch" or its ranking copy "dispatch_rank"' >&2
      exit 1
    fi
    if [ "$db" = postgres ] && [ -f "$FAKE_DIR/cloudsql-dispatch-db" ]; then
      echo 'loadgen copy: refusing Cloud SQL target: the server already holds database "dispatch", so a restore may not create it' >&2
      exit 1
    fi
    ;;
  restore)
    prefix="" prev=""
    for a in "$@"; do
      [ "$prev" != -dump-prefix ] || prefix=$a
      prev=$a
    done
    printf 'restore\n' >>"$FAKE_DIR/pod-calls"
    if [ "${FAKE_RESTORE:-}" = refuse ]; then
      echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
      exit 1
    fi
    jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "$prefix" \
      '{kind: "dump", snapshot_time: $s, dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819"}' >"$FAKE_DIR/restore-source"
    ;;
  series-sessions) echo 400 ;;
  replay-unpack)
    # The bundle: its meta, and FAKE_DIR/bundle-fixture's files (state.json, window.jsonl) when the
    # test wrote them.
    mkdir -p "$out"
    echo '{"project": "FAKE"}' >"$out/bundle.meta.json"
    [ ! -d "$FAKE_DIR/bundle-fixture" ] || cp "$FAKE_DIR/bundle-fixture"/* "$out/"
    ;;
  replay-verify-bundle) echo '{"bundle_meta_sha256": "feed", "files": 1}' ;;
  tables) [ -z "$out" ] || echo '# Load test tables' >"$out" ;;
  curves)
    # refine.txt is the first fixture FAKE_DIR/refine.<n> left, which this call uses up; else empty.
    mkdir -p "$out"
    echo '# Scaling curves' >"$out/CURVES.md"
    echo '# Knees' >"$out/KNEES.md"
    : >"$out/refine.txt"
    for f in "$FAKE_DIR"/refine.[0-9]*; do
      [ -f "$f" ] || break
      mv "$f" "$out/refine.txt"
      break
    done
    ;;
  codepaths) echo '# Code paths' >"$out/CODEPATHS.md" ;;
  # The fake oidc-mint: for each -sub <subject>=<file>, a token of the shape loadgen's own writes
  # (three dot-joined segments), or FAKE_MINT_TOKEN's, written to that file by printf, a builtin, so
  # the token is in no argument the jq stand-in could record in part path. It then prints the
  # key id and point (43 base64url characters each).
  oidc-mint)
    prev=""
    for a in "$@"; do
      [ "$prev" != -sub ] || printf '%s' "${FAKE_MINT_TOKEN-fake-jose-header.fake-mint-claims.fake-mint-signature}" >"${a#*=}"
      prev=$a
    done
    printf '{"kid":"%s","x":"%s","y":"%s"}\n' "$(printf 'K%.0s' {1..43})" "$(printf 'X%.0s' {1..43})" "$(printf 'Y%.0s' {1..43})"
    ;;
  # The fake drive, loadgen open-docs as the drive's pod runs it (the fake kubectl maps that pod's
  # /work to FAKE_DIR/drive/work): it records how its token reached it (the file's mode, its
  # directory's mode and its content) in FAKE_DIR/drive-credentials, prints the holding line (not
  # with FAKE_DRIVE_NO_HOLD), writes open-docs.json into -out from the -mix file's rows, -multiple
  # times, each socket of a row one caller, and exits FAKE_DRIVE_RC (default 0). FAKE_DRIVE_HOLD:
  # it holds until a SIGTERM, recorded in FAKE_DIR/drive-term; FAKE_DRIVE_SAMPLED=FILE: it holds
  # until FILE holds a good sample. Either hold lasts 60 s at most, so a drive nothing ends fails
  # the test rather than hanging it.
  open-docs)
    mix="" token_file="" multiple=1 prev=""
    for a in "$@"; do
      case $prev in
        -mix) mix=$a ;;
        -token-file) token_file=$a ;;
        -multiple) multiple=$a ;;
      esac
      prev=$a
    done
    mkdir -p "$out"
    dir_mode=$(stat -c %a "${token_file%/*}")
    case $dir_mode in ????) dir_mode=${dir_mode#?} ;; esac
    printf '%s %s %s\n' "$(stat -c %a "$token_file")" "$dir_mode" "$(cat "$token_file")" >>"$FAKE_DIR/drive-credentials"
    docs=$(jq -c --argjson m "$multiple" '[range($m) as $c | .rows | to_entries[]
      | {id: "doc-\($c)-\(.key)", row: .key, target_bytes: .value.bytes, stored_bytes: .value.bytes, sockets: .value.sockets}]' "$mix")
    echo "open-docs: seeding $(jq length <<<"$docs") documents" >&2
    [ -n "${FAKE_DRIVE_NO_HOLD:-}" ] ||
      printf 'open-docs: holding %s documents, %s sockets\n' "$(jq length <<<"$docs")" "$(jq 'map(.sockets) | add' <<<"$docs")"
    termed=""
    trap 'termed=1' TERM
    for ((naps = 0; naps < 1200; naps++)); do
      if [ -n "${FAKE_DRIVE_HOLD:-}" ]; then
        [ -z "$termed" ] || break
      elif [ -n "${FAKE_DRIVE_SAMPLED:-}" ]; then
        ! grep -qF '"error":""' "$FAKE_DRIVE_SAMPLED" 2>/dev/null || break
      else
        break
      fi
      sleep 0.05
    done
    [ -z "$termed" ] || : >"$FAKE_DIR/drive-term"
    now=$(date -u +%Y-%m-%dT%H:%M:%S.000000Z)
    jq -n --argjson docs "$docs" --argjson m "$multiple" --arg mix "$mix" --arg now "$now" '{multiple: $m, mix_file: $mix,
      warmup_s: 300, duration_s: 3600, person_prefix: "opendocs", started: $now, holding_at: $now, ended: $now, documents: $docs,
      sockets: [$docs[] as $d | range($d.sockets) as $k | {doc: $d.id, caller: "opendocs-\($d.id)-\($k)", process: "dispatch-5d9c", opened: $now, closed: $now}]}' \
      >"$out/open-docs.json"
    exit "${FAKE_DRIVE_RC:-0}"
    ;;
  # The fake open-docs-series: series.json in -out, its target the -drive report's documents, its
  # window -from and -to (else fixed times), two readings of the drive's documents, and one Dispatch
  # process whose peak is 2 GiB of its 32 GiB limit.
  open-docs-series)
    drive="" from=2026-12-02T10:05:00Z to=2026-12-02T11:05:00Z prev=""
    for a in "$@"; do
      case $prev in
        -drive) drive=$a ;;
        -from) from=$a ;;
        -to) to=$a ;;
      esac
      prev=$a
    done
    jq --arg from "$from" --arg to "$to" '(.documents | length) as $t | {schema: 1, kind: "run", source: "cloud-logging",
      cadence_s: {memory: 15, documents: 15}, target: $t, measured: {from: $from, to: $to},
      drive: {caller_prefix: .person_prefix, seeded_at: .started, started: .started, warmup_s: .warmup_s, duration_s: .duration_s,
        sockets: (.sockets | length), lines_missing: 0},
      documents: [{at: $from, all: ($t + 2), drive: $t}, {at: $to, all: ($t + 1), drive: ($t - 1)}],
      processes: [{name: "dispatch-5d9c", first: $from, last: $to, ended: "running",
        readings: [{at: $from, working_set: 1073741824, limit: 34359738368}, {at: $to, working_set: 2147483648, limit: 34359738368}]}]}' \
      "$drive" >"$out/series.json"
    ;;
  # The fake open-docs-judge: its lines on stdout and in -out's judge.txt, and its verdict in
  # open-docs-judge.json; with FAKE_JUDGE_RC=1 a miss, which exits 1 naming it, as the judge does.
  open-docs-judge)
    verdict=pass
    [ "${FAKE_JUDGE_RC:-0}" != 1 ] || verdict=fail
    lines=$(printf '%s\n' "documents: the drive's documents: lowest 69 of the target 70 — $verdict" \
      'dispatch-5d9c: peak 2147483648 of 34359738368 (6.25%) at 2026-12-02T11:05:00Z' "verdict: ${verdict^^}")
    printf '%s\n' "$lines"
    if [ -n "$out" ]; then
      printf '%s\n' "$lines" >"$out/judge.txt"
      jq -n --arg v "$verdict" '{verdict: $v, clauses: []}' >"$out/open-docs-judge.json"
    fi
    if [ "$verdict" = fail ]; then
      echo 'loadgen: open-docs-judge: 1 clause failed' >&2
      exit 1
    fi
    ;;
  # The fake cgroup-merge: the roles of the samples file it is given, which are the roles the real
  # one judges, a line "STEP ROLE ..." in FAKE_DIR/cgroup-merge-roles.log.
  cgroup-merge)
    printf '%s %s\n' "${2##*/}" "$(jq -r '.role // empty' "$3" 2>/dev/null | sort -u | tr '\n' ' ')" >>"$FAKE_DIR/cgroup-merge-roles.log"
    ;;
esac
exit 0
LOADGEN
chmod +x "$out"
EOF

cat >"$bin/git" <<'EOF'
#!/usr/bin/env bash
# The fake git: the git store holds a commit SHA when FAKE_DIR/git-trees/SHA lists its tree's files,
# and its tree holds each listed file and each directory above one, each file empty unless
# FAKE_DIR/git-files/SHA/<path> holds its content; `cat-file -p SHA:PATH` prints a file, and
# `archive SHA PATH...` writes a tar of those files under the PATHs.
printf '%s\n' "$*" >>"$FAKE_DIR/git.log"
[ "${1:-}" != -C ] || shift 2
case ${1:-} in
  cat-file)
    obj=$3
    case $2:$obj in
      -e:*'^{commit}') [ -f "$FAKE_DIR/git-trees/${obj%'^{commit}'}" ] ;;
      -e:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && { grep -qxF -- "$path" "$tree" || awk -v p="$path/" 'index($0, p) == 1 { f = 1 } END { exit !f }' "$tree"; }
        ;;
      -p:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && grep -qxF -- "$path" "$tree" || {
          echo "fatal: path '$path' does not exist in '${obj%%:*}'" >&2
          exit 128
        }
        content=$FAKE_DIR/git-files/${obj%%:*}/$path
        [ ! -f "$content" ] || cat -- "$content"
        ;;
      *) exit 1 ;;
    esac
    ;;
  archive)
    [ -f "$FAKE_DIR/git-trees/$2" ] || {
      echo "fatal: not a valid object name $2" >&2
      exit 128
    }
    d=$(mktemp -d)
    while read -r p; do
      mkdir -p "$d/${p%/*}" && : >"$d/$p"
      [ ! -f "$FAKE_DIR/git-files/$2/$p" ] || cp -- "$FAKE_DIR/git-files/$2/$p" "$d/$p"
    done <"$FAKE_DIR/git-trees/$2"
    tar -C "$d" -cf - "${@:3}"
    rc=$?
    rm -rf "$d"
    exit "$rc"
    ;;
  *)
    echo "fake git: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/uv" <<'EOF'
#!/usr/bin/env bash
# The fake uv: each call is a line in FAKE_DIR/uv.log, its arguments and then "stdin=null" when its
# standard input is /dev/null or "stdin=stream" when it is not. A call without --offline fetches
# first: FAKE_UV_FETCH=fail fails that fetch as uv does, before it reads any input, and
# FAKE_UV_FETCH=stall holds it for 20 s, far past the stalled case's bound, so a fetch with no bound
# fails that case in seconds. Then a python3 -c program that compresses (zstd_compress's) passes its
# input through, and any other program reads nothing.
if [ /dev/stdin -ef /dev/null ]; then stdin=null; else stdin=stream; fi
printf '%s stdin=%s\n' "$*" "$stdin" >>"$FAKE_DIR/uv.log"
if [[ " $* " != *" --offline "* ]]; then
  case ${FAKE_UV_FETCH:-} in
    fail)
      echo 'error: Failed to fetch: https://pypi.org/simple/zstandard/' >&2
      exit 2
      ;;
    stall) exec sleep 20 ;;
  esac
fi
case ${!#} in
  *copy_stream*) exec cat ;;
esac
EOF

cat >"$bin/dispatch" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE_DIR/dispatch.log"
EOF

cat >"$bin/psql" <<'EOF'
#!/usr/bin/env bash
# The fake psql of the restore's and the SQL pod's scripts, which the fake kubectl runs here: each
# call a line of FAKE_DIR/psql-runs, its arguments and login=env where the login reached it in its
# environment alone (PGUSER and PGPASSWORD the pod's DSN_USER and DSN_PASSWORD), else login=none,
# and a line "psql DB SQL" of FAKE_DIR/pod-calls. create database dispatch makes the server's
# dispatch (FAKE_DIR/cloudsql-dispatch-db) and refuses where it is there; the reads of the restored
# source and the database's size answer as the fake kubectl's do; a -f file runs, or fails as a
# statement Postgres refuses where FAKE_SQL_FILE_FAIL is set.
login=none
if [ -n "${PGPASSWORD:-}" ] && [ "$PGPASSWORD" = "${DSN_PASSWORD:-}" ] && [ "${PGUSER:-}" = "${DSN_USER:-}" ]; then login=env; fi
printf '%s login=%s\n' "$*" "$login" >>"$FAKE_DIR/psql-runs"
db="" sql="" file="" prev=""
for a in "$@"; do
  case $prev in
    -d) db=$a ;;
    -c) sql=$a ;;
    -f) file=$a ;;
  esac
  prev=$a
done
printf 'psql %s %s\n' "$db" "${sql:-$file}" >>"$FAKE_DIR/pod-calls"
case $sql in
  "create database dispatch")
    if [ -f "$FAKE_DIR/cloudsql-dispatch-db" ]; then
      echo 'ERROR:  database "dispatch" already exists' >&2
      exit 1
    fi
    : >"$FAKE_DIR/cloudsql-dispatch-db"
    ;;
  "select record::text from loadtest_restore.source") cat -- "$FAKE_DIR/restore-source" || exit 1 ;;
  "select pg_database_size('dispatch')") echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
  # shellcheck disable=SC2086 # FAKE_NEIGHBOUR_DBS is a list of names, one a line here
  "select datname from pg_database where datname like"*) [ -z "${FAKE_NEIGHBOUR_DBS:-}" ] || printf '%s\n' $FAKE_NEIGHBOUR_DBS ;;
  # The meaning graphs the graph build made, each <partition>_hnsw of a partition of meaning_vectors.
  "select ic.relname from pg_inherits"*) printf '%s\n' meaning_vectors_p0_hnsw meaning_vectors_p1_hnsw ;;
  # The dump's snapshot a clone of a prepared copy holds (derive's read of its restore record).
  "select record->>'snapshot_time' from loadtest_restore.source") echo "${FAKE_DERIVE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" ;;
  # The meaning_vectors fill's row (prepare's PREPARE_FILL_SQL): FAKE_FILL_STATE where set, else
  # filling at the first read and done at every later one, so prepare's wait reads it again.
  "select case when done then 'done'"*)
    if [ -n "${FAKE_FILL_STATE:-}" ]; then
      echo "$FAKE_FILL_STATE"
    elif [ -f "$FAKE_DIR/fill-read" ]; then
      echo done
    else
      : >"$FAKE_DIR/fill-read"
      echo filling
    fi
    ;;
esac
if [ -n "$file" ]; then
  if [ -n "${FAKE_SQL_FILE_FAIL:-}" ]; then
    echo "psql:$file:1: ERROR:  relation \"embeddings_missing\" does not exist" >&2
    exit 3
  fi
  echo 'CREATE INDEX'
fi
EOF

cat >"$bin/hostname" <<'EOF'
#!/usr/bin/env bash
echo test-worker-0
EOF

# The fake sleep: apply_manifest's 3 s wait between tries, and a wait of any of FAKE_FAST_SLEEP's
# seconds (space-separated: kube_read's 5 s, the daemons' 60 s, runner_wait's 15 s and the disk
# watcher's 30 s, where a test sets them), are recorded and return at once; every other sleep (the
# daemons' loops, their start waits) is the real one. FAKE_DIR/clock, where a test makes it, is a
# fake epoch second that each recorded wait moves forward by its seconds: a cluster.sh whose now()
# or timer_now() the test replaced reads its bound on it, so a bound of minutes costs the test no
# real second.
#
# FAKE_SLEEP_GATE=FILE holds the caller's Nth nap of FAKE_SLEEP_GATE_SECONDS (default 60) and
# every later nap of that length until FILE exists. FAKE_SLEEP_GATE_FROM gives N (default 1).
# Only that caller's records of that length in naps.log count, including the nap just recorded.
# A nap past the gate follows the rules above. A daemon removes its own pidfile
# when it stops, and with FAKE_FAST_SLEEP's fast periods it stops as soon as the last command of
# its run has ended -- before the case that ran that command reads the pidfile, or after, as the
# box schedules them. A command run with the gate leaves its daemons in their first period, alive
# and with their pidfiles, until the case has read their pids and made FILE. A step run with the
# gate on 15 s leaves its runner_wait in a nap the same way. The wait is in real 0.05 s naps, and
# it ends too once FAKE_DIR is gone, so a daemon the suite's cleanup missed does not wait for ever.
#
# FAKE_SLEEP_HOLD=SECONDS: a sleep of SECONDS that comes once sleep.log already records one holds
# until a signal ends it, as the TERM a disk watcher takes ends the nap it is in, or until FAKE_DIR
# is gone. So the first such sleep is the fast one FAKE_FAST_SLEEP makes it, and the next naps
# until the case sends its signal, however long a loaded box takes to send it.
#
# Every call, fast or real, of any length, is also a line "CALLER SECONDS" in naps.log. CALLER is
# the pid of the shell that napped, so naps_by can count that shell's naps of every length. The
# two disk watcher stop cases use their own caller pids to add "CALLER check WHAT" lines.
cat >"$bin/sleep" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s %s\n' "\$PPID" "\$*" >>"\$FAKE_DIR/naps.log"
if [ "\$*" = "\${FAKE_SLEEP_GATE_SECONDS:-60}" ] && [ -n "\${FAKE_SLEEP_GATE:-}" ]; then
  gate_from=\${FAKE_SLEEP_GATE_FROM:-1}
  if [ "\$gate_from" -eq 1 ] ||
    { gate_naps=\$(grep -xcF -- "\$PPID \$*" "\$FAKE_DIR/naps.log" 2>/dev/null) && [ "\$gate_naps" -ge "\$gate_from" ]; }; then
    until [ -e "\$FAKE_SLEEP_GATE" ] || [ ! -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
  fi
fi
if [ "\$*" = "\${FAKE_SLEEP_HOLD:-}" ] && grep -qxF -- "\$*" "\$FAKE_DIR/sleep.log" 2>/dev/null; then
  while [ -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
  exit 0
fi
if [ "\$*" = 3 ] || [[ " \${FAKE_FAST_SLEEP:-none} " == *" \$* "* ]]; then
  printf '%s\n' "\$*" >>"\$FAKE_DIR/sleep.log"
  # One writer at a time (flock), and each new second published whole by a rename, so a wait that
  # reads the clock while another process's wait moves it never reads it empty or half written,
  # and two waits that move it at once lose neither's seconds.
  if [ -f "\$FAKE_DIR/clock" ] && [[ \$* =~ ^[0-9]+\$ ]]; then
    {
      flock 9
      printf '%s\n' "\$((\$(<"\$FAKE_DIR/clock") + \$*))" >"\$FAKE_DIR/clock.\$\$"
      mv -f -- "\$FAKE_DIR/clock.\$\$" "\$FAKE_DIR/clock"
    } 9>>"\$FAKE_DIR/clock.lock"
  fi
  exit 0
fi
exec $real_sleep "\$@"
EOF

# The jq stand-in is on PATH only during part path and case (ff) in waits. It records arguments in
# jq-argv.log, one call a line, then runs the real jq. In path, no_credential_in_args reads that log
# as it reads kubectl.log, since any pod user can read arguments in /proc/<pid>/cmdline.
# Case (ff) uses the stand-in to hold each daemon before it writes its pidfile.
#
# FAKE_DAEMON_START_NAPS=N holds a daemon's start, as a loaded machine does: the first jq call of a
# `cluster.sh _heartbeat` or `_sampler` on its run's state.json, which use_run makes before the
# daemon writes its pidfile, waits until the shell that started the daemon (the waiter, the first
# process above the daemon that is not the daemon) has taken N more naps through the fake sleep,
# of any length (naps.log), as start_daemon naps while it waits; or until that shell is gone, as
# a start_daemon that gave up is. Each held start is a line "NAME RUN_DIR" in daemon-start-holds,
# and its end a line "NAME RUN_DIR NAPS" in daemon-start-releases, NAPS the naps the waiter took
# meanwhile or "gone". The hold polls in real 0.01 s naps, and it ends too once FAKE_DIR is gone.
real_jq=$(PATH=$real_path command -v jq)
cat >"$tmp/jq-stand-in" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s\n' "\$*" >>"\$FAKE_DIR/jq-argv.log"
if [ -n "\${FAKE_DAEMON_START_NAPS:-}" ] && [[ \${!#} == */state.json ]]; then
  case \$(tr '\0' ' ' <"/proc/\$PPID/cmdline" 2>/dev/null) in
    *" _heartbeat --namespace "*) held=heartbeat ;;
    *" _sampler --namespace "*) held=sampler ;;
    *) held="" ;;
  esac
  run_dir=\${!#}
  run_dir=\${run_dir%/state.json}
  if [ -n "\$held" ] && [ ! -e "\$run_dir/\$held.pid" ] && ! grep -qxF -- "\$held \$run_dir" "\$FAKE_DIR/daemon-start-holds" 2>/dev/null; then
    printf '%s %s\n' "\$held" "\$run_dir" >>"\$FAKE_DIR/daemon-start-holds"
    # The waiter: up from jq's parent past every process that runs the daemon's command line (the
    # daemon, and a subshell of it where the call is a command substitution).
    waiter=\$PPID
    while tr '\0' ' ' <"/proc/\$waiter/cmdline" 2>/dev/null | grep -q -- " _\$held --namespace "; do
      stat=\$(<"/proc/\$waiter/stat")
      read -r _ waiter _ <<<"\${stat##*) }"
    done
    naps() { awk -v p="\$waiter" '\$1 == p { n++ } END { print n + 0 }' "\$FAKE_DIR/naps.log" 2>/dev/null || echo 0; }
    from=\$(naps)
    released=gone
    while [ -d "/proc/\$waiter" ] && [ -d "\$FAKE_DIR" ]; do
      n=\$(naps)
      if ((n >= from + FAKE_DAEMON_START_NAPS)); then released=\$((n - from)); break; fi
      $real_sleep 0.01
    done
    [ ! -d "\$FAKE_DIR" ] || printf '%s %s %s\n' "\$held" "\$run_dir" "\$released" >>"\$FAKE_DIR/daemon-start-releases"
  fi
fi
exec $real_jq "\$@"
EOF
chmod +x "$bin"/* "$tmp/jq-stand-in"

export FAKE_DIR=$fake FAKE_NS=$ns
export LOADTEST_CLUSTER_ROOT=$tmp/root
export POD_UID=00000000-1111-2222-3333-444444444444 LEGION_ISSUE=TEST-1
export PATH="$bin:$PATH"
unset FAKE_EXEC_FAIL FAKE_SAMPLE FAKE_PROD_MAJOR FAKE_LOADGEN_FAIL FAKE_APPLY_FAIL FAKE_QUIET FAKE_STORED_ORDER \
  FAKE_EXEC_ERRORS FAKE_FAST_SLEEP FAKE_TYPING_RC FAKE_DISPATCH_BUILD_ERROR FAKE_COPY_BACK_FAIL \
  FAKE_PG_DF_SEQ FAKE_PG_DF_DELAY FAKE_RC_UNTIL_STOP FAKE_RC_UNTIL_KILL FAKE_HEAP_COPY_FAIL FAKE_HEAP_EXISTS_FAIL FAKE_HEAP_KEEP_REMOVE_FAIL \
  FAKE_LOCK_GET_FAIL FAKE_LOCK_GET_FAIL_TIMES FAKE_LOCK_GET_OK_TIMES FAKE_LOCK_GET_HOLD \
  FAKE_RUNNER_EXEC_FAIL FAKE_RUNNER_EXEC_FAIL_AT_STOP FAKE_RUNNER_EXEC_FAIL_AT_KILL FAKE_RUNNER_EXEC_FAIL_AT_START \
  FAKE_SLEEP_GATE FAKE_SLEEP_GATE_SECONDS FAKE_SLEEP_GATE_FROM FAKE_SLEEP_HOLD \
  FAKE_IDENTITY_ANSWER FAKE_LISTENER_NO_PRINCIPAL FAKE_MINT_TOKEN FAKE_LOADGEN_NO_MINT FAKE_DAEMON_START_NAPS \
  FAKE_DRIVE_HOLD FAKE_DRIVE_SAMPLED FAKE_DRIVE_NO_HOLD FAKE_DRIVE_RC FAKE_JUDGE_RC FAKE_METADATA_FAIL \
  FAKE_DRIVE_POD_WAIT_POLLS FAKE_REPLAY_NULL_DEFAULT FAKE_UV_FETCH \
  FAKE_MIGRATE FAKE_MIGRATE_IMAGE FAKE_MIGRATE_POLLS FAKE_MIGRATE_FAIL FAKE_MIGRATE_POD_GONE FAKE_READYZ_MISSING FAKE_RC_FAIL_JOB \
  FAKE_MIGRATE_REFUSE_NULL_DEFAULT CLUSTER_TEST_OVERRIDE CLUSTER_TEST_JQ_FAULT FAKE_KILL_REMOVES CLUSTER_TEST_REFUSE \
  FAKE_HUB_DF_DIR FAKE_HUB_DF_FAIL FAKE_HUB_PVCS \
  FAKE_SCRATCH_SQL_FAIL FAKE_SCRATCH_ADDRESS FAKE_HNSW FAKE_HNSW_M1_MISSING FAKE_COPY_MULTIPLE FAKE_JUDGE_INPUT_FAIL FAKE_SQL_FILE_FAIL FAKE_SEARCH_P95 \
  FAKE_NEIGHBOUR_DBS FAKE_GRAPH_COLD FAKE_GRAPH_COLD_PREWARM FAKE_PREWARM_RATE_NONE FAKE_GRAPH_LATE FAKE_GRAPH_STALL_BAD FAKE_FILL_STATE
# The session that runs up labels every pod of the copy (ii): none, but where a case sets one, so
# the session that runs this suite labels nothing.
unset OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID
export DISPATCH_URL=http://dispatch.invalid DISPATCH_TOKEN_FILE=$fake/token
# The manifest names no issue: the operator does, and replay-prepare refuses without it.
export LOADTEST_REPLAY_ISSUE=INFRA-639
echo fake-token >"$fake/token"
# The seed's counts query, as common.sh holds it: the fake kubectl answers every count only for
# exactly this query, so a cluster.sh seed that asks for less is seen.
(
  # shellcheck source=packages/envoy/loadtest/common.sh
  source "$here/../common.sh"
  printf '%s' "$SEED_COUNTS_SQL"
) >"$fake/seed-counts.sql"

readonly commit_ok=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
# The stored-order commits are an INFRA-707 head (commit_so), a Dispatch tree with the
# stored-order command (commit_ok), and one without it (commit_old, as at 9b92ac14).
# The table in commit_old has the opener that the overlay uses as its anchor.
readonly commit_so=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
readonly commit_old=ffffffffffffffffffffffffffffffffffffffff
mkdir -p "$fake/git-trees"
so_files=(packages/envoy/internal/dispatch/docs/storedorder.go packages/envoy/cmd/dispatch/storedorder.go)
so_registry=packages/envoy/cmd/dispatch/subcommands.go
# The table's opener, an entry before the overlay's place, and INFRA-707's stored-order entry.
so_opener='var subcommands = []subcommand{'
so_census=$'\t{"census", func(ctx context.Context, _ []string, env settingValues, stdout, stderr io.Writer) int {\n\t\treturn census(ctx, env.get("DATABASE_URL"), stdout, stderr)\n\t}},'
so_entry=$'\t{"stored-order", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {\n\t\treturn storedOrder(ctx, args, env.get("DATABASE_URL"), stdout)\n\t}},'
# fake_tree SHA SUBCOMMANDS PATH...: the fake git store's commit SHA, whose tree holds go.mod,
# cmd/dispatch/main.go, the subcommand table (content SUBCOMMANDS) and each PATH.
fake_tree() {
  local sha=$1 table=$2
  shift 2
  printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go "$so_registry" "$@" >"$fake/git-trees/$sha"
  mkdir -p "$fake/git-files/$sha/${so_registry%/*}"
  printf 'package main\n\n%s\n' "$table" >"$fake/git-files/$sha/$so_registry"
}
fake_tree "$commit_so" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"
fake_tree "$commit_ok" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"
fake_tree "$commit_old" "$(printf '%s\n' "$so_opener" "$so_census" '}')"
# The browsertype commit, whose tree has loadtest/browsertype (commit_so's has none).
readonly commit_bt=abababababababababababababababababababab
printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go packages/envoy/loadtest/browsertype/main.go >"$fake/git-trees/$commit_bt"
jq -n '{window_start: "2026-10-28T10:00:00Z", window_end: "2026-10-28T10:01:00Z"}' >"$fake/stepdir/meta.json"
echo '{"config": {"step": "fake"}}' >"$fake/stepdir/summary.json"
printf 'heap profile: fake\n# runtime.MemStats\n# HeapInuse = 1\n' >"$fake/stepdir/heap.txt"

# The replay's fixture: two bundle parts and one seed dump part, served by the fake curl by slug.
mkdir -p "$fake/parts"
for slug in fake-replay-tar-zst-part00 fake-replay-tar-zst-part01 fake-seed-dump-part00; do
  head -c 3000 /dev/urandom >"$fake/parts/$slug"
done

# part_entry FILE SLUG: a manifest part entry for FAKE_DIR/parts/SLUG.
part_entry() {
  jq -n --arg f "$1" --arg s "$2" --arg sha "$(sha256sum <"$fake/parts/$2" | cut -d' ' -f1)" --argjson b "$(stat -c %s "$fake/parts/$2")" \
    '{file: $f, slug: $s, version: 1, bytes: $b, sha256: $sha}'
}

# write_manifest OUT [CHECK]: a schema 1 replay manifest of the fixture's parts whose seed (at
# migration 121, the fake Postgres's) has the seed check CHECK (default: passed, both counts 0).
write_manifest() {
  local check=${2:-'{"passed": true, "version_size_mismatches": 0, "anchors_outside_logged_block": 0}'}
  jq -n --argjson b0 "$(part_entry fake-replay.tar.zst.part00 fake-replay-tar-zst-part00)" \
    --argjson b1 "$(part_entry fake-replay.tar.zst.part01 fake-replay-tar-zst-part01)" \
    --argjson s0 "$(part_entry fake-seed.dump.part00 fake-seed-dump-part00)" \
    --arg tar "$(cat "$fake/parts/fake-replay-tar-zst-part00" "$fake/parts/fake-replay-tar-zst-part01" | sha256sum | cut -d' ' -f1)" \
    --arg dump "$(sha256sum <"$fake/parts/fake-seed-dump-part00" | cut -d' ' -f1)" --argjson check "$check" \
    '{schema: 1, project: "FAKE", window: {from: "2026-10-26T22:55:00Z", to: "2026-10-26T23:34:00Z"},
      bundle: {tar_zst_sha256: $tar, parts: [$b0, $b1]},
      seed: {dump_sha256: $dump, migration: 121, check: $check, parts: [$s0]}}' >"$1"
}
readonly seeded=$fake/replay-seeded.json
write_manifest "$seeded"
jq '.seed = null' "$seeded" >"$fake/replay-null.json"

# write_pods [DISPATCH_RESTARTS [DISPATCH_REASON]]: the full list and its role-filtered replies.
write_pods() {
  local role roles
  local filter='if $role == "" then . else .items |= map(select(.metadata.labels["dispatch-loadtest/role"] == $role)) end'
  jq -n --argjson r "${1:-0}" --arg reason "${2:-}" --arg rp "$runner_pod" '
    def c($name): {name: $name, restartCount: 0, lastState: {}};
    def pod($name; $role; $containers): {metadata: {name: $name, labels: {"dispatch-loadtest/role": $role}},
      spec: {nodeName: "node-1", containers: [$containers[] | {name, image: "example.io/x@sha256:00", resources: {}}]},
      status: {phase: "Running", containerStatuses: $containers}};
    {items: [
      (pod("dispatch-5d9c"; "dispatch"; [{name: "envoy-dispatch", restartCount: $r,
        lastState: (if $reason == "" then {} else {terminated: {reason: $reason}} end)}, c("pprof")])
        | .metadata.labels += {"dispatch-loadtest/deployment": "dispatch", "dispatch-loadtest/api": "true"}),
      pod("postgres-0"; "postgres"; [c("postgres")]),
      pod("nats-0"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-1"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-2"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-box-7f6d"; "nats-box"; [c("nats-box")]),
      pod("listener-6b8f"; "listener"; [c("envoy-listener")]),
      pod($rp; "runner"; [c("runner")])]}' >"$fake/pods.json"
  roles=$(jq -r '[.items[].metadata.labels["dispatch-loadtest/role"]] | unique[]' "$fake/pods.json")
  while IFS= read -r role; do
    jq --arg role "$role" "$filter" "$fake/pods.json" >"$fake/pods.role.$role.json"
  done <<<"$roles"
  # Underscores are outside the fake kubectl's role-selector alphabet.
  jq --arg role '__missing__' "$filter" "$fake/pods.json" >"$fake/pods-empty.json"
}

# split_pods [IMAGE]: the fake's Dispatch pods as a copy of --layout split runs them, in place of
# write_pods' one: dispatch-a1 and dispatch-a2 of the Deployment dispatch (api,rooms) and
# dispatch-worker-w1 of dispatch-worker, each with the labels dispatch.yaml gives it and its
# envoy-dispatch container of IMAGE (default the fixture's).
split_pods() {
  jq --arg image "${1:-example.io/x@sha256:00}" '.items |= (map(select(.metadata.labels["dispatch-loadtest/role"] != "dispatch")) + [
    {name: "dispatch-a1", d: "dispatch", api: "true"}, {name: "dispatch-a2", d: "dispatch", api: "true"},
    {name: "dispatch-worker-w1", d: "dispatch-worker", api: "false"}] | map(if .d then
      {metadata: {name: .name, labels: {"dispatch-loadtest/role": "dispatch", "dispatch-loadtest/deployment": .d, "dispatch-loadtest/api": .api}},
       spec: {nodeName: "node-1", containers: [{name: "envoy-dispatch", image: $image, resources: {}}, {name: "pprof", image: "example.io/x@sha256:00", resources: {}}]},
       status: {phase: "Running", podIP: "10.0.0.\(.name | length)", containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {}}, {name: "pprof", restartCount: 0, lastState: {}}]}}
      else . end))' "$fake/pods.json" >"$fake/pods.split.json"
  mv -- "$fake/pods.split.json" "$fake/pods.json"
  jq '.items |= map(select(.metadata.labels["dispatch-loadtest/role"] == "dispatch"))' "$fake/pods.json" >"$fake/pods.role.dispatch.json"
}

reset_fake() {
  rm -f -- "$fake/lock.json" "$fake/applied.yaml" "$fake/created.yaml" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/jq-argv.log" "$fake/seeded" "$fake/runner-starts" "$fake/runner-credentials" "$fake/dispatch.log" "$fake/loadgen.log" "$fake"/refine.[0-9]* \
    "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls" "$fake/rc-kill-polls" "$fake/df-seq" "$fake/runner-heap-kept" "$fake/lock-get-fails" "$fake/lock-get-oks" \
    "$fake/sleep.log" "$fake/apply-errors" "$fake/replay-template" "$fake/restores" "$fake/pod-dump" \
    "$fake/stored-order.log" "$fake/go-dispatch.log" "$fake/go-browsertype.log" "$fake/git.log" \
    "$fake/go-dispatch-tree.log" "$fake/go-subcommands.go" "$fake/runner-exec-fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/lock-get-started" "$fake/lock-get-go" \
    "$fake/fixturebuckets.log" "$fake/fixture-marker" "$fake/applies-ok.log" \
    "$fake/identity-probes" "$fake/identity-probe-times" "$fake/identity-answers" "$fake/mint-help.log" "$fake/clock" \
    "$fake"/served-* "$fake/legion-settings-runs" \
    "$fake/naps.log" "$fake/daemon-start-holds" "$fake/daemon-start-releases" \
    "$fake/guard-runs" "$fake/rank-clone-runs" "$fake/rank-clone-done" "$fake/copy-full-failed" "$fake/reuse-checks" \
    "$fake/drive-job.log" "$fake/drive-credentials" "$fake/drive-term" "$fake/drive-term-at" "$fake/drive-pod-wait-polls" \
    "$fake/pods.role.drive.json" "$fake/cgroup-merge-roles.log" \
    "$fake/pods.role.restore.json" "$fake/restore-job.log" "$fake/restore-runs" "$fake/restore-stdin" "$fake/restore-source" "$fake/pod-cpu.log" \
    "$fake/default-assignee-repaired" "$fake/default-assignee-repair.sql" "$fake/dispatch-delete.log" "$fake/replay-ids-move.sql" \
    "$fake"/job.migrate-* "$fake/jobs.yaml" "$fake/job-events.log" "$fake/term-sent" "$fake/seed-migrated" "$fake/runner-running" \
    "$fake"/sq.*.yaml "$fake/scratch-sql.yaml" "$fake/scratch-sql-calls" "$fake/scratch-sql-events" "$fake/psql-runs" "$fake/pod-calls" \
    "$fake/cloudsql-dispatch-db" "$fake/hnsw-runs" "$fake/prewarm-runs" "$fake/job-files-runs" "$fake/judge-input-runs" "$fake/runner-cps" \
    "$fake/neighbour-runs" "$fake/graph-runs" "$fake/graph-stall-logs" "$fake/fill-read"
  rm -rf -- "$fake/runner" "$fake/bundle-fixture" "$fake/drive" "$fake/restore"
  write_pods
  # The runner Job's one pod, as get pod -l job-name=runner answers it; a part that tests the
  # two-pod refusal overwrites this with two names before its up.
  printf '%s\n' "$runner_pod" >"$fake/runner-pods"
  echo '1600000 100000' >"$fake/cpu.max"
}

# run_cluster ARGS: cluster.sh ARGS, its output in $tmp/out and its status in RC.
run_cluster() {
  set +e
  bash "$cluster" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

# run_cluster_fake_clock ARGS: run_cluster ARGS with cluster.sh's now() on a fake clock:
# FAKE_DIR/clock, which starts at clock_start and moves only by the fake sleep's waits. A bound the
# command reads by now() then costs a test no real second, and a time it measures from now() is
# the one the test set up, however long a loaded machine takes to run the command.
readonly clock_start=1800000000
cat >"$tmp/cluster-fake-clock.sh" <<EOF
source "$cluster"
now() { printf %s "\$(<"\$FAKE_DIR/clock")"; }
main "\$@"
EOF
run_cluster_fake_clock() {
  printf '%s\n' "$clock_start" >"$fake/clock"
  set +e
  bash "$tmp/cluster-fake-clock.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

# no_create: no kubectl call so far created or applied anything.
no_create() {
  ! grep -qE "^-n $ns (create|apply) " "$fake/kubectl.log" 2>/dev/null
}

# own_calls_mark: a mark for own_calls_since, the number of calls in kubectl-calls.log now.
own_calls_mark() { wc -l <"$fake/kubectl-calls.log" 2>/dev/null || echo 0; }

# own_calls_since MARK: the kubectl calls made since MARK (own_calls_mark) by this test's own
# session, one per line: the commands it runs (run_cluster, or a sourced helper) share its session,
# and the run's daemons, each a session of its own (setsid), are left out, so a heartbeat patch or
# a sampler exec that lands meanwhile is never read as the command's own call.
own_calls_since() {
  local sid
  sid=$(sed -E 's/^.*\) //' "/proc/$$/stat" | cut -d' ' -f4)
  awk -F '\t' -v from="$1" -v g="$sid" 'NR > from && $1 == g { sub(/^[^\t]*\t/, ""); print }' \
    "$fake/kubectl-calls.log" 2>/dev/null || true
}

# logged_steps PREFIX: the step names, in argument order, of the last loadgen call that started
# with PREFIX.
logged_steps() {
  local words=() w names=()
  read -ra words < <(grep -- "^$1 " "$fake/loadgen.log" | tail -n1)
  for w in "${words[@]}"; do
    if [[ $w == */steps/* ]]; then names+=("${w##*/}"); fi
  done
  printf '%s\n' "${names[*]}"
}

# The stand-ins' answer times every up and replay-mix needs, no sample of production's record being
# at hand: the words that state why, which become each fallback's reason, and the stub embedder's
# stated time. identity_no_record is the sign-in stand-in's, which part sign-in replaces with a
# sample beside the others' (other_stand_in_args); file_store_no_record the file store's, whose
# record production lacks on every day. legion_sample is a sample of production's whole read lines
# of one day, of two projects, for the Legion daemons' stand-in, which replay-mix needs.
readonly file_store_why="the bucket's request counts hold no answer time of the day"
readonly legion_sample=$tmp/legion-sample.json
printf '%s\n' '{"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z", "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-11-30T08:00:00Z level=INFO msg=\"legion intake: whole read\" project=LGA reason=gap reasons=gap stateSeq=100 stateId=s1 stateRun=r1 bytes=40000 duration=1.2s started=2026-11-30T08:00:00Z ok=true rows=3",' \
  '"time=2026-11-30T09:00:00Z level=INFO msg=\"legion intake: whole read\" project=LGB reason=retry reasons=retry stateSeq=13 stateId=s2 stateRun=r2 bytes=20000 duration=900ms started=2026-11-30T09:00:00Z ok=true rows=3"]}' >"$legion_sample"
identity_no_record=(--identity-no-record "the test's sign-in has no record of the day")
file_store_no_record=(--file-store-no-record "$file_store_why")
other_stand_in_args=(--chat-no-record "the test's answerer has no record of the day" --gateway-no-record "the test's model gateway has no record of the day"
  --broker-no-record "the test's broker has no record of the day")
stand_in_args=("${other_stand_in_args[@]}" "${identity_no_record[@]}" "${file_store_no_record[@]}")
embed_args=(--embed-no-record "no record of production's embedding calls holds the test's day" --stub-embed-latency 250ms)
up_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --legion-sample "$legion_sample")
# Two sessions, of the 36-character shape a session id has: the one that runs up in (e) and (ii),
# and another one, which no pod of that run may carry.
readonly session_id=0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37 other_session=0198c3a2-0000-7000-8000-000000000000
# The saved mix cluster.sh replay-mix replays. tenfold reads its source bounds for the copy census;
# the rest of its content is loadgen's to read, and the fake loadgen never opens it.
readonly replay_mix_file=$tmp/mix-2026-11-30.json
echo '{"schema": 1, "source": {"from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z"}}' >"$replay_mix_file"

# pod_field PATH [FILE...]: one line for each pod the manifests in FILE (or the standard input) make
# -- each Deployment's, StatefulSet's and Job's pod template (spec.template.<PATH>) and each bare Pod
# (<PATH>) -- "<kind>/<name> <value>": the value at PATH, a pod-relative key path such as
# metadata/labels/theorem.dev/omp-session, as the YAML holds it, or "-" where the pod has none.
# Documents end at `---` and at a file's end; each key's path comes from its indentation, and a
# block scalar's lines are skipped.
pod_field() {
  local want=$1
  shift
  awk -v want="$want" '
    function flush() {
      if (kind == "Deployment" || kind == "StatefulSet" || kind == "Pod" || kind == "Job") print kind "/" name, (value == "" ? "-" : value)
      kind = name = value = ""
      n = 0
      block = -1
    }
    BEGIN { block = -1 }
    FNR == 1 { flush() }
    /^---$/ { flush(); next }
    /^[[:space:]]*(#.*)?$/ { next }
    {
      indent = match($0, /[^ ]/) - 1
      if (block >= 0) {
        if (indent > block) next
        block = -1
      }
      line = substr($0, indent + 1)
      if (line ~ /^- /) {
        while (n > 0 && (ind[n] > indent || (ind[n] == indent && key[n] == "-"))) n--
        n++; ind[n] = indent; key[n] = "-"
        indent += 2
        line = substr(line, 3)
      }
      if (!match(line, /^[^ :#][^:]*:( |$)/)) next
      k = substr(line, 1, RLENGTH)
      sub(/: ?$/, "", k)
      v = substr(line, RLENGTH + 1)
      while (n > 0 && ind[n] >= indent) n--
      n++; ind[n] = indent; key[n] = k
      path = key[1]
      for (i = 2; i <= n; i++) path = path "/" key[i]
      if (path == "kind") kind = v
      else if (path == "metadata/name") name = v
      else if (path == (kind == "Pod" ? "" : "spec/template/") want) value = v
      if (v ~ /^[|>][-+0-9]*$/) block = indent
    }
    END { flush() }' "$@"
}

# pod_sessions [FILE...]: pod_field's lines for the theorem.dev/omp-session label.
pod_sessions() {
  pod_field metadata/labels/theorem.dev/omp-session "$@"
}

# pods_with VALUE: pod_sessions' lines, sorted, for the seven pods of the copy, each with VALUE.
pods_with() {
  local pod
  for pod in Deployment/dispatch Deployment/listener Deployment/nats-box Deployment/oidc-issuer Job/runner StatefulSet/nats StatefulSet/postgres; do
    printf '%s %s\n' "$pod" "$1"
  done
}

# checker_refused WHAT: up's refusal of WHAT left nothing: no kubectl create or apply, no lock, no
# envoy-dispatch built, and no checker scratch directory.
checker_refused() {
  no_create || fail "up created something before refusing $1"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing $1"
  [ ! -s "$fake/go-dispatch.log" ] || fail "up built envoy-dispatch before refusing $1"
  [ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after refusing $1"
}

# A 150Gi volume, as the fake df reports it: a tenth used or 10% free.
readonly pg_size=161061273600 pg_used_low=16106127360 pg_used_high=144955146240
readonly pg_free_low=144955146240 pg_free_high=16106127360
# df_seq LINE...: the readings the fake kubectl answers with, in order, the last repeated.
df_seq() {
  printf '%s\n' "$@" >"$fake/df-seq"
  rm -f -- "$fake/rc-polls" "$fake/runner-stops"
}

# write_lock RUN HEARTBEAT [UID]: another run's lock ConfigMap.
write_lock() {
  jq -n --arg run "$1" --arg hb "$2" --arg uid "${3:-99999999-8888-7777-6666-555555555555}" \
    '{metadata: {name: "dispatch-loadtest-lock"}, data: {"holder-pod": "other-worker-3", "holder-uid": $uid,
      issue: "OTHER-9", run: $run, started: $hb, heartbeat: $hb}}' >"$fake/lock.json"
}
readonly other_run=lt-20261028t080000-beef

# session_live SID: each live process (no zombie) of session SID, "pid command line" a line; true
# when there is one. A daemon cluster.sh starts under setsid leads a session of its own, its pid
# the session's id, and every child it starts, its role loops and their kubectl execs among them,
# stays in it.
session_live() {
  local stat line state sid pid found=1
  for stat in /proc/[0-9]*/stat; do
    { read -r line <"$stat"; } 2>/dev/null || continue
    read -r state _ _ sid _ <<<"${line##*) }"
    if [ "$sid" != "$1" ] || [ "$state" = Z ]; then continue; fi
    pid=${stat#/proc/}
    pid=${pid%/stat}
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
    found=0
  done
  return "$found"
}

# session_gone SID: no live process of session SID is left, for wait_for, which shows the ones
# left at its last poll.
session_gone() { ! session_live "$1"; }

# copy_credentials: the three credentials of the run in run_dir as a runner job reads them, one a
# line in RUNNER_CREDENTIALS' order and with its file's name: dispatch-token, listener-token,
# pg-url. A run whose state.json lacks one fails here, so no check below compares against nothing.
copy_credentials() {
  local dt lt pw
  dt=$(jq -r '.secrets.dispatch_token // empty' "$run_dir/state.json")
  lt=$(jq -r '.secrets.listener_token // empty' "$run_dir/state.json")
  pw=$(jq -r '.secrets.pg_password // empty' "$run_dir/state.json")
  [ -n "$dt" ] && [ -n "$lt" ] && [ -n "$pw" ] || fail "$run_dir/state.json lacks a credential of the copy"
  printf '%s\n' "dispatch-token $dt" "listener-token $lt" "pg-url postgres://dispatch:$pw@postgres.$ns.svc:5432/dispatch?sslmode=disable"
}

# The run's state must identify the checker built from the dispatch commit, with no overlay
# and with the hash of the binary in run_dir. Keep the record for later comparisons.
assert_dispatch_checker() {
  checker=$(jq -c .stored_order "$run_dir/state.json")
  jq -e --arg c "$commit_ok" --arg s "$(sha256sum <"$run_dir/envoy-dispatch" | cut -d' ' -f1)" \
    '. == {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: true, sha256: $s}' \
    <<<"$checker" >/dev/null || fail "$1 does not record the checker built from the dispatch commit and its sha256: $checker"
}

# job_credentials JOB: the runner job JOB read the copy's three credentials from files of mode 600
# in a directory of mode 700 of its own, each holding the copy's own value (credential_reader's
# record), and that directory is gone once the job has ended: the EXIT trap of the runner sh that
# waited on the job removed it. A detached job's removal lands a moment after its start returned.
job_credentials() {
  local job=$1 naps=0 file value creds
  creds=$(copy_credentials)
  while compgen -G "$fake/runner/work/secrets/$job.*" >/dev/null; do
    ((++naps <= 200)) || fail "runner job $job's credentials are still in the runner after it ended: $(ls -ld "$fake/runner/work/secrets/$job".*)"
    sleep 0.05
  done
  while read -r file value; do
    grep -qxF -- "$job $file 600 700 $value" "$fake/runner-credentials" 2>/dev/null ||
      fail "runner job $job read no $file of mode 600, in a directory of mode 700, holding the copy's own value: $(grep "^$job " "$fake/runner-credentials" 2>/dev/null)"
  done <<<"$creds"
}

# evidence_calls OUT: the evidence export's psql calls in the fake kubectl's log (those that set a
# statement_timeout) into OUT, each statement_timeout written as N; fails when one is not 1-600 s.
evidence_calls() {
  grep -F -- "-c set statement_timeout = '" "$fake/kubectl.log" | sed -E "s/statement_timeout = '[0-9]+s'/statement_timeout = 'Ns'/" >"$1"
  grep -oE "statement_timeout = '[0-9]+s'" "$fake/kubectl.log" | tr -dc '0-9\n' | awk '$1 < 1 || $1 > 600 { bad = 1 } END { exit bad }'
}
# psql_call DB: an evidence export's kubectl call up to its first SQL, on database DB.
psql_call() { printf '%s' "-n $ns exec postgres-0 -c postgres -- psql -X -q -U dispatch -d $1 -v ON_ERROR_STOP=1 -c set statement_timeout = 'Ns' -c"; }
# names DIR: the names in DIR, sorted, on one line.
names() { find "$1" -mindepth 1 -printf '%f\n' | LC_ALL=C sort | tr '\n' ' '; }
# line_of PATTERN [first|last]: the line number in kubectl.log of PATTERN's first (or last) match.
line_of() {
  local n
  n=$(grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi)
  [ -n "$n" ] || fail "kubectl.log has no '$1'"
  printf '%s\n' "$n"
}

# doc_of KIND NAME [FILE]: the last document of FILE (default the fake's applied.yaml) whose kind is
# KIND and whose metadata name is NAME, as applied: renders and their documents end at `---`.
doc_of() {
  awk -v k="kind: $1" -v n="  name: $2" '
    $0 == "---" { if (kind && name) last = doc; doc = ""; kind = name = 0; next }
    { doc = doc $0 "\n" }
    $0 == k { kind = 1 }
    $0 == n { name = 1 }
    END { if (kind && name) last = doc; printf "%s", last }' "${3:-$fake/applied.yaml}"
}

# The replay fixture for browser typing: a bundle state of one issue with four documents and a
# file, its window's events, and public.loadtest_replay_ids's artifact rows. In 0-5m after the state's
# 22:55: doc-1 has 3 agent writes (one at a fractional second, one with a +00:00 offset), doc-2 2
# (and 2 by a person and a settlement, which do not count), doc-3 2 (and 3 more after 5m and one
# before 22:55); doc-4 4 but no replay_ids row; file-1 5 but a file; doc-5 5 but not in the state
# (a document the window creates); and comment events on doc-3, which are no document writes.
readonly typing_l1=10000000-0000-4000-8000-000000000001 typing_l2=10000000-0000-4000-8000-000000000002
readonly typing_l3=10000000-0000-4000-8000-000000000003
# typing_event TYPE ACTOR_KIND CREATED_AT ARTIFACT [NAMED DIFF]: one window.jsonl line.
typing_event() {
  jq -nc --arg t "$1" --arg k "$2" --arg at "$3" --arg a "$4" --argjson named "${5:-false}" --argjson diff "${6:-\"@@ -1 +1 @@\"}" \
    '{id: 1, issue_key: "FAKE-1", artifact_id: $a, project: "FAKE", seq: 1, type: $t, actor: {kind: $k, id: "s-1"}, notify: false,
      created_at: $at, payload: {artifact_id: $a, name: "doc", diff: $diff, version: {named: $named, size: 10}}}'
}
# write_typing_bundle DIR IDS: the fixture's state.json and window.jsonl into DIR, its
# replay_ids rows ("<logged>|<local>", as psql -At prints them) into IDS.
write_typing_bundle() {
  local v=artifact.version t
  mkdir -p "$1"
  jq -n '{project: "FAKE", at: "2026-10-26T22:55:00Z", until: "2026-10-26T23:34:00Z", issues: [{key: "FAKE-1", number: 1, exists: true,
    created_at: "2026-10-01T00:00:00Z", artifacts: ([("doc-1", "doc-2", "doc-3", "doc-4") | {id: ., name: ., slug: ., kind: "doc"}]
      + [{id: "file-1", name: "f", slug: "f", kind: "file"}])}]}' >"$1/state.json"
  {
    typing_event "$v" session 2026-10-26T22:55:10Z doc-1
    typing_event "$v" session 2026-10-26T22:55:20.5Z doc-1
    typing_event "$v" session 2026-10-26T22:56:00+00:00 doc-1
    typing_event "$v" session 2026-10-26T22:57:00Z doc-2
    typing_event "$v" user 2026-10-26T22:57:30Z doc-2
    typing_event "$v" user 2026-10-26T22:57:31Z doc-2
    typing_event "$v" session 2026-10-26T22:58:00Z doc-2
    typing_event "$v" session 2026-10-26T22:59:00Z doc-2 true null
    typing_event "$v" session 2026-10-26T22:54:00Z doc-3
    typing_event "$v" session 2026-10-26T22:56:30Z doc-3
    typing_event "$v" session 2026-10-26T22:59:59.999Z doc-3
    for t in 23:01:00 23:02:00 23:03:00; do typing_event "$v" session "2026-10-26T${t}Z" doc-3; done
    for t in 22:55:01 22:55:02 22:55:03; do typing_event comment.created session "2026-10-26T${t}Z" doc-3; done
    for t in 22:56:01 22:56:02 22:56:03 22:56:04; do typing_event "$v" session "2026-10-26T${t}Z" doc-4; done
    for t in 22:57:01 22:57:02 22:57:03 22:57:04 22:57:05; do typing_event "$v" session "2026-10-26T${t}Z" file-1; done
    for t in 22:58:01 22:58:02 22:58:03 22:58:04 22:58:05; do typing_event "$v" session "2026-10-26T${t}Z" doc-5; done
  } >"$1/window.jsonl"
  printf '%s\n' "doc-1|$typing_l1" "doc-2|$typing_l2" "doc-3|$typing_l3" "doc-5|10000000-0000-4000-8000-000000000005" \
    "file-1|10000000-0000-4000-8000-00000000000f" >"$2"
}

# The daemon and sampler can remove their pidfiles before the last process of their sessions
# ends. Wait for the marker, not the pidfiles, before reading either log. A part of
# cluster_test_static_parts makes no kubectl call: start-sites reads cluster.sh's lines and runs
# none of it, and all-flags runs cluster.sh only as far as its flags are read.
readonly cluster_test_static_parts=" start-sites all-flags "
part_end_check() {
  local label=$1 mark=$2 fake_dir=$3 check_pid=$BASHPID scan=$3/part-processes count
  part_processes_gone term >/dev/null || true
  wait_for "the remaining processes of part $label to end (PIDs at the last poll)" part_processes_gone wait
  if [ -s "$fake_dir/kubectl-no-ns.log" ]; then
    fail "part $label: kubectl was called without -n $ns: $(head -n 5 "$fake_dir/kubectl-no-ns.log")"
  fi
  if [[ $cluster_test_static_parts == *" $label "* ]]; then
    [ ! -s "$fake_dir/kubectl-count" ] || fail "part $label makes no kubectl call by design, yet kubectl was called"
    pass "part $label: no kubectl call, as a part that reaches none of cluster.sh's kubectl calls"
    return 0
  fi
  [ -s "$fake_dir/kubectl-count" ] || fail "part $label: no kubectl call was recorded"
  count=$(wc -c <"$fake_dir/kubectl-count")
  pass "part $label: every kubectl call of the part ($count of them, the daemons' included) carries -n $ns"
}

# all_gone PID...: none of the pids is a live process any more.
all_gone() {
  local pid
  for pid in "$@"; do
    if kill -0 "$pid" 2>/dev/null; then return 1; fi
  done
}

part_refusals() {
# The missing-image refusal reads the first-parent chain past two commits with no image.
readonly commit_none=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
readonly commit_parent=cccccccccccccccccccccccccccccccccccccccc
readonly commit_ancestor=dddddddddddddddddddddddddddddddddddddddd
printf '%s %s\n%s %s\n' "$commit_none" "$commit_parent" "$commit_parent" "$commit_ancestor" >"$fake/parents"
printf '%s\n%s\n' "$commit_none" "$commit_parent" >"$fake/missing-refs"
fake_tree "$commit_none" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"

# The checker refusals also need a tree with no registration anchor, one with no registration
# entry, and a commit that the fake git store does not contain.
readonly commit_noanchor=1111111111111111111111111111111111111111
readonly commit_noentry=2222222222222222222222222222222222222222
readonly commit_unknown=0123456789abcdef0123456789abcdef01234567
fake_tree "$commit_noanchor" "$(printf '%s\n' 'var subcommands = map[string]subcommand{' "$so_census" '}')"
fake_tree "$commit_noentry" "$(printf '%s\n' "$so_opener" "$so_census" '}')" "${so_files[@]}"

# ---- (a) every subcommand refuses a missing --namespace --------------------------------------------

reset_fake
for sub in up seed step series soak db-size redeploy replay-prepare replay collect status down all; do
  run_cluster "$sub"
  ((RC != 0)) || fail "cluster.sh $sub without --namespace exited 0"
  grep -q -- '--namespace is required' "$tmp/out" || fail "cluster.sh $sub without --namespace did not name --namespace"
done
[ ! -s "$fake/kubectl.log" ] || fail "a subcommand without --namespace called kubectl"
pass "every subcommand refuses a missing --namespace before any kubectl call"

# Help does not need --namespace, a run-job separator or valid settings for a cluster run.
local sub flag
for sub in up run-job; do
  for flag in --help -h; do
    LOADTEST_PG_DISK_MIN_FREE_PCT=invalid \
      "$cluster" "$sub" "$flag" >"$tmp/help.out" 2>"$tmp/help.err" ||
      fail "cluster.sh $sub $flag failed: $(cat "$tmp/help.err")"
    [ -s "$tmp/help.out" ] && [ ! -s "$tmp/help.err" ] ||
      fail "cluster.sh $sub $flag did not print clean help"
  done
done
[ ! -s "$fake/kubectl.log" ] || fail "cluster subcommand help called kubectl"
pass "cluster subcommand help needs no namespace, run-job separator or valid cluster settings"

# ---- (b) up's refusals -----------------------------------------------------------------------------

reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit 9b92ac1
((RC != 0)) || fail "up accepted a short commit"
grep -q 'not a full 40-hex commit' "$tmp/out" || fail "up's refusal of a short commit does not say why"
no_create || fail "up created something before refusing a short commit"
pass "up refuses a commit that is not 40 hex"

reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_none"
((RC != 0)) || fail "up accepted a commit with no image"
grep -q "no image ghcr.io/cybermonklabs/legion/envoy:$commit_none" "$tmp/out" || fail "up's refusal does not name the commit"
grep -q "newest first-parent ancestor on cybermonklabs/legion main that has one is $commit_ancestor" "$tmp/out" ||
  fail "up's refusal does not name the newest first-parent ancestor with an image"
no_create || fail "up created something before refusing a commit with no image"
pass "up refuses a commit with no image, naming its newest first-parent ancestor with one, before creating anything"

reset_fake
run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 16 --production-repo example/deploy --dispatch-commit "$commit_ok" "${stand_in_args[@]}"
((RC != 0)) || fail "up accepted --pg-major 16"
grep -qF -- "--pg-major '16' is not 18" "$tmp/out" || fail "up's refusal does not name its only supported major"
no_create || fail "up created something before refusing the unsupported Postgres major"
pass "up refuses --pg-major 16 before creating anything"

reset_fake
FAKE_PROD_MAJOR=16 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up accepted --pg-major 18 while production runs 16"
grep -q -- '--pg-major 18 differs from production.s Postgres 16' "$tmp/out" || fail "up's refusal does not name both majors"
grep -q 'POSTGRES_16' "$tmp/out" || fail "up's refusal does not name production's databaseVersion"
no_create || fail "up created something before refusing the Postgres major"
pass "up refuses a --pg-major that differs from the production repository's, naming both"

reset_fake
for c in "$commit_unknown||--dispatch-commit $commit_unknown is not a commit in this checkout's git store" \
  "$commit_old||--dispatch-commit $commit_old's tree has no stored-order command (packages/envoy/cmd/dispatch/storedorder.go); give --stored-order-source <commit>" \
  "$commit_ok|--stored-order-source $commit_so|--stored-order-source $commit_so is refused: --dispatch-commit $commit_ok's tree has the stored-order command" \
  "$commit_old|--stored-order-source 9b92ac1|--stored-order-source '9b92ac1' is not a full 40-hex commit sha" \
  "$commit_old|--stored-order-source $commit_unknown|--stored-order-source $commit_unknown is not a commit in this checkout's git store" \
  "$commit_old|--stored-order-source $commit_old|--stored-order-source $commit_old has no packages/envoy/internal/dispatch/docs/storedorder.go, so it lacks INFRA-707's stored-order command" \
  "$commit_old|--stored-order-source $commit_noentry|--stored-order-source $commit_noentry's packages/envoy/cmd/dispatch/subcommands.go holds no single stored-order entry" \
  "$commit_old|--stored-order-source $commit_so --stored-order-checker-commit $commit_so|--stored-order-source and --stored-order-checker-commit exclude each other" \
  "$commit_old|--stored-order-checker-commit 9b92ac1|--stored-order-checker-commit '9b92ac1' is not a full 40-hex commit sha" \
  "$commit_old|--stored-order-checker-commit $commit_old|--stored-order-checker-commit $commit_old is --dispatch-commit itself" \
  "$commit_ok|--stored-order-checker-commit $commit_noanchor|--stored-order-checker-commit $commit_noanchor has no packages/envoy/cmd/dispatch/storedorder.go"; do
  IFS='|' read -r d flags want <<<"$c"
  read -ra flags <<<"$flags"
  run_cluster up "${up_args[@]}" --dispatch-commit "$d" "${flags[@]}"
  ((RC != 0)) || fail "up accepted --dispatch-commit $d ${flags[*]}"
  grep -qF -- "$want" "$tmp/out" || fail "up's refusal of --dispatch-commit $d ${flags[*]} does not say '$want': $(cat "$tmp/out")"
  checker_refused "--dispatch-commit $d ${flags[*]}"
done
pass "up refuses, naming them, before creating anything, stored-order flags it cannot build a checker from: a dispatch commit git lacks, a dispatch tree without the command and no --stored-order-source, a source beside a tree with the command, a source that is not 40 hex, git lacks or lacks INFRA-707's files or entry, and a bad or conflicting --stored-order-checker-commit"

reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_noanchor" --stored-order-source "$commit_so"
((RC != 0)) || fail "up accepted an overlay whose dispatch subcommand table has no registration anchor"
grep -qF -- "the overlay: dispatch commit $commit_noanchor's packages/envoy/cmd/dispatch/subcommands.go holds the registration's anchor \`var subcommands = []subcommand{\` on 0 lines, not 1" "$tmp/out" ||
  fail "up's refusal of an overlay without the registration anchor does not name the anchor: $(cat "$tmp/out")"
grep -qF -- "up: the stored-order checker does not build (dispatch commit $commit_noanchor, source commit $commit_so): the overlay:" "$tmp/out" ||
  fail "up's refusal of an overlay without the registration anchor does not name both commits: $(cat "$tmp/out")"
checker_refused "an overlay without the registration anchor"
pass "up refuses an overlay whose dispatch subcommand table lacks the registration anchor, naming the anchor and both commits, before creating anything"

reset_fake
FAKE_DISPATCH_BUILD_ERROR=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_old" --stored-order-source "$commit_so"
((RC != 0)) || fail "up accepted a checker that does not compile"
grep -qxF -- "cluster.sh: up: the stored-order checker does not build (dispatch commit $commit_old, source commit $commit_so): cmd/dispatch/storedorder.go:42:9: undefined: docs.CheckStoredOrder" "$tmp/out" ||
  fail "up's refusal of a checker that does not compile does not name both commits and the compiler's first error: $(cat "$tmp/out")"
grep -qF 'cmd/dispatch/storedorder.go:57:2: undefined: docs.StoredOrderReport' "$tmp/out" || fail "up did not show the compiler's whole output"
no_create || fail "up created something before refusing a checker that does not compile"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a checker that does not compile"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after a failed build"
pass "up refuses a checker that does not compile, naming the dispatch commit, the source commit and the compiler's first error, before creating anything"

reset_fake
for c in "abab|--browsertype-commit 'abab' is not a full 40-hex commit sha" \
  "$commit_unknown|--browsertype-commit $commit_unknown is not a commit in this checkout's git store" \
  "$commit_so|--browsertype-commit $commit_so has no packages/envoy/loadtest/browsertype, so it has no browsertype"; do
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "${c%%|*}"
  ((RC != 0)) || fail "up accepted --browsertype-commit ${c%%|*}"
  grep -qF -- "${c#*|}" "$tmp/out" || fail "up's refusal of --browsertype-commit ${c%%|*} does not say '${c#*|}'"
  no_create || fail "up created something before refusing --browsertype-commit ${c%%|*}"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing --browsertype-commit ${c%%|*}"
  { [ ! -s "$fake/go-browsertype.log" ] && [ ! -s "$fake/go-dispatch.log" ]; } ||
    fail "up built a binary before refusing --browsertype-commit ${c%%|*}"
done
pass "up refuses a --browsertype-commit that is not 40 hex, that the git store lacks, or whose tree has no loadtest/browsertype, naming it, before creating anything"

# A browsertype whose -help lists no -protect would type into loadgen's revision token: refused
# after its build, before the lock.
reset_fake
FAKE_BT_NO_PROTECT=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype with no -protect"
grep -qF -- "has no -protect flag" "$tmp/out" || fail "up's refusal of a browsertype without -protect does not say so: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype without -protect"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype without -protect"
pass "up refuses a browsertype with no -protect before the lock, naming the flag"

# A browsertype whose -help lists no -person connects with the copy's agent token, which
# Dispatch's document room no longer admits (sjawhar/legion#2541): refused the same way, after
# its build and before the lock.
reset_fake
FAKE_BT_NO_PERSON=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype with no -person"
grep -qF -- "has no -person flag" "$tmp/out" || fail "up's refusal of a browsertype without -person does not say so: $(tail -3 "$tmp/out")"
grep -qF -- "67ac05a4" "$tmp/out" || fail "up's refusal of a browsertype without -person names no commit that has the flag: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype without -person"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype without -person"
pass "up refuses a browsertype with no -person before the lock, naming the flag and the commit that has it"

# A browsertype that names its people in a header opens no room of the copy's Dispatch, which takes
# a person from Google sign-in alone: refused the same way, after its build and before the lock.
reset_fake
FAKE_BT_NO_SIGN_IN=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype that signs no person in"
grep -qF -- "signs no person in (its -help names no LOADTEST_SIGN_IN_ISSUER)" "$tmp/out" || fail "up's refusal of a browsertype that signs no person in does not say so: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype that signs no person in"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype that signs no person in"
pass "up refuses a browsertype that signs no person in before the lock, naming the environment it reads"

# ---- (b) replay-prepare's refusals ---------------------------------------------------------------------

# The committed manifest's seed is null until INFRA-639 uploads it; a seed check that failed any of
# the three conditions is refused too. Each before any kubectl call, so before any kubectl write.
reset_fake
write_manifest "$fake/replay-unpassed.json" '{"passed": false, "version_size_mismatches": 0, "anchors_outside_logged_block": 0}'
write_manifest "$fake/replay-sizes.json" '{"passed": true, "version_size_mismatches": 2, "anchors_outside_logged_block": 0}'
write_manifest "$fake/replay-anchors.json" '{"passed": true, "version_size_mismatches": 0, "anchors_outside_logged_block": 1}'
for c in "null|seed is null): INFRA-639's seed is not uploaded yet" "unpassed|the seed check failed: check.passed is false" \
  "sizes|the seed check failed: version_size_mismatches is 2" "anchors|the seed check failed: anchors_outside_logged_block is 1"; do
  run_cluster replay-prepare --namespace "$ns" --manifest "$fake/replay-${c%%|*}.json"
  ((RC != 0)) || fail "replay-prepare accepted the manifest replay-${c%%|*}.json"
  grep -qF -- "${c#*|}; refusing before it touches the copy" "$tmp/out" || fail "replay-prepare's refusal of replay-${c%%|*}.json does not say '${c#*|}'"
  [ ! -s "$fake/kubectl.log" ] || fail "replay-prepare called kubectl before refusing replay-${c%%|*}.json: $(cat "$fake/kubectl.log")"
  [ ! -s "$fake/curl.log" ] || ! grep -q /api/v1/ "$fake/curl.log" || fail "replay-prepare downloaded a part before refusing replay-${c%%|*}.json"
done
pass "replay-prepare refuses a null seed and a seed check that failed any of its three conditions, before any kubectl call"

# The manifest names no issue, so the operator's LOADTEST_REPLAY_ISSUE must: without it
# replay-prepare refuses before any kubectl call, as stack.sh replay-get does.
reset_fake
(
  unset LOADTEST_REPLAY_ISSUE
  run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
  ((RC != 0)) || fail "replay-prepare accepted an unset LOADTEST_REPLAY_ISSUE"
  grep -qF 'LOADTEST_REPLAY_ISSUE is not set' "$tmp/out" ||
    fail "replay-prepare's refusal does not name LOADTEST_REPLAY_ISSUE: $(cat "$tmp/out")"
  [ ! -s "$fake/kubectl.log" ] || fail "replay-prepare called kubectl before refusing an unset LOADTEST_REPLAY_ISSUE: $(cat "$fake/kubectl.log")"
) || exit 1
pass "replay-prepare refuses an unset LOADTEST_REPLAY_ISSUE, which the manifest does not name, before any kubectl call"

reset_fake
# Own the clock: up reads the heartbeat's age by now(), here the fake clock at clock_start, and the
# heartbeat was written 120 s before clock_start, so the age up reports is exactly 120 s however
# long a loaded machine takes between this write and up's read of the lock -- the window the
# wall-clock form left it (120-159 s) was that read's slack.
write_lock "$other_run" "$(date -u -d "@$((clock_start - 120))" +%Y-%m-%dT%H:%M:%SZ)"
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 2)) || fail "up while the lock exists exited $RC, not 2"
grep -q 'holder pod other-worker-3' "$tmp/out" || fail "up's lock refusal does not name the holder"
grep -qE 'last heartbeat [^ ]+, 120 s ago' "$tmp/out" || fail "up's lock refusal does not give the heartbeat's age"
! grep -q stale "$tmp/out" || fail "up called a 2-minute-old heartbeat stale"
no_create || fail "up created something while the lock existed"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after the lock refused it"
pass "up refuses with exit 2 while the lock exists, naming the holder and the heartbeat's age, and removes the checker it built"

write_lock "$other_run" "$(date -u -d '-20 minutes' +%Y-%m-%dT%H:%M:%SZ)"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 2)) || fail "up while a stale lock exists exited $RC, not 2"
grep -q 'older than 15 min, so the holder is stale' "$tmp/out" || fail "up does not call a 20-minute-old heartbeat stale"
grep -q "cluster.sh down --namespace $ns --run $other_run" "$tmp/out" || fail "up's stale refusal does not name the down command"
pass "up names a lock whose heartbeat is older than 15 min stale, with the command that clears it"

run_cluster down --namespace "$ns"
((RC != 0)) || fail "down removed another run's lock without --run"
grep -q -- "pass --run $other_run" "$tmp/out" || fail "down's refusal of another run's lock does not name --run"
[ -f "$fake/lock.json" ] || fail "down deleted another run's lock without --run"
pass "down refuses another run's lock unless --run names it"

# ---- prebuilt binaries: LOADTEST_CLUSTER_LOADGEN, LOADTEST_CLUSTER_CHECKER and LOADTEST_CLUSTER_FIXTUREBUCKETS ----

prebuilt=$tmp/prebuilt
mkdir -p "$prebuilt"
# The prebuilt loadgen is one of a tree with oidc-mint, which up asks for oidc-mint -h before the
# lock and mints the copy's token issuer with once it holds it (loadgen_mints, mint_identity): the
# fake go's loadgen, with a line that tells it from the one up would build.
go build -o "$prebuilt/loadgen" ./loadtest
printf '# prebuilt elsewhere\n' >>"$prebuilt/loadgen"
chmod -x "$prebuilt/loadgen"
printf '#!/usr/bin/env bash\necho "prebuilt checker: $*"\n' >"$prebuilt/envoy-dispatch"
go build -o "$prebuilt/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
printf '# prebuilt elsewhere\n' >>"$prebuilt/fixturebuckets"
reset_fake
export LOADTEST_CLUSTER_LOADGEN=$prebuilt/loadgen LOADTEST_CLUSTER_CHECKER=$prebuilt/envoy-dispatch
export LOADTEST_CLUSTER_FIXTUREBUCKETS=$prebuilt/fixturebuckets
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up accepted a LOADTEST_CLUSTER_LOADGEN that is not executable"
grep -qF "up: LOADTEST_CLUSTER_LOADGEN='$prebuilt/loadgen' names no executable file" "$tmp/out" ||
  fail "up's refusal of a prebuilt loadgen that is not executable does not name the variable: $(cat "$tmp/out")"
checker_refused "a prebuilt loadgen that is not executable"
pass "up refuses, before it creates anything, a prebuilt binary that is not executable"

chmod +x "$prebuilt/loadgen" "$prebuilt/envoy-dispatch"
reset_fake
rm -f -- "$fake/go.log"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with all binaries prebuilt exited $RC: $(tail -5 "$tmp/out")"
! grep -q '^build' "$fake/go.log" 2>/dev/null || fail "up ran go build with all binaries prebuilt: $(cat "$fake/go.log")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
cmp -s "$prebuilt/loadgen" "$run_dir/loadgen" || fail "the run's loadgen is not the prebuilt one"
cmp -s "$prebuilt/envoy-dispatch" "$run_dir/envoy-dispatch" || fail "the run's stored-order checker is not the prebuilt one"
cmp -s "$prebuilt/fixturebuckets" "$run_dir/fixturebuckets" || fail "the run's fixturebuckets is not the prebuilt one"
grep -qxF -- "provisioned -url nats://127.0.0.1:14222 -replicas 3" "$fake/fixturebuckets.log" ||
  fail "up did not provision the copy's NATS with prebuilt fixturebuckets"
jq -e --arg c "$commit_ok" --arg s "$(sha256sum <"$prebuilt/envoy-dispatch" | cut -d' ' -f1)" \
  '.stored_order == {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: true, sha256: $s, prebuilt: true}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the prebuilt checker: $(jq -c .stored_order "$run_dir/state.json")"
printf '#!/usr/bin/env bash\necho "prebuilt checker of another commit: $*"\n' >"$prebuilt/envoy-dispatch-2"
chmod +x "$prebuilt/envoy-dispatch-2"
LOADTEST_CLUSTER_CHECKER=$prebuilt/envoy-dispatch-2
run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "redeploy with a prebuilt checker exited $RC: $(tail -5 "$tmp/out")"
cmp -s "$prebuilt/envoy-dispatch-2" "$run_dir/envoy-dispatch" || fail "redeploy did not install the prebuilt checker"
jq -e --arg s "$(sha256sum <"$prebuilt/envoy-dispatch-2" | cut -d' ' -f1)" '.stored_order.sha256 == $s and .stored_order.prebuilt == true and .stored_order.renderer_matches' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record redeploy's prebuilt checker: $(jq -c .stored_order "$run_dir/state.json")"
unset LOADTEST_CLUSTER_LOADGEN LOADTEST_CLUSTER_CHECKER LOADTEST_CLUSTER_FIXTUREBUCKETS
pass "up copies prebuilt loadgen, checker and fixturebuckets binaries without running go build, and state.json records the checker as prebuilt; redeploy installs a prebuilt checker for the commit it deploys"

# The child's TMPDIR does not exist. If setup ran, mktemp would create nothing there and
# set -e would make the child exit 1, not 2.
local refusal refusal_tmp refusal_rc expected_part listed_parts
local -a refusal_args
listed_parts=$(bash "$here/cluster.test.sh" --parts)
[ -n "$listed_parts" ] || fail "cluster.test.sh --parts listed no parts"
for refusal in no-argument unknown extra-argument; do
  refusal_tmp=$tmp/$refusal
  refusal_args=()
  case $refusal in
    unknown) refusal_args=(no-such-part) ;;
    extra-argument) refusal_args=(path refusals) ;;
  esac
  refusal_rc=0
  TMPDIR=$refusal_tmp bash "$here/cluster.test.sh" "${refusal_args[@]}" >"$tmp/part-refusal.out" 2>"$tmp/part-refusal.err" ||
    refusal_rc=$?
  ((refusal_rc == 2)) || fail "cluster.test.sh with $refusal exited $refusal_rc, not 2: $(cat "$tmp/part-refusal.err")"
  [ ! -e "$refusal_tmp" ] || fail "cluster.test.sh with $refusal created TMPDIR: $refusal_tmp"
  while IFS= read -r expected_part; do
    grep -qxF -- "$expected_part" "$tmp/part-refusal.err" ||
      fail "cluster.test.sh with $refusal did not name $expected_part: $(cat "$tmp/part-refusal.err")"
  done <<<"$listed_parts"
done
pass "cluster.test.sh with no part, or with an unknown one, exits 2 before its setup, naming every part that --parts prints"
}

part_path() {
# ---- (c) the whole path ----------------------------------------------------------------------------

ln -s -- ../jq-stand-in "$bin/jq"
hash -r

# guarded_by_lock_read PATTERN: the last kubectl call that holds PATTERN came right after a read
# of the lock by the same command, which is what a write through a guarded helper (runner_exec,
# postgres_exec and the rest) looks like: copy_is_ours reads the lock, and the write is that
# command's next kubectl call. The calls are paired in kubectl-calls.log (one line per call,
# tagged with the caller's session), so the run's daemons, each a session of its own, can call
# kubectl in between without changing the answer.
guarded_by_lock_read() {
  local entry sid
  entry=$(grep -F -- "$1" "$fake/kubectl-calls.log" | tail -n1)
  [ -n "$entry" ] || return 1
  sid=${entry%%$'\t'*}
  awk -F '\t' -v g="$sid" -v pat="$1" '
    $1 != g { next }
    index($0, pat) { before = prev }
    { prev = $0 }
    END { exit (index(before, "get configmap dispatch-loadtest-lock") ? 0 : 1) }' "$fake/kubectl-calls.log"
}

# Check the most recent startup: one failed stream read and one successful read after scaling
# the listener, and both before Dispatch scales up.
stream_wait_before_dispatch() {
  awk '
    / scale deployment listener --replicas 1$/ { probes = 0; starting = 1 }
    starting && / stream info ENVOY_NOTIFICATIONS --json$/ { probes++ }
    starting && / scale deployment dispatch --replicas 1$/ { starting = 0; waited = probes }
    END { exit !(waited == 2) }
  ' "$fake/kubectl.log"
}

reset_fake
: >"$fake/stream-not-ready"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
stream_wait_before_dispatch || fail "up did not retry stream info before scaling Dispatch"
pass "up waits for ENVOY_NOTIFICATIONS before scaling Dispatch, even when the first stream read fails"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[ "$(jq -r '.data."holder-pod"' "$fake/lock.json")" = test-worker-0 ] || fail "the lock does not name this pod"
for key in holder-pod holder-uid issue run started heartbeat; do
  [ -n "$(jq -r --arg k "$key" '.data[$k] // empty' "$fake/lock.json")" ] || fail "the lock has no $key"
done
[ "$(stat -c %a "$run_dir/state.json")" = 600 ] || fail "state.json is not mode 600"
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
jq -e --arg image "$pg_image" '.pg_major == "18" and .images.postgres == $image' "$run_dir/state.json" >/dev/null ||
  fail "up did not record PostgreSQL 18 and its pinned pgvector-textsearch image"
grep -qxF "          image: $pg_image" "$fake/applied.yaml" || fail "up did not apply the pinned Postgres image"
! grep -qF '/v2/cybermonklabs/legion/ci/manifests/' "$fake/curl.log" || fail "up tried to resolve the pinned Postgres image"
pass "up applies and records the pinned PostgreSQL 18 image without resolving it"
grep -q 'requests .*limits' "$tmp/out" || fail "up did not print the containers' requests and limits"
# The checker: built from the dispatch commit's own tree (no overlay), in a scratch directory of
# the cluster root before the lock, then moved into the run directory.
assert_dispatch_checker state.json
grep -qx -- "-C $(cd -- "$here/../../../.." && pwd) archive $commit_ok packages/envoy" "$fake/git.log" ||
  fail "up did not git archive packages/envoy of the dispatch commit $commit_ok from the checkout's git store: $(cat "$fake/git.log")"
[[ $(cat "$fake/go-dispatch.log") == "GOWORK=off CGO_ENABLED=0 go build -buildvcs=false -o $LOADTEST_CLUSTER_ROOT/.checker."??????"/envoy-dispatch ./cmd/dispatch" ]] ||
  fail "up did not build one static envoy-dispatch in a scratch directory outside the workspace: $(cat "$fake/go-dispatch.log" 2>/dev/null)"
[ "$(cat "$fake/go-dispatch-tree.log")" = ./cmd/dispatch/storedorder.go$'\n'./internal/dispatch/docs/storedorder.go ] ||
  fail "the checker's tree is not the dispatch commit's: $(cat "$fake/go-dispatch-tree.log")"
cmp -s "$fake/go-subcommands.go" "$fake/git-files/$commit_ok/$so_registry" || fail "up changed the subcommand table of a dispatch tree that has the command"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 2 \( -name '.checker.*' -o -name '.build-src.*' \))" ] || fail "up left the build's scratch directory"
grep -qF "building the stored-order checker, envoy-dispatch (static) of dispatch commit $commit_ok" "$tmp/out" || fail "up did not name the commit it builds the checker from"
jq -e '.browsertype == null' "$run_dir/state.json" >/dev/null || fail "state.json without --browsertype-commit does not record browsertype null"
[ "$(grep -c -- "^-n $ns cp $run_dir/envoy-dispatch $runner_pod:/work/envoy-dispatch " "$fake/kubectl.log")" = 1 ] ||
  fail "up did not copy envoy-dispatch into the runner"
# The buckets a listener copies, which no listener creates: fixturebuckets on this pod
# makes them on the copy's NATS, on 3 replicas, through a port-forward of svc/nats, which comes
# right after a read of the lock and before the listener is scaled up.
grep -qxF -- "provisioned -url nats://127.0.0.1:14222 -replicas 3" "$fake/fixturebuckets.log" ||
  fail "up did not make the buckets a listener copies on the copy's NATS, on 3 replicas, through the port-forward: $(cat "$fake/fixturebuckets.log" 2>/dev/null)"
grep -qx -- "-n $ns port-forward svc/nats :4222" "$fake/kubectl.log" || fail "up did not port-forward svc/nats to a port the kernel chose"
guarded_by_lock_read 'port-forward svc/nats' || fail "up's port-forward to the copy's NATS did not come right after a read of the lock"
forward_at=$(grep -nF -- 'port-forward svc/nats' "$fake/kubectl.log" | cut -d: -f1 | tail -n1)
listener_at=$(grep -nF -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1 | tail -n1)
[ -n "$forward_at" ] && [ -n "$listener_at" ] && ((forward_at < listener_at)) ||
  fail "up scaled the listener up (kubectl.log line ${listener_at:-none}) before it made the buckets (line ${forward_at:-none})"
pass "up makes the buckets a listener copies on the copy's NATS, on 3 replicas, through a port-forward after a read of the lock, before it starts the listener"
pg_password=$(jq -r .secrets.pg_password "$run_dir/state.json")

# no_credential_in_args: no kubectl call and no jq call so far carries a credential of the copy
# among its arguments, where every user of this pod can read it (/proc/<pid>/cmdline).
no_credential_in_args() {
  local log name value
  for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
    # A log no call wrote cannot show a credential in a call, so the check would prove nothing.
    [ -s "$log" ] || fail "no call wrote $log, so no_credential_in_args can see no argument in it"
  done
  # Every secret of the copy, each of the eight up makes among them; the Postgres password stands
  # for the URL that holds it, whose rest is no secret, the account token is Dispatch's identity
  # token that loadgen oidc-mint signed, and the stub-chat token is the answerer's stand-in's
  # bearer. A state.json without one of up's fails here, so no check below compares against nothing.
  while read -r name value; do
    [ -n "$value" ] || fail "$run_dir/state.json has no $name"
    for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
      ! grep -qF -- "$value" "$log" ||
        fail "a ${log##*/} call carries the copy's $name on its command line: $(grep -m1 -F -- "$value" "$log" | cut -c1-300)"
    done
  done < <(jq -r '.secrets | to_entries[] | "\(.key) \(.value)"' "$run_dir/state.json")
  local made
  for made in pg_password dispatch_token listener_token signing_key stub_chat_token stub_broker_token sign_in_client_secret account_token; do
    jq -e --arg n "$made" '.secrets | has($n)' "$run_dir/state.json" >/dev/null || fail "$run_dir/state.json does not hold the copy's $made"
  done
}

# up made the copy's eight secrets and wrote them into state.json: no call of up carried one as an
# argument (the logs hold only up's calls here, since reset_fake ran before it).
no_credential_in_args
pass "up writes the copy's eight secrets into state.json with no kubectl or jq call carrying one as an argument"

# Dispatch's identity at the copy's listener. applied_env NAME: the value of the first env entry
# NAME up applied; configmap_doc KEY: the oidc-issuer ConfigMap's KEY as up applied it.
applied_env() { awk -v n="$1" '$1 == "-" && $2 == "name:" && $3 == n { getline; sub(/^ *value: */, ""); print; exit }' "$fake/applied.yaml"; }
configmap_doc() { sed -n "s/^  $1: '\\(.*\\)'\$/\\1/p" "$fake/applied.yaml" | head -n1; }
issuer=http://oidc-issuer.$ns.svc:8080
! grep -q -- ' get --raw ' "$fake/kubectl.log" || fail "up still reads the cluster's own token issuer, which no pod of the copy can reach: $(grep -m1 -- ' get --raw ' "$fake/kubectl.log")"
[ "$(grep -c '^oidc-mint ' "$fake/loadgen.log")" = 1 ] || fail "up did not run loadgen oidc-mint once: $(grep '^oidc-mint' "$fake/loadgen.log")"
# The token's claims are the listener's settings as up applied them, so the listener admits it as
# Dispatch's principal, and its file is one of the run's own of mode 600.
want="oidc-mint -issuer $(applied_env ENVOY_OIDC_ISSUER) -audience $(applied_env ENVOY_OIDC_AUDIENCE) -lifetime 168h -sub $(applied_env ENVOY_DISPATCH_PRINCIPAL)=$run_dir/tmp/account-token."
mint_line=$(grep '^oidc-mint ' "$fake/loadgen.log")
[[ $mint_line == "$want"?????? && ${#mint_line} == $((${#want} + 6)) ]] ||
  fail "loadgen oidc-mint was not given the listener's issuer, audience and principal, and a token file of the run's: $mint_line, want $want<6 characters>"
[ "$(applied_env ENVOY_OIDC_ISSUER)" = "$issuer" ] && [ "$(applied_env ENVOY_DISPATCH_PRINCIPAL)" = "system:serviceaccount:$ns:default" ] ||
  fail "the listener does not verify against the copy's own issuer $issuer for system:serviceaccount:$ns:default"
jq -e --arg i "$issuer" '.oidc_issuer == $i and .oidc_key == {kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the copy's issuer and the minted key: $(jq -c '{oidc_issuer, oidc_key}' "$run_dir/state.json")"
[ "$(jq -r .secrets.account_token "$run_dir/state.json")" = fake-jose-header.fake-mint-claims.fake-mint-signature ] ||
  fail "state.json does not keep the minted token as secrets.account_token"
[ -z "$(find "$run_dir/tmp" -name 'account-token.*')" ] || fail "up left the file loadgen oidc-mint wrote Dispatch's token to in $run_dir/tmp"
# The issuer serves the minted key under the copy's own issuer, on the Service the issuer's URL names.
jq -e --arg i "$issuer" '. == {issuer: $i, jwks_uri: ($i + "/jwks"), response_types_supported: ["id_token"], subject_types_supported: ["public"], id_token_signing_alg_values_supported: ["ES256"]}' \
  <<<"$(configmap_doc openid-configuration)" >/dev/null || fail "the issuer's discovery document does not name $issuer: $(configmap_doc openid-configuration)"
jq -e '.keys == [{kty: "EC", crv: "P-256", alg: "ES256", use: "sig", kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}]' <<<"$(configmap_doc jwks)" >/dev/null ||
  fail "the issuer's key set is not the minted key: $(configmap_doc jwks)"
awk '/^kind: Service$/ { s = 1 } s && /^  name: oidc-issuer$/ { n = 1 } n && /port: 8080$/ { found = 1 } /^---$/ { s = n = 0 } END { exit !found }' "$fake/applied.yaml" ||
  fail "no Service oidc-issuer on port 8080, the one $issuer names"
# Dispatch's token is the minted one, from the run's Secret; no kubelet projection of the cluster's.
grep -qxF '  ENVOY_ACCOUNT_TOKEN: fake-jose-header.fake-mint-claims.fake-mint-signature' "$fake/applied.yaml" ||
  fail "the run's Secret does not hold the minted token as ENVOY_ACCOUNT_TOKEN"
! grep -q serviceAccountToken "$fake/applied.yaml" || fail "a manifest still projects the cluster's ServiceAccount token, whose issuer no pod of the copy can reach"
grep -A5 -- '- name: envoy-listener-token$' "$fake/applied.yaml" | tr -d ' \n' | grep -qF -- '-name:envoy-listener-tokensecret:secretName:dispatch-credentialsitems:-key:ENVOY_ACCOUNT_TOKENpath:token' ||
  fail "Dispatch's envoy-listener-token volume is not the run's Secret's ENVOY_ACCOUNT_TOKEN as file token"
# The issuer before the listener, which reads it when it starts; the check once Dispatch is up.
issuer_at=$(grep -n -m1 '^# oidc-issuer.yaml:' "$fake/applied.yaml" | cut -d: -f1)
listener_at=$(grep -n -m1 '^# listener.yaml:' "$fake/applied.yaml" | cut -d: -f1)
[ -n "$issuer_at" ] && [ -n "$listener_at" ] && ((issuer_at < listener_at)) || fail "up did not apply manifests/oidc-issuer.yaml before manifests/listener.yaml"
rollout_at=$(grep -n -m1 -- 'rollout status deployment/oidc-issuer' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
probe_at=$(grep -n -m1 -- 'printf "Authorization: Bearer' "$fake/kubectl.log" | cut -d: -f1)
dispatch_at=$(grep -n -m1 -- 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
[ -n "$rollout_at" ] && [ -n "$scale_at" ] && ((rollout_at < scale_at)) || fail "up did not wait for the issuer's rollout before it scaled the listener"
[ -n "$probe_at" ] && [ -n "$dispatch_at" ] && ((dispatch_at < probe_at)) || fail "up did not check Dispatch's identity once Dispatch was up"
[ "$(cat "$fake/identity-probes")" = envoy-dispatch ] || fail "up did not check Dispatch's identity once, from Dispatch's container: $(cat "$fake/identity-probes" 2>/dev/null)"
grep -qF "the listener takes a send's role mark from Dispatch's token: system:serviceaccount:$ns:default, issued by $issuer" "$tmp/out" ||
  fail "up did not say the listener takes the role mark from Dispatch's token"
pass "up mints the copy's own token issuer, serves its key inside the namespace before the listener starts, gives Dispatch the minted token for the listener's issuer, principal and audience, and checks the listener takes the role mark from it"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
[ -f "$run_dir/seed.json" ] || fail "seed kept no seed.json in the run directory"
# seed.meta.json's counts are stack.sh's (common.sh SEED_COUNTS_SQL), the reference documents'
# among them, so a seed with loadgen seed-refs is told from one without. The fake kubectl answers
# every count only for exactly that query, so counts that are missing here are counts the seed
# did not ask Postgres for.
for k in artifact_versions ref_targets ref_target_versions ref_sources artifact_refs; do
  jq -e --arg k "$k" '.counts | has($k)' "$run_dir/seed.meta.json" >/dev/null ||
    fail "seed.meta.json's counts lack $k, which common.sh's SEED_COUNTS_SQL counts: $(jq -c .counts "$run_dir/seed.meta.json" 2>/dev/null)"
done
# Each of the seed's loadgen jobs is given the -…-file forms of its credentials, naming files the
# runner wrote for that job alone, and no kubectl call carries a credential.
for job in seed seed-refs seed-finish; do
  start=$(grep "^$job /work/loadgen " "$fake/runner-starts") || fail "the seed started no loadgen $job in the runner"
  wants=("-pg-file /work/secrets/$job\.[0-9a-f]+/pg-url ")
  [ "$job" = seed-finish ] ||
    wants+=("-token-file /work/secrets/$job\.[0-9a-f]+/dispatch-token " "-listener-token-file /work/secrets/$job\.[0-9a-f]+/listener-token ")
  for want in "${wants[@]}"; do
    [[ "$start " =~ \ $want ]] || fail "loadgen $job is not given '$want': $start"
  done
  for gone in "-token " "-listener-token " "-pg "; do
    [[ "$start " != *" $gone"* ]] || fail "loadgen $job is still given ${gone% } as a value: $start"
  done
  job_credentials "$job"
done
no_credential_in_args
pass "seed's loadgen jobs read the copy's credentials from files of mode 600 the runner writes for each job alone and removes when it ends, and no kubectl call carries one"

run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC"
# The step's reset deletes the buckets and must make them again: it removes the fixture's marker
# with them, since fixturebuckets leaves a server that holds the marker as it is.
[ "$(tail -n1 "$fake/fixturebuckets.log")" = "provisioned -url nats://127.0.0.1:14222 -replicas 3" ] ||
  fail "the step's reset did not make the buckets a listener copies again: $(cat "$fake/fixturebuckets.log")"
marker_rm_at=$(grep -nF -- 'stream rm ENVOY_TEST_FIXTURE -f' "$fake/kubectl.log" | cut -d: -f1 | tail -n1)
forward_at=$(grep -nF -- 'port-forward svc/nats' "$fake/kubectl.log" | cut -d: -f1 | tail -n1)
listener_at=$(grep -nF -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1 | tail -n1)
[ -n "$marker_rm_at" ] && ((marker_rm_at < forward_at && forward_at < listener_at)) ||
  fail "the step's reset did not remove the marker (kubectl.log line ${marker_rm_at:-none}), then make the buckets (line $forward_at), then scale the listener up (line $listener_at)"
pass "a step's reset removes the fixture's marker with the buckets and makes them again before it scales the listener up"
for f in reset.json copy-meta.json meta.json summary.json postgres-settings.txt containers-before.tsv containers-after.tsv pg-stats-before.json pg-stats-after.json; do
  [ -f "$run_dir/steps/smoke/$f" ] || fail "the step directory has no $f"
done
[ ! -f "$run_dir/steps/smoke/step-failed.json" ] || fail "a step with no restart was marked failed"
# heap.txt comes back by its own compressed stream (one tar of a 1 GB heap.txt once ended early),
# byte for byte, and the step's other files by the first.
cmp -s "$fake/stepdir/heap.txt" "$run_dir/steps/smoke/heap.txt" || fail "heap.txt did not come back from the runner"
grep -q -- 'gzip -1 -c /work/steps/smoke/heap.txt' "$fake/kubectl.log" || fail "heap.txt did not come back by its own stream"
start=$(grep '^step-smoke ' "$fake/runner-starts") || fail "the step started no loadgen run in the runner"
for want in "run -allow-foreign" "-events 4 " "-sessions 400 " "-requests 60 " "-duration 1m " "-warmup 30s " "-grace 20s " \
  "-rng-seed 1 " "-copy-meta /work/meta/smoke.json" "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/step-smoke\.[0-9a-f]+)/dispatch-token\  ]] || fail "the step's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
job_credentials step-smoke
no_credential_in_args
jq -e '.namespace == "'"$ns"'" and .postgres.version != "" and .postgres.settings_sha256 != "" and .node_cpu_model.dispatch == "Fake CPU @ 2.00GHz" and (.pods | length) == 8' \
  "$run_dir/steps/smoke/copy-meta.json" >/dev/null || fail "copy-meta.json lacks a field: $(cat "$run_dir/steps/smoke/copy-meta.json")"
# The phase and the reads-only flag, which loadgen curves reads to place the step in the curves.
jq -e '.phase == "steps" and .reads_only == false' "$run_dir/steps/smoke/copy-meta.json" >/dev/null ||
  fail "copy-meta.json does not record the step's phase and reads_only: $(cat "$run_dir/steps/smoke/copy-meta.json")"
jq -e '.bgwriter.buffers_clean == 0' "$run_dir/steps/smoke/pg-stats-after.json" >/dev/null ||
  fail "pg-stats-after.json does not hold pg_stat_bgwriter: $(cat "$run_dir/steps/smoke/pg-stats-after.json")"
# The stored-order check after the step: --since the window start, DATABASE_URL set from standard
# input, the password on no command line and in no recorded file, and a clean run's counts.
grep -qx -- "args stored-order --since 2026-10-28T10:00:00Z" "$fake/stored-order.log" ||
  fail "envoy-dispatch was not run as stored-order --since the window start: $(cat "$fake/stored-order.log" 2>/dev/null)"
grep -qxF -- "DATABASE_URL postgres://dispatch:$pg_password@postgres.$ns.svc:5432/dispatch?sslmode=disable" "$fake/stored-order.log" ||
  fail "stored-order ran without the copy's DATABASE_URL"
so_call=$(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log") || fail "no kubectl call ran stored-order in the runner"
[[ $so_call == "-n $ns exec -i $runner_pod -c runner -- sh -c "*" sh 7200 2026-10-28T10:00:00Z" ]] ||
  fail "stored-order's kubectl call is not an exec -i in the runner bounded at 7200 s since the window start, over every document: $so_call"
[ ! -e "$run_dir/steps/smoke/stored-order-typed.json" ] || fail "a step that did not type ran the typed stored-order call"
! grep -qF -- "$pg_password" <<<"$so_call" || fail "stored-order's kubectl call carries the Postgres password"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$run_dir/steps/smoke/stored-order.txt" ||
  fail "stored-order.txt does not hold the command's output: $(cat "$run_dir/steps/smoke/stored-order.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null, evidence: []}' \
  "$run_dir/steps/smoke/stored-order.json" >/dev/null || fail "a clean run's stored-order.json is wrong: $(cat "$run_dir/steps/smoke/stored-order.json" 2>/dev/null)"
grep -qF "step smoke: stored-order (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2 mismatched=0 refused=0 failed=0" "$tmp/out" ||
  fail "step smoke did not print the stored-order counts"
# A clean run exports no evidence.
! grep -qF -- '\copy' "$fake/kubectl.log" || fail "a clean stored-order run exported evidence: $(grep -F -- '\copy' "$fake/kubectl.log")"
[ ! -e "$run_dir/steps/smoke/stored-order-evidence" ] || fail "a clean stored-order run wrote stored-order-evidence/"

# --typing on a run that up gave no --browsertype-commit: refused, naming the flag, before the step
# or the replay touches anything (no scale, no psql; the daemons' calls go on beside it); and a
# --typing-* flag without --typing.
for sub in "step --namespace $ns typed 1 --duration 1m --typing" "replay --namespace $ns typed --typing"; do
  calls=$(own_calls_mark)
  read -ra words <<<"$sub"
  run_cluster "${words[@]}"
  ((RC != 0)) || fail "${words[0]} --typing ran although up was given no --browsertype-commit"
  grep -qF -- "${words[0]}: --typing needs INFRA-707's browsertype, and up was given no --browsertype-commit" "$tmp/out" ||
    fail "${words[0]} --typing without browsertype does not name --browsertype-commit"
  [ ! -e "$run_dir/steps/typed" ] || fail "${words[0]} --typing without browsertype made its step directory"
  new_calls=$(own_calls_since "$calls")
  ! grep -qE ' (scale|cp) | psql ' <<<"$new_calls" ||
    fail "${words[0]} --typing without browsertype touched the copy: $new_calls"
done
run_cluster step --namespace "$ns" typed 1 --typing-peers 3
{ ((RC != 0)) && grep -qF -- '--typing-peers needs --typing' "$tmp/out"; } || fail "step accepted --typing-peers without --typing"
pass "step and replay refuse --typing when up was given no --browsertype-commit, naming it, before anything"

boxes=$(grep -c -- "-l dispatch-loadtest/run=$run,dispatch-loadtest/role=nats-box -o json" "$fake/kubectl.log" || true)
FAKE_STORED_ORDER=mismatch run_cluster step --namespace "$ns" reads 10 --duration 1m --reads-only
((RC == 0)) || fail "step --reads-only with a stored-order mismatch exited $RC"
jq -e --argjson k "$checker" 'del(.evidence) == $k + {exit: 1, since: "2026-10-28T10:00:00Z", documents: 3, clean: 1, mismatched: 1, refused: 1, failed: 0, unchecked: null}' \
  "$run_dir/steps/reads/stored-order.json" >/dev/null || fail "a mismatching run's stored-order.json is wrong: $(cat "$run_dir/steps/reads/stored-order.json" 2>/dev/null)"
grep -qF 'step reads: stored-order (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 1, documents=3 clean=1 mismatched=1 refused=1 failed=0 unchecked=null; a correctness finding, not a step failure' "$tmp/out" ||
  fail "step reads did not print the mismatching stored-order counts as a finding"
[ ! -f "$run_dir/steps/reads/step-failed.json" ] || fail "a stored-order mismatch was recorded as a step failure: $(cat "$run_dir/steps/reads/step-failed.json")"
grep -q "^cgroup-merge $run_dir/steps/reads " "$fake/loadgen.log" || fail "step reads did not go on to cgroup-merge after a stored-order mismatch"
# The evidence of the mismatched document (11111111-...) and the refused one (22222222-...): each
# table psql \copy'd to stdout from database dispatch in the Postgres pod, gzipped here, the
# issue's events since the window start, version 7's markdown, and the start-* tables from the
# template dispatch_seed the step was reset from; none of the clean 33333333-.... The fake's
# doc_checkpoints of 22222222-... fails: reported, no step failure.
so_mismatch=11111111-1111-4111-8111-111111111111 so_refused=22222222-2222-4222-8222-222222222222
ev=$run_dir/steps/reads/stored-order-evidence
evidence_calls "$tmp/evidence-calls" || fail "an evidence export's statement_timeout is not within its 600 s: $(grep -oE "statement_timeout = '[0-9]+s'" "$fake/kubectl.log")"
for id in "$so_mismatch" "$so_refused"; do
  for t in "artifacts where id = '$id'" "doc_checkpoints where artifact_id = '$id'" "artifact_versions where artifact_id = '$id' order by number" \
    "doc_updates where artifact_id = '$id' order by version" "doc_snapshots where artifact_id = '$id' order by name"; do
    grep -qxF -- "$(psql_call dispatch) \\copy (select * from $t) to stdout with csv header" "$tmp/evidence-calls" ||
      fail "the evidence export did not \\copy $t to stdout from database dispatch in the Postgres pod: $(grep -F -- '\copy' "$tmp/evidence-calls")"
    [ "${t%% *}" = artifacts ] && continue
    grep -qxF -- "$(psql_call dispatch_seed) \\copy (select * from $t) to stdout with csv header" "$tmp/evidence-calls" ||
      fail "the evidence export did not \\copy $t from the step's template dispatch_seed: $(grep -F -- '\copy' "$tmp/evidence-calls")"
  done
  grep -qxF -- "$(psql_call dispatch) \\copy (select e.* from events e where (e.artifact_id = '$id' or e.issue_key = (select issue_key from artifacts where id = '$id')) and e.created_at >= '2026-10-28T10:00:00Z' order by e.seq) to stdout with csv header" "$tmp/evidence-calls" ||
    fail "the evidence export did not \\copy $id's issue events since the window start from database dispatch: $(grep -F events "$tmp/evidence-calls")"
done
[ "$(grep -cF -- '\copy' "$fake/kubectl.log")" = 20 ] || fail "the evidence export ran other \\copy calls: $(grep -F -- '\copy' "$fake/kubectl.log")"
! grep -qF 33333333 "$fake/kubectl.log" || fail "the evidence export took the clean document 33333333-..."
grep -qxF -- "$(psql_call dispatch) \\pset tuples_only on -c \\pset format unaligned -c select encode(convert_to(markdown, 'UTF8'), 'base64') from artifact_versions where artifact_id = '$so_mismatch' and number = 7 and markdown is not null" \
  "$tmp/evidence-calls" || fail "the evidence export did not read version 7's markdown: $(grep -F markdown "$fake/kubectl.log")"
[ "$(grep -cF "encode(convert_to(markdown" "$fake/kubectl.log")" = 1 ] || fail "the evidence export read the markdown of a version that did not mismatch"
start_files="start-artifact_versions.csv.gz start-doc_checkpoints.csv.gz start-doc_snapshots.csv.gz start-doc_updates.csv.gz"
[ "$(names "$ev/$so_mismatch")" = "artifact_versions.csv.gz artifacts.csv.gz doc_checkpoints.csv.gz doc_snapshots.csv.gz doc_updates.csv.gz issue-events-in-window.csv.gz $start_files version-7.md " ] ||
  fail "the mismatched document's evidence is not one gzipped CSV per table, the events, the start-* tables and version-7.md: $(names "$ev/$so_mismatch")"
[ "$(names "$ev/$so_refused")" = "artifact_versions.csv.gz artifacts.csv.gz doc_snapshots.csv.gz doc_updates.csv.gz issue-events-in-window.csv.gz $start_files " ] ||
  fail "the refused document's evidence is not the tables that exported: $(names "$ev/$so_refused")"
printf 'number,markdown\n1,"# One\n\nbody"\n7,"# Seven ""x"""\n' | cmp -s - <(gzip -dc "$ev/$so_mismatch/artifact_versions.csv.gz") ||
  fail "artifact_versions.csv.gz is not psql's CSV: $(gzip -dc "$ev/$so_mismatch/artifact_versions.csv.gz")"
printf 'id,issue_key,seq,type,payload\n1,LGA-1,1,doc.updated,"{""a"":\n1}"\n2,LGA-1,2,doc.updated,{}\n' | cmp -s - <(gzip -dc "$ev/$so_mismatch/issue-events-in-window.csv.gz") ||
  fail "issue-events-in-window.csv.gz is not psql's CSV: $(gzip -dc "$ev/$so_mismatch/issue-events-in-window.csv.gz")"
printf 'artifact_id,version,update\nfake,1,\\x01\n' | cmp -s - <(gzip -dc "$ev/$so_mismatch/start-doc_updates.csv.gz") ||
  fail "start-doc_updates.csv.gz is not the template's CSV: $(gzip -dc "$ev/$so_mismatch/start-doc_updates.csv.gz")"
printf '# Seven "x"\n\nbody\n' | cmp -s - "$ev/$so_mismatch/version-7.md" || fail "version-7.md is not the stored markdown: $(cat "$ev/$so_mismatch/version-7.md")"
jq -e --arg m "$so_mismatch" --arg r "$so_refused" '
  {"start-doc_checkpoints.csv.gz": 0, "start-artifact_versions.csv.gz": 0, "start-doc_updates.csv.gz": 1, "start-doc_snapshots.csv.gz": 0} as $start
  | .evidence == [
    {artifact: $m, files: ({"artifacts.csv.gz": 1, "doc_checkpoints.csv.gz": 0, "artifact_versions.csv.gz": 2, "doc_updates.csv.gz": 3,
      "doc_snapshots.csv.gz": 1, "issue-events-in-window.csv.gz": 2} + $start), versions: [7]},
    {artifact: $r, files: ({"artifacts.csv.gz": 1, "artifact_versions.csv.gz": 2, "doc_updates.csv.gz": 3, "doc_snapshots.csv.gz": 1,
      "issue-events-in-window.csv.gz": 2} + $start), versions: [],
     error: ["doc_checkpoints.csv.gz: exit 1: ERROR:  canceling statement due to statement timeout"]}]' \
  "$run_dir/steps/reads/stored-order.json" >/dev/null || fail "stored-order.json's evidence is wrong: $(jq -c .evidence "$run_dir/steps/reads/stored-order.json")"
grep -qF "step reads: the stored-order evidence of $so_refused is incomplete: doc_checkpoints.csv.gz: exit 1: ERROR:  canceling statement due to statement timeout" "$tmp/out" ||
  fail "step reads did not report the failed part of the evidence export"
grep -qF "step reads: the stored-order evidence of 2 mismatched or refused documents is in $ev (kept on this pod, not uploaded)" "$tmp/out" ||
  fail "step reads did not name where the stored-order evidence is"
start=$(grep '^step-reads ' "$fake/runner-starts")
[[ $start == *"-events 0 "* && $start == *"-requests 600 "* ]] || fail "a --reads-only step at 10x is not 0 events and 600 requests: $start"
jq -e '.phase == "steps" and .reads_only == true' "$run_dir/steps/reads/copy-meta.json" >/dev/null ||
  fail "a --reads-only step's copy-meta.json does not record reads_only true: $(cat "$run_dir/steps/reads/copy-meta.json")"
boxes=$(($(grep -c -- "-l dispatch-loadtest/run=$run,dispatch-loadtest/role=nats-box -o json" "$fake/kubectl.log") - boxes))
((boxes == 1)) || fail "a step's reset looked up the nats-box pod $boxes times, not once"
[ "$(grep -c -- "^-n $ns cp $run_dir/seed.json $runner_pod:/work/seed.json " "$fake/kubectl.log")" = 1 ] ||
  fail "seed.json was copied into the runner again although the runner held it"
grep -qx -- "-n $ns exec $runner_pod -c runner -- rm -rf /work/steps/smoke /work/meta/smoke.json" "$fake/kubectl.log" ||
  fail "step smoke's directory and copy-meta file were not removed from the runner once copied back"
pass "a step's reset looks up the nats-box pod once, seed.json goes into the runner only when it lacks it, and a step's directory leaves the runner once copied back"

: >"$fake/stream-not-ready"
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare exited $RC"
stream_wait_before_dispatch || fail "replay-prepare did not retry stream info before scaling Dispatch"
pass "replay-prepare waits for ENVOY_NOTIFICATIONS before scaling Dispatch on the restored seed"
for slug in fake-replay-tar-zst-part00 fake-replay-tar-zst-part01 fake-seed-dump-part00; do
  grep -q "/api/v1/issues/INFRA-639/artifacts/$slug/versions/1\$" "$fake/curl.log" || fail "replay-prepare did not download $slug"
done
cmp -s "$fake/pod-dump" "$fake/parts/fake-seed-dump-part00" || fail "the dump streamed into the Postgres pod is not the seed part"
grep -q -- '^pg_restore --no-owner --no-privileges .*-d dispatch /var/lib/postgresql/copy/replay-seed.dump$' "$fake/restores" ||
  fail "replay-prepare did not pg_restore --no-owner --no-privileges into database dispatch: $(cat "$fake/restores" 2>/dev/null)"
# The two long writes of replay-prepare, which kube's 300 s would cut, carry a bound of their own
# (postgres_exec -t) and go through the guard with every other write into postgres-0: each is the
# kubectl call right after a read of the lock.
guarded_by_lock_read 'exec -i postgres-0 -c postgres -- sh -c cat >"$1"' ||
  fail "the seed dump streamed into postgres-0 did not go through postgres_exec: no lock read came right before it ($(grep -nF -- 'sh -c cat >"$1"' "$fake/kubectl.log" | tail -n1))"
guarded_by_lock_read 'exec postgres-0 -c postgres -- pg_restore' ||
  fail "the pg_restore of the seed dump did not go through postgres_exec: no lock read came right before it ($(grep -nF -- 'pg_restore' "$fake/kubectl.log" | tail -n1))"
[ -f "$fake/replay-template" ] || fail "replay-prepare did not rename the database to dispatch_replay"
jq -e --arg dump "$(jq -r .seed.dump_sha256 "$seeded")" --arg tar "$(jq -r .bundle.tar_zst_sha256 "$seeded")" \
  '.seed_dump_sha256 == $dump and .bundle_tar_zst_sha256 == $tar and .migration_before == 121 and .migration_after == 121
    and .schema_version == 121 and .checksum.md5 == "fakemd5" and (.seconds | has("restore") and has("quiet") and has("total"))' \
  "$run_dir/replay-prepared.json" >/dev/null || fail "replay-prepared.json lacks a field: $(cat "$run_dir/replay-prepared.json")"
FAKE_STORED_ORDER=nosummary run_cluster replay --namespace "$ns" r16
((RC == 0)) || fail "replay r16 exited $RC"
jq -e --argjson k "$checker" '. == $k + {exit: 1, since: "2026-10-28T10:00:00Z", documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null, evidence: []}' \
  "$run_dir/steps/r16/stored-order.json" >/dev/null || fail "a stored-order run with no summary line does not record null counts: $(cat "$run_dir/steps/r16/stored-order.json" 2>/dev/null)"
grep -qF 'stored-order: open database: failed to connect' "$run_dir/steps/r16/stored-order.txt" || fail "stored-order.txt does not hold the command's standard error"
[ "$(grep -c -- "^-n $ns cp $run_dir/envoy-dispatch $runner_pod:/work/envoy-dispatch " "$fake/kubectl.log")" = 1 ] ||
  fail "envoy-dispatch was copied into the runner again although the runner held it since up"
! grep -rlF -- "$pg_password" "$run_dir"/steps/*/stored-order.txt "$run_dir"/steps/*/stored-order.json || fail "a stored-order file holds the Postgres password"
start=$(grep '^replay-r16 ' "$fake/runner-starts") || fail "replay r16 started no loadgen run in the runner"
for want in "env LOADTEST_ROOT=/work/root LOADTEST_GOMAXPROCS=16 /work/loadgen run -allow-foreign -source replay " \
  "-events 0 -requests 0 -replay-inputs /work/bundle -replay-rate 1 -replay-from 0 -replay-to 39m -rng-seed 1 -warmup 30s " \
  "-copy-meta /work/meta/r16.json" "-pprof http://dispatch-pprof.$ns.svc:6061" "-metrics http://dispatch.$ns.svc:8766" \
  "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/replay-r16\.[0-9a-f]+)/dispatch-token\  ]] || fail "replay r16's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
# The replay and the checksums replay-prepare and its reset read (replay_checksum) take the copy's
# credentials as the seed and the step do, and still no kubectl call carries one.
job_credentials replay-r16
job_credentials replay-checksum
grep -qE -- "sh /work/secrets/replay-checksum\.[0-9a-f]+ /work/loadgen replay-checksum -allow-foreign -url http://dispatch\.$ns\.svc:8766 -token-file /work/secrets/replay-checksum\.[0-9a-f]+/dispatch-token " "$fake/kubectl.log" ||
  fail "no loadgen replay-checksum was given its credentials' files: $(grep -F 'replay-checksum' "$fake/kubectl.log" | tail -n1)"
no_credential_in_args
pass "replay and replay-checksum read the copy's credentials from files the runner writes for each and removes when it ends, and no kubectl or jq call of up, seed, step, replay-prepare or replay carries one"
for f in reset.json replay-prepared.json last-reset.json envoy-dispatch.json pg-stats-before.json pg-stats-after.json summary.json CODEPATHS.md; do
  [ -f "$run_dir/steps/r16/$f" ] || fail "the replay step directory has no $f"
done
jq -e '.phase == "replay" and .reads_only == false' "$run_dir/steps/r16/copy-meta.json" >/dev/null ||
  fail "the replay's copy-meta.json does not record the phase replay: $(cat "$run_dir/steps/r16/copy-meta.json")"
jq -e '.template == "dispatch_replay" and .checksum.md5 == "fakemd5"' "$run_dir/steps/r16/reset.json" >/dev/null ||
  fail "replay r16's reset is not from dispatch_replay with its checksum: $(cat "$run_dir/steps/r16/reset.json")"
jq -e --arg dump "$(jq -r .seed.dump_sha256 "$seeded")" '.seed_dump_sha256 == $dump' "$run_dir/steps/r16/last-reset.json" >/dev/null ||
  fail "last-reset.json does not name the seed dump"
jq -e --arg c "$commit_ok" '.dispatch_commit == $c' "$run_dir/steps/r16/envoy-dispatch.json" >/dev/null || fail "envoy-dispatch.json does not name the commit"
{ grep -q -- "cp $run_dir/steps/r16/last-reset.json $runner_pod:/work/root/replay/last-reset.json" "$fake/kubectl.log" &&
  grep -q -- "cp $run_dir/steps/r16/envoy-dispatch.json $runner_pod:/work/root/bin/envoy-dispatch.json" "$fake/kubectl.log"; } ||
  fail "replay r16 did not put last-reset.json and envoy-dispatch.json under the runner's LOADTEST_ROOT"
cmp -s "$seeded" "$run_dir/replay-manifest.json" || fail "replay-prepare did not keep the manifest as replay-manifest.json"
grep -qx -- "codepaths -step $run_dir/steps/r16 -out $run_dir/steps/r16 -heap-start $run_dir/steps/r16/heap-start.pprof -heap-end $run_dir/steps/r16/heap-end.pprof -outage-cores 11.1,13.8 -outage-memory 13.8 -residual-notes $run_dir/replay-residual.md -window-offset 0" \
  "$fake/loadgen.log" || fail "replay r16 did not run loadgen codepaths beside the outage: $(grep '^codepaths ' "$fake/loadgen.log")"
# The fixture's seed check holds neither anchor_rules nor sign_flipped.
{
  cat "$here/replay-residual.md"
  printf '%s\n' '- Anchors by placement rule (seed check): not recorded on the logged quote, not recorded on a sentence in the logged block, not recorded on the nearest surviving block, of not recorded (share placed approximately not recorded).' \
    "- Seed versions with the size change's sign flipped (seed check): not recorded."
} | cmp -s - "$run_dir/replay-residual.md" || fail "the run's replay-residual.md is not the residual notes and the seed check's lines: $(cat "$run_dir/replay-residual.md")"
grep -qx r16 "$run_dir/phases/replay" || fail "replay r16 is not in the phase replay"
# The replay's own long write, the bundle into the runner, carries its bound (runner_exec -t) and
# goes through the guard too.
guarded_by_lock_read "exec -i $runner_pod -c runner -- tar -C /work -xf -" ||
  fail "the bundle streamed into the runner did not go through runner_exec: no lock read came right before it ($(grep -nF -- 'tar -C /work -xf -' "$fake/kubectl.log" | tail -n1))"
[ "$(grep -c -- "^-n $ns cp $run_dir/loadgen $runner_pod:/work/loadgen " "$fake/kubectl.log")" = 1 ] ||
  fail "loadgen was copied into the runner again although the runner held it since up"
pass "replay-prepare downloads, streams, restores and prepares dispatch_replay; replay r16 resets from it and runs loadgen run -source replay at rate 1 over 0-39m with codepaths beside the outage"

echo '400000 100000' >"$fake/cpu.max"
run_cluster db-size --namespace "$ns" 4 15Gi
((RC == 0)) || fail "db-size exited $RC"
[ "$(jq -r .postgres.tier "$run_dir/state.json")" = db-custom-4-15360 ] || fail "db-size did not record db-custom-4-15360"
grep -q 'max_connections=500' "$fake/applied.yaml" || fail "db-size did not apply db-custom-4-15360's max_connections"
echo '1600000 100000' >"$fake/cpu.max"
run_cluster db-size --namespace "$ns" 4 15Gi
((RC != 0)) || fail "db-size accepted a cpu.max that is not the new limit"
grep -q "cpu.max reads '1600000 100000', not '400000 100000'" "$tmp/out" || fail "db-size's cpu.max refusal does not name both values"

# The copy's Postgres runs with JIT off, as Cloud SQL does (manifests/postgres.yaml cites the page
# and INFRA-1950's measurement): every render of postgres.yaml applied so far, up's and db-size's,
# passes the Postgres container -c jit=off among its args.
pg_renders=$(grep -c '^# postgres\.yaml:' "$fake/applied.yaml" || true)
jit_renders=$(awk '/^# [a-z.]+\.yaml(\.tmpl)?:/ { pg = ($2 == "postgres.yaml:"); args = 0 }
  pg && /^ *args:$/ { args = 1; prev = ""; next }
  args && /^ *#/ { next }
  args && !/^ *- / { args = 0 }
  args { sub(/^ *- /, ""); if (prev == "-c" && $0 == "jit=off") n++; prev = $0 }
  END { print n + 0 }' "$fake/applied.yaml")
((pg_renders >= 2 && jit_renders == pg_renders)) ||
  fail "$jit_renders of the $pg_renders renders of postgres.yaml that up and db-size applied pass the Postgres container -c jit=off"
pass "every render of postgres.yaml that up and db-size apply passes the Postgres container -c jit=off, as Cloud SQL runs without JIT"

run_cluster collect --namespace "$ns" --upload-issue TEST-1
((RC == 0)) || fail "collect exited $RC"
part=$(find "$run_dir/upload" -name 'cluster-load-test-*-raw-steps.tar.zst.part00' | head -n1)
[ -n "$part" ] || fail "collect wrote no part of phase steps"
grep -q -- "artifact --issue TEST-1 --name ${part##*/} --path $part" "$fake/dispatch.log" || fail "collect did not upload ${part##*/}"
# The evidence stays on the pod: the steps tar leaves it out, and collect leaves it in place. (Each
# listing is read whole before grep -q, so its early exit cannot fail tar with SIGPIPE.)
grep -qx 'reads/stored-order.json' <<<"$(tar -tf "$part")" || fail "the steps tar lacks reads/stored-order.json: $(tar -tf "$part" | tr '\n' ' ')"
! tar -tf "$part" | grep stored-order-evidence >/dev/null || fail "the steps tar, which collect uploads, holds the stored-order evidence"
[ -f "$ev/$so_mismatch/doc_updates.csv.gz" ] || fail "collect did not leave the stored-order evidence in the step directory"
[ "$(logged_steps 'tables -tops=false')" = "smoke reads r16" ] ||
  fail "collect's TABLES.md lists the steps as '$(logged_steps 'tables -tops=false')', not in the order they ran (smoke reads r16)"
[ "$(logged_steps 'curves -out')" = "smoke reads" ] ||
  fail "collect's loadgen curves got the steps as '$(logged_steps 'curves -out')', not in the order they ran (smoke reads)"
grep -qx -- "curves -out $run_dir/curves $run_dir/steps/smoke $run_dir/steps/reads" "$fake/loadgen.log" ||
  fail "collect did not run loadgen curves -out <run>/curves over every step directory but the replay's"
[ -f "$run_dir/curves/CURVES.md" ] || fail "collect wrote no curves/CURVES.md"
for s in smoke reads; do
  grep -qx -- "codepaths -step $run_dir/steps/$s -out $run_dir/steps/$s" "$fake/loadgen.log" ||
    fail "collect ran no loadgen codepaths -step <dir> -out <dir> in step $s"
  [ -f "$run_dir/steps/$s/CODEPATHS.md" ] || fail "collect wrote no CODEPATHS.md in step $s"
done
[ "$(grep -c -- "^codepaths -step $run_dir/steps/r16 .* -residual-notes " "$fake/loadgen.log")" = 2 ] ||
  fail "collect did not run the replay step's loadgen codepaths beside the outage"
none6='none | none | none | none | none | none'
printf '%s\n' "| smoke | 2026-10-28T10:00:00Z | 0 | 2 | 2 | 0 | 0 | 0 | null | $none6 | true | none |" \
  "| reads | 2026-10-28T10:00:00Z | 1 | 3 | 1 | 1 | 1 | 0 | null | $none6 | true | none |" \
  "| r16 | 2026-10-28T10:00:00Z | 1 | null | null | null | null | null | null | $none6 | true | none |" >"$tmp/want-stored-order"
sed -n '/^| --- /,$p' "$run_dir/STORED-ORDER.md" | tail -n +2 | diff -u "$tmp/want-stored-order" - >&2 ||
  fail "STORED-ORDER.md does not hold one row per step, in the order they ran, with their counts, exit, the typed call's counts and renderer_matches"
grep -qF "The checker was built for dispatch commit $commit_ok from that commit's own tree (no overlay). renderer_matches: true. Binary sha256 $(jq -r .stored_order.sha256 "$run_dir/state.json")." "$run_dir/STORED-ORDER.md" ||
  fail "STORED-ORDER.md does not name the commit the checker was built from, its overlay, renderer_matches and sha256: $(cat "$run_dir/STORED-ORDER.md")"
! grep -qF -- "$pg_password" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md holds the Postgres password"
results=$(find "$run_dir/upload" -name 'cluster-load-test-*-raw-results.tar.zst.part00' | head -n1)
[ -n "$results" ] || fail "collect wrote no part of phase results"
for f in curves/CURVES.md curves/refine.txt TABLES.md STORED-ORDER.md steps/smoke/CODEPATHS.md steps/reads/CODEPATHS.md steps/r16/CODEPATHS.md; do
  grep -qx -- "$f" <<<"$(tar -tf "$results")" || fail "the results tar lacks $f: $(tar -tf "$results" | tr '\n' ' ')"
done
grep -q -- "artifact --issue TEST-1 --name ${results##*/} --path $results" "$fake/dispatch.log" || fail "collect did not upload ${results##*/}"
! grep -q 'curves command' "$tmp/out" || fail "collect still says loadgen has no curves command"

: >"$fake/dispatch.log"
FAKE_LOADGEN_FAIL=curves run_cluster collect --namespace "$ns" --upload-issue TEST-1
((RC == 1)) || fail "collect with a failing loadgen curves exited $RC, not 1"
grep -q 'loadgen curves over the step directories failed' "$tmp/out" || fail "collect did not report the failed loadgen curves"
[ "$(grep -c '^codepaths ' "$fake/loadgen.log")" = 7 ] || fail "collect did not go on to loadgen codepaths after curves failed"
grep -q -- "--name ${results##*/}" "$fake/dispatch.log" || fail "collect did not go on to pack and upload the results after curves failed"
pass "collect runs tables, curves and codepaths over the steps in the order they ran, writes STORED-ORDER.md in that order, and uploads the results; a loadgen failure is reported, the rest runs, and it exits 1"

run_cluster status --namespace "$ns"
((RC == 0)) || fail "status exited $RC"
grep -q "lock: run $run" "$tmp/out" || fail "status does not show the lock"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC"
[ ! -f "$fake/lock.json" ] || fail "down left the lock"
grep -q "kubectl -n $ns get pods,services,deployments,statefulsets,replicasets,jobs,persistentvolumeclaims,configmaps,secrets -l dispatch-loadtest/run=$run" "$tmp/out" ||
  fail "down did not print the listing of what is left"
for d in heartbeat sampler; do
  [ ! -f "$run_dir/$d.pid" ] || fail "down left the $d daemon's pidfile"
done
pass "up, seed, step, step --reads-only, replay-prepare, replay, db-size, collect, status and down run through, each step and replay with its stored-order check"
}

part_all_quick() {

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-all
run_cluster all "${up_args[@]}" --dispatch-commit "$commit_ok" --profile quick --manifest "$fake/replay-null.json"
((RC == 0)) || fail "all exited $RC"
for line in 'skipped phase refinement: profile quick runs no refinement steps' 'skipped phase replay-prepare' 'skipped phase replay r16' 'skipped phase replay r4'; do
  grep -q "$line" "$tmp/out" || fail "all did not print '$line'"
done
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
for s in 1x 2x 3x 5x 7x 10x 10x-reads 10x-hour 1x-db4; do
  [ -f "$run_dir/steps/$s/summary.json" ] || fail "all ran no step $s"
done
for s in 1x 2x 3x 5x 7x 10x 10x-reads 10x-hour 1x-db4; do
  jq -e --arg c "$commit_ok" '.exit == 0 and .built_from == $c and .dispatch_commit == $c and .overlay_source == null and .renderer_matches == true' \
    "$run_dir/steps/$s/stored-order.json" >/dev/null || fail "all's step $s has no clean stored-order.json from the dispatch commit's checker"
done
[ "$(grep -c '| true | none |$' "$run_dir/STORED-ORDER.md")" = 9 ] || fail "STORED-ORDER.md of all does not hold 9 rows whose renderer matches"
grep -q '^step-10x-hour .*-duration 5m ' "$fake/runner-starts" || fail "quick's hour is not 5 min"
grep -q '^step-1x-db4 .*-duration 2m ' "$fake/runner-starts" || fail "quick's steps are not 2 min"
[ ! -e "$run_dir/phases/refinement" ] || fail "all --profile quick ran a refinement step"
[ "$(grep -c '^curves -out ' "$fake/loadgen.log")" = 1 ] || fail "all --profile quick ran loadgen curves outside collect"
[ "$(logged_steps 'tables -tops=false')" = "1x 2x 3x 5x 7x 10x 10x-reads 10x-hour 1x-db4" ] ||
  fail "all's TABLES.md lists the steps as '$(logged_steps 'tables -tops=false')', not in the order they ran"
[ -f "$run_dir/steps/1x/CODEPATHS.md" ] || fail "all's collect wrote no CODEPATHS.md"
[ ! -f "$fake/lock.json" ] || fail "all left the lock"
! grep -q '^replay-' "$fake/runner-starts" || fail "all ran a replay on a manifest whose seed is null"
pass "all runs up, seed, the series, soak, db-size, 1x-db4, collect and down, the stored-order check on each step, one line per skipped phase"
}

part_all_seeded() {

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-replay
FAKE_QUIET=1 run_cluster all "${up_args[@]}" --dispatch-commit "$commit_old" --stored-order-source "$commit_so" --profile quick --manifest "$seeded" --upload-issue TEST-1
((RC == 0)) || fail "all with a seeded manifest exited $RC"
! grep -q 'skipped phase replay' "$tmp/out" || fail "all skipped a replay phase with a seeded manifest: $(grep 'skipped phase replay' "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
for r in r16 r4; do
  start=$(grep "^replay-$r " "$fake/runner-starts") || fail "all ran no replay $r"
  for want in "-source replay " "-replay-rate 1 " "-replay-from 0 " "-replay-to 5m "; do
    [[ $start == *"$want"* ]] || fail "all --profile quick's replay $r lacks '$want': $start"
  done
  for f in pg-stats-before.json pg-stats-after.json last-reset.json; do
    [ -f "$run_dir/steps/$r/$f" ] || fail "replay $r's step directory has no $f"
  done
done
hour=$(line_of ' sh step-10x-hour ') r16=$(line_of ' sh replay-r16 ') resize=$(line_of 'rollout status statefulset/postgres' last)
db4=$(line_of ' sh step-1x-db4 ') r4=$(line_of ' sh replay-r4 ')
((hour < r16 && r16 < resize && resize < db4 && db4 < r4)) ||
  fail "all's order is not 10x-hour, replay r16, db-size, 1x-db4, replay r4 (kubectl.log lines $hour, $r16, $resize, $db4, $r4)"
[ "$(tr '\n' ' ' <"$run_dir/phases/replay")" = "r16 r4 " ] || fail "the phase replay holds '$(cat "$run_dir/phases/replay")', not r16 and r4"
part=$(find "$run_dir/upload" -name 'cluster-load-test-*-raw-replay.tar.zst.part00' | head -n1)
{ [ -n "$part" ] && grep -q -- "--name ${part##*/} --path $part" "$fake/dispatch.log"; } || fail "all did not pack and upload the phase replay"
grep -q '^\./r4/\|^r4/' <<<"$(tar -tf "$part")" || fail "the phase replay's tar lacks r4: $(tar -tf "$part" | head -n5)"
[ -f "$run_dir/steps/1x/pg-stats-after.json" ] || fail "all's step 1x has no pg-stats-after.json"
! grep -q -- "^curves -out .*/steps/r16" "$fake/loadgen.log" || fail "all's loadgen curves took a replay step"
# all --stored-order-source: every step and replay runs the overlaid checker while Dispatch runs,
# before the next scale-down of Dispatch (a reset, replay-prepare or db-size).
for s in 1x 2x 3x 5x 7x 10x 10x-reads 10x-hour r16 1x-db4 r4; do
  jq -e --arg d "$commit_old" --arg s "$commit_so" '.exit == 0 and .documents == 2 and .evidence == [] and .built_from == $d and .overlay_source == $s and .renderer_matches' \
    "$run_dir/steps/$s/stored-order.json" >/dev/null || fail "all's step $s has no clean stored-order.json of the overlaid checker"
done
! grep -qF -- '\copy' "$fake/kubectl.log" || fail "all's clean stored-order runs exported evidence"
[ -z "$(find "$run_dir/steps" -name stored-order-evidence)" ] || fail "all's clean stored-order runs wrote stored-order-evidence/"
[ "$(awk '/ scale deployment dispatch --replicas / { up = $NF } /envoy-dispatch stored-order/ { n++; if (up != 1) bad++ } END { print n + 0, bad + 0 }' "$fake/kubectl.log")" = "11 0" ] ||
  fail "all did not run the stored-order check once per step and replay, each while Dispatch was scaled up"
[ "$(logged_steps 'tables -tops=false')" = "1x 2x 3x 5x 7x 10x 10x-reads 10x-hour r16 1x-db4 r4" ] ||
  fail "all's TABLES.md lists the steps as '$(logged_steps 'tables -tops=false')', not in the order they ran"
pass "all with a seeded manifest runs replay-prepare and replay r16 after soak, replay r4 after db-size and 1x-db4, each over 0-5m under quick, and packs the phase replay"
}

part_all_full() {

reset_fake
echo '400000 100000' >"$fake/cpu.max"
printf '8.5\n' >"$fake/refine.1"
export LOADTEST_CLUSTER_ROOT=$tmp/root-full
FAKE_QUIET=1 run_cluster all "${up_args[@]}" --dispatch-commit "$commit_ok" --profile full --manifest "$seeded"
((RC == 0)) || fail "all --profile full exited $RC"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
[ "$(cat "$run_dir/phases/refinement" 2>/dev/null)" = 8.5x ] ||
  fail "the refinement ran '$(cat "$run_dir/phases/refinement" 2>/dev/null)', not exactly the one step 8.5x"
[ "$(grep -c '^step-' "$fake/runner-starts")" = 10 ] ||
  fail "all --profile full ran $(grep -c '^step-' "$fake/runner-starts") steps, not the nine of the plan and one refinement step"
start=$(grep '^step-8.5x ' "$fake/runner-starts") || fail "the refinement started no loadgen run for 8.5x"
[[ $start == *"-events 34 "* && $start == *"-requests 510 "* && $start == *"-duration 10m "* ]] ||
  fail "step 8.5x is not 34 events/s and 510 requests/s for 10 min: $start"
[ "$(grep -c '^curves -out ' "$fake/loadgen.log")" = 3 ] ||
  fail "loadgen curves ran $(grep -c '^curves -out ' "$fake/loadgen.log") times, not twice in the refinement and once in collect"
grep -q 'refinement done: refine.txt is empty; refinement steps run: 1;' "$tmp/out" || fail "all did not say the refinement is done"
[ "$(logged_steps 'tables -tops=false')" = "1x 2x 3x 5x 7x 10x 10x-reads 8.5x 10x-hour r16 1x-db4 r4" ] ||
  fail "all --profile full's TABLES.md lists the steps as '$(logged_steps 'tables -tops=false')', not in the order they ran"
grep -q '^step-10x-hour .*-duration 60m ' "$fake/runner-starts" || fail "full's hour is not 60 min"
for r in r16 r4; do
  grep -q "^replay-$r .*-replay-from 0 -replay-to 39m " "$fake/runner-starts" || fail "all --profile full's replay $r is not over 0-39m"
done
[ -n "$(find "$run_dir/upload" -name 'cluster-load-test-*-raw-refinement.tar.zst.part00')" ] || fail "all packed no phase refinement"
[ ! -f "$fake/lock.json" ] || fail "all --profile full left the lock"
pass "all --profile full runs one refinement step per refine.txt factor, then curves again, until refine.txt is empty, and each replay over 0-39m"
}

part_typing() {

# ---- (c) browser typing ----------------------------------------------------------------------------

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-typing
write_typing_bundle "$fake/bundle-fixture" "$fake/replay-ids"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC == 0)) || fail "up --browsertype-commit exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
assert_dispatch_checker "the typing run's state.json"
jq -e --arg c "$commit_bt" --arg s "$(sha256sum <"$run_dir/browsertype" | cut -d' ' -f1)" '.browsertype == {commit: $c, sha256: $s}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the browsertype commit and binary's sha256: $(jq -c .browsertype "$run_dir/state.json")"
grep -qx -- "-C $(cd -- "$here/../../../.." && pwd) archive $commit_bt packages/envoy" "$fake/git.log" ||
  fail "up did not git archive packages/envoy of $commit_bt: $(cat "$fake/git.log")"
# Built in up's scratch directory before the lock, then moved to $run_dir/browsertype.
grep -qxE -- "GOWORK=off CGO_ENABLED=0 go build -buildvcs=false -o $LOADTEST_CLUSTER_ROOT/\.checker\.[^/]+/browsertype \./loadtest/browsertype" "$fake/go-browsertype.log" ||
  fail "up did not build a static browsertype with build_at_commit before the lock: $(cat "$fake/go-browsertype.log" 2>/dev/null)"
[ -x "$run_dir/browsertype" ] || fail "up did not move browsertype into $run_dir"
{ [ -s "$fake/go-dispatch.log" ] && [ -x "$run_dir/envoy-dispatch" ]; } || fail "up --browsertype-commit did not build the stored-order checker too"
[ -z "$(find "$run_dir" -maxdepth 1 -name '.build-src.*')" ] || fail "up left a build's scratch source in the run directory"
[ "$(grep -c -- "^-n $ns cp $run_dir/browsertype $runner_pod:/work/browsertype " "$fake/kubectl.log")" = 1 ] || fail "up did not copy browsertype into the runner"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
# Five issues, out of key order; the step's sessions (400) cover them all.
jq -n '{projects: ["LGA"], issues: [3, 1, 5, 2, 4 | {key: "LGA-\(.)", project: "LGA", artifact_id: "20000000-0000-4000-8000-00000000000\(.)"}]}' >"$run_dir/seed.json"
for c in "--typing-rate 0|--typing-rate '0' is not a number" "--typing-peers x|--typing-peers 'x' is not a whole number" \
  "--typing-docs 0|--typing-docs '0' is not a whole number"; do
  read -ra words <<<"${c%%|*}"
  run_cluster step --namespace "$ns" bad 1 --typing "${words[@]}"
  { ((RC != 0)) && grep -qF -- "${c#*|}" "$tmp/out"; } || fail "step accepted --typing ${c%%|*}"
  [ ! -e "$run_dir/steps/bad" ] || fail "step --typing ${c%%|*} made its step directory"
done

# The step's documents: the 3 that loadgen plan-docs, over the step's own flags, says its
# in-window edits and uploads plan the most versions for (the fake plan-docs reads
# FAKE_PLAN_VERSIONS in the seed's order: LGA-3 40, LGA-1 12, LGA-5 7, LGA-2 30, LGA-4 60).
FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing 10 --duration 1m --typing --typing-docs 3 --typing-peers 3 --typing-rate 2.5
((RC == 0)) || fail "step --typing exited $RC"
tdir=$run_dir/steps/10x-typing
want_docs=$(printf '20000000-0000-4000-8000-00000000000%s\n' 4 3 2)
grep -qxF -- "plan-docs -json -seed $run_dir/seed.json -sessions 400 -top 3 -events 40 -warmup 30s -duration 1m -rng-seed 1" "$fake/loadgen.log" ||
  fail "the step did not choose its typing documents with loadgen plan-docs over its own flags: $(grep '^plan-docs' "$fake/loadgen.log")"
[ "$(cat "$fake/runner/work/typing/10x-typing.docs")" = "$want_docs" ] ||
  fail "the step's typing documents are not the 3 plan-docs plans the most versions for: $(cat "$fake/runner/work/typing/10x-typing.docs" 2>/dev/null)"
! grep -q 'WARNING: step 10x-typing:' "$tmp/out" ||
  fail "a step whose 3rd typed document has 30 planned versions warned: $(grep 'WARNING: step 10x-typing:' "$tmp/out")"
grep -qxF -- "typing-10x-typing /work/browsertype -url http://dispatch.$ns.svc:8766 -identity-header X-Dispatch-User -person browsertype -artifacts-file /work/typing/10x-typing.docs -peers 3 -rate 2.5 -duration 8810s -seed 1 -protect Revision token" \
  "$fake/runner-starts" || fail "browsertype did not start with the step's flags: $(grep '^typing-' "$fake/runner-starts")"
# Its peers are people, not the copy's agent: the start line names -person and neither of the
# agent token's flags.
bt_start=$(grep -F 'typing-10x-typing /work/browsertype ' "$fake/runner-starts")
{ [[ $bt_start != *-token-file* ]] && [[ $bt_start != *-session* ]]; } ||
  fail "browsertype still starts with the agent token's flags: $bt_start"
[[ $bt_start == *" -person browsertype "* ]] || fail "browsertype's start line names no -person: $bt_start"
# No call of the typing path writes a credential of the copy into the runner.
# shellcheck disable=SC2016 # the runner script an older cluster.sh wrote the token with
! grep -qF 'cat >"$1/token"' "$fake/kubectl.log" ||
  fail "a kubectl call of the typing path wrote a token into the runner: $(grep -F 'cat >"$1/token"' "$fake/kubectl.log" | tail -n1)"
[ ! -e "$fake/runner/work/typing/token" ] ||
  fail "the typing path left a token in the runner: $(cat "$fake/runner/work/typing/token")"
# (browsertype's calls are those naming it, its job or its runner directory.) The step's own
# loadgen run reads the copy's credentials from the runner, which shows the record below can hold
# a job's; browser typing reads none (runner_start without -c).
grep -E 'browsertype|/work/typing|sh typing-' "$fake/kubectl.log" >"$tmp/typing-calls" || fail "kubectl.log holds no browsertype call"
! grep -qF -- "$dispatch_token" "$tmp/typing-calls" || fail "a browsertype kubectl call carries the agent token on its command line"
job_credentials step-10x-typing
! grep -q '^typing-' "$fake/runner-credentials" ||
  fail "a browsertype job was given the copy's credentials: $(grep '^typing-' "$fake/runner-credentials")"
! grep -rqF -- "$dispatch_token" "$tdir" || fail "a file under the step directory holds the agent token: $(grep -rlF -- "$dispatch_token" "$tdir")"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "step --typing printed the agent token"
# The order in kubectl.log: the document list copied in, browsertype's start, loadgen's start
# (its warm-up, then its window), the two stored-order commands, then browsertype's SIGTERM.
docs_at=$(line_of "$runner_pod:/work/typing/10x-typing.docs") bt_at=$(line_of 'sh typing-10x-typing /work/browsertype ') lg_at=$(line_of ' sh step-10x-typing ')
so_at=$(line_of '/work/envoy-dispatch stored-order' last) kill_at=$(line_of 'kill -TERM' last)
grep -n -- 'kill -TERM' "$fake/kubectl.log" | tail -n1 | grep -qF 'sh typing-10x-typing' || fail "the SIGTERM did not go to typing-10x-typing"
((docs_at < bt_at && bt_at < lg_at && lg_at < so_at && so_at < kill_at)) ||
  fail "the order is not the document list, browsertype, loadgen, stored-order, SIGTERM (kubectl.log lines $docs_at, $bt_at, $lg_at, $so_at, $kill_at)"
# The typed documents first, one --artifact each, then the run over every document, both since the
# window start and both within the 7200 s bound.
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log")
[ "${#so_calls[@]}" = 2 ] ||
  fail "a typing step ran ${#so_calls[@]} stored-order commands, not the typed documents' and then every document's: $(printf '%s\n' "${so_calls[@]}")"
mapfile -t want_docs_a <<<"$want_docs"
typed_args=$(printf -- ' --artifact %s' "${want_docs_a[@]}")
[[ ${so_calls[0]} == *" sh 7200 2026-10-28T10:00:00Z$typed_args" ]] ||
  fail "the first stored-order call is not the typed documents' within the bound: ${so_calls[0]}"
{ [[ ${so_calls[1]} =~ \ sh\ ([0-9]+)\ 2026-10-28T10:00:00Z$ ]] && ((BASH_REMATCH[1] > 0 && BASH_REMATCH[1] <= 7200)); } ||
  fail "the second stored-order call is not the run over every document within what is left of the bound: ${so_calls[1]}"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$tdir/stored-order-typed.txt" ||
  fail "stored-order-typed.txt does not hold the typed call's output: $(cat "$tdir/stored-order-typed.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null}' \
  "$tdir/stored-order-typed.json" >/dev/null || fail "the typed call's stored-order-typed.json is wrong: $(cat "$tdir/stored-order-typed.json" 2>/dev/null)"
grep -qF 'step 10x-typing: stored-order over the 3 typed documents (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2' "$tmp/out" ||
  fail "the typed stored-order call printed no line of its own"
grep -qx 'artifact=a peer=1 sent=38 skipped=0 errors=0 error=""' "$tdir/browsertype.txt" || fail "browsertype.txt does not hold browsertype's output"
jq -e --arg c "$commit_bt" --argjson d "$(jq -Rn '[inputs]' <<<"$want_docs")" \
  --argjson p "$(jq -nc --args '{($ARGS.positional[0]): 60, ($ARGS.positional[1]): 40, ($ARGS.positional[2]): 30}' "${want_docs_a[@]}")" \
  '. == {commit: $c, docs: $d, planned_versions: $p, peers: 3, rate: 2.5, exit: 0, sent: 78, skipped: 1, errors: 0}' "$tdir/browsertype.json" >/dev/null ||
  fail "browsertype.json is wrong: $(cat "$tdir/browsertype.json")"
grep -qF 'step 10x-typing: browsertype exit 0: sent=78 skipped=1 errors=0' "$tmp/out" || fail "step --typing did not print browsertype's sums"
[ ! -f "$tdir/step-failed.json" ] || fail "a typing step was marked failed: $(cat "$tdir/step-failed.json")"

# --typing-docs 20 over a seed of 5 documents: one warning line, since the 20th has no planned
# version and INFRA-707's acceptance 2 needs 10 of every typed document.
FAKE_TYPING_RC=1 FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing-err 10 --duration 1m --typing
((RC == 0)) || fail "step --typing with a peer error exited $RC"
grep -qF 'WARNING: step 10x-typing-err: typed document number 20 has 0 planned versions, under the 10 versions INFRA-707'"'"'s acceptance 2 needs of every typed document (loadgen plan-docs named 5 documents of --typing-docs 20); the step runs on' "$tmp/out" ||
  fail "a step whose 20th typed document has no planned version did not warn: $(grep WARNING "$tmp/out")"
grep -q '^typing-10x-typing-err .* -peers 2 -rate 5 ' "$fake/runner-starts" || fail "step --typing's defaults are not 2 peers at 5 keystrokes/s"
jq -e '.exit == 1 and .errors == 1 and .sent == 78 and (.docs | length) == 5 and (.planned_versions | length) == 5
  and .planned_versions["20000000-0000-4000-8000-000000000005"] == 7' "$run_dir/steps/10x-typing-err/browsertype.json" >/dev/null ||
  fail "browsertype.json with a peer error is wrong: $(cat "$run_dir/steps/10x-typing-err/browsertype.json")"

FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare for the typing replay exited $RC"
run_cluster replay --namespace "$ns" r16-typing --to 5m --typing --typing-docs 2
((RC == 0)) || fail "replay --typing exited $RC"
grep -qF -- "-d dispatch -v ON_ERROR_STOP=1 -At -c select logged_id, local_id from public.loadtest_replay_ids where kind = 'artifact'" "$fake/kubectl.log" ||
  fail "replay --typing did not read public.loadtest_replay_ids from database dispatch"
jq -e --arg a "$typing_l1" --arg b "$typing_l2" '.docs == [$a, $b] and .exit == 0 and .planned_versions == null' "$run_dir/steps/r16-typing/browsertype.json" >/dev/null ||
  fail "replay --typing did not type into the 2 documents the window writes most, with no planned versions: $(cat "$run_dir/steps/r16-typing/browsertype.json")"
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log" | tail -n2)
[[ ${so_calls[0]} == *" --artifact $typing_l1 --artifact $typing_l2" && ${so_calls[1]} != *--artifact* ]] ||
  fail "replay --typing did not run the typed documents' stored-order call first: $(printf '%s\n' "${so_calls[@]}")"
bt_at=$(line_of 'sh typing-r16-typing /work/browsertype ') lg_at=$(line_of ' sh replay-r16-typing ') kill_at=$(line_of 'kill -TERM' last)
so_at=$(line_of '/work/envoy-dispatch stored-order' last)
((bt_at < lg_at && lg_at < so_at && so_at < kill_at)) || fail "replay --typing's order is not browsertype, loadgen, stored-order, SIGTERM"

run_cluster step --namespace "$ns" plain 1 --duration 1m
((RC == 0)) || fail "step plain exited $RC"
{ [ ! -e "$run_dir/steps/plain/browsertype.json" ] && ! grep -q '^typing-plain ' "$fake/runner-starts"; } || fail "a step without --typing ran browsertype"
run_cluster collect --namespace "$ns"
((RC == 0)) || fail "collect of the typing run exited $RC"
grep -qF "built from commit $commit_bt" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md does not name the browsertype commit"
sed -n '/^| --- /,$p' "$run_dir/STORED-ORDER.md" | tail -n +2 | awk -F' [|] ' '{ print $1 " " $(NF - 6) " " $NF }' >"$tmp/typing-column"
printf '%s\n' '| 10x-typing 2 78 |' '| 10x-typing-err 2 78 |' '| r16-typing 2 78 |' '| plain none none |' | diff -u - "$tmp/typing-column" >&2 ||
  fail "STORED-ORDER.md's typed documents and typing columns are not each step's typed count and sent updates, or none"
[ "$(logged_steps 'curves -out')" = plain ] || fail "collect's curves took a typing step: '$(logged_steps 'curves -out')'"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the typing run exited $RC"
pass "up --browsertype-commit builds browsertype; step and replay --typing start it before loadgen as people (-identity-header, -person, no token anywhere), type into the documents their own writes plan the most versions for, stop it after the stored-order commands, and record browsertype.txt and browsertype.json; a peer error is no step failure; collect's STORED-ORDER.md has the typed and typing columns and its curves leave typing steps out"
}

part_open_docs() {

# ---- (jj) the open-documents drive -------------------------------------------------------------------

local mix rows run job dispatch_token mark odir sdir rdir create_line delete_line create_at delete_at
local reset_at start_at hold_at lg_at rc_at term_at copy_at so_at start want words c writes curves s part
local step_pid sampler_pid repair_line pod_del_line rollout_line leftovers move_sql check_line move_line start_line
mix=$here/../open-docs-2026-11-30.json
rows=$(jq '.rows | length' "$mix")
# The drive's waits poll every 10 s (1 s after SIGTERM); the fake sleep makes each poll's nap fast.
export FAKE_FAST_SLEEP="1 10"
# dispatch_memory_in FILE: the envoy-dispatch container's memory request and limit, in that order,
# in the last render of manifests/dispatch.yaml that FILE holds.
dispatch_memory_in() {
  awk '/^        - name: / { on = ($3 == "envoy-dispatch"); if (on) mem = "" }
    on && $1 == "memory:" { mem = mem (mem == "" ? "" : " ") $2 } END { print mem }' "$1"
}
# job_doc: the last Job (manifests/drive.yaml) the fake kubectl created.
job_doc() { awk '/^# drive\.yaml:/ { doc = ""; on = 1 } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml"; }
# job_at WHAT FIELD: the kubectl.log line (FIELD 2) or the epoch second (FIELD 3) of the drive's
# Job's last create or delete (drive-job.log).
job_at() { awk -v w="$1" -v f="$2" '$1 == w { v = $f } END { print v }' "$fake/drive-job.log" 2>/dev/null; }
# od_line MARK PATTERN [first|last]: the line number in kubectl.log of PATTERN's first (or last)
# match after line MARK.
od_line() {
  local n
  n=$(awk -v m="$1" -v p="$2" -v w="${3:-first}" 'NR > m && index($0, p) { n = NR; if (w == "first") exit } END { if (n) print n }' "$fake/kubectl.log")
  [ -n "$n" ] || fail "kubectl.log has no '$2' after line $1"
  printf '%s\n' "$n"
}
# no_drive_secrets: the drive's pod holds no token directory any more.
# shellcheck disable=SC2329 # wait_for calls it by name
no_drive_secrets() { ! compgen -G "$fake/drive/work/secrets/drive.*" >/dev/null; }
# drive_sampled_in_job DIR FROM TO: every line of DIR/drive-cgroup.jsonl is the role drive's,
# sampled at or after FROM and at or before TO (epoch seconds: its Job's create and delete), and
# one of them is a good sample of its container with memory.max 8Gi.
drive_sampled_in_job() {
  jq -se --argjson from "${2%.*}" --argjson to "$((${3%.*} + 1))" '
    all(.[]; .role == "drive" and ((.at | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) as $t | $t >= $from and $t <= $to))
    and any(.[]; .error == "" and .pod == "drive-x7k2p" and .container == "drive" and .memory_max == "8589934592")' "$1/drive-cgroup.jsonl" >/dev/null
}

# The sampler reads each container's memory.max: the fake container's block holds it and
# parse_samples writes it as memory_max; a hand block whose memory.max reads max (cgroup v2's word
# for no limit: "The default is 'max'") gives "max", and one whose text is neither digits nor max
# an error line; SAMPLE_SCRIPT itself, run once over a cgroup directory of this test's, reads it,
# and over one without memory.max writes an error line whose memory_max is "". Then the quiet
# check reads lines that hold memory_max, as the sampler now writes every line.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  CLUSTER_ROOT=$tmp/root-od-sampler
  set_run lt-20261202t120000-abcd
  mkdir -p "$RUN_DIR/tmp"
  write_pods 0
  out=$RUN_DIR/cgroup.jsonl
  FAKE_SAMPLE=1 sample_role_once dispatch "$out"
  head -n1 "$out" | jq -e '.role == "dispatch" and .container == "envoy-dispatch" and .memory_max == "34359738368"
    and .memory_current == 1048576 and .error == ""' >/dev/null ||
    fail "the sampler's line holds no memory_max of the container's memory.max: $(head -n1 "$out")"
  : >"$out"
  printf 'usage_usec 1\nthrottled_usec 0\ncpu_max max 100000\nmemory_current 2\ninactive_file 0\nmemory_max max\nend\n' |
    parse_samples dispatch dispatch-pod-a envoy-dispatch "$out"
  jq -e '.memory_max == "max" and .usage_usec == 1 and .error == ""' "$out" >/dev/null ||
    fail "a block whose memory.max reads max did not give memory_max \"max\": $(cat "$out")"
  : >"$out"
  printf 'usage_usec 1\nthrottled_usec 0\ncpu_max max 100000\nmemory_current 2\ninactive_file 0\nmemory_max 12abc\nend\n' |
    parse_samples dispatch dispatch-pod-a envoy-dispatch "$out"
  jq -e '.memory_max == "" and .usage_usec == null and (.error | contains("memory.max=12abc"))' "$out" >/dev/null ||
    fail "a block whose memory.max is neither digits nor max is not an error line: $(cat "$out")"
  cg=$tmp/od-cgroup
  mkdir -p "$cg"
  printf 'usage_usec 5000\nuser_usec 3000\nthrottled_usec 7\n' >"$cg/cpu.stat"
  echo '400000 100000' >"$cg/cpu.max"
  echo 4096 >"$cg/memory.current"
  printf 'anon 1\ninactive_file 1024\n' >"$cg/memory.stat"
  echo 8589934592 >"$cg/memory.max"
  once=${SAMPLE_SCRIPT//\/sys\/fs\/cgroup/$cg}
  once=${once/sleep 5/break}
  : >"$out"
  sh -c "$once" 2>/dev/null | parse_samples drive drive-x7k2p drive "$out"
  jq -e '.memory_max == "8589934592" and .usage_usec == 5000 and .throttled_usec == 7 and .memory_current == 4096
    and .inactive_file == 1024 and .cpu_max == "400000 100000" and .error == ""' "$out" >/dev/null ||
    fail "SAMPLE_SCRIPT did not read memory.max into memory_max: $(cat "$out")"
  rm -f -- "$cg/memory.max"
  : >"$out"
  sh -c "$once" 2>/dev/null | parse_samples drive drive-x7k2p drive "$out"
  jq -e '.memory_max == "" and .usage_usec == null and .memory_current == null and (.error | contains("memory.max is not readable"))' "$out" >/dev/null ||
    fail "an unreadable memory.max did not give an error line whose memory_max is \"\": $(cat "$out")"
  pass "the sampler's line holds memory_max, the text of memory.max: digits, or max for a block that reads max; a memory.max of another text, and one that is not readable, give an error line with memory_max \"\""
  # One block of SAMPLE_SCRIPT's output from the copy's envoy-dispatch container, captured once
  # (testdata/opendocs/README.md), from a copy whose Dispatch has a 32Gi limit: parse_samples
  # writes one good line of the block's numbers.
  : >"$out"
  parse_samples dispatch dispatch-pod-a envoy-dispatch "$out" <"$here/../testdata/opendocs/cgroup-sample.txt"
  [ "$(wc -l <"$out")" -eq 1 ] && grep -qF '"memory_max":"34359738368"' "$out" &&
    jq -e '.role == "dispatch" and .pod == "dispatch-pod-a" and .container == "envoy-dispatch" and .usage_usec == 282813847
      and .throttled_usec == 3428 and .cpu_max == "1600000 100000" and .memory_current == 5003374592
      and .inactive_file == 4096 and .memory_max == "34359738368" and .error == ""' "$out" >/dev/null ||
    fail "the sampler did not parse the copy's captured block into one good line of its numbers: $(cat "$out")"
  pass "the sampler parses the copy's captured block"
  for at in 2099-01-01T00:00:00.000000Z 2099-01-01T00:00:40.000000Z; do
    printf '{"at":"%s","role":"dispatch","pod":"dispatch-5d9c","container":"envoy-dispatch","usage_usec":5000000,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1048576,"inactive_file":0,"memory_max":"34359738368","error":""}\n' "$at"
  done >"$out"
  (wait_dispatch_quiet) >"$tmp/od-quiet.out" 2>&1 || fail "wait_dispatch_quiet did not end on two idle lines that hold memory_max: $(cat "$tmp/od-quiet.out")"
  grep -qF 'Dispatch is quiet: 0 cores over 30 s' "$tmp/od-quiet.out" || fail "wait_dispatch_quiet did not read the idle lines: $(cat "$tmp/od-quiet.out")"
)
pass "wait_dispatch_quiet reads Dispatch's cores from sampler lines that hold memory_max"

# up --dispatch-memory: refused, naming the flag and the value, before anything is created or
# built, for a value that is not a whole number of Gi from 1 to 96.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-open-docs
for bad in 0Gi 97Gi 21G; do
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-memory "$bad"
  ((RC != 0)) || fail "up accepted --dispatch-memory $bad"
  grep -qF "up: --dispatch-memory '$bad' is not a whole number of Gi from 1 to 96" "$tmp/out" ||
    fail "up's refusal of --dispatch-memory $bad does not name the flag and the value: $(cat "$tmp/out")"
  checker_refused "--dispatch-memory $bad"
done
pass "up refuses --dispatch-memory 0Gi, 97Gi and 21G, naming the flag and the value, before any kubectl call creates anything"

# up --dispatch-memory 21Gi, under a session (the drive's Job carries it below): Dispatch's
# request and limit, and state.json's dispatch_memory.
OMP_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-memory 21Gi
((RC == 0)) || fail "up --dispatch-memory 21Gi exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[ "$(jq -r .dispatch_memory "$run_dir/state.json")" = 21Gi ] ||
  fail "state.json does not keep --dispatch-memory 21Gi: $(jq -c .dispatch_memory "$run_dir/state.json")"
[ "$(dispatch_memory_in "$fake/applied.yaml")" = "21Gi 21Gi" ] ||
  fail "up --dispatch-memory 21Gi did not render 21Gi as Dispatch's memory request and limit: $(dispatch_memory_in "$fake/applied.yaml")"
pass "up --dispatch-memory 21Gi renders 21Gi as Dispatch's memory request and limit, and state.json keeps it"

: >"$fake/applied.yaml"
run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "redeploy exited $RC"
[ "$(dispatch_memory_in "$fake/applied.yaml")" = "21Gi 21Gi" ] ||
  fail "redeploy did not render state.json's 21Gi as Dispatch's memory request and limit: $(dispatch_memory_in "$fake/applied.yaml")"
pass "redeploy renders state.json's dispatch_memory 21Gi again"

# A state.json from before dispatch_memory renders today's 32Gi.
jq 'del(.dispatch_memory)' "$run_dir/state.json" >"$tmp/od-state.json"
cat -- "$tmp/od-state.json" >"$run_dir/state.json"
: >"$fake/applied.yaml"
run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "redeploy of a state.json with no dispatch_memory exited $RC"
[ "$(dispatch_memory_in "$fake/applied.yaml")" = "32Gi 32Gi" ] ||
  fail "a state.json with no dispatch_memory did not render 32Gi: $(dispatch_memory_in "$fake/applied.yaml")"
jq '.dispatch_memory = "21Gi"' "$run_dir/state.json" >"$tmp/od-state.json"
cat -- "$tmp/od-state.json" >"$run_dir/state.json"
pass "a state.json with no dispatch_memory renders Dispatch's memory request and limit as 32Gi"

# manifests/drive.yaml renders from the run's state.json and a deadline: a batch/v1 Job of the
# run's labels on itself and its pod, the runner's image, no retry, the deadline in
# activeDeadlineSeconds and in its container's sleep, 4 CPU / 8Gi request = limit, /work an
# emptyDir, no service account token and no service links; a deadline of another shape is refused.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  mapfile -t values < <(manifest_values)
  job=$(render_manifest "$here/manifests/drive.yaml" "${values[@]}" DRIVE_DEADLINE=5400) || fail "drive.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$job" || fail "drive.yaml keeps a placeholder once rendered: $job"
  for want in 'apiVersion: batch/v1' 'kind: Job' '  name: drive' "  namespace: $ns" '  backoffLimit: 0' '  activeDeadlineSeconds: 5400' \
    '      restartPolicy: Never' '      automountServiceAccountToken: false' '      enableServiceLinks: false' \
    "          image: $(state .images.runner)" '          command: [sleep, "5400"]' '              mountPath: /work' '          emptyDir:'; do
    grep -qxF -- "$want" <<<"$job" || fail "drive.yaml renders no line '$want': $job"
  done
  for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
    "theorem.dev/omp-session: \"$session_id\""; do
    [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "drive.yaml does not label both the Job and its pod with '$want': $job"
  done
  { [ "$(grep -cxF '              cpu: "4"' <<<"$job")" = 2 ] && [ "$(grep -cxF '              memory: 8Gi' <<<"$job")" = 2 ] &&
    [ "$(grep -cxF '              ephemeral-storage: 5Gi' <<<"$job")" = 2 ]; } ||
    fail "drive.yaml's container does not request and limit 4 CPU, 8Gi and 5Gi of ephemeral storage: $job"
  for bad in 0 9x; do
    refusal=$( (render_manifest "$here/manifests/drive.yaml" "${values[@]}" "DRIVE_DEADLINE=$bad") 2>&1) &&
      fail "drive.yaml rendered a deadline of '$bad'"
    [[ $refusal == *"DRIVE_DEADLINE value '$bad' is not a valid drive_deadline"* ]] ||
      fail "the refusal of a deadline of '$bad' does not name it: $refusal"
  done
)
pass "drive.yaml renders a batch/v1 Job of the run's labels on the Job and its pod, the runner's image, backoffLimit 0, the deadline as activeDeadlineSeconds and its container's sleep, 4 CPU / 8Gi request = limit and /work an emptyDir; a deadline of another shape is refused"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")

# open-docs refuses, before it touches the copy, what it cannot run.
mark=$(own_calls_mark)
mkdir -p "$run_dir/steps/od-exists"
for c in "od-bad|open-docs: --multiple is required" \
  "od-bad --multiple 0|open-docs: --multiple '0' is not a whole number from 1 to 100" \
  "od-bad --multiple 101|open-docs: --multiple '101' is not a whole number from 1 to 100" \
  "od-bad --multiple x|open-docs: --multiple 'x' is not a whole number from 1 to 100" \
  "od-bad --multiple 1 --warmup 5|open-docs: --warmup '5' is not 0 or a whole number of s, m or h" \
  "od-bad --multiple 1 --duration 0m|open-docs: --duration '0m' is not a whole number of s, m or h" \
  "od-bad --multiple 1 --updates-per-minute 0|open-docs: --updates-per-minute '0' is not a number of updates per minute above 0" \
  "bad/name --multiple 1|step name 'bad/name' may hold only" \
  "od-exists --multiple 1|$run_dir/steps/od-exists exists"; do
  read -ra words <<<"${c%%|*}"
  run_cluster open-docs --namespace "$ns" "${words[@]}"
  { ((RC != 0)) && grep -qF -- "${c#*|}" "$tmp/out"; } || fail "open-docs ${c%%|*} was not refused naming '${c#*|}': $(cat "$tmp/out")"
done
FAKE_METADATA_FAIL=1 run_cluster open-docs --namespace "$ns" od-bad --multiple 1
{ ((RC != 0)) && grep -qF 'from the metadata server' "$tmp/out"; } ||
  fail "open-docs on a pod whose metadata server names no project was not refused: $(cat "$tmp/out")"
writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (create|apply|scale|delete|exec|cp) " || true)
[ -z "$writes" ] || fail "open-docs touched the copy before a refusal: $writes"
[ ! -e "$run_dir/steps/od-bad" ] || fail "a refused open-docs made its step directory"
rmdir -- "$run_dir/steps/od-exists"
pass "open-docs refuses a missing or out-of-range --multiple, a --warmup or --duration of another shape, --updates-per-minute 0, a bad step name, a step directory that exists and a pod whose metadata server names no project, before it touches the copy"

# open-docs: the drive's Job, the token, the drive's flags, the copy back before the delete.
mark=$(wc -l <"$fake/kubectl.log")
odir=$run_dir/steps/od-pass
FAKE_DRIVE_SAMPLED=$odir/drive-cgroup.jsonl run_cluster open-docs --namespace "$ns" od-pass --multiple 2 --warmup 1m --duration 2m --updates-per-minute 0.5
((RC == 0)) || fail "open-docs od-pass exited $RC"
[ ! -e "$odir/step-failed.json" ] || fail "a drive that ended on its own left a step failure: $(cat "$odir/step-failed.json")"
job=$(job_doc)
for want in 'kind: Job' '  activeDeadlineSeconds: 1980' '          command: [sleep, "1980"]'; do
  grep -qxF -- "$want" <<<"$job" || fail "open-docs created no Job of the drive's deadline (1m + 2m + 30 min) with '$want': $job"
done
for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
  "theorem.dev/omp-session: \"$session_id\""; do
  [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "the drive's Job and its pod do not both carry '$want': $job"
done
create_line=$(job_at create 2) delete_line=$(job_at delete 2) create_at=$(job_at create 3) delete_at=$(job_at delete 3)
((mark < create_line && create_line < delete_line)) || fail "open-docs did not create the drive's Job and then delete it (kubectl.log lines $create_line, $delete_line)"
grep -qxF -- "-n $ns cp $run_dir/loadgen drive-x7k2p:/work/loadgen -c drive" "$fake/kubectl.log" ||
  fail "open-docs did not copy the run's loadgen into the drive's pod"
cmp -s -- "$mix" "$fake/drive/work/open-docs-2026-11-30.json" || fail "open-docs did not copy the reading file into the drive's pod"
start=$(awk -v m="$mark" 'NR > m && index($0, " exec -i drive-x7k2p -c drive -- sh -c ") && index($0, "/work/loadgen open-docs ")' "$fake/kubectl.log" | tail -n1)
want=" sh (/work/secrets/drive\\.[0-9a-f]{16}) /work/loadgen open-docs -url http://dispatch\\.$ns\\.svc:8766 -multiple 2 -mix /work/open-docs-2026-11-30\\.json -project LGD -token-file (/work/secrets/drive\\.[0-9a-f]{16})/dispatch-token -warmup 1m -duration 2m -updates-per-minute 0\\.5 -out /work/out$"
{ [[ $start =~ $want ]] && [ "${BASH_REMATCH[1]}" = "${BASH_REMATCH[2]}" ]; } ||
  fail "open-docs did not start loadgen open-docs in the drive's pod, on an exec given its standard input, with the drive's flags and its token's file in the directory that start claims: $start"
grep -qxF -- "600 700 $dispatch_token" "$fake/drive-credentials" ||
  fail "the drive did not read the copy's Dispatch agent token from a file of mode 600 in a directory of mode 700: $(cat "$fake/drive-credentials" 2>/dev/null)"
! grep -qF -- "$dispatch_token" "$fake/kubectl.log" || fail "a kubectl call carries the copy's Dispatch agent token as an argument: $(grep -F -- "$dispatch_token" "$fake/kubectl.log" | head -n1)"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "open-docs printed the copy's Dispatch agent token"
! grep -rqF -- "$dispatch_token" "$odir" || fail "a file of the step directory holds the copy's Dispatch agent token: $(grep -rlF -- "$dispatch_token" "$odir")"
wait_for "the drive's token directory to be removed once the drive ended" no_drive_secrets
cmp -s -- "$fake/drive/work/out/open-docs.json" "$odir/open-docs.json" || fail "open-docs did not copy the drive's report back"
grep -qx 'open-docs: holding 70 documents, 98 sockets' "$odir/open-docs.log" || fail "open-docs did not copy the drive's log back: $(cat "$odir/open-docs.log" 2>/dev/null)"
copy_at=$(od_line "$mark" "exec drive-x7k2p -c drive -- cat /work/out/open-docs.json" last)
((copy_at < delete_line)) || fail "the drive's report was read (kubectl.log line $copy_at) after its Job was deleted (line $delete_line)"
pass "open-docs creates the drive's Job with the run's labels and the session, copies loadgen and the reading file into its pod, gives it the token on an exec's standard input (a file of mode 600 in a directory of mode 700, removed once the drive ends) and never as an argument, starts loadgen open-docs with the drive's flags, and copies the report and log back before it deletes the Job"

# open-docs: the series, the judge with the target M × rows, REPORT.md, and the judge's status.
grep -qxF -- "open-docs-series -cgroup $run_dir/cgroup.jsonl -role dispatch -drive $odir/open-docs.json -project example-project -namespace $ns -run $run -snapshot-before $odir/containers-before.tsv -snapshot-after $odir/containers-after.tsv -out $odir" "$fake/loadgen.log" ||
  fail "open-docs did not run open-docs-series over the drive's report, the run's cgroup.jsonl, the metadata server's project and the two snapshots: $(grep '^open-docs-series' "$fake/loadgen.log")"
grep -qxF -- "open-docs-judge -series $odir/series.json -target $((2 * rows)) -out $odir" "$fake/loadgen.log" ||
  fail "open-docs did not run open-docs-judge with the target 2 × $rows: $(grep '^open-docs-judge' "$fake/loadgen.log")"
for f in reset.json containers-before.tsv containers-after.tsv open-docs.json open-docs.log drive-cgroup.jsonl series.json judge.txt open-docs-judge.json REPORT.md; do
  [ -f "$odir/$f" ] || fail "open-docs wrote no $f into its step directory: $(ls "$odir")"
done
grep -qx od-pass "$run_dir/phases/open-docs" || fail "open-docs did not record its step in the phase open-docs"
for want in "a target of $((2 * rows)) documents. Verdict: pass" \
  '| 2026-12-02T10:05:00Z | 70 | 72 | 100% |' '| 2026-12-02T11:05:00Z | 69 | 71 | 98.57% |' \
  '| dispatch-5d9c | running | 2147483648 | 34359738368 | 6.25% | 2026-12-02T11:05:00Z |' \
  'peak working set 1073737728 bytes of its limit of 8589934592 (12.5%)' \
  '| size: under 4 KiB | 12 | 15 | 24 | 30 | 24 | 30 |' '| sockets: 7 or more sockets | 1 | - | 2 | - | 2 | 14 |' \
  'verdict: PASS'; do
  grep -qF -- "$want" "$odir/REPORT.md" || fail "REPORT.md holds no '$want': $(cat "$odir/REPORT.md")"
done
FAKE_JUDGE_RC=1 run_cluster open-docs --namespace "$ns" od-miss --multiple 1 --warmup 1m --duration 2m
((RC == 1)) || fail "open-docs whose judge missed exited $RC, not 1"
for f in series.json judge.txt open-docs-judge.json REPORT.md; do
  [ -f "$run_dir/steps/od-miss/$f" ] || fail "open-docs whose judge missed wrote no $f"
done
grep -qF 'Verdict: fail' "$run_dir/steps/od-miss/REPORT.md" || fail "the REPORT.md of a miss does not say so: $(cat "$run_dir/steps/od-miss/REPORT.md")"
grep -qxF -- "open-docs-judge -series $run_dir/steps/od-miss/series.json -target $rows -out $run_dir/steps/od-miss" "$fake/loadgen.log" ||
  fail "open-docs --multiple 1 did not judge against the target $rows"
pass "open-docs runs open-docs-series and open-docs-judge with the target M × the reading's $rows rows, writes REPORT.md (the series against the target, each process's peak against its limit, the drive's own peak, the mix held beside the reading's), and exits with the judge's status: 0 on a pass, 1 on a miss, after every file is written"

drive_sampled_in_job "$odir" "$create_at" "$delete_at" ||
  fail "the drive's samples are not all the role drive's, taken while its Job ran (from $create_at to $delete_at), with one good one: $(cat "$odir/drive-cgroup.jsonl")"
! grep -qsF '"role":"drive"' "$run_dir/cgroup.jsonl" || fail "the run's cgroup.jsonl holds a line of the role drive: $(grep -F '"role":"drive"' "$run_dir/cgroup.jsonl" | head -n1)"
pass "the drive's container is sampled as the role drive only while its Job runs, into its step's drive-cgroup.jsonl and never the run's cgroup.jsonl"

# step --open-docs: the drive after the reset and before loadgen run, which starts only once the
# drive holds; the drive stopped after the load and before the stored-order check.
mark=$(wc -l <"$fake/kubectl.log")
sdir=$run_dir/steps/od-step
FAKE_DRIVE_HOLD=1 run_cluster step --namespace "$ns" od-step 1 --duration 1m --open-docs 1
((RC == 0)) || fail "step --open-docs exited $RC"
reset_at=$(od_line "$mark" 'create database dispatch template dispatch_seed')
create_line=$(job_at create 2) delete_line=$(job_at delete 2) create_at=$(job_at create 3) delete_at=$(job_at delete 3)
start_at=$(od_line "$mark" '/work/loadgen open-docs ')
hold_at=$(od_line "$start_at" 'exec drive-x7k2p -c drive -- sh -c if [ -f /work/logs/drive.rc ]')
lg_at=$(od_line "$mark" ' sh step-od-step ')
rc_at=$(od_line "$mark" 'cat /work/logs/step-od-step.rc' last)
term_at=$(od_line "$mark" "exec drive-x7k2p -c drive -- sh -c pid=\$(cat /work/logs/drive.pid")
so_at=$(od_line "$mark" '/work/envoy-dispatch stored-order')
((reset_at < create_line && create_line < start_at && start_at < hold_at && hold_at < lg_at && lg_at < rc_at && rc_at < term_at && term_at < delete_line && delete_line < so_at)) ||
  fail "step --open-docs's order is not the reset, the drive's Job, its start, its holding line, loadgen run, its end, the drive's SIGTERM, the Job's delete, the stored-order check (kubectl.log lines $reset_at, $create_line, $start_at, $hold_at, $lg_at, $rc_at, $term_at, $delete_line, $so_at)"
[ -f "$fake/drive-term" ] || fail "the drive beside the step was not sent its SIGTERM"
start=$(sed -n "${start_at}p" "$fake/kubectl.log")
[[ $start == *" -multiple 1 -mix /work/open-docs-2026-11-30.json -project LGD -token-file "*" -warmup 5m -duration 710s -updates-per-minute 1 -out /work/out" ]] ||
  fail "the drive beside a 1 min step does not hold 5 min of warm-up and the step's 30 s, 1 min and 20 s and 10 min more in LGD: $start"
grep -qxF '  activeDeadlineSeconds: 2810' <<<"$(job_doc)" || fail "the drive's Job beside the step has no deadline of 5 min + 710 s + 30 min: $(job_doc)"
grep -qxF -- "open-docs-series -cgroup $run_dir/cgroup.jsonl -role dispatch -drive $sdir/open-docs.json -project example-project -namespace $ns -run $run -snapshot-before $sdir/containers-before.tsv -snapshot-after $sdir/containers-after.tsv -from 2026-10-28T10:00:00Z -to 2026-10-28T10:01:00Z -out $sdir" "$fake/loadgen.log" ||
  fail "step --open-docs did not run open-docs-series over the load's window from meta.json: $(grep '^open-docs-series' "$fake/loadgen.log" | tail -n1)"
grep -qxF -- "open-docs-judge -series $sdir/series.json -target $rows -out $sdir" "$fake/loadgen.log" ||
  fail "step --open-docs did not run open-docs-judge with the target and no measured window: $(grep '^open-docs-judge' "$fake/loadgen.log" | tail -n1)"
for f in open-docs.json open-docs.log drive-cgroup.jsonl series.json judge.txt open-docs-judge.json REPORT.md stored-order.json summary.json; do
  [ -f "$sdir/$f" ] || fail "step --open-docs wrote no $f: $(ls "$sdir")"
done
[ ! -f "$sdir/step-failed.json" ] || fail "step --open-docs whose drive passed failed: $(cat "$sdir/step-failed.json")"
drive_sampled_in_job "$sdir" "$create_at" "$delete_at" ||
  fail "the drive beside the step was not sampled only while its Job ran (from $create_at to $delete_at): $(cat "$sdir/drive-cgroup.jsonl")"
FAKE_DRIVE_HOLD=1 FAKE_JUDGE_RC=1 run_cluster step --namespace "$ns" od-step-miss 1 --duration 1m --open-docs 1
((RC == 0)) || fail "a step whose drive's judge missed exited $RC; the step's own after-work goes on"
jq -e '[.reasons[] | select(.kind == "open_docs")] | length == 1' "$run_dir/steps/od-step-miss/step-failed.json" >/dev/null ||
  fail "a miss of the drive beside a step is no step failure of kind open_docs: $(cat "$run_dir/steps/od-step-miss/step-failed.json" 2>/dev/null)"
# A drive that ends before it holds ends the wait, naming its log, and the step sends no load.
FAKE_DRIVE_NO_HOLD=1 FAKE_DRIVE_RC=1 run_cluster step --namespace "$ns" od-dead 1 --duration 1m --open-docs 1
((RC != 0)) || fail "a step whose drive ended before it held its documents exited 0"
grep -qF -- "$run_dir/steps/od-dead/open-docs.log" "$tmp/out" || fail "the wait for the holding line did not name the drive's log: $(cat "$tmp/out")"
grep -qx 'open-docs: seeding 35 documents' "$run_dir/steps/od-dead/open-docs.log" || fail "the log of a drive that ended first was not copied back"
! grep -q '^step-od-dead ' "$fake/runner-starts" || fail "a step whose drive never held its documents started loadgen run"
jq -e '[.reasons[] | select(.kind == "open_docs")] | length == 1' "$run_dir/steps/od-dead/step-failed.json" >/dev/null ||
  fail "a step whose drive never held is no step failure of kind open_docs: $(cat "$run_dir/steps/od-dead/step-failed.json" 2>/dev/null)"
[ ! -f "$fake/pods.role.drive.json" ] || fail "the Job of a drive that ended first was not deleted"
pass "step --open-docs starts the drive's Job after the reset and before loadgen run, which starts once the drive holds, stops it with SIGTERM after the load and deletes it before the stored-order check, and judges it over the load's window; a miss, and a drive that ends before it holds (its log named, no load sent), are step failures of kind open_docs"

# A later step with no drive: its cgroup-merge reads the run's cgroup.jsonl, which holds no role drive.
run_cluster step --namespace "$ns" od-after 1 --duration 1m
((RC == 0)) || fail "a step after the drive's runs exited $RC"
grep -qxF -- "cgroup-merge $run_dir/steps/od-after $run_dir/cgroup.jsonl" "$fake/loadgen.log" || fail "the later step's cgroup-merge did not read the run's cgroup.jsonl"
{ grep -q '^od-after ' "$fake/cgroup-merge-roles.log" && ! grep -qE '^od-after (.* )?drive ' "$fake/cgroup-merge-roles.log"; } ||
  fail "the later step's cgroup-merge read a role drive: $(grep '^od-after ' "$fake/cgroup-merge-roles.log")"
! grep -qsF '"role":"drive"' "$run_dir/cgroup.jsonl" || fail "the run's cgroup.jsonl holds a line of the role drive"
! jq -e '.reasons[]? | select(.role == "drive")' "$run_dir/steps/od-after/step-failed.json" >/dev/null 2>&1 ||
  fail "the later step failed on the role drive: $(cat "$run_dir/steps/od-after/step-failed.json")"
pass "after open-docs runs and steps beside the drive, a later step's cgroup-merge reads no role drive: the run's cgroup.jsonl holds no line of it"

# replay --open-docs: the same, into the replay bundle's project (its state.json).
mkdir -p "$fake/bundle-fixture"
jq -n '{project: "LNX", at: "2026-10-26T22:55:00Z", until: "2026-10-26T23:34:00Z", issues: []}' >"$fake/bundle-fixture/state.json"
# replay-prepare with a seed whose project has a null default_assignee (migration 20261111210103):
# with no people row it refuses naming the migration's message; with one it applies the repair once,
# names the project keys and login, deletes the crash-looping Dispatch pod, and finishes the rollout.
FAKE_QUIET=1 FAKE_REPLAY_NULL_DEFAULT=EMPTY run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
{ ((RC != 0)) && grep -qF '20261111210103 refuses' "$tmp/out" && grep -qF 'LINUX' "$tmp/out" && grep -qF 'people' "$tmp/out"; } ||
  fail "replay-prepare on a null default_assignee with no people row did not refuse naming the migration's message: $(cat "$tmp/out")"
[ ! -e "$fake/default-assignee-repair.sql" ] || fail "replay-prepare ran an update although people had no row"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 FAKE_REPLAY_NULL_DEFAULT=person-1@example.com run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare with a null default_assignee exited $RC: $(cat "$tmp/out")"
grep -qxF 'update projects set default_assignee = (select lower(email) from people order by email limit 1) where default_assignee is null' \
  "$fake/default-assignee-repair.sql" ||
  fail "replay-prepare did not record the migration's repair statement: $(cat "$fake/default-assignee-repair.sql" 2>/dev/null)"
grep -qF 'LINUX' "$tmp/out" && grep -qF 'person-1@example.com' "$tmp/out" ||
  fail "replay-prepare did not name the project keys and login of its repair: $(cat "$tmp/out")"
repair_line=$(od_line "$mark" 'update projects set default_assignee')
pod_del_line=$(od_line "$mark" "delete pod -l dispatch-loadtest/run=$run,dispatch-loadtest/role=dispatch")
rollout_line=$(od_line "$mark" 'rollout status deployment/dispatch' last)
((repair_line < pod_del_line && pod_del_line < rollout_line)) ||
  fail "replay-prepare's repair order is not update, pod delete, rollout (kubectl.log lines $repair_line, $pod_del_line, $rollout_line)"
pass "replay-prepare repairs a null projects.default_assignee once during Dispatch's first rollout, naming the projects and login, deletes the crash-looping pod and finishes the rollout; a seed with no people row dies naming the migration's message"
# replay-prepare on a seed written before replay-seed's tables moved into public:
# right after the restore's migration check and before Dispatch starts, one transaction moves
# loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and
# public.loadtest_replay_anchors and drops the schema loadtest, which holds nothing else, and one
# note names the tables; a seed with the public names gets none of those statements. The template
# goes first each time, so replay-prepare restores the seed again rather than reusing it.
rm -f -- "$fake/replay-template"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 FAKE_REPLAY_OLD_IDS=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare on a seed with the schema loadtest exited $RC: $(cat "$tmp/out")"
move_sql='begin; alter table loadtest.replay_ids set schema public; alter table public.replay_ids rename to loadtest_replay_ids; alter table loadtest.replay_anchors set schema public; alter table public.replay_anchors rename to loadtest_replay_anchors; do $$ begin drop schema loadtest; exception when dependent_objects_still_exist then null; end $$; commit'
[ "$(cat "$fake/replay-ids-move.sql" 2>/dev/null)" = "$move_sql" ] ||
  fail "replay-prepare did not move the seed's id map and anchors into public once, in one transaction that drops the schema loadtest: $(cat "$fake/replay-ids-move.sql" 2>/dev/null)"
grep -qF 'replay-prepare: moved the seed'"'"'s loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors' "$tmp/out" &&
  grep -qF 'dropped the schema loadtest' "$tmp/out" ||
  fail "replay-prepare did not name the tables it moved and the schema it dropped: $(cat "$tmp/out")"
check_line=$(od_line "$mark" 'select max(version) from schema_migrations')
move_line=$(od_line "$mark" 'alter table loadtest.replay_ids set schema public')
start_line=$(od_line "$mark" 'scale deployment dispatch --replicas 1')
((check_line < move_line && move_line < start_line)) ||
  fail "replay-prepare's order is not the migration check, the move, Dispatch's start (kubectl.log lines $check_line, $move_line, $start_line)"
rm -f -- "$fake/replay-template"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare on a seed with the public names exited $RC: $(cat "$tmp/out")"
od_line "$mark" "to_regclass('loadtest.replay_ids')" >/dev/null
! tail -n "+$((mark + 1))" "$fake/kubectl.log" | grep -E 'alter table|drop schema' >/dev/null ||
  fail "replay-prepare changed a seed that has the public names: $(tail -n "+$((mark + 1))" "$fake/kubectl.log" | grep -E 'alter table|drop schema')"
[ "$(wc -l <"$fake/replay-ids-move.sql")" = 1 ] || fail "replay-prepare moved the id map of a seed that has the public names"
! grep -qF 'loadtest.replay_ids' "$tmp/out" || fail "replay-prepare said it moved the id map of a seed that has the public names: $(cat "$tmp/out")"
pass "replay-prepare moves an older seed's loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors in one transaction that drops the schema loadtest, after the restore's migration check and before Dispatch starts, naming them; a seed with the public names is left as it is"
mark=$(wc -l <"$fake/kubectl.log")
rdir=$run_dir/steps/od-replay
FAKE_DRIVE_HOLD=1 run_cluster replay --namespace "$ns" od-replay --to 5m --open-docs 1
((RC == 0)) || fail "replay --open-docs exited $RC"
reset_at=$(od_line "$mark" 'create database dispatch template dispatch_replay')
create_line=$(job_at create 2) delete_line=$(job_at delete 2)
start_at=$(od_line "$mark" '/work/loadgen open-docs ')
hold_at=$(od_line "$start_at" 'exec drive-x7k2p -c drive -- sh -c if [ -f /work/logs/drive.rc ]')
lg_at=$(od_line "$mark" ' sh replay-od-replay ')
rc_at=$(od_line "$mark" 'cat /work/logs/replay-od-replay.rc' last)
term_at=$(od_line "$mark" "exec drive-x7k2p -c drive -- sh -c pid=\$(cat /work/logs/drive.pid")
so_at=$(od_line "$mark" '/work/envoy-dispatch stored-order')
((reset_at < create_line && create_line < start_at && start_at < hold_at && hold_at < lg_at && lg_at < rc_at && rc_at < term_at && term_at < delete_line && delete_line < so_at)) ||
  fail "replay --open-docs's order is not the reset, the drive's Job, its start, its holding line, loadgen run, its end, the drive's SIGTERM, the Job's delete, the stored-order check (kubectl.log lines $reset_at, $create_line, $start_at, $hold_at, $lg_at, $rc_at, $term_at, $delete_line, $so_at)"
start=$(sed -n "${start_at}p" "$fake/kubectl.log")
[[ $start == *" -multiple 1 -mix /work/open-docs-2026-11-30.json -project LNX -token-file "*" -warmup 5m -duration 950s -updates-per-minute 1 -out /work/out" ]] ||
  fail "the drive beside a 5 min replay does not hold its 30 s, 5 min and 20 s and 10 min more in the bundle's project LNX: $start"
grep -qxF -- "open-docs-series -cgroup $run_dir/cgroup.jsonl -role dispatch -drive $rdir/open-docs.json -project example-project -namespace $ns -run $run -snapshot-before $rdir/containers-before.tsv -snapshot-after $rdir/containers-after.tsv -from 2026-10-28T10:00:00Z -to 2026-10-28T10:01:00Z -out $rdir" "$fake/loadgen.log" ||
  fail "replay --open-docs did not run open-docs-series over the load's window: $(grep '^open-docs-series' "$fake/loadgen.log" | tail -n1)"
{ [ -f "$rdir/REPORT.md" ] && [ ! -f "$rdir/step-failed.json" ]; } || fail "replay --open-docs wrote no REPORT.md, or failed: $(ls "$rdir")"
pass "replay --open-docs starts the drive in the replay bundle's project after the reset and before loadgen run, and stops it after the load and before the stored-order check"

# collect packs the phase open-docs, and its curves leave out the drive's steps.
run_cluster collect --namespace "$ns"
((RC == 0)) || fail "collect of the drive's run exited $RC"
part=$run_dir/upload/cluster-load-test-$run-raw-open-docs.tar.zst.part00
{ [ -f "$part" ] && tar -tf "$part" | grep -x 'od-pass/REPORT.md' >/dev/null; } || fail "collect did not pack the phase open-docs with od-pass/REPORT.md"
curves=" $(logged_steps 'curves -out') "
for s in od-pass od-miss od-step od-step-miss od-dead od-replay; do
  [[ $curves != *" $s "* ]] || fail "collect's curves took the drive's step $s:$curves"
done
[[ $curves == *" od-after "* ]] || fail "collect's curves left out the step with no drive:$curves"
pass "collect packs the phase open-docs, and its curves leave out every step the drive ran in"

# Defect 1: the drive's sampler loop ends once its step shell is killed (SIGKILL/OOM), without
# drive_sample_stop being called.
jq -n '{items: [{metadata: {name: "drive-x7k2p", labels: {"dispatch-loadtest/role": "drive"}},
  status: {phase: "Running", containerStatuses: [{name: "drive", restartCount: 0, lastState: {}}]}}]}' >"$fake/pods.role.drive.json"
rm -f -- "$tmp/od-sampler.pid" "$tmp/od-sampler-kill/drive-cgroup.jsonl"
mkdir -p "$tmp/od-sampler-kill"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  DRIVE_DIR=$tmp/od-sampler-kill
  mkdir -p "$RUN_DIR/tmp"
  FAKE_SAMPLE=1 FAKE_FAST_SLEEP="5" drive_sample_start
  printf '%s\n' "$DRIVE_SAMPLER" >"$tmp/od-sampler.pid"
  while [ -d "$tmp" ]; do sleep 0.05; done
) &
step_pid=$!
# shellcheck disable=SC2329 # wait_for calls it by name
od_sampler_started() { [ -s "$tmp/od-sampler.pid" ] && grep -qsF '"error":""' "$tmp/od-sampler-kill/drive-cgroup.jsonl"; }
wait_for "the drive's sampler loop to write a good sample" od_sampler_started
sampler_pid=$(<"$tmp/od-sampler.pid")
kill -KILL "$step_pid" 2>/dev/null || true
wait "$step_pid" 2>/dev/null || true
# shellcheck disable=SC2329 # wait_for calls it by name
od_sampler_gone() { ! kill -0 "$sampler_pid" 2>/dev/null; }
wait_for "the drive's sampler loop to end after its step shell was SIGKILLed" od_sampler_gone
rm -f -- "$fake/pods.role.drive.json"
pass "the drive's sampler loop ends once its step shell is gone, without drive_sample_stop"

# Defect 5: drive_sample_stop removes sample_role_once's temp file on TERM (no sampler.* leak).
jq -n '{items: [{metadata: {name: "drive-x7k2p", labels: {"dispatch-loadtest/role": "drive"}},
  status: {phase: "Running", containerStatuses: [{name: "drive", restartCount: 0, lastState: {}}]}}]}' >"$fake/pods.role.drive.json"
rm -rf -- "$tmp/od-sampler-leak"
mkdir -p "$tmp/od-sampler-leak/tmp"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  RUN_DIR=$tmp/od-sampler-leak
  RUN=$run
  DRIVE_DIR=$tmp/od-sampler-leak
  drive_sample_start
  # Wait until sample_role_once has written a good line and is blocked inside parse_samples with errf open.
  for ((c = 0; c < 200; c++)); do
    grep -qsF '"error":""' "$DRIVE_DIR/drive-cgroup.jsonl" && compgen -G "$RUN_DIR/tmp/sampler.*" >/dev/null && break
    sleep 0.05
  done
  compgen -G "$RUN_DIR/tmp/sampler.*" >/dev/null || fail "sample_role_once held no sampler.* temp file while streaming"
  drive_sample_stop
)
leftovers=$(find "$tmp/od-sampler-leak/tmp" -name 'sampler.*' 2>/dev/null)
[ -z "$leftovers" ] || fail "drive_sample_stop left sampler temp file(s) behind: $leftovers"
rm -f -- "$fake/pods.role.drive.json"
pass "drive_sample_stop removes sample_role_once's temp file on TERM"

# Defect 2: a leftover drive Job makes drive_create fail naming the kubectl delete job command.
: >"$fake/pods.role.drive.json"
run_cluster open-docs --namespace "$ns" od-leftover --multiple 1 --warmup 1m --duration 2m
((RC != 0)) || fail "open-docs with a leftover drive Job exited 0"
grep -qF "kubectl -n $ns delete job -l dispatch-loadtest/run=$run,dispatch-loadtest/role=drive" "$tmp/out" ||
  fail "drive_create's failure note did not name the delete job command: $(cat "$tmp/out")"
rm -f -- "$fake/pods.role.drive.json"
pass "drive_create's failure note names the kubectl delete job command for a leftover drive Job"

# Defect 3: open-docs counts its wait from the Job's create (DRIVE_ENDS_AT), so even after a long
# pod wait its SIGTERM fallback, grace and copy-back finish before activeDeadlineSeconds; and
# drive_wait_end polls every 1 s after SIGTERM.
rm -f -- "$fake/drive-pod-wait-polls" "$fake/drive-term" "$fake/drive-term-at"
: >"$fake/sleep.log"
# 1m + 2m + 30m = 1980 s activeDeadlineSeconds; 100 pod-wait polls × 3 s = 300 s;
# remaining wait_s = 1980 - 300 - 300 (grace) - 60 = 1320 s, so SIGTERM fires at clock_start + 1620.
FAKE_DRIVE_POD_WAIT_POLLS=100 FAKE_DRIVE_HOLD=1 run_cluster_fake_clock open-docs --namespace "$ns" od-deadline --multiple 1 --warmup 1m --duration 2m
((RC == 0)) || fail "open-docs od-deadline exited $RC: $(cat "$tmp/out")"
grep -qF 'the drive recorded no exit status within 1320 s, so it is sent SIGTERM' "$tmp/out" ||
  fail "open-docs did not subtract pod wait and stop margin from DRIVE_ENDS_AT: $(cat "$tmp/out")"
[ -f "$fake/drive-term" ] && [ -s "$fake/drive-term-at" ] || fail "open-docs did not send SIGTERM before the Job's deadline"
(($(<"$fake/drive-term-at") <= clock_start + 1980 - 360)) ||
  fail "open-docs sent SIGTERM at $(<"$fake/drive-term-at"), not at least 360 s before activeDeadlineSeconds ($((clock_start + 1980)))"
[ -f "$run_dir/steps/od-deadline/open-docs.json" ] && [ -f "$run_dir/steps/od-deadline/open-docs.log" ] ||
  fail "open-docs did not copy back open-docs.json and open-docs.log after its SIGTERM fallback"
jq -e '[.reasons[] | select(.kind == "open_docs" and (.detail | contains("so it was sent SIGTERM")))] | length == 1' \
  "$run_dir/steps/od-deadline/step-failed.json" >/dev/null 2>&1 ||
  fail "a drive that needed the SIGTERM fallback is not one open_docs failure in step-failed.json: $(cat "$run_dir/steps/od-deadline/step-failed.json" 2>&1)"
pass "open-docs counts its wait from the Job's create (DRIVE_ENDS_AT), so its SIGTERM fallback, grace and copy-back finish before activeDeadlineSeconds; a drive that needed that SIGTERM is an open_docs failure"

# Defect 4: a drive pod that is gone ends drive_wait_holding (naming it), drive_wait_end and
# drive_finish at once, skipping SIGTERM, the grace and the copy-back.
rm -f -- "$fake/pods.role.drive.json"
: >"$fake/sleep.log"
mark=$(wc -l <"$fake/kubectl.log")
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  DRIVE_DIR=$tmp/od-gone
  DRIVE_POD=drive-x7k2p
  mkdir -p "$DRIVE_DIR"
  drive_wait_holding od-gone 1200 && fail "drive_wait_holding returned 0 for a pod that is gone"
  [ -z "$DRIVE_POD" ] || fail "drive_wait_holding did not clear DRIVE_POD when gone"
  DRIVE_POD=drive-x7k2p
  [ "$(drive_wait_end 1800)" = gone ] || fail "drive_wait_end did not answer gone at once for a missing pod"
  drive_finish od-gone 1800
  [ "$DRIVE_RC" = gone ] || fail "drive_finish did not record DRIVE_RC=gone, got $DRIVE_RC"
) >"$tmp/od-gone.out" 2>&1
grep -qF "the drive's pod drive-x7k2p is gone before it held its documents" "$tmp/od-gone.out" ||
  fail "drive_wait_holding did not name the gone pod: $(cat "$tmp/od-gone.out")"
grep -qF "the drive's pod drive-x7k2p is gone with no exit status recorded" "$tmp/od-gone.out" ||
  fail "drive_finish did not report the gone pod: $(cat "$tmp/od-gone.out")"
[ ! -s "$fake/sleep.log" ] || fail "waiting on a gone drive pod slept instead of returning at once: $(cat "$fake/sleep.log")"
! tail -n "+$((mark + 1))" "$fake/kubectl.log" | grep -F 'kill -TERM' >/dev/null ||
  fail "drive_finish sent SIGTERM to a pod that was already gone"
! tail -n "+$((mark + 1))" "$fake/kubectl.log" | grep -F 'cat /work/out/open-docs.json' >/dev/null ||
  fail "drive_finish tried to copy back from a pod that was already gone"
pass "a drive pod that is gone ends drive_wait_holding (naming it), drive_wait_end and drive_finish at once, skipping SIGTERM, the grace and the copy-back"

run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the drive's run exited $RC"
unset FAKE_FAST_SLEEP
}

part_checker_quota() {

# up --stored-order-source: the checker is the dispatch tree (commit_old, without the command) with
# the source's INFRA-707 files copied into its scratch copy and the source's stored-order entry
# registered on the line after the table's opener; state.json records the overlay.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-overlay
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_old" --stored-order-source "$commit_so"
((RC == 0)) || fail "up --stored-order-source exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e --arg d "$commit_old" --arg s "$commit_so" --argjson f "$(printf '%s\n' "${so_files[@]}" | jq -Rnc '[inputs]')" --arg r "$so_registry" \
  --arg sha "$(sha256sum <"$run_dir/envoy-dispatch" | cut -d' ' -f1)" \
  '.stored_order == {dispatch_commit: $d, built_from: $d, overlay_source: $s, overlay_files: $f, registration: $r, renderer_matches: true, sha256: $sha}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the overlaid checker: $(jq -c .stored_order "$run_dir/state.json")"
repo=$(cd -- "$here/../../../.." && pwd)
grep -qx -- "-C $repo archive $commit_old packages/envoy" "$fake/git.log" || fail "up did not archive the dispatch commit's tree: $(cat "$fake/git.log")"
grep -qx -- "-C $repo archive $commit_so ${so_files[*]}" "$fake/git.log" || fail "up did not archive the source's INFRA-707 files: $(cat "$fake/git.log")"
[ "$(cat "$fake/go-dispatch-tree.log")" = ./cmd/dispatch/storedorder.go$'\n'./internal/dispatch/docs/storedorder.go ] ||
  fail "the checker's tree does not hold the source's INFRA-707 files: $(cat "$fake/go-dispatch-tree.log")"
printf 'package main\n\n%s\n' "$(printf '%s\n' "$so_opener" "$so_entry" "$so_census" '}')" | diff -u - "$fake/go-subcommands.go" >&2 ||
  fail "the overlay did not register the source's stored-order entry right after the table's opener"
grep -qF "building the stored-order checker, envoy-dispatch (static) of dispatch commit $commit_old with INFRA-707's files of source commit $commit_so" "$tmp/out" ||
  fail "up did not name the dispatch and source commits of the checker"
! grep -q WARNING "$tmp/out" || fail "up warned about an overlaid checker: $(grep WARNING "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the overlay run exited $RC"
pass "up --stored-order-source adds the source's INFRA-707 files and stored-order registration to a scratch copy of the dispatch tree, builds it and records the overlay with renderer_matches true"

# up --stored-order-checker-commit: the checker wholly from another commit, a warning, and
# renderer_matches false.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-escape
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_old" --stored-order-checker-commit "$commit_so"
((RC == 0)) || fail "up --stored-order-checker-commit exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
jq -e --arg d "$commit_old" --arg c "$commit_so" --arg sha "$(sha256sum <"$run_dir/envoy-dispatch" | cut -d' ' -f1)" \
  '.stored_order == {dispatch_commit: $d, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: false, sha256: $sha}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the escape's checker with renderer_matches false: $(jq -c .stored_order "$run_dir/state.json")"
grep -qF "WARNING: --stored-order-checker-commit $commit_so: the stored-order checker is built wholly from $commit_so, not from dispatch commit $commit_old, so its renderer may differ from Dispatch's" "$tmp/out" ||
  fail "up --stored-order-checker-commit did not warn that the renderer may differ: $(cat "$tmp/out")"
grep -qx -- "-C $repo archive $commit_so packages/envoy" "$fake/git.log" || fail "up did not archive the checker commit's tree: $(cat "$fake/git.log")"
! grep -q -- "archive $commit_old" "$fake/git.log" || fail "up --stored-order-checker-commit archived the dispatch tree"
cmp -s "$fake/go-subcommands.go" "$fake/git-files/$commit_so/$so_registry" || fail "up --stored-order-checker-commit changed the checker commit's subcommand table"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the escape run exited $RC"
pass "up --stored-order-checker-commit builds the checker wholly from that commit, warns that its renderer may differ from Dispatch's, and records renderer_matches false"

[ -s "$fake/kubectl.log" ] || fail "no kubectl call was recorded"
if [ -s "$fake/kubectl-no-ns.log" ]; then
  fail "kubectl calls without -n $ns: $(head -n5 "$fake/kubectl-no-ns.log")"
fi
pass "every kubectl call ($(wc -l <"$fake/kubectl.log") of them, the heartbeat's and sampler's included) carries -n $ns"

# ---- (d) apply_manifest's retry of the quota race ---------------------------------------------------

readonly race='Error from server (Conflict): Operation cannot be fulfilled on resourcequotas "loadtest": the object has been modified; please apply your changes to the latest version and try again'
readonly forbidden='Error from server (Forbidden): error when creating "STDIN": statefulsets.apps "postgres" is forbidden: exceeded quota: loadtest, requested: requests.cpu=16, used: requests.cpu=60, limited: requests.cpu=64'

# applies: the number of kubectl apply calls so far.
applies() { grep -c "^-n $ns apply " "$fake/kubectl.log" || true; }

reset_fake
printf '%s\n' "$race" >"$fake/apply-errors"
FAKE_APPLY_FAIL=nats.yaml run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with one quota race on nats.yaml exited $RC"
grep -qF 'kubectl apply of manifests/nats.yaml: the quota was updated under it (try 1 of 5); retrying in 3 s' "$tmp/out" ||
  fail "up's log does not name the retry of nats.yaml"
[ "$(cat "$fake/sleep.log" 2>/dev/null)" = 3 ] || fail "up did not wait 3 s exactly once before the retry: $(cat "$fake/sleep.log" 2>/dev/null)"
# Every apply of up went through once, but nats.yaml's, which the race refused once first, and no
# manifest went through twice.
[ "$(applies)" = "$(($(wc -l <"$fake/applies-ok.log") + 1))" ] ||
  fail "up made $(applies) applies, not the $(wc -l <"$fake/applies-ok.log") that went through and one retry"
twice=$(grep '^# ' "$fake/applies-ok.log" | cut -d: -f1 | sort | uniq -d)
[ -z "$twice" ] || fail "up applied ${twice//$'\n'/, } more than once"
[ "$(grep -c '^# nats.yaml:' "$fake/applied.yaml")" = 1 ] || fail "nats.yaml was not applied once after the race"
grep -q '^# dispatch.yaml:' "$fake/applied.yaml" || fail "up did not go on to the manifests after nats.yaml"
grep -q 'the copy is up' "$tmp/out" || fail "up did not finish after the retry"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the retried up exited $RC"
pass "up retries an apply refused by the quota race 3 s later, says so, and goes on"

reset_fake
printf '%s\n' "$forbidden" "$forbidden" >"$fake/apply-errors"
FAKE_APPLY_FAIL=postgres.yaml run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 1)) || fail "up with a quota refusal of postgres.yaml exited $RC, not 1"
grep -qF 'kubectl apply of manifests/postgres.yaml failed' "$tmp/out" || fail "up's failure does not name manifests/postgres.yaml"
grep -qF "$forbidden" "$tmp/out" || fail "up's failure does not show kubectl's error"
! grep -q 'retrying' "$tmp/out" || fail "up retried an apply error that is not the quota race"
[ ! -s "$fake/sleep.log" ] || fail "up waited before failing on an apply error that is not the quota race"
[ "$(applies)" = 2 ] || fail "up made $(applies) applies, not secrets.yaml.tmpl's and postgres.yaml's one"
! grep -q '^# nats.yaml:' "$fake/applied.yaml" || fail "up went on to nats.yaml after postgres.yaml failed"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed up exited $RC"
pass "up stops at once on an apply error other than the quota race, naming the manifest and showing the error"

reset_fake
printf '%s\n' "$race" "$race" "$race" "$race" "$race" "$race" >"$fake/apply-errors"
FAKE_APPLY_FAIL=nats.yaml run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 1)) || fail "up with six quota races on nats.yaml exited $RC, not 1"
grep -qF '(try 4 of 5); retrying in 3 s' "$tmp/out" || fail "up did not retry the fourth race"
! grep -qF '(try 5 of 5)' "$tmp/out" || fail "up retried after the fifth try"
grep -qF 'kubectl apply of manifests/nats.yaml failed' "$tmp/out" || fail "up's failure after five races does not name manifests/nats.yaml"
grep -qF "$race" "$tmp/out" || fail "up's failure after five races does not show kubectl's error"
[ "$(wc -l <"$fake/sleep.log")" = 4 ] || fail "up waited $(wc -l <"$fake/sleep.log") times, not 4, between five tries"
[ "$(applies)" = 7 ] || fail "up made $(applies) applies, not two manifests' and four retries"
[ "$(wc -l <"$fake/apply-errors")" = 1 ] || fail "up did not stop at the fifth try"
! grep -q '^# listener.yaml:' "$fake/applied.yaml" || fail "up went on to listener.yaml after five races on nats.yaml"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed up exited $RC"
pass "up stops after five quota races in a row on one manifest"
}

part_identity() {

# ---- (d2) Dispatch's identity at the copy's listener: up's refusals ---------------------------------

# A listener that does not take the role mark from Dispatch's token stops up, naming its answer.
for answer in $'{"error":"role is taken from Dispatch\'s own principal alone, and this request\'s credential proves no principal","expected":["role"]}\n403' \
  $'{"error":"unauthorized"}\n401'; do
  reset_fake
  FAKE_IDENTITY_ANSWER=$answer run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  ((RC == 1)) || fail "up whose listener answered ${answer##*$'\n'} to Dispatch's role-marked send exited $RC, not 1"
  grep -qF "the listener does not take a send's role mark from Dispatch's token" "$tmp/out" &&
    grep -qF "was answered ${answer##*$'\n'} ${answer%$'\n'*}" "$tmp/out" ||
    fail "up's refusal does not name the listener's ${answer##*$'\n'} answer"
  ! grep -q 'the copy is up' "$tmp/out" || fail "up said the copy is up after the listener refused Dispatch's role mark"
  [ "$(wc -l <"$fake/identity-probes")" = 1 ] ||
    fail "up sent Dispatch's role-marked send $(wc -l <"$fake/identity-probes") times to a listener that answered ${answer##*$'\n'}, not once"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the refused up exited $RC"
done
pass "up stops when the listener answers Dispatch's role-marked send 403 or 401, after one send, naming the answer"

# A listener rendered without ENVOY_DISPATCH_PRINCIPAL takes a send's source dispatch from no one,
# so it refuses every send Dispatch makes: up stops, naming the setting and why, and sends nothing.
reset_fake
FAKE_LISTENER_NO_PRINCIPAL=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 1)) || fail "up whose listener names no ENVOY_DISPATCH_PRINCIPAL exited $RC, not 1"
grep -qF "the listener names no ENVOY_DISPATCH_PRINCIPAL (kubectl -n $ns get deployment listener), so it takes a send's source dispatch from no one: it refuses every send Dispatch makes, and Dispatch sends no direct message through its send route (a message to a session no store of the listener knows still goes, as Dispatch publishes it itself)" "$tmp/out" ||
  fail "up's refusal of a listener that names no principal does not name the setting and why"
! grep -q 'the copy is up' "$tmp/out" || fail "up said the copy is up at a listener that names no principal"
[ ! -e "$fake/identity-probes" ] || fail "up sent Dispatch's role-marked send to a listener that names no principal"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the up refused for no principal exited $RC"
pass "up stops at a listener that names no Dispatch principal, naming the setting and why, and sends nothing"

# A listener still starting answers 503 (its readiness passes on /healthz's "starting"): up sends
# again 3 s later and goes on once it is taken.
reset_fake
printf '%s\n' '503 {"error":"service starting"}' >"$fake/identity-answers"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up whose listener answered 503 once before it took Dispatch's role mark exited $RC"
[ "$(wc -l <"$fake/identity-probes")" = 2 ] || fail "up did not send Dispatch's role-marked send again after a 503: $(cat "$fake/identity-probes")"
grep -qx 3 "$fake/sleep.log" || fail "up did not wait 3 s before it sent again: $(cat "$fake/sleep.log" 2>/dev/null)"
grep -q 'the copy is up' "$tmp/out" || fail "up did not finish once the listener took Dispatch's role mark"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the up with a starting listener exited $RC"
pass "up sends Dispatch's role-marked send again 3 s after a starting listener's 503, and goes on once it is taken"

# The identity check's rows on the fake clock (run_cluster_fake_clock): the check keeps its real
# 120 s bound (deadline clock_start + 120), costs no real second, and is judged by counts alone.
# identity_sends_span_the_bound WHAT: the check's sends were 41, at clock_start and after each of
# 40 waits of 3 s, and none came after its deadline.
identity_sends_span_the_bound() {
  local late probes
  late=$(awk -v d=$((clock_start + 120)) '$1 > d' "$fake/identity-probe-times" 2>/dev/null | tr '\n' ' ')
  [ -z "$late" ] || fail "up made Dispatch's role-marked send to $1 after the check's deadline, fake second $((clock_start + 120)): at $late"
  probes=$(wc -l <"$fake/identity-probes")
  ((probes == 41)) ||
    fail "up made Dispatch's role-marked send to $1 $probes times over the check's 120 s, not 41 (one at its start and one after each 3 s wait up to its deadline)"
  [ "$(grep -cx 3 "$fake/sleep.log" || true)" = 40 ] && [ "$(wc -l <"$fake/sleep.log")" = 40 ] ||
    fail "up waited '$(tr '\n' ' ' <"$fake/sleep.log" 2>/dev/null)' between its sends to $1, not 40 waits of 3 s"
}

# A listener that cannot read its issuer answers Dispatch's token 503 for as long as it cannot:
# up sends again every 3 s until IDENTITY_CHECK_SECONDS (120 s) have passed, then stops, naming
# the 503 as a listener still starting or one that cannot read its issuer.
reset_fake
FAKE_IDENTITY_ANSWER=$'{"error":"this identity token could not be checked; try again in a minute"}\n503' \
  run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 1)) || fail "up whose listener answered Dispatch's role-marked send 503 past the check's bound exited $RC, not 1"
grep -qF "the listener does not take a send's role mark from Dispatch's token" "$tmp/out" &&
  grep -qF 'was answered 503 {"error":"this identity token could not be checked; try again in a minute"}' "$tmp/out" &&
  grep -qF 'and a 503 for all of 120 s a listener still starting or one that cannot read its issuer' "$tmp/out" ||
  fail "up's refusal of a listener that answered 503 past the check's bound does not name the 503 as a listener still starting or one that cannot read its issuer: $(cat "$tmp/out")"
! grep -q 'the copy is up' "$tmp/out" || fail "up said the copy is up after the listener answered 503 past the check's bound"
identity_sends_span_the_bound 'a listener that kept answering 503'
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the up whose listener kept answering 503 exited $RC"
pass "up sends Dispatch's role-marked send again every 3 s while the listener answers 503, 41 sends over its 120 s bound and none after it, then stops, naming the 503 as a listener still starting or one that cannot read its issuer"

# A send that did not run (kubectl's or curl's error) wrote nothing: up makes it again 3 s later
# and goes on once it is answered, and stops once sends that do not run outlast the check's bound,
# naming the bound.
reset_fake
printf '%s\n' 'EXIT curl: (7) Failed to connect to listener port 8080 after 0 ms: Couldn'"'"'t connect to server' >"$fake/identity-answers"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up whose first identity send did not run exited $RC, not 0: it gave up on a send that wrote nothing"
[ "$(wc -l <"$fake/identity-probes")" = 2 ] ||
  fail "up made Dispatch's role-marked send $(wc -l <"$fake/identity-probes") times after one that did not run, not 2"
[ "$(cat "$fake/sleep.log" 2>/dev/null)" = 3 ] || fail "up did not wait 3 s once before it sent again: $(cat "$fake/sleep.log" 2>/dev/null)"
grep -qF "the check of Dispatch's identity at the listener did not run in dispatch-5d9c (kubectl's or curl's words above); trying again in 3 s" "$tmp/out" &&
  grep -qF 'curl: (7) Failed to connect to listener port 8080' "$tmp/out" ||
  fail "up did not show curl's words and say it sends again: $(cat "$tmp/out")"
grep -q 'the copy is up' "$tmp/out" || fail "up did not finish once the send ran and the listener took Dispatch's role mark"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the up whose first identity send did not run exited $RC"
reset_fake
FAKE_IDENTITY_ANSWER=$'curl: (28) Operation timed out after 10002 milliseconds with 0 bytes received\nEXIT' \
  run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 1)) || fail "up whose identity sends never ran exited $RC, not 1"
grep -qF "the check of Dispatch's identity at the listener did not run in dispatch-5d9c within 120 s (kubectl's or curl's words above)" "$tmp/out" ||
  fail "up's refusal after identity sends that never ran does not name the check's bound: $(cat "$tmp/out")"
! grep -q 'the copy is up' "$tmp/out" || fail "up said the copy is up although no identity send ran"
identity_sends_span_the_bound 'a listener no send reached'
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the up whose identity sends never ran exited $RC"
pass "up makes an identity send that did not run again 3 s later and goes on once it runs; sends that never run stop it after 41 tries over its 120 s bound, naming the bound"
}

part_units() {

# A listener built before role marks reads no mark and refuses the send's missing target: it
# admitted Dispatch's token, and up goes on, saying so.
reset_fake
printf '%s\n' '400 {"error":"target_session is required","expected":["target_session"]}' >"$fake/identity-answers"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up whose listener reads no role mark and admitted Dispatch's token exited $RC"
grep -qF "the listener admits Dispatch's token (system:serviceaccount:$ns:default, issued by http://oidc-issuer.$ns.svc:8080); its build reads no send's role mark" "$tmp/out" ||
  fail "up did not say the listener admits Dispatch's token and reads no role mark"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the up with a listener that reads no role mark exited $RC"
pass "up goes on at a listener built before role marks that admits Dispatch's token, and says it reads no mark"

# A mint that fails, or answers a token of another shape, stops up before any manifest.
for case_ in fail shape; do
  reset_fake
  if [ "$case_" = fail ]; then
    FAKE_LOADGEN_FAIL=oidc-mint run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint failed, so the copy has no token issuer for its listener"
  else
    FAKE_MINT_TOKEN=not-a-token run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
    ! grep -qF not-a-token "$tmp/out" || fail "up's refusal of the minted token repeats it"
  fi
  ((RC == 1)) || fail "up with a mint that $case_ exited $RC, not 1"
  grep -qF "$want" "$tmp/out" || fail "up's refusal of a mint that $case_ does not say: $want"
  # The lock is the one thing up creates before the mint.
  ! grep -q "^-n $ns apply " "$fake/kubectl.log" && [ ! -s "$fake/applied.yaml" ] || fail "up applied a manifest after a mint that $case_"
  mint_run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
  [ -d "$mint_run_dir/tmp" ] && [ -z "$(find "$mint_run_dir/tmp" -name 'account-token.*')" ] ||
    fail "up left the file for Dispatch's minted token in $mint_run_dir/tmp after a mint that $case_"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the up whose mint $case_ exited $RC"
done
pass "up stops before any manifest when loadgen oidc-mint fails or answers a token of another shape, leaving no answer file"

# A loadgen that answers no oidc-mint -sub (one from before oidc-mint, as a prebuilt one can be) is
# refused before the lock: after it, up would stop at the mint with the lock taken.
reset_fake
FAKE_LOADGEN_NO_MINT=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 1)) || fail "up with a loadgen that answers no oidc-mint exited $RC, not 1"
grep -qF "answers no 'oidc-mint -sub <subject>=<file>', which mints the copy's token issuer once the lock is taken" "$tmp/out" ||
  fail "up's refusal of a loadgen that answers no oidc-mint does not say so"
[ "$(cat "$fake/mint-help.log" 2>/dev/null)" = "oidc-mint -h" ] || fail "up did not ask the loadgen for oidc-mint -h once: $(cat "$fake/mint-help.log" 2>/dev/null)"
[ ! -f "$fake/lock.json" ] && no_create || fail "up took the lock or created something before it refused a loadgen that answers no oidc-mint"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 2 \( -name '.checker.*' -o -name '.build-src.*' \))" ] ||
  fail "up left its scratch directory after it refused a loadgen that answers no oidc-mint"
pass "up refuses, before it takes the lock or creates anything, a loadgen that answers no oidc-mint -sub, leaving no scratch directory"

# A run that a cluster.sh from before the copy's own issuer started: its state.json holds the
# cluster's https issuer and no oidc_key or account token, so none of its manifests renders. db-size
# and redeploy refuse it before they change anything (no scale, no apply, state.json as it was),
# naming down and then up.
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
old_state=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/state.json
jq '.oidc_issuer = "https://container.googleapis.com/v1/projects/p/locations/l/clusters/c" | del(.oidc_key, .secrets.account_token)' \
  "$old_state" >"$tmp/old-state.json"
cat -- "$tmp/old-state.json" >"$old_state"
rm -f -- "$tmp/old-state.json"
old_state_before=$(cat -- "$old_state")
for sub in db-size redeploy; do
  case $sub in
  db-size) old_args=(db-size --namespace "$ns" 4 15Gi) ;;
  redeploy) old_args=(redeploy --namespace "$ns" --dispatch-commit "$commit_ok") ;;
  esac
  mark=$(own_calls_mark)
  run_cluster "${old_args[@]}"
  ((RC == 1)) || fail "$sub of a run whose state.json holds no oidc_key exited $RC, not 1"
  grep -qF "$sub: run $(jq -r .run "$old_state")'s state.json holds no oidc_key" "$tmp/out" &&
    grep -qF "Nothing was changed. Take it down and start a new run: cluster.sh down --namespace $ns, then cluster.sh up" "$tmp/out" ||
    fail "$sub's refusal of a run whose state.json holds no oidc_key does not name down then up: $(cat "$tmp/out")"
  writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (scale|apply|create|delete) " || true)
  [ -z "$writes" ] || fail "$sub changed the copy before it refused a run whose state.json holds no oidc_key: $writes"
  [ "$(cat -- "$old_state")" = "$old_state_before" ] || fail "$sub rewrote state.json before it refused a run whose state.json holds no oidc_key"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the run whose state.json holds no oidc_key exited $RC"
pass "db-size and redeploy refuse a run whose state.json a cluster.sh from before the copy's own issuer wrote, before any scale, apply or state change, naming down then up"

# ---- (e) templates ---------------------------------------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  digest=sha256:$(printf '%064d' 7)
  values=(NAMESPACE=loadtest RUN_ID=lt-20261028t120000-abcd STORAGE_CLASS=premium-rwo DISPATCH_NAME=dispatch DISPATCH_ROLE=dispatch DISPATCH_BUILD= "DISPATCH_COMMAND=[/usr/local/bin/envoy-dispatch]"
    "OIDC_ISSUER=http://oidc-issuer.$ns.svc:8080"
    "ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest" "LISTENER_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest"
    "PG_IMAGE=mirror.gcr.io/pgvector/pgvector@$digest" "SOCAT_IMAGE=mirror.gcr.io/alpine/socat@$digest"
    "RUNNER_IMAGE=mirror.gcr.io/library/debian@$digest")
  mapfile -t -O "${#values[@]}" values < <(pg_tier 16 60 | jq -r '"PG_TIER=\(.tier)", "PG_CPU=\(.cpu)", "PG_MEMORY=\(.memory)",
    (.settings | to_entries[] | "PG_\(.key | ascii_upcase)=\(.value)")')
  values+=(PG_VOLUME=100Gi NATS_CLAIM=114Gi DISPATCH_MEMORY=32Gi "PG_PASSWORD=$(random_hex 24)" "DISPATCH_TOKEN=$(random_hex 32)" "LISTENER_TOKEN=$(random_hex 32)" "SIGNING_KEY=$(random_hex 32)"
    "STUB_CHAT_KEY=$(random_hex 32)" "SIGN_IN_CLIENT_SECRET=$(random_hex 32)" SIGN_IN_ISSUER_IP=10.96.0.77 "STUB_BROKER_KEY=$(random_hex 32)" LEGION_STATE_TOKEN_URLS=
    "ACCOUNT_JWT=fake-jose-header.fake-claims.fake-signature" "OIDC_KEY_ID=$(printf 'k%.0s' {1..43})"
    "OIDC_KEY_X=$(printf 'x%.0s' {1..43})" "OIDC_KEY_Y=$(printf 'y%.0s' {1..43})"
    "DSN_HOST=postgres.loadtest.svc" DSN_PORT=5432 DSN_LOGIN_SECRET=postgres-credentials DSN_SSLMODE=disable
    DSN_INSTANCE=postgres DSN_DBNAME=dispatch DATABASE_URL_KEY=DATABASE_URL PG_COMPUTE_CLASS=dispatch-scratch-db
    DISPATCH_SERVICE=dispatch DISPATCH_API=true DISPATCH_ROLES= DISPATCH_CPU=16 DISPATCH_REPLICAS=0 DISPATCH_MIGRATE_STEP=
    READY_PATH=/healthz GRACE_SECONDS=35 PRESTOP_SECONDS=5 MIGRATE_NAME=migrate-dispatch MIGRATE_DEADLINE=1800)
  for setting in "${POOL_SETTINGS[@]}"; do
    values+=("$setting=")
  done
  manifests=(secrets.yaml.tmpl postgres.yaml nats.yaml oidc-issuer.yaml listener.yaml dispatch.yaml runner.yaml stub-identity.yaml)
  values+=("OMP_SESSION=$session_id")
  for m in "${manifests[@]}"; do
    out=$(render_manifest "$MANIFESTS/$m" "${values[@]}") || fail "$m did not render"
    ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "$m keeps a placeholder once rendered"
    if grep -E '^[[:space:]]*image:' <<<"$out" | grep -vqE '@sha256:[0-9a-f]{64}$'; then
      fail "$m names an image not by digest"
    fi
  done
  # Each pool size setting up's --<role>-pools takes renders as an env line of its own in the
  # Deployment and in its migrate Job, and one the run leaves unset renders in neither.
  for setting in "${POOL_SETTINGS[@]}"; do
    for m in dispatch.yaml dispatch-migrate.yaml; do
      out=$(render_manifest "$MANIFESTS/$m" "$setting=7" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") ||
        fail "$m did not render with $setting=7"
      grep -qxF "            - {name: $setting, value: \"7\"}" <<<"$out" || fail "$m renders no env line of $setting, which up's --<role>-pools takes"
      out=$(render_manifest "$MANIFESTS/$m" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render"
      ! grep -qF "$setting" <<<"$out" || fail "$m renders $setting for a run that sets none"
    done
  done
  # The Legion bearers' bindings render for each project bound to the Legion stand-in's Service, in
  # Dispatch and its migrate Job alike, are left out of a run that binds none, and a binding to any
  # other URL, production's daemon's among them, is refused. (A value given before values' empty
  # one is substituted before that one's delete of the line.)
  for m in dispatch.yaml dispatch-migrate.yaml; do
    out=$(render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782" \
      "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render with the Legion bindings"
    grep -qxF "            - {name: DISPATCH_LEGION_STATE_TOKEN_URLS, value: \"LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782\"}" <<<"$out" ||
      fail "$m renders no binding of each project's bearer to the Legion stand-in"
    out=$(render_manifest "$MANIFESTS/$m" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render"
    ! grep -qF DISPATCH_LEGION_STATE_TOKEN_URLS <<<"$out" || fail "$m renders Legion bindings for a run that binds none"
    ! (render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://legion.legion.svc:13370" \
      "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") >/dev/null 2>&1 || fail "$m rendered a Legion bearer bound to a URL other than the stand-in's"
  done
  # The merge window's stand-in runs with its sample's mounted file, or at its fallback with the
  # words that state production's record lacks the day; a sample anywhere else, and words a manifest
  # cannot carry, are refused.
  local mw_why="the test's worker has no record of the day"
  out=$(render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-latency=1s" "STUB_MERGE_WINDOW_NO_RECORD=$mw_why" "${values[@]}") ||
    fail "stub-merge-window.yaml did not render at its fallback"
  [ "$(grep -A4 -x '          args:' <<<"$out")" = "$(printf '          args:\n            - stub-merge-window\n            - -listen=:8780\n            - "-latency=1s"\n            - "-no-record=%s"' "$mw_why")" ] ||
    fail "stub-merge-window.yaml does not run the stand-in at its fallback with the no-record words: $(grep -A4 'args:' <<<"$out")"
  out=$(render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-sample=$STUB_MERGE_WINDOW_SAMPLE_PATH" "STUB_MERGE_WINDOW_NO_RECORD=" "${values[@]}") ||
    fail "stub-merge-window.yaml did not render with its sample"
  [ "$(grep -A4 -x '          args:' <<<"$out")" = "$(printf '          args:\n            - stub-merge-window\n            - -listen=:8780\n            - "-sample=%s"\n          volumeMounts:' "$STUB_MERGE_WINDOW_SAMPLE_PATH")" ] ||
    fail "stub-merge-window.yaml does not run the stand-in on its sample alone: $(grep -A4 'args:' <<<"$out")"
  ! (render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-sample=/tmp/sample.json" "STUB_MERGE_WINDOW_NO_RECORD=" "${values[@]}") >/dev/null 2>&1 ||
    fail "stub-merge-window.yaml rendered the stand-in with a sample outside its mounted file"
  ! (render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-latency=1s" 'STUB_MERGE_WINDOW_NO_RECORD=a "quoted" why' "${values[@]}") >/dev/null 2>&1 ||
    fail "stub-merge-window.yaml rendered no-record words holding a quote"
  grep -q 'shared_buffers=20480MB' <(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") ||
    fail "postgres.yaml does not carry db-custom-16-61440's shared_buffers"
  # The Postgres pod selects the ComputeClass by name, and a run that names none selects none.
  grep -qx '        cloud.google.com/compute-class: "dispatch-scratch-db"' <(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") ||
    fail "postgres.yaml does not select the ComputeClass dispatch-scratch-db"
  ! grep -q 'cloud.google.com/compute-class' <(render_manifest "$MANIFESTS/postgres.yaml" PG_COMPUTE_CLASS= "${values[@]}") ||
    fail "postgres.yaml selects a ComputeClass for a run that names none"
  # Every pod a manifest makes, each Job's included, is one the cluster autoscaler may not evict to
  # scale a node down: an evicted pod ends the run it belongs to.
  evictable=$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | grep -v ' "false"$' || true)
  [ "$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | wc -l)" -ge 12 ] ||
    fail "the safe-to-evict census read fewer pods than the manifests make: $(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | tr '\n' ' ')"
  [ -z "$evictable" ] || fail "a pod the manifests make does not carry cluster-autoscaler.kubernetes.io/safe-to-evict: \"false\": $(tr '\n' ' ' <<<"$evictable")"
  # The restore Job: the restore identity's ServiceAccount, the dump's prefix alone (only-dir, its
  # colons kept) read-only through the Cloud Storage FUSE CSI driver, the Postgres image by digest,
  # the role label restore on the Job and its pod (by which the run finds and deletes it), and no
  # placeholder left.
  out=$(render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 \
    DUMP_BUCKET=example-dump-bucket DUMP_PREFIX=dumps/2026-12-19T03:00:00Z "${values[@]}") || fail "restore.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "restore.yaml keeps a placeholder once rendered"
  for want in 'serviceAccountName: dispatch-copy-restore' 'driver: gcsfuse.csi.storage.gke.io' \
    'bucketName: example-dump-bucket' 'mountOptions: "implicit-dirs,only-dir=dumps/2026-12-19T03:00:00Z"' \
    'gke-gcsfuse/volumes: "true"' "image: mirror.gcr.io/pgvector/pgvector@$digest" 'activeDeadlineSeconds: 86400'; do
    grep -qF -- "$want" <<<"$out" || fail "restore.yaml does not carry '$want'"
  done
  [ "$(grep -c 'readOnly: true' <<<"$out")" = 2 ] || fail "restore.yaml does not mount the dump read-only, in the pod and the CSI volume"
  [ "$(grep -cx '        dispatch-loadtest/role: restore' <<<"$out")" = 1 ] || fail "the restore Job's pod template carries no role label restore"
  ! (render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 \
    DUMP_BUCKET=example-dump-bucket DUMP_PREFIX=dumps/a,uid=0 "${values[@]}") >/dev/null 2>&1 ||
    fail "restore.yaml took a DUMP_PREFIX holding a comma, which would add a mount option"
  # The session label: with a session, each of the seven pods the manifests make carries it, in
  # double quotes, and no other object does; with an empty one no line holds the label. A label
  # value YAML would read as a number is written as a string, and one that is no label value (a
  # character outside them, a dash at an end, 64 characters) is refused, naming it.
  # render_all VALUES...: every manifest rendered with VALUES, as one stream of documents.
  render_all() {
    local m
    for m in "${manifests[@]}"; do
      render_manifest "$MANIFESTS/$m" "$@" && printf -- '---\n'
    done
  }
  rendered=$(render_all "${values[@]}") || fail "the manifests did not render with a session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
    fail "the pods the manifests make do not each carry the session in double quotes: $(pod_sessions <<<"$rendered")"
  [ "$(grep -c 'theorem.dev/omp-session' <<<"$rendered")" = 7 ] ||
    fail "the session label is on an object that is no pod: $(grep -n 'theorem.dev/omp-session' <<<"$rendered")"
  nosession=()
  for kv in "${values[@]}"; do
    [[ $kv == OMP_SESSION=* ]] || nosession+=("$kv")
  done
  rendered=$(render_all "${nosession[@]}" OMP_SESSION=) || fail "the manifests did not render with an empty session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with -)" ] && ! grep -q 'theorem.dev/omp-session' <<<"$rendered" ||
    fail "a manifest rendered with an empty session still holds the session label: $(grep -n 'theorem.dev/omp-session' <<<"$rendered")"
  grep -qxF '        theorem.dev/omp-session: "123"' <(render_manifest "$MANIFESTS/runner.yaml" "${nosession[@]}" OMP_SESSION=123) ||
    fail "runner.yaml does not write a session of digits in double quotes"
  (render_manifest "$MANIFESTS/runner.yaml" "${nosession[@]}" "OMP_SESSION=$(printf 'a%.0s' {1..63})") >/dev/null 2>&1 ||
    fail "render refused a session of 63 characters, the most a label value holds"
  for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
    refusal=$( (render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" "OMP_SESSION=$bad") 2>&1) &&
      fail "render accepted the session '$bad', which is no label value"
    [[ $refusal == *"OMP_SESSION value '$bad' is not a valid label_value"* ]] ||
      fail "render's refusal of the session '$bad' does not name it: $refusal"
  done
  if (render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim) 2>/dev/null; then
    fail "render accepted an image given by tag"
  fi
  if (render_manifest "$MANIFESTS/runner.yaml" NAMESPACE=loadtest) 2>/dev/null; then
    fail "render accepted a manifest with placeholders left"
  fi
  # The listener's issuer is the copy's own, inside the namespace: the cluster's, which no pod of
  # the copy can reach, is refused, and so is a token or a key of another shape, the token without
  # its value in the refusal.
  if (render_manifest "$MANIFESTS/listener.yaml" "${values[@]}" \
    OIDC_ISSUER=https://container.googleapis.com/v1/projects/example-project/locations/us-west1/clusters/example) 2>/dev/null; then
    fail "render accepted a listener issuer outside the namespace"
  fi
  # Another namespace's issuer, of the same shape, is refused too: the listener would verify against
  # keys outside the copy's namespace.
  refusal=$( (render_manifest "$MANIFESTS/listener.yaml" "${values[@]}" OIDC_ISSUER=http://oidc-issuer.kube-system.svc:8080) 2>&1) &&
    fail "render accepted another namespace's issuer, http://oidc-issuer.kube-system.svc:8080"
  [[ $refusal == *"OIDC_ISSUER value 'http://oidc-issuer.kube-system.svc:8080' is not a valid issuer"* ]] ||
    fail "render's refusal of another namespace's issuer does not name it: $refusal"
  if (render_manifest "$MANIFESTS/oidc-issuer.yaml" "${values[@]}" "OIDC_KEY_X=x'y") 2>/dev/null; then
    fail "render accepted a key coordinate that is not 43 base64url characters"
  fi
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'ACCOUNT_JWT=a.b.c|x') 2>&1) &&
    fail "render accepted an account token that is not three base64url segments"
  [[ $refusal == *"ACCOUNT_JWT value '<redacted>' is not a valid jwt"* && $refusal != *'a.b.c|x'* ]] ||
    fail "render's refusal of an account token does not name it redacted: $refusal"
)
pass "every manifest renders with no placeholder left and every image by digest; a tag, a missing value, an issuer outside the namespace or of another namespace, a key or token of another shape and a session that is no label value are refused, the token redacted; the seven pods carry the session label in double quotes and no other object does, and with an empty session none does"

# ---- (ii) the session label on the copy's pods ------------------------------------------------------

# up under a session: OMP_SESSION_ID is set but empty (a host whose session has no id yet), so the
# session is DISPATCH_SESSION_ID's, the next one, and not PI_SESSION_ID's, the last.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-session
OMP_SESSION_ID="" DISPATCH_SESSION_ID=$session_id PI_SESSION_ID=$other_session run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up under a session exited $RC: $(tail -5 "$tmp/out")"
session_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
[ "$(jq -r .session "$session_dir/state.json")" = "$session_id" ] ||
  fail "state.json does not record the session that ran up: $(jq -c .session "$session_dir/state.json")"
[ "$(grep -c "theorem.dev/omp-session" "$tmp/out")" = 1 ] &&
  grep -qF "the copy's pods carry theorem.dev/omp-session=$session_id (DISPATCH_SESSION_ID)" "$tmp/out" ||
  fail "up did not name the session its pods carry, and its variable, in one note: $(grep 'omp-session' "$tmp/out")"
[ "$(pod_sessions "$fake/applied.yaml" "$fake/created.yaml" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
  fail "the pods up applied and created do not each carry the session that ran up: $(pod_sessions "$fake/applied.yaml" "$fake/created.yaml")"
# The pods a later command of the run makes carry the session up recorded, whoever runs it:
# db-size's Postgres under another session, and redeploy's Dispatch under none.
: >"$fake/applied.yaml"
echo '400000 100000' >"$fake/cpu.max"
OMP_SESSION_ID=$other_session run_cluster db-size --namespace "$ns" 4 15Gi
((RC == 0)) || fail "db-size under another session exited $RC: $(tail -5 "$tmp/out")"
run_cluster redeploy --namespace "$ns" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "redeploy exited $RC: $(tail -5 "$tmp/out")"
[ "$(pod_sessions "$fake/applied.yaml" | LC_ALL=C sort)" = "$(printf '%s "%s"\n' Deployment/dispatch "$session_id" StatefulSet/postgres "$session_id")" ] ||
  fail "the pods db-size and redeploy applied do not carry the session that ran up: $(pod_sessions "$fake/applied.yaml")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the run under a session exited $RC"

# up under no session: one note says so, state.json records session null, and no pod is labelled.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-nosession
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up under no session exited $RC: $(tail -5 "$tmp/out")"
[ "$(grep -c "theorem.dev/omp-session" "$tmp/out")" = 1 ] &&
  grep -qF "none of OMP_SESSION_ID, DISPATCH_SESSION_ID and PI_SESSION_ID is set, so the copy's pods carry no theorem.dev/omp-session label" "$tmp/out" ||
  fail "up under no session did not say so in one note: $(grep 'omp-session' "$tmp/out")"
jq -e '.session == null' "$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/state.json" >/dev/null ||
  fail "state.json of a run under no session does not record session null"
[ "$(pod_sessions "$fake/applied.yaml" "$fake/created.yaml" | LC_ALL=C sort)" = "$(pods_with -)" ] &&
  ! grep -q 'theorem.dev/omp-session' "$fake/applied.yaml" "$fake/created.yaml" ||
  fail "up under no session labelled a pod with a session: $(grep -n 'theorem.dev/omp-session' "$fake/applied.yaml" "$fake/created.yaml")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the run under no session exited $RC"

# up refuses a session that is no Kubernetes label value, the first set one, before it creates or
# builds anything, although a later variable holds a good one.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-badsession
for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
  OMP_SESSION_ID=$bad DISPATCH_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  ((RC != 0)) || fail "up accepted OMP_SESSION_ID '$bad', which is no Kubernetes label value"
  grep -qF "up: OMP_SESSION_ID '$bad' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit)" "$tmp/out" ||
    fail "up's refusal of OMP_SESSION_ID '$bad' does not name the variable and the rule: $(cat "$tmp/out")"
  checker_refused "OMP_SESSION_ID '$bad'"
done
pass "up labels each pod it applies and creates with the first session of OMP_SESSION_ID, DISPATCH_SESSION_ID and PI_SESSION_ID set, named in one note and kept in state.json, and db-size's and redeploy's pods carry it under another session or none; under no session one note says so and no pod is labelled; a session that is no label value is refused, naming its variable, before anything is created or built"

# ---- (f) a restart between the two reads ------------------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run lt-20261028t120000-abcd
  dir=$tmp/restart-step
  mkdir -p "$dir"
  write_pods 0
  container_snapshot "$dir/before.tsv"
  write_pods 1 OOMKilled
  container_snapshot "$dir/after.tsv"
  crash_check "$dir/before.tsv" "$dir/after.tsv" "$dir" 2>/dev/null
  jq -e '(.reasons | length) == 1 and .reasons[0].kind == "restart" and .reasons[0].role == "dispatch"
    and (.reasons[0].detail | test("restartCount 0 -> 1") and test("OOMKilled"))' "$dir/step-failed.json" >/dev/null ||
    fail "step-failed.json does not hold the restart: $(cat "$dir/step-failed.json" 2>/dev/null)"
  record_failure "$dir" loadgen_exit "" "loadgen run ended with exit status 1" 2>/dev/null
  jq -e '(.reasons | map(.kind)) == ["restart", "loadgen_exit"]' "$dir/step-failed.json" >/dev/null ||
    fail "a second reason did not keep the first"
)
pass "a restart between the before and after container reads writes step-failed.json kind restart"

# ---- (g) the sampler --------------------------------------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  # shellcheck disable=SC2030 # this root stays in (g)'s subshell; (i) sources cluster.sh in its own
  LOADTEST_CLUSTER_ROOT=$tmp/root-sampler
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run lt-20261028t120000-abcd
  mkdir -p "$RUN_DIR/tmp"
  write_pods 0
  out=$RUN_DIR/cgroup.jsonl
  FAKE_EXEC_FAIL=1 sample_role_once dispatch "$out"
  [ "$(wc -l <"$out")" = 1 ] || fail "a failed exec wrote $(wc -l <"$out") lines, not 1"
  jq -e '.role == "dispatch" and .pod == "dispatch-5d9c" and .container == "envoy-dispatch" and (.error | test("container not found"))
    and .usage_usec == null and .throttled_usec == null and .memory_current == null and .inactive_file == null' "$out" >/dev/null ||
    fail "the failed exec's line is not an error line with no number: $(cat "$out")"
  : >"$out"
  FAKE_SAMPLE=1 sample_role_once nats-1 "$out"
  head -n1 "$out" | jq -e '.role == "nats-1" and .pod == "nats-1" and .container == "nats" and .usage_usec == 123456
    and .throttled_usec == 0 and .cpu_max == "1600000 100000" and .memory_current == 1048576 and .inactive_file == 4096
    and .error == "" and (.at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}\\.[0-9]{6}Z$"))' >/dev/null ||
    fail "the sampler's numeric line is wrong: $(head -n1 "$out")"
  tail -n1 "$out" | jq -e '.error != "" and .usage_usec == null' >/dev/null || fail "the end of an exec stream wrote no error line"
)
pass "the sampler writes an error line with no number when its exec fails, and a numeric line when it reads"

# ---- (g2) a runner job's credential directory ----------------------------------------------------

# The runner's own scripts (RUNNER_CREDENTIALS, RUNNER_SECRETS_CLEANUP), run here under dash, the
# runner image's sh, against a directory under this test's own root standing in for /work/secrets.
# Without dash this section cannot run them as the runner does, so it fails naming dash rather than
# blaming the scripts for a 127.
command -v dash >/dev/null ||
  fail "(g2) needs dash, the runner image's sh, to run the runner's credential scripts as the runner does; install dash (Debian and Ubuntu: apt-get install dash)"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  secrets_root=$tmp/secrets-work/secrets
  creds=$'agent-token\nlistener-token\npostgres://dispatch:pw@postgres/dispatch'
  # Two starts of one job name -- this command's, or another command's of the same run -- are
  # given two directories, so neither's end removes the other's credentials.
  endpoints seed
  first=$JOB_SECRETS
  endpoints seed
  [[ $first == /work/secrets/seed.* && $JOB_SECRETS == /work/secrets/seed.* && $first != "$JOB_SECRETS" ]] ||
    fail "two starts of the job seed were given the directories $first and $JOB_SECRETS, not one of their own each"
  # A start claims its directory with one mkdir: given one that is there, it writes nothing into
  # it, removes nothing of it and ends with 1, so its job is never started.
  mkdir -p "$secrets_root/seed.taken"
  printf 'keep\n' >"$secrets_root/seed.taken/dispatch-token"
  rc=0
  # shellcheck disable=SC2016 # expanded by dash
  dash -c 'secrets=$1; '"$RUNNER_CREDENTIALS"'; echo started' sh "$secrets_root/seed.taken" <<<"$creds" >"$tmp/claim.out" 2>&1 || rc=$?
  ((rc == 1)) || fail "a start given a directory that is there ended with $rc, not 1"
  [ "$(cat "$secrets_root/seed.taken/dispatch-token")" = keep ] || fail "a start wrote into a directory another start holds"
  ! grep -q started "$tmp/claim.out" || fail "a start whose claim failed went on to start its job"
  # The shell that waits on a job -- in the foreground, as replay_checksum's, or with the job in
  # the background, as runner_start's -- removes the directory on a TERM or a HUP of its own, on
  # which dash otherwise ends without running its EXIT trap, and so does a foreground one on an
  # INT, which reaches a foreground shell, one not started ignoring it (env --default-signal gives
  # that shell INT back, which bash's background job here would start ignoring).
  #
  # The job is a stand-in that holds until this case opens its gate, a FIFO the case holds open:
  # it reads one line of it, and then writes `kept` or `gone` beside the directory, as it finds the
  # directory then. So the signal always lands while the job runs, however slow the box, and the
  # job is let go only once the signal has been sent.
  # credentials_written DIR PID: whether the shell PID wrote its last credential, pg-url, into
  # DIR, for wait_for; a shell that ended never will.
  # shellcheck disable=SC2317 # wait_for calls it by name
  credentials_written() {
    [ -f "$1/pg-url" ] && return 0
    kill -0 "$2" 2>/dev/null || wait_impossible="the shell (pid $2) ended before it wrote $1/pg-url"
    return 1
  }
  # shellcheck disable=SC2016 # expanded by dash, and by the job's sh
  for case in foreground:TERM foreground:HUP foreground:INT detached:TERM detached:HUP detached:INT; do
    wrapper=${case%:*} sig=${case#*:}
    dir=$secrets_root/job-$wrapper-$sig
    start_cmd=(dash)
    case $wrapper in
      foreground)
        script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; '"$RUNNER_SECRETS_CLEANUP"'"$@"'
        start_cmd=(env --default-signal=INT dash)
        ;;
      detached) script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; trap - HUP INT TERM; '"$RUNNER_SECRETS_CLEANUP"'"$@" & wait $!' ;;
    esac
    gate=$tmp/gate-$wrapper-$sig
    mkfifo "$gate"
    exec {gate_fd}<>"$gate"
    "${start_cmd[@]}" -c "$script" sh "$dir" \
      sh -c 'read -r _ <"$1"; if [ -d "$2" ]; then echo kept; else echo gone; fi >"$3"' job "$gate" "$dir" "$dir.job" \
      <<<"$creds" &
    pid=$!
    wait_for "the $wrapper shell to write its job's credentials into $dir" credentials_written "$dir" "$pid"
    [ "$(perm_bits "$dir")" = 700 ] && [ "$(stat -c %a "$dir/pg-url")" = 600 ] ||
      fail "the $wrapper shell's directory is mode $(perm_bits "$dir") and its pg-url $(stat -c %a "$dir/pg-url"), not 700 and 600"
    kill -"$sig" "$pid"
    printf 'go\n' >&"$gate_fd"
    exec {gate_fd}>&-
    rc=0
    wait "$pid" || rc=$?
    if [ "$case" = detached:INT ]; then
      # A background job of a non-interactive sh ignores INT, the runner's detached wait shell as
      # much as this one, so an INT ends neither it nor its job: the job, let go after the INT,
      # finds the directory still there, and the shell ends with the job's own 0, where an INT it
      # took would have ended it with 130, or 143 through its trap.
      ((rc == 0)) || fail "the detached shell given an INT ended with $rc, not its job's 0: the INT ended it"
      [ "$(cat "$dir.job" 2>/dev/null)" = kept ] ||
        fail "the detached shell's job, let go after the INT, found its credentials '$(cat "$dir.job" 2>/dev/null)', not kept: the INT removed them while the job ran"
    else
      ((rc == 143)) || fail "the $wrapper shell ended with $rc on a $sig, not 143"
    fi
    [ ! -e "$dir" ] || fail "the $wrapper shell left its job's credentials in $dir after a $sig"
  done
)
pass "two starts of one runner job name get directories of their own, a start never writes into or removes one it did not claim, and the shell that waits on a job removes its directory on a TERM or a HUP, and a foreground one on an INT, while an INT leaves a detached one running until its job ends"

# ---- (h) nats.yaml against a fresh render of the vendored chart ---------------------------------

# A copy of render-nats.sh's tree, at the repository paths cluster.sh reads, whose vendored chart
# has its last byte changed. render-nats.sh refuses that archive before it fetches a helm, so this
# half needs no network: the copy's .github/scripts/fetch-ci-tool.sh is a stand-in that records
# any call, and the helm first on its PATH answers another version than HELM pins, so a render
# that went on would fetch one.
# shellcheck disable=SC2031 # (e) to (g) source cluster.sh in subshells; its here and tmp stay there
(
  version=$(sed -n 's/^CHART_VERSION=//p' "$here/render-nats.sh")
  want=$(sed -n 's/^CHART_SHA256=//p' "$here/render-nats.sh")
  tree=$tmp/render-tree
  mkdir -p "$tree/packages/envoy/loadtest/cluster" "$tree/.github/scripts" "$tmp/render-old-helm"
  tree=$(cd -- "$tree" && pwd -P) # Match the directory spelling in render-nats.sh's refusal.
  cluster_dir=$tree/packages/envoy/loadtest/cluster
  chart=$cluster_dir/nats-$version.tgz
  cp -- "$here/../common.sh" "$tree/packages/envoy/loadtest/"
  cp -- "$here/cluster.sh" "$here/render-nats.sh" "$here/nats-values.yaml" "$here/nats-$version.tgz" "$cluster_dir/"
  printf '#!/bin/sh\nprintf "%%s\\n" "$*" >>"%s"\nexit 1\n' "$tmp/render-fetch.log" >"$tree/.github/scripts/fetch-ci-tool.sh"
  printf '#!/bin/sh\necho v0.0.0\n' >"$tmp/render-old-helm/helm"
  chmod +x "$tree/.github/scripts/fetch-ci-tool.sh" "$tmp/render-old-helm/helm"
  vendored=$(sha256sum -- "$chart" | cut -d' ' -f1)
  [ "$vendored" = "$want" ] || fail "nats-$version.tgz has sha256 $vendored, not render-nats.sh's CHART_SHA256 '$want'"
  size=$(wc -c <"$chart")
  byte='\000'
  [ "$(tail -c1 "$chart" | od -An -tu1 | tr -d ' ')" != 0 ] || byte='\001'
  printf '%b' "$byte" | dd of="$chart" bs=1 seek=$((size - 1)) conv=notrunc status=none
  got=$(sha256sum -- "$chart" | cut -d' ' -f1)
  [ "$got" != "$want" ] || fail "the chart with its last byte changed still has sha256 $want"
  ! PATH=$tmp/render-old-helm:$PATH bash "$cluster_dir/render-nats.sh" --pin-from "$here/manifests/nats.yaml" --out "$tmp/refused.yaml" 2>"$tmp/out" ||
    fail "render-nats.sh rendered a chart whose sha256 is $got"
  grep -qxF "render-nats.sh: $chart has sha256 $got, not $want; refusing it" "$tmp/out" ||
    fail "render-nats.sh's refusal of the changed chart does not name it and both sums"
  [ ! -e "$tmp/refused.yaml" ] && [ ! -e "$tmp/refused.yaml.tmp" ] || fail "render-nats.sh wrote a render of the refused chart"
  [ ! -e "$tmp/render-fetch.log" ] || fail "render-nats.sh fetched a helm for the refused chart: $(cat "$tmp/render-fetch.log")"
)
pass "render-nats.sh refuses its vendored chart with one byte changed, naming it and both sums, before it fetches a helm or writes a render"

# The render runs on the real PATH with curl and jq taken off it: with --pin-from it reads no
# registry, so it needs neither. It needs a helm that answers the version render-nats.sh's HELM
# pins: the one on the real PATH where it answers that version, as CI's
# .github/actions/install-helm installs it, and otherwise the helm row of .github/ci-tools.yaml,
# which this part fetches first with .github/scripts/fetch-ci-tool.sh (curl, so before curl leaves
# the PATH) and puts first on the render's PATH, so the render fetches nothing. A fetch that fails
# fails this part, so a helm pin no source serves fails CI; on a machine the manifest holds no
# helm row for, any but x86_64 and arm64, the part says it skipped the comparison.
# Each directory of the real PATH that holds curl or jq gives way, in its place,
# to one that links each of its other entries, and every other directory stays as it is, so a
# wrapper that runs the next command of its name on PATH still finds it. The render's bash, and
# each bash it starts, runs a command_not_found_handle that logs each command its PATH search
# could not find, whatever that call's output was sent to, and the log must stay empty.
helm_version=$(sed -n 's/^HELM=.*@//p' "$here/render-nats.sh")
render_helm=$(PATH=$real_path command -v helm || true)
if [ -n "$render_helm" ] && [ "$("$render_helm" version --template '{{.Version}}' 2>/dev/null)" = "$helm_version" ]; then
  render_helm_dir=''
elif [[ $(uname -m) =~ ^(x86_64|aarch64|arm64)$ ]]; then
  render_helm_dir=$tmp/render-helm
  PATH=$real_path "$here/../../../../.github/scripts/fetch-ci-tool.sh" helm "$render_helm_dir/helm" 2>"$tmp/out" ||
    fail "no helm on PATH answers $helm_version, and .github/scripts/fetch-ci-tool.sh could not fetch the helm row: $(cat "$tmp/out")"
else
  render_helm_dir=skip
fi
# shellcheck disable=SC2031 # (e) to (g) source cluster.sh in subshells; its here and tmp stay there
if [ "$render_helm_dir" != skip ]; then
  (
    path=$render_helm_dir farms=0
    IFS=: read -ra dirs <<<"$real_path"
    for dir in "${dirs[@]}"; do
      if [ -e "${dir:-.}/curl" ] || [ -e "${dir:-.}/jq" ]; then
        farms=$((farms + 1))
        mkdir -p "$tmp/no-registry/$farms"
        dir=$(cd -- "${dir:-.}" && pwd)
        links=()
        for entry in "$dir"/*; do
          case ${entry##*/} in
            curl | jq) ;;
            *) if [ -e "$entry" ]; then links+=("$entry"); fi ;;
          esac
        done
        [ ${#links[@]} -eq 0 ] || ln -s -- "${links[@]}" "$tmp/no-registry/$farms/"
        dir=$tmp/no-registry/$farms
      fi
      path+=${path:+:}$dir
    done
    PATH=$path command -v curl jq >"$tmp/out" || true
    [ ! -s "$tmp/out" ] || fail "the PATH built for the render still finds curl or jq"
    export RENDER_MISSING=$tmp/render-missing.log
    : >"$RENDER_MISSING"
    # Bash runs this, in a child of the shell that searched PATH, in place of its own "command not
    # found" error. It logs the command whatever the call sent its error output to, and each bash
    # that inherits it from the environment runs it too.
    # shellcheck disable=SC2329 # bash itself calls command_not_found_handle
    command_not_found_handle() {
      printf '%s\n' "$1" >>"$RENDER_MISSING"
      printf '%s: command not found\n' "$1" >&2
      return 127
    }
    export -f command_not_found_handle
    status=0
    PATH=$path bash "$here/render-nats.sh" --pin-from "$here/manifests/nats.yaml" --out "$tmp/nats.yaml" 2>"$tmp/out" ||
      status=$?
    [ ! -s "$RENDER_MISSING" ] ||
      fail "render-nats.sh --pin-from ran $(sort -u -- "$RENDER_MISSING" | paste -sd, -), which its PATH does not hold; curl and jq read a registry"
    [ "$status" = 0 ] ||
      fail "render-nats.sh --pin-from failed on a PATH with no curl and no jq: $(cat "$tmp/out")"
    diff -u "$here/manifests/nats.yaml" "$tmp/nats.yaml" >"$tmp/out" ||
      fail "manifests/nats.yaml differs from a fresh render; run render-nats.sh and commit its output"
  )
  pass "manifests/nats.yaml equals a fresh render of the vendored chart with nats-values.yaml, on a PATH with no curl and no jq"
else
  printf 'SKIP: no helm on PATH answers %s, and .github/ci-tools.yaml holds no helm row for a %s machine, so manifests/nats.yaml was not compared with a fresh render\n' "$helm_version" "$(uname -m)"
fi

# Where no helm on PATH answers HELM's version, render-nats.sh fetches the helm row of
# .github/ci-tools.yaml with .github/scripts/fetch-ci-tool.sh and renders with that helm, which it
# refuses where it answers another version. This half runs that path with no network: a copy of
# render-nats.sh's tree at the repository paths cluster.sh reads, whose
# .github/scripts/fetch-ci-tool.sh is a stand-in that records its arguments and writes a helm
# stand-in, which answers `helm version` with the version FALLBACK_HELM_VERSION names, records its
# other arguments and prints a render of one ConfigMap. The PATH is the real one with each
# directory that holds helm replaced by links to its other entries, so the render finds no helm.
# shellcheck disable=SC2031 # (e) to (g) source cluster.sh in subshells; its here and tmp stay there
(
  version=$(sed -n 's/^CHART_VERSION=//p' "$here/render-nats.sh")
  helm_version=$(sed -n 's/^HELM=.*@//p' "$here/render-nats.sh")
  repo=$tmp/fallback-repo
  cluster_dir=$repo/packages/envoy/loadtest/cluster
  mkdir -p "$cluster_dir/manifests" "$repo/.github/scripts"
  cp -- "$here/../common.sh" "$repo/packages/envoy/loadtest/"
  cp -- "$here/cluster.sh" "$here/render-nats.sh" "$here/nats-values.yaml" "$here/nats-$version.tgz" "$cluster_dir/"
  cat >"$repo/.github/scripts/fetch-ci-tool.sh" <<EOF
#!/bin/sh
printf '%s\n' "\$*" >"$tmp/fallback-fetch.args"
cat >"\$2" <<'HELM'
#!/bin/sh
if [ "\$1" = version ]; then echo "\$FALLBACK_HELM_VERSION"; exit 0; fi
printf '%s\n' "\$*" >"$tmp/fallback-helm.args"
printf 'apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: nats-config\n'
HELM
chmod +x "\$2"
EOF
  chmod +x "$repo/.github/scripts/fetch-ci-tool.sh"
  path='' farms=0
  IFS=: read -ra dirs <<<"$real_path"
  for dir in "${dirs[@]}"; do
    if [ -e "${dir:-.}/helm" ]; then
      farms=$((farms + 1))
      mkdir -p "$tmp/no-helm/$farms"
      dir=$(cd -- "${dir:-.}" && pwd)
      links=()
      for entry in "$dir"/*; do
        if [ "${entry##*/}" != helm ] && [ -e "$entry" ]; then links+=("$entry"); fi
      done
      [ ${#links[@]} -eq 0 ] || ln -s -- "${links[@]}" "$tmp/no-helm/$farms/"
      dir=$tmp/no-helm/$farms
    fi
    path+=${path:+:}$dir
  done
  ! PATH=$path command -v helm >/dev/null || fail "the PATH built for the helm fallback still finds helm"
  PATH=$path FALLBACK_HELM_VERSION=$helm_version bash "$cluster_dir/render-nats.sh" --pin-from "$here/manifests/nats.yaml" --out "$tmp/fallback.yaml" 2>"$tmp/out" ||
    fail "render-nats.sh with no helm on PATH failed: $(cat "$tmp/out")"
  read -r fetch_tool fetch_out <"$tmp/fallback-fetch.args" ||
    fail "render-nats.sh with no helm on PATH did not run .github/scripts/fetch-ci-tool.sh"
  [ "$fetch_tool" = helm ] || fail "render-nats.sh fetched '$fetch_tool' with .github/scripts/fetch-ci-tool.sh, want helm"
  [ "${fetch_out##*/}" = helm ] || fail "render-nats.sh fetched helm into $fetch_out"
  grep -q '^template nats nats.tgz --skip-tests -f ' "$tmp/fallback-helm.args" ||
    fail "render-nats.sh did not render with the helm it fetched: $(cat "$tmp/fallback-helm.args" 2>/dev/null)"
  grep -qx 'kind: ConfigMap' "$tmp/fallback.yaml" || fail "render-nats.sh did not write the fetched helm's render to --out"
  ! PATH=$path FALLBACK_HELM_VERSION=v0.0.0 bash "$cluster_dir/render-nats.sh" --pin-from "$here/manifests/nats.yaml" --out "$tmp/fallback-other.yaml" 2>"$tmp/out" ||
    fail "render-nats.sh rendered with a fetched helm that answers v0.0.0, not HELM's $helm_version"
  grep -qF "gave a helm that answers v0.0.0, and HELM pins $helm_version" "$tmp/out" ||
    fail "render-nats.sh's refusal of a fetched helm of another version does not name both versions: $(cat "$tmp/out")"
  [ ! -e "$tmp/fallback-other.yaml" ] || fail "render-nats.sh wrote a render with a fetched helm of another version"
)
pass "with no helm on PATH, render-nats.sh fetches the helm row with .github/scripts/fetch-ci-tool.sh, renders with that helm, and refuses one that answers another version than HELM pins"

# ---- (i) the replay residual's seed-check lines -------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  dir=$tmp/residual
  mkdir -p "$dir"
  printf -- '- First note.\n- Second note.\n' >"$dir/notes.md"
  write_manifest "$dir/full.json" '{"passed": true, "version_size_mismatches": 0, "anchors_outside_logged_block": 0, "sign_flipped": 21,
    "anchor_rules": {"logged_quote": 4110, "in_logged_block": 960, "nearest_surviving_block": 7002}}'
  printf '%s\n' '- First note.' '- Second note.' \
    '- Anchors by placement rule (seed check): 4110 on the logged quote, 960 on a sentence in the logged block, 7002 on the nearest surviving block, of 12072 (58.0% placed approximately).' \
    "- Seed versions with the size change's sign flipped (seed check): 21." >"$dir/want"
  replay_residual_notes "$dir/notes.md" "$dir/full.json" >"$dir/got" || fail "replay_residual_notes failed on a full seed check"
  diff -u "$dir/want" "$dir/got" >&2 || fail "replay_residual_notes of a full seed check is not the notes and the two exact lines"

  write_manifest "$dir/no-sign.json" '{"passed": true, "version_size_mismatches": 0, "anchors_outside_logged_block": 0,
    "anchor_rules": {"logged_quote": 2, "in_logged_block": 0, "nearest_surviving_block": 1}}'
  printf '%s\n' '- First note.' '- Second note.' \
    '- Anchors by placement rule (seed check): 2 on the logged quote, 0 on a sentence in the logged block, 1 on the nearest surviving block, of 3 (33.3% placed approximately).' \
    "- Seed versions with the size change's sign flipped (seed check): not recorded." >"$dir/want"
  replay_residual_notes "$dir/notes.md" "$dir/no-sign.json" >"$dir/got" || fail "replay_residual_notes failed on a seed check without sign_flipped"
  diff -u "$dir/want" "$dir/got" >&2 || fail "replay_residual_notes does not write a missing sign_flipped as not recorded"

  printf '%s\n' '- First note.' '- Second note.' \
    '- Anchors by placement rule (seed check): not recorded on the logged quote, not recorded on a sentence in the logged block, not recorded on the nearest surviving block, of not recorded (share placed approximately not recorded).' \
    "- Seed versions with the size change's sign flipped (seed check): not recorded." >"$dir/want"
  replay_residual_notes "$dir/notes.md" "$dir/absent.json" >"$dir/got" || fail "replay_residual_notes failed with no manifest"
  diff -u "$dir/want" "$dir/got" >&2 || fail "replay_residual_notes with no manifest does not write every count as not recorded"
)
pass "the replay residual is the notes, then the seed check's anchors by placement rule and sign-flipped versions, a missing count as not recorded"

# ---- (j) stored-order.json from the command's output ---------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  dir=$tmp/stored-order
  mkdir -p "$dir"
  since=2026-10-28T10:00:00.123456789Z
  doc='stored-order: 11111111-1111-4111-8111-111111111111 base=4 updates_checked=9 updates_skipped=3 versions_checked=2 versions_skipped=1 mismatches=0'
  printf '%s\n' "$doc" 'stored-order: documents=1 clean=1 mismatched=0 refused=0 failed=0' >"$dir/clean.txt"
  printf '%s\n' "$doc" 'stored-order: 11111111-1111-4111-8111-111111111111 version number=3 doc_update_version=7 stored_md5=0cc175b9c0f1b6a831c399e269772661 stored_length=1 fold_md5=92eb5ffee6ae2fec3ad71c777531578f fold_length=2' \
    'stored-order: 22222222-2222-4222-8222-222222222222 error (read updates: context canceled)' \
    'stored-order: documents=4 clean=1 mismatched=2 refused=0 failed=1' >"$dir/mismatch.txt"
  printf '%s\n' 'stored-order: open database: failed to connect' 'command terminated with exit code 1' >"$dir/missing.txt"
  printf '%s\n' "$doc" 'stored-order: documents=2 clean=2' >"$dir/truncated.txt"
  printf '%s\n' "$doc" 'stored-order: documents=1 clean=1 mismatched=0 refused=0 failed=0' 'stored-order: timed out after 1800 s (exit 124)' >"$dir/timeout.txt"
  printf '%s\n' 'stored-order: not run: x/meta.json holds no RFC 3339 window_start' >"$dir/notrun.txt"
  nulls='documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null'
  checker=$(jq -nc --arg d "$commit_old" --arg s "$commit_so" '{dispatch_commit: $d, built_from: $d, overlay_source: $s,
    overlay_files: ["a.go", "b.go"], registration: "c.go", renderer_matches: true, sha256: "feed"}')
  for c in "clean|0|$since|\$k + {exit: 0, since: \$s, documents: 1, clean: 1, mismatched: 0, refused: 0, failed: 0, unchecked: null}" \
    "mismatch|1|$since|\$k + {exit: 1, since: \$s, documents: 4, clean: 1, mismatched: 2, refused: 0, failed: 1, unchecked: null}" \
    "missing|1|$since|\$k + {exit: 1, since: \$s, $nulls}" \
    "truncated|1|$since|\$k + {exit: 1, since: \$s, $nulls}" \
    "timeout|124|$since|\$k + {exit: 124, since: \$s, $nulls}" \
    "notrun|null||\$k + {exit: null, since: null, $nulls}"; do
    IFS='|' read -r name rc s want <<<"$c"
    stored_order_summary "$dir/$name.txt" "$checker" "$rc" "$s" >"$dir/$name.json" || fail "stored_order_summary failed on the $name output"
    jq -e --argjson k "$checker" --arg s "$since" ". == $want" "$dir/$name.json" >/dev/null ||
      fail "stored-order.json of the $name output is wrong: $(cat "$dir/$name.json")"
  done
  # The step's checker: state.json's, renderer_matches false once Dispatch runs another commit.
  RUN_DIR=$dir/run STATE=$dir/run/state.json
  mkdir -p "$RUN_DIR"
  jq -n --arg d "$commit_old" --argjson k "$checker" '{dispatch_commit: $d, stored_order: $k, browsertype: null}' >"$STATE"
  [ "$(stored_order_checker)" = "$checker" ] || fail "stored_order_checker is not state.json's checker: $(stored_order_checker)"
  jq --arg d "$commit_ok" '.dispatch_commit = $d' "$STATE" >"$STATE.tmp" && mv "$STATE.tmp" "$STATE"
  jq -e '.renderer_matches == false' <<<"$(stored_order_checker)" >/dev/null ||
    fail "stored_order_checker after a redeploy to another commit does not say renderer_matches false: $(stored_order_checker)"
  # STORED-ORDER.md names the overlay, and the escape's renderer skew.
  stored_order_table || fail "stored_order_table failed"
  grep -qF "The checker was built for dispatch commit $commit_old from that commit's tree with INFRA-707's files of source commit $commit_so added (\`a.go\`, \`b.go\`; its stored-order entry registered in \`c.go\`). renderer_matches: true. Binary sha256 feed." "$RUN_DIR/STORED-ORDER.md" ||
    fail "STORED-ORDER.md does not name the overlay: $(cat "$RUN_DIR/STORED-ORDER.md")"
  jq --arg c "$commit_so" '.stored_order += {built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: false}' "$STATE" >"$STATE.tmp" &&
    mv "$STATE.tmp" "$STATE"
  stored_order_table || fail "stored_order_table failed"
  grep -qF "The checker was built for dispatch commit $commit_old wholly from checker commit $commit_so (\`--stored-order-checker-commit\`), whose renderer may differ from Dispatch's: a mismatch may be renderer skew. renderer_matches: false." "$RUN_DIR/STORED-ORDER.md" ||
    fail "STORED-ORDER.md does not name the escape's renderer skew: $(cat "$RUN_DIR/STORED-ORDER.md")"
)
pass "stored-order.json holds the checker's fields, a clean and a mismatching run's counts, and nulls, never 0, for a missing or truncated summary line, a timeout and a check not run; a redeploy makes renderer_matches false; STORED-ORDER.md names the overlay and the escape's renderer skew"

# ---- (k) the documents whose stored-order evidence is exported -----------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  dir=$tmp/stored-order-flagged
  mkdir -p "$dir"
  a=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa b=bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb c=cccccccc-cccc-4ccc-8ccc-cccccccccccc
  d=dddddddd-dddd-4ddd-8ddd-dddddddddddd e=eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee
  counts='updates_checked=2 updates_skipped=0 versions_checked=2 versions_skipped=0'
  printf '%s\n' "stored-order: $a base=1 $counts mismatches=0" \
    "stored-order: $b base=1 $counts mismatches=3" \
    "stored-order: $b version number=4 doc_update_version=9 stored_md5=0cc175b9c0f1b6a831c399e269772661 stored_length=1 fold_renders=false" \
    "stored-order: $b pending update=9 parked_items=1 parked_delete_ranges=0" \
    "stored-order: $b version number=12 doc_update_version=20 stored_md5=0cc175b9c0f1b6a831c399e269772661 stored_length=1 fold_md5=92eb5ffee6ae2fec3ad71c777531578f fold_length=2" \
    "stored-order: $c base=0 updates_checked=0 updates_skipped=0 versions_checked=0 versions_skipped=0 mismatches=0 refused=\"a prune checkpoint stands at update 4: the history above it is being rewritten\"" \
    "stored-order: $d error (read the document's stored updates: context canceled)" \
    "stored-order: $e base=2 $counts mismatches=1 refused=\"update 5 does not apply to the fold before it: x\"" \
    "stored-order: $e class update=3 stored=true expected=false" \
    'stored-order: documents=5 clean=1 mismatched=1 refused=2 failed=1' >"$dir/out.txt"
  printf '%s\n' "$b 4 12" "$c" "$e" >"$dir/want"
  stored_order_flagged "$dir/out.txt" >"$dir/got" || fail "stored_order_flagged failed"
  diff -u "$dir/want" "$dir/got" >&2 || fail "stored_order_flagged does not name each mismatched or refused document once, with its mismatched versions"
  printf 'a,b\n1,"x\n""y"",\n"\n2,z\n' >"$dir/rows.csv"
  [ "$(csv_rows "$dir/rows.csv")" = 2 ] || fail "csv_rows counts $(csv_rows "$dir/rows.csv") records, not 2, past a quoted line break"
  printf 'a,b\n' >"$dir/header.csv"
  [ "$(csv_rows "$dir/header.csv")" = 0 ] || fail "csv_rows of a header alone is not 0"
)
pass "the stored-order evidence takes each mismatched or refused document once with its mismatched versions, never a clean or failed one, and counts CSV records past quoted line breaks"

# ---- (l) the databases of the evidence export -----------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  dir=$tmp/stored-order-databases
  mkdir -p "$dir/replay" "$dir/none"
  id=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa since=2026-10-28T09:30:00.5Z
  printf 'stored-order: %s base=1 updates_checked=2 updates_skipped=0 versions_checked=2 versions_skipped=0 mismatches=1\n' "$id" >"$dir/out.txt"
  ends='{"artifacts.csv.gz": 1, "doc_checkpoints.csv.gz": 0, "artifact_versions.csv.gz": 2, "doc_updates.csv.gz": 3, "doc_snapshots.csv.gz": 1, "issue-events-in-window.csv.gz": 2}'
  # A replay's step: reset from dispatch_replay, so its start-* tables come from there.
  echo '{"template": "dispatch_replay"}' >"$dir/replay/reset.json"
  : >"$fake/kubectl.log"
  stored_order_evidence r "$dir/out.txt" "$dir/replay" "$since" >"$dir/replay.json" 2>"$dir/replay.err" || fail "stored_order_evidence of a replay step failed: $(cat "$dir/replay.err")"
  evidence_calls "$dir/replay-calls" || fail "a replay step's evidence export has a statement_timeout over its 600 s"
  for t in "doc_checkpoints where artifact_id = '$id'" "artifact_versions where artifact_id = '$id' order by number" \
    "doc_updates where artifact_id = '$id' order by version" "doc_snapshots where artifact_id = '$id' order by name"; do
    grep -qxF -- "$(psql_call dispatch_replay) \\copy (select * from $t) to stdout with csv header" "$dir/replay-calls" ||
      fail "a replay step's evidence export did not \\copy $t from its template dispatch_replay: $(cat "$dir/replay-calls")"
  done
  grep -qxF -- "$(psql_call dispatch) \\copy (select e.* from events e where (e.artifact_id = '$id' or e.issue_key = (select issue_key from artifacts where id = '$id')) and e.created_at >= '$since' order by e.seq) to stdout with csv header" "$dir/replay-calls" ||
    fail "a replay step's evidence export did not \\copy the issue events since its window start from database dispatch: $(cat "$dir/replay-calls")"
  [ "$(grep -cF -- ' -d dispatch_replay ' "$dir/replay-calls") $(grep -cF -- ' -d dispatch ' "$dir/replay-calls") $(wc -l <"$dir/replay-calls")" = "4 6 10" ] ||
    fail "a replay step's evidence export is not 4 calls on dispatch_replay and 6 on dispatch: $(cat "$dir/replay-calls")"
  jq -e --argjson ends "$ends" --arg a "$id" '. == [{artifact: $a, versions: [], files: ($ends + {"start-doc_checkpoints.csv.gz": 0,
    "start-artifact_versions.csv.gz": 0, "start-doc_updates.csv.gz": 1, "start-doc_snapshots.csv.gz": 0})}]' "$dir/replay.json" >/dev/null ||
    fail "a replay step's evidence is wrong: $(cat "$dir/replay.json")"
  # A step whose reset.json names no template: no start-* export, each named in error.
  : >"$fake/kubectl.log"
  stored_order_evidence n "$dir/out.txt" "$dir/none" "$since" >"$dir/none.json" 2>"$dir/none.err" || fail "stored_order_evidence without a template failed: $(cat "$dir/none.err")"
  ! grep -qF -- '-d dispatch_' "$fake/kubectl.log" || fail "the evidence export without a template read a template database: $(grep -F -- '-d dispatch_' "$fake/kubectl.log")"
  jq -e --argjson ends "$ends" --arg a "$id" --arg why "not exported: the step's reset.json names no template database" \
    '. == [{artifact: $a, versions: [], files: $ends,
      error: ["doc_checkpoints", "artifact_versions", "doc_updates", "doc_snapshots" | "start-\(.).csv.gz: \($why)"]}]' "$dir/none.json" >/dev/null ||
    fail "the evidence without a template does not name each start-* table as not exported: $(cat "$dir/none.json")"
)
pass "the evidence export reads the start-* tables from the template the step was reset from (dispatch_replay for a replay), the rest and the issue events since the window start from dispatch, and names each start-* table when reset.json names no template"

# ---- (m) browser typing's documents ---------------------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  dir=$tmp/typing-docs
  write_typing_bundle "$dir/bundle" "$dir/ids"
  # 0-5m: doc-1 (3 writes), then doc-2 and doc-3 (2 each, doc-2 first by logged id); doc-4 has no
  # replay_ids row, file-1 is a file, doc-5 is not in the state.
  [ "$(typing_docs_replay "$dir/bundle" 0 300 2 "$dir/ids" | tr '\n' ' ')" = "$typing_l1 $typing_l2 " ] ||
    fail "the replay's 2 typing documents in 0-5m are not doc-1 and doc-2's copy ids: $(typing_docs_replay "$dir/bundle" 0 300 2 "$dir/ids" | tr '\n' ' ')"
  [ "$(typing_docs_replay "$dir/bundle" 0 300 20 "$dir/ids" | tr '\n' ' ')" = "$typing_l1 $typing_l2 $typing_l3 " ] ||
    fail "the replay's typing documents in 0-5m are not doc-1, doc-2 and doc-3's copy ids, most writes first"
  [ "$(typing_docs_replay "$dir/bundle" 300 600 20 "$dir/ids")" = "$typing_l3" ] ||
    fail "the replay's typing documents in 5-10m are not doc-3's copy id alone: $(typing_docs_replay "$dir/bundle" 300 600 20 "$dir/ids")"
  [ -z "$(typing_docs_replay "$dir/bundle" 0 300 20 /dev/null)" ] || fail "a replay with no replay_ids rows still chose typing documents"
  # A load step: loadgen plan-docs' documents, most planned versions first, with their counts and,
  # under 10 planned versions for the Kth, one warning line.
  LOADGEN=$dir/loadgen RUN_DIR=$dir
  cat >"$LOADGEN" <<'PLAN'
#!/usr/bin/env bash
# A plan-docs that prints its flags on the first line of FAKE_DIR/plan-docs.args and the plan
# PLAN_DOCS_JSON holds, cut to -top.
printf '%s\n' "$*" >"$FAKE_DIR/plan-docs.args"
top=20 prev=""
for a in "$@"; do
  [ "$prev" != -top ] || top=$a
  prev=$a
done
jq -c --argjson top "$top" '.[:$top]' <<<"$PLAN_DOCS_JSON"
PLAN
  chmod +x "$LOADGEN"
  plan() { jq -nc --args '[$ARGS.positional[] | split(":") | {artifact: .[0], edits: (.[1] | tonumber), uploads: (.[2] | tonumber), versions: ((.[1] | tonumber) + (.[2] | tonumber))}]' "$@"; }
  export PLAN_DOCS_JSON
  PLAN_DOCS_JSON=$(plan d-a:30:30 d-b:20:20 d-c:8:1)
  TYPING_LIST=() TYPING_PLANNED=null
  typing_plan_step 10x-typing "$dir/seed.json" 400 2 40 30s 10m 1 2>"$dir/warn" || fail "typing_plan_step failed: $(cat "$dir/warn")"
  [ "${TYPING_LIST[*]}" = "d-a d-b" ] || fail "a load step's typing documents are not plan-docs' first 2: ${TYPING_LIST[*]}"
  [ "$TYPING_PLANNED" = '{"d-a":60,"d-b":40}' ] || fail "the planned versions of the typed documents are wrong: $TYPING_PLANNED"
  [ ! -s "$dir/warn" ] || fail "a step whose 2nd typed document has 40 planned versions warned: $(cat "$dir/warn")"
  [ "$(cat "$FAKE_DIR/plan-docs.args")" = "plan-docs -json -seed $dir/seed.json -sessions 400 -top 2 -events 40 -warmup 30s -duration 10m -rng-seed 1" ] ||
    fail "typing_plan_step did not run plan-docs with the step's own flags: $(cat "$FAKE_DIR/plan-docs.args")"
  # The Kth document under 10 planned versions, and fewer documents than K: one warning line each.
  typing_plan_step thin "$dir/seed.json" 400 3 40 30s 10m 1 2>"$dir/warn" || fail "typing_plan_step failed: $(cat "$dir/warn")"
  { [ "$(wc -l <"$dir/warn")" = 1 ] && grep -qF 'WARNING: step thin: typed document number 3 has 9 planned versions, under the 10 versions' "$dir/warn"; } ||
    fail "a step whose third typed document has 9 planned versions did not warn once: $(cat "$dir/warn")"
  [ "${TYPING_LIST[*]}" = "d-a d-b d-c" ] || fail "a warned step's typing documents are not plan-docs' 3: ${TYPING_LIST[*]}"
  typing_plan_step thin "$dir/seed.json" 400 4 40 30s 10m 1 2>"$dir/warn" || fail "typing_plan_step failed: $(cat "$dir/warn")"
  { grep -qF 'typed document number 4 has 0 planned versions' "$dir/warn" && grep -qF 'named 3 documents of --typing-docs 4' "$dir/warn"; } ||
    fail "a step with fewer planned documents than --typing-docs did not warn with 0: $(cat "$dir/warn")"
)
pass "a replay types into the documents with the most agent writes in its sub-window, mapped through replay_ids; a load step into the documents loadgen plan-docs says its own writes plan the most versions for, recording each one's planned count and warning when the Kth has fewer than 10"

# ---- (n) the retry of a read-only kubectl exec ----------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  export FAKE_EXEC_ERRORS=$tmp/exec-errors FAKE_FAST_SLEEP=5
  dial='Error from server: error dialing backend: dial timeout, backstop'
  notfound='Error from server (NotFound): pods "postgres-0" not found'
  # calls_after ERRORS... CMD...: CMD after the exec errors ERRORS (up to --), with its output in
  # $tmp/retry.out and .err, its status in urc, and the kubectl calls and sleeps it made in CALLS
  # and SLEEPS.
  calls_after() {
    : >"$FAKE_EXEC_ERRORS"
    while [ "$1" != -- ]; do
      printf '%s\n' "$1" >>"$FAKE_EXEC_ERRORS"
      shift
    done
    shift
    : >"$fake/kubectl.log"
    rm -f "$fake/sleep.log"
    local mark
    mark=$(own_calls_mark)
    urc=0
    "$@" >"$tmp/retry.out" 2>"$tmp/retry.err" || urc=$?
    CALLS=$(own_calls_since "$mark" | wc -l)
    SLEEPS=""
    [ ! -f "$fake/sleep.log" ] || SLEEPS=$(tr '\n' ' ' <"$fake/sleep.log")
  }
  calls_after "$dial" -- psql_at postgres 'select version()'
  { ((urc == 0)) && [ "$(cat "$tmp/retry.out")" = 'PostgreSQL 18.6 (fake)' ] && ((CALLS == 2)) && [ "$SLEEPS" = "5 " ]; } ||
    fail "a psql read did not retry once 5 s after a dial timeout: rc $urc, $CALLS calls, sleeps '$SLEEPS', output $(cat "$tmp/retry.out")"
  grep -qF "retrying once in 5 s" "$tmp/retry.err" || fail "the retry was not said: $(cat "$tmp/retry.err")"
  for e in 'The connection to the server 10.0.0.1:443 was refused - did you specify the right host or port?' \
    'error: read tcp 10.0.0.2:41000->10.0.0.1:443: read: connection reset by peer' \
    'Error from server: error dialing backend: dial tcp 10.0.0.3:10250: connect: connection refused'; do
    calls_after "$e" -- runner_has "$fake/token" /work/none -f
    { ((CALLS == 2)) && [ "$SLEEPS" = "5 " ]; } || fail "a runner read was not retried after '$e': $CALLS calls, sleeps '$SLEEPS'"
  done
  calls_after "$dial" "$dial" -- psql_at postgres 'select version()'
  { ((urc != 0)) && ((CALLS == 2)) && [ "$SLEEPS" = "5 " ] && grep -qxF "$dial" "$tmp/retry.err"; } ||
    fail "two dial timeouts in a row were not one retry, then the failure: rc $urc, $CALLS calls, sleeps '$SLEEPS'"
  calls_after "$notfound" -- psql_at postgres 'select version()'
  { ((urc != 0)) && ((CALLS == 1)) && [ -z "$SLEEPS" ] && grep -qxF "$notfound" "$tmp/retry.err"; } ||
    fail "a read was retried after an error that is not transient: rc $urc, $CALLS calls, sleeps '$SLEEPS'"
  # The write itself is one call; the lock read before it is postgres_exec's guard.
  calls_after "$dial" -- psql_write postgres 'drop database if exists dispatch with (force)'
  psql_calls=$(grep -c -- 'exec postgres-0 -c postgres -- psql' "$fake/kubectl.log" || true)
  { ((urc != 0)) && [ "$psql_calls" = 1 ] && [ -z "$SLEEPS" ]; } ||
    fail "a psql write was retried after a dial timeout: rc $urc, $psql_calls psql calls of $CALLS"
  NATS_BOX_POD='nats-box-7f6d'
  # The copy's NATS before any fixturebuckets made its marker: ENVOY_NOTIFICATIONS alone.
  rm -f "$fake/fixture-marker"
  calls_after "$dial" -- nats_box stream ls --names
  { ((urc == 0)) && ((CALLS == 2)) && [ "$(cat "$tmp/retry.out")" = ENVOY_NOTIFICATIONS ]; } || fail "a nats-box listing was not retried after a dial timeout"
  calls_after "$dial" -- nats_box kv del interests -f
  { ((urc != 0)) && ((CALLS == 1)) && [ -z "$SLEEPS" ]; } || fail "a nats-box removal was retried after a dial timeout"
)
pass "a read-only kubectl exec is retried once 5 s after a dial timeout or a refused or reset API server connection, and never after another error; a write is never retried"

# (o) The heartbeat renews the lock only while a command of its run is alive. The daemons run in a
# session of their own, so a run whose command dies without its EXIT trap (a killed process, a
# worker turn the daemon interrupts, an OOM) leaves the heartbeat patching the lock every 60 s for
# ever: the lock never ages, up never calls it stale and never names the down command, and the
# full-size copy runs on with nothing driving it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-orphan FAKE_FAST_SLEEP=60
# The daemons stay in their first period until the heartbeat's pid is read (FAKE_SLEEP_GATE): with
# fast periods the heartbeat could otherwise stop, and take its pidfile with it, before that read.
FAKE_SLEEP_GATE=$fake/root-orphan.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
orphan_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
orphan_hb=$(<"$orphan_dir/heartbeat.pid")
kill -0 "$orphan_hb" 2>/dev/null ||
  fail "the heartbeat up started (pid $orphan_hb) is not running, though the gate holds it in its first period: $(cat "$orphan_dir/logs/heartbeat.log")"
: >"$fake/root-orphan.gate"
# up has returned, so no cluster.sh command of this run is alive any more.
for ((i = 0; i < 50; i++)); do
  kill -0 "$orphan_hb" 2>/dev/null || break
  sleep 0.1
done
orphan_alive=no
kill -0 "$orphan_hb" 2>/dev/null && orphan_alive=yes
[ "$orphan_alive" = no ] ||
  fail "the heartbeat daemon (pid $orphan_hb) still runs 5 s after the last command of its run ended: it renews the lock for ever, so the lock never goes stale and the copy is never reclaimed"
orphan_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
# Once the heartbeat's session is gone, nothing in it can patch the lock again.
wait_for "the heartbeat (pid $orphan_hb) and every process of its session to end after up has returned" \
  session_gone "$orphan_hb"
orphan_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
run_cluster down --namespace "$ns"
[ "$orphan_patches_after" = "$orphan_patches" ] ||
  fail "the lock was patched $((orphan_patches_after - orphan_patches)) more times after the last command of the run ended: an abandoned run keeps its lock fresh"
unset FAKE_FAST_SLEEP
pass "the heartbeat stops once no command of its run is alive, so an abandoned run's lock goes stale"

# (p) stored_order_summary reads the summary line of INFRA-707's checker at eb0fe0be and later,
# which ends it with ` unchecked=N` (a document the run compared nothing of) and exits 1. The
# regex anchored at `failed=N$` matches no such line, so every count of stored-order.json and of
# STORED-ORDER.md reads null, as if the checker had never printed a summary.
(
  so_checker=$(jq -nc --arg c "$commit_ok" '{dispatch_commit: $c, built_from: $c, overlay_source: null,
    overlay_files: [], registration: null, renderer_matches: true, sha256: "f00d"}')
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  printf 'stored-order: documents=5 clean=2 mismatched=1 refused=0 failed=0 unchecked=2\n' >"$tmp/so-unchecked.txt"
  stored_order_summary "$tmp/so-unchecked.txt" "$so_checker" 1 2026-10-29T00:00:00Z >"$tmp/so-unchecked.json"
  jq -e '.documents == 5 and .clean == 2 and .mismatched == 1 and .refused == 0 and .failed == 0 and .unchecked == 2' \
    "$tmp/so-unchecked.json" >/dev/null ||
    fail "stored-order.json of a summary line ending ' unchecked=2' is $(jq -c '{documents, clean, mismatched, refused, failed, unchecked}' "$tmp/so-unchecked.json"): the checker's counts are lost"
  printf 'stored-order: documents=3 clean=3 mismatched=0 refused=0 failed=0\n' >"$tmp/so-plain.txt"
  stored_order_summary "$tmp/so-plain.txt" "$so_checker" 0 2026-10-29T00:00:00Z >"$tmp/so-plain.json"
  jq -e '.documents == 3 and .clean == 3 and (.unchecked == null)' "$tmp/so-plain.json" >/dev/null ||
    fail "stored-order.json of a summary line without unchecked is $(jq -c '{documents, clean, unchecked}' "$tmp/so-plain.json")"
)
pass "stored_order_summary reads a summary line that ends with unchecked=N, and one without it"

# ---- (pp) zstd_compress's fetch of the zstandard wheel ----------------------------------------------

# Only the stalled fetch runs under a 1 s bound; the passing and the failing fetch keep cluster.sh's
# own bound, so a fake uv that starts late cannot fail them.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  printf 'the tar stream' >"$tmp/zstd-in"
  : >"$fake/uv.log"
  got=$(zstd_compress <"$tmp/zstd-in") || fail "zstd_compress failed with a fetch that passed"
  [ "$got" = 'the tar stream' ] || fail "zstd_compress's compression was not given the stream: it wrote '$got'"
  mapfile -t uv_calls <"$fake/uv.log"
  { ((${#uv_calls[@]} == 2)) &&
    [[ ${uv_calls[0]} == "run "* && ${uv_calls[0]} == *" --with zstandard==0.23.0 "* && ${uv_calls[0]} != *" --offline "* && ${uv_calls[0]} == *" stdin=null" ]] &&
    [[ ${uv_calls[1]} == "run "* && ${uv_calls[1]} == *" --with zstandard==0.23.0 "* && ${uv_calls[1]} == *" --offline "* && ${uv_calls[1]} == *" stdin=stream" ]]; } ||
    fail "zstd_compress's uv calls are not the fetch on /dev/null, then the --offline compression of the stream: $(cat "$fake/uv.log")"
  for how in fail stall; do
    case $how in
      fail) bound=$ZSTD_FETCH_SECONDS want="fetching zstandard==0.23.0 into uv's cache failed: uv exited 2 (its words above)" ;;
      stall) bound=1 want="fetching zstandard==0.23.0 into uv's cache failed: it did not end within 1 s" ;;
    esac
    : >"$fake/uv.log"
    rc=0
    { ZSTD_FETCH_SECONDS=$bound FAKE_UV_FETCH=$how zstd_compress >"$tmp/zstd-out" 2>"$tmp/zstd-err" || rc=$?; rest=$(cat); } <"$tmp/zstd-in"
    ((rc != 0)) || fail "zstd_compress whose fetch ${how}s exited 0"
    grep -qF -- "$want" "$tmp/zstd-err" || fail "zstd_compress whose fetch ${how}s does not say: $want: $(cat "$tmp/zstd-err")"
    [ ! -s "$tmp/zstd-out" ] || fail "zstd_compress whose fetch ${how}s wrote output: $(cat "$tmp/zstd-out")"
    [ "$rest" = 'the tar stream' ] || fail "zstd_compress whose fetch ${how}s read its stream: the reader after it got '$rest'"
    # The bound can end a late-starting fake before it logs its call, so the log holds at most the
    # fetch; what the case refuses is any other call, such as the compression.
    mapfile -t uv_calls <"$fake/uv.log"
    { ((${#uv_calls[@]} <= 1)) && [[ ${uv_calls[0]-" stdin=null"} != *" --offline "* && ${uv_calls[0]-" stdin=null"} == *" stdin=null" ]]; } ||
      fail "zstd_compress whose fetch ${how}s made a uv call other than the fetch on /dev/null: $(cat "$fake/uv.log")"
  done
)
pass "zstd_compress fetches the zstandard wheel in a uv call of its own on /dev/null, then compresses its stream with uv run --offline; a fetch that fails or outlasts its bound ends it naming the wheel, with no compression run and its stream unread"
}

part_daemons() {

# (q) A copy-back of a step's files from the runner that failed. The step's files are then missing
# here, so the step is a failed one (step-failed.json kind copy_back), not a complete step whose
# directory holds no summary.json; the cut stream leaves no truncated file behind, since a
# truncated summary.json fails loadgen curves and tables for the whole run; and the files stay in
# the runner, so nothing of the step is removed there.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copyback
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
FAKE_COPY_BACK_FAIL=1 run_cluster step --namespace "$ns" cut 1 --duration 1m
unset FAKE_COPY_BACK_FAIL
((RC == 0)) || fail "a step whose copy-back failed exited $RC"
cut_dir=$run_dir/steps/cut
jq -e '[.reasons[] | select(.kind == "copy_back")] | length == 1' "$cut_dir/step-failed.json" >/dev/null 2>&1 ||
  fail "a step whose copy-back failed holds no step-failed.json reason of kind copy_back: $(cat "$cut_dir/step-failed.json" 2>/dev/null)"
jq -e '[.reasons[] | select(.kind == "copy_back")][0].detail | test("/work/steps/cut")' "$cut_dir/step-failed.json" >/dev/null ||
  fail "the copy_back reason does not say where the step's files stayed: $(cat "$cut_dir/step-failed.json")"
for f in summary.json meta.json; do
  [ ! -e "$cut_dir/$f" ] ||
    fail "the cut stream left $f ($(stat -c %s "$cut_dir/$f") bytes) in the step directory: a truncated file fails loadgen curves and tables for the whole run"
done
[ -z "$(find "$cut_dir" -maxdepth 1 -name '.copy-back.*')" ] || fail "the copy-back left its scratch directory in $cut_dir"
grep -qF 'step cut failed: copy_back' "$tmp/out" || fail "the step did not say that it failed because the copy-back did"
! grep -q -- "exec $runner_pod -c runner -- rm -rf /work/steps/cut " "$fake/kubectl.log" ||
  fail "the step directory was removed from the runner although the copy back failed"
run_cluster down --namespace "$ns"
pass "a step whose copy-back from the runner failed is marked failed with kind copy_back, keeps no truncated file of the cut stream, and leaves its files in the runner"

# (r) The sampler ends with its run's heartbeat. Its eight role loops, each holding a kubectl exec
# of a copy container, outlived every command of the run and the heartbeat alike: a killed run
# kept eight execs open for ever, and a run torn down from elsewhere appended an error line of
# each to cgroup.jsonl every 5 s with nothing left to read.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sampler-stop FAKE_FAST_SLEEP=60
# Gated as in (o), so the sampler cannot stop, and take its pidfile with it, before its pid is read.
FAKE_SLEEP_GATE=$fake/root-sampler-stop.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
sampler_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
sampler_pid=$(<"$sampler_dir/sampler.pid")
kill -0 "$sampler_pid" 2>/dev/null ||
  fail "the sampler up started (pid $sampler_pid) is not running, though the gate holds it in its first period: $(cat "$sampler_dir/logs/sampler.log")"
: >"$fake/root-sampler-stop.gate"
# up has returned, so no command of this run is alive: its heartbeat stops, and the sampler with it.
sampler_alive=yes
for ((i = 0; i < 200; i++)); do
  kill -0 "$sampler_pid" 2>/dev/null || {
    sampler_alive=no
    break
  }
  sleep 0.1
done
[ "$sampler_alive" = no ] ||
  fail "the sampler daemon (pid $sampler_pid) still runs 20 s after the last command of its run ended and its heartbeat stopped: its eight kubectl execs stay open and it appends an error line of each to cgroup.jsonl every 5 s for ever"
sampler_lines=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
# Wait for the whole session so no role loop or its kubectl exec can still be running.
wait_for "the sampler (pid $sampler_pid) and every role loop and kubectl exec of its session to end after the heartbeat stops" \
  session_gone "$sampler_pid"
sampler_lines_after=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
# Check before down, which removes the pidfile even if the sampler left it behind.
[ ! -f "$sampler_dir/sampler.pid" ] || fail "the sampler that stopped left its pidfile $sampler_dir/sampler.pid"
run_cluster down --namespace "$ns"
[ "$sampler_lines_after" = "$sampler_lines" ] ||
  fail "cgroup.jsonl grew by $((sampler_lines_after - sampler_lines)) lines while the sampler's session was ending: a role loop of it still sampled"
unset FAKE_FAST_SLEEP
pass "the sampler stops once no heartbeat of its run is alive, with the kubectl exec of every role loop, and removes its pidfile"

# (hh) A daemon that ends between two reads of its pidfile. The heartbeat and the sampler each
# remove their own pidfile when they end. stop_daemon read the pidfile twice: once to see that the
# daemon was alive, and once to get the pid it stops. A heartbeat that ended between those reads
# made the second read fail under set -e, and down of the typing run exited 1 (envoy-go-checks run
# 46180025050). Here the pidfile goes right after its first read. stop_daemon must still stop the
# daemon that read named, write nothing and exit 0.
(
  race_dir=$tmp/stop-race race_run=lt-20261128t000000-race
  mkdir -p "$race_dir"
  # A stand-in with the heartbeat's command line, in a session of its own as start_daemon starts
  # one: with job control off, setsid runs it in place, so $! is the stand-in itself. The subshell
  # that starts it ends at once, so the stand-in is no child of this shell and leaves no zombie
  # that kill -0 still finds.
  (
    set +m
    setsid bash -c 'trap "exit 0" TERM; while :; do "$0" 0.1; done' "$real_sleep" \
      _heartbeat --namespace "$ns" --run "$race_run" </dev/null >/dev/null 2>&1 &
    printf '%s\n' "$!" >"$race_dir/heartbeat.pid"
  )
  race_hb=$(<"$race_dir/heartbeat.pid")
  race_named() { tr '\0' ' ' <"/proc/$1/cmdline" 2>/dev/null | grep -qF -- "_heartbeat --namespace $ns --run $race_run"; }
  wait_for "the stand-in heartbeat (pid $race_hb) to carry the heartbeat's command line" race_named "$race_hb"
  # A bash of its own, as down is, so its set -e holds whatever context this case runs in. Its cat
  # removes the pidfile right after it reads it, as a heartbeat that ends there does.
  race_rc=0
  bash -c 'source "$1"
    NS=$2 RUN=$3 RUN_DIR=$4
    cat() {
      command cat "$@" || return
      [ "$*" != "-- $RUN_DIR/heartbeat.pid" ] || rm -f -- "$RUN_DIR/heartbeat.pid"
    }
    stop_daemon heartbeat' bash "$cluster" "$ns" "$race_run" "$race_dir" >"$tmp/stop-race.out" 2>&1 || race_rc=$?
  ((race_rc == 0)) || fail "stop_daemon exited $race_rc when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -s "$tmp/stop-race.out" ] || fail "stop_daemon wrote output when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -e "$race_dir/heartbeat.pid" ] || fail "the pidfile $race_dir/heartbeat.pid is back after stop_daemon"
  wait_for "the stand-in heartbeat (pid $race_hb), which stop_daemon's one read of its pidfile named, to end after its TERM" \
    all_gone "$race_hb"
)
pass "stop_daemon stops the daemon that its one read of the pidfile names, writes nothing and exits 0 when the daemon's pidfile goes right after that read"

# (s) The hold. all --keep leaves the copy up for the typing steps and replays its caller types by
# hand, but the heartbeat stops 60 s after the last command, so 15 min later any worker's up calls
# that lock stale and prints the down that deletes a copy an hour of seeding made. --keep-for, and
# cluster.sh hold, hold the run: the heartbeat renews the lock while the hold lasts, and only an
# expired hold lets the run age as an abandoned one.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-hold
run_cluster all "${up_args[@]}" --dispatch-commit "$commit_ok" --profile quick --keep-for 1h
((RC != 0)) || fail "all --keep-for without --keep was not refused"
grep -q -- '--keep-for is valid only with --keep' "$tmp/out" ||
  fail "all --keep-for without --keep did not say that the flag needs --keep: $(cat "$tmp/out")"
no_create || fail "all --keep-for without --keep created something before it refused"
export FAKE_FAST_SLEEP=60
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
hold_run=$(jq -r .data.run "$fake/lock.json")
hold_dir=$LOADTEST_CLUSTER_ROOT/$hold_run
# up has returned, so no command of the run is alive and its heartbeat stops, as (o) proves.
for ((i = 0; i < 100; i++)); do
  [ -f "$hold_dir/heartbeat.pid" ] || break
  sleep 0.1
done
run_cluster hold --namespace "$ns" --for 1h
((RC == 0)) || fail "cluster.sh hold exited $RC: $(cat "$tmp/out")"
[ -f "$hold_dir/hold-until" ] || fail "hold wrote no hold-until in $hold_dir: $(cat "$tmp/out")"
hold_hb=$(<"$hold_dir/heartbeat.pid")
hold_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
# Wait on events, not on time: the fake sleep makes each 60 s cycle return at once, so a held
# heartbeat patches again and again; three more patches after hold returned, with no command of
# the run alive, are three cycles the hold kept going. The 300 s is a hang's backstop only.
hold_patches_after=$hold_patches
for ((i = 0; i < 3000; i++)); do
  hold_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
  ((hold_patches_after < hold_patches + 3)) || break
  kill -0 "$hold_hb" 2>/dev/null || break
  sleep 0.1
done
hold_alive=no
kill -0 "$hold_hb" 2>/dev/null && hold_alive=yes
[ "$hold_alive" = yes ] ||
  fail "the heartbeat of a held run stopped although no command of it runs: 15 min later another worker's up calls the kept copy stale and prints the down that deletes it"
((hold_patches_after >= hold_patches + 3)) ||
  fail "the heartbeat of a held run patched the lock no more than before ($hold_patches_after, was $hold_patches): the kept run's lock ages and goes stale"
run_cluster status --namespace "$ns"
grep -q 'hold: until ' "$tmp/out" || fail "status does not show the hold's expiry: $(cat "$tmp/out")"
# An expired hold holds nothing, so an abandoned kept run goes stale as any other.
printf '%s\n' "$((EPOCHSECONDS - 1))" >"$hold_dir/hold-until"
hold_expired_alive=yes
for ((i = 0; i < 200; i++)); do
  kill -0 "$hold_hb" 2>/dev/null || {
    hold_expired_alive=no
    break
  }
  sleep 0.1
done
run_cluster down --namespace "$ns"
[ "$hold_expired_alive" = no ] ||
  fail "the heartbeat went on renewing the lock 20 s after the hold expired: a kept run nobody extends never goes stale"
[ ! -f "$hold_dir/hold-until" ] || fail "down left the run's hold in $hold_dir"
unset FAKE_FAST_SLEEP
pass "all refuses --keep-for without --keep; a hold keeps the heartbeat renewing the lock with no command of the run alive, status shows its expiry, down removes it, and an expired hold stops the heartbeat"

# (t) The refusal of a stale lock. The heartbeat's age alone is no proof that the run is
# abandoned: a run held for typing steps may have outlived its hold, and the down command deletes
# a copy that hours of seeding and steps made. So the refusal names the lock's holder and issue
# and says to confirm with that issue's holder, before it gives the command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-stale
write_lock "$other_run" "$(date -u -d '-20 minutes' +%Y-%m-%dT%H:%M:%SZ)"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 2)) || fail "up against a stale lock exited $RC, not 2"
stale_confirm=$(grep -n -i 'confirm' "$tmp/out" | head -n1 | cut -d: -f1 || true)
[ -n "$stale_confirm" ] ||
  fail "up's stale refusal does not say to confirm with the holder that the run is abandoned before clearing it: $(cat "$tmp/out")"
grep -qi 'confirm with issue OTHER-9' "$tmp/out" ||
  fail "the confirm instruction does not name the holder's issue OTHER-9: $(cat "$tmp/out")"
grep -q 'holder is stale: pod other-worker-3, issue OTHER-9' "$tmp/out" ||
  fail "the stale line does not name the holder pod and issue the lock holds: $(cat "$tmp/out")"
stale_down=$(grep -n -- "cluster.sh down --namespace $ns --run $other_run" "$tmp/out" | head -n1 | cut -d: -f1 || true)
[ -n "$stale_down" ] || fail "up's stale refusal no longer gives the down command: $(cat "$tmp/out")"
((stale_confirm < stale_down)) ||
  fail "up gives the down command (line $stale_down) before it says to confirm with the holder (line $stale_confirm)"
rm -f "$fake/lock.json"
pass "up's refusal of a stale lock names the holder pod and issue and says to confirm with that issue's holder that the run is abandoned, before the down command that clears it"

# (u) One PID namespace drives a run. A Legion pod runs each role in a PID namespace of its own
# over one LOADTEST_CLUSTER_ROOT, so the pids another role recorded (the run's command files, the
# daemons' pidfiles) name nothing here: a command from this one would register itself as alive for
# a heartbeat it cannot see, and ensure_daemons would start a second pair of daemons on the same
# run. Only status and down, which register no command, run from another namespace.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-pidns
# Gated as in (o), and never opened: the daemons are killed below, still in their first period,
# however long up took after it started them.
FAKE_SLEEP_GATE=$fake/root-pidns.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
pidns_run=$(jq -r .data.run "$fake/lock.json")
pidns_dir=$LOADTEST_CLUSTER_ROOT/$pidns_run
[ "$(jq -r '.pid_ns // ""' "$pidns_dir/state.json")" = "$(readlink /proc/self/ns/pid)" ] ||
  fail "up did not record its PID namespace in state.json: pid_ns is '$(jq -r '.pid_ns // ""' "$pidns_dir/state.json")', not $(readlink /proc/self/ns/pid)"
# The run as another role of the pod finds it: started in a PID namespace that is not this one.
jq '.pid_ns = "pid:[1]"' "$pidns_dir/state.json" >"$tmp/pidns-state.json"
mv "$tmp/pidns-state.json" "$pidns_dir/state.json"
chmod 600 "$pidns_dir/state.json"
for d in heartbeat sampler; do
  pidns_pid=$(<"$pidns_dir/$d.pid")
  kill -TERM -- "-$pidns_pid" 2>/dev/null || true
  rm -f "$pidns_dir/$d.pid"
done
rm -rf "$pidns_dir/commands"
run_cluster step --namespace "$ns" foreign 1 --duration 1m
((RC != 0)) || fail "a step of a run that another PID namespace started was not refused"
grep -qF 'pid:[1]' "$tmp/out" ||
  fail "the refusal does not name the PID namespace the run recorded: $(cat "$tmp/out")"
grep -qF 'only the role that ran up' "$tmp/out" ||
  fail "the refusal does not say that only the role that ran up can drive the run: $(cat "$tmp/out")"
grep -qF 'test-worker-0' "$tmp/out" || fail "the refusal does not name the holder pod: $(cat "$tmp/out")"
grep -qF 'TEST-1' "$tmp/out" || fail "the refusal does not name the holder's issue: $(cat "$tmp/out")"
[ ! -e "$pidns_dir/commands" ] ||
  fail "a command refused for its PID namespace registered itself in $pidns_dir/commands: $(ls "$pidns_dir/commands")"
[ ! -e "$pidns_dir/steps/foreign" ] || fail "the refused step made the step directory $pidns_dir/steps/foreign"
for d in heartbeat sampler; do
  [ ! -f "$pidns_dir/$d.pid" ] || fail "the refused command started the $d daemon of a run it cannot drive"
done
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status of a run that another PID namespace started exited $RC: $(cat "$tmp/out")"
grep -q "run $pidns_run" "$tmp/out" || fail "status does not name the run: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of a run that another PID namespace started exited $RC: $(cat "$tmp/out")"
[ ! -f "$fake/lock.json" ] || fail "down of a run that another PID namespace started left the lock"
grep -q 'PID namespace pid:\[1\]' "$tmp/out" ||
  fail "down does not say that it cannot stop the daemons of a run another PID namespace started: $(cat "$tmp/out")"
pass "a command of a run another PID namespace started is refused before it registers anything or starts a daemon, while status still reads the run and down still deletes it"

# (v) The Postgres data volume. On a 20Gi volume, a live replay with browser typing on the
# reference seed filled it mid-run: Postgres crash-looped with `FATAL: could not write to file
# "pg_wal/xlogtemp.49": No space left on device`, and the step's stored-order check could not even
# connect, so the step and every later one of that run measured nothing. up now sizes the claim
# (--pg-volume, or the source's size times the multiple over 0.7, refused above what the namespace's
# quota leaves beside the hub's three 114Gi claims),
# and every step reads the volume before its load and every 30 s while the load runs: too little
# free space is a failed step (kind pg_disk) that sends no load, or whose load the watcher stops,
# never a Postgres that fills its volume.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-pgdisk
# A fifth of the volume is used in the second reading of the step that keeps its room.
readonly pg_used_mid=32212254720 pg_free_mid=128849018880
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 7000Gi
((RC != 0)) || fail "up accepted --pg-volume 7000Gi, which the namespace's quota cannot hold beside NATS"
grep -q -- '--pg-volume 7000Gi is more than the 6690Gi' "$tmp/out" ||
  fail "up's refusal of --pg-volume 7000Gi does not name what the quota leaves: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --pg-volume 7000Gi"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 6691Gi
{ ((RC != 0)) && grep -q -- '--pg-volume 6691Gi is more than the 6690Gi the namespace.s quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub.s 3 claims of 114Gi take 342Gi)' "$tmp/out"; } ||
  fail "up accepted --pg-volume 6691Gi, a Gi past what the quota leaves beside the hub's claims: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --pg-volume 6691Gi"
# tenfold's default claim, production's 642.6 GiB at multiple 7 with 30% free, fits beside them.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  tenfold_claim=$(awk -v s="$SOURCE_SIZE_GIB_DEFAULT" -v m="$TENFOLD_CLAIM_MULTIPLE" -v f="$PG_CLAIM_FILL" 'BEGIN { v = s * m / f; c = int(v); if (c < v) c++; print c }')
  ((tenfold_claim == 6426 && tenfold_claim <= PG_VOLUME_MAX_GI)) ||
    fail "tenfold's default Postgres claim is ${tenfold_claim}Gi, which does not fit in the ${PG_VOLUME_MAX_GI}Gi the quota leaves beside the hub's claims"
)
# The claim of a run at a multiple: 1000 GiB at multiple 7 with 30% free is 10000Gi, above it; each
# of the two flags alone, or beside --pg-volume, is refused by name.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 1000 --claim-multiple 7
{ ((RC != 0)) && grep -q -- 'at multiple 7 with 30% free is 10000Gi, more than the 6690Gi' "$tmp/out"; } ||
  fail "up accepted a claim of 10000Gi for a 1000 GiB source at multiple 7: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 642.6
{ ((RC != 0)) && grep -q -- '--source-size-gib and --claim-multiple size the claim together' "$tmp/out"; } ||
  fail "up accepted --source-size-gib without --claim-multiple: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi --source-size-gib 10 --claim-multiple 7
{ ((RC != 0)) && grep -q -- '--pg-volume and --source-size-gib/--claim-multiple both size the Postgres claim' "$tmp/out"; } ||
  fail "up accepted --pg-volume beside --source-size-gib and --claim-multiple: $(cat "$tmp/out")"
no_create || fail "up created something before refusing the claim's flags"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150
{ ((RC != 0)) && grep -q -- "--pg-volume '150' is not a whole number of Gi" "$tmp/out"; } ||
  fail "up accepted a --pg-volume that is not a whole number of Gi: $(cat "$tmp/out")"
no_create || fail "up created something before refusing a --pg-volume that is not Gi"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up --pg-volume 150Gi exited $RC: $(cat "$tmp/out")"
pg_run=$(jq -r .data.run "$fake/lock.json")
pg_dir=$LOADTEST_CLUSTER_ROOT/$pg_run
[ "$(grep -c '^ *storage: 150Gi$' "$fake/applied.yaml")" = 1 ] ||
  fail "the Postgres claim is not the --pg-volume 150Gi it was given: $(grep -n 'storage:' "$fake/applied.yaml")"
[ "$(jq -r .postgres.volume "$pg_dir/state.json")" = 150Gi ] ||
  fail "state.json does not record the data volume: $(jq -c .postgres "$pg_dir/state.json")"
grep -q 'data volume (claim data-postgres-0 on premium-rwo): 150Gi' "$tmp/out" ||
  fail "up did not print the Postgres data volume with the other sizes: $(cat "$tmp/out")"
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"

# A step that starts with less than 15% of the volume free sends no load at all.
df_seq "$pg_size $pg_used_high $pg_free_high"
FAKE_PG_DF_SEQ=$fake/df-seq run_cluster step --namespace "$ns" pgfull 1 --duration 1m
((RC != 0)) || fail "a step that started under the free-space threshold exited 0"
! grep -q '^step-pgfull ' "$fake/runner-starts" ||
  fail "a step that started under the free-space threshold still sent load: $(grep '^step-pgfull ' "$fake/runner-starts")"
jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$pg_dir/steps/pgfull/step-failed.json" >/dev/null 2>&1 ||
  fail "a step refused for free space holds no step-failed.json reason of kind pg_disk: $(cat "$pg_dir/steps/pgfull/step-failed.json" 2>/dev/null)"
for want in '/var/lib/postgresql/copy is 150.0 GiB' '135.0 GiB used' '15.0 GiB free (10% of it)' 'under the 15% (22.5 GiB)' '--pg-volume'; do
  grep -qF -- "$want" "$tmp/out" || fail "the refusal does not name '$want': $(cat "$tmp/out")"
done
jq -e --argjson u "$pg_used_high" '.samples | length == 1 and (.[0].used_bytes == $u)' "$pg_dir/steps/pgfull/pg-disk.json" >/dev/null ||
  fail "a refused step's pg-disk.json does not hold its one reading: $(cat "$pg_dir/steps/pgfull/pg-disk.json" 2>/dev/null)"

# A step whose free space falls under the threshold mid-run: the watcher stops its runner job and
# marks the step failed, and pg-disk.json keeps the peak it reached.
df_seq "$pg_size $pg_used_low $pg_free_low" "$pg_size $pg_used_high $pg_free_high"
FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1 FAKE_FAST_SLEEP="15 30" \
  run_cluster step --namespace "$ns" pgmid 1 --duration 1m
((RC == 0)) || fail "a step whose volume filled mid-run exited $RC: $(cat "$tmp/out")"
grep -q '^step-pgmid ' "$fake/runner-starts" || fail "the step sent no load, so it tests no watcher"
jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$pg_dir/steps/pgmid/step-failed.json" >/dev/null 2>&1 ||
  fail "a step whose volume filled mid-run holds no step-failed.json reason of kind pg_disk: $(cat "$pg_dir/steps/pgmid/step-failed.json" 2>/dev/null)"
grep -qx 'step-pgmid' "$fake/runner-stops" ||
  fail "the disk watcher did not stop the step's runner job: $(cat "$fake/runner-stops" 2>/dev/null)"
jq -e --argjson peak "$pg_used_high" --argjson before "$pg_used_low" --argjson free "$pg_free_high" '
  .used_peak == $peak and .used_before == $before and .free_min == $free and .threshold_pct == 15' \
  "$pg_dir/steps/pgmid/pg-disk.json" >/dev/null ||
  fail "pg-disk.json does not hold the peak the step reached: $(cat "$pg_dir/steps/pgmid/pg-disk.json" 2>/dev/null)"
grep -q 'cgroup-merge .*/steps/pgmid ' "$fake/loadgen.log" ||
  fail "the step's after-work did not run after the watcher stopped its load"

# A step that keeps its room: no failure, and pg-disk.json holds the readings around the load.
df_seq "$pg_size $pg_used_low $pg_free_low" "$pg_size $pg_used_mid $pg_free_mid"
FAKE_PG_DF_SEQ=$fake/df-seq run_cluster step --namespace "$ns" pgok 1 --duration 1m
((RC == 0)) || fail "a step with room on the volume exited $RC: $(cat "$tmp/out")"
[ ! -f "$pg_dir/steps/pgok/step-failed.json" ] ||
  fail "a step with room on the volume was marked failed: $(cat "$pg_dir/steps/pgok/step-failed.json")"
jq -e --argjson size "$pg_size" --argjson before "$pg_used_low" --argjson after "$pg_used_mid" --argjson free "$pg_free_mid" '
  .size_bytes == $size and .used_before == $before and .used_after == $after and .used_peak == $after
  and .free_min == $free and .threshold_pct == 15 and (.samples | length) == 2
  and (.samples | map(has("at")) | all)' "$pg_dir/steps/pgok/pg-disk.json" >/dev/null ||
  fail "a normal step's pg-disk.json is wrong: $(cat "$pg_dir/steps/pgok/pg-disk.json" 2>/dev/null)"
[ "$(jq -r .postgres.volume "$pg_dir/steps/pgok/copy-meta.json")" = 150Gi ] ||
  fail "copy-meta.json does not record the data volume: $(jq -c .postgres "$pg_dir/steps/pgok/copy-meta.json")"
! grep -qx 'step-pgok' "$fake/runner-stops" 2>/dev/null ||
  fail "a step with room on the volume had its runner job stopped: $(cat "$fake/runner-stops")"
[ -z "$(find "$pg_dir/steps" -name '.pg-disk.jsonl')" ] || fail "a step left its readings file beside pg-disk.json"
unset FAKE_FAST_SLEEP
run_cluster down --namespace "$ns"
pass "up sizes the Postgres claim with --pg-volume and refuses one the quota cannot hold; a step under the free-space threshold sends no load, one that falls under it mid-run has its load stopped, both failed with kind pg_disk, and each step writes pg-disk.json"
}

part_stops() {

# (w) The liveness of what a step leaves on this pod. A step killed outright (a SIGKILL, an OOM, a
# worker turn cut short) runs neither pg_disk_watch_stop nor its EXIT trap, so its disk watcher
# read the volume every 30 s for ever and its wait on the runner job polled that job's .rc file on
# to its deadline. Step names, job names and pods repeat across runs, so the watcher would later
# record pg_disk in a dead step's directory and stop a new run's job of the same name, and the
# wait would TERM a new run's job of that name at the dead step's deadline.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-watchkill
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
kill_run=$(jq -r .data.run "$fake/lock.json")
kill_dir=$LOADTEST_CLUSTER_ROOT/$kill_run/steps/pgkill
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
# The step's load never ends (FAKE_RC_UNTIL_STOP) and the volume has room, so the watcher polls
# on. Its own 30 s poll is a fast sleep, which it records in sleep.log. The step's shell sits in
# runner_wait's 15 s nap when the kill arrives, as a step does while its load runs: that nap holds
# at a gate (FAKE_SLEEP_GATE on 15 s) until the case has killed the step, and every nap of the wait
# from then on is a fast one.
df_seq "$pg_size $pg_used_low $pg_free_low"
: >"$fake/sleep.log"
FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1 FAKE_FAST_SLEEP="15 30" \
  FAKE_SLEEP_GATE=$fake/root-watchkill.gate FAKE_SLEEP_GATE_SECONDS=15 \
  bash "$cluster" step --namespace "$ns" pgkill 1 --duration 1m >"$tmp/out" 2>&1 &
kill_step=$!
# The waits in this case are the step's own doing, never a stretch of wall clock: this one ends
# once the watcher has taken its first nap, which the fake sleep records, and the wait on the
# runner job has read the job's .rc once (FAKE_RC_UNTIL_STOP counts it in rc-polls), after which it
# naps at the gate; and at once if the step ends first.
watching=no
while kill -0 "$kill_step" 2>/dev/null; do
  if grep -qx 30 "$fake/sleep.log" && [ -f "$fake/rc-polls" ]; then
    watching=yes
    break
  fi
  sleep 0.05
done
[ "$watching" = yes ] ||
  fail "the step ended before its disk watcher took its first 30 s nap and its wait read the job's .rc, so it read the volume through no watcher or waited on no job: $(cat "$tmp/out")"
# The two subshells the SIGKILL leaves behind: the disk watcher, and the wait on the runner job
# in its command substitution. Each ends at its own next poll, and the assertions below wait for
# exactly these pids, so no clock decides how long a loaded box may take to reach that poll.
mapfile -t kill_kids < <(pgrep -P "$kill_step")
((${#kill_kids[@]} >= 2)) ||
  fail "the step shell has ${#kill_kids[@]} children, not its disk watcher and its wait on the runner job: $(cat "$tmp/out")"
kill -KILL "$kill_step"
# The zombie reaped, so the pid the watcher and the wait hold names no process any more. A watcher
# that is gone takes no 30 s nap and reads the volume no more; the step's runner_wait, in a
# command substitution the kill leaves behind too, naps at the gate and reads no volume, so the
# fake kubectl's df is the watcher's read alone.
wait "$kill_step" 2>/dev/null || true
# The wait's reads of its job's .rc so far, every one made before the kill: it naps at the gate
# until the gate opens just below, so its next poll is its first after the kill.
kill_rcs=$(grep -c -- "exec $runner_pod -c runner -- cat /work/logs/step-pgkill.rc" "$fake/kubectl.log" || true)
: >"$fake/root-watchkill.gate"
# The watcher's own poll after the kill, which it says it stops at, or both subshells gone: no
# assertion, since a watcher that polls on fails the counts below.
# watcher_stopped_or_gone: the watcher said it stops, or the watcher and the wait have both ended.
watcher_stopped_or_gone() { grep -q 'disk watcher' "$tmp/out" || all_gone "${kill_kids[@]}"; }
wait_for "the killed step's disk watcher to say it stops at its poll after the kill, or it and the wait on the runner job (pids ${kill_kids[*]}) to end" \
  watcher_stopped_or_gone
# From here the volume is under the threshold: a watcher still polling records the dead step
# failed and stops the job step-pgkill, which a later run of a step of that name would be.
df_seq "$pg_size $pg_used_high $pg_free_high"
: >"$fake/sleep.log"
kill_dfs=$(grep -c -- 'df -B1 --output' "$fake/kubectl.log" || true)
# The step's wait on its runner job is a command substitution, a subshell of its own that the
# SIGKILL does not reach either. Left alone it polls /work/logs/step-pgkill.rc on and, at the
# step's deadline, TERMs the pid that job's .pid file names in whatever pod is named runner --
# which a later run's step of that name would be. Given the step shell's pid and start time it
# ends at its next poll instead, as the watcher does, so the kill leaves nothing of the step
# running here and no job is stopped. Nothing but cluster.sh ends them: the cleanup's kill of
# this suite's steps runs long after this.
# own_kids_gone PID...: whether none of the pids runs, for wait_for; prints this suite's step
# processes still running when one does.
own_kids_gone() {
  all_gone "$@" && return 0
  own_steps
  return 1
}
wait_for "the killed step's disk watcher and its wait on the runner job (pids ${kill_kids[*]}) to end at their next poll; polling on, the watcher records pg_disk in a dead step's directory and the wait stops the job step-pgkill at the step's deadline, which a later run's step of that name would be" \
  own_kids_gone "${kill_kids[@]}"
kill_rcs_after=$(grep -c -- "exec $runner_pod -c runner -- cat /work/logs/step-pgkill.rc" "$fake/kubectl.log" || true)
[ "$kill_rcs_after" = "$kill_rcs" ] ||
  fail "the killed step's wait on its runner job read the job's .rc $((kill_rcs_after - kill_rcs)) more times after the kill before it ended: it polls on, and at the step's deadline stops the job step-pgkill, which a later run's step of that name would be"
kill_dfs_after=$(grep -c -- 'df -B1 --output' "$fake/kubectl.log" || true)
! grep -qx 'step-pgkill' "$fake/runner-stops" 2>/dev/null ||
  fail "the disk watcher of a killed step stopped the runner job step-pgkill after the kill: $(cat "$fake/runner-stops")"
[ ! -f "$kill_dir/step-failed.json" ] ||
  fail "the disk watcher of a killed step recorded it failed: $(cat "$kill_dir/step-failed.json")"
[ "$kill_dfs_after" = "$kill_dfs" ] ||
  fail "the killed step's disk watcher made $((kill_dfs_after - kill_dfs)) more reads of the volume before it ended: it reads on under the threshold"
! grep -qx 30 "$fake/sleep.log" ||
  fail "the killed step's disk watcher took $(grep -cx 30 "$fake/sleep.log") more 30 s naps after it was reaped: it polls on for ever"
[ -z "$(own_steps)" ] ||
  fail "the step still runs here although its disk watcher and its wait on the runner job ended: $(own_steps | tr '\n' ';')"
! grep -qx 'step-pgkill' "$fake/runner-stops" 2>/dev/null ||
  fail "the killed step's wait on its runner job stopped step-pgkill: $(cat "$fake/runner-stops")"
unset FAKE_FAST_SLEEP
run_cluster down --namespace "$ns"
# The same rule with a bound small enough to reach, the step's own being its window, grace and
# drain away: a wait whose step shell is gone ends at its first poll, printing nothing its caller
# would read as an exit status; a wait at its deadline stops nothing once the lock names another
# run, and neither does the step's own way out, which that wait starts (the step shell reads the
# wait's output under errexit, so it ends there and runs its EXIT trap: step_at_exit,
# typing_stop_at_exit, typing_stop, which would TERM typing-<name> and remove that step's
# document list in
# the pod named runner -- another run's by then); and a wait with no pid and start time (seed,
# seed-refs, seed-finish and typing_stop) is what it was, stopping its job at the deadline while
# the lock is its own run's.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$kill_run"
  mkdir -p "$RUN_DIR/logs" "$kill_dir"
  rm -f -- "$fake/runner-stops" "$fake/rc-polls"
  # The wait's own 15 s poll is a fast sleep here: the last wait below stops its job and then
  # polls its .rc once more, as a wait that stopped a job does, and no assertion waits on a clock.
  export FAKE_RC_UNTIL_STOP=1 FAKE_FAST_SLEEP=15
  sleep 60 &
  gone=$!
  gone_start=$(proc_start "$gone")
  kill -KILL "$gone"
  wait "$gone" 2>/dev/null || true
  wait_rc=0
  wait_out=$(runner_wait step-pgkill 2 "$RUN_DIR/logs" "$gone" "$gone_start" 2>/dev/null) || wait_rc=$?
  ! grep -qx 'step-pgkill' "$fake/runner-stops" 2>/dev/null ||
    fail "a wait whose step shell is gone stopped the runner job step-pgkill: $(cat "$fake/runner-stops")"
  [ -z "$wait_out" ] ||
    fail "a wait whose step shell is gone printed '$wait_out', which its caller reads as the job's exit status"
  ((wait_rc != 0)) || fail "a wait whose step shell is gone returned 0, which its caller reads as a job that ended"
  write_lock "$other_run" "$(utc_now)"
  self=$BASHPID
  self_start=$(proc_start "$self")
  wait_rc=0
  wait_out=$(runner_wait step-pgkill 0 "$RUN_DIR/logs" "$self" "$self_start" 2>/dev/null) || wait_rc=$?
  ! grep -qx 'step-pgkill' "$fake/runner-stops" 2>/dev/null ||
    fail "a wait at its deadline stopped step-pgkill although the lock names run $other_run: $(cat "$fake/runner-stops")"
  ((wait_rc != 0)) || fail "a wait that ended because the lock names another run returned 0"
  # What the step shell does next on that path: its EXIT trap, with the typing of a --typing step
  # still running as job typing-pgkill and its document list in TYPING_DIR.
  TYPING=1 TYPING_PEERS=2 TYPING_RATE=5 TYPING_DOCS=1
  TYPING_LIST=(doc-1)
  TYPING_STEP=(pgkill "$kill_dir")
  docs_rms=$(grep -c -- "rm -f $TYPING_DIR/pgkill.docs" "$fake/kubectl.log" || true)
  typing_stop_at_exit
  ! grep -qx 'typing-pgkill' "$fake/runner-stops" 2>/dev/null ||
    fail "the EXIT trap of a step that ended because the lock names run $other_run stopped the browser typing job typing-pgkill, which that run's typing is: $(cat "$fake/runner-stops")"
  [ "$(grep -c -- "rm -f $TYPING_DIR/pgkill.docs" "$fake/kubectl.log" || true)" = "$docs_rms" ] ||
    fail "that EXIT trap removed the step's typing document list from the runner, which is run $other_run's pod now"
  [ ! -e "$kill_dir/browsertype.json" ] && [ ! -e "$kill_dir/browsertype.txt" ] ||
    fail "that EXIT trap wrote a browsertype record of a job it must not touch: $(names "$kill_dir")"
  # The lock is this run's again, so a wait with no pid and start time stops its job as it did.
  write_lock "$kill_run" "$(utc_now)"
  rm -f -- "$fake/rc-polls"
  wait_out=$(runner_wait step-pgkill 0 "$RUN_DIR/logs" 2>/dev/null)
  [ "$wait_out" = timeout ] ||
    fail "a wait with no pid and start time printed '$wait_out' past its deadline, not timeout"
  grep -qx 'step-pgkill' "$fake/runner-stops" ||
    fail "a wait with no pid and start time did not stop its job past its deadline: $(cat "$fake/runner-stops" 2>/dev/null)"
)
rm -f -- "$fake/lock.json"
pass "the disk watcher and the runner-job wait of a step that was killed outright stop at their next poll, record nothing and stop no runner job; a wait stops no job at its deadline once the lock names another run, and the step's EXIT trap then stops no browser typing and removes no document list there"

# (x) A copy-back where heap.txt alone did not come back. Every other file of the step is here,
# so the step is a complete one: marking it failed (kind copy_back) would drop its row from the
# curves and the tables for a heap profile they take no number from. It is a note and the marker
# heap-missing.txt instead, and the runner keeps that heap.txt, the step's other files removed
# from it; an existence check that failed says so in its own words and leaves the runner whole,
# since the heap.txt that may be there would go with the rest. The marker is collected with the
# step, inside its tar, so it must say what the removal did and not what it was about to try: a
# removal that failed leaves every file of the step in the runner, and the marker says so.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-heapback
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
heap_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/steps/heapcut
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
FAKE_HEAP_COPY_FAIL=1 run_cluster step --namespace "$ns" heapcut 1 --duration 1m
unset FAKE_HEAP_COPY_FAIL
((RC == 0)) || fail "a step whose heap.txt alone did not come back exited $RC: $(cat "$tmp/out")"
[ ! -f "$heap_dir/step-failed.json" ] ||
  fail "a step whose heap.txt alone did not come back was marked failed, so the curves and the tables lose its row: $(cat "$heap_dir/step-failed.json")"
[ -f "$heap_dir/summary.json" ] || fail "the step's summary.json did not come back: $(names "$heap_dir")"
[ ! -e "$heap_dir/heap.txt" ] && [ ! -e "$heap_dir/heap.txt.part" ] ||
  fail "the step directory holds a heap.txt the runner never sent whole: $(names "$heap_dir")"
heap_note='heap.txt (the step-end heap profile in text) was not copied back; it stays in the runner at /work/steps/heapcut/heap.txt; every other file of the step is here and was removed from the runner, and codepaths shows - for the MemStats rows.'
grep -qF "step heapcut: $heap_note" "$tmp/out" ||
  fail "the step does not say that heap.txt alone was not copied back: $(cat "$tmp/out")"
[ "$(cat "$heap_dir/heap-missing.txt" 2>/dev/null)" = "$heap_note" ] ||
  fail "the step directory keeps no heap-missing.txt holding the note: $(cat "$heap_dir/heap-missing.txt" 2>/dev/null)"
! grep -q -- "exec $runner_pod -c runner -- rm -rf /work/steps/heapcut " "$fake/kubectl.log" ||
  fail "the runner's step directory was removed whole although heap.txt stayed in it"
grep -qx heapcut "$fake/runner-heap-kept" 2>/dev/null ||
  fail "the step's other files were not removed from the runner, heap.txt apart: $(grep -c . "$fake/runner-heap-kept" 2>/dev/null)"
# The existence check itself failing: nothing of the step is removed from the runner, since a
# heap.txt that is there would go with it, and the note says what could not be read.
rm -f -- "$fake/runner-heap-kept"
heap_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/steps/heapask
FAKE_HEAP_EXISTS_FAIL=1 run_cluster step --namespace "$ns" heapask 1 --duration 1m
unset FAKE_HEAP_EXISTS_FAIL
((RC == 0)) || fail "a step whose heap.txt existence check failed exited $RC: $(cat "$tmp/out")"
[ ! -f "$heap_dir/step-failed.json" ] ||
  fail "a step whose heap.txt existence check failed was marked failed: $(cat "$heap_dir/step-failed.json")"
[ -f "$heap_dir/summary.json" ] || fail "the step's summary.json did not come back: $(names "$heap_dir")"
heap_ask_note='could not read whether /work/steps/heapask/heap.txt exists; the rest of the step is here, and codepaths shows - for the MemStats rows. Nothing of the step was removed from the runner.'
grep -qF "step heapask: $heap_ask_note" "$tmp/out" ||
  fail "the step does not say that the heap.txt existence check failed: $(cat "$tmp/out")"
[ "$(cat "$heap_dir/heap-missing.txt" 2>/dev/null)" = "$heap_ask_note" ] ||
  fail "the step directory keeps no heap-missing.txt holding that note: $(cat "$heap_dir/heap-missing.txt" 2>/dev/null)"
{ ! grep -q -- "exec $runner_pod -c runner -- rm -rf /work/steps/heapask " "$fake/kubectl.log" && [ ! -s "$fake/runner-heap-kept" ]; } ||
  fail "something of the step was removed from the runner although it is not known whether heap.txt is there"
# The removal of the step's other files failing too: the note and the marker say that every file
# of the step stays in the runner, never that they were removed.
rm -f -- "$fake/runner-heap-kept"
heap_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")/steps/heapstay
FAKE_HEAP_COPY_FAIL=1 FAKE_HEAP_KEEP_REMOVE_FAIL=1 run_cluster step --namespace "$ns" heapstay 1 --duration 1m
unset FAKE_HEAP_COPY_FAIL FAKE_HEAP_KEEP_REMOVE_FAIL
((RC == 0)) || fail "a step whose heap.txt and whose removal both failed exited $RC: $(cat "$tmp/out")"
[ ! -f "$heap_dir/step-failed.json" ] ||
  fail "a step whose heap.txt alone did not come back was marked failed because the removal failed too: $(cat "$heap_dir/step-failed.json")"
[ -f "$heap_dir/summary.json" ] || fail "the step's summary.json did not come back: $(names "$heap_dir")"
heap_stay_note='heap.txt (the step-end heap profile in text) was not copied back; it stays in the runner at /work/steps/heapstay/heap.txt; every other file of the step is here; removing them from the runner failed, so they stay at /work/steps/heapstay, and codepaths shows - for the MemStats rows.'
[ "$(cat "$heap_dir/heap-missing.txt" 2>/dev/null)" = "$heap_stay_note" ] ||
  fail "heap-missing.txt, which collect packs with the step, does not say that the removal failed and the step's files stay in the runner: $(cat "$heap_dir/heap-missing.txt" 2>/dev/null)"
grep -qF "step heapstay: $heap_stay_note" "$tmp/out" ||
  fail "the step does not say that the removal of its files from the runner failed: $(cat "$tmp/out")"
[ ! -s "$fake/runner-heap-kept" ] ||
  fail "the runner recorded a removal although it failed: $(cat "$fake/runner-heap-kept")"
run_cluster down --namespace "$ns"
pass "a step whose heap.txt alone did not come back is complete, says so in a note and in heap-missing.txt written from what the removal did, and the runner keeps that heap.txt alone, or every file of the step when that removal failed; an existence check that failed removes nothing there"

# (y) The copy answers to fixed names -- the pods runner and postgres-0, the deployments dispatch
# and listener -- so every one of them reaches whatever run holds the namespace now. Once the
# lock names another run this run's files, pids and job names say nothing about who owns what
# they point at, and a stop, a write, a scale or a removal of this run's would hit that run's
# copy. So every write, kill and removal in those pods goes through one of five helpers that
# read the lock first -- runner_exec, postgres_exec, psql_write, runner_put, scale_to -- and each
# leaves the copy alone, saying which pod or deployment; a command whose --run names a run the
# lock does not is refused before it registers itself, naming both runs; and collect, which
# reads this pod's run directory and reaches no pod at all, packs and uploads its own run with
# such a --run, since nothing it does can touch the run that holds the namespace.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-othersrun
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
own_run=$(jq -r .data.run "$fake/lock.json")
own_dir=$LOADTEST_CLUSTER_ROOT/$own_run
# A run with results of its own, for the collect below.
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
run_cluster step --namespace "$ns" packed 1 --duration 1m
((RC == 0)) || fail "the step packed exited $RC: $(cat "$tmp/out")"
# The namespace is another run's from here: the lock says so, whatever this pod still holds.
write_lock "$other_run" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
guard_out=$tmp/guard.out
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$own_run"
  rm -f -- "$fake/runner-stops" "$fake/runner-starts" "$fake/runner-heap-kept"
  guard_rc=0
  runner_stop step-guard 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "runner_stop returned 0 although the lock names run $other_run"
  [ ! -s "$fake/runner-stops" ] ||
    fail "runner_stop TERMed the runner job step-guard, which is run $other_run's now: $(cat "$fake/runner-stops")"
  grep -qF "the lock no longer names run $own_run" "$guard_out" ||
    fail "runner_stop did not say why it stopped nothing: $(cat "$guard_out")"
  grep -qF 'the runner pod' "$guard_out" ||
    fail "runner_stop did not name the pod it left alone: $(cat "$guard_out")"
  guard_rc=0
  runner_step_remove guard 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "runner_step_remove returned 0 although the lock names run $other_run"
  ! grep -q -- "exec $runner_pod -c runner -- rm -rf /work/steps/guard " "$fake/kubectl.log" ||
    fail "runner_step_remove removed a step directory from run $other_run's runner"
  grep -qF 'they stay at /work/steps/guard' "$guard_out" ||
    fail "runner_step_remove did not say what it left in the runner: $(cat "$guard_out")"
  TYPING=1 TYPING_PEERS=2 TYPING_RATE=5 TYPING_DOCS=1
  TYPING_LIST=(doc-1)
  mkdir -p "$own_dir/steps/guard"
  # The document list: the runner holds /work/browsertype already (up put it there), so
  # put_executable copies nothing and that list's runner_put is typing_start's first call that
  # reaches the pod. Unguarded it would write this run's documents into the runner pod of run
  # $other_run and type into that run's copy.
  guard_rc=0
  starts=$(grep -c -- 'typing-guard /work/browsertype' "$fake/runner-starts" 2>/dev/null || true)
  copies=$(grep -c -- ' cp ' "$fake/kubectl.log" || true)
  (typing_start guard "$own_dir/steps/guard" 60) 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "typing_start returned 0 although the lock names run $other_run"
  [ ! -e "$fake/runner$TYPING_DIR/guard.docs" ] ||
    fail "typing_start's document list lies in the pod named runner, which is run $other_run's now"
  [ "$(grep -c -- ' cp ' "$fake/kubectl.log" || true)" = "$copies" ] ||
    fail "typing_start copied a file into run $other_run's runner: the runner holds browsertype already, so put_executable must copy nothing and the document list's runner_put must guard itself"
  [ "$(grep -c -- 'typing-guard /work/browsertype' "$fake/runner-starts" 2>/dev/null || true)" = "$starts" ] ||
    fail "typing_start started the browser typing job in run $other_run's runner pod: $(grep -- 'typing-guard /work/browsertype' "$fake/runner-starts")"
  grep -qF 'the runner pod' "$guard_out" ||
    fail "typing_start did not name the pod it left alone: $(cat "$guard_out")"
  typing_stop guard "$own_dir/steps/guard" 2>"$guard_out" ||
    fail "typing_stop returned non-zero while the lock names run $other_run; its callers treat that as a failure"
  [ ! -s "$fake/runner-stops" ] ||
    fail "typing_stop TERMed the browser typing job of run $other_run's copy: $(cat "$fake/runner-stops")"
  [ ! -e "$own_dir/steps/guard/browsertype.json" ] ||
    fail "typing_stop wrote a browsertype record of a job it never stopped"
  grep -qF 'typing-guard' "$guard_out" || fail "typing_stop did not name what it left alone: $(cat "$guard_out")"
  scales=$(grep -c -- 'scale deployment' "$fake/kubectl.log" || true)
  guard_rc=0
  (stop_copy) 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "stop_copy returned 0 although the lock names run $other_run"
  [ "$(grep -c -- 'scale deployment' "$fake/kubectl.log" || true)" = "$scales" ] ||
    fail "stop_copy scaled run $other_run's Dispatch or listener: $(grep -- 'scale deployment' "$fake/kubectl.log" | tail -n2)"
  grep -qF 'refusing to scale deployment dispatch to 0' "$guard_out" ||
    fail "stop_copy did not refuse the scale in its own words: $(cat "$guard_out")"
  grep -qF "the lock no longer names run $own_run" "$guard_out" ||
    fail "stop_copy did not say whose copy it left alone: $(cat "$guard_out")"
  guard_rc=0
  (runner_start step-guard /work/loadgen run) 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "runner_start returned 0 although the lock names run $other_run"
  [ ! -s "$fake/runner-starts" ] ||
    fail "runner_start sent a job into run $other_run's runner pod: $(cat "$fake/runner-starts")"
  grep -qF 'the runner pod' "$guard_out" || fail "runner_start did not say which pod it left alone: $(cat "$guard_out")"
  guard_rc=0
  calls=$(own_calls_mark)
  (runner_put "$cluster" /work/loadgen) 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "runner_put returned 0 although the lock names run $other_run"
  new_calls=$(own_calls_since "$calls")
  ! grep -q -- ' cp ' <<<"$new_calls" || fail "runner_put copied into run $other_run's runner pod: $(grep -- ' cp ' <<<"$new_calls")"
  guard_rc=0
  psqls=$(grep -c -- 'exec postgres-0 -c postgres -- psql' "$fake/kubectl.log" || true)
  psql_write postgres 'drop database if exists dispatch with (force)' 2>"$guard_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "psql_write returned 0 although the lock names run $other_run"
  [ "$(grep -c -- 'exec postgres-0 -c postgres -- psql' "$fake/kubectl.log" || true)" = "$psqls" ] ||
    fail "psql_write ran SQL in run $other_run's Postgres pod: $(grep -- 'exec postgres-0 -c postgres -- psql' "$fake/kubectl.log" | tail -n1)"
  grep -qF 'the Postgres pod postgres-0' "$guard_out" ||
    fail "psql_write did not name the pod it left alone: $(cat "$guard_out")"
)
# collect reads this pod's run directory and runs loadgen here, so it packs and uploads run
# $own_run while run $other_run holds the namespace, without reading the lock at all.
: >"$fake/dispatch.log"
collect_calls=$(own_calls_mark)
run_cluster collect --namespace "$ns" --run "$own_run" --upload-issue TEST-1
((RC == 0)) || fail "collect --run $own_run exited $RC while the lock names run $other_run: $(cat "$tmp/out")"
[ -f "$own_dir/TABLES.md" ] || fail "collect --run $own_run wrote no TABLES.md: $(cat "$tmp/out")"
own_results=$(find "$own_dir/upload" -name 'cluster-load-test-*-raw-results.tar.zst.part00' | head -n1)
[ -n "$own_results" ] || fail "collect --run $own_run packed no part of phase results"
grep -q -- "--name ${own_results##*/}" "$fake/dispatch.log" ||
  fail "collect --run $own_run uploaded no part: $(cat "$fake/dispatch.log")"
collect_own=$(own_calls_since "$collect_calls")
! grep -q 'configmap dispatch-loadtest-lock' <<<"$collect_own" ||
  fail "collect --run $own_run read the lock, which names another run, although it reaches no pod of the copy"
# A command that drives the copy, named by --run, is refused before it drives run $other_run's.
run_cluster step --namespace "$ns" --run "$own_run" guardstep 1 --duration 1m
((RC != 0)) || fail "step --run $own_run ran although the lock names run $other_run: $(cat "$tmp/out")"
{ grep -qF "$own_run" "$tmp/out" && grep -qF "$other_run" "$tmp/out"; } ||
  fail "the refusal of --run $own_run does not name both runs: $(cat "$tmp/out")"
[ ! -e "$own_dir/steps/guardstep" ] || fail "the refused step made the step directory $own_dir/steps/guardstep"
run_cluster down --namespace "$ns" --run "$own_run"
((RC == 0)) || fail "down --run $own_run exited $RC: $(cat "$tmp/out")"
[ -f "$fake/lock.json" ] || fail "down --run $own_run deleted run $other_run's lock"
rm -f -- "$fake/lock.json"
pass "with the lock naming another run, runner_stop, runner_step_remove and typing_stop touch nothing of the copy, runner_start, runner_put, typing_start's document list, psql_write and stop_copy refuse outright, each naming the pod or deployment it left alone, a command whose --run names this run is refused, naming both runs, and collect packs and uploads that run without reading the lock"

# (z) The daemons' lock read. cmd__heartbeat and cmd__sampler come through use_run any-run,
# which reads no lock when --run names their run, as the daemons' own --run does; only after
# that do they write the pidfile that start_daemon waits for. So a refused API server
# connection would kill both daemons and the command
# that started them -- up right after it took the lock, every later command at ensure_daemons --
# although the parent read the lock already and the heartbeat's own loop was built to outlive
# exactly these errors (its patch tests the lock's run id, and a lock that names another run
# ends it).
#
# The guard fails closed ((aa) below), so up itself now stops at the first write into the copy
# it cannot read the lock for -- the buckets it makes on the copy's NATS (nats_provision), right
# before the scale that starts Dispatch and the listener, which comes after the heartbeat and
# before the sampler. This case takes that refusal and starts the
# sampler the way up starts it, the reads still failing, so that both daemons' pidfiles are
# still proved written with no lock read of their own.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-lockread
# Gated as in (o), and never opened: down below stops both daemons, and until then they stay in
# their first period. Past it the heartbeat, with no command of the run alive, would stop and take
# its pidfile with it, so the checks below would depend on coming within 60 s of its start.
FAKE_LOCK_GET_FAIL=1 FAKE_FAST_SLEEP=2 FAKE_SLEEP_GATE=$fake/root-lockread.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) ||
  fail "up ran through although no read of the lock answered after it took one: the guard before a write into the copy fails closed: $(cat "$tmp/out")"
grep -qF "could not read the lock dispatch-loadtest-lock in $ns after 3 tries" "$tmp/out" ||
  fail "up did not stop at the guard of a write into the copy, naming the reads that failed: $(cat "$tmp/out")"
lockread_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
# The sampler, which up starts after that scale, started here exactly as up starts it.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "${lockread_dir##*/}"
  export FAKE_LOCK_GET_FAIL=1 FAKE_SLEEP_GATE=$fake/root-lockread.gate
  start_daemon sampler
) || fail "the sampler did not start while every read of the lock fails: $(cat "$lockread_dir/logs/sampler.log" 2>/dev/null)"
for daemon in heartbeat sampler; do
  [ -f "$lockread_dir/$daemon.pid" ] ||
    fail "no $daemon started: it writes its pidfile only after a lock read that nothing retries ($(cat "$lockread_dir/logs/$daemon.log" 2>/dev/null))"
  kill -0 "$(<"$lockread_dir/$daemon.pid")" 2>/dev/null ||
    fail "the $daemon of run ${lockread_dir##*/} is not running: $(cat "$lockread_dir/logs/$daemon.log" 2>/dev/null)"
  ! grep -q 'could not read ConfigMap' "$lockread_dir/logs/$daemon.log" ||
    fail "the $daemon read the lock before it wrote its pidfile: $(cat "$lockread_dir/logs/$daemon.log")"
done
unset FAKE_LOCK_GET_FAIL
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "the daemons write their pidfile without reading the lock, so both start although every read of the lock fails, while the guard stops up itself at the first write into the copy"

# (aa) The guard fails closed. Reading the lock is how a write, a kill or a removal in the copy's
# fixed names -- the pods runner and postgres-0, the deployments dispatch and listener -- tells
# this run's copy from the copy of the run that holds the namespace now. A read that fails says
# nothing about whose that copy is, so it may not pass for this run's: the guard reads again, 3
# tries 2 s apart, and once every try has failed it stops its caller, which then kills, removes
# and writes nothing there and says why, in the words of that last failed read: the guard is the
# only one who saw them, and without them the note says a read failed and not what the API
# server answered. A read that answers after one that failed is an answer, and the caller acts
# on it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-lockclosed
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
closed_run=$(jq -r .data.run "$fake/lock.json")
closed_out=$tmp/guard-closed.out
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$closed_run"
  # The 2 s between two tries is the guard's own nap, which the fake sleep records and returns
  # from at once.
  export FAKE_FAST_SLEEP=2 FAKE_LOCK_GET_FAIL=1
  rm -f -- "$fake/runner-stops" "$fake/lock-get-fails"
  : >"$fake/sleep.log"
  reads=$(grep -c 'get configmap dispatch-loadtest-lock' "$fake/kubectl.log" || true)
  guard_rc=0
  runner_stop step-closed 2>"$closed_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "runner_stop returned 0 although no read of the lock answered"
  [ ! -s "$fake/runner-stops" ] ||
    fail "runner_stop TERMed the runner job step-closed although it could not read the lock: $(cat "$fake/runner-stops")"
  grep -qF "could not read the lock dispatch-loadtest-lock in $ns after 3 tries" "$closed_out" ||
    fail "runner_stop did not say that no read of the lock answered: $(cat "$closed_out")"
  grep -qF 'The connection to the server 10.0.0.1:443 was refused' "$closed_out" ||
    fail "runner_stop's note does not carry what the failed read of the lock said: $(cat "$closed_out")"
  grep -qF 'the runner pod' "$closed_out" ||
    fail "runner_stop did not name the pod it left alone: $(cat "$closed_out")"
  tries=$(($(grep -c 'get configmap dispatch-loadtest-lock' "$fake/kubectl.log" || true) - reads))
  ((tries == 3)) || fail "the guard read the lock $tries times, not the 3 tries it gives a read that fails"
  [ "$(grep -cx 2 "$fake/sleep.log")" = 2 ] ||
    fail "the guard waited $(grep -cx 2 "$fake/sleep.log") times 2 s between its tries, not twice"
  guard_rc=0
  runner_step_remove closed 2>"$closed_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "runner_step_remove returned 0 although no read of the lock answered"
  ! grep -q -- "exec $runner_pod -c runner -- rm -rf /work/steps/closed " "$fake/kubectl.log" ||
    fail "runner_step_remove removed a step directory from a runner pod it could not read the lock for"
  grep -qF 'they stay at /work/steps/closed' "$closed_out" ||
    fail "runner_step_remove did not say what it left in the runner: $(cat "$closed_out")"
  guard_rc=0
  removals=$(grep -c -- 'exec postgres-0 -c postgres -- rm -f' "$fake/kubectl.log" || true)
  postgres_exec rm -f /var/lib/postgresql/copy/replay-seed.dump 2>"$closed_out" || guard_rc=$?
  ((guard_rc != 0)) || fail "postgres_exec returned 0 although no read of the lock answered"
  [ "$(grep -c -- 'exec postgres-0 -c postgres -- rm -f' "$fake/kubectl.log" || true)" = "$removals" ] ||
    fail "postgres_exec removed the replay dump from a Postgres pod it could not read the lock for: $(grep -- 'exec postgres-0 -c postgres -- rm -f' "$fake/kubectl.log" | tail -n1)"
  grep -qF "could not read the lock dispatch-loadtest-lock in $ns after 3 tries" "$closed_out" ||
    fail "postgres_exec did not say that no read of the lock answered: $(cat "$closed_out")"
  grep -qF 'the Postgres pod postgres-0' "$closed_out" ||
    fail "postgres_exec did not name the pod it left alone: $(cat "$closed_out")"
  # The other side: the first read fails and the next answers the lock, which names this run, so
  # the caller acts.
  export FAKE_LOCK_GET_FAIL_TIMES=1
  rm -f -- "$fake/lock-get-fails" "$fake/runner-stops"
  runner_stop step-closed 2>"$closed_out" ||
    fail "runner_stop returned non-zero although the read after the failed one answered the lock: $(cat "$closed_out")"
  grep -qx step-closed "$fake/runner-stops" 2>/dev/null ||
    fail "runner_stop TERMed no job although the read after the failed one answered the lock: $(cat "$closed_out")"
)
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
rm -f -- "$fake/lock-get-fails"
pass "a guarded write, kill or removal whose every read of the lock fails stops after 3 tries 2 s apart, touching nothing of the copy, saying so and carrying what that read said, and one whose read answers after a failed try acts"
}

part_waits() {

# keep_timer_readings FILE: in a shell that has sourced cluster.sh, timer_now also appends each
# reading to FILE, "WHAT SECOND" a line: the record of the clock runner_wait and pg_disk_watch_stop
# judge their bounds by, which the bounds of (dd) and (ee) are held to, rather than to this test's
# own clock. Where the case has made FAKE_DIR/clock, that clock is the fake one, which only the
# fake sleep's recorded waits move: a wait whose polls are fast sleeps then reaches a bound of
# seconds or minutes at the poll that would reach it in production, with no real second passing.
# shellcheck disable=SC2317 # timer_now runs where cluster.sh's waits call it, by name
keep_timer_readings() {
  timer_readings=$1
  : >"$timer_readings"
  timer_now() {
    if [ -f "$FAKE_DIR/clock" ]; then NOW=$(<"$FAKE_DIR/clock"); else NOW=$EPOCHSECONDS; fi
    printf '%s %s\n' "$*" "$NOW" >>"$timer_readings"
  }
}

# timer_lags PREFIX: for each reading in timer_readings whose WHAT starts with PREFIX, how many
# seconds past the second it judged (its due= or deadline=) it was read, one a line, in order.
timer_lags() {
  awk -v p="$1 " 'index($0, p) == 1 { d = $0; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d); print $NF - d }' \
    "$timer_readings"
}

# ends_at_bound PREFIX BOUND: the readings of PREFIX (timer_lags) stay under BOUND seconds past
# their second until the last, which is at or past it: the wait ended at its first judgment past
# its bound, by its own clock, neither before its bound nor at a later one. Prints the lags when not.
ends_at_bound() {
  timer_lags "$1" | awk -v b="$2" '
    { lag[NR] = $1 }
    END {
      ok = NR > 0 && lag[NR] >= b
      for (i = 1; i < NR; i++) if (lag[i] >= b) ok = 0
      if (!ok) { for (i = 1; i <= NR; i++) printf "%s ", lag[i]; exit 1 }
    }'
}

# armed_after AT NEXT SECONDS: the first reading whose WHAT starts with NEXT, after the last that
# starts with AT, judges the second SECONDS after that reading of AT: the deadline the wait armed
# when it acted at AT. Prints both readings when not.
armed_after() {
  awk -v at="$1 " -v next_="$2 " -v s="$3" '
    index($0, at) == 1 { t = $NF; armed = ""; seen = 1; next }
    seen && armed == "" && index($0, next_) == 1 { armed = $0 }
    END {
      d = armed; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d)
      if (!seen || armed == "" || d + 0 != t + s) { printf "%s at %s, then %s", at, t, armed; exit 1 }
    }' "$timer_readings"
}

# (bb) A lock no read answered is "act on nothing this time", never "stop watching". Failing
# closed is right either way, but the two cases are not the same: a lock that names another run
# says this run's copy is gone, while a lock the API server would not answer for says nothing at
# all -- and the step whose volume is filling, or whose job is past its deadline, is still
# running here. So the two guarded paths that come back, a step's disk watcher and its wait on
# the runner job, record nothing and stop nothing at a poll whose every read of the lock failed,
# and read the lock again at the next poll, where a read that answers decides it. Ending there
# instead would leave the watcher watching nothing while Postgres fills the volume, and would
# end the step at its deadline with the job it never stopped still sending load.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-lockunknown
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
unknown_run=$(jq -r .data.run "$fake/lock.json")
unknown_dir=$LOADTEST_CLUSTER_ROOT/$unknown_run/steps/pgunknown
unknown_out=$tmp/lock-unknown.out
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$unknown_run"
  mkdir -p "$unknown_dir" "$RUN_DIR/logs"
  self=$BASHPID
  self_start=$(proc_start "$self")
  # The first three reads of the lock fail, which is one whole copy_is_ours (its 3 tries), and
  # every read after them answers the lock, which names this run. The naps the fake sleep
  # returns from at once are the guard's 2 s between tries, the watcher's 30 s poll and the
  # wait's 15 s poll, so no assertion below waits on a clock.
  export FAKE_FAST_SLEEP="2 15 30" FAKE_LOCK_GET_FAIL=1 FAKE_LOCK_GET_FAIL_TIMES=3 FAKE_RC_UNTIL_STOP=1
  export FAKE_PG_DF_SEQ=$fake/df-seq
  # The volume is under the threshold at every reading, so the watcher is about to act at its
  # first poll, where no read of the lock answers.
  df_seq "$pg_size $pg_used_high $pg_free_high"
  rm -f -- "$fake/lock-get-fails"
  : >"$fake/sleep.log"
  pg_disk_watch pgunknown "$unknown_dir" step-pgunknown "$unknown_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unknown_out"
  grep -qF "could not read the lock dispatch-loadtest-lock in $ns after 3 tries" "$unknown_out" ||
    fail "the disk watcher did not say that no read of the lock answered: $(cat "$unknown_out")"
  [ "$(grep -cx 30 "$fake/sleep.log")" -ge 2 ] ||
    fail "the disk watcher took $(grep -cx 30 "$fake/sleep.log") poll(s): it stopped watching at the poll whose every read of the lock failed instead of reading again at the next one"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$unknown_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the disk watcher recorded no pg_disk failure at the poll whose read of the lock answered: $(cat "$unknown_dir/step-failed.json" 2>/dev/null)"
  grep -qx 'step-pgunknown' "$fake/runner-stops" ||
    fail "the disk watcher stopped no runner job at the poll whose read of the lock answered: $(cat "$fake/runner-stops" 2>/dev/null)"
  # The wait on a runner job at its deadline: the stop it was refused because no read of the
  # lock answered is tried again at the next poll, and the job's .rc is polled on meanwhile.
  rm -f -- "$fake/lock-get-fails" "$fake/runner-stops" "$fake/rc-polls"
  : >"$fake/sleep.log"
  wait_rc=0
  wait_out=$(runner_wait step-pgunknown 0 "$RUN_DIR/logs" "$self" "$self_start" 2>"$unknown_out") || wait_rc=$?
  ((wait_rc == 0)) ||
    fail "a wait whose deadline fell on a poll where no read of the lock answered ended with status $wait_rc, giving up the step instead of trying the stop again at its next poll: $(cat "$unknown_out")"
  [ "$wait_out" = timeout ] ||
    fail "that wait printed '$wait_out', not the timeout its caller reads past the deadline: $(cat "$unknown_out")"
  grep -qx 'step-pgunknown' "$fake/runner-stops" ||
    fail "that wait stopped no job at the poll whose read of the lock answered: $(cat "$fake/runner-stops" 2>/dev/null)"
  grep -qF "could not read the lock dispatch-loadtest-lock in $ns after 3 tries" "$unknown_out" ||
    fail "that wait did not say why it stopped no job at the deadline whose reads all failed: $(cat "$unknown_out")"
  [ "$(grep -cx 15 "$fake/sleep.log")" -ge 1 ] ||
    fail "that wait polled no more after the deadline it stopped nothing at: it must keep polling the job's .rc"
  [ "$(cat "$fake/rc-polls" 2>/dev/null)" -ge 2 ] ||
    fail "that wait read the job's .rc $(cat "$fake/rc-polls" 2>/dev/null) time(s) after the deadline it stopped nothing at"
)
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
rm -f -- "$fake/lock-get-fails"
pass "a poll whose every read of the lock failed stops nothing and records nothing, and the disk watcher and the runner-job wait read the lock again at their next poll, where an answer has the watcher record pg_disk and both stop the job"

# (cc) One option parse for both guarded execs. runner_exec and postgres_exec are one copy_exec,
# which reads the lock for the pod it is given and then runs kubectl: -t SECONDS and -i come in
# either order, the parse ends at the first argument that is neither, and the bound a -t gives
# is kube_for's, which no kubectl call records (it is timeout's own argument).
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copyexec
copyexec_calls=$tmp/kube-for.log
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run lt-20261030t101010-cafe
  # shellcheck disable=SC2034 # runner_exec (sourced from cluster.sh) reads RUNNER_POD; set_run cleared it
  RUNNER_POD=$runner_pod
  write_lock "$RUN" "$(utc_now)"
  kube_for() { printf '%s\n' "$*" >>"$copyexec_calls"; }
  : >"$copyexec_calls"
  runner_exec -i -t 900 tar -C /work -xf - </dev/null ||
    fail "runner_exec -i -t 900 returned non-zero although the lock names this run"
  runner_exec -t 900 -i tar -C /work -xf - </dev/null ||
    fail "runner_exec -t 900 -i returned non-zero although the lock names this run"
  runner_exec rm -rf /work/steps/x ||
    fail "runner_exec with no option returned non-zero although the lock names this run"
  postgres_exec -t 3600 -i sh -c 'cat >"$1"' sh /tmp/dump </dev/null ||
    fail "postgres_exec -t 3600 -i returned non-zero although the lock names this run"
  mapfile -t copyexec_got <"$copyexec_calls"
  copyexec_want=(
    "900 exec -i $runner_pod -c runner -- tar -C /work -xf -"
    "900 exec -i $runner_pod -c runner -- tar -C /work -xf -"
    "300 exec $runner_pod -c runner -- rm -rf /work/steps/x"
    '3600 exec -i postgres-0 -c postgres -- sh -c cat >"$1" sh /tmp/dump'
  )
  for i in "${!copyexec_want[@]}"; do
    [ "${copyexec_got[i]:-}" = "${copyexec_want[i]}" ] ||
      fail "copy_exec call $((i + 1)) reached kube_for as '${copyexec_got[i]:-}', not '${copyexec_want[i]}'"
  done
)
rm -f -- "$fake/lock.json"
pass "copy_exec takes -t and -i in either order, stops its parse at the first argument that is neither, and gives kube_for the bound, the pod and its container"

# (dd) One read of the lock per poll, and a TERM the disk watcher cannot lose. The two pollers
# stop a job through runner_stop, which reads the lock once there and kills on that one answer:
# a second read inside the kill could fail where the first answered, and the watcher would then
# leave with the load still running, or the wait end its step with the job it never stopped. And
# while the watcher acts its TERM only sets a flag, so a TERM that lands inside its read of the
# lock is not lost; pg_disk_watch_stop bounds the wait for it and kills a watcher that is stuck.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-oneread
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
oneread_run=$(jq -r .data.run "$fake/lock.json")
oneread_dir=$LOADTEST_CLUSTER_ROOT/$oneread_run/steps/pgonce
oneread_out=$tmp/one-read.out
oneread_stop=$tmp/one-read-stop.out
# lock_reads: how many reads of the lock the fake kubectl has answered for or failed so far.
lock_reads() { grep -c 'get configmap dispatch-loadtest-lock' "$fake/kubectl.log" || true; }
# rc_reads JOB: how many times the job's exit status file has been read.
rc_reads() { grep -c -- "exec $runner_pod -c runner -- cat /work/logs/$1.rc" "$fake/kubectl.log" || true; }
# stop_watchdog PID, stop_watchdog_end: the hang guard of one call of cluster.sh's own bounded
# waits, which (dd) and (ee) judge by the wait's own clock (timer_now) once the call returns. Where
# the CI step exports the suite's deadline (proof_guard_from_env), the guard kills PID at that
# deadline and leaves $fake/stop-late behind, so a call that never returns fails its case by name
# before GitHub ends the step. With no deadline exported there is no guard, as for every wait of
# the suite, so no span of wall clock, and no stall of the whole machine, decides a case. The nap
# is a real one (never one of FAKE_FAST_SLEEP's), a child the guard waits on and kills when
# stop_watchdog_end TERMs the guard: a TERM to the subshell alone left its `sleep` running past the
# suite's own exit.
stop_watchdog() {
  rm -f -- "$fake/stop-late"
  stop_guard=""
  [ -n "$proof_deadline_ms" ] || return 0
  (
    left=$(((LEGION_PROOF_DEADLINE_MS - $(proof_now_ms) + 999) / 1000))
    ((left > 0)) || left=0
    "$real_sleep" "$left" &
    nap=$!
    trap 'kill "$nap" 2>/dev/null; exit 0' TERM
    wait "$nap"
    kill -KILL "$1" 2>/dev/null || true
    : >"$fake/stop-late"
  ) &
  stop_guard=$!
}
stop_watchdog_end() {
  [ -n "$stop_guard" ] || return 0
  kill "$stop_guard" 2>/dev/null || true
  wait "$stop_guard" 2>/dev/null || true
}
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_timer_readings "$tmp/timer-oneread"
  NS=$ns
  set_run "$oneread_run"
  mkdir -p "$oneread_dir" "$RUN_DIR/logs"
  self=$BASHPID
  self_start=$(proc_start "$self")
  export FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1
  # The guard's 2 s between tries, the wait's 15 s poll and the watcher's 30 s poll are fast
  # sleeps, and the waits read their clock on FAKE_DIR/clock, which only those sleeps move
  # (keep_timer_readings), so no assertion below waits on a clock.
  printf '%s\n' "$clock_start" >"$fake/clock"
  export FAKE_FAST_SLEEP="2 15 30"
  # The volume is under the threshold at every reading, so the watcher acts at its first poll.
  df_seq "$pg_size $pg_used_high $pg_free_high"
  # The watcher's own read of the lock answers; every read after it fails. A watcher that read
  # the lock again inside the stop would be refused there and leave the step's load running.
  export FAKE_LOCK_GET_FAIL=1 FAKE_LOCK_GET_OK_TIMES=1
  rm -f -- "$fake/lock-get-fails" "$fake/lock-get-oks" "$fake/runner-stops" "$fake/runner-kills"
  reads=$(lock_reads)
  pg_disk_watch pgonce "$oneread_dir" step-pgonce "$oneread_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$oneread_out" ||
    fail "the disk watcher returned non-zero after the poll its read of the lock answered: $(cat "$oneread_out")"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$oneread_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the disk watcher did not record the step failed once at the poll its read of the lock answered: $(cat "$oneread_dir/step-failed.json" 2>/dev/null)"
  grep -qx 'step-pgonce' "$fake/runner-stops" ||
    fail "the disk watcher stopped no runner job although its own read of the lock answered: a second read inside the stop failed and the step's load runs on: $(cat "$oneread_out")"
  [ "$(($(lock_reads) - reads))" = 1 ] ||
    fail "the disk watcher read the lock $(($(lock_reads) - reads)) times at the poll it acted on, not the one read a poll gets"
  # Two whole polls where no read of the lock answers, then one that does: the watcher is still
  # the one that records the failure and stops the job, and it records it once.
  unset FAKE_LOCK_GET_OK_TIMES
  export FAKE_LOCK_GET_FAIL_TIMES=6
  rm -f -- "$fake/lock-get-fails" "$fake/lock-get-oks" "$fake/runner-stops" "$oneread_dir/step-failed.json"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  : >"$fake/sleep.log"
  reads=$(lock_reads)
  pg_disk_watch pgonce "$oneread_dir" step-pgonce "$oneread_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$oneread_out" ||
    fail "the disk watcher returned non-zero after the two polls whose reads of the lock all failed: $(cat "$oneread_out")"
  [ "$(($(lock_reads) - reads))" = 7 ] ||
    fail "the watcher read the lock $(($(lock_reads) - reads)) times over its three polls, not the 3 + 3 tries of two polls that answered nothing and the one read of the poll that did"
  [ "$(grep -cx 30 "$fake/sleep.log")" -ge 3 ] ||
    fail "the watcher took $(grep -cx 30 "$fake/sleep.log") poll(s): it stopped watching at a poll whose reads all failed instead of reading again at the next one"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$oneread_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the watcher recorded the step failed $(jq -r '[.reasons[] | select(.kind == "pg_disk")] | length' "$oneread_dir/step-failed.json" 2>/dev/null) time(s), not the once it fires: $(cat "$oneread_dir/step-failed.json" 2>/dev/null)"
  grep -qx 'step-pgonce' "$fake/runner-stops" ||
    fail "the watcher stopped no runner job at the poll whose read of the lock answered after two polls of failures: $(cat "$oneread_out")"
  # The wait at its deadline: its own read answers, every read after it fails, and the job is
  # stopped by that one answer. The wait then polls the job's .rc on (FAKE_RC_UNTIL_STOP gives
  # it one only once the job is stopped) and prints timeout, so no step goes on to its
  # after-work with the load it timed out on still running.
  unset FAKE_LOCK_GET_FAIL_TIMES
  export FAKE_LOCK_GET_OK_TIMES=1
  rm -f -- "$fake/lock-get-fails" "$fake/lock-get-oks" "$fake/runner-stops" "$fake/rc-polls"
  reads=$(lock_reads) rcs=$(rc_reads step-pgonce)
  wait_rc=0
  wait_out=$(runner_wait step-pgonce 0 "$RUN_DIR/logs" "$self" "$self_start" 2>"$oneread_out") || wait_rc=$?
  ((wait_rc == 0)) ||
    fail "the wait ended with status $wait_rc at a deadline its own read of the lock answered: a second read inside the stop refused it and the step ends with its job running: $(cat "$oneread_out")"
  [ "$wait_out" = timeout ] ||
    fail "that wait printed '$wait_out', not the timeout its caller reads past the deadline: $(cat "$oneread_out")"
  [ "$(($(lock_reads) - reads))" = 1 ] ||
    fail "that wait read the lock $(($(lock_reads) - reads)) times at the poll it stopped the job on, not the one read a poll gets"
  grep -qx 'step-pgonce' "$fake/runner-stops" ||
    fail "that wait stopped no job at the deadline its read of the lock answered: $(cat "$fake/runner-stops" 2>/dev/null)"
  [ "$(($(rc_reads step-pgonce) - rcs))" -ge 2 ] ||
    fail "that wait read the job's exit status $(($(rc_reads step-pgonce) - rcs)) time(s): it ended at the TERM instead of waiting for the exit status the stopped job records"
  # A job that ignores the TERM: nothing records an exit status until the SIGKILL the wait sends
  # once its grace has run out, and the wait keeps polling for it.
  unset FAKE_LOCK_GET_FAIL FAKE_LOCK_GET_OK_TIMES FAKE_RC_UNTIL_STOP
  export FAKE_RC_UNTIL_KILL=1
  RUNNER_STOP_GRACE_SECONDS=1
  rm -f -- "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-kill-polls"
  wait_rc=0
  wait_out=$(runner_wait step-pgterm 0 "$RUN_DIR/logs" "$self" "$self_start" 2>"$oneread_out") || wait_rc=$?
  ((wait_rc == 0)) ||
    fail "the wait on a job that ignored its TERM ended with status $wait_rc: $(cat "$oneread_out")"
  [ "$wait_out" = timeout ] ||
    fail "that wait printed '$wait_out', not timeout, after the SIGKILL its grace ran out on: $(cat "$oneread_out")"
  kills=$(grep -cx step-pgterm "$fake/runner-kills" 2>/dev/null || echo 0)
  [ "$kills" = 1 ] ||
    fail "that wait sent the job $kills SIGKILL(s), not the one its grace allows: $(cat "$oneread_out")"
  grep -qF "no exit status within $RUNNER_STOP_GRACE_SECONDS s of the SIGTERM" "$oneread_out" ||
    fail "that wait did not say that it sent the SIGKILL its grace ran out on: $(cat "$oneread_out")"
  unset FAKE_RC_UNTIL_KILL
  # The TERM that lands while the watcher is inside its read of the lock. Every read fails, and the
  # first holds (FAKE_LOCK_GET_HOLD) until this case has sent the watcher its TERM, so the TERM
  # lands inside that act however slow the box is; the case then lets the read answer. The
  # watcher takes the TERM as a flag and leaves at the end of the act, its three tries, recording
  # nothing: a TERM ignored there would leave pg_disk_watch_stop waiting on a watcher that polls on.
  # pg_disk_watch_stop then sends its own TERM, which finds the watcher leaving or gone, and waits
  # for it to go. Its first 20 naps are real 0.05 s sleeps that leave FAKE_DIR/clock unchanged.
  # Only its fast 1 s naps after that advance the fake clock. If the watcher stays and nothing
  # else advances the clock, poll 321 reaches the 300 s bound, or reading 322 including the TERM.
  # The first poll precedes any nap, and the bound takes 20 fine naps and 300 fast ones.
  export FAKE_RC_UNTIL_STOP=1 FAKE_LOCK_GET_FAIL=1 FAKE_LOCK_GET_HOLD=1 FAKE_FAST_SLEEP="1 2 30"
  rm -f -- "$fake/lock-get-fails" "$fake/lock-get-oks" "$fake/lock-get-started" "$fake/lock-get-go" "$oneread_dir/step-failed.json"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  pg_disk_watch pgterm "$oneread_dir" step-pgterm "$oneread_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$oneread_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgterm
  watcher=$PG_DISK_WATCHER
  until [ -f "$fake/lock-get-started" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$fake/lock-get-started" ] ||
    fail "the watcher ended before its first read of the lock, so no TERM of this case lands inside one: $(cat "$oneread_out")"
  kill -TERM "$watcher"
  : >"$fake/lock-get-go"
  PG_DISK_STOP_SECONDS=300
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$oneread_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline: the TERM that landed inside the watcher's read of the lock was lost, and every path out of a step waits on that watcher"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: the TERM that landed inside its read of the lock was lost"
  ! grep -qF 'so it was killed' "$oneread_stop" ||
    fail "pg_disk_watch_stop had to kill a watcher that was sent a TERM it could take: $(cat "$oneread_stop")"
  [ ! -f "$oneread_dir/step-failed.json" ] ||
    fail "the watcher recorded a failure although no read of the lock answered: $(cat "$oneread_dir/step-failed.json")"
  # The same TERM with the bound small: a watcher that will not leave is killed at the bound and
  # the step says so, instead of hanging every path out of the step on it. Its first read of the
  # lock holds until the stop is over, so the watcher never leaves. The first 20 naps are real
  # 0.05 s sleeps that leave FAKE_DIR/clock unchanged, so the bound costs about one real second.
  # Only the fast 1 s naps after those advance the fake clock.
  rm -f -- "$fake/lock-get-fails" "$fake/lock-get-oks" "$fake/lock-get-started" "$fake/lock-get-go" "$oneread_dir/step-failed.json"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  # Keep both sets of existing files so only files left by this sub-case count.
  declare -A lock_reads_before=()
  for lock_read_file in "$outer_tmpdir"/lock-read.* "$part_tmpdir"/lock-read.*; do
    [ ! -f "$lock_read_file" ] || lock_reads_before["$lock_read_file"]=1
  done
  pg_disk_watch pgbound "$oneread_dir" step-pgbound "$oneread_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$oneread_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgbound
  watcher=$PG_DISK_WATCHER
  until [ -f "$fake/lock-get-started" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$fake/lock-get-started" ] ||
    fail "the watcher ended before its first read of the lock, so no TERM of this case lands inside one: $(cat "$oneread_out")"
  PG_DISK_STOP_SECONDS=2
  export FAKE_FAST_SLEEP="1 2 30"
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$oneread_stop"
  stop_watchdog_end
  : >"$fake/lock-get-go"
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline, so it has no bound on the watcher it TERMed: $(cat "$oneread_stop")"
  # By the stop's own clock (timer_now): it armed its deadline the bound after its TERM, and
  # killed the watcher at its first reading at or past that deadline, neither before nor later.
  armed=$(armed_after "stop pgbound term" "stop pgbound poll" "$PG_DISK_STOP_SECONDS") ||
    fail "pg_disk_watch_stop did not arm its deadline $PG_DISK_STOP_SECONDS s after its TERM by its own clock: $armed"
  lags=$(ends_at_bound "stop pgbound poll" 0) ||
    fail "pg_disk_watch_stop did not kill the watcher at its first reading at or past its deadline (seconds past it at each reading of its own clock: $lags): a step hangs on a watcher that will not leave"
  grep -qF "step pgbound: the disk watcher did not end within $PG_DISK_STOP_SECONDS s of its SIGTERM, so it was killed" "$oneread_stop" ||
    fail "pg_disk_watch_stop did not name the step whose watcher it killed at its bound: $(cat "$oneread_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop reached its bound: $(cat "$oneread_out")"
  new_outer_lock_reads=()
  for lock_read_file in "$outer_tmpdir"/lock-read.*; do
    if [ -f "$lock_read_file" ] && [[ ! ${lock_reads_before["$lock_read_file"]+seen} ]]; then
      new_outer_lock_reads+=("$lock_read_file")
    fi
  done
  ((${#new_outer_lock_reads[@]} == 0)) ||
    fail "pgbound left lock-read files in the outer TMPDIR: ${new_outer_lock_reads[*]}"
  new_part_lock_reads=()
  for lock_read_file in "$part_tmpdir"/lock-read.*; do
    if [ -f "$lock_read_file" ] && [[ ! ${lock_reads_before["$lock_read_file"]+seen} ]]; then
      new_part_lock_reads+=("$lock_read_file")
    fi
  done
  ((${#new_part_lock_reads[@]} == 1)) ||
    fail "pgbound should leave one new lock-read file in $part_tmpdir after it is killed inside copy_is_ours; found ${#new_part_lock_reads[@]}: ${new_part_lock_reads[*]:-none}"
  [ ! -f "$oneread_dir/step-failed.json" ] ||
    fail "the watcher recorded a failure although no read of the lock answered: $(cat "$oneread_dir/step-failed.json")"
)
rm -f -- "$fake/clock"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
rm -f -- "$fake/lock-get-fails" "$fake/lock-get-oks" "$fake/lock-get-started" "$fake/lock-get-go"
pass "each poll of the disk watcher and of the runner-job wait reads the lock once and kills by that one answer, a wait keeps polling until the job it stopped records an exit status and SIGKILLs one that ignored the TERM, and a TERM that lands while the watcher acts is taken, with pg_disk_watch_stop killing a watcher that outlasts its bound and saying so"

# These cases hold the watcher alive until the stop records the nap during which it should leave.
# The watcher leaves during the first nap in the early case and the third 1 s nap in the long case.
# The gate keeps that nap from ending until a second helper sees that Bash has reaped the watcher.
# The stop's next liveness check therefore sees the watcher gone, even on a loaded runner.
start_stop_poll_watcher() {
  local stop_pid=$1 nap_limit=$2
  mkdir -- "$watch_fixture"
  (
    trap ': >"$watch_fixture/got-term"' TERM
    printf '%s\n' "$BASHPID" >"$watch_fixture/ready"
    # The long-wait case's gate holds the third 1 s nap.
    while [ -d "$FAKE_DIR" ] && [ ! -e "$watch_fixture/cancel" ]; do
      if [ -f "$watch_fixture/got-term" ] &&
        awk -v pid="$stop_pid" -v naps="$nap_limit" '
          $1 == pid && NF >= 2 && $2 != "check" { ++total; if ($2 == "1") ++ones }
          END { exit !(total >= naps || ones >= 3) }
        ' "$FAKE_DIR/naps.log" 2>/dev/null; then
        : >"$watch_fixture/left"
        exit 0
      fi
      "$real_sleep" 0.01
    done
  ) &
  watcher=$!
  (
    while [ -d "$FAKE_DIR" ] && [ ! -e "$watch_fixture/cancel" ]; do
      if [ ! -e "/proc/$watcher" ]; then
        : >"$FAKE_SLEEP_GATE"
        exit 0
      fi
      "$real_sleep" 0.01
    done
  ) &
  gate_opener=$!
  stop_guard=""
  # A failed assertion can leave the watcher waiting for a nap the stop never took.
  trap 'stop_watchdog_end; : >"$watch_fixture/cancel"; wait "$watcher" "$gate_opener" 2>/dev/null || true' EXIT
  until [ -s "$watch_fixture/ready" ] || [ ! -e "/proc/$watcher" ]; do "$real_sleep" 0.01; done
  [ -s "$watch_fixture/ready" ] || fail "the stand-in disk watcher exited before it was ready to take TERM"
}

# The trace keeps the stop's clock real and puts each reading before the nap it precedes.
# shellcheck disable=SC2317 # timer_now runs where cluster.sh's waits call it, by name
keep_stop_poll_trace() {
  term_second=""
  : >"$FAKE_DIR/naps.log"
  timer_now() {
    NOW=$EPOCHSECONDS
    term_second=${term_second:-$NOW}
    printf '%s check %s\n' "$BASHPID" "$*" >>"$FAKE_DIR/naps.log"
  }
}

stop_poll_trace() {
  awk -v pid="$1" '$1 == pid' "$FAKE_DIR/naps.log"
}

expected_stop_poll_trace() {
  local fine_naps=$1 coarse_naps=$2 i deadline=$((${term_second:-0} + PG_DISK_STOP_SECONDS))
  printf '%s check stop %s term\n' "$stop_pid" "$stop_name"
  for ((i = 0; i < fine_naps + coarse_naps; ++i)); do
    printf '%s check stop %s poll deadline=%s\n' "$stop_pid" "$stop_name" "$deadline"
    if ((i < fine_naps)); then
      printf '%s 0.05\n' "$stop_pid"
    else
      printf '%s 1\n' "$stop_pid"
    fi
  done
}

assert_stop_poll_watcher_left() {
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline"
  [ -f "$watch_fixture/got-term" ] && [ -f "$watch_fixture/left" ] ||
    fail "the stand-in disk watcher did not take TERM and leave on its own"
  [ -z "$watcher_present" ] ||
    fail "the stand-in disk watcher's /proc/$watcher still existed when pg_disk_watch_stop returned"
  ! grep -qF 'so it was killed' "$tmp/out" ||
    fail "pg_disk_watch_stop said it killed a stand-in disk watcher that should have left on its own"
}

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_stop_poll_trace
  stop_pid=$BASHPID
  PG_DISK_WATCHER=""
  pg_disk_watch_stop >"$tmp/out" 2>&1
  trace=$(stop_poll_trace "$stop_pid")
  [ -z "$trace" ] || fail "pg_disk_watch_stop checked its timer or napped with no watcher:
$trace"

  watch_fixture=$fake/stop-early
  export FAKE_SLEEP_GATE=$watch_fixture/gate FAKE_SLEEP_GATE_SECONDS=0.05
  start_stop_poll_watcher "$stop_pid" 1
  stop_name=pgearly
  PG_DISK_WATCHER=$watcher PG_DISK_WATCH_STEP=$stop_name
  stop_watchdog "$watcher"
  started=$EPOCHREALTIME
  pg_disk_watch_stop >"$tmp/out" 2>&1
  ended=$EPOCHREALTIME
  watcher_present=""
  [ ! -e "/proc/$watcher" ] || watcher_present=1
  stop_watchdog_end
  stop_guard=""

  elapsed=$(awk -v start="$started" -v end="$ended" 'BEGIN { printf "%.6f", end - start }')
  printf 'pg_disk_watch_stop returned in %s s\n' "$elapsed"
  trace=$(stop_poll_trace "$stop_pid")
  { [ "$trace" = "$(expected_stop_poll_trace 1 0)" ] && awk -v s="$elapsed" 'BEGIN { exit !(s < 1) }'; } ||
    fail "pg_disk_watch_stop did not return within 1 s with exactly one check and one 0.05 s nap after TERM. It returned in $elapsed s. Trace:
$trace"
  assert_stop_poll_watcher_left
)
pass "pg_disk_watch_stop returns at its first check after the watcher it signalled leaves, taking one nap of 0.05 s, and at once when no watcher runs"

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_stop_poll_trace
  stop_pid=$BASHPID
  watch_fixture=$fake/stop-long
  export FAKE_FAST_SLEEP=1 FAKE_SLEEP_GATE=$watch_fixture/gate FAKE_SLEEP_GATE_SECONDS=1 FAKE_SLEEP_GATE_FROM=3
  # The watcher also leaves after 41 naps so a stop that never takes a 1 s nap fails by its trace.
  start_stop_poll_watcher "$stop_pid" 41
  stop_name=pglong
  PG_DISK_WATCHER=$watcher PG_DISK_WATCH_STEP=$stop_name
  stop_watchdog "$watcher"
  pg_disk_watch_stop >"$tmp/out" 2>&1
  watcher_present=""
  [ ! -e "/proc/$watcher" ] || watcher_present=1
  stop_watchdog_end
  stop_guard=""

  trace=$(stop_poll_trace "$stop_pid")
  [ "$trace" = "$(expected_stop_poll_trace 20 3)" ] ||
    fail "pg_disk_watch_stop did not take 20 naps of 0.05 s and three of 1 s, with one check before each nap and none after. Trace:
$trace"
  assert_stop_poll_watcher_left
)
pass "pg_disk_watch_stop checks every 0.05 s for its first 20 checks and every second after, and waits for a watcher that takes longer than a second to leave, killing nothing"

# (ee) A runner pod no exec reaches bounds the wait, so the step ends and stops holding the lock.
# Past its deadline the wait stops the job and then polls that job's .rc for the exit status the
# stop makes it record. A runner pod that has gone answers every exec with "cannot exec into a
# container in a completed pod", so neither the stop nor the .rc read ever answers again: with
# nothing to bound it the wait polls for an exit status nothing is left to record, the step's
# command never returns, and its heartbeat renews the lock for ever while no load runs.
# RUNNER_STOP_GRACE_SECONDS bounds each step of the stop instead -- the TERM after the deadline,
# the SIGKILL after the TERM, the exit status after the SIGKILL -- and the wait ends non-zero
# naming the pod it could not reach, which ends the step command and lets the lock age.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-unreach
# Gated as in (o), and never opened: up's daemons stay in their first period until the heartbeat
# is killed below and down stops the sampler, however long the checks in between take.
FAKE_SLEEP_GATE=$fake/root-unreach.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
unreach_run=$(jq -r .data.run "$fake/lock.json")
unreach_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgterm
unreach_read_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgread
unreach_fail=$fake/runner-exec-fail
unreach_out=$tmp/unreachable.out
unreach_print=$tmp/unreachable.print
unreach_rc=$tmp/unreachable.rc
unreach_stop=$tmp/unreachable-stop.out
unreach_step=$tmp/unreachable-step.out
# stop_tries: how many kills of a runner job the fake kubectl has been asked for, delivered or
# not; kill_tries: how many of those named SIGKILL.
stop_tries() { grep -c -- "exec $runner_pod -c runner -- sh -c pid=" "$fake/kubectl.log" || true; }
kill_tries() { grep -c -- 'kill -KILL' "$fake/kubectl.log" || true; }
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_timer_readings "$tmp/timer-unreach"
  NS=$ns
  set_run "$unreach_run"
  mkdir -p "$RUN_DIR/logs" "$unreach_dir"
  self=$BASHPID
  self_start=$(proc_start "$self")
  # The guard's 2 s between tries and the wait's 15 s poll are fast sleeps, and the wait reads
  # its clock on FAKE_DIR/clock, which only those sleeps move (keep_timer_readings): each stage
  # of its stop takes one poll, no assertion counts a spin, and none waits a real second. Three
  # seconds of grace, so the bound is one poll wide.
  printf '%s\n' "$clock_start" >"$fake/clock"
  export FAKE_FAST_SLEEP="2 15"
  RUNNER_STOP_GRACE_SECONDS=3
  export FAKE_RUNNER_EXEC_FAIL=$unreach_fail
  # The deadline has passed and the runner pod is gone: no TERM leaves this pod, and the job's
  # .rc cannot be read either.
  rm -f -- "$fake/runner-stops" "$fake/runner-kills"
  : >"$unreach_fail"
  (
    rc=0
    runner_wait step-unreach 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait past its deadline had not ended at the CI step's deadline while every exec of the runner pod failed: it polls for an exit status nothing can record, and its step never returns"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no TERM reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  # By the wait's own clock (timer_now): its TERM fell due at its deadline, the start (0 s), and
  # it gave up at its first reading a grace or more past that, when no TERM had left this pod.
  armed=$(armed_after "wait step-unreach start" "wait step-unreach poll" 0) ||
    fail "that wait did not take its deadline, 0 s, as when its TERM fell due, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-unreach unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its TERM at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the TERM fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "that wait recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  # The TERM lands and the pod goes away with it (FAKE_RUNNER_EXEC_FAIL_AT_STOP): the SIGKILL
  # its grace then calls for reaches nothing, and a second grace past the TERM ends the wait.
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls"
  export FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL_AT_STOP=1
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-termed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose TERM was the last exec the runner pod answered had not ended at the CI step's deadline: it polls for an exit status the SIGKILL it cannot send would have made"
  grep -qx 'step-termed' "$fake/runner-stops" ||
    fail "that wait sent no TERM at its deadline, so this case never reached the pod going away: $(cat "$unreach_out")"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no SIGKILL reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  # By the wait's own clock: the SIGKILL fell due a grace after the TERM left, and the wait gave
  # up at its first reading a grace or more past that, when no SIGKILL had left this pod.
  armed=$(armed_after "wait step-termed sent" "wait step-termed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not take the SIGKILL as due $RUNNER_STOP_GRACE_SECONDS s after its TERM left, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-termed unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its SIGKILL at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the SIGKILL fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one attempt its second grace leaves room for: $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_STOP FAKE_RUNNER_EXEC_FAIL_AT_STOP
  # The SIGKILL lands and the pod goes away with it (FAKE_RUNNER_EXEC_FAIL_AT_KILL): the job
  # records the exit status that SIGKILL makes it record, and no exec of the runner answers
  # after it, so no read of the wait's can ever bring that exit status back. The last of the
  # three bounds ends the wait one grace past the SIGKILL; with none the wait polls for ever
  # for a .rc nothing can hand it. Here the grace is three of the wait's 15 s polls wide, so
  # what the wait waits out is that grace and not a poll: a wait that kept no bound of its own
  # would end at its first poll after the SIGKILL, 30 s short of the grace by its own clock.
  RUNNER_STOP_GRACE_SECONDS=45
  export FAKE_RC_UNTIL_KILL=1 FAKE_RUNNER_EXEC_FAIL_AT_KILL=1
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-kill-polls"
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-killed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose SIGKILL was the last exec the runner pod answered had not ended at the CI step's deadline: it polls on for an exit status no read of that pod can bring back"
  grep -qx 'step-killed' "$fake/runner-kills" ||
    fail "that wait sent no SIGKILL, so this case never reached the pod going away with it: $(cat "$unreach_out")"
  # By the wait's own clock: the end fell due a grace after the SIGKILL left, and the wait ended at
  # its first reading at or past that, and at none before it.
  armed=$(armed_after "wait step-killed sent" "wait step-killed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give the killed job $RUNNER_STOP_GRACE_SECONDS s after its SIGKILL to record an exit status, by its own clock: $armed"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although it read no exit status after the SIGKILL it sent: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  lags=$(ends_at_bound "wait step-killed poll signal=none" 0) ||
    fail "that wait did not end at its first reading at or past a grace after its SIGKILL (seconds past it at each poll, by its own clock: $lags): it ended inside the grace, bounding nothing, or polled on past it: $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one a job that ignored the TERM gets: $(cat "$unreach_out")"
  grep -qF 'no exit status was read from the runner pod' "$unreach_out" ||
    fail "that wait's note does not say that no exit status was read from the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_KILL FAKE_RUNNER_EXEC_FAIL_AT_KILL
  # The disk watcher's stops below are judged on the real clock: a watcher that leaves on its TERM
  # ends them at once.
  rm -f -- "$unreach_fail" "$fake/clock"
  # The disk watcher's TERM, between an act that failed and its next nap: the watcher took the
  # act's answer (the lock is this run's, the kill never left this pod), recorded the step
  # failed and went back to polling, and the TERM there leaves it without a second act --
  # instead of a watcher that polls on until pg_disk_watch_stop kills it at its bound.
  export FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1
  df_seq "$pg_size $pg_used_high $pg_free_high"
  rm -f -- "$fake/runner-stops" "$unreach_dir/step-failed.json"
  : >"$unreach_fail"
  stops=$(stop_tries)
  # The watcher's first 30 s nap is a fast one and the next holds until a signal ends it
  # (FAKE_SLEEP_HOLD), so the act below is its only one, however long the box takes to send the
  # TERM: a watcher that took the TERM leaves from the nap it ends, and one that lost it naps on
  # until pg_disk_watch_stop kills it at its bound and says so.
  : >"$fake/sleep.log"
  export FAKE_FAST_SLEEP="2 30" FAKE_SLEEP_HOLD=30
  pg_disk_watch pgterm "$unreach_dir" step-pgterm "$unreach_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgterm
  watcher=$PG_DISK_WATCHER
  until [ -f "$unreach_dir/step-failed.json" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$unreach_dir/step-failed.json" ] ||
    fail "the watcher ended before it recorded the step failed, so no TERM of this case lands after an act that failed: $(cat "$unreach_out")"
  PG_DISK_STOP_SECONDS=5
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent between the watcher's failed act and its next nap: $(cat "$unreach_stop")"
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM between its failed act and its next nap was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$unreach_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the watcher recorded $(jq -r '[.reasons[] | select(.kind == "pg_disk")] | length' "$unreach_dir/step-failed.json" 2>/dev/null) pg_disk failure(s), not the one it records however many polls the stop takes: $(cat "$unreach_dir/step-failed.json" 2>/dev/null)"
  [ "$(($(stop_tries) - stops))" = 1 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kills of its job, not the one act it made before the TERM: it acted again after it"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  # The disk watcher's TERM, this time while it is inside its read of the volume: the read is a
  # foreground exec, so the trap runs only once that read is over, and the watcher leaves there
  # without acting at all. The step it watched has ended, so however low the volume reads --
  # under the threshold at every reading here -- it records no failure, stops no runner job and
  # stops no browser typing, and pg_disk_watch_stop returns well inside its bound.
  # FAKE_PG_DF_DELAY holds that one exec open until this case lets it answer; the watcher's
  # 30 s poll is a fast sleep, so the read it waits in is all it waits in.
  unset FAKE_SLEEP_HOLD
  export FAKE_PG_DF_DELAY=60 FAKE_FAST_SLEEP="2 30"
  rm -f -- "$unreach_fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/runner-stops" "$fake/runner-kills"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  mkdir -p "$unreach_read_dir"
  # A step with browser typing: a watcher that acted would stop that job too, and both stops
  # would be in runner-stops and in the kubectl log.
  TYPING=1
  stops=$(stop_tries)
  pg_disk_watch pgread "$unreach_read_dir" step-pgread "$unreach_read_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgread
  watcher=$PG_DISK_WATCHER
  until [ -f "$fake/pg-df-started" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$fake/pg-df-started" ] ||
    fail "the watcher ended before its read of the volume began, so no TERM of this case lands inside one: $(cat "$unreach_out")"
  # This case sends the watcher's TERM itself, while the watcher is inside that read, and only
  # then lets the read answer, so the TERM lands inside the read however slow the box is.
  # pg_disk_watch_stop then sends its own TERM, which finds the watcher leaving or gone, and waits
  # for it to go.
  kill -TERM "$watcher"
  : >"$fake/pg-df-go"
  PG_DISK_STOP_SECONDS=30
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent while the watcher was inside its read of the volume: $(cat "$unreach_stop")"
  # A watcher that lost that TERM polls on, its naps fast, until pg_disk_watch_stop kills it at
  # its bound and says so (below).
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM that landed inside its read of the volume was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  [ ! -f "$unreach_read_dir/step-failed.json" ] ||
    fail "the watcher recorded the step failed although its TERM landed inside the volume read it would have acted on: $(cat "$unreach_read_dir/step-failed.json")"
  [ "$(($(stop_tries) - stops))" = 0 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kill(s) of a job although its TERM landed inside its volume read: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher stopped the step's loadgen run or its browser typing after a TERM that landed inside its volume read: $(cat "$fake/runner-stops")"
  [ ! -f "$unreach_read_dir/browsertype.txt" ] ||
    fail "the watcher stopped the step's browser typing after a TERM that landed inside its volume read"
  unset FAKE_PG_DF_DELAY
)
rm -f -- "$unreach_fail"
# A whole step command whose runner pod goes away once its loadgen run has started: it ends
# non-zero within its bound, and nothing of that run renews the lock after it has.
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
# The heartbeat up started is held in its first period; the step below starts one whose 60 s is a
# fast sleep, so the periods this case waits out cost it no clock.
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -TERM -- "-$unreach_hb" 2>/dev/null || true
until ! kill -0 "$unreach_hb" 2>/dev/null; do sleep 0.05; done
# Two bounds a test can reach, as (dd) reaches the grace: the slack the wait gives the loadgen
# run over the bound that run was started with, and the grace each step of its stop gets.
# Everything else -- the parse, the lock, the run's daemons, the step's shell and its EXIT trap
# -- is the step command's own.
# The step's waits keep their clock's readings in timer-step, as keep_timer_readings has (dd)'s and
# (ee)'s kept, and read that clock on FAKE_DIR/clock, which only the wait's fast 15 s polls move
# while the step runs. The slack of 9 s makes the wait's deadline 60 s (30 s of warm-up, the 1 s
# window, 20 s of grace and the slack), the reading of its fifth poll (0, 15, 30, 45, 60 s), so its
# TERM falls due at a reading of its own and the grace after it is judged from there.
cat >"$tmp/step-bounded.sh" <<EOF
source "$cluster"
RUNNER_RUN_SLACK_SECONDS=9
RUNNER_STOP_GRACE_SECONDS=3
timer_now() { NOW=\$(<"\$FAKE_DIR/clock"); printf '%s %s\n' "\$*" "\$NOW" >>"$tmp/timer-step"; }
main "\$@"
EOF
rm -f -- "$tmp/timer-step"
rm -f -- "$fake/runner-starts" "$fake/runner-stops" "$fake/rc-polls"
printf '%s\n' "$clock_start" >"$fake/clock"
# The pod goes away once the load runs in it (FAKE_RUNNER_EXEC_FAIL_AT_START), which is when a
# step has nothing but this wait left. The step's heartbeat is gated as in (o) until its pid is
# read below: with fast periods it could otherwise stop, and take its pidfile with it, as soon as
# the step command has ended. The disk watcher's 30 s nap is a real one, which the step's EXIT
# trap ends. The stop in that trap (pg_disk_watch_stop) takes 20 real 0.05 s naps first, which
# leave FAKE_DIR/clock unchanged. Only its fast 1 s naps after that advance the fake clock.
# If the watcher ignores TERM and nothing else advances the clock, poll 321 reaches the 300 s
# bound, or reading 322 including the TERM. The first poll precedes all 320 naps.
# The test then fails below by name. A frozen clock would leave the stop polling until the CI
# step's deadline.
FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL=$unreach_fail FAKE_RUNNER_EXEC_FAIL_AT_START=1 FAKE_FAST_SLEEP="1 15 60" \
  FAKE_SLEEP_GATE=$fake/root-unreach-step.gate \
  bash "$tmp/step-bounded.sh" step --namespace "$ns" unreach 1 --duration 1s >"$unreach_step" 2>&1 &
unreach_pid=$!
until grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null || ! kill -0 "$unreach_pid" 2>/dev/null; do sleep 0.05; done
grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null ||
  fail "the step command ended before it started its loadgen run, so no runner pod of it went away: $(cat "$unreach_step")"
stop_watchdog "$unreach_pid"
unreach_step_rc=0
wait "$unreach_pid" 2>/dev/null || unreach_step_rc=$?
stop_watchdog_end
rm -f -- "$fake/clock"
[ ! -f "$fake/stop-late" ] ||
  fail "the step command had not ended at the CI step's deadline, with a runner pod that answers no exec: it waits for an exit status nothing can record, and its heartbeat renews the lock while no load runs: $(cat "$unreach_step")"
((unreach_step_rc != 0)) ||
  fail "the step command exited 0 although its runner job was never stopped and gave no exit status: $(cat "$unreach_step")"
# By the step's own clock: its wait gave up on its TERM at its first reading a grace or more past
# when the TERM fell due, and the stop of its disk watcher, in its EXIT trap, ended with every
# reading of its clock still short of its deadline: the watcher left on its TERM.
timer_readings=$tmp/timer-step
lags=$(ends_at_bound "wait step-unreach unsent" 3) ||
  fail "the step's wait did not give up on its TERM at its first reading 3 s or more past when it fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_step")"
grep -q '^stop unreach term ' "$timer_readings" ||
  fail "the step's EXIT trap read no clock of pg_disk_watch_stop, so it stopped no disk watcher: $(cat "$unreach_step")"
lags=$(timer_lags "stop unreach poll" | tr '\n' ' ')
! timer_lags "stop unreach poll" | awk '$1 >= 0 { found = 1 } END { exit !found }' ||
  fail "the stop of the step's disk watcher reached its deadline (seconds past it at each reading of its own clock: $lags), so the watcher did not leave on its TERM: $(cat "$unreach_step")"
# The heartbeat ends with the command, as (o) has it for a run whose command is gone: the lock
# it renewed every 60 s is renewed no more, so it ages and up calls it stale.
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -0 "$unreach_hb" 2>/dev/null ||
  fail "the heartbeat the step started (pid $unreach_hb) is not running, though the gate holds it in its first period: $(cat "$LOADTEST_CLUSTER_ROOT/$unreach_run/logs/heartbeat.log")"
unreach_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
: >"$fake/root-unreach-step.gate"
# As in (o): once no process of the heartbeat's session is left, nothing of the run can patch the
# lock again, so the count below is final.
wait_for "the heartbeat the step started (pid $unreach_hb) and every process of its session to end, the step command having ended" \
  session_gone "$unreach_hb"
unreach_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
[ "$unreach_patches_after" = "$unreach_patches" ] ||
  fail "the lock was patched $((unreach_patches_after - unreach_patches)) more times after the step command ended: the copy's lock never ages, so no other worker may take it"
rm -f -- "$unreach_fail"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "a runner pod that stops answering exec bounds the wait past its deadline, after its TERM, after the SIGKILL it could not send and after the SIGKILL the pod took before it went, each end naming the runner pod and giving no exit status, so the step command ends and its heartbeat stops renewing the lock, while a TERM between the disk watcher's failed act and its next nap leaves it without a second act, and one inside its read of the volume leaves it without acting at all"

# (ff) A daemon's start that a loaded machine holds. start_daemon gave a daemon 50 naps of 0.1 s to
# write its pidfile and then refused, "the heartbeat daemon did not start", though the daemon was
# still starting: on a loaded machine the heartbeat's start took longer than that, and the case
# whose up it was failed for it. Here the fake jq holds each daemon before its pidfile until the
# shell that started it has napped FAKE_DAEMON_START_NAPS more times, of any length (naps.log), or
# has gone, so a wait that counts its naps refuses the daemon at any count below that, however fast
# or slow the machine is, and one that waits for the pidfile takes it; the naps are fast ones
# (FAKE_FAST_SLEEP=0.1). A daemon that ends without writing its pidfile -- here one whose run has
# no state.json, which use_run refuses -- ends that wait, which then names the daemon's end without
# a shell error for the /proc entry that is gone. And a shell with job control on (as
# SHELLOPTS=monitor or a sourcing interactive shell gives it) still starts a daemon that lives: its
# background job leads a process group of its own, so setsid would fork, and a wait that took the
# exiting launcher for the daemon would call a live daemon ended. Those two starts are judged by
# start_daemon's naps as well (judged_start): once the fact it waits for holds, it may nap
# start_spare more times and no more, so no wall clock decides any part of this case.
ln -s -- ../jq-stand-in "$bin/jq"
hash -r
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-slowstart
readonly start_naps=100 start_spare=20
# Gated as in (o), and never opened: down below stops both daemons, and until then they stay in
# their first period.
FAKE_FAST_SLEEP=0.1 FAKE_DAEMON_START_NAPS=$start_naps FAKE_SLEEP_GATE=$fake/root-slowstart.gate \
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) ||
  fail "up gave up on a daemon whose start was held for $start_naps of start_daemon's naps, though it was still starting: $(cat "$tmp/out")"
slow_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
for daemon in heartbeat sampler; do
  grep -qxF -- "$daemon $slow_dir" "$fake/daemon-start-holds" 2>/dev/null ||
    fail "the fake jq held no start of the $daemon daemon of $slow_dir, so this case proved nothing of up's wait for it: $(cat "$fake/daemon-start-holds" 2>/dev/null)"
  released=$(awk -v d="$daemon" -v r="$slow_dir" '$1 == d && $2 == r { print $3 }' "$fake/daemon-start-releases" 2>/dev/null)
  [[ $released =~ ^[0-9]+$ ]] && ((released >= start_naps)) ||
    fail "the fake jq let the $daemon daemon's start go after '${released:-nothing}', not after $start_naps of start_daemon's naps: the hold did not hold"
  kill -0 "$(cat -- "$slow_dir/$daemon.pid" 2>/dev/null)" 2>/dev/null ||
    fail "the $daemon daemon up waited for is not running: $(cat "$slow_dir/logs/$daemon.log" 2>/dev/null)"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"

# naps_by PID: the naps the shell PID has taken through the fake sleep, of any length (naps.log).
naps_by() { awk -v p="$1" '$1 == p { n++ } END { print n + 0 }' "$fake/naps.log" 2>/dev/null || echo 0; }
# proc_live PID: PID is a process that has not ended (a zombie has).
proc_live() {
  local stat
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}
# live_child PID TEXT: a live child of PID has a command line that holds TEXT.
live_child() {
  local kid
  for kid in $(cat /proc/"$1"/task/*/children 2>/dev/null); do
    proc_live "$kid" && tr '\0' ' ' 2>/dev/null <"/proc/$kid/cmdline" | grep -qF -- "$2" && return 0
  done
  return 1
}
# pidfile_live FILE: FILE names a live process.
pidfile_live() {
  local pid
  pid=$(cat -- "$1" 2>/dev/null) && [[ $pid =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null
}
# judged_start PID FACT...: waits on start_daemon, running in the background as PID, until it ends,
# and returns its status. Once FACT holds, start_daemon has nothing left to wait for, so after
# start_spare more naps of its own it is killed and the status is 124: its wait does not end on
# that fact. Each poll here is a real 0.05 s nap; what decides is start_daemon's own count.
judged_start() {
  local pid=$1 from="" rc=0
  shift
  while proc_live "$pid"; do
    if [ -z "$from" ] && "$@"; then from=$(naps_by "$pid"); fi
    if [ -n "$from" ] && (($(naps_by "$pid") - from > start_spare)); then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 124
    fi
    sleep 0.05
  done
  wait "$pid" || rc=$?
  return "$rc"
}
# The daemon that ends first.
readonly dead_run=lt-20261122t000000-dead
mkdir -p "$LOADTEST_CLUSTER_ROOT/$dead_run/logs"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$dead_run"
  FAKE_FAST_SLEEP=0.1 start_daemon heartbeat
) 2>"$tmp/dead-start.err" &
dead_start=$!
# dead_daemon_ended: the daemon logged use_run's refusal, and no live child of the starting shell
# runs it any more.
dead_daemon_ended() {
  grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" 2>/dev/null &&
    ! live_child "$dead_start" "_heartbeat --namespace $ns --run $dead_run"
}
dead_rc=0
judged_start "$dead_start" dead_daemon_ended || dead_rc=$?
((dead_rc != 124)) ||
  fail "start_daemon napped $start_spare more times after its daemon had ended without writing its pidfile: its wait does not end on the daemon's end: $(cat "$tmp/dead-start.err")"
((dead_rc != 0)) || fail "start_daemon returned 0 for a daemon that ended without writing its pidfile"
grep -qF "the heartbeat daemon ended before this command saw its pidfile name it running" "$tmp/dead-start.err" ||
  fail "start_daemon's refusal of a daemon that ended does not name its end: $(cat "$tmp/dead-start.err")"
! grep -q 'No such file' "$tmp/dead-start.err" ||
  fail "start_daemon's check of a daemon that had gone printed the shell's error for its /proc entry: $(cat "$tmp/dead-start.err")"
grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" ||
  fail "the daemon did not end where this case ends it, at use_run's refusal of a run with no state.json: $(cat "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log")"
# The shell with job control on, starting a daemon whose run has the state.json it needs. Its
# heartbeat is gated as in (o), and never opened: it stays in its first period until it is killed
# below.
readonly monitor_run=lt-20261122t000000-0b0e
monitor_dir=$LOADTEST_CLUSTER_ROOT/$monitor_run
mkdir -p "$monitor_dir/logs"
jq -n --arg ns "$ns" '{namespace: $ns}' >"$monitor_dir/state.json"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$monitor_run"
  set -m
  FAKE_FAST_SLEEP=0.1 FAKE_SLEEP_GATE=$fake/root-slowstart.gate start_daemon heartbeat
) 2>"$tmp/monitor-start.err" &
monitor_start=$!
monitor_rc=0
judged_start "$monitor_start" pidfile_live "$monitor_dir/heartbeat.pid" || monitor_rc=$?
((monitor_rc != 124)) ||
  fail "start_daemon with job control on napped $start_spare more times after its daemon had written its pidfile and was running: $(cat "$tmp/monitor-start.err")"
((monitor_rc == 0)) ||
  fail "start_daemon with job control on refused a daemon it had started: $(cat "$tmp/monitor-start.err")"
monitor_hb=$(cat -- "$monitor_dir/heartbeat.pid" 2>/dev/null) && kill -0 "$monitor_hb" 2>/dev/null ||
  fail "the heartbeat start_daemon started with job control on is not running: $(cat "$monitor_dir/logs/heartbeat.log" 2>/dev/null)"
kill -TERM -- "-$monitor_hb" 2>/dev/null || true
pass "up waits for each daemon until it writes its pidfile, however many naps its start is held for, start_daemon ends non-zero, naming the daemon's end, once a daemon has ended without writing it, and a shell with job control on starts a daemon that lives"
rm -- "$bin/jq"
hash -r

# (gg) nats_provision starts its port-forward in the background, its output redirected to its log,
# and reads the forwarded port from that log at once. The background shell opens the log only when
# it runs, so on a loaded box the read could come first: sed found no file and exited 2, and up
# stopped under errexit with no word of why. A DEBUG trap runs in nats_provision's own shell just
# before the port-forward command is started (set -T carries it into the function), so it sees
# whether the log is there at the moment the read can first race the open.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-provision-log
provision_seen=$tmp/provision-log-seen
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run lt-20261122t120000-f00d
  mkdir -p "$RUN_DIR/logs"
  write_lock "$RUN" "$(utc_now)"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$FIXTUREBUCKETS"
  chmod +x "$FIXTUREBUCKETS"
  : >"$provision_seen"
  set -T
  # shellcheck disable=SC2016 # expanded when the trap runs, inside nats_provision
  trap '[[ $BASH_COMMAND != *" port-forward svc/nats "* ]] || { [ -e "$RUN_DIR/logs/nats-provision.log" ] && echo present || echo missing; } >>"$provision_seen"' DEBUG
  nats_provision
  trap - DEBUG
  [ "$(cat "$provision_seen")" = present ] ||
    fail "nats_provision started its port-forward when its log was '$(cat "$provision_seen")', not present: its read of the port could meet no file"
)
rm -f -- "$fake/lock.json"
pass "nats_provision makes its log before it starts the port-forward, so its first read of the forwarded port never meets a missing file"

# (hh) The suite's guard is Bazel's bound for the part and nothing else, which the target
# cluster_test hands it as LEGION_PROOF_DEADLINE_MS, and proof_guard_from_env makes every wait
# give up at it; with none set, as on a person's machine, a wall-time guard of the suite's own
# would fail a healthy run that a loaded machine only made slow, so there is none. A probe sources
# proof-wait.sh as this suite does and waits for a fact that holds at its third poll, its clock
# reading a year later from the second poll on: with a deadline already past it fails at its first
# poll, naming the fact; with none it holds at the third, which no guard the suite made up for
# itself, however long, lets it reach.
gg_dir=$tmp/gg
mkdir -p "$gg_dir"
cat >"$gg_dir/probe.sh" <<EOF
work=$gg_dir
fail() { printf 'FAIL: %s\n' "\$*"; exit 1; }
note() { :; }
source "$here/../../../../scripts/e2e/lib/proof-wait.sh"
proof_guard_from_env
# Its own counter: wait_held keeps a local named polls, which a function it calls would share.
third_calls=0
# From its second poll on, the probe's clock reads a year later: a wait with no guard still holds
# at its third poll, and a wait under any deadline the suite made up gives up at its second.
third() {
  third_calls=\$((third_calls + 1))
  ((third_calls < 2)) || proof_now_ms() { printf '%s\n' "\$((\${EPOCHREALTIME/[.,]/} / 1000 + 31536000000))"; }
  ((third_calls >= 3))
}
wait_for "the third poll" third
echo "held after \$third_calls polls"
EOF
gg_set_rc=0
gg_set=$(LEGION_PROOF_DEADLINE_MS=$(($(proof_now_ms) - 1000)) bash "$gg_dir/probe.sh" 2>&1) || gg_set_rc=$?
gg_unset_rc=0
gg_unset=$(env -u LEGION_PROOF_DEADLINE_MS bash "$gg_dir/probe.sh" 2>&1) || gg_unset_rc=$?
((gg_set_rc == 1)) && grep -q '^FAIL: gave up waiting for the third poll after 1 polls' <<<"$gg_set" ||
  fail "a wait under a deadline the step exported, already past, did not fail at its first poll naming its fact (exit $gg_set_rc): $gg_set"
((gg_unset_rc == 0)) && [ "$gg_unset" = "held after 3 polls" ] ||
  fail "a wait with no deadline exported did not hold on its fact at its third poll (exit $gg_unset_rc): $gg_unset"
pass "the suite's waits end at the deadline the CI step exports where it is set, naming their fact, and only on their fact where it is not"

# Each probe's exec'd shell reaps its forked subshell. Neither writes a pidfile, and both keep
# running on TERM so the check must wait for the late kubectl call and the subshell's exit.
# It exports FAKE_DIR after exec, as the harness does, so /proc only holds its marker.
local probe_dir probe_mark probe_pid probe_rc probe
local -a probe_args
for probe in without-namespace with-namespace; do
  probe_dir=$tmp/part-end-$probe
  probe_mark=$CLUSTER_TEST_MARK.$probe
  mkdir "$probe_dir"
  mkfifo "$probe_dir/hold"
  probe_args=()
  [ "$probe" = without-namespace ] || probe_args=(-n "$ns")
  env -u FAKE_DIR CLUSTER_TEST_MARK="$probe_mark" bash -ec '
    export FAKE_DIR=$1
    shift
    trap ":" TERM
    (
      exec 3<>"$FAKE_DIR/hold"
      trap ": >\"\$FAKE_DIR/term\"" TERM
      : >"$FAKE_DIR/ready"
      while [ ! -e "$FAKE_DIR/term" ] && [ -d "$FAKE_DIR" ]; do
        read -r -t 0.5 -u 3 || :
      done
      [ -e "$FAKE_DIR/term" ] || exit 1
      kubectl "$@" logs part-end-late-call
      : >"$FAKE_DIR/done"
    )
    :
  ' bash "$probe_dir" "${probe_args[@]}" >"$probe_dir/worker.out" 2>&1 &
  probe_pid=$!
  wait_for "the part-end $probe control to hold at its builtin" test -f "$probe_dir/ready"
  (part_end_check "$probe" "$probe_mark" "$probe_dir") >"$probe_dir/verdict" 2>&1 &
  probe_rc=0
  wait "$!" || probe_rc=$?
  [ -f "$probe_dir/done" ] && all_gone "$probe_pid" ||
    fail "the part-end $probe control returned before the forked shell was done: $(cat "$probe_dir/verdict" "$probe_dir/worker.out")"
  wait "$probe_pid" || fail "the part-end $probe control process failed: $(cat "$probe_dir/worker.out")"
  if [ "$probe" = without-namespace ]; then
    ((probe_rc == 1)) &&
      grep -qxF "FAIL: part $probe: kubectl was called without -n $ns: logs part-end-late-call" "$probe_dir/verdict" ||
      fail "the part-end control did not refuse the late call without -n: $(cat "$probe_dir/verdict")"
  else
    ((probe_rc == 0)) &&
      grep -qxF "PASS: part $probe: every kubectl call of the part (1 of them, the daemons' included) carries -n $ns" "$probe_dir/verdict" ||
      fail "the part-end control did not pass the late call with -n: $(cat "$probe_dir/verdict")"
  fi
done
pass "the part-end check finds a process of the part by its marker, not by a pidfile, waits for a forked shell of the harness, and fails on its late call without -n"

# Hold the child's setup after it makes its fake executables, so even a fast refusals part
# cannot finish before we are ready to send TERM. The gate runs only in the re-exec'd shell. It
# naps with the real sleep binary, never with `read -t`: a TERM that lands while bash waits in
# `read -t` can leave the EXIT trap stopped at its first command substitution, so the child would
# never end (dispatch://INFRA-6321/artifact/term-gate-repro-sh: 18 of 120 runs under gVisor; an
# external sleep, 0 of 60).
local late_dir=$tmp/term-cleanup late_pid late_mark='' late_tmp late_writer late_rc=0 late_writer_rc=0 late_left
mkdir -m 700 "$late_dir" "$late_dir/child"
mkfifo "$late_dir/hold"
printf 'cleanup_gate_sleep=%q\n' "$real_sleep" >"$late_dir/child-env"
cat >>"$late_dir/child-env" <<'EOF'
if [ -v CLUSTER_TEST_MARK ]; then
  unset BASH_ENV
  cleanup_gate=${BASH_SOURCE[0]%/*}/hold
  chmod() {
    command chmod "$@" || return
    while [ -p "$cleanup_gate" ]; do
      "$cleanup_gate_sleep" 0.1 || :
    done
  }
fi
EOF
env -u CLUSTER_TEST_MARK PATH="$real_path" TMPDIR="$late_dir/child" BASH_ENV="$late_dir/child-env" \
  bash "$here/cluster.test.sh" refusals >"$late_dir/out" 2>&1 &
late_pid=$!

late_child_ready() {
  local entry
  if ! kill -0 "$late_pid" 2>/dev/null; then
    wait_impossible="child $late_pid exited: $(<"$late_dir/out")"
    return 1
  fi
  while IFS= read -r -d '' entry; do
    case $entry in
      CLUSTER_TEST_MARK=?*) late_mark=${entry#*=}; break ;;
    esac
  done 2>/dev/null <"/proc/$late_pid/environ" || return 1
  [[ -n $late_mark && $late_mark != "$CLUSTER_TEST_MARK" ]] || return 1
  for late_tmp in "$late_dir"/child/cluster-test.*; do
    [ ! -f "$late_tmp/bin/kubectl" ] || return 0
  done
  return 1
}
wait_for "the child part to re-exec and install its cleanup trap" late_child_ready

# The writer has no pidfile. After its TERM it holds while the child's tmp is there, for at most
# 20 naps of 0.1 s (2 s, below cleanup_term_seconds), and only then writes. A cleanup that waits
# for it keeps that tmp until the writer has written and ended, and then removes both. A cleanup
# that does not wait removes the tmp at once, and the write makes it again, every time.
env CLUSTER_TEST_MARK="$late_mark" bash -ec '
  trap ": >\"\$2/term\"" TERM
  : >"$2/ready"
  while [ ! -e "$2/term" ] && kill -0 "$1" 2>/dev/null; do
    "$4" 0.1 || :
  done
  if [ -e "$2/term" ]; then
    for ((i = 0; i < 20; i++)); do
      [ -d "$3" ] || break
      "$4" 0.1 || :
    done
  fi
  mkdir -p -- "$3/root-late/run"
' bash "$late_pid" "$late_dir" "$late_tmp" "$real_sleep" &
late_writer=$!
wait_for "the late writer to install its TERM trap" test -f "$late_dir/ready"
kill -TERM "$late_pid"
# The suite's own wait, so a child that never ends fails the case at the CI step's deadline,
# naming it, rather than holding the part until the pool's bound; then reap it for its status.
late_gone() { ! proc_live "$1"; }
wait_for "the child part (pid $late_pid) to end after its TERM" late_gone "$late_pid"
wait "$late_pid" || late_rc=$?
wait_for "the late writer (pid $late_writer) to end after the child's cleanup" late_gone "$late_writer"
# The child's output holds cleanup's line for a writer it had to KILL, so the failure shows it.
wait "$late_writer" || late_writer_rc=$?
((late_writer_rc == 0)) ||
  fail "the late writer exited $late_writer_rc; the child's output: $(<"$late_dir/out")"
late_left=$(find "$late_dir/child" -mindepth 1 -printf '%P\n')
[ -z "$late_left" ] || fail "TERM cleanup left files in the child's TMPDIR: ${late_left//$'\n'/, }"
((late_rc == 143)) || fail "the child exited $late_rc after TERM, expected 143: $(<"$late_dir/out")"
[ -f "$late_dir/term" ] || fail "TERM cleanup did not stop the marked late writer"
pass "a part that a TERM stops mid-run stops every process that carries its mark and waits for each before it removes its tmp, so a late write leaves nothing behind"
}

part_rollout() {
# ---- rollout keeps the replicas and the database ---------------------------------------------------

# The commit the replay-mix --rollout-at arm rolls Dispatch to: a 40-hex commit of its own, whose
# image the fake registry resolves to a digest.
local commit_roll=dddddddddddddddddddddddddddddddddddddddd

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# up applies the dispatch Deployment under RollingUpdate maxSurge 1 maxUnavailable 0, so a roll in
# place keeps a replica and the clone's connections through it, unlike Recreate.
awk '/^# dispatch.yaml:/ { d = 1 } d && /^kind: Deployment$/ { dep = 1 }
  dep && /type: RollingUpdate/ { ru = 1 } dep && /maxSurge: 1/ { ms = 1 } dep && /maxUnavailable: 0/ { mu = 1 }
  END { exit !(ru && ms && mu) }' "$fake/applied.yaml" ||
  fail "up's dispatch Deployment is not RollingUpdate maxSurge 1 maxUnavailable 0"

base=$(wc -l <"$fake/kubectl.log")
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout exited $RC: $(cat "$tmp/out")"
new_image=$(jq -r .images.dispatch "$run_dir/state.json")
[ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_roll" ] ||
  fail "rollout did not record the new dispatch commit: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
# The roll in place: the Deployment's render applied at its replica with the new image, then a wait
# on its rollout.
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $new_image" <<<"$dep" && grep -qx '  replicas: 1' <<<"$dep"; } ||
  fail "rollout did not apply dispatch at its one replica with the image $new_image: $dep"
set_at=$(awk -v b="$base" 'NR > b && / apply --server-side / { n = NR } END { print n }' "$fake/kubectl.log")
status_at=$(awk -v s="${set_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$set_at" ] && [ -n "$status_at" ] ||
  fail "rollout did not wait for the Deployment to finish rolling after it applied the image"
# Keeps the replicas: rollout never scales Dispatch to zero, unlike redeploy's scale to 0 and reset.
! grep -q -- 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" ||
  fail "rollout scaled Dispatch to 0, which drops its replica and the clone's connections"
# Keeps the database: rollout runs no reset, so it writes no reset log and recreates no database.
[ -z "$(find "$run_dir/logs" -name 'rollout-*' 2>/dev/null)" ] || fail "rollout wrote a reset log"
! grep -qiE 'create database|drop database' "$fake/kubectl.log" || fail "rollout reset the copy's database"
grep -qF "Dispatch rolled to $new_image (commit $commit_roll)" "$tmp/out" ||
  fail "rollout did not report the roll: $(cat "$tmp/out")"
pass "rollout keeps the replicas and the database: it applies Dispatch's render with the new image at its replicas and waits for the RollingUpdate, with no scale to zero and no reset"
}

part_runner_job() {
# ---- the runner is a Job -------------------------------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-job
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

# The runner manifest up created is a batch/v1 Job named runner with backoffLimit 0, restartPolicy
# Never, activeDeadlineSeconds 43200 and no ttlSecondsAfterFinished. Only the runner Job is created
# (the lock's create goes to lock.json), so created.yaml holds it alone.
grep -qx 'apiVersion: batch/v1' "$fake/created.yaml" || fail "the runner manifest is not batch/v1: $(cat "$fake/created.yaml")"
grep -qx 'kind: Job' "$fake/created.yaml" || fail "the runner manifest is not a Job"
grep -qE '^  name: runner$' "$fake/created.yaml" || fail "the runner Job is not named runner"
grep -qE '^  backoffLimit: 0$' "$fake/created.yaml" || fail "the runner Job has no backoffLimit 0"
grep -qE '^ +restartPolicy: Never$' "$fake/created.yaml" || fail "the runner Job's pod has no restartPolicy Never"
grep -qE '^ +activeDeadlineSeconds: 43200$' "$fake/created.yaml" || fail "the runner Job has no activeDeadlineSeconds 43200"
! grep -qE '^ +ttlSecondsAfterFinished:' "$fake/created.yaml" || fail "the runner Job sets ttlSecondsAfterFinished, so its pod would go before down deletes it"
! grep -qE '^ +serviceAccountName:' "$fake/created.yaml" || fail "the runner Job names a serviceAccountName"
grep -qE '^ +automountServiceAccountToken: false$' "$fake/created.yaml" || fail "the runner Job's pod does not keep automountServiceAccountToken false"

# up resolved the Job's one generated pod and recorded it; it waited for the pod by its label and
# read the name once.
grep -qF -- "wait --for=condition=Ready pod -l job-name=runner" "$fake/kubectl.log" ||
  fail "up did not wait for the runner Job's pod by its label"
grep -qF -- "get pod -l job-name=runner -o jsonpath=" "$fake/kubectl.log" ||
  fail "up did not read the runner Job's pod name by its label"
[ "$(jq -r '.runner_pod // ""' "$run_dir/state.json")" = "$runner_pod" ] ||
  fail "up did not record the runner Job's pod in state.json: $(jq -c .runner_pod "$run_dir/state.json")"

# A step so there are execs and copies into the runner, each of which names the resolved pod and
# none the bare literal "runner".
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC: $(cat "$tmp/out")"
grep -q -- "exec $runner_pod -c runner" "$fake/kubectl.log" ||
  fail "no exec of the part named the resolved runner pod $runner_pod"
grep -q -- "cp $run_dir/loadgen $runner_pod:/work/loadgen" "$fake/kubectl.log" ||
  fail "no cp of the part named the resolved runner pod $runner_pod"
! grep -qE -- "exec (-i )?runner -c runner" "$fake/kubectl.log" ||
  fail "a call named the runner pod by the old literal: $(grep -nE -- 'exec (-i )?runner -c runner' "$fake/kubectl.log" | head -n1)"
! grep -qE -- 'cp [^ ]+ runner:/work' "$fake/kubectl.log" ||
  fail "a cp named the runner pod by the old literal: $(grep -nE -- 'cp [^ ]+ runner:/work' "$fake/kubectl.log" | head -n1)"

# down deletes the Job with --cascade=foreground, so its generated pod goes with it.
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
grep -qE -- "delete jobs -l dispatch-loadtest/run=$run .*--cascade=foreground" "$fake/kubectl.log" ||
  fail "down did not delete the runner Job with --cascade=foreground: $(grep -- 'delete jobs' "$fake/kubectl.log" || echo none)"
[ ! -f "$fake/lock.json" ] || fail "down left the lock"

# A Job that lists two pods for the label makes up refuse, naming both.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-two
printf '%s\n%s\n' "$runner_pod" runner-abc12 >"$fake/runner-pods"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up accepted a runner Job with two pods"
{ grep -qF "$runner_pod" "$tmp/out" && grep -qF runner-abc12 "$tmp/out"; } ||
  fail "up's refusal of a two-pod runner Job does not name both pods: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
pass "the runner is a Job of one pod: up applies a batch/v1 Job with backoffLimit 0, restartPolicy Never, activeDeadlineSeconds 43200 and no ttlSecondsAfterFinished, resolves and records its one generated pod, every exec and cp names that pod, down deletes the Job with --cascade=foreground, and a Job of two pods makes up refuse naming both"
}

# cloudsql_args: up --database cloudsql naming a database outside the pod by address and login: its
# host and instance, the Secret whose keys user and password are its login, the production address
# the guard refuses and the instance-name prefix it requires. The password lives only in that
# Secret, never a cluster.sh flag; the sentinel below stands in for it so a part can prove no
# recorded command line holds it.
readonly cloudsql_secret=scratch1 cloudsql_prod_addr=10.0.0.9 cloudsql_prefix=loadtest-clone-
readonly cloudsql_host=10.9.9.9 cloudsql_instance=loadtest-clone-1
readonly cloudsql_pw='p@ss w/ord'"'"'!'
cloudsql_args=(--database cloudsql --db-host "$cloudsql_host" --db-instance "$cloudsql_instance" --db-login-secret "$cloudsql_secret"
  --prod-address "$cloudsql_prod_addr" --instance-prefix "$cloudsql_prefix")
# The database's DSN parts as the runner pod carries them (values and secretKeyRef env). The fake
# runner's sh composes the guard DSN and the run's pg-url from them, so the parts that drive a run
# set them; DSN_PASSWORD is cloudsql_pw, whose single quote the composed DSN must escape (\' as
# pgdsn reads it).
readonly -a dsn_sentinel_env=("DSN_HOST=$cloudsql_host" DSN_PORT=5432 DSN_USER=copyuser "DSN_PASSWORD=$cloudsql_pw"
  DSN_SSLMODE=require "DSN_INSTANCE=$cloudsql_instance")

part_cloudsql_up() {
# ---- up --database cloudsql with a passing guard --------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-up
export "${dsn_sentinel_env[@]}"
# The database's address may not be production's, and the pod's run takes no outside flag.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --database cloudsql --db-host "$cloudsql_prod_addr" \
  --db-instance "$cloudsql_instance" --db-login-secret "$cloudsql_secret" --prod-address "$cloudsql_prod_addr" --instance-prefix "$cloudsql_prefix"
{ ((RC != 0)) && grep -qF -- "--db-host $cloudsql_prod_addr is production's address" "$tmp/out"; } ||
  fail "up took production's address as --db-host: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --db-host "$cloudsql_host"
{ ((RC != 0)) && grep -qF -- "--db-host is only for --database cloudsql" "$tmp/out"; } ||
  fail "up on the pod took --db-host: $(cat "$tmp/out")"
no_create || fail "up created something before refusing the database's flags"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on
((RC == 0)) || fail "up --database cloudsql with a passing guard exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# up's --dispatch-env: kept in state.json and set on the Dispatch Deployment it applies at 0.
jq -e '.dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}' "$run_dir/state.json" >/dev/null ||
  fail "up did not record its --dispatch-env in state.json: $(jq -c .dispatch_env "$run_dir/state.json")"
grep -qF -- 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on' "$fake/kubectl.log" ||
  fail "up did not set its --dispatch-env on the Dispatch Deployment: $(grep -F 'set env' "$fake/kubectl.log")"

# No Postgres pod: postgres.yaml was never applied, so no Postgres StatefulSet.
! grep -q '^# postgres.yaml:' "$fake/applied.yaml" || fail "up --database cloudsql applied the Postgres StatefulSet"
# The target guard ran in the runner before Dispatch was ever scaled above 0.
[ -s "$fake/guard-runs" ] || fail "up --database cloudsql ran no target guard in the runner"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "the guard call is not loadgen copy -check-target -target cloudsql: $(cat "$fake/guard-runs")"
grep -q -- "-prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix" "$fake/guard-runs" ||
  fail "the guard call names no -prod-address and -instance-prefix: $(cat "$fake/guard-runs")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF -- '-instance "$DSN_INSTANCE"' "$fake/guard-runs" || fail "the guard call does not take the instance from the runner's env: $(cat "$fake/guard-runs")"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "up --database cloudsql scaled Dispatch above 0: $(grep -- 'scale deployment dispatch' "$fake/kubectl.log")"

# The Dispatch Deployment is applied at 0 replicas and composes DATABASE_URL in its own command
# from the address as values and the login Secret's two keys as secretKeyRef env.
awk '/^# dispatch.yaml:/ { d = 1 } d && /^kind: Deployment$/ { dep = 1 }
  dep && /replicas: 0/ { r = 1 } END { exit !(dep && r) }' "$fake/applied.yaml" ||
  fail "up did not apply the Dispatch Deployment at 0 replicas"
grep -q 'command: \[/bin/sh, -ec\]' "$fake/applied.yaml" || fail "the Dispatch container does not compose DATABASE_URL in its own command"
grep -q 'exec /usr/local/bin/envoy-dispatch' "$fake/applied.yaml" || fail "the Dispatch command does not exec envoy-dispatch after composing the DSN"
grep -A1 -- '- name: DSN_HOST' "$fake/applied.yaml" | grep -qF "value: \"$cloudsql_host\"" || fail "the Dispatch Deployment does not take the database's host as a value"
for key in user password; do
  grep -qE "key: $key$" "$fake/applied.yaml" || fail "the Dispatch Deployment has no secretKeyRef for key $key"
done
[ "$(grep -c -- "name: $cloudsql_secret$" "$fake/applied.yaml")" -ge 2 ] ||
  fail "the Dispatch Deployment's login env do not both read the Secret $cloudsql_secret"
! grep -qE '^ *(name|secretName): dispatch-copy-' "$fake/applied.yaml" "$fake/created.yaml" || fail "a manifest still reads an INFRA-7289 Secret dispatch-copy-*"
# The runner Job reads the same login and takes the instance and TLS mode as values.
grep -A1 -- '- name: DSN_INSTANCE' "$fake/created.yaml" | grep -qF "value: \"$cloudsql_instance\"" || fail "the runner Job does not carry the instance"
grep -A1 -- '- name: DSN_SSLMODE' "$fake/created.yaml" | grep -qF 'value: require' || fail "the runner Job does not carry sslmode require"
# state.json records the mode and the database, not the password (which cluster.sh never holds).
[ "$(jq -r .database "$run_dir/state.json")" = cloudsql ] || fail "state.json does not record database cloudsql"
[ "$(jq -r '[.cloudsql.host, .cloudsql.port, .cloudsql.instance, .cloudsql.login_secret] | join(" ")' "$run_dir/state.json")" = "$cloudsql_host 5432 $cloudsql_instance $cloudsql_secret" ] ||
  fail "state.json does not record the database: $(jq -c .cloudsql "$run_dir/state.json")"
! grep -qF -- "$cloudsql_pw" "$run_dir/state.json" || fail "state.json holds the Secret's password"
# No recorded command line of cluster.sh holds the Secret's password value.
! grep -qF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" 2>/dev/null ||
  fail "a recorded kubectl command line holds the Secret's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the cloudsql run exited $RC: $(cat "$tmp/out")"
pass "up --database cloudsql names the database by address and login: it refuses production's address, applies no Postgres StatefulSet, runs the target guard in the runner, applies Dispatch at 0 replicas with the login Secret's secretKeyRefs and a command that composes DATABASE_URL, sets and records its --dispatch-env, and holds no part of the Secret's password on any command line"
}

part_github_fake_up() {
# ---- up --github-fake: the copy's Dispatch names the fake with a throwaway App --------------------

fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-refused
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake 5 --github-fake-image "$fake_image"
{ ((RC != 0)) && grep -q -- "--github-fake '5' is not sample or 0" "$tmp/out"; } || fail "up took --github-fake 5: exit $RC"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample
{ ((RC != 0)) && grep -q -- "--github-fake-image <ref@sha256> is required" "$tmp/out"; } || fail "up took --github-fake with no --github-fake-image: exit $RC"
[ ! -f "$fake/applied.yaml" ] || ! grep -q '^kind:' "$fake/applied.yaml" || fail "a refused up applied a manifest"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-up
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample --github-fake-image "$fake_image" --ci-revisions-seed \
  --merge-window-no-record "the test's merge window worker has no record of the day"
((RC == 0)) || fail "up --github-fake sample exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
dispatch=$(awk '/^# dispatch.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# dispatch.yaml:/ { d = 0 } d' "$fake/applied.yaml")
grep -A1 -- '- name: DISPATCH_GITHUB_API_BASE' <<<"$dispatch" | grep -q "value: http://github-fake.$ns.svc:9022" ||
  fail "the copy's Dispatch names no DISPATCH_GITHUB_API_BASE of the fake's Service"
for key in DISPATCH_APP_CLIENT_ID DISPATCH_APP_PEM_B64; do
  grep -q "key: $key$" <<<"$dispatch" || fail "the copy's Dispatch reads no $key from the run's Secret"
done
! grep -qE 'name: DISPATCH_DEV_SIGNIN$' "$fake/applied.yaml" || fail "the copy's Dispatch sets DISPATCH_DEV_SIGNIN"
pem=$(awk '$1 == "DISPATCH_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
base64 -d <<<"$pem" | openssl pkey -noout -text 2>/dev/null | grep -q 'Private-Key: (2048 bit' ||
  fail "the run's Secret holds no 2048-bit RSA key as DISPATCH_APP_PEM_B64"
[ "$(jq -r '.github_fake.latency + " " + .github_fake.image + " " + (.github_fake.ci_revisions_seed | tostring)' "$run_dir/state.json")" = "sample $fake_image true" ] ||
  fail "state.json does not record the fake: $(jq -c .github_fake "$run_dir/state.json")"
# The copy's listener runs production's GitHub route with CI verify on, checking each webhook
# against the run's own throwaway secret, which the listener's Secret and state.json hold and no
# command line or output shows.
listener=$(awk '/^# listener.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# listener.yaml:/ { d = 0 } d' "$fake/applied.yaml")
for want in 'name: ENVOY_WEBHOOKS' 'value: github' 'name: ENVOY_CI_VERIFY' 'name: ENVOY_CI_LANE' 'key: ENVOY_GITHUB_WEBHOOK_SECRET' 'name: ENVOY_MERGE_WINDOW_APP_ID'; do
  grep -qF -- "$want" <<<"$listener" || fail "the copy's listener under --github-fake lacks '$want': $(grep -n 'ENVOY_' <<<"$listener")"
done
grep -A1 -- '- name: ENVOY_CI_VERIFY' <<<"$listener" | grep -qF 'value: "on"' || fail "the copy's listener does not run ENVOY_CI_VERIFY=on"
hook=$(jq -r '.secrets.github_webhook_secret' "$run_dir/state.json")
[[ $hook =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway webhook secret: '$hook'"
grep -qxF "  ENVOY_GITHUB_WEBHOOK_SECRET: $hook" "$fake/applied.yaml" || fail "the listener's Secret does not hold state.json's webhook secret"
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the webhook secret is on a recorded command line or in the output"
! grep -qF -- "$pem" "$fake/kubectl.log" "$fake/kubectl-calls.log" 2>/dev/null || fail "a recorded kubectl command line holds the App key"
# A Dispatch with no NATS (prepare's dispatch-fill and dispatch-m1) renders on this run's state with
# none of the fake's settings: neither the App's nor the merge window's, which such a server refuses.
nonats=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns STATE=$run_dir/state.json
  mapfile -t values < <(manifest_values)
  RENDER_WITHOUT_GITHUB_FAKE=1 render_manifest "$MANIFESTS/dispatch.yaml" DISPATCH_NAME=dispatch-m1 DISPATCH_SERVICE=dispatch-m1 DISPATCH_ROLE=dispatch-m1 "${values[@]}"
) || fail "dispatch.yaml did not render for a Dispatch with no NATS on the fake's run"
grep -qx '  name: dispatch-m1' <<<"$nonats" &&
  ! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|DISPATCH_MERGE_GROUP_CANCELS)' <<<"$nonats" ||
  fail "a Dispatch with no NATS rendered with the GitHub fake's settings: $(grep -nE 'GITHUB|DISPATCH_APP_|MERGE' <<<"$nonats")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the github-fake run exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_VERDICT_APP_ID|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|ENVOY_WEBHOOKS|ENVOY_GITHUB_WEBHOOK_SECRET|ENVOY_CI_VERIFY)|^  ENVOY_GITHUB_WEBHOOK_SECRET:' "$fake/applied.yaml" ||
  fail "a run that names no fake applied a GitHub App, a base, a merge window or a GitHub route, which run only with the fake"
run_cluster down --namespace "$ns"
pass "up --github-fake sample names the fake's Service as the copy's DISPATCH_GITHUB_API_BASE with a throwaway 2048-bit App key from the run's Secret and no DISPATCH_DEV_SIGNIN, gives the copy's listener production's GitHub route with ENVOY_CI_VERIFY=on and a throwaway webhook secret kept in the listener's Secret and state.json, records the fake in state.json, keeps the key and the secret off every command line, refuses a bad delay and a missing image, and a run with no fake gets none of them; a Dispatch with no NATS renders on the fake's run with none of the fake's settings"
}

part_cloudsql_broker() {
# ---- the guard refuses a clone that still holds broker --------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-broker
FAKE_GUARD=broker run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 1)) || fail "up --database cloudsql with a guard that refuses broker exited $RC, not 1: $(cat "$tmp/out")"
[ -s "$fake/guard-runs" ] || fail "up ran no target guard in the runner"
grep -qF 'broker' "$tmp/out" || fail "up's refusal does not name broker: $(cat "$tmp/out")"
grep -qF 'the copy target guard refused' "$tmp/out" || fail "up does not say the target guard refused: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused cloudsql up exited $RC: $(cat "$tmp/out")"
pass "the guard refuses a clone that still holds broker: up --database cloudsql exits 1 and prints the guard's refusal naming broker"
}

part_cloudsql_no_dispatch() {
# ---- a refused target never starts Dispatch ------------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-nodispatch
FAKE_GUARD=broker run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 1)) || fail "up --database cloudsql with a refusing guard exited $RC, not 1: $(cat "$tmp/out")"
# No Postgres StatefulSet was applied, and Dispatch was never scaled above 0 replicas.
! grep -q '^# postgres.yaml:' "$fake/applied.yaml" || fail "a refused target applied the Postgres StatefulSet"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "a refused target scaled Dispatch above 0: $(grep -- 'scale deployment dispatch' "$fake/kubectl.log")"
! grep -q -- 'scale deployment/dispatch' "$fake/kubectl.log" ||
  fail "a refused target scaled deployment/dispatch: $(grep -- 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused cloudsql up exited $RC: $(cat "$tmp/out")"
pass "a refused target never starts Dispatch: with a refusing guard no kubectl call scales Dispatch above 0 and no Postgres StatefulSet is applied"
}

# copy_args: cluster.sh copy's flags on a database no restore loaded (the outside database), whose
# source's snapshot time --recovery-point gives. The ranking copy is dispatch_rank, a file copy of
# the source on the same server, which the runner reaches through its own env with
# DSN_DBNAME=dispatch_rank, so no step reads a second Secret.
readonly copy_recovery=2026-12-01T04:00:00Z
# shellcheck disable=SC2054 # ACME,BETA is one --private-projects flag value, not two elements
copy_args=(--multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery")
# The copy's Postgres pod's DSN parts as the runner pod carries them (values and the
# postgres-credentials Secret's keys).
readonly -a pod_dsn_env=("DSN_HOST=postgres.$ns.svc" DSN_PORT=5432 DSN_USER=dispatch "DSN_PASSWORD=$cloudsql_pw"
  DSN_SSLMODE=disable DSN_INSTANCE=postgres)
readonly restore_bucket=example-dump-bucket restore_prefix=dumps/2026-12-19T03:00:00Z/
readonly restore_snapshot=2026-12-19T03:00:00.123456Z restore_start=2026-12-19T10:00:00Z

part_copy() {
# ---- cluster.sh copy: the five steps on the fakes -------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# up ran its own target guard; drop it so a refused copy is seen to run none.
rm -f "$fake/guard-runs"

# On a database no restore loaded, --recovery-point is required and validated; a copy that
# chooses its multiple needs the three counts of 2026-12-01 by name. Each is refused before any
# step touches the cluster.
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA
{ ((RC != 0)) && grep -qF -- '--recovery-point <RFC3339 UTC> is required' "$tmp/out"; } ||
  fail "copy accepted a missing --recovery-point on a database no restore loaded: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point not-a-date
{ ((RC != 0)) && grep -qF -- "--recovery-point 'not-a-date' is not an RFC3339" "$tmp/out"; } ||
  fail "copy accepted a malformed --recovery-point: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --private-projects ACME,BETA --recovery-point "$copy_recovery" --baseline-comments 268870 --baseline-asks 13293
{ ((RC != 0)) && grep -qF -- '--baseline-documents <n> is required' "$tmp/out"; } ||
  fail "copy chose a multiple with no --baseline-documents: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 0 --private-projects ACME,BETA --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF -- "--multiple '0' is not a whole number >= 1" "$tmp/out"; } ||
  fail "copy took --multiple 0: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"

# up applied its Dispatch; drop that render so what is left in applied.yaml is cluster.sh copy's.
rm -f "$fake/applied.yaml"
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy exited $RC: $(cat "$tmp/out")"

# Step 1 and step 2's guard: one on dispatch and one on the ranking copy dispatch_rank, each
# composed in the runner from its own env.
[ "$(grep -c -- 'copy -check-target -target cloudsql' "$fake/guard-runs")" = 2 ] ||
  fail "copy did not run exactly two target guards: $(cat "$fake/guard-runs")"
[ "$(grep -c 'DSN_DBNAME=dispatch_rank' "$fake/guard-runs")" = 1 ] || fail "copy ran no guard on the ranking copy dispatch_rank: $(cat "$fake/guard-runs")"
# Step 2: the ranking copy is made by loadgen copy -make-rank-copy and dropped by -drop-rank-copy;
# the ranking Dispatch is manifests/dispatch.yaml rendered with DISPATCH_NAME=dispatch-rank on the
# database dispatch_rank, scaled to 1, ranked, scaled to 0, and every object it made deleted.
grep -q '/work/loadgen copy -make-rank-copy -target cloudsql' "$fake/runner-starts" ||
  fail "copy did not make the ranking copy with loadgen copy -make-rank-copy: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -q '/work/loadgen copy -drop-rank-copy -target cloudsql' "$fake/runner-starts" ||
  fail "copy did not drop the ranking copy with loadgen copy -drop-rank-copy: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -q '^# dispatch.yaml:' "$fake/applied.yaml" || fail "copy applied no dispatch.yaml render for the ranking Dispatch"
for n in dispatch-rank dispatch-rank-pprof; do
  grep -qE "^  name: $n\$" "$fake/applied.yaml" || fail "the ranking render has no object named $n: $(grep -E '^  name:' "$fake/applied.yaml")"
done
grep -qE 'dispatch-loadtest/role: dispatch-rank$' "$fake/applied.yaml" || fail "the ranking render's role label is not dispatch-rank"
grep -q 'dbname=dispatch_rank sslmode=require' "$fake/applied.yaml" || fail "the ranking render does not read the database dispatch_rank"
grep -qE 'scale deployment dispatch-rank --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the ranking Dispatch to 1"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy did not rank the source once: $(cat "$fake/rank-clone-runs" 2>/dev/null)"
grep -q -- '-server http://dispatch-rank.loadtest-test.svc:8766' "$fake/rank-clone-runs" || fail "the source's ranking does not go through the dispatch-rank server: $(cat "$fake/rank-clone-runs")"
grep -q 'DSN_DBNAME=dispatch_rank' "$fake/rank-clone-runs" || fail "the source's ranking does not read dispatch_rank: $(cat "$fake/rank-clone-runs")"
grep -q -- '-out /work/copy' "$fake/rank-clone-runs" || fail "the source's ranking does not write /work/copy: $(cat "$fake/rank-clone-runs")"
grep -qE 'scale deployment dispatch-rank --replicas 0' "$fake/kubectl.log" || fail "copy did not scale dispatch-rank to 0"
grep -qE 'delete deployment dispatch-rank service dispatch-rank dispatch-rank-pprof' "$fake/kubectl.log" ||
  fail "copy did not delete every object the ranking render made: $(grep 'delete deployment dispatch-rank' "$fake/kubectl.log" || echo none)"
# Steps 2 to 5 ran as runner jobs, in order (each record's first line names its job).
[ "$(grep -oE '^copy-[a-z-]+ sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)" = copy-rank-make,copy-rank-drop,copy-multiply,copy-probe,copy-seed-finish,copy-rank-copy ] ||
  fail "copy's runner jobs did not run in order: $(grep -oE '^copy-[a-z-]+ sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -run-start [0-9TZ:-]+ -recovery-point $copy_recovery" "$fake/runner-starts" ||
  fail "the multiply call lacks -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -run-start and -recovery-point: $(grep -- /work/loadgen "$fake/runner-starts")"
! grep -q -- '-max-multiple' "$fake/runner-starts" || fail "a run whose claim up sized for no multiple passed -max-multiple"
grep -qE '/work/loadgen copy -probe-projects .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the probe call is not loadgen copy -probe-projects through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 15m( sh)?$' "$fake/runner-starts" ||
  fail "the seed-finish call is not loadgen seed-finish -pg-file with copy's own -timeout 15m: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qE '/work/loadgen copy -rank -rank-side copy .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the copy ranking is not loadgen copy -rank -rank-side copy through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
# Step 4 scaled the copy's Dispatch up (one replica). Only the multiply takes the source's
# snapshot; state.json records it with the run's start and the multiple.
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the copy's Dispatch to 1"
[ "$(grep -c -- "-recovery-point $copy_recovery" "$fake/runner-starts")" = 1 ] ||
  fail "a call other than the multiply carries -recovery-point: $(grep -- /work/loadgen "$fake/runner-starts")"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.multiple)"' "$run_dir/state.json")" = "$copy_recovery 10" ] ||
  fail "state.json does not record the source's snapshot and the multiple: $(jq -c .copy "$run_dir/state.json")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$fake/guard-runs" "$fake/rank-clone-runs" ||
  fail "a recorded command line holds the database's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the copy run exited $RC: $(cat "$tmp/out")"
pass "cluster.sh copy runs its steps in order on the fakes -- the guards on dispatch and dispatch_rank, the ranking copy made, the source's ranking through dispatch-rank, the ranking copy dropped, the multiply, the probe projects and seed-finish through the copy's Dispatch, and the copy's ranking -- each loadgen copy call's flags are right, a missing or malformed flag is refused by name before any step, and no command line holds the database's password"
}

part_copy_broker() {
# ---- copy refuses a ranking copy that still holds broker ------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-broker
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
rm -f "$fake/applied.yaml"
FAKE_RANK_GUARD=broker run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy with a ranking copy that holds broker exited $RC, not 1: $(cat "$tmp/out")"
grep -qF broker "$tmp/out" || fail "copy's refusal does not name broker: $(cat "$tmp/out")"
grep -qF "the copy target guard refused the database dispatch_rank" "$tmp/out" || fail "copy does not say the ranking copy's guard refused: $(cat "$tmp/out")"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied the ranking Dispatch although the ranking copy's guard refused"
! grep -qE 'scale deployment dispatch(-rank)? --replicas [1-9]' "$fake/kubectl.log" ||
  fail "copy scaled a Dispatch above 0 although the ranking copy's guard refused: $(grep 'scale deployment' "$fake/kubectl.log")"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source although the ranking copy's guard refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused copy exited $RC: $(cat "$tmp/out")"
pass "copy refuses a ranking copy that still holds broker: it exits 1 naming broker, applies no dispatch-rank and scales no Dispatch above 0"
}

part_copy_resumes() {
# ---- copy resumes ---------------------------------------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-resumes
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
# The multiply (step 3) fails once, after the source's ranking (step 2) is already in the step
# directory, so copy exits non-zero.
export FAKE_COPY_FULL_FAIL_ONCE=1
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy whose multiply failed exited $RC, not 1: $(cat "$tmp/out")"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "the first copy did not rank the source once"
[ -f "$fake/rank-clone-done" ] || fail "the first copy left no source-ranking marker in the step directory"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 1 ] || fail "the first copy did not start the multiply once"
# copy --resume does not rank the source again (its ranking is in the step directory) and runs the
# multiply again, which now passes, so steps 4 and 5 run. Before that multiply it scales the copy's
# Dispatch to 0, as a resume after a failed step 4 or 5 finds it scaled up.
kubectl_lines=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume
((RC == 0)) || fail "copy --resume exited $RC: $(cat "$tmp/out")"
first_scale=$(tail -n +"$((kubectl_lines + 1))" "$fake/kubectl.log" | grep -oE 'scale deployment dispatch --replicas [0-9]+' | head -n 1)
[ "$first_scale" = "scale deployment dispatch --replicas 0" ] ||
  fail "copy --resume's first scale of the copy's Dispatch is '$first_scale', not to 0 before the multiply"
grep -qF "step 2 is skipped" "$tmp/out" || fail "copy --resume did not skip the source's ranking: $(cat "$tmp/out")"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy --resume ranked the source again: $(cat "$fake/rank-clone-runs")"
[ "$(grep -c '^copy-rank-make ' "$fake/runner-starts")" = 1 ] || fail "copy --resume made the ranking copy again"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 2 ] || fail "copy --resume did not run the multiply again"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "copy --resume did not reach the copy's ranking (step 5)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the resumed copy exited $RC: $(cat "$tmp/out")"
pass "copy resumes: after a failed multiply, copy --resume skips the source's ranking (already in the step directory) and runs the multiply again, then the probe projects, seed-finish and the copy's ranking"
}

# pod_up ROOT [UP FLAGS...]: up on the copy's Postgres pod (the default) with the pod's DSN env in
# the runner; sets run, run_dir and pg_pw (the pod's password, from state.json).
pod_up() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  shift
  export "${pod_dsn_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "$@"
  ((RC == 0)) || fail "up on the copy's Postgres pod exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  pg_pw=$(jq -r .secrets.pg_password "$run_dir/state.json")
}

part_restore() {
# ---- cluster.sh restore: the dump into the copy's Postgres pod -------------------------------------

pod_up "$tmp/root-restore" --source-size-gib 1 --claim-multiple 7
# up sized the claim for the source at the multiple with 30% free (1 GiB × 7 ÷ 0.7 = 10Gi), on the
# default tier and ComputeClass.
[ "$(jq -r '"\(.postgres.volume) \(.postgres.claim_multiple) \(.postgres.tier) \(.postgres.compute_class)"' "$run_dir/state.json")" = "10Gi 7 db-custom-32-212992 dispatch-scratch-db" ] ||
  fail "up did not record the claim, its multiple, the tier and the class: $(jq -c .postgres "$run_dir/state.json")"
grep -q '^ *storage: 10Gi$' "$fake/applied.yaml" || fail "the Postgres claim is not 10Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF 'cloud.google.com/compute-class: "dispatch-scratch-db"' "$fake/applied.yaml" || fail "the Postgres pod does not select the ComputeClass dispatch-scratch-db"
{ grep -qF 'cpu: "32"' "$fake/applied.yaml" && grep -qF 'memory: 208Gi' "$fake/applied.yaml"; } ||
  fail "the Postgres pod is not at production's tier, 32 CPU and 208Gi"

# Each flag is refused by name before anything of the run changes.
mark=$(own_calls_mark)
run_cluster restore --namespace "$ns" --dump-prefix "$restore_prefix"
{ ((RC != 0)) && grep -qF -- '--dump-bucket <bucket> is required' "$tmp/out"; } || fail "restore took no --dump-bucket: $(cat "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix 'dumps/a,uid=0/'
{ ((RC != 0)) && grep -qF -- "--dump-prefix 'dumps/a,uid=0/' is not a path of the bucket" "$tmp/out"; } || fail "restore took a prefix with a comma: $(cat "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --run-start yesterday
{ ((RC != 0)) && grep -qF -- "--run-start 'yesterday' is not an RFC3339" "$tmp/out"; } || fail "restore took a malformed --run-start: $(cat "$tmp/out")"
writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (scale|apply|create|delete|exec) " || true)
[ -z "$writes" ] || fail "a refused restore changed the copy: $writes"

run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --run-start "$restore_start" --jobs 8
((RC == 1)) || fail "restore into a claim too small for the restored database exited $RC, not 1: $(cat "$tmp/out")"
# The restore ran whole: Dispatch and the listener stopped, database dispatch made empty, the Job
# created and its pod given loadgen, loadgen restore run there with the DSN on standard input,
# the Job deleted, pg_stat_statements created, and the source recorded.
stop=$(grep -n 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
dropped=$(grep -n 'drop database if exists dispatch with (force)' "$fake/kubectl.log" | cut -d: -f1)
created=$(grep -n 'create database dispatch owner dispatch' "$fake/kubectl.log" | cut -d: -f1)
job=$(awk '$1 == "create" { print $2 }' "$fake/restore-job.log")
loaded=$(grep -n 'exec -i restore-q8x4m -c restore' "$fake/kubectl.log" | cut -d: -f1)
gone=$(awk '$1 == "delete" { print $2 }' "$fake/restore-job.log")
ext=$(grep -n 'create extension if not exists pg_stat_statements' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
for v in stop dropped created job loaded gone ext; do
  [ -n "${!v}" ] || fail "restore made no $v call: $(cat "$fake/kubectl.log")"
done
((stop < dropped && dropped < created && created <= job && job < loaded && loaded <= gone && gone < ext)) ||
  fail "restore's order is wrong (stop $stop, drop $dropped, create $created, Job $job, load $loaded, delete $gone, extension $ext)"
grep -qF 'serviceAccountName: dispatch-copy-restore' "$fake/created.yaml" || fail "the restore Job does not run as dispatch-copy-restore"
grep -qF "bucketName: $restore_bucket" "$fake/created.yaml" || fail "the restore Job does not mount the bucket $restore_bucket"
grep -qF "mountOptions: \"implicit-dirs,only-dir=${restore_prefix%/}\"" "$fake/created.yaml" || fail "the restore Job does not mount the dump's prefix alone"
[ -x "$fake/restore/work/loadgen" ] || fail "restore did not copy loadgen into the restore's pod"
run_line=$(cat "$fake/restore-runs")
# shellcheck disable=SC2016 # the restore pod's sh variables, as the recorded script holds them
for want in '/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -run-start "$3" -jobs "$4"' \
  " sh /dump $restore_prefix $restore_start 8"; do
  [[ $run_line == *"$want"* ]] || fail "loadgen restore's call lacks '$want': $run_line"
done
grep -qxF "host=postgres.$ns.svc port=5432 user=dispatch password='$pg_pw' dbname=dispatch sslmode=disable" "$fake/restore-stdin" ||
  fail "loadgen restore did not get the copy's DSN on its standard input: $(cat "$fake/restore-stdin")"
! grep -rqF -- "$pg_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/restore-runs" ||
  fail "a recorded command line holds the Postgres password"
[ "$(jq -r '"\(.restore.snapshot) \(.restore.dump_prefix) \(.restore.run_start) \(.restore.size_bytes)"' "$run_dir/state.json")" = "$restore_snapshot $restore_prefix $restore_start 10737418240" ] ||
  fail "state.json does not record the restore: $(jq -c .restore "$run_dir/state.json")"
grep -qF "restore done: the dump's snapshot $restore_snapshot, the run's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
# The restored 10 GiB at multiple 7 with 30% free needs 100Gi; this run's claim, sized before any
# restore for a source of 1 GiB, is refused naming how to size it.
grep -qF -- "needs a 100Gi claim, more than this run's 10Gi; bring the copy up again with --source-size-gib 10.0 --claim-multiple 7" "$tmp/out" ||
  fail "restore did not refuse a claim too small for the restored database: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"

# A refused dump: loadgen's message, exit 1, the Job deleted, and state.json's restore unfinished,
# which copy refuses.
pod_up "$tmp/root-restore-refused"
FAKE_RESTORE=refuse run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 1)) || fail "restore of a refused dump exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'loadgen restore ended with 1' "$tmp/out" && grep -qF 'masked-post-data.sql' "$tmp/out"; } ||
  fail "restore's refusal does not carry loadgen's message naming the part: $(cat "$tmp/out")"
grep -qF 'masked-post-data.sql' "$run_dir/logs/restore.log" || fail "restore.log does not hold loadgen's refusal"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job of a refused dump was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1
{ ((RC != 0)) && grep -qF 'holds a restore that did not finish' "$tmp/out"; } || fail "copy took a database whose restore did not finish: $(cat "$tmp/out")"
! grep -q '^copy-' "$fake/runner-starts" 2>/dev/null || fail "copy started a step on an unfinished restore"
run_cluster down --namespace "$ns"
pass "restore stops Dispatch, empties database dispatch, runs loadgen restore in a Job of the restore identity with the dump's prefix mounted alone and the DSN on standard input, deletes the Job, records the snapshot and size and prints both times, refuses a claim too small for the restored database, a refused dump and a malformed flag before any change, and copy refuses an unfinished restore"
}

part_copy_pod() {
# ---- cluster.sh copy on the copy's Postgres pod, after the restore --------------------------------

pod_up "$tmp/root-copy-pod" --source-size-gib 10 --claim-multiple 7
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --run-start "$restore_start"
((RC == 0)) || fail "restore exited $RC: $(cat "$tmp/out")"
rm -f "$fake/guard-runs"
# A restored dump gives the source's snapshot, so --recovery-point is refused.
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF 'restored from a dump, whose snapshot the copy reads; it takes no --recovery-point' "$tmp/out"; } ||
  fail "copy took --recovery-point after a restore: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"
run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 --baseline-comments 268870 \
  --baseline-asks 13293 --run-start "$restore_start"
((RC == 0)) || fail "copy on the pod exited $RC: $(cat "$tmp/out")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF 'copy -check-target -target incluster -dsn-file "$f" -namespace loadtest-test' "$fake/guard-runs" ||
  fail "copy's guard on the pod is not -target incluster in the run's namespace: $(cat "$fake/guard-runs")"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects none -out /work/copy -copy-id $run -run-start $restore_start" "$fake/runner-starts" ||
  fail "the multiply on the pod does not choose its multiple from the three counts within the claim's multiple: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
! grep -q -- '-recovery-point' "$fake/runner-starts" || fail "a call on a restored dump carries -recovery-point"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.multiple) \(.copy.run_start)"' "$run_dir/state.json")" = "null 0 $restore_start" ] ||
  fail "state.json does not record a chosen multiple on the restored dump: $(jq -c .copy "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the copy on the pod exited $RC: $(cat "$tmp/out")"
pass "copy on the copy's Postgres pod reads the restored dump's snapshot (refusing --recovery-point), guards -target incluster, and chooses its multiple from the three counts of 2026-12-01 within the multiple up sized the claim for"
}

# ---- replay-mix (the mix replay against the Cloud SQL copy, and its arms) --------------------------
#
# Each part brings a --database cloudsql run up (replay_mix_setup, whose write_pods copy has a
# running Dispatch pod), then runs cluster.sh replay-mix and reads only that command's own kubectl
# calls (kubectl.log is one ordered log; base is its line count after up). The fake loadgen never
# runs: scrape-processes, pg-statements, run, judge-input and job-files are recorded by the fake and
# answered, so the parts assert the order and shape of the calls cluster.sh makes, not a real run.

# replay_mix_setup ROOT [UP FLAGS...]: up --database cloudsql, with UP FLAGS; sets run, run_dir and
# base.
replay_mix_setup() {
  reset_fake
  # The drain (70 s) and the arms' offsets (30 s) go to the real sleep otherwise.
  # shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
  export FAKE_FAST_SLEEP='70 30'
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${@:2}"
  ((RC == 0)) || fail "replay-mix setup: up --database cloudsql exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  base=$(wc -l <"$fake/kubectl.log")
}

# rline PATTERN: the first kubectl.log line after base (replay-mix's own calls) holding PATTERN.
rline() { awk -v b="$base" -v p="$1" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
# rline2 P Q: the first such line holding both P and Q (a stop, which holds its job name and kill -).
rline2() { awk -v b="$base" -v p="$1" -v q="$2" 'NR > b && index($0, p) && index($0, q) { print NR; exit }' "$fake/kubectl.log"; }
# image_digest_of COMMIT: the digest the fake registry answers for envoy's image of COMMIT, the one
# image_for_commit resolves it to.
image_digest_of() { printf '%s' "https://ghcr.io/v2/cybermonklabs/legion/envoy/manifests/$1" | sha256sum | cut -c1-64; }
# jobs_created NAME AFTER: "LINE IMAGE" for each Job NAME the fake created past kubectl.log line
# AFTER, LINE the create's line there: job-events.log and jobs.yaml hold the creates in one order.
jobs_created() {
  paste -d' ' <(awk '$1 == "create" { print $2, $3 }' "$fake/job-events.log" 2>/dev/null) \
    <(awk '/^---$/ { print (img == "" ? "-" : img); img = ""; next } $1 == "image:" && img == "" { img = $2 }' "$fake/jobs.yaml" 2>/dev/null) |
    awk -v n="$1" -v a="$2" '$1 == n && $2 > a { print $2, $3 }'
}

part_replay_mix() {
replay_mix_setup "$tmp/root-replay-mix"
run_cluster replay-mix --namespace "$ns" smoke --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
# The copy's Dispatch carries DISPATCH_FINAL_METRICS_LOG=1 (from up's dispatch.yaml), and replay-mix
# applies the headless Service dispatch-pods.
grep -q 'name: DISPATCH_FINAL_METRICS_LOG' "$fake/applied.yaml" || fail "the copy's Dispatch does not carry DISPATCH_FINAL_METRICS_LOG"
grep -q 'name: dispatch-pods' "$fake/applied.yaml" || fail "replay-mix did not apply the headless Service dispatch-pods"
# Each Dispatch pod is followed for its final metrics lines (kubectl logs -f).
grep -q -- 'logs dispatch-5d9c -c envoy-dispatch -f' "$fake/kubectl.log" || fail "replay-mix did not follow the Dispatch pod's log"
# The order on the one ordered kubectl.log (the follower is async, so its position is not asserted).
svc=$(rline 'apply'); scrape=$(rline 'scrape-processes'); pgstart=$(rline 'pg-statements')
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-smoke 'kill -TERM'); scrapestop=$(rline2 scrape-smoke 'kill -TERM')
scale0=$(rline 'scale deployment dispatch --replicas 0'); judge=$(rline 'loadgen judge-input'); jobfiles=$(rline 'job-files')
for v in svc scrape pgstart run_at pgstop scrapestop scale0 judge jobfiles; do
  [ -n "${!v}" ] || fail "replay-mix made no $v call:"$'\n'"$(tail -n +"$((base + 1))" "$fake/kubectl.log")"
done
((svc < scrape && scrape < pgstart && pgstart < run_at)) ||
  fail "replay-mix start order wrong (service $svc, sampler $scrape, pg-statements $pgstart, run $run_at)"
((run_at < pgstop && pgstop < scrapestop && scrapestop < scale0)) ||
  fail "replay-mix did not SIGTERM pg-statements at the window's end before the drain and the final lines (run $run_at, pgstop $pgstop, scrapestop $scrapestop, scale0 $scale0)"
((scale0 < judge && judge < jobfiles)) ||
  fail "replay-mix did not run judge-input then job-files after the final lines (scale0 $scale0, judge $judge, jobfiles $jobfiles)"
# The stub embedder's log goes into the step directory after its stop and before judge-input, which
# takes no -embed-query-delays from a run without --embed-query-delays.
in_order "embed-stop=$(rline2 stub-embed-smoke 'kill -TERM')" "embed-log=$(rline 'cp /work/logs/stub-embed-smoke.log /work/steps/smoke/stub-embed.log')" "judge-input=$judge"
! grep -q -- '-embed-query-delays' "$fake/judge-input-runs" || fail "judge-input took -embed-query-delays from a run without it: $(cat "$fake/judge-input-runs")"
! grep -q -- '-base-build' "$fake/judge-input-runs" || fail "judge-input took -base-build from a run that is no shape run on the base's build: $(cat "$fake/judge-input-runs")"
# pg-statements reads the meaning graphs' state at the window's start and end.
grep -qE '^pg-smoke /work/loadgen pg-statements -step /work/steps/smoke -pg-file [^ ]+ -meaning-graphs( |$)' "$fake/runner-starts" ||
  fail "replay-mix ran pg-statements without -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
# The run drives the mix with the copy's copy.json and its DSN by file, and the probe.
start=$(grep '^replay-mix-smoke ' "$fake/runner-starts") || fail "replay-mix started no loadgen run in the runner"
for want in "run -source mix" "-events 0 " "-requests 0 " "-mix /work/steps/smoke/mix-2026-11-30.json" \
  "-copy /work/copy/copy.json" "-mix-hour peak" "-rate-multiple 10" "-session-multiple 1" "-duration 2m" \
  "-probe both" "-pg-file /work/secrets/replay-mix-smoke."; do
  [[ $start == *"$want"* ]] || fail "replay-mix's run is missing '$want': $start"
done
grep -q 'loadtest-file' "$tmp/out" || fail "replay-mix did not write framed step files to the Job's log (loadtest-file lines)"
# Every run writes images.json (build commit -> image) and runs loadgen fleet-peers for fleet.json,
# shipped with job-files; a run without --fleet does it for its one build.
jq -e --arg c "$commit_ok" 'has($c)' "$run_dir/steps/smoke/images.json" >/dev/null ||
  fail "replay-mix did not write images.json mapping the build commit to its image: $(cat "$run_dir/steps/smoke/images.json" 2>/dev/null)"
grep -q '/work/loadgen fleet-peers' "$fake/kubectl.log" || fail "replay-mix did not run loadgen fleet-peers"
grep -q -- '-out /work/steps/smoke/fleet.json' "$fake/kubectl.log" || fail "fleet-peers did not write fleet.json"
grep -qE 'job-files .*fleet.json' "$fake/kubectl.log" || fail "job-files did not ship fleet.json"
# The per-process sampler scrapes Dispatch's API port, where it serves /metrics.
grep -q -- "-targets dispatch-pods.$ns.svc:8766 " "$fake/runner-starts" || fail "the per-process sampler does not scrape port 8766: $(grep scrape-processes "$fake/runner-starts")"
# A database outside the pod has its CPU read by the judge from Cloud Monitoring: no db-cpu.json.
[ ! -s "$fake/pod-cpu.log" ] || fail "replay-mix on a database outside the pod ran loadgen pod-cpu: $(cat "$fake/pod-cpu.log")"
# QS 3: --mix-hour accepts only 00-23; 24-29 are refused (loadgen refuses any hour above 23).
for badhour in 24 29; do
  run_cluster replay-mix --namespace "$ns" "badhour$badhour" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour "$badhour" --duration 1m
  { ((RC != 0)) && grep -qF "not day, peak or a UTC hour (00 to 23)" "$tmp/out"; } ||
    fail "replay-mix accepted --mix-hour $badhour (only 00-23 are hours): $(cat "$tmp/out")"
done
# The merges driver: a rate that is no number, views with no rate, and merges on a run with no
# GitHub fake (whose seeded heads they merge) are refused by name before anything is applied.
for bad in "--merges-per-day lots|--merges-per-day 'lots' is not a number above 0" \
  "--merge-views 20|--merge-views belongs to --merges-per-day" \
  "--merges-per-day 1450|--merges-per-day merges the open heads the GitHub fake's run seeded"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" merges --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: $(cat "$tmp/out")"
done
[ ! -d "$run_dir/steps/merges" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix exited $RC: $(cat "$tmp/out")"
pass "replay-mix: the Service, the log followers, the sampler on port 8766, pg-statements -meaning-graphs, run -source mix, the SIGTERM to pg-statements before the drain, the final lines, judge-input and job-files, in that order, driving the mix with the copy's DSN; no db-cpu.json for a database outside the pod; malformed or unseeded merges refused by name"
}

part_replay_mix_pod() {
# ---- replay-mix on the copy's Postgres pod writes the database's CPU ------------------------------

pod_up "$tmp/root-replay-mix-pod"
export FAKE_FAST_SLEEP='70 30'
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" podcpu --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix on the pod exited $RC: $(cat "$tmp/out")"
# loadgen pod-cpu read the run's cgroup samples over the step's window after the step's files
# came back, and db-cpu.json went into the runner's step directory before job-files shipped it.
grep -qxF "$run_dir/steps/podcpu $run_dir/cgroup.jsonl" "$fake/pod-cpu.log" ||
  fail "replay-mix did not run loadgen pod-cpu on the step and the run's cgroup samples: $(cat "$fake/pod-cpu.log" 2>/dev/null)"
[ -s "$fake/runner/work/steps/podcpu/db-cpu.json" ] || fail "replay-mix did not put db-cpu.json into the runner's step directory"
put=$(rline 'steps/podcpu/db-cpu.json'); jobfiles=$(rline 'job-files')
{ [ -n "$put" ] && [ -n "$jobfiles" ] && ((put < jobfiles)); } || fail "db-cpu.json did not reach the runner before job-files (put $put, job-files $jobfiles)"
grep -qE 'job-files .*db-cpu.json' "$fake/kubectl.log" || fail "job-files does not ship db-cpu.json"
# The replay's DSN on the pod has the pod's TLS mode.
start=$(grep '^replay-mix-podcpu ' "$fake/runner-starts") || fail "replay-mix on the pod started no loadgen run"
[[ $start == *"-pg-file /work/secrets/replay-mix-podcpu."* ]] || fail "the replay on the pod reads no -pg-file: $start"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on the pod exited $RC: $(cat "$tmp/out")"
pass "replay-mix on the copy's Postgres pod writes db-cpu.json from the run's cgroup samples over the step's window and ships it with job-files"
}

part_replay_mix_fault_delay() {
replay_mix_setup "$tmp/root-replay-mix-fault-delay"
run_cluster replay-mix --namespace "$ns" fd --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fault-delay 'GET /api/v1/issues/{key}=250ms'
((RC == 0)) || fail "replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
se=$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_ROUTE_DELAY')
[ -n "$se" ] || fail "--fault-delay did not set the route-delay hook: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
grep -q 'DISPATCH_TEST_HOOKS=1' "$fake/kubectl.log" || fail "--fault-delay did not set DISPATCH_TEST_HOOKS=1"
! grep -q 'DISPATCH_TEST_PLANT_ITEM' "$fake/kubectl.log" || fail "--fault-delay set the plant hook too"
run_at=$(rline 'run -source mix')
((se < run_at)) || fail "--fault-delay set the hook after the run started (set env $se, run $run_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fault-delay: the route-delay hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no plant hook"
}

part_replay_mix_fault_plant() {
replay_mix_setup "$tmp/root-replay-mix-fault-plant"
run_cluster replay-mix --namespace "$ns" fp --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fault-plant 'GET /api/v1/issues/{key}/references=ACME-1'
((RC == 0)) || fail "replay-mix --fault-plant exited $RC: $(cat "$tmp/out")"
se=$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_PLANT_ITEM')
[ -n "$se" ] || fail "--fault-plant did not set the plant hook: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
grep -q 'DISPATCH_TEST_HOOKS=1' "$fake/kubectl.log" || fail "--fault-plant did not set DISPATCH_TEST_HOOKS=1"
! grep -q 'DISPATCH_TEST_ROUTE_DELAY' "$fake/kubectl.log" || fail "--fault-plant set the route-delay hook too"
run_at=$(rline 'run -source mix')
((se < run_at)) || fail "--fault-plant set the hook after the run started (set env $se, run $run_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-plant exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fault-plant: the plant hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no route-delay hook"
}

part_replay_mix_kill() {
replay_mix_setup "$tmp/root-replay-mix-kill"
run_cluster replay-mix --namespace "$ns" k --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill dispatch-pod
((RC == 0)) || fail "replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
kill=$(rline2 'delete pod dispatch-5d9c' 'grace-period=0')
[ -n "$kill" ] || fail "--kill dispatch-pod did not delete a Dispatch pod with --grace-period=0: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-k 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--kill-at: no run or pg-statements stop to place the kill between"
((run_at < kill && kill < pgstop)) || fail "--kill-at did not fire at its offset during the window (run $run_at, kill $kill, pgstop $pgstop)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix --kill-at --kill dispatch-pod: a Dispatch pod deleted with --grace-period=0 at its offset, during the window"
}

part_replay_mix_kill_outbox_holder() {
replay_mix_setup "$tmp/root-replay-mix-kill-outbox-holder"
# The fake answers /healthz outbox_publisher true for dispatch-5d9c, so the arm finds that pod as
# the outbox publisher's lease holder and deletes it.
FAKE_OUTBOX_HOLDER=dispatch-5d9c run_cluster replay-mix --namespace "$ns" oh --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill outbox-holder
((RC == 0)) || fail "replay-mix --kill outbox-holder exited $RC: $(cat "$tmp/out")"
hz=$(rline2 'exec dispatch-5d9c' /healthz)
[ -n "$hz" ] || fail "--kill outbox-holder did not read a Dispatch pod's /healthz to find the holder: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
kill=$(rline2 'delete pod dispatch-5d9c' 'grace-period=0')
[ -n "$kill" ] || fail "--kill outbox-holder did not delete the holder pod with --grace-period=0: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-oh 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--kill outbox-holder: no run or pg-statements stop to place the kill between"
((run_at < hz && hz < kill && kill < pgstop)) ||
  fail "--kill outbox-holder did not read /healthz then delete the holder at its offset during the window (run $run_at, healthz $hz, kill $kill, pgstop $pgstop)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill outbox-holder exited $RC: $(cat "$tmp/out")"
pass "replay-mix --kill outbox-holder: the outbox publisher's lease holder found by its /healthz outbox_publisher and its pod deleted --grace-period=0 at the offset, during the window"
}

part_replay_mix_rollout() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd
replay_mix_setup "$tmp/root-replay-mix-rollout"
run_cluster replay-mix --namespace "$ns" ro --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC == 0)) || fail "replay-mix --rollout-at exited $RC: $(cat "$tmp/out")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-ro 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--rollout-at: no run or pg-statements stop to place the roll between"
set_at=$(awk -v b="$run_at" 'NR > b && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
status_at=$(awk -v s="${set_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$set_at" ] && [ -n "$status_at" ] || fail "--rollout-at did not roll Dispatch in place (an apply, then its rollout's wait): $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
((set_at < pgstop)) || fail "--rollout-at did not fire at its offset during the window (run $run_at, roll $set_at, pgstop $pgstop)"
grep -qxF "          image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$(doc_of Deployment dispatch)" ||
  fail "--rollout-at's roll did not apply Dispatch with the new image"
[ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_roll" ] || fail "--rollout-at did not record the new Dispatch commit"
jq -e --arg c "$commit_roll" '.migrate_job == null and (.pods | length) >= 1 and all(.pods[]; has("pod") and has("deployment") and has("build") and has("started_at") and has("ready_at") and has("deleted_at"))' \
  "$run_dir/steps/ro/rollout.json" >/dev/null ||
  fail "--rollout-at wrote no rollout.json of the roll's pods: $(cat "$run_dir/steps/ro/rollout.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollout-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix --rollout-at: Dispatch rolled in place (its render applied with the new image, then its rollout waited for) at its offset, during the window, into rollout.json"
}

part_replay_mix_fleet() {
local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb dep img_a img_b probe_a probe_b job_a done_a scale_a
# Build A's image, which is the run's own (commit_ok), carries envoy-dispatch migrate and build B's
# does not, so B rendered with the run's values would take A's migrate step setting and readiness.
export FAKE_MIGRATE_IMAGE
FAKE_MIGRATE_IMAGE=$(image_digest_of "$sha_a")
replay_mix_setup "$tmp/root-replay-mix-fleet"
jq -e '.migrate_step == true' "$run_dir/state.json" >/dev/null || fail "the run's own build, build A's image, was not probed as one that carries migrate"
run_cluster replay-mix --namespace "$ns" fl --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --drain-at 30s --drain "$sha_a"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
# The single Dispatch deployment scaled to 0, then two build Deployments, one per build.
grep -q 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" || fail "--fleet did not scale the single Dispatch deployment to 0"
for dep in "$dep_a" "$dep_b"; do
  grep -q "name: $dep\$" "$fake/applied.yaml" || fail "--fleet did not apply the build Deployment $dep"
done
# The builds carry a distinct build label and the shared role=dispatch label the one dispatch
# Service and the sampler's dispatch-pods Service select, so that one Service reaches both.
[ "$(grep -c 'dispatch-loadtest/build: "dispatch-' "$fake/applied.yaml")" -ge 2 ] || fail "--fleet's builds carry no distinct build label"
grep -q 'dispatch-loadtest/role: dispatch' "$fake/applied.yaml" || fail "--fleet's build pods do not carry the shared role=dispatch label the one Service selects"
grep -q "scale deployment $dep_a --replicas 1" "$fake/kubectl.log" || fail "--fleet did not scale $dep_a to 1"
grep -q "scale deployment $dep_b --replicas 2" "$fake/kubectl.log" || fail "--fleet did not scale $dep_b to 2"
# --drain-at scales the build of --drain's sha to 0 at its offset, during the window.
run_at=$(rline 'run -source mix'); drain=$(rline "scale deployment $dep_a --replicas 0"); pgstop=$(rline2 pg-fl 'kill -TERM')
[ -n "$run_at" ] && [ -n "$drain" ] && [ -n "$pgstop" ] || fail "--fleet drain: no run, drain or pg-statements stop to order"
((run_at < drain && drain < pgstop)) || fail "--fleet --drain-at did not scale the build to 0 at its offset during the window (run $run_at, drain $drain, pgstop $pgstop)"
# QS 7: a fleet build's pods carry role=dispatch and build=<name>, not role=<name>; scale_to 0 must
# wait on the build label, or the drain and the final stop return before the build's pods are gone.
for dep in "$dep_a" "$dep_b"; do
  grep -qF "dispatch-loadtest/run=$run,dispatch-loadtest/build=$dep -o name" "$fake/kubectl.log" ||
    fail "scale_to 0 of the fleet build $dep did not wait on its build label for its pods to go: $(grep -F "$dep -o name" "$fake/kubectl.log" || echo 'no pod get names it')"
  ! grep -qF "dispatch-loadtest/role=$dep -o name" "$fake/kubectl.log" ||
    fail "scale_to 0 of the fleet build $dep waited on role=$dep, which no fleet build pod carries"
done
# images.json maps both build commits to their images; loadgen fleet-peers writes fleet.json.
jq -e --arg a "$sha_a" --arg b "$sha_b" 'has($a) and has($b)' "$run_dir/steps/fl/images.json" >/dev/null ||
  fail "images.json does not map both fleet builds: $(cat "$run_dir/steps/fl/images.json" 2>/dev/null)"
grep -q '/work/loadgen fleet-peers' "$fake/kubectl.log" || fail "--fleet run did not run loadgen fleet-peers"
grep -q -- '-out /work/steps/fl/fleet.json' "$fake/kubectl.log" || fail "fleet-peers did not write fleet.json"
grep -qE 'job-files .*fleet.json' "$fake/kubectl.log" || fail "job-files did not ship fleet.json"
# Each build is started as every build of the copy is: the probe of its own image; for A, which carries
# migrate, its migrate Job of A's image, complete before A is scaled, then A rendered with
# DISPATCH_MIGRATE_STEP=on and readiness on /readyz and waited for there; for B, which does not, no
# migrate Job, and B rendered without the step's setting and ready on /healthz.
img_a=$(jq -r --arg c "$sha_a" '.[$c]' "$run_dir/steps/fl/images.json") img_b=$(jq -r --arg c "$sha_b" '.[$c]' "$run_dir/steps/fl/images.json")
[[ $img_a == *"@sha256:$FAKE_MIGRATE_IMAGE" && $img_b != *"$FAKE_MIGRATE_IMAGE"* ]] ||
  fail "the fake does not give build A ($img_a) the image that carries migrate and build B ($img_b) one that does not"
probe_a=$(jobs_created migrate-probe "$base" | awk -v i="$img_a" '$2 == i { print $1; exit }')
probe_b=$(jobs_created migrate-probe "$base" | awk -v i="$img_b" '$2 == i { print $1; exit }')
job_a=$(jobs_created "migrate-$dep_a" "$base" | awk -v i="$img_a" '$2 == i { print $1; exit }')
done_a=$(job_event poll "migrate-$dep_a" "$base" Complete)
scale_a=$(rline "scale deployment $dep_a --replicas 1")
{ [ -n "$probe_a" ] && [ -n "$job_a" ] && [ -n "$done_a" ] && [ -n "$scale_a" ] && ((probe_a < job_a && job_a < done_a && done_a < scale_a)); } ||
  fail "--fleet did not probe build $dep_a's image, then run the migrate Job of that image and see it complete, before it scaled the build (probe $probe_a, Job $job_a, complete $done_a, scale $scale_a)"
dep=$(doc_of Deployment "$dep_a")
{ grep -qxF "          image: $img_a" <<<"$dep" && grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "build $dep_a, whose image carries migrate, is not rendered with its image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
grep -qF "deployment $dep_a: 1 pod(s) ready on /readyz" "$tmp/out" || fail "--fleet did not wait for build $dep_a on /readyz: $(cat "$tmp/out")"
[ -n "$probe_b" ] || fail "--fleet did not probe build $dep_b's image $img_b"
[ -z "$(jobs_created "migrate-$dep_b" 0)" ] || fail "--fleet ran a migrate Job for build $dep_b, whose image carries no migrate"
dep=$(doc_of Deployment "$dep_b")
{ grep -qxF "          image: $img_b" <<<"$dep" && ! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep"; } ||
  fail "build $dep_b, whose image carries no migrate, is not rendered with its image, without DISPATCH_MIGRATE_STEP and ready on /healthz: $dep"
# With --stub-embed-latency beside --fleet, the stub embedder's roll of the run's own Deployment
# comes before the fleet scales it to 0, and nothing brings it back while the builds serve; the
# builds render with the stub embedder.
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" fl-bg --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:2"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
roll_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch --/ { print NR; exit }' "$fake/kubectl.log")
down_at=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$roll_at" ] && [ -n "$down_at" ] && ((roll_at < down_at)); } ||
  fail "the stub embedder's roll of dispatch did not come before the fleet scaled it to 0 (roll $roll_at, scale to 0 $down_at)"
! awk -v d="$down_at" -v r="$(rline 'run -source mix')" 'NR > d && NR < r && /rollout status deployment\/dispatch --|scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "something started the run's own dispatch again beside the fleet before the window"
grep -q 'name: DISPATCH_EMBEDDER' <<<"$(doc_of Deployment "$dep_a")" || fail "the fleet build $dep_a does not render with the stub embedder"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fleet: two build Deployments behind the one dispatch Service, each at its replicas, --drain-at scaling one build to 0 at its offset, images.json and loadgen fleet-peers for fleet.json; each build probed, the one that carries migrate started only after its migrate Job completed, with DISPATCH_MIGRATE_STEP=on and waited for on /readyz, the one that does not with neither, ready on /healthz; with the stub embedder every replay-mix starts, the run's own dispatch stays at 0 and the builds embed through the stub"
}

part_replay_mix_rollback_after_ddl() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_step=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
local image jobfiles probe job done_ apply scale ready dep
# An older build without migrate: once the run's own files are shipped, the probe of its image, no
# migrate Job, then Dispatch rendered with its image, without DISPATCH_MIGRATE_STEP and ready on
# /healthz, scaled to 1 and read on /healthz.
replay_mix_setup "$tmp/root-replay-mix-rollback-after-ddl"
run_cluster replay-mix --namespace "$ns" rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC == 0)) || fail "replay-mix --rollback-after-ddl exited $RC: $(cat "$tmp/out")"
image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_roll")
jobfiles=$(rline 'job-files')
probe=$(jobs_created migrate-probe "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
apply=$(awk -v p="${probe:-0}" 'NR > p && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
scale=$(awk -v a="${apply:-0}" 'NR > a && /scale deployment dispatch --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
ready=$(awk -v s="${scale:-0}" 'NR > s && /8766\/healthz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$jobfiles" ] && [ -n "$probe" ] && [ -n "$apply" ] && [ -n "$scale" ] && [ -n "$ready" ] &&
  ((jobfiles < probe && probe < apply && apply < scale && scale < ready)); } ||
  fail "--rollback-after-ddl did not, once the run's own files were shipped, probe the older build's image $image, then render Dispatch, scale it to 1 and read its /healthz (job-files $jobfiles, probe $probe, render $apply, scale $scale, /healthz $ready)"
[ -z "$(jobs_created migrate-dispatch "$base")" ] || fail "--rollback-after-ddl ran a migrate Job for an older build whose image carries no migrate"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $image" <<<"$dep" && ! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep"; } ||
  fail "--rollback-after-ddl did not render Dispatch with the older build's image, without DISPATCH_MIGRATE_STEP and ready on /healthz: $dep"
jq -e --arg c "$commit_roll" --arg i "$image" '.dispatch_commit == $c and .images.dispatch == $i and .migrate_step == false' "$run_dir/state.json" >/dev/null ||
  fail "--rollback-after-ddl did not record the older build and its probe's answer: $(jq -c '{dispatch_commit, images: .images.dispatch, migrate_step}' "$run_dir/state.json")"
grep -qF "the server of $commit_roll serves the head-migrated copy (/healthz " "$tmp/out" ||
  fail "--rollback-after-ddl did not report that the older server serves, with its /healthz answer: $(cat "$tmp/out")"

# An older build that carries migrate: its probe, then its migrate Job of its image, complete before
# Dispatch is rendered with its image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz, scaled to 1
# and waited for on /readyz.
base=$(wc -l <"$fake/kubectl.log")
image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_step")
FAKE_MIGRATE_IMAGE=$(image_digest_of "$commit_step") run_cluster replay-mix --namespace "$ns" rb-step --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_step"
((RC == 0)) || fail "replay-mix --rollback-after-ddl of a build that carries migrate exited $RC: $(cat "$tmp/out")"
jobfiles=$(rline 'job-files')
probe=$(jobs_created migrate-probe "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
job=$(jobs_created migrate-dispatch "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
done_=$(job_event poll migrate-dispatch "${job:-0}" Complete)
apply=$(awk -v d="${done_:-0}" 'NR > d && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
scale=$(awk -v a="${apply:-0}" 'NR > a && /scale deployment dispatch --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
ready=$(awk -v s="${scale:-0}" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$jobfiles" ] && [ -n "$probe" ] && [ -n "$job" ] && [ -n "$done_" ] && [ -n "$apply" ] && [ -n "$scale" ] && [ -n "$ready" ] &&
  ((jobfiles < probe && probe < job && job < done_ && done_ < apply && apply < scale && scale < ready)); } ||
  fail "--rollback-after-ddl did not, once the run's own files were shipped, probe the older build's image $image, run its migrate Job of that image and see it complete, and only then render Dispatch, scale it to 1 and wait on /readyz (job-files $jobfiles, probe $probe, Job $job, complete $done_, render $apply, scale $scale, /readyz $ready)"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $image" <<<"$dep" && grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "--rollback-after-ddl did not render Dispatch with the older build's image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
jq -e --arg c "$commit_step" '.dispatch_commit == $c and .migrate_step == true' "$run_dir/state.json" >/dev/null ||
  fail "--rollback-after-ddl did not record the older build that carries migrate: $(jq -c '{dispatch_commit, migrate_step}' "$run_dir/state.json")"
grep -qF "the server of $commit_step serves the head-migrated copy (/readyz " "$tmp/out" ||
  fail "--rollback-after-ddl did not report that the older server serves, with its /readyz answer: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollback-after-ddl exited $RC: $(cat "$tmp/out")"
pass "replay-mix --rollback-after-ddl <sha>: once the run's own files are shipped, the older build's image is probed; one without migrate is rendered without the step's setting, scaled to 1 and read on /healthz, and one that carries it runs its migrate Job first and is rendered with DISPATCH_MIGRATE_STEP=on, scaled to 1 and waited for on /readyz; whether it serves is reported with that answer"
}

part_replay_mix_creds() {
replay_mix_setup "$tmp/root-replay-mix-creds"
run_cluster replay-mix --namespace "$ns" creds --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix (creds) exited $RC: $(cat "$tmp/out")"
# No part of the clone's Secret password is on any recorded command line or in the Job's log.
for f in kubectl.log kubectl-calls.log runner-starts; do
  ! grep -qF -- "$cloudsql_pw" "$fake/$f" 2>/dev/null || fail "the clone's Secret password is in $f"
done
! grep -qF -- "$cloudsql_pw" "$tmp/out" || fail "the clone's Secret password reached the Job's log"
# The run reads the copy's DSN by file (its own secret dir), never a -pg with a value on the line.
start=$(grep '^replay-mix-creds ' "$fake/runner-starts") || fail "the creds run started no loadgen run"
[[ $start == *"-pg-file /work/secrets/replay-mix-creds."* ]] || fail "the run does not read the DSN by -pg-file in its own secret dir: $start"
! grep -qE -- ' -pg ([^-]|$)' <<<"$start" || fail "the run passed -pg with a value on its command line: $start"
# The DSN and the two API tokens were composed/written in the runner (credential_reader recorded them).
esc_pw=${cloudsql_pw//\'/\\\'}
grep -qxF -- "replay-mix-creds pg-url 600 700 host='10.9.9.9' port='5432' user='copyuser' password='$esc_pw' dbname=dispatch sslmode=require" "$fake/runner-credentials" ||
  fail "the composed pg-url is not the clone's keyword/value DSN with the escaped single quote: $(grep 'replay-mix-creds pg-url' "$fake/runner-credentials")"
grep -q 'replay-mix-creds dispatch-token ' "$fake/runner-credentials" || fail "the run's Dispatch token was not written in the runner"
grep -q 'replay-mix-creds listener-token ' "$fake/runner-credentials" || fail "the run's listener token was not written in the runner"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix (creds) exited $RC: $(cat "$tmp/out")"
pass "replay-mix leaves no credential in the log: the clone's Secret password is on no command line, in no runner-start and in no Job log line (runner-credentials holds it by design), the run reads the DSN and tokens by file from its own runner secret dir, and the composed pg-url is the clone's keyword/value DSN with the single quote escaped"
}

part_run_job() {
# ---- run-job: the run's Job manifest (a v1 List), printed, never applied --------------------------

reset_fake
local image envimg
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
run_cluster run-job --name lt-20261203t010101-ab12 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- up --database cloudsql --dispatch-image "$envimg" --db-login-secret scratch1
((RC == 0)) || fail "run-job exited $RC: $(cat "$tmp/out")"
# It makes no kubectl call (it prints, never applies).
[ ! -s "$fake/kubectl.log" ] || fail "run-job made a kubectl call: $(cat "$fake/kubectl.log")"
# The output is a v1 List a parser reads; with no --mix/--reuse-copy file in the args it carries the
# Job alone (no ConfigMap).
yq() { PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$1"; }
local doc job; doc=$(yq "$tmp/out") || fail "run-job did not print valid YAML: $(cat "$tmp/out")"
jq -e '.apiVersion == "v1" and .kind == "List"' <<<"$doc" >/dev/null || fail "run-job did not print a v1 List: $doc"
[ "$(jq '.items | length' <<<"$doc")" = 1 ] || fail "run-job with no file args carried more than the Job: $(jq -c '[.items[].kind]' <<<"$doc")"
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
[ -n "$job" ] || fail "run-job's List names no Job: $doc"
jq -e '.apiVersion == "batch/v1"' <<<"$job" >/dev/null || fail "run-job's Job is not batch/v1: $job"
jq -e '.metadata.name == "lt-20261203t010101-ab12" and .metadata.namespace == "dispatch-scratch"' <<<"$job" >/dev/null ||
  fail "run-job's metadata is wrong: $(jq -c .metadata <<<"$job")"
jq -e '.spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 14400' <<<"$job" >/dev/null ||
  fail "run-job's backoffLimit/activeDeadlineSeconds is wrong: $(jq -c .spec <<<"$job")"
jq -e '.spec.template.spec.serviceAccountName == "dispatch-scratch-runner"
  and .spec.template.spec.automountServiceAccountToken == true
  and .spec.template.spec.restartPolicy == "Never"' <<<"$job" >/dev/null ||
  fail "run-job's pod spec does not name the ServiceAccount with its token mounted and restartPolicy Never: $(jq -c .spec.template.spec <<<"$job")"
jq -e '.spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"' <<<"$job" >/dev/null ||
  fail "run-job's pod is one the cluster autoscaler may evict to scale a node down, which ends the run: $(jq -c .spec.template.metadata <<<"$job")"
jq -e --arg i "$image" --arg e "$envimg" '.spec.template.spec.containers[0].image == $i
  and .spec.template.spec.containers[0].command == ["/usr/local/bin/cluster.sh"]
  and .spec.template.spec.containers[0].args == ["up","--database","cloudsql","--dispatch-image",$e,"--db-login-secret","scratch1"]' <<<"$job" >/dev/null ||
  fail "run-job's container does not run cluster.sh with the args after -- (including the --dispatch-image by digest): $(jq -c '.spec.template.spec.containers[0]' <<<"$job")"
jq -e '[.spec.template.spec.containers[0].env[] | select(.name == "LOADTEST_CLUSTER_IN_CLUSTER")][0].value == "1"' <<<"$job" >/dev/null ||
  fail "run-job's container does not set LOADTEST_CLUSTER_IN_CLUSTER=1 (in-cluster mode): $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
# POD_UID comes from the downward API (metadata.uid) and LEGION_ISSUE from the printing shell: up's
# lock needs both.
jq -e '[.spec.template.spec.containers[0].env[] | select(.name == "POD_UID")][0].valueFrom.fieldRef.fieldPath == "metadata.uid"' <<<"$job" >/dev/null ||
  fail "run-job's container does not take POD_UID from the downward API metadata.uid: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e --arg i "$LEGION_ISSUE" '[.spec.template.spec.containers[0].env[] | select(.name == "LEGION_ISSUE")][0].value == $i' <<<"$job" >/dev/null ||
  fail "run-job's container does not carry LEGION_ISSUE from the printing shell: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e '.spec.template.spec.containers[0].resources.requests.cpu and .spec.template.spec.containers[0].resources.limits.memory' <<<"$job" >/dev/null ||
  fail "run-job's container names no resources"
# It is the one manifest that names a ServiceAccount, and holds no secret value.
[ "$(jq '[.. | objects | select(has("serviceAccountName"))] | length' <<<"$doc")" = 1 ] ||
  fail "run-job's manifest names a ServiceAccount more than once"
# No secret value: no secretKeyRef block, no inline credential. (automountServiceAccountToken is a
# field name, not a value; the token the Job mounts is the ServiceAccount's, injected by the kubelet.)
! grep -qiE 'secretKeyRef|BEGIN [A-Z ]*PRIVATE KEY|password:' "$tmp/out" || fail "run-job's YAML holds a secret value: $(cat "$tmp/out")"
# Each item is a kind the runner creates: a batch/v1 Job or a v1 ConfigMap. kubectl's client dry run
# maps each kind through an API server's discovery, and the test has no server to ask.
run_job_kinds() {
  jq -e '[.items[] | "\(.apiVersion) \(.kind)"] | all(. == "batch/v1 Job" or . == "v1 ConfigMap")' <<<"$1" >/dev/null ||
    fail "run-job's List holds an item that is no batch/v1 Job or v1 ConfigMap: $(jq -c '[.items[] | [.apiVersion, .kind]]' <<<"$1")"
}
run_job_kinds "$doc"
# A local --mix/--reuse-copy file is carried in a ConfigMap, mounted read-only, with the command line
# rewritten to the mounted path. The mix is the size of a real day's (about 800 KB), well over the
# 128 KiB one argument may hold, so a render that passes the file in an argument fails here.
local mixfile=$tmp/run-job-mix.json
{
  printf '{"schema": 1, "mix": "'
  head -c 900000 /dev/zero | tr '\0' x
  printf '"}\n'
} >"$mixfile"
run_cluster run-job --name lt-20261203t010101-cd34 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- tenfold --mix "$mixfile" --dump-bucket example-dump-bucket --dump-prefix dumps/2026-12-19T03:00:00Z/
((RC == 0)) || fail "run-job -- tenfold --mix exited $RC: $(cat "$tmp/out")"
doc=$(yq "$tmp/out") || fail "run-job -- tenfold --mix did not print valid YAML: $(cat "$tmp/out")"
local cm; cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
[ -n "$cm" ] || fail "run-job -- tenfold --mix printed no ConfigMap: $(jq -c '[.items[].kind]' <<<"$doc")"
[ "$(jq -r '.data.mix' <<<"$cm")" = "$(cat "$mixfile")" ] ||
  fail "the ConfigMap does not carry the mix file's bytes: its mix holds $(jq -r '.data.mix // "" | length' <<<"$cm") characters, the file $(wc -c <"$mixfile") bytes"
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
jq -e --arg cm "$(jq -r .metadata.name <<<"$cm")" '.spec.template.spec.volumes[0].configMap.name == $cm
  and .spec.template.spec.containers[0].volumeMounts[0].readOnly == true' <<<"$job" >/dev/null ||
  fail "the Job does not mount the ConfigMap read-only: $(jq -c '.spec.template.spec | {volumes, volumeMounts: .containers[0].volumeMounts}' <<<"$job")"
local mountdir; mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
jq -e --arg p "$mountdir/mix" '.spec.template.spec.containers[0].args | index("--mix") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  fail "the Job's --mix arg is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
! grep -qF -- "$mixfile" "$tmp/out" || fail "run-job left the local mix path in the manifest: $(grep -F -- "$mixfile" "$tmp/out")"
run_job_kinds "$doc"
# The stand-ins' samples ride in the same ConfigMap, each under its flag's name, the args rewritten.
local chatfile=$tmp/run-job-chat-sample.json gwfile=$tmp/run-job-gateway-sample.json mwfile=$tmp/run-job-merge-window-sample.json flag file
echo '{"day": "2026-12-01", "source": "a test", "lines": ["chat"]}' >"$chatfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": ["gateway"]}' >"$gwfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": [{"message": "mw"}]}' >"$mwfile"
run_cluster run-job --name lt-20261203t010101-ef56 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 \
  -- tenfold --mix "$mixfile" --chat-sample "$chatfile" --gateway-sample "$gwfile" --merge-window-sample "$mwfile" --github-fake sample --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job -- tenfold --chat-sample --gateway-sample --merge-window-sample exited $RC: $(cat "$tmp/out")"
doc=$(yq "$tmp/out") || fail "run-job with the samples did not print valid YAML: $(cat "$tmp/out")"
cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
for flag in chat-sample gateway-sample merge-window-sample; do
  case $flag in
    chat-sample) file=$chatfile ;;
    gateway-sample) file=$gwfile ;;
    *) file=$mwfile ;;
  esac
  [ "$(jq -r --arg k "$flag" '.data[$k]' <<<"$cm")" = "$(cat "$file")" ] || fail "the Job's ConfigMap does not carry --$flag's bytes: $(jq -c .data <<<"$cm" | cut -c1-300)"
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag" '.spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
    fail "the Job's --$flag arg is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
done
# A file over the ConfigMap's 1 MiB limit is refused, naming the limit.
local bigmix=$tmp/run-job-bigmix.json
head -c 1048577 /dev/zero | tr '\0' x >"$bigmix"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$bigmix" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job accepted a --mix file over the ConfigMap's 1 MiB limit"
grep -qF '1 MiB' "$tmp/out" || fail "run-job's refusal of an over-limit file does not name the limit: $(cat "$tmp/out")"
# It refuses a missing --, a bad image and a missing deadline.
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 up
((RC != 0)) || fail "run-job accepted args with no -- separator"
grep -qF -- '--' "$tmp/out" || fail "run-job's refusal of a missing -- does not name it: $(cat "$tmp/out")"
run_cluster run-job --name x --namespace dispatch-scratch --image not-a-digest --active-deadline-seconds 10 -- up
((RC != 0)) || fail "run-job accepted an --image that is not a digest"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" -- up
((RC != 0)) || fail "run-job accepted a missing --active-deadline-seconds"
# run-job itself makes no kubectl call; a status call gives part_end_check one to check carries -n.
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status in the run-job part exited $RC: $(cat "$tmp/out")"
pass "run-job prints a v1 List in --namespace carrying a batch/v1 Job that runs cluster.sh <args...> in in-cluster mode, with serviceAccountName dispatch-scratch-runner (the one ServiceAccount) and its token mounted, backoffLimit 0, restartPolicy Never, the operator's activeDeadlineSeconds, POD_UID from the downward API, LEGION_ISSUE from the printing shell, the --image and resources for cluster.sh alone, and no secret value; it carries each local --mix, --reuse-copy, --chat-sample, --gateway-sample and --merge-window-sample file in a ConfigMap mounted read-only with the command line rewritten to the mounted path, refuses a file over 1 MiB, holds no kind but a batch/v1 Job and a v1 ConfigMap, makes no kubectl call and refuses a missing --, a bad image and a missing deadline"
}

part_incluster_up() {
# ---- up in in-cluster mode: no kubeconfig, no gh, no go, no git ------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-incluster-up
# The image's baked static loadgen, built here with the fake go so it answers oidc-mint; up in
# in-cluster mode installs it in place of a go build. Built before reset so its go call does not
# count against the "no go build" assertions below.
local incluster_loadgen=$tmp/incluster-loadgen
go build -o "$incluster_loadgen" ./loadtest
chmod +x "$incluster_loadgen"
# The image's baked static fixturebuckets, which in-cluster up installs in place of a go build.
local incluster_fixturebuckets=$tmp/incluster-fixturebuckets
go build -o "$incluster_fixturebuckets" ./internal/testnats/cmd/fixturebuckets
reset_fake
local envimg; envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
local listenerimg; listenerimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'c%.0s' {1..64})
rm -f "$fake/gh.log"
: >"$fake/go.log"
: >"$fake/curl.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image "$listenerimg" "${cloudsql_args[@]}"
((RC == 0)) || fail "up in in-cluster mode exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# It read no GitHub (no production file, no image walk), built no checker and ran no git archive.
[ ! -s "$fake/gh.log" ] || fail "up in in-cluster mode called gh: $(cat "$fake/gh.log")"
[ ! -s "$fake/git.log" ] || fail "up in in-cluster mode called git: $(cat "$fake/git.log")"
[ ! -s "$fake/go-dispatch.log" ] || fail "up in in-cluster mode built the stored-order checker: $(cat "$fake/go-dispatch.log")"
# The namespace's egress reaches no registry: every image, the listener, the pinned socat and runner
# images and nats.yaml's three, goes in by its own digest, unread.
! grep -q '/manifests/' "$fake/curl.log" || fail "up in in-cluster mode read a registry: $(grep -m1 '/manifests/' "$fake/curl.log")"
[ "$(jq -r .images.listener "$run_dir/state.json")" = "$listenerimg" ] || fail "state.json does not record the --listener-image by its digest: $(jq -r .images.listener "$run_dir/state.json")"
# No kubectl call passes a kubeconfig or a --context: it runs on the pod's ServiceAccount token.
! grep -qE -- '--kubeconfig|--context' "$fake/kubectl.log" || fail "up in in-cluster mode passed a kubeconfig or --context: $(grep -nE -- '--kubeconfig|--context' "$fake/kubectl.log" | head -n1)"
# state.json records in-cluster and the head's image by digest; it stages no envoy-dispatch checker.
jq -e '.in_cluster == true' "$run_dir/state.json" >/dev/null || fail "state.json does not record in_cluster true: $(jq -c '{in_cluster, production_repo}' "$run_dir/state.json")"
[ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$envimg" ] || fail "state.json does not record the --dispatch-image by digest: $(jq -r .images.dispatch "$run_dir/state.json")"
jq -e '.stored_order == null' "$run_dir/state.json" >/dev/null || fail "in-cluster up recorded a stored_order checker: $(jq -c .stored_order "$run_dir/state.json")"
[ ! -e "$run_dir/envoy-dispatch" ] || fail "in-cluster up staged a stored-order checker binary"
! grep -q -- "cp $run_dir/envoy-dispatch " "$fake/kubectl.log" || fail "in-cluster up copied a stored-order checker into the runner"
# The run's loadgen is the baked one, and the target guard still ran in the runner before any scale.
cmp -s "$incluster_loadgen" "$run_dir/loadgen" || fail "the run's loadgen is not the baked in-cluster loadgen"
cmp -s "$incluster_fixturebuckets" "$run_dir/fixturebuckets" || fail "the run's fixturebuckets is not the baked in-cluster one"
! grep -q 'fixturebuckets' "$fake/go.log" 2>/dev/null || fail "up in in-cluster mode built fixturebuckets: $(cat "$fake/go.log")"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "in-cluster up ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "in-cluster up scaled Dispatch above 0"
# In-cluster, the Job's log is the run's one record: a stop that names a log of the run prints that
# log's last lines, and outside the mode it names the log alone.
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1; see $run_dir/logs/seed.log" "$tmp/out" &&
  grep -qF "the last 40 lines of $run_dir/logs/seed.log:" "$tmp/out"; } ||
  fail "in-cluster seed's stop did not print the last lines of the seed's log (exit $RC): $(cat "$tmp/out")"
FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1" "$tmp/out" && ! grep -qF 'the last 40 lines of' "$tmp/out"; } ||
  fail "seed's stop outside in-cluster mode printed a log's lines or did not stop (exit $RC): $(cat "$tmp/out")"
# --dispatch-image is refused outside in-cluster mode, and in-cluster up refuses --stored-order-source.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-image "$envimg" "${cloudsql_args[@]}"
((RC != 0)) || fail "up accepted --dispatch-image outside in-cluster mode"
grep -qF 'in-cluster mode' "$tmp/out" || fail "up's refusal of --dispatch-image outside in-cluster mode does not say so: $(cat "$tmp/out")"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image "$listenerimg" --stored-order-source "$commit_ok" "${cloudsql_args[@]}"
((RC != 0)) || fail "in-cluster up accepted --stored-order-source"
# An image with no digest has nothing in-cluster mode can read it from, so up refuses it by name.
: >"$fake/curl.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image ghcr.io/cybermonklabs/legion/envoy:listener "${cloudsql_args[@]}"
((RC != 0)) || fail "in-cluster up accepted a --listener-image with no digest"
grep -qF "image 'ghcr.io/cybermonklabs/legion/envoy:listener' names no digest" "$tmp/out" || fail "in-cluster up's refusal of a listener image with no digest does not name it: $(cat "$tmp/out")"
! grep -q '/manifests/' "$fake/curl.log" || fail "in-cluster up read a registry for a listener image with no digest: $(grep -m1 '/manifests/' "$fake/curl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the in-cluster run exited $RC: $(cat "$tmp/out")"
pass "up in in-cluster mode runs on the pod's ServiceAccount token (no kubeconfig, no --context), reads no gh, reads no registry (every image by its own digest, the --listener-image's recorded as given), builds no checker and runs no git, takes the head's image by digest as --dispatch-image and requires --listener-image, uses the baked loadgen and fixturebuckets, records in_cluster true, stages no stored-order checker, still runs the target guard before any scale, prints the last lines of each log of the run a stop names, which outside the mode it names alone, and refuses --dispatch-image outside the mode, --stored-order-source inside it, and inside it an image with no digest, by name and with no registry read"
}

# reuse_up ROOT: a --database cloudsql run up, Dispatch at 0, and a finished copy.json file. Sets
# run, run_dir and reuse_file.
reuse_up() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
  ((RC == 0)) || fail "reuse setup: up --database cloudsql exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  reuse_file=$tmp/reuse-copy.json
  jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
  # up ran its own target guard; drop it so a refused reuse is seen to run none.
  rm -f "$fake/guard-runs"
}

part_reuse() {
# ---- start --reuse-copy: starts Dispatch only on its own finished copy -----------------------------

reuse_up "$tmp/root-reuse"
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
((RC == 0)) || fail "start --reuse-copy exited $RC: $(cat "$tmp/out")"
# It guarded the target, checked the copy-id was complete, and only then scaled Dispatch up.
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "start --reuse-copy ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
grep -q -- '-copy-id copy-20261201T040000Z-m10' "$fake/reuse-checks" || fail "start --reuse-copy did not check the file's copy-id for completeness: $(cat "$fake/reuse-checks" 2>/dev/null)"
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "start --reuse-copy did not scale the copy's Dispatch to 1"
guard_at=$(grep -n 'copy -check-target' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$guard_at" ] && [ -n "$check_at" ] && [ -n "$scale_at" ] && ((guard_at < check_at && check_at < scale_at)) ||
  fail "start --reuse-copy's order is not guard, completeness check, scale (lines $guard_at, $check_at, $scale_at)"
# Once Dispatch served, it ran loadgen seed-finish on the copy as the runner job reuse-seed-finish
# and waited for its exit status, and only after that said the copy is ready: a copy whose first run
# stopped before seed-finish owes the search items fill, until which Dispatch refuses every search.
grep -q '^reuse-seed-finish sh -c' "$fake/runner-starts" || fail "start --reuse-copy started no runner job reuse-seed-finish: $(grep -oE '^[a-z-]+ sh -c' "$fake/runner-starts")"
grep -qE '/work/loadgen seed-finish -pg-file ' "$fake/runner-starts" ||
  fail "start --reuse-copy's reuse-seed-finish is not loadgen seed-finish -pg-file: $(grep -- /work/loadgen "$fake/runner-starts")"
healthz_at=$(grep -n 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
finish_at=$(grep -n 'sh reuse-seed-finish sh -c' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
waited_at=$(grep -n 'cat /work/logs/reuse-seed-finish.rc' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$healthz_at" ] && [ -n "$finish_at" ] && [ -n "$waited_at" ] && ((scale_at < healthz_at && healthz_at < finish_at && finish_at < waited_at)) ||
  fail "start --reuse-copy's order is not scale, /healthz, seed-finish's start, its wait (lines $scale_at, $healthz_at, $finish_at, $waited_at)"
finish_note_at=$(grep -n 'start --reuse-copy: finishing the seed on copy' "$tmp/out" | head -n1 | cut -d: -f1)
ready_note_at=$(grep -n "start --reuse-copy: the copy's Dispatch is up on copy" "$tmp/out" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$finish_note_at" ] && [ -n "$ready_note_at" ] && ((finish_note_at < ready_note_at)) ||
  fail "start --reuse-copy said the copy is ready (line $ready_note_at of its output) before it finished the seed (line $finish_note_at): $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after start --reuse-copy exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy guards the target, checks the copy.json's copy-id is a complete copy on the run's database, and only then scales Dispatch up; once Dispatch serves it runs loadgen seed-finish and waits for it before it says the copy is ready"
}

part_reuse_foreign() {
# ---- start --reuse-copy refuses a foreign or unfinished copy, with no scale ------------------------

reuse_up "$tmp/root-reuse-foreign"
FAKE_REUSE=foreign run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
((RC == 1)) || fail "start --reuse-copy of a foreign copy exited $RC, not 1: $(cat "$tmp/out")"
[ -s "$fake/reuse-checks" ] || fail "start --reuse-copy ran no completeness check"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "start --reuse-copy scaled Dispatch above 0 on a foreign copy: $(grep 'scale deployment dispatch' "$fake/kubectl.log")"
grep -qiF 'not a complete copy' "$tmp/out" || fail "start --reuse-copy's refusal does not say the copy is not complete: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused start exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy refuses a foreign or unfinished copy: it exits 1 and scales no Dispatch above 0"
}

part_tenfold() {
# ---- tenfold: up, restore, copy, replay-mix, down, in one Job, no judge -----------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold
export FAKE_FAST_SLEEP='70 30'
export "${pod_dsn_env[@]}"
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf "${embed_args[@]}")
# The pod's run restores the dump, so it needs the dump's bucket and prefix and takes no reuse or
# --recovery-point; an outside database restored from the dump takes no --recovery-point either;
# merges need the GitHub fake. Each is refused by name before anything is created.
for bad in "--private-projects ACME,BETA|--dump-bucket <bucket> is required" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --recovery-point $copy_recovery|--recovery-point is for a source no restore loaded" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --reuse-copy $replay_mix_file|--reuse-copy reuses a finished copy on a database outside the pod" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --merges-per-day 1450|--merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake" \
  "${cloudsql_args[*]} --dump-bucket $restore_bucket --private-projects ACME,BETA --recovery-point $copy_recovery|--recovery-point is for a source no restore loaded; the copy reads"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}" "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "tenfold created something before refusing ${bad%%|*}"
done

# A window of 4 h at --rate-multiple 10 needs hub claims of 228Gi, 684Gi, which beside the dump's
# Postgres claim of 6426Gi pass the namespace's quota of 7032Gi: up refuses, naming the run's inputs,
# before anything is created.
local big_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 4h --probe both --name tf "${embed_args[@]}")
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA --run-start "$restore_start" "${big_args[@]}"
{ ((RC != 0)) && grep -qF "is 6426Gi, more than the 6348Gi the namespace's quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub's 3 claims of 228Gi take 684Gi); its window of 30 + 14400 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 1351454 B/s × (10 × (30 + 14400) + 0 × 0) = 195014812200 B (181.6 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 228Gi" "$tmp/out"; } ||
  fail "tenfold took hub claims for a 4 h window that the quota cannot hold beside its Postgres claim: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing hub claims the quota cannot hold"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA --run-start "$restore_start" "${mix_args[@]}"
((RC == 0)) || fail "tenfold exited $RC: $(cat "$tmp/out")"
# up installed the copy on the Postgres pod with the claim of production's size at multiple 7 with
# 30% free; the restore loaded the dump; copy chose its multiple from the read of production's
# counts within that multiple; replay-mix ran its window and wrote the database's CPU; down
# removed the lock.
grep -q '^# postgres.yaml:' "$fake/applied.yaml" || fail "tenfold's up applied no Postgres StatefulSet"
grep -q '^ *storage: 6426Gi$' "$fake/applied.yaml" || fail "tenfold's claim is not 642.6 GiB at multiple 7 with 30% free (6426Gi): $(grep -n 'storage:' "$fake/applied.yaml")"
grep -q '^ *storage: 20Gi$' "$fake/applied.yaml" || fail "tenfold's 2 min window at multiple 10 did not take the hub claims' floor, 20Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF " sh /dump $restore_prefix $restore_start 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump at the run's start: $(cat "$fake/restore-runs" 2>/dev/null)"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -run-start $restore_start -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply does not choose its multiple from the default counts within the claim's multiple: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold did not run the copy's ranking"
grep -q '^replay-mix-tf ' "$fake/runner-starts" || fail "tenfold did not run replay-mix"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold's replay-mix did not run the mix"
grep -q ':/work/steps/tf/db-cpu.json' "$fake/kubectl.log" || fail "tenfold's replay-mix wrote no db-cpu.json into the runner"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down (the lock is still there)"
# The order: the restore, then the copy's multiply, then replay-mix's run, then down.
restore_at=$(grep -n 'exec -i restore-q8x4m -c restore' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
mult_at=$(grep -n 'copy-multiply' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
run_at=$(grep -n 'run -source mix' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
down_at=$(grep -n -- 'delete ' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$restore_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && [ -n "$down_at" ] && ((restore_at < mult_at && mult_at < run_at && run_at < down_at)) ||
  fail "tenfold's order is not restore, copy, replay-mix, down (lines $restore_at, $mult_at, $run_at, $down_at)"
# It runs no judge: judge-input and job-files reach the Job's log, loadgen judge does not.
! grep -qE '/work/loadgen judge( |$)' "$fake/kubectl.log" "$fake/runner-starts" 2>/dev/null ||
  fail "tenfold ran loadgen judge; the judge runs in the issue pod, not in the Job"
grep -q 'loadgen judge-input' "$fake/kubectl.log" || fail "tenfold did not leave the judge's input in the Job's log (judge-input)"
grep -q 'job-files' "$fake/kubectl.log" || fail "tenfold did not run job-files to write the run's files to the Job's log"

# On a database outside the pod, tenfold restores nothing and copies from the --recovery-point.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-cloudsql
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${mix_args[@]}"
((RC == 0)) || fail "tenfold --database cloudsql exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/restore-job.log" ] || fail "tenfold on a database outside the pod created the restore Job"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA .* -recovery-point $copy_recovery -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply on the outside database lacks -multiple 10 and -recovery-point: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
[ ! -s "$fake/pod-cpu.log" ] || fail "tenfold on a database outside the pod ran loadgen pod-cpu"
[ ! -f "$fake/lock.json" ] || fail "tenfold --database cloudsql did not run down"
pass "tenfold runs up, restore, copy, replay-mix and down in one process on the copy's Postgres pod by default, in that order, with the claim of production's size at multiple 7 and the copy choosing its multiple from production's counts, writes the database's CPU, leaves the judge's input in the Job's log and runs no judge; on a database outside the pod it restores nothing; its refusals come before anything is created"
}

part_tenfold_github_fake() {
# ---- tenfold --github-fake: the heads seed, the fake, the intake-record seed and the replay's fake -

local fake_image change pr_at fake_at scale_at seed_at run_at stub_at render_at mw_sample=$tmp/merge-window-sample.json
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
change='move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake
export FAKE_FAST_SLEEP='70 30'
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --mix-change 'move 0.5 GET /api/v1/issues/{key}/results' --github-fake sample --github-fake-image "$fake_image" --ci-revisions-seed \
  --merge-window-no-record "the test's merge window worker has no record of the day"
{ ((RC != 0)) && grep -q -- "--mix-change 'move 0.5 GET /api/v1/issues/{key}/results' is not" "$tmp/out"; } ||
  fail "tenfold took a --mix-change with no target: exit $RC"

reset_fake
# A sample of production's worker's answers for the merge window's stand-in to draw from.
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, the worker'"'"'s container", "lines": [' \
  '{"time": "2026-12-01T09:00:00Z", "message": "merge window: answered conflict questions", "duration": "1.2s"},' \
  '{"time": "2026-12-01T09:01:00Z", "message": "merge window: answered forward-merge questions", "duration": "300ms"}]}' >"$mw_sample"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --mix-change "$change" --github-fake sample --github-fake-image "$fake_image" --ci-revisions-seed \
  --merges-per-day 1450 --merge-views 20 --merge-window-sample "$mw_sample"
((RC == 0)) || fail "tenfold --github-fake exited $RC: $(cat "$tmp/out")"
# The heads seed ran in the runner on the copy's DSN, writing the list the fake's -repos is read from.
# shellcheck disable=SC2016 # "$f" is the runner's own shell variable, matched as written.
{ grep -q '^pr-heads sh -c' "$fake/runner-starts" &&
  grep -qF '/work/loadgen pr-heads -pg-file "$f" -copy /work/copy/copy.json -out /work/copy/seeded-heads.json' "$fake/runner-starts"; } ||
  fail "tenfold ran no loadgen pr-heads on the copy: $(grep -- /work/loadgen "$fake/runner-starts")"
# The fake is the loadtest image's loadgen github-fake, at the sampled delay, serving the heads'
# repositories and reading the copy's open and merged heads from the copy's database (-pg-file),
# whose DSN its pod composes from the run's address and login; no ConfigMap carries the heads.
awk '/^# github-fake.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# github-fake.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/github-fake.yaml"
github_fake_reads_the_database "$tmp/github-fake.yaml" "$fake_image" "acme/gears,acme/widgets,cybermonklabs/legion"
# The order: the heads seed and the fake's rollout before the copy's Dispatch starts, the
# intake-record seed after it serves, and the replay after both, naming the fake and the change.
pr_at=$(grep -n -m1 'pr-heads' "$fake/kubectl.log" | cut -d: -f1)
fake_at=$(grep -n -m1 'rollout status deployment/github-fake' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
seed_at=$(grep -n -m1 'ci-revisions-seed' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$pr_at" ] && [ -n "$fake_at" ] && [ -n "$scale_at" ] && [ -n "$seed_at" ] && [ -n "$run_at" ] &&
  ((pr_at < fake_at && fake_at < scale_at && scale_at < seed_at && seed_at < run_at)) ||
  fail "tenfold's order is not pr-heads, the fake's rollout, Dispatch up, ci-revisions-seed, the replay (kubectl.log lines $pr_at, $fake_at, $scale_at, $seed_at, $run_at)"
{ grep -q '^ci-revisions-seed sh -c' "$fake/runner-starts" &&
  grep -qF '/work/loadgen ci-revisions-seed -nats nats://nats.loadtest-test.svc:4222 -heads /work/copy/seeded-heads.json -dispatch http://dispatch.loadtest-test.svc:8766 -replicas 3 ' "$fake/runner-starts"; } ||
  fail "the intake-record seed is not loadgen ci-revisions-seed on the copy's NATS and Dispatch at 3 replicas: $(grep -- ci-revisions-seed "$fake/runner-starts")"
grep -qF -- '-github-fake http://github-fake.loadtest-test.svc:9022' "$fake/runner-starts" ||
  fail "the replay does not read the fake's counts (-github-fake)"
grep -qF -- "-mix-change $change" "$fake/runner-starts" || fail "the replay does not carry the mix change"
# The merges driver merges the heads the fake's run seeded, at the rate and with the views given.
grep -qF -- '-merges-per-day 1450 -merge-heads /work/copy/seeded-heads.json -merge-views 20' "$fake/runner-starts" ||
  fail "the replay does not run the merges driver on the seeded heads: $(grep '^replay-mix-tf ' "$fake/runner-starts")"
# Production's merge window runs on the copy for production's repositories the fake serves, its
# bot at production's settings and with no queue cap, asking loadgen stub-merge-window of the
# loadtest image, which draws its answer times from the run's sample, carried in ConfigMap
# stub-merge-window-sample: that ConfigMap and the stand-in roll out, then Dispatch is rendered
# again naming it and the repositories, and only then starts.
awk '/^# stub-merge-window.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# stub-merge-window.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/stub-merge-window.yaml"
{ grep -q "image: $fake_image" "$tmp/stub-merge-window.yaml" &&
  grep -qxF '            - "-sample=/etc/stub-merge-window/sample.json"' "$tmp/stub-merge-window.yaml" &&
  ! grep -qF -- '-no-record=' "$tmp/stub-merge-window.yaml" &&
  grep -A3 -- '- name: sample' "$tmp/stub-merge-window.yaml" | grep -q 'name: stub-merge-window-sample' &&
  grep -qx '      port: 8780' "$tmp/stub-merge-window.yaml"; } ||
  fail "tenfold --github-fake ran no loadgen stub-merge-window of $fake_image drawing from the mounted sample behind Service stub-merge-window:8780: $(cat "$tmp/stub-merge-window.yaml")"
awk '/^\{$/ { b = ""; o = 1 } o { b = b $0 "\n" } /^\}$/ && o { if (b ~ /"stub-merge-window-sample"/) printf "%s", b; o = 0 }' "$fake/applied.yaml" >"$tmp/stub-merge-window-sample.json"
[ "$(jq -r '.metadata.labels["dispatch-loadtest/run"] != null and (.data["sample.json"] | fromjson) == $s[0]' --slurpfile s "$mw_sample" "$tmp/stub-merge-window-sample.json" 2>/dev/null | head -n1)" = true ] ||
  fail "ConfigMap stub-merge-window-sample does not hold the run's --merge-window-sample under the run's label: $(cat "$tmp/stub-merge-window-sample.json")"
stub_at=$(grep -n -m1 'rollout status deployment/stub-merge-window' "$fake/kubectl.log" | cut -d: -f1)
render_at=$(awk -v s="${stub_at:-0}" 'NR > s && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$stub_at" ] && [ -n "$render_at" ] && ((fake_at < stub_at && stub_at < render_at && render_at < scale_at)); } ||
  fail "tenfold did not roll out the stand-in after the fake and render Dispatch again before it started (fake $fake_at, stand-in $stub_at, render $render_at, scale $scale_at)"
dispatch=$(doc_of Deployment dispatch)
for want in '{name: DISPATCH_MERGE_WINDOW_REPOS, value: "cybermonklabs/legion"}' \
  '{name: DISPATCH_MERGE_WINDOW_WORKER_URL, value: "http://stub-merge-window.loadtest-test.svc:8780"}' \
  '{name: DISPATCH_MERGE_BOT_MODES, value: "cybermonklabs/legion=off"}' '{name: DISPATCH_MERGE_BOT_GROUP_SIZES, value: "cybermonklabs/legion=8"}'; do
  grep -qxF -- "            - $want" <<<"$dispatch" || fail "the copy's Dispatch does not set $want: $(grep -n 'DISPATCH_MERGE' <<<"$dispatch")"
done
! grep -q 'DISPATCH_MERGE_WINDOW_QUEUE_CAPS' <<<"$dispatch" || fail "the copy's Dispatch sets a merge queue cap, which production sets for no repository"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
jq -e '.stub_merge_window == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, the worker'"'"'s container", answers: 2, p50_seconds: 1.2, p95_seconds: 3.4}
  and .github_fake.merge_window == {repos: "cybermonklabs/legion", bot_modes: "cybermonklabs/legion=off", bot_group_sizes: "cybermonklabs/legion=8"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not name the stand-in's answer time, loadgen stub-merge-window -describe's of the sample, and the merge window: $(jq -c '{stub_merge_window, github_fake}' "$run_dir/state.json")"
# The step's stand-ins.json names the merge window's answer time beside the answerer's, the model
# gateway's, the sign-in's, the broker's and the stub embedder's, at the fallbacks for the no-record
# words the run gave, and the Legion daemons' and the file store's, each with what it served in the
# window, and goes into the Job's log with the step's files.
jq -e --slurpfile st "$run_dir/state.json" '{alive: true, answered: 10, refused: 0} as $s | . == {merge_window: ($st[0].stub_merge_window + {served: $s}),
    chat: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s answerer has no record of the day", served: $s},
    model_gateway: {answer_time: "fallback", latency: "5s", why: "the test'"'"'s model gateway has no record of the day", served: $s},
    identity: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s sign-in has no record of the day", served: $s},
    secrets_broker: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s broker has no record of the day", served: $s},
    embed: {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day", served: $s},
    legion: ($st[0].stub_legion + {served: $s}), file_store: ($st[0].stub_file_store + {served: $s})}' \
  "$run_dir/steps/tf/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name the merge window's sample, the other stand-ins' fallbacks, and the Legion daemons' and the file store's, each with what it served: $(cat "$run_dir/steps/tf/stand-ins.json" 2>/dev/null)"
grep -q 'job-files .* rollout.json stand-ins.json ' "$fake/kubectl.log" || fail "replay-mix did not ship stand-ins.json with the step's files"
# Production's other merge window repository has no head in the copy (as for a repository the
# copy's scrub renamed), so the window runs without it and the run says so.
grep -qF "the copy holds no head of production's merge window repository theorem-labs/agent-infra under that name" "$tmp/out" ||
  fail "tenfold did not name theorem-labs/agent-infra, which the copy holds no head of, as left out of the merge window: $(grep -F 'merge window' "$tmp/out")"

# A copy that holds no head gives the fake no repository to serve, and tenfold stops before the
# copy's Dispatch starts.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake-none
FAKE_SEEDED_HEADS_EMPTY=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day"
{ ((RC != 0)) && grep -q 'name no repository the fake can serve' "$tmp/out"; } || fail "tenfold went on with a copy that holds no head: exit $RC"
! grep -q 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "tenfold started the copy's Dispatch with no fake to answer it"
pass "tenfold --github-fake writes the copy's heads (loadgen pr-heads) and rolls out the fake on their repositories, then loadgen stub-merge-window drawing from the run's --merge-window-sample (ConfigMap stub-merge-window-sample), and renders the copy's Dispatch with production's merge window for the repositories of it the fake serves, the stand-in as its worker and production's bot settings, before Dispatch starts; it seeds the copy of intake's record once Dispatch serves, and replays with the fake's counts, the mix change and the merges driver on the seeded heads, its stand-ins.json naming the sample's answer time; a malformed change and a copy with no head stop it"
}

# github_fake_reads_the_database FILE IMAGE REPOS: FILE, the applied github-fake.yaml of a run on
# cloudsql_args' database, runs loadgen github-fake of IMAGE at the sampled delay on REPOS, reading
# the copy's heads from the database through a DSN file its pod composes from the run's address and
# login Secret (-pg-file), and no ConfigMap of the heads was applied.
github_fake_reads_the_database() {
  grep -q "image: $2" "$1" || fail "the fake's Deployment does not run $2"
  # shellcheck disable=SC2016 # "$f" is the pod's own shell variable, matched as written.
  grep -qF "exec /usr/local/bin/loadgen github-fake -listen :9022 -latency \"sample\" -repos \"$3\" -pg-file \"\$f\"" "$1" ||
    fail "the fake does not serve $3 at the sampled delay from the copy's database (-pg-file): $(grep -n 'loadgen' "$1")"
  { grep -A1 -- '- name: DSN_HOST' "$1" | grep -qF "value: \"$cloudsql_host\"" &&
    grep -A3 -- '- name: DSN_USER' "$1" | grep -qF "name: $cloudsql_secret" &&
    grep -A3 -- '- name: DSN_PASSWORD' "$1" | grep -qF "name: $cloudsql_secret"; } ||
    fail "the fake's pod does not read the run's database by its address and login Secret $cloudsql_secret: $(grep -n -A3 'DSN_' "$1")"
  ! grep -qF 'github-fake-heads' "$fake/applied.yaml" || fail "a ConfigMap of the heads was applied"
}

part_github_fake_heads() {
# ---- the fake reads the copy's heads from its database, so a list past a ConfigMap's 1 MiB serves ----

local fake_image list
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-heads
export "${dsn_sentinel_env[@]}"
FAKE_SEEDED_HEADS_LARGE=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day"
((RC == 0)) || fail "tenfold --github-fake on a copy whose list of heads is past 1 MiB exited $RC: $(cat "$tmp/out")"
list=$(find "$LOADTEST_CLUSTER_ROOT" -name seeded-heads.json -print -quit)
[ -n "$list" ] && (($(wc -c <"$list") > 1048576)) || fail "UNKNOWN: the copy's list of heads ($list) is not past 1 MiB, so this run proves nothing"
awk '/^# github-fake.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# github-fake.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/github-fake.yaml"
github_fake_reads_the_database "$tmp/github-fake.yaml" "$fake_image" "acme/widgets"
grep -q 'rollout status deployment/github-fake' "$fake/kubectl.log" && grep -q 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" ||
  fail "tenfold did not roll out the fake and start the copy's Dispatch on a copy whose list of heads is past 1 MiB"
pass "tenfold --github-fake rolls out the fake reading the copy's open and merged heads from the copy's database through a DSN its pod composes from the run's address and login Secret, with no ConfigMap of the heads, so a copy whose list of heads is past 1 MiB starts"
}

part_merge_group_cancel() {
# ---- --github-fake: production's merge-group cancel under a throwaway cancel App -------------------

local fake_image dispatch run_dir cc app_pem cancel_pem
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-merge-group-cancel
export FAKE_FAST_SLEEP='70 30'
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day"
((RC == 0)) || fail "tenfold --github-fake exited $RC: $(cat "$tmp/out")"
# The fake serves cybermonklabs/legion (the heads' repositories), so the copy's Dispatch cancels
# production's entry of it, under the cancel App production names, with a throwaway client id and
# key of the run's Secret.
dispatch=$(doc_of Deployment dispatch)
grep -qxF -- '            - {name: DISPATCH_MERGE_GROUP_CANCELS, value: "cybermonklabs/legion/ci.yaml"}' <<<"$dispatch" ||
  fail "the copy's Dispatch does not cancel production's merge-group entry of the repository the fake serves: $(grep -n 'MERGE_GROUP\|CANCEL' <<<"$dispatch")"
for key in DISPATCH_CANCEL_APP_CLIENT_ID DISPATCH_CANCEL_APP_PEM_B64; do
  grep -q "key: $key$" <<<"$dispatch" || fail "the copy's Dispatch reads no $key from the run's Secret"
done
grep -A1 -- '- name: DISPATCH_CANCEL_APP_ID' <<<"$dispatch" | grep -qF 'value: "5341240"' ||
  fail "the copy's Dispatch does not name production's cancel App id: $(grep -A1 CANCEL_APP_ID <<<"$dispatch")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
cc=$(jq -r .github_fake.cancel_client_id "$run_dir/state.json")
[[ $cc =~ ^Iv1\.[0-9a-f]{16}$ ]] && [ "$cc" != "$(jq -r .github_fake.client_id "$run_dir/state.json")" ] ||
  fail "state.json holds no throwaway cancel App client id of its own: '$cc'"
grep -qxF "  DISPATCH_CANCEL_APP_CLIENT_ID: $cc" "$fake/applied.yaml" || fail "the run's Secret does not hold state.json's cancel App client id"
app_pem=$(awk '$1 == "DISPATCH_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
cancel_pem=$(awk '$1 == "DISPATCH_CANCEL_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
{ [ -n "$cancel_pem" ] && [ "$cancel_pem" != "$app_pem" ] && base64 -d <<<"$cancel_pem" | openssl pkey -noout -text 2>/dev/null | grep -q 'Private-Key: (2048 bit'; } ||
  fail "the run's Secret holds no 2048-bit RSA key of its own as DISPATCH_CANCEL_APP_PEM_B64"
! grep -qF -- "$cancel_pem" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the cancel App's key is on a recorded command line or in the output"
grep -qF "the copy's Dispatch cancels the merge-group runs of cybermonklabs/legion/ci.yaml" "$tmp/out" ||
  fail "tenfold did not say the copy's merge-group cancel: $(grep -F 'merge-group' "$tmp/out")"
jq -e '.github_fake.merge_group_cancels == "cybermonklabs/legion/ci.yaml"' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the copy's merge-group cancels: $(jq -c .github_fake "$run_dir/state.json")"

# A run with no fake gets no cancel, no cancel App and no key.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-merge-group-cancel-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE 'DISPATCH_MERGE_GROUP_CANCELS|DISPATCH_CANCEL_APP_' "$fake/applied.yaml" || fail "a run that names no fake applied the merge-group cancel or its App"
run_cluster down --namespace "$ns"
pass "under --github-fake the copy's Dispatch runs production's merge-group cancel for its entry of the repository the fake serves, under production's cancel App id with a throwaway client id and 2048-bit key of the run's Secret kept off every command line; a run with no fake gets none of it"
}

part_incluster_replay_mix_fleet() {
# ---- in-cluster replay-mix --fleet takes each build's image by digest from --fleet-image ----------

local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb
local img_a img_b
img_a=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '1%.0s' {1..64})
img_b=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '2%.0s' {1..64})
replay_mix_setup "$tmp/root-incluster-fleet"
# A normal up ran; drop its gh log so the in-cluster replay-mix below is seen to walk gh for nothing.
rm -f "$fake/gh.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" iflt --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --fleet-image "$sha_a=$img_a,$sha_b=$img_b"
((RC == 0)) || fail "in-cluster replay-mix --fleet exited $RC: $(cat "$tmp/out")"
# Each build Deployment carries the image the flag gave by digest, and nothing walked gh.
grep -qF "image: $img_a" "$fake/applied.yaml" || fail "build $dep_a was not applied with its --fleet-image digest: $(grep -F 'image:' "$fake/applied.yaml" | head)"
grep -qF "image: $img_b" "$fake/applied.yaml" || fail "build $dep_b was not applied with its --fleet-image digest"
[ ! -s "$fake/gh.log" ] || fail "in-cluster replay-mix --fleet walked gh for a build image: $(cat "$fake/gh.log")"
jq -e --arg a "$sha_a" --arg b "$sha_b" --arg ia "$img_a" --arg ib "$img_b" '.[$a] == $ia and .[$b] == $ib' \
  "$run_dir/steps/iflt/images.json" >/dev/null ||
  fail "images.json does not map both fleet builds to their --fleet-image digests: $(cat "$run_dir/steps/iflt/images.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after in-cluster replay-mix --fleet exited $RC: $(cat "$tmp/out")"
# A --fleet build with no --fleet-image is refused by name before anything is applied.
replay_mix_setup "$tmp/root-incluster-fleet-missing"
rm -f "$fake/applied.yaml"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" iflm --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --fleet-image "$sha_a=$img_a"
((RC != 0)) || fail "in-cluster replay-mix --fleet accepted a build with no --fleet-image"
grep -qF "$sha_b" "$tmp/out" || fail "the refusal does not name the build with no --fleet-image: $(cat "$tmp/out")"
! grep -q "name: $dep_b\$" "$fake/applied.yaml" || fail "a build with no --fleet-image was applied before the refusal"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused in-cluster fleet exited $RC: $(cat "$tmp/out")"
pass "in-cluster replay-mix --fleet takes each build's image by digest from --fleet-image (no gh walk), applies and maps both, and refuses by name a fleet build with no image before anything is applied"
}

part_tenfold_reuse() {
# ---- tenfold --reuse-copy: up, start --reuse-copy, replay-mix, down, no copy step -----------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-reuse
export FAKE_FAST_SLEEP='70 30'
local reuse_file=$tmp/tenfold-reuse-copy.json
jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" \
  --reuse-copy "$reuse_file" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tfr
((RC == 0)) || fail "tenfold --reuse-copy exited $RC: $(cat "$tmp/out")"
grep -q '^# dispatch.yaml:' "$fake/applied.yaml" || fail "tenfold --reuse-copy's up applied no Dispatch Deployment"
[ -s "$fake/reuse-checks" ] || fail "tenfold --reuse-copy ran no completeness check"
grep -q -- '-copy-id copy-20261201T040000Z-m10' "$fake/reuse-checks" || fail "tenfold --reuse-copy did not check the file's copy-id: $(cat "$fake/reuse-checks")"
# No copy step: neither the multiply nor the copy's ranking ran.
! grep -q '^copy-multiply ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy multiply; it must reuse the finished copy"
! grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy ranking; it must reuse the finished copy"
grep -q '^replay-mix-tfr ' "$fake/runner-starts" || fail "tenfold --reuse-copy did not run replay-mix"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold --reuse-copy's replay-mix did not run the mix"
[ ! -f "$fake/lock.json" ] || fail "tenfold --reuse-copy did not run down (the lock is still there)"
# Order: the reuse guard and completeness check, then the reuse scale, then replay-mix's run, then down.
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
run_at=$(grep -n 'run -source mix' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
down_at=$(grep -n -- 'delete ' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$check_at" ] && [ -n "$scale_at" ] && [ -n "$run_at" ] && [ -n "$down_at" ] &&
  ((check_at < scale_at && scale_at < run_at && run_at < down_at)) ||
  fail "tenfold --reuse-copy's order is not check, reuse scale, replay-mix, down (lines $check_at, $scale_at, $run_at, $down_at)"
! grep -qE '/work/loadgen judge( |$)' "$fake/kubectl.log" "$fake/runner-starts" 2>/dev/null ||
  fail "tenfold --reuse-copy ran loadgen judge; the judge runs in the issue pod, not in the Job"
pass "tenfold --reuse-copy runs up, start --reuse-copy (its guard and completeness check) with no copy step, then replay-mix and down, in that order, running no judge"
}

# ---- the migrate step, the layout, the background work and the roll ---------------------------------

# env_block DOC: the envoy-dispatch container's env of a rendered Deployment or Job, its comment
# lines left out.
env_block() { awk '/^          env:$/ { on = 1; next } on && /^          [a-z]/ { exit } on && !/^ *#/' <<<"$1"; }

# job_event KIND NAME [AFTER [END]]: the kubectl.log line of the first job-events.log line of KIND
# (create, poll, delete) for the Job NAME past line AFTER (default 0), and, for a poll, of the end
# END; empty when there is none.
job_event() {
  awk -v k="$1" -v n="$2" -v a="${3:-0}" -v e="${4:-}" '$1 == k && $2 == n && $3 > a && (e == "" || $4 == e) { print $3; exit }' \
    "$fake/job-events.log" 2>/dev/null || true
}

part_migrate_order() {
# ---- the migrate Job of a build completes before any server of the build is created -------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd image new probe job dep env_job env_dep
local create complete running scale readyz roll_create roll_complete roll_apply roll_status
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-order
export FAKE_MIGRATE=carries FAKE_MIGRATE_POLLS=2
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.labels["dispatch-loadtest/role"] == "dispatch" then .status.startTime = "2026-12-20T10:00:05Z" else . end)' \
    "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
done
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image that carries envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
image=$(jq -r .images.dispatch "$run_dir/state.json")
# The probe: one pod of the image running migrate --help, with no env or volume of the copy.
probe=$(doc_of Job migrate-probe "$fake/jobs.yaml")
{ grep -qxF "          image: $image" <<<"$probe" && grep -qxF '          command: [/usr/local/bin/envoy-dispatch, migrate, --help]' <<<"$probe" &&
  ! grep -qE '^ +(env|volumeMounts|volumes):' <<<"$probe"; } || fail "the probe is not migrate --help of $image with no env: $probe"
jq -e '.migrate_step == true' "$run_dir/state.json" >/dev/null || fail "up did not record that the image carries envoy-dispatch migrate"
# The step: production's Job, the build's image and command, as the namespace's default
# ServiceAccount, with the copy's Dispatch env.
job=$(doc_of Job migrate-dispatch "$fake/jobs.yaml")
for want in "          image: $image" '          command: [/usr/local/bin/envoy-dispatch, migrate]' '  backoffLimit: 2' \
  '      restartPolicy: OnFailure' '          terminationMessagePolicy: FallbackToLogsOnError'; do
  grep -qxF -- "$want" <<<"$job" || fail "the migrate Job lacks '$want': $job"
done
! grep -q 'serviceAccountName' <<<"$job" || fail "the migrate Job names a ServiceAccount; it runs as the namespace's default"
dep=$(doc_of Deployment dispatch)
env_job=$(env_block "$job") env_dep=$(env_block "$dep")
{ [ -n "$env_dep" ] && [ "$env_job" = "$env_dep" ]; } ||
  fail "the migrate Job's env is not the copy's Dispatch env:"$'\n'"$(diff <(printf '%s\n' "$env_dep") <(printf '%s\n' "$env_job") || true)"
grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$env_dep" || fail "the build's servers do not run with DISPATCH_MIGRATE_STEP=on"
grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep" || fail "the build's servers are not ready on /readyz: $dep"
# The order: the Job created, polled while it runs, seen complete, and only then a server scaled.
create=$(job_event create migrate-dispatch)
complete=$(job_event poll migrate-dispatch 0 Complete)
running=$(awk '$1 == "poll" && $2 == "migrate-dispatch" && $4 == "running"' "$fake/job-events.log" | wc -l)
scale=$(grep -n -m1 -E -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && ((running == 2 && create < complete && complete < scale)); } ||
  fail "up did not create the migrate Job, wait out its two polls with no end and see it complete before it scaled a server (create $create, polls with no end $running, complete $complete, scale $scale)"
readyz=$(awk -v s="$scale" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$readyz" ] && grep -qF 'deployment dispatch: 1 pod(s) ready on /readyz' "$tmp/out"; } ||
  fail "up did not wait for the build's server on /readyz: $(cat "$tmp/out")"
! grep -qF 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" || fail "up waited on /healthz for a build with the migrate step"
grep -qxF "cluster.sh: migrate step: the Job migrate-dispatch completed at 2026-12-20T10:00:00Z; the build's server pods started at: dispatch-5d9c 2026-12-20T10:00:05Z" "$tmp/out" ||
  fail "up's log does not give the migrate Job's completion beside each server pod's start: $(grep -F 'migrate step' "$tmp/out")"
pass "up runs the probe of the image (migrate --help, no env), then the migrate Job of production's image and command with the copy's Dispatch env as the default account, waits until it completes, and only then scales the build's servers, which run DISPATCH_MIGRATE_STEP=on and are waited for on /readyz; its log gives the Job's completion beside each server pod's start"

# At a rollout: the to-build's probe and migrate Job, its completion, then the roll.
base=$(wc -l <"$fake/kubectl.log")
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout to a build with the migrate step exited $RC: $(cat "$tmp/out")"
new=$(jq -r .images.dispatch "$run_dir/state.json")
[ "$new" != "$image" ] || fail "rollout kept the image $image"
grep -qxF "          image: $new" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" || fail "the rollout's migrate Job does not run the to-build's image $new"
roll_create=$(job_event create migrate-dispatch "$base")
roll_complete=$(job_event poll migrate-dispatch "$base" Complete)
roll_apply=$(awk -v b="$base" 'NR > b && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
roll_status=$(awk -v a="${roll_apply:-0}" 'NR > a && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$roll_create" ] && [ -n "$roll_complete" ] && [ -n "$roll_apply" ] && [ -n "$roll_status" ] &&
  ((roll_create < roll_complete && roll_complete < roll_apply && roll_apply < roll_status)); } ||
  fail "rollout did not complete the to-build's migrate Job before it rolled (create $roll_create, complete $roll_complete, roll $roll_apply, wait $roll_status)"
grep -qxF "          image: $new" <<<"$(doc_of Deployment dispatch)" || fail "rollout did not roll dispatch to $new"
jq -e '.migrate_job == {name: "migrate-dispatch", completed_at: "2026-12-20T10:00:00Z"}' "$run_dir/rollout-$commit_roll.json" >/dev/null ||
  fail "the rollout's record does not name its migrate Job and its completion: $(cat "$run_dir/rollout-$commit_roll.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the migrate rollout exited $RC: $(cat "$tmp/out")"
pass "rollout runs the to-build's probe and migrate Job of its image and sees the Job complete before it rolls Dispatch, and its record names the Job and its completion"
}

part_migrate_failed() {
# ---- a migrate step that fails stops the run, naming its error ----------------------------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_fleet=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb old jobfiles
local err='migrate: migrate database: 20261219120000_split_roles: column "roles" of relation "server_processes" already exists'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-failed
export FAKE_MIGRATE=carries
FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step that failed: $(cat "$tmp/out")"
{ grep -qF 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "up's stop does not name the step's error: $(cat "$tmp/out")"
! grep -qE -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "up scaled a server of a build whose migrate step failed"
grep -qF -- "$err" "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log || fail "logs/migrate-dispatch.log does not keep the Job's log"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

# At the backoff limit the Job controller deletes the OnFailure pod, so no pod and no log is left
# once the Job has failed: the stop names the message the pod's container left while the Job ran,
# not the error kubectl gives for a Job with no pod, and the run's log keeps that message.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-pod-gone
FAKE_MIGRATE_POD_GONE=1 FAKE_MIGRATE_POLLS=2 FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step whose pod the Job controller deleted: $(cat "$tmp/out")"
stop=$(grep -F 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out") || stop=""
{ grep -qF -- "$err" <<<"$stop" && ! grep -qF 'timed out waiting for the condition' <<<"$stop"; } ||
  fail "up's stop does not name the message the deleted pod left while the Job ran: $(cat "$tmp/out")"
grep -qF -- "$err" "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log ||
  fail "logs/migrate-dispatch.log does not keep the deleted pod's last message: $(cat "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

# At a rollout mid-window: the run stops, naming the step's error, with nothing rolled to the
# to-build and the run's loadgen jobs stopped.
replay_mix_setup "$tmp/root-migrate-failed-roll"
old=$(jq -r .images.dispatch "$run_dir/state.json")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC != 0)) || fail "replay-mix went on past the to-build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--rollout-at stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix's stop does not name the step's error: $(cat "$tmp/out")"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "a Deployment was rolled to the build whose migrate step failed"
grep -qx 'replay-mix-mf' "$fake/runner-stops" || fail "the run's loadgen run was not stopped: $(cat "$fake/runner-stops" 2>/dev/null)"

# A --fleet build whose migrate step fails stops the run, naming the step's error, before any
# Deployment of that build is rendered or scaled and before the replay starts.
base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-fleet --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$commit_ok:1,$commit_fleet:1"
((RC != 0)) || fail "replay-mix --fleet went on past a build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--fleet stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix --fleet's stop does not name the step's error: $(cat "$tmp/out")"
[ -n "$(jobs_created migrate-dispatch-aaaaaaaaaaaa "$base")" ] || fail "replay-mix --fleet ran no migrate Job of its first build"
! grep -q '^  name: dispatch-[0-9a-f]\{12\}$' "$fake/applied.yaml" || fail "replay-mix --fleet rendered a build Deployment although the first build's migrate step failed"
! awk -v b="$base" 'NR > b && /scale deployment dispatch-[0-9a-f]+ --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --fleet scaled a build up although the first build's migrate step failed"
[ -z "$(rline 'run -source mix')" ] || fail "replay-mix --fleet started the replay although a build's migrate step failed"

# An older build of --rollback-after-ddl whose migrate step fails stops the run, naming the step's
# error, once the run's own files are shipped, with no server of that build started and state.json
# still naming the run's build.
base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC != 0)) || fail "replay-mix --rollback-after-ddl went on past the older build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--rollback-after-ddl stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix --rollback-after-ddl's stop does not name the step's error: $(cat "$tmp/out")"
jobfiles=$(rline 'job-files')
{ [ -n "$jobfiles" ] && [ -n "$(jobs_created migrate-dispatch "$jobfiles")" ]; } ||
  fail "replay-mix --rollback-after-ddl did not ship the run's own files and then run the older build's migrate Job (job-files $jobfiles)"
! awk -v j="$jobfiles" 'NR > j && /scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --rollback-after-ddl started a server of the older build whose migrate step failed"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the older build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "Dispatch was rendered with the older build whose migrate step failed"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed roll exited $RC: $(cat "$tmp/out")"

# --no-migrate-job, c-copy-migrate's control: no Job runs, the build's servers wait on /readyz over
# a database no step migrated, and up stops with /readyz's answer.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-skipped
FAKE_READYZ_MISSING=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --no-migrate-job
((RC != 0)) || fail "up --no-migrate-job went on with servers never ready on /readyz: $(cat "$tmp/out")"
[ -z "$(job_event create migrate-dispatch)" ] || fail "up --no-migrate-job ran the migrate Job"
grep -qF '/readyz answers {"ready":false,"missing":["migrations"]}' "$tmp/out" || fail "up's stop does not name /readyz's answer: $(cat "$tmp/out")"
grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$(doc_of Deployment dispatch)" ||
  fail "up --no-migrate-job did not start the build's servers with the migrate step's setting"
jq -e '.migrate_job == false' "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not record --no-migrate-job"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after --no-migrate-job exited $RC: $(cat "$tmp/out")"
pass "a migrate Job that fails stops up, naming the step's error, with no server scaled; it stops replay-mix --rollout-at and its loadgen jobs, naming it, with nothing rolled, replay-mix --fleet before any build is rendered, scaled or loaded, and replay-mix --rollback-after-ddl with no server of the older build started; --no-migrate-job runs no Job and stops on /readyz's answer"
}

part_migrate_absent() {
# ---- a build whose image carries no migrate keeps the start before the step --------------------

local dep scale healthz
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-absent
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image without envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
{ [ -n "$(job_event create migrate-probe)" ] && [ -n "$(job_event delete migrate-probe)" ]; } || fail "up did not probe the image and delete its probe"
grep -qF 'carries no envoy-dispatch migrate' "$tmp/out" || fail "up did not say the image carries no migrate: $(cat "$tmp/out")"
jq -e '.migrate_step == false' "$run_dir/state.json" >/dev/null || fail "state.json does not record that the image carries no migrate"
[ -z "$(job_event create migrate-dispatch)" ] || fail "up ran a migrate Job for an image that carries no migrate"
dep=$(doc_of Deployment dispatch)
! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" || fail "a build without migrate runs with DISPATCH_MIGRATE_STEP"
grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep" || fail "a build without migrate is not ready on /healthz: $dep"
scale=$(line_of 'scale deployment dispatch --replicas 1')
healthz=$(awk -v s="$scale" 'NR > s && /8766\/healthz/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$healthz" ] || fail "up did not wait for a build without migrate on /healthz"
! grep -qF '8766/readyz' "$fake/kubectl.log" || fail "up read /readyz of a build without migrate"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "an image whose probe refuses migrate as an unknown subcommand runs no migrate command: its servers start as before, without DISPATCH_MIGRATE_STEP, ready on /healthz and waited for there"
}

# start_sites_problems FILE: each problem of FILE's start sites, one a line, by the classes of
# part_start_sites (its caller's local array): a site whose function no class names, a class no site
# needs, and a site of a guarded function that a build carrying migrate can reach without the probe
# and the migrate step. Nothing where there is none. The count of sites goes to descriptor 3.
start_sites_problems() {
  local file=$1 lines sites helpers=" " guarded=" " used=" " called=" " f line fn what chain text
  lines=$(mktemp "$tmp/start-site-lines.XXXXXX") sites=$(mktemp "$tmp/start-sites.XXXXXX")
  for f in "${!classes[@]}"; do
    case ${classes[$f]} in
      helper) helpers+="$f " ;;
      guarded) guarded+="$f " ;;
      "exempt: "?*) ;;
      *) printf '%s\n' "$f is classified '${classes[$f]}', which is none of helper, guarded, or exempt with a reason" ;;
    esac
  done
  # Every line of FILE that is no comment, as "LINE<TAB>FUNCTION<TAB>TEXT<TAB>CHAIN": FUNCTION the
  # function whose body holds it ("(top level)" outside any; a one-line function's body is its own
  # line), and CHAIN the if blocks of that function around it, outermost first, each
  # "LINE:then|else:p|x", p where every part of its condition tests the probe's answer
  # (MIGRATE_CARRIES, state.json's migrate_step) or up --no-migrate-job (migrate_job) and none is
  # negated. An if a line opens is not in that line's own chain.
  awk '
    function kind_of(c,   n, parts, i, p) {
      sub(/^(el)?if +/, "", c); sub(/; *then$/, "", c)
      gsub(/&&|\|\|/, "\034", c)
      n = split(c, parts, "\034")
      for (i = 1; i <= n; i++) {
        p = parts[i]; gsub(/^[ \t]+|[ \t]+$/, "", p)
        if (p ~ /^!/ || p !~ /MIGRATE_CARRIES|\.migrate_step|\.migrate_job != false/) return "x"
      }
      return "p"
    }
    function chain(   s, i) { s = ""; for (i = 1; i <= depth; i++) s = s (i > 1 ? "," : "") open[i] ":" branch[i] ":" kind[i]; return s }
    /^[a-z_][a-z0-9_]*\(\) \{.*\}$/ { body = $0; sub(/^[^{]*\{/, "", body); print NR "\t" substr($0, 1, index($0, "(") - 1) "\t" body "\t"; next }
    /^[a-z_][a-z0-9_]*\(\) \{/ { fn = substr($0, 1, index($0, "(") - 1); depth = 0; next }
    /^}$/ { fn = ""; depth = 0; next }
    {
      text = $0; sub(/^[[:space:]]+/, "", text)
      if (text == "" || substr(text, 1, 1) == "#") next
      print NR "\t" (fn == "" ? "(top level)" : fn) "\t" text "\t" chain()
      if (fn == "") next
      if (text ~ /^if / && text ~ /; *then$/) { depth++; open[depth] = NR; branch[depth] = "then"; kind[depth] = kind_of(text) }
      else if (text ~ /^elif / && depth > 0) { open[depth] = NR; branch[depth] = "then"; kind[depth] = "x" }
      else if (text == "else" && depth > 0) { branch[depth] = "else" }
      else if (text ~ /^fi($|[ ;)|&])/ && depth > 0) { depth-- }
    }' "$file" >"$lines"
  # The start sites, as "LINE<TAB>FUNCTION<TAB>WHAT<TAB>CHAIN<TAB>TEXT", WHAT the helper the line
  # calls, or the kubectl write or the render it makes. A scale to 0 starts nothing, and the
  # listener is no Dispatch, so neither is a start site.
  awk -F'\t' -v helpers="$helpers" '
    BEGIN { n = split(helpers, h, " ") }
    {
      text = $3; what = ""
      if (text ~ /(^|[^A-Za-z0-9_$-])kube(ctl|_[a-z]+)?([^A-Za-z0-9_-][^|;&]*)? (scale|set image|rollout (restart|undo)|patch "?deploy)/) what = "kubectl"
      else if (text ~ /(apply_manifest|render_manifest)[^|;&]*[ \/"]dispatch\.yaml/) what = "dispatch.yaml"
      else for (i = 1; i <= n; i++) if (text ~ ("(^|[^A-Za-z0-9_$/.-])" h[i] "([ \t;)]|$)")) { what = h[i]; break }
      if (what == "") next
      if (text ~ /(scale_to|dispatch_scale_ready) +("[^"]*"|[^ ]+) +0([ ;)]|$)/ || text ~ /--replicas +0([ ;)]|$)/) next
      if (text ~ /scale_to +listener([ ;)]|$)/) next
      print $1 "\t" $2 "\t" what "\t" $4 "\t" text
    }' "$lines" >"$sites"
  grep -qP '\tkubectl\t' "$sites" && grep -qP '\tdispatch\.yaml\t' "$sites" ||
    printf '%s\n' "the start-site inventory found no kubectl scale or no render of dispatch.yaml in $file, so its reading of the lines is broken"
  while IFS=$'\t' read -r line fn what chain text; do
    [[ $helpers != *" $what "* ]] || called+="$what "
    if [ -z "${classes[$fn]:-}" ]; then
      printf '%s\n' "cluster.sh:$line in $fn, which no class names, so it is neither guarded nor exempt with a reason: $text"
      continue
    fi
    used+="$fn "
  done <"$sites"
  # A guarded function's site is reached by a build that carries migrate only after the probe and
  # its migrate step where the probe comes first and either the site is in the else of a block on
  # the probe's answer (a build without migrate, or up --no-migrate-job), or a migrate_job_run comes
  # before it whose every if block the site is not inside is the then of a block on that answer.
  awk -F'\t' -v fns="$guarded" '
    NR == FNR {
      if ($3 ~ /migrate_probe_result|\.migrate_step/ && !(($2) in probe)) probe[$2] = $1
      if ($3 ~ /(^|[^A-Za-z0-9_])migrate_job_run( |$)/) { nm[$2]++; mline[$2, nm[$2]] = $1; mchain[$2, nm[$2]] = $4 }
      next
    }
    index(fns, " " $2 " ") {
      ok = 0
      if (($2 in probe) && probe[$2] < $1) {
        n = split($4, c, ",")
        for (i = 1; i <= n; i++) { split(c[i], e, ":"); if (e[2] == "else" && e[3] == "p") ok = 1 }
        for (k = 1; !ok && k <= nm[$2]; k++) {
          if (mline[$2, k] >= $1) continue
          m = split(mchain[$2, k], mc, ","); good = 1
          for (j = 1; j <= m; j++) if (index("," $4 ",", "," mc[j] ",") == 0) { split(mc[j], e, ":"); if (e[2] != "then" || e[3] != "p") good = 0 }
          ok = good
        }
      }
      if (!ok) printf "cluster.sh:%s in %s, which is classified guarded, starts where a build that carries migrate can reach it without the probe of its image and then its migrate step (migrate_job_run): %s\n", $1, $2, $5
    }' "$lines" "$sites"
  for f in "${!classes[@]}"; do
    [[ $used == *" $f "* ]] || printf '%s\n' "$f is classified ${classes[$f]%%:*}, but holds no start site of cluster.sh"
    [ "${classes[$f]}" != helper ] || [[ $called == *" $f "* ]] || printf '%s\n' "$f is classified helper, but no start site of cluster.sh calls it"
  done
  printf 'sites %s\n' "$(wc -l <"$sites")" >&3
}

part_start_sites() {
# ---- R18: each start of a Dispatch build in cluster.sh is guarded, or exempt with its reason ------

# classes: each function of cluster.sh that holds a start site, by its class. A start site is a line
# that scales a Deployment, sets its image, restarts, undoes or patches it (kubectl), or applies or
# renders manifests/dispatch.yaml, or a line that calls a helper. The classes:
#   helper: it starts what its caller names, so each line that calls it is a start site of its own;
#   guarded: it starts a build only after the probe of the build's image (migrate_probe_result, or
#     state.json's migrate_step, which the build's own probe recorded) and, for a build that carries
#     migrate, the build's migrate step (migrate_job_run), which start_sites_problems checks on its
#     if blocks; the cases of the parts migrate-order, migrate-failed, migrate-absent,
#     replay-mix-fleet and replay-mix-rollback-after-ddl prove what its start does;
#   exempt: REASON: it starts no server of a build whose probe and migrate step have not run.
local -A classes=(
  [scale_to]=helper
  [dispatch_scale_ready]=helper
  [apply_dispatch_one]=helper
  [apply_dispatch]=helper
  [dispatch_roll]=helper
  [apply_dispatch_rank]=helper
  [apply_dispatch_fleet]=helper
  [dispatch_start]=guarded
  [dispatch_rollout]=guarded
  [copy_run]=guarded
  [replay_prepare_start_dispatch]=guarded
  [replay_fleet_build_up]=guarded
  [replay_rollback_after_ddl]=guarded
  [up_run]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [redeploy_apply]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [github_fake_start]="exempt: it renders each Deployment at 0 replicas again with the merge window, of the build state.json names, whose probe set its migrate step setting and readiness path; dispatch_start, which its callers run next, runs the migrate step before it scales any of them"
  [stub_embed_start]="exempt: it rolls the run's own Deployments, of the build whose probe and migrate step ran before its servers first started, to a render that adds the stub embedder"
)
local problems count mutated=$tmp/cluster-mutated.sh
problems=$(start_sites_problems "$cluster" 3>"$tmp/start-sites-count")
[ -z "$problems" ] || fail "$(printf '%s\n' "R18's start sites of $cluster:" "$problems")"
count=$(awk '{ print $2 }' "$tmp/start-sites-count")
pass "each of the $count start sites of cluster.sh (a scale above 0 of a Deployment other than the listener, a set image, or a render of dispatch.yaml, each a helper's or the call of one) is a helper's, guarded by the probe of its build's image and then, on every path a build that carries migrate takes, its migrate step, or exempt with its reason"

# A migrate step that a condition beside the probe's answer can skip leaves the starts after it in
# order but unguarded: the part names them.
awk '/^replay_fleet_build_up\(\) \{/ { f = 1 } f && /migrate_job != false/ { sub(/; then$/, " \\&\\& [ -z \"${FAST:-}\" ]; then") } /^}$/ { f = 0 } 1' "$cluster" >"$mutated"
grep -qF '&& [ -z "${FAST:-}" ]; then' "$mutated" || fail "the start-site case could not put a second condition on replay_fleet_build_up's migrate step"
problems=$(start_sites_problems "$mutated" 3>/dev/null)
grep -qF 'in replay_fleet_build_up, which is classified guarded, starts where a build that carries migrate can reach it without the probe of its image and then its migrate step (migrate_job_run): apply_dispatch_fleet "$d" "$image" on /readyz' <<<"$problems" ||
  fail "a fleet build's start after a migrate step a second condition can skip was not named: $problems"
pass "a start after a migrate step that a condition beside the probe's answer can skip is named, although it comes after that step in the function's lines"
}

# selects SERVICE DEPLOYMENT: every key and value of the rendered Service's selector is a label of
# the rendered Deployment's pod template.
selects() {
  local kv
  local -a sel=() labels=()
  mapfile -t sel < <(awk '/^  selector:$/ { on = 1; next } on && /^    [^ ]/ { sub(/^ +/, ""); print; next } on { exit }' <<<"$1")
  mapfile -t labels < <(awk '/^  template:$/ { t = 1 } t && /^      labels:$/ { on = 1; next } on && /^        [^ ]/ { sub(/^ +/, ""); print; next } on { exit }' <<<"$2")
  ((${#sel[@]} > 0)) || return 1
  for kv in "${sel[@]}"; do
    printf '%s\n' "${labels[@]}" | grep -qxF -- "$kv" || return 1
  done
}

part_layout_split() {
# ---- --layout split: a Deployment of api,rooms and one of worker, the load reaching api alone ----

local api worker want svc bad flags
# shellcheck disable=SC2054 # each --*-pools value is one comma-separated flag value, not two elements
local split_args=(--layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi --api-pools DISPATCH_POOL_SIZE_SHARED=48,DISPATCH_POOL_SIZE_LEASES=40
  --worker-cpu 4 --worker-memory 8Gi --worker-pools DISPATCH_POOL_SIZE_OUTBOX=4,DISPATCH_POOL_SIZE_SHARED=16)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-split
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split_args[@]}"
((RC == 0)) || fail "up --layout split exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
jq -e '.layout == "split" and .deployments == [
  {name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48", DISPATCH_POOL_SIZE_LEASES: "40"}},
  {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {DISPATCH_POOL_SIZE_OUTBOX: "4", DISPATCH_POOL_SIZE_SHARED: "16"}}]' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not keep the layout and its Deployments: $(jq -c '{layout, deployments}' "$run_dir/state.json")"
api=$(doc_of Deployment dispatch) worker=$(doc_of Deployment dispatch-worker)
for want in '            - {name: DISPATCH_ROLES, value: "api,rooms"}' '            - {name: DISPATCH_POOL_SIZE_SHARED, value: "48"}' \
  '            - {name: DISPATCH_POOL_SIZE_LEASES, value: "40"}' '              cpu: "8"' '              memory: 16Gi' \
  "              value: http://dispatch.$ns.svc:8766"; do
  grep -qxF -- "$want" <<<"$api" || fail "the Deployment dispatch lacks '$want': $api"
done
for want in '            - {name: DISPATCH_ROLES, value: "worker"}' '            - {name: DISPATCH_POOL_SIZE_OUTBOX, value: "4"}' \
  '            - {name: DISPATCH_POOL_SIZE_SHARED, value: "16"}' '              cpu: "4"' '              memory: 8Gi' \
  "              value: http://dispatch.$ns.svc:8766"; do
  grep -qxF -- "$want" <<<"$worker" || fail "the Deployment dispatch-worker lacks '$want': $worker"
done
! grep -q 'DISPATCH_POOL_SIZE_OUTBOX' <<<"$api" || fail "the api Deployment sizes the worker's outbox pool"
{ grep -q -- 'scale deployment dispatch --replicas 2' "$fake/kubectl.log" && grep -q -- 'scale deployment dispatch-worker --replicas 1' "$fake/kubectl.log"; } ||
  fail "up did not start each Deployment at its replicas: $(grep 'scale deployment' "$fake/kubectl.log")"
# The Services the load calls select the pods of dispatch, and none of dispatch-worker.
for svc in dispatch dispatch-pprof; do
  selects "$(doc_of Service "$svc")" "$api" || fail "Service $svc does not select the pods of dispatch: $(doc_of Service "$svc")"
  ! selects "$(doc_of Service "$svc")" "$worker" || fail "Service $svc selects the pods of dispatch-worker: $(doc_of Service "$svc")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --layout split exited $RC: $(cat "$tmp/out")"
pass "up --layout split renders the Deployment dispatch of api,rooms and dispatch-worker of worker, each with its roles, size, pool sizes and replicas, keeps them in state.json, and the Services the load calls select the api pods alone"

# --layout all, the default, still renders one Deployment of every role, with no roles setting.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-all
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
api=$(doc_of Deployment dispatch)
{ [ -n "$api" ] && [ -z "$(doc_of Deployment dispatch-worker)" ]; } || fail "layout all does not render one Deployment of Dispatch"
! grep -q 'DISPATCH_ROLES' <<<"$api" || fail "layout all sets DISPATCH_ROLES"
selects "$(doc_of Service dispatch)" "$api" || fail "layout all's Service does not select its pods"
jq -e '.layout == "all" and .deployments == [{name: "dispatch", roles: ["all"], replicas: 1, cpu: "16", memory: "32Gi", pools: {}}]' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not keep layout all"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"

# Each malformed layout flag is refused by name before anything is created.
for bad in "--layout both|--layout 'both' is not all" "--api-replicas 2|--api-replicas is only for --layout split" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_OUTBOX=2|sizes DISPATCH_POOL_SIZE_OUTBOX, a pool the api,rooms Deployment does not open" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_NOPE=2|holds 'DISPATCH_POOL_SIZE_NOPE=2', which is not SETTING=SIZE" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_SHARED=0|gives DISPATCH_POOL_SIZE_SHARED '0', not a whole number" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_SHARED=8,DISPATCH_POOL_SIZE_SHARED=9|gives DISPATCH_POOL_SIZE_SHARED twice" \
  "--layout split --worker-cpu 0|--worker-cpu '0' is not whole cores"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
done
pass "layout all still renders the one Deployment of every role with no roles setting, and every malformed layout flag is refused by name before anything is created"
}

part_layout_samples() {
# ---- the sampler streams every Dispatch pod, each line naming its Deployment ---------------------

# shellcheck disable=SC2030,SC2031 # cluster.sh's run state (LOADTEST_CLUSTER_ROOT, RUN_DIR) stays in this part's subshell
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  NS=$ns
  LOADTEST_CLUSTER_ROOT=$tmp/root-layout-samples
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run lt-20261028t120000-abcd
  mkdir -p "$RUN_DIR/tmp"
  write_pods 0
  split_pods
  out=$RUN_DIR/cgroup.jsonl
  FAKE_SAMPLE=1 sample_dispatch_loop dispatch "$out" &
  loop=$!
  # shellcheck disable=SC2329 # wait_for calls it by name
  sampled() { [ "$(jq -r 'select(.error == "") | .pod' "$out" 2>/dev/null | sort -u | wc -l)" -ge 3 ]; }
  wait_for "a good sample of each of the three Dispatch pods in $out" sampled
  kill "$loop" 2>/dev/null || true
  [ "$(jq -r 'select(.error == "") | "\(.pod) \(.deployment) \(.role) \(.container)"' "$out" | sort -u)" = "$(printf '%s\n' \
    'dispatch-a1 dispatch dispatch envoy-dispatch' 'dispatch-a2 dispatch dispatch envoy-dispatch' \
    'dispatch-worker-w1 dispatch-worker dispatch envoy-dispatch')" ] ||
    fail "the sampler's lines do not name each Dispatch pod's Deployment: $(jq -c 'select(.error == "")' "$out" | sort -u)"
  ! jq -e 'select(.error == "" and .pod == "dispatch-worker-w1" and .deployment != "dispatch-worker")' "$out" >/dev/null ||
    fail "a line of the worker pod names another Deployment"
)
pass "the sampler streams every Dispatch pod of every Deployment, the worker's among them, and each line names the pod's Deployment"
}

part_layout_json() {
# ---- replay-mix writes layout.json and puts it, with the cgroup samples, where judge-input reads --

replay_mix_setup "$tmp/root-layout-json" --layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi \
  --api-pools DISPATCH_POOL_SIZE_SHARED=48 --worker-cpu 4 --worker-memory 8Gi
split_pods
# A sample line the run's cgroup.jsonl holds, which the step's copy in the runner must hold too.
printf '{"at":"2026-12-20T10:00:00.000000Z","role":"dispatch","deployment":"dispatch-worker","pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,"throttled_usec":0,"cpu_max":"400000 100000","memory_current":1,"inactive_file":0,"memory_max":"max","error":""}\n' >>"$run_dir/cgroup.jsonl"
run_cluster replay-mix --namespace "$ns" lj --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on layout split exited $RC: $(cat "$tmp/out")"
jq -e '. == {layout: "split",
  deployments: [{name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48"}},
    {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {}}],
  pods: [{pod: "dispatch-a1", deployment: "dispatch", roles: ["api", "rooms"]}, {pod: "dispatch-a2", deployment: "dispatch", roles: ["api", "rooms"]},
    {pod: "dispatch-worker-w1", deployment: "dispatch-worker", roles: ["worker"]}]}' "$run_dir/steps/lj/layout.json" >/dev/null ||
  fail "layout.json does not give the layout, each Deployment and each pod's Deployment and roles: $(cat "$run_dir/steps/lj/layout.json" 2>/dev/null)"
cmp -s "$run_dir/steps/lj/layout.json" "$fake/runner/work/steps/lj/layout.json" || fail "layout.json did not reach the runner's step directory"
grep -qF '"pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,' "$fake/runner/work/steps/lj/cgroup.jsonl" 2>/dev/null ||
  fail "the run's cgroup samples did not reach the runner's step directory"
put=$(rline ':/work/steps/lj/layout.json'); judge=$(rline 'loadgen judge-input')
{ [ -n "$put" ] && [ -n "$judge" ] && ((put < judge)); } || fail "layout.json reached the runner after judge-input ran (put $put, judge-input $judge)"
# The listing in the run's log, read before the window's run: the Deployments, pods and endpoints of
# the run, each pod with its Deployment and api columns.
list=$(rline "get deployments,pods,endpoints -l dispatch-loadtest/run=$run -L dispatch-loadtest/deployment,dispatch-loadtest/api -o wide")
runat=$(rline 'run -source mix')
{ [ -n "$list" ] && [ -n "$runat" ] && ((list < runat)) &&
  grep -qxF "cluster.sh: replay-mix lj: the copy's Deployments, pods and Service endpoints at the window's start:" "$tmp/out" &&
  grep -qxF 'pod/dispatch-worker-w1 2/2 Running dispatch-worker false' "$tmp/out"; } ||
  fail "replay-mix did not log the copy's Deployments, pods and endpoints before the window's run (listing $list, run $runat): $(cat "$tmp/out")"
# The final stop scales each Deployment to 0 and waits on its own pods.
for dep in dispatch dispatch-worker; do
  { grep -q -- "scale deployment $dep --replicas 0" "$fake/kubectl.log" &&
    grep -qF -- "dispatch-loadtest/run=$run,dispatch-loadtest/deployment=$dep -o name" "$fake/kubectl.log"; } ||
    fail "replay-mix's final stop did not scale $dep to 0 and wait on its pods"
done
# --fleet runs builds as one Deployment of every role, so a split run refuses it.
run_cluster replay-mix --namespace "$ns" lf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --fleet "$commit_ok:1,dddddddddddddddddddddddddddddddddddddddd:1"
{ ((RC != 0)) && grep -qF -- '--fleet and --rollback-after-ddl run a build as one Deployment of every role' "$tmp/out"; } ||
  fail "replay-mix took --fleet on layout split: $(cat "$tmp/out")"
[ ! -d "$run_dir/steps/lf" ] || fail "the refused --fleet made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on layout split exited $RC: $(cat "$tmp/out")"
pass "replay-mix writes layout.json (the layout, each Deployment's roles, replicas, pod size and pool sizes, each pod's Deployment and roles), puts it and the cgroup samples in the runner's step directory before judge-input, logs the copy's Deployments, pods and endpoints at the window's start, stops each Deployment, and refuses --fleet on layout split"
}

part_stand_ins() {
# ---- the stand-ins: the answerer's, the model gateway's and the broker's on every run, the embedder on every replay-mix, each at a sample's time or the fallback the record's lack states

local sample=$tmp/chat-sample.json gateway=$tmp/gateway-sample.json big=$tmp/chat-sample-big.json broker_sample=$tmp/broker-sample.json
local embed_sample=$tmp/embed-sample.json start token dispatch want stub_at scale_at serve_at bad flags broker_token
local up_base=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy --legion-sample "$legion_sample")
# up's flags for each case below, which gives each stand-in its own answer-time flags.
local up_args=("${up_base[@]}" --broker-sample "$broker_sample" "${identity_no_record[@]}" "${file_store_no_record[@]}")
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, Dispatch'"'"'s request lines of the routes that call the broker", "lines": [' \
  '"time=2026-12-01T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/credential-requests status=200 elapsed_ms=156 db_ms=2 db_wait_ms=76 roster_wait_ms=0"]}' >"$broker_sample"
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, Dispatch'"'"'s meaning searches", "lines": [' \
  '"time=2026-12-01T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/search status=200 search_shape=meaning elapsed_ms=300 db_ms=40 db_wait_ms=0 roster_wait_ms=0"]}' >"$embed_sample"
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-12-01T10:00:00Z level=INFO msg=\"going: the short answer'"'"'s steps\" steps=\"model 0-900 drew 9000 spent 9100\""]}' >"$sample"
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, Dispatch'"'"'s container, the model aid runs", "lines": [' \
  '"time=2026-12-01T10:00:00Z level=INFO msg=\"dispatch: model aid run\" aid=rewrite run=r1 outcome=rewritten build=abc started=2026-12-01T09:59:56Z first_text_ms=3300 whole_ms=3300 refined_ms=0",' \
  '"time=2026-12-01T10:00:01Z level=INFO msg=\"dispatch: model aid run\" aid=define run=d1 outcome=defined build=abc started=2026-12-01T09:59:54Z first_text_ms=6900 whole_ms=6900 refined_ms=0"]}' >"$gateway"
# With --chat-sample and --gateway-sample, up starts loadgen stub-chat in the runner on the samples,
# which it puts there, with the run's throwaway token by file, behind the Service stub-chat, its
# certificate in ConfigMap stub-chat-cert, and every Dispatch render answers through it in the
# endpoint form and calls its Messages route for Rewrite and Define.
replay_mix_setup "$tmp/root-stand-ins" --chat-sample "$sample" --gateway-sample "$gateway"
start=$(grep '^stub-chat ' "$fake/runner-starts") || fail "up started no loadgen stub-chat in the runner"
[[ $start == *"/work/loadgen stub-chat -listen 0.0.0.0:8444 -host stub-chat.$ns.svc -cert-out /work/stub-chat/cert.pem -sample /work/stub-chat/sample.json -gateway-sample /work/stub-chat/gateway-sample.json -token-file /work/secrets/stub-chat."*"/stub-chat-token"* ]] ||
  fail "the answerer's stand-in is not loadgen stub-chat on the run's sample with its token by file: $start"
token=$(jq -r .secrets.stub_chat_token "$run_dir/state.json")
[[ $token =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway stub-chat token: $token"
grep -qE "^stub-chat stub-chat-token 600 700 $token\$" "$fake/runner-credentials" ||
  fail "the stand-in read no token of mode 600 in a directory of mode 700 holding the run's: $(grep stub-chat "$fake/runner-credentials")"
{ cmp -s "$sample" "$run_dir/tmp/chat-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/chat-sample.json [^ ]+:/work/stub-chat/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --chat-sample into the runner: $(grep -- '/work/stub-chat' "$fake/kubectl.log")"
{ cmp -s "$gateway" "$run_dir/tmp/gateway-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/gateway-sample.json [^ ]+:/work/stub-chat/gateway-sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --gateway-sample into the runner: $(grep -- '/work/stub-chat' "$fake/kubectl.log")"
jq -e '.stub_chat == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, Dispatch'"'"'s container", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-chat -describe's answer time of the sample: $(jq -c .stub_chat "$run_dir/state.json")"
grep -qF "the copy's Dispatch answers questions through loadgen stub-chat, its answer time drawn from 1 answers of production's on 2026-12-01" "$tmp/out" ||
  fail "up did not say the stand-in's answer time: $(grep -F stub-chat "$tmp/out")"
jq -e '.stub_model_gateway == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, Dispatch'"'"'s container, the model aid runs", answers: 2, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-chat -describe's answer time of the gateway sample: $(jq -c .stub_model_gateway "$run_dir/state.json")"
grep -qF "the copy's Dispatch rewrites and defines through loadgen stub-chat's Messages route in place of the model gateway, its answer time drawn from 2 answers of production's on 2026-12-01" "$tmp/out" ||
  fail "up did not say the gateway stand-in's answer time: $(grep -F stub-chat "$tmp/out")"
selects "$(doc_of Service stub-chat)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service stub-chat does not select the runner pod: $(doc_of Service stub-chat)"
{ grep -qF '"name": "stub-chat-cert"' "$fake/applied.yaml" && grep -qF 'Y2hhdA==' "$fake/applied.yaml"; } ||
  fail "the stand-in's certificate did not go into ConfigMap stub-chat-cert"
dispatch=$(doc_of Deployment dispatch)
for want in '- name: DISPATCH_ANSWERER|  value: endpoint' "- name: DISPATCH_CHAT_ENDPOINT|  value: https://stub-chat.$ns.svc:8444/models" \
  '- name: DISPATCH_CHAT_MODEL|  value: grok-4.7' '- name: DISPATCH_CHAT_TOKEN_FILE|  value: /var/run/secrets/stub-chat/token' \
  '- name: DISPATCH_MODEL_DEPLOYMENT_QUOTAS|  value: grok-4.7=1000000' '- name: SSL_CERT_DIR|  value: /var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store' \
  '- name: DISPATCH_REWRITE_DEFINE_MODEL_KIND|  value: anthropic' "- name: DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT|  value: https://stub-chat.$ns.svc:8444" \
  '- name: DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT|  value: claude-opus-5-5' '- name: DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE|  value: /var/run/secrets/stub-chat/token' \
  '- name: DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE|  value: "200000"'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not call the stand-in with ${want%%|*} ${want#*|}: $(grep -A1 -E 'DISPATCH_(ANSWERER|CHAT|MODEL|REWRITE_DEFINE)|SSL_CERT' <<<"$dispatch")"
done
! grep -qE 'DISPATCH_REWRITE_DEFINE_MODEL_(API_VERSION|SCOPE)' <<<"$dispatch" ||
  fail "the copy's Dispatch sets an api-version or a scope for Rewrite and Define's anthropic group, which production sets none of: $(grep -A1 DISPATCH_REWRITE_DEFINE <<<"$dispatch")"
{ grep -A2 -- '- name: stub-chat-cert' <<<"$dispatch" | grep -q 'name: stub-chat-cert' &&
  grep -A5 -- '- name: stub-chat-token' <<<"$dispatch" | grep -q 'key: STUB_CHAT_KEY'; } ||
  fail "the copy's Dispatch does not mount the stand-in's certificate and the run's token"
grep -qxF "  STUB_CHAT_KEY: $token" <<<"$(doc_of Secret dispatch-credentials)" ||
  fail "the run's Secret does not hold state.json's stub-chat token"
! grep -qF -- "$token" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the stub-chat token is on a recorded command line or in the output"

# The secrets broker's stand-in: loadgen stub-broker in the runner on --broker-sample, which up puts
# there, with the run's throwaway token by file, behind the Service stub-broker; every Dispatch
# render calls it with that token as its account token.
start=$(grep '^stub-broker ' "$fake/runner-starts") || fail "up started no loadgen stub-broker in the runner"
[[ $start == *"/work/loadgen stub-broker -listen 0.0.0.0:8781 -sample /work/stub-broker/sample.json -token-file /work/secrets/stub-broker."*"/stub-broker-token"* ]] ||
  fail "the broker's stand-in is not loadgen stub-broker on the run's sample with its token by file: $start"
broker_token=$(jq -r .secrets.stub_broker_token "$run_dir/state.json")
[[ $broker_token =~ ^[0-9a-f]{64}$ ]] && [ "$broker_token" != "$token" ] || fail "state.json holds no throwaway stub-broker token of its own: $broker_token"
grep -qE "^stub-broker stub-broker-token 600 700 $broker_token\$" "$fake/runner-credentials" ||
  fail "the broker's stand-in read no token of mode 600 in a directory of mode 700 holding the run's: $(grep stub-broker "$fake/runner-credentials")"
{ cmp -s "$broker_sample" "$run_dir/tmp/broker-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/broker-sample.json [^ ]+:/work/stub-broker/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --broker-sample into the runner: $(grep -- '/work/stub-broker' "$fake/kubectl.log")"
jq -e '.stub_broker == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, Dispatch'"'"'s request lines of the routes that call the broker", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-broker -describe's answer time of the sample: $(jq -c .stub_broker "$run_dir/state.json")"
grep -qxF "  STUB_BROKER_KEY: $broker_token" <<<"$(doc_of Secret dispatch-credentials)" ||
  fail "the run's Secret does not hold state.json's stub-broker token"
for want in "- name: DISPATCH_AGENT_SECRETS_URL|  value: http://stub-broker.$ns.svc:8781" '- name: DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE|  value: /var/run/secrets/stub-broker/token'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not call the broker's stand-in with ${want%%|*} ${want#*|}"
done
grep -A5 -- '- name: stub-broker-token' <<<"$dispatch" | grep -q 'key: STUB_BROKER_KEY' || fail "the copy's Dispatch does not mount the run's stub-broker token"
selects "$(doc_of Service stub-broker)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service stub-broker does not select the runner pod: $(doc_of Service stub-broker)"
! grep -qF -- "$broker_token" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the stub-broker token is on a recorded command line or in the output"

# Every replay-mix starts the stub embedder from its start, at --embed-no-record's fallback or on
# --embed-sample, and each step's stand-ins.json names every stand-in the run started with its
# answer time: the answerer's and the model gateway's samples, the sign-in stand-in's fallback, the
# broker's sample, the embedder's fallback, the Legion daemons' sample and the file store's
# fallback, each with what it served in the window.
run_cluster replay-mix --namespace "$ns" si --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
jq -e --slurpfile st "$run_dir/state.json" 'map_values(del(.served)) == {chat: $st[0].stub_chat, model_gateway: $st[0].stub_model_gateway, identity: $st[0].stub_identity,
    secrets_broker: $st[0].stub_broker,
    embed: {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day"},
    legion: $st[0].stub_legion, file_store: $st[0].stub_file_store}
  and .model_gateway.answer_time == "sample" and .secrets_broker.answer_time == "sample" and .identity.answer_time == "fallback"
  and ([.[].served] | all(. == {alive: true, answered: 10, refused: 0}))' \
  "$run_dir/steps/si/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name each stand-in's answer time and what it served: $(cat "$run_dir/steps/si/stand-ins.json" 2>/dev/null)"
start=$(grep '^stub-embed-si ' "$fake/runner-starts") || fail "replay-mix started no stub embedder"
[[ $start == *" -cert-out /work/stub-embed/si/cert.pem -no-record no record of production's embedding calls holds the test's day -latency 250ms -key-file "* ]] ||
  fail "the stub embedder does not answer at --embed-no-record's fallback with its words: $start"
grep -qE -- "^-n $ns cp $run_dir/steps/si/stand-ins.json [^ ]+:/work/steps/si/stand-ins.json " "$fake/kubectl.log" ||
  fail "replay-mix did not put stand-ins.json into the runner's step directory"
grep -q 'job-files .* rollout.json stand-ins.json ' "$fake/kubectl.log" || fail "replay-mix did not ship stand-ins.json with the step's files"
run_cluster replay-mix --namespace "$ns" se --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-sample "$embed_sample"
((RC == 0)) || fail "replay-mix --embed-sample exited $RC: $(cat "$tmp/out")"
start=$(grep '^stub-embed-se ' "$fake/runner-starts") || fail "replay-mix --embed-sample started no stub embedder"
[[ $start == *" -cert-out /work/stub-embed/se/cert.pem -sample /work/stub-embed/se/sample.json -key-file "* ]] ||
  fail "the stub embedder does not answer on the run's --embed-sample: $start"
grep -qE -- "^-n $ns cp $embed_sample [^ ]+:/work/stub-embed/se/sample.json " "$fake/kubectl.log" || fail "replay-mix did not put --embed-sample into the runner"
jq -e '.embed == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, Dispatch'"'"'s meaning searches", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4,
    served: {alive: true, answered: 10, refused: 0}}' \
  "$run_dir/steps/se/stand-ins.json" >/dev/null || fail "the step's stand-ins.json does not name the embedder's sample: $(cat "$run_dir/steps/se/stand-ins.json" 2>/dev/null)"
# A replay-mix with neither embedder flag, both, a fallback of no time or none, or a time beside a
# sample is refused by name before it makes its step.
for bad in "|give --embed-sample FILE, a sample of production's record of the named day, or --embed-no-record WHY" \
  "--embed-sample $embed_sample --embed-no-record none|--embed-sample and --embed-no-record were both given" \
  "--embed-no-record none --stub-embed-latency 0|--stub-embed-latency '0' is not a whole number of ms or s above 0" \
  "--embed-no-record none --stub-embed-latency 0s|--stub-embed-latency '0s' is not a whole number of ms or s above 0" \
  "--embed-no-record none|--embed-no-record needs --stub-embed-latency <duration>" \
  "--embed-sample $embed_sample --stub-embed-latency 250ms|--stub-embed-latency is the stub embedder's fallback where production's record lacks the day"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" sx --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took '${bad%%|*}', or refused it otherwise than '${bad#*|}': $(tail -n 3 "$tmp/out")"
done
[ ! -d "$run_dir/steps/sx" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the stand-ins' replay-mix exited $RC: $(cat "$tmp/out")"

# Where production's record lacks the day, each stand-in answers after loadgen's fallback, for the
# words --<name>-no-record gives, which state.json keeps, and each serves before the copy's
# Dispatch first starts.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-ins-fallback
run_cluster up "${up_base[@]}" "${stand_in_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with no sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep '^stub-chat ' "$fake/runner-starts") || fail "up with no sample started no loadgen stub-chat"
[[ $start == *" -cert-out /work/stub-chat/cert.pem -no-record the test's answerer has no record of the day -latency 1s -gateway-no-record the test's model gateway has no record of the day -gateway-latency 5s -token-file /work/secrets/stub-chat."* ]] ||
  fail "the stand-in given no sample does not answer after loadgen's fallbacks for --chat-no-record's and --gateway-no-record's words: $start"
start=$(grep '^stub-broker ' "$fake/runner-starts") || fail "up with no sample started no loadgen stub-broker"
[[ $start == *" -listen 0.0.0.0:8781 -no-record the test's broker has no record of the day -latency 1s -token-file /work/secrets/stub-broker."* ]] ||
  fail "the broker's stand-in given no sample does not answer after loadgen's fallback for --broker-no-record's words: $start"
jq -e '.stub_chat == {answer_time: "fallback", latency: "1s", why: "the test'"'"'s answerer has no record of the day"}
  and .stub_model_gateway == {answer_time: "fallback", latency: "5s", why: "the test'"'"'s model gateway has no record of the day"}
  and .stub_broker == {answer_time: "fallback", latency: "1s", why: "the test'"'"'s broker has no record of the day"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the fallbacks' answer times with the no-record words: $(jq -c '{stub_chat, stub_model_gateway, stub_broker}' "$run_dir/state.json")"
stub_at=$(grep -n -m1 'cat /work/stub-chat/cert.pem' "$fake/kubectl.log" | cut -d: -f1)
serve_at=$(grep -n -m1 'grep -qF loadgen stub-broker: serving' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$stub_at" ] && [ -n "$serve_at" ] && [ -n "$scale_at" ] && ((stub_at < scale_at && serve_at < scale_at)); } ||
  fail "the stand-ins were not seen serving before the copy's Dispatch started (stub-chat's certificate $stub_at, stub-broker's line $serve_at, scale $scale_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with no sample exited $RC: $(cat "$tmp/out")"
pass "up starts loadgen stub-chat and loadgen stub-broker in the runner on every run before the copy's Dispatch, each with the run's own token by file and serving first (stub-chat's certificate in ConfigMap stub-chat-cert, stub-broker's line that it serves); the copy's Dispatch answers through stub-chat and calls stub-broker as its secrets broker; every replay-mix starts the stub embedder; each stand-in answers on its sample, which up or replay-mix puts into the runner, or after loadgen's fallback for the no-record words, which state.json keeps and each step's stand-ins.json names; a replay-mix given neither embedder flag or both, or a fallback of no time, is refused by name"
}

part_stand_ins_refusals() {
# ---- the stand-ins' refusals: a stand-in that never serves, and each stand-in's answer-time flags

local sample=$tmp/chat-sample.json gateway=$tmp/gateway-sample.json big=$tmp/chat-sample-big.json bad flags
local base=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${identity_no_record[@]}" "${file_store_no_record[@]}")
echo '{"day": "2026-12-01", "source": "a test", "lines": ["chat"]}' >"$sample"
echo '{"day": "2026-12-01", "source": "a test", "lines": ["gateway"]}' >"$gateway"
# A stand-in that never takes its port, so writes no certificate or no line that it serves, stops
# up before any Dispatch pod starts.
for bad in "stub-chat|up: the answerer's stand-in wrote no certificate to /work/stub-chat/cert.pem within 120 s" \
  "stub-identity|up: the sign-in stand-in wrote no certificate to /work/stub-identity/cert.pem within 120 s" \
  "stub-broker|up: the secrets broker's stand-in did not serve within 120 s"; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-in-down
  FAKE_STAND_IN_DOWN=${bad%%|*} run_cluster up "${base[@]}" "${other_stand_in_args[@]}" --dispatch-commit "$commit_ok"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up went on past a ${bad%%|*} that never served: exit $RC: $(tail -n 3 "$tmp/out")"
  ! grep -q 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "up started the copy's Dispatch with a ${bad%%|*} that never served"
  run_cluster down --namespace "$ns" >/dev/null 2>&1 || true
done

# Each stand-in needs a sample, or the words that state production's record lacks the day, and not
# both; a sample that is no file, one over 1 MiB, one loadgen refuses, and a merge window's flags
# beside no GitHub fake are each refused by name before anything is taken.
head -c 1048577 /dev/zero | tr '\0' x >"$big"
for bad in "--gateway-no-record none --broker-no-record none|up: give --chat-sample FILE, a sample of production's record of the named day, or --chat-no-record WHY" \
  "--chat-no-record none --broker-no-record none|up: give --gateway-sample FILE" \
  "--chat-no-record none --gateway-no-record none|up: give --broker-sample FILE" \
  "--chat-sample $sample --chat-no-record none --gateway-no-record none --broker-no-record none|up: --chat-sample and --chat-no-record were both given" \
  "--chat-sample $tmp/no-such-sample.json --gateway-no-record none --broker-no-record none|is not a file" \
  "--chat-sample $big --gateway-no-record none --broker-no-record none|over the ConfigMap's 1 MiB" \
  "--chat-sample $sample --gateway-no-record none --broker-no-record none|loadgen stub-chat refused --chat-sample" \
  "--chat-no-record none --gateway-sample $tmp/no-such-sample.json --broker-no-record none|--gateway-sample '$tmp/no-such-sample.json' is not a file" \
  "--chat-no-record none --gateway-sample $big --broker-no-record none|--gateway-sample '$big' is 1048577 bytes, over the ConfigMap's 1 MiB" \
  "--chat-no-record none --gateway-sample $gateway --broker-no-record none|loadgen stub-chat refused --chat-no-record 'none' --gateway-sample" \
  "--chat-no-record none --gateway-no-record none --broker-sample $big|--broker-sample '$big' is 1048577 bytes, over the ConfigMap's 1 MiB" \
  "--chat-no-record no\"record --gateway-no-record none --broker-no-record none|up: --chat-no-record 'no\"record' holds a quote, a backslash, |, & or a control character, or is over 200 characters" \
  "--chat-no-record none --gateway-no-record none --broker-no-record none --merge-window-no-record none|only for a run that names the GitHub fake"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  FAKE_LOADGEN_FAIL=stub-chat run_cluster up "${base[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
  [ ! -f "$fake/lock.json" ] || fail "up refused ${bad%%|*} after it took the lock"
done
pass "a stand-in that never serves stops up before the copy's Dispatch starts; a stand-in given neither a sample nor the no-record words, or both, a sample that is no file, over 1 MiB or refused by loadgen, words a manifest cannot carry, and a merge window's flags beside no fake are refused by name before the lock"
}

part_sign_in() {
# ---- the copy's Google sign-in: production's settings, Google's host the stand-in's in the Dispatch pods alone

local sample=$tmp/identity-sample.json big=$tmp/identity-sample-big.json start secret dispatch runner_doc want stub_at scale_at aliased bad
# up's flags but the sign-in stand-in's, which each case below gives.
local up_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${other_stand_in_args[@]}" "${file_store_no_record[@]}")
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-12-01T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/auth/callback path=/auth/callback caller_kind=user caller=a@example.com status=302 elapsed_ms=300 bytes=0"]}' >"$sample"
# With --identity-sample, up starts loadgen stub-identity in the runner on the sample, for the
# client and domain the copy's Dispatch names, with the run's client secret by file.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sign-in
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --identity-sample "$sample"
((RC == 0)) || fail "up with --identity-sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep '^stub-identity ' "$fake/runner-starts") || fail "up started no loadgen stub-identity in the runner"
[[ $start == *"/work/loadgen stub-identity -listen 0.0.0.0:8445 -host stub-identity.$ns.svc -host 127.0.0.1 -client-id dispatch-copy -domain example.com -cert-out /work/stub-identity/cert.pem -sample /work/stub-identity/sample.json -client-secret-file /work/secrets/stub-identity."*"/sign-in-client-secret"* ]] ||
  fail "the sign-in stand-in is not loadgen stub-identity on the run's sample, for the copy's client and domain, with its secret by file: $start"
secret=$(jq -r .secrets.sign_in_client_secret "$run_dir/state.json")
[[ $secret =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway sign-in client secret: $secret"
grep -qE "^stub-identity sign-in-client-secret 600 700 $secret\$" "$fake/runner-credentials" ||
  fail "the stand-in read no client secret of mode 600 in a directory of mode 700 holding the run's: $(grep stub-identity "$fake/runner-credentials")"
{ cmp -s "$sample" "$run_dir/tmp/identity-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/identity-sample.json [^ ]+:/work/stub-identity/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --identity-sample into the runner: $(grep -- '/work/stub-identity' "$fake/kubectl.log")"
jq -e '.stub_identity == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, Dispatch'"'"'s container", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-identity -describe's answer time of the sample: $(jq -c .stub_identity "$run_dir/state.json")"
# Its Service selects the runner on the issuer's https port and its own, and its cluster IP is
# what every Dispatch render resolves Google's host to.
selects "$(doc_of Service stub-identity)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$(jq -r .run "$run_dir/state.json")")" ||
  fail "the Service stub-identity does not select the runner pod: $(doc_of Service stub-identity)"
{ grep -qzF $'      port: 443\n      targetPort: 8445\n' <<<"$(doc_of Service stub-identity)" &&
  grep -qzF $'      port: 8445\n      targetPort: 8445\n' <<<"$(doc_of Service stub-identity)"; } ||
  fail "the Service stub-identity does not serve 443 and 8445 on the stand-in's 8445: $(doc_of Service stub-identity)"
jq -e '.sign_in_issuer_ip == "10.96.0.77"' "$run_dir/state.json" >/dev/null || fail "state.json does not keep Service stub-identity's cluster IP: $(jq -c .sign_in_issuer_ip "$run_dir/state.json")"
dispatch=$(doc_of Deployment dispatch)
grep -qzF $'      hostAliases:\n        - ip: "10.96.0.77"\n          hostnames: [accounts.google.com]\n' <<<"$dispatch" ||
  fail "the copy's Dispatch pods do not resolve accounts.google.com to the stand-in's cluster IP: $(grep -A2 hostAliases <<<"$dispatch")"
# No other workload of the namespace resolves a host to the stand-in: of every document the run
# applied or created, the Dispatch Deployments alone carry host aliases.
aliased=$(awk '/^---$/ { if (a && !(d && k)) print n; a = d = k = 0; n = ""; next } /^kind: Deployment$/ { k = 1 } /^  name: / && n == "" { n = $2 }
  /- name: envoy-dispatch$/ { d = 1 } /^ *hostAliases:$/ { a = 1 } END { if (a && !(d && k)) print n }' "$fake/applied.yaml" "$fake/created.yaml" "$fake/jobs.yaml" 2>/dev/null || true)
[ -z "$aliased" ] || fail "objects other than the Dispatch Deployments carry host aliases: $aliased"
# Production's sign-in settings, with no header identity, the stand-in's certificate beside
# stub-chat's in SSL_CERT_DIR, and the run's client secret from the run's Secret, never on a
# command line or in the output.
for want in '- name: DISPATCH_SIGNIN_ISSUER|  value: https://accounts.google.com' '- name: DISPATCH_SIGNIN_CLIENT_ID|  value: dispatch-copy' \
  '- name: DISPATCH_SIGNIN_DOMAIN|  value: example.com' '- name: SSL_CERT_DIR|  value: /var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not sign people in with ${want%%|*} ${want#*|}: $(grep -A1 -E 'DISPATCH_SIGNIN|SSL_CERT' <<<"$dispatch")"
done
grep -A4 -- '- name: DISPATCH_SIGNIN_CLIENT_SECRET' <<<"$dispatch" | grep -q 'key: SIGN_IN_CLIENT_SECRET' ||
  fail "the copy's Dispatch does not read its sign-in client secret from the run's Secret"
! grep -qE 'DISPATCH_IDENTITY' <<<"$dispatch" || fail "the copy's Dispatch still names a person from a header: $(grep -A1 DISPATCH_IDENTITY <<<"$dispatch")"
grep -qxF "  SIGN_IN_CLIENT_SECRET: $secret" <<<"$(doc_of Secret dispatch-credentials)" ||
  fail "the run's Secret does not hold state.json's sign-in client secret"
! grep -qF -- "$secret" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the sign-in client secret is on a recorded command line or in the output"
{ grep -A2 -- '- name: stub-identity-cert' <<<"$dispatch" | grep -q 'mountPath: /var/run/stub-identity' &&
  grep -qF '"name": "stub-identity-cert"' "$fake/applied.yaml" && grep -qF 'aWRlbnRpdHk=' "$fake/applied.yaml"; } ||
  fail "the stand-in's certificate did not go into ConfigMap stub-identity-cert, mounted where SSL_CERT_DIR names"
# The runner's people sign in through the stand-in in their own pod, on loopback, trusting its
# certificate.
runner_doc=$(doc_of Job runner "$fake/created.yaml")
for want in "- name: LOADTEST_SIGN_IN_ISSUER|  value: https://127.0.0.1:8445" '- name: LOADTEST_SIGN_IN_ROOTS|  value: /work/stub-identity/cert.pem'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$runner_doc" | grep -qxF -- "            ${want#*|}" ||
    fail "the runner does not sign its people in with ${want%%|*} ${want#*|}: $(grep -A1 LOADTEST_SIGN_IN <<<"$runner_doc")"
done
# The stand-in's Service precedes every Dispatch render, and its certificate is read before the
# copy's Dispatch starts.
[ "$(grep -n -m1 '^# stub-identity.yaml:' "$fake/applies-ok.log" | cut -d: -f1)" -lt "$(grep -n -m1 '^# dispatch.yaml:' "$fake/applies-ok.log" | cut -d: -f1)" ] ||
  fail "up applied a Dispatch render before Service stub-identity: $(cat "$fake/applies-ok.log")"
stub_at=$(grep -n -m1 'cat /work/stub-identity/cert.pem' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$stub_at" ] && [ -n "$scale_at" ] && ((stub_at < scale_at)); } ||
  fail "the sign-in stand-in's certificate was not read before the copy's Dispatch started (certificate $stub_at, scale $scale_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with --identity-sample exited $RC: $(cat "$tmp/out")"

# Where production's record lacks the day, the stand-in answers after loadgen's fallback for the
# words --identity-no-record gives, which state.json keeps.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sign-in-fallback
run_cluster up "${up_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with --identity-no-record exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
[[ $(grep '^stub-identity ' "$fake/runner-starts") == *" -cert-out /work/stub-identity/cert.pem -no-record the test's sign-in has no record of the day -latency 1s -client-secret-file "* ]] ||
  fail "the sign-in stand-in given --identity-no-record does not answer after loadgen's fallback for its words: $(grep '^stub-identity ' "$fake/runner-starts")"
jq -e '.stub_identity == {answer_time: "fallback", latency: "1s", why: "the test'"'"'s sign-in has no record of the day"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the sign-in stand-in's fallback: $(jq -c .stub_identity "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with --identity-no-record exited $RC: $(cat "$tmp/out")"

# Neither a sample nor the words, both, a sample over 1 MiB, and one loadgen refuses, are refused
# by name before anything is taken; a Service with no cluster IP stops up before any Dispatch
# renders.
head -c 1048577 /dev/zero | tr '\0' x >"$big"
for bad in "|give --identity-sample FILE, a sample of production's record of the named day, or --identity-no-record WHY" \
  "--identity-sample $sample --identity-no-record none|--identity-sample and --identity-no-record were both given" \
  "--identity-sample $big|--identity-sample '$big' is 1048577 bytes, over the ConfigMap's 1 MiB" "--identity-sample $sample|loadgen stub-identity refused --identity-sample"; do
  reset_fake
  # shellcheck disable=SC2086 # the flag and its value are two words
  FAKE_LOADGEN_FAIL=stub-identity run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" ${bad%%|*}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
  [ ! -f "$fake/lock.json" ] || fail "up refused ${bad%%|*} after it took the lock"
done
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sign-in-no-ip
FAKE_STUB_IDENTITY_IP=None run_cluster up "${up_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok"
{ ((RC != 0)) && grep -qF "Service stub-identity has no cluster IP the Dispatch pods can resolve accounts.google.com to: 'None'" "$tmp/out"; } ||
  fail "up went on, or stopped otherwise, with Service stub-identity holding no cluster IP: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^# dispatch.yaml:' "$fake/applies-ok.log" 2>/dev/null || fail "up rendered the copy's Dispatch with no cluster IP for Google's host"
pass "up places Service stub-identity before any Dispatch render and keeps its cluster IP, which each Dispatch Deployment's pods alone resolve accounts.google.com to; it starts loadgen stub-identity in the runner for the copy's client and domain with the run's client secret by file, before the copy's Dispatch, its certificate in ConfigMap stub-identity-cert beside stub-chat's in SSL_CERT_DIR; the copy's Dispatch takes production's DISPATCH_SIGNIN_* settings and no header identity, the runner signs its people in through the stand-in, the stand-in answers on --identity-sample or, with --identity-no-record, after loadgen's fallback for its words; neither or both, a sample over 1 MiB or refused by loadgen, and a Service with no cluster IP, are refused"
}

part_stand_ins_legion_file_store() {
# ---- the Legion daemons' and the file store's stand-ins, and what every stand-in served in the window

local start state account tokens dispatch want rewrite_at legion_at bg_at served_at run_at bad big=$tmp/legion-sample-big.json
# up starts the file store's stand-in in the runner on its stated fallback, its throwaway service
# account of the copy's own universe in Secret stub-file-store-account and its certificate in
# ConfigMap stub-file-store-cert, and keeps a bearer of each project of the Legion sample in
# Secret stub-legion-tokens; every Dispatch render reaches both.
replay_mix_setup "$tmp/root-stand-ins-legion"
state=$run_dir/state.json
start=$(grep '^stub-file-store ' "$fake/runner-starts") || fail "up started no loadgen stub-file-store in the runner"
[[ $start == *"/work/loadgen stub-file-store -listen 0.0.0.0:8446 -host storage.$ns.svc.cluster.local -cert-out /work/stub-file-store/cert.pem -bucket dispatch-copy-files -account dispatch-copy@loadtest.invalid -sizes /work/stub-file-store/sizes.json -no-record $file_store_why -latency 1s" ]] ||
  fail "the file store's stand-in is not loadgen stub-file-store on the run's bucket, account, sizes and stated fallback: $start"
jq -e --arg w "$file_store_why" '.stub_file_store == {answer_time: "fallback", latency: "1s", why: $w}' "$state" >/dev/null ||
  fail "state.json does not keep the file store's stated fallback: $(jq -c .stub_file_store "$state")"
account=$(jq -c .secrets.file_store_account "$state")
jq -e --arg u "$ns.svc.cluster.local" '.type == "service_account" and .client_email == "dispatch-copy@loadtest.invalid" and .universe_domain == $u
  and (.private_key | startswith("-----BEGIN" + " PRIVATE KEY-----"))' <<<"$account" >/dev/null ||
  fail "state.json holds no throwaway service account of the copy's universe: $(jq -c 'del(.private_key)' <<<"$account")"
grep -qF "\"account.json\": \"$(jq -r 'tojson | @base64' <<<"$account")\"" "$fake/applied.yaml" ||
  fail "Secret stub-file-store-account does not hold state.json's service account"
! grep -qF 'PRIVATE KEY' "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the service account's key is on a recorded command line or in the output"
{ grep -qF '"name": "stub-file-store-cert"' "$fake/applied.yaml" && grep -qF 'c3RvcmU=' "$fake/applied.yaml"; } ||
  fail "the file store's stand-in's certificate did not go into ConfigMap stub-file-store-cert"
selects "$(doc_of Service storage)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service storage does not select the runner pod: $(doc_of Service storage)"
jq -e '.stub_legion == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, Dispatch'"'"'s container", answers: 2, p50_seconds: 1.2, p95_seconds: 2.4}
  and ([.stub_legion_projects[].project] == ["LGA", "LGB"])' "$state" >/dev/null ||
  fail "state.json does not keep loadgen stub-legion -describe's answer time and projects: $(jq -c '{stub_legion, stub_legion_projects}' "$state")"
tokens=$(jq -c .secrets.stub_legion_tokens "$state")
jq -e '(keys == ["LGA", "LGB"]) and (map_values(test("^[0-9a-f]{64}$")) | all) and (.LGA != .LGB)' <<<"$tokens" >/dev/null ||
  fail "state.json holds no throwaway bearer of its own for each project of the sample: $tokens"
grep -qF "\"LGA\": \"$(jq -r '.LGA | @base64' <<<"$tokens")\"" "$fake/applied.yaml" ||
  fail "Secret stub-legion-tokens does not hold the run's bearer of each project"
! grep -qF -- "$(jq -r .LGA <<<"$tokens")" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "a Legion bearer is on a recorded command line or in the output"
dispatch=$(doc_of Deployment dispatch)
for want in '- name: DISPATCH_FILE_STORE_BUCKET|  value: gs://dispatch-copy-files' "- name: GOOGLE_CLOUD_UNIVERSE_DOMAIN|  value: $ns.svc.cluster.local" \
  '- name: GOOGLE_APPLICATION_CREDENTIALS|  value: /var/run/secrets/stub-file-store/account.json' \
  '- name: SSL_CERT_DIR|  value: /var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store' '- name: DISPATCH_LEGION_STATE_TOKEN_DIR|  value: /var/run/secrets/legion-state'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not reach the stand-ins with ${want%%|*} ${want#*|}"
done
grep -qxF "            - {name: DISPATCH_LEGION_STATE_TOKEN_URLS, value: \"LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782\"}" <<<"$dispatch" ||
  fail "the copy's Dispatch binds no project's bearer to the Legion stand-in: $(grep LEGION <<<"$dispatch")"

# replay-mix gives each version whose row holds no bytes the stream's sum, starts the Legion
# stand-in on the sample with the run's bearers by file, publishing the multiple, names it in each
# project's Legion setting through Dispatch's own route as a signed-in person (loadgen
# legion-settings in the runner), all before the window's first count; reads what every stand-in
# served before and after loadgen run; and stops the Legion stand-in.
run_cluster replay-mix --namespace "$ns" lf --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
grep -qE '^file-store-rewrite-lf .*/work/loadgen file-store-rewrite -pg-file /work/secrets/[^ ]+/pg-url -sizes-out /work/stub-file-store/sizes.json' "$fake/runner-starts" ||
  fail "replay-mix ran no loadgen file-store-rewrite on the copy's DSN into the stand-in's sizes: $(grep file-store-rewrite "$fake/runner-starts")"
start=$(grep '^stub-legion-lf ' "$fake/runner-starts") || fail "replay-mix started no loadgen stub-legion"
[[ $start == *"/work/loadgen stub-legion -listen 0.0.0.0:8782 -sample /work/stub-legion/sample.json -token-file /work/secrets/stub-legion-lf."*"/stub-legion-tokens -nats nats://nats.$ns.svc:4222 -multiple 10 -dispatch-url http://dispatch.$ns.svc:8766" ]] ||
  fail "the Legion stand-in is not loadgen stub-legion on the sample, the run's bearers by file, the copy's NATS and the run's multiple: $start"
grep -qxF "stub-legion-lf stub-legion-tokens 600 700 $tokens" "$fake/runner-credentials" ||
  fail "the Legion stand-in read no file of mode 600 in a directory of mode 700 holding the run's bearers: $(grep stub-legion "$fake/runner-credentials")"
{ cmp -s "$legion_sample" "$run_dir/tmp/legion-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/legion-sample.json [^ ]+:/work/stub-legion/sample.json " "$fake/kubectl.log"; } ||
  fail "replay-mix did not put the run's --legion-sample into the runner"
grep -qF "/work/loadgen legion-settings -dispatch-url http://dispatch.$ns.svc:8766 -state-url http://stub-legion.$ns.svc:8782 -person loadgen-legion -projects LGA,LGB" "$fake/legion-settings-runs" ||
  fail "replay-mix did not name the Legion stand-in in each project's Legion setting through loadgen legion-settings: $(cat "$fake/legion-settings-runs" 2>/dev/null)"
rewrite_at=$(rline 'file-store-rewrite -pg-file') legion_at=$(rline 'stub-legion -listen') settings_at=$(rline 'loadgen legion-settings') bg_at=$(rline 'background -phase start')
served_at=$(rline "storage.$ns.svc.cluster.local/loadgen/served") run_at=$(rline 'run -source mix')
{ [ -n "$rewrite_at" ] && [ -n "$legion_at" ] && [ -n "$settings_at" ] && [ -n "$bg_at" ] && [ -n "$served_at" ] && [ -n "$run_at" ] &&
  ((rewrite_at < legion_at && legion_at < settings_at && settings_at < bg_at && bg_at < served_at && served_at < run_at)); } ||
  fail "replay-mix's order is not the rewrite, the Legion stand-in, its settings, the first count, the served read and the run (lines $rewrite_at $legion_at $settings_at $bg_at $served_at $run_at)"
(($(grep -c "storage.$ns.svc.cluster.local/loadgen/served" "$fake/kubectl.log") == 2)) || fail "replay-mix did not read what the file store served once before and once after the run"
grep -qx 'stub-legion-lf' "$fake/runner-stops" || fail "replay-mix did not stop the Legion stand-in: $(cat "$fake/runner-stops" 2>/dev/null)"
jq -e --slurpfile st "$state" '.legion == $st[0].stub_legion + {served: {alive: true, answered: 10, refused: 0}}
  and .file_store == $st[0].stub_file_store + {served: {alive: true, answered: 10, refused: 0}}
  and .chat.served == {alive: true, answered: 10, refused: 0}' "$run_dir/steps/lf/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name the Legion and file store stand-ins and what each served: $(cat "$run_dir/steps/lf/stand-ins.json")"

# What a stand-in served is the difference of its two reads: its refusals, and alive false with no
# count where a read did not reach it.
FAKE_SERVED_REFUSED=2 FAKE_SERVED_DOWN=stub-chat run_cluster replay-mix --namespace "$ns" lg --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a stand-in not reached exited $RC: $(cat "$tmp/out")"
jq -e '.file_store.served == {alive: true, answered: 10, refused: 2} and .chat.served == {alive: false, answered: 0, refused: 0}
  and .model_gateway.served == {alive: false, answered: 0, refused: 0}' "$run_dir/steps/lg/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not count the file store's refusals and mark the stand-in it could not reach: $(cat "$run_dir/steps/lg/stand-ins.json")"
# A setting Dispatch refuses stops the run before its window, naming legion-settings.
FAKE_LEGION_SETTINGS_FAIL=1 run_cluster replay-mix --namespace "$ns" lh --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'loadgen legion-settings did not name the Legion daemons'"'"' stand-in in each project'"'"'s Legion setting' "$tmp/out"; } ||
  fail "replay-mix went on past a refused Legion setting: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^replay-mix-lh ' "$fake/runner-starts" || fail "replay-mix ran the window after a refused Legion setting"
# A rewrite that fails stops the run before its window.
FAKE_RC_FAIL_JOB=file-store-rewrite-li run_cluster replay-mix --namespace "$ns" li --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'loadgen file-store-rewrite ended with 1' "$tmp/out"; } || fail "replay-mix went on past a failed file-store-rewrite: exit $RC"
! grep -q '^replay-mix-li ' "$fake/runner-starts" || fail "replay-mix ran the window after a failed file-store-rewrite"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the stand-ins' replay-mix exited $RC: $(cat "$tmp/out")"

# The file store's stand-in serves before the copy's Dispatch first starts; a run brought up with no
# --legion-sample starts no Legion stand-in, binds no bearer, and its replay-mix is refused before
# anything changes.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-ins-no-legion
run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with no --legion-sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep -n -m1 'cat /work/stub-file-store/cert.pem' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$start" ] && [ -n "$run_at" ] && ((start < run_at)); } ||
  fail "the file store's certificate was not read before the copy's Dispatch started (certificate $start, scale $run_at)"
jq -e '.stub_legion == null and .secrets.stub_legion_tokens == null' "$run_dir/state.json" >/dev/null || fail "up with no --legion-sample recorded a Legion stand-in"
! grep -qF '"name": "stub-legion-tokens"' "$fake/applied.yaml" || fail "up with no --legion-sample applied Secret stub-legion-tokens"
! grep -qF DISPATCH_LEGION_STATE_TOKEN_URLS <<<"$(doc_of Deployment dispatch)" || fail "up with no --legion-sample bound a Legion bearer"
bg_at=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" ln --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'was brought up with no --legion-sample' "$tmp/out"; } || fail "replay-mix ran on a run with no --legion-sample: exit $RC"
! awk -v b="$bg_at" 'NR > b' "$fake/kubectl.log" | grep -qE "^-n $ns (create|apply|scale) " || fail "replay-mix changed the copy before refusing a run with no --legion-sample"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with no --legion-sample exited $RC: $(cat "$tmp/out")"

# up and tenfold refuse each bad flag by name before anything is taken.
head -c 1048577 /dev/zero | tr '\0' x >"$big"
for bad in "--file-store-no-record|--file-store-no-record WHY is required" "--file-store-latency 0|--file-store-latency '0' is not a time above 0" \
  "--legion-sample $big|--legion-sample '$big' is 1048577 bytes" "--legion-sample $tmp/no-such-sample.json|--legion-sample '$tmp/no-such-sample.json' is not a file"; do
  reset_fake
  if [ "${bad%%|*}" = --file-store-no-record ]; then
    run_cluster up "${up_args[@]:0:8}" "${other_stand_in_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok"
  else
    # shellcheck disable=SC2086 # the flag and its value are two words
    run_cluster up "${up_args[@]:0:8}" "${stand_in_args[@]}" --dispatch-commit "$commit_ok" ${bad%%|*}
  fi
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
  [ ! -f "$fake/lock.json" ] || fail "up refused ${bad%%|*} after it took the lock"
done
reset_fake
run_cluster tenfold --namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'tenfold: --legion-sample FILE is required' "$tmp/out"; } || fail "tenfold took a run with no --legion-sample: exit $RC"
no_create || fail "tenfold created something before refusing a run with no --legion-sample"
pass "up starts loadgen stub-file-store in the runner on every run before the copy's Dispatch, on its stated fallback, with a throwaway service account of the copy's own universe and its certificate in their objects, and every Dispatch render reaches it; with --legion-sample it keeps a bearer of each project, bound to the Legion stand-in alone; replay-mix rewrites the versions whose rows hold no bytes, starts loadgen stub-legion on the sample and the run's bearers at its multiple, names it in each project's Legion setting as a signed-in person (loadgen legion-settings) before the window's first count, reads what every stand-in served before and after the run into stand-ins.json (refusals counted, a stand-in not reached alive false), stops the Legion stand-in, stops on a refused setting and on a failed rewrite, and is refused on a run with no --legion-sample; up and tenfold refuse a missing or bad flag before anything is taken"
}

part_background() {
# ---- the background work: counted at the window's start and end, raised at a multiple -----------

local key start end_ stub run_at pgstop stub_at roll_at bg_at dep want bad flags
replay_mix_setup "$tmp/root-background"
# Every run counts each loop's owed work at the window's start and end, at multiple 1, and embeds
# through the stub embedder.
run_cluster replay-mix --namespace "$ns" b1 --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
start=$(grep '^background-start-b1 ' "$fake/runner-starts") || fail "replay-mix counted no owed work at the window's start"
end_=$(grep '^background-end-b1 ' "$fake/runner-starts") || fail "replay-mix counted no owed work at the window's end"
[[ $start == *"/work/loadgen background -phase start -multiple 1 -out /work/steps/b1/background-start.json -pg-file /work/secrets/background-start-b1."* ]] ||
  fail "the start's count is not loadgen background -phase start -multiple 1 on the copy's DSN by file: $start"
[[ $end_ == *"/work/loadgen background -phase end -multiple 1 -out /work/steps/b1/background-end.json -pg-file /work/secrets/background-end-b1."* ]] ||
  fail "the end's count is not loadgen background -phase end -multiple 1: $end_"
# Each count reads the copy's NATS, without which loadgen background writes every NATS loop as
# unmeasured.
for want in "$start" "$end_"; do
  [[ $want == *"/pg-url -nats nats://nats.$ns.svc:4222" ]] ||
    fail "the count does not read the copy's NATS (-nats nats://nats.$ns.svc:4222 after -pg-file): $want"
done
bg_at=$(rline2 'background-start-b1' 'sh -c name='); run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-b1 'kill -TERM')
end_at=$(rline2 'background-end-b1' 'sh -c name=')
{ [ -n "$bg_at" ] && [ -n "$end_at" ] && ((bg_at < run_at && pgstop < end_at)); } ||
  fail "the counts are not at the window's start and end (start $bg_at, run $run_at, pg-statements stop $pgstop, end $end_at)"
grep -q '^stub-embed-b1 ' "$fake/runner-starts" || fail "a run without --background-multiple started no stub embedder"

# With --stub-embed-latency: the stub embedder, the Deployments rolled to it, then the count,
# then the run.
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" bm --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with the stub embedder's flags exited $RC: $(cat "$tmp/out")"
key=$(jq -r '.secrets.stub_embed_key // empty' "$run_dir/state.json")
[[ $key =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no stub embedder key"
jq -e '.stub_embed == {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the stub embedder's answer time: $(jq -c .stub_embed "$run_dir/state.json")"
stub=$(grep '^stub-embed-bm ' "$fake/runner-starts") || fail "replay-mix started no stub embedder"
[[ $stub == *"/work/loadgen stub-embed -listen 0.0.0.0:8443 -host stub-embed.$ns.svc -cert-out /work/stub-embed/bm/cert.pem -no-record no record of production's embedding calls holds the test's day -latency 250ms -key-file /work/secrets/stub-embed-bm."*"/stub-embed-key"* ]] ||
  fail "the stub embedder is not loadgen stub-embed at --embed-no-record's fallback of 250ms with its key by file: $stub"
grep -qE "^stub-embed-bm stub-embed-key 600 700 $key\$" "$fake/runner-credentials" ||
  fail "the stub embedder read no key of mode 600 in a directory of mode 700 holding the run's key: $(grep stub-embed "$fake/runner-credentials")"
for f in kubectl.log kubectl-calls.log runner-starts; do
  ! grep -qF -- "$key" "$fake/$f" || fail "the stub embedder's key is on a command line ($f)"
done
grep -qxF "  STUB_EMBED_KEY: $key" "$fake/applied.yaml" || fail "the run's Secret does not hold the stub embedder's key"
selects "$(doc_of Service stub-embed)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service stub-embed does not select the runner pod: $(doc_of Service stub-embed)"
{ grep -qF '"name": "stub-embed-cert"' "$fake/applied.yaml" && grep -qF 'BEGIN CERTIFICATE' "$fake/applied.yaml"; } ||
  fail "the stub embedder's certificate did not go into ConfigMap stub-embed-cert"
dep=$(doc_of Deployment dispatch)
for want in '              value: azure' "              value: https://stub-embed.$ns.svc:8443" '              value: /var/run/stub-embed/cert.pem' \
  '                  key: STUB_EMBED_KEY' '            name: stub-embed-cert' '  replicas: 1'; do
  grep -qxF -- "$want" <<<"$dep" || fail "the Deployment dispatch rolled to the embedder lacks '$want': $dep"
done
stub_at=$(rline2 'stub-embed-bm' 'sh -c name='); roll_at=$(awk -v s="${stub_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
bg_at=$(rline2 'background-start-bm' 'sh -c name='); run_at=$(awk -v b="$base" 'NR > b && /run -source mix/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$stub_at" ] && [ -n "$roll_at" ] && [ -n "$bg_at" ] && [ -n "$run_at" ] && ((stub_at < roll_at && roll_at < bg_at && bg_at < run_at)); } ||
  fail "the order is not the stub embedder, the roll to it, the start's count, the run (stub $stub_at, roll $roll_at, count $bg_at, run $run_at)"
for want in "background-start-bm .*-phase start -multiple 1 -out /work/steps/bm/background-start.json" "background-end-bm .*-phase end -multiple 1 -out /work/steps/bm/background-end.json"; do
  grep -qE -- "^$want" "$fake/runner-starts" || fail "replay-mix did not count at multiple 1: $(grep '^background-' "$fake/runner-starts")"
done
grep -qx 'stub-embed-bm' "$fake/runner-stops" || fail "the stub embedder was not stopped at the run's end"

# A count that fails does not stop the run.
FAKE_RC_FAIL_JOB=background-start-bs run_cluster replay-mix --namespace "$ns" bs --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour day --duration 1m
{ ((RC == 0)) && grep -qF 'so the report has no start count' "$tmp/out"; } || fail "a count at multiple 1 that failed stopped the run: $(cat "$tmp/out")"

# Each malformed background flag is refused by name before anything is applied.
for bad in "--background-multiple 0 --embed-no-record none --stub-embed-latency 1s|--background-multiple '0' is not a whole number from 1 to 100" \
  "--embed-no-record none --stub-embed-latency fast|--stub-embed-latency 'fast' is not a whole number of ms or s above 0"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" bad --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: $(cat "$tmp/out")"
done
[ ! -d "$run_dir/steps/bad" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the background runs exited $RC: $(cat "$tmp/out")"
pass "replay-mix counts each loop's owed work at the window's start and end (loadgen background -multiple 1, on the copy's DSN by file and its NATS); it first starts the stub embedder at its stated answer time with the run's key by file, rolls Dispatch to it, counts, and stops the stub at the end; a count that fails does not stop the run; malformed background flags are refused by name before anything is applied"
}

part_prewindow() {
# ---- --background-multiple: the pre-window phase's steps 0 to 7, then the window -----------------

local fake_image rates bgbase hook got want at prev steps bad flags mark
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
rates=$tmp/prewindow-webhook-rates.json bgbase=$tmp/prewindow-background-base.json
jq -n '{from: "2026-11-30T04:00:00Z", to: "2026-12-01T04:00:00Z", source: "the relay'"'"'s access lines of POST /webhook/github", lines: 24,
  deliveries: [{event: "check_run", action: "completed", count: 24, hours: [range(24) | 1]}]}' >"$rates"
jq -n '{phase: "start", multiple: 1, at: "2026-12-20T10:00:00Z", loops: [{loop: "outbox publisher", owed: 200, unit: "events"}]}' >"$bgbase"
replay_mix_setup "$tmp/root-prewindow" --layout split --api-replicas 2 --github-fake sample --github-fake-image "$fake_image" \
  --merge-window-no-record "the test's merge window worker has no record of the day"
split_pods
hook=$(jq -r .secrets.github_webhook_secret "$run_dir/state.json")
run_cluster replay-mix --namespace "$ns" pw --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m "${embed_args[@]}" \
  --merges-per-day 100 --webhook-rates "$rates" --background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base "$bgbase"
((RC == 0)) || fail "replay-mix --background-multiple 10 exited $RC: $(cat "$tmp/out")"

# The file store's rewrite and the Legion stand-in, named in each project's setting, then steps 0
# to 7 in their order, then the window: each step's call, by its line in kubectl.log (a runner
# job's start by the line naming its credentials' directory).
steps=(
  "file store's rewrite|$(rline 'file-store-rewrite -pg-file')"
  "Legion stand-in's settings|$(rline 'loadgen legion-settings')"
  "the pull request subscribers|$(rline2 "secrets='/work/secrets/pr-subscribers-pw." 'sh -c name=')"
  "step 0's count|$(rline2 "secrets='/work/secrets/background-before-pw." 'sh -c name=')"
  "step 1's drain|$(rline2 "secrets='/work/secrets/background-drain-pw." 'sh -c name=')"
  "step 2's stop of the worker|$(rline 'scale deployment dispatch-worker --replicas 0')"
  "step 2's count|$(rline2 "secrets='/work/secrets/background-held-pw." 'sh -c name=')"
  "step 3's writes|$(rline2 "secrets='/work/secrets/phase-pw." 'sh -c name=')"
  "step 3's webhook sender|$(rline2 "secrets='/work/secrets/webhooks-phase-pw." 'sh -c name=')"
  "step 4's stop of the api and rooms pods|$(rline 'scale deployment dispatch --replicas 0')"
  "step 4's start of them|$(awk -v b="$base" 'NR > b && index($0, "scale deployment dispatch --replicas 0") { s = 1 } s && index($0, "scale deployment dispatch --replicas 2") { print NR; exit }' "$fake/kubectl.log")"
  "phase.json into the runner|$(rline ':/work/steps/pw/phase.json')"
  "steps 5 and 6's raise and count|$(rline2 "secrets='/work/secrets/background-start-pw." 'sh -c name=')"
  "step 7's start of the worker|$(rline 'scale deployment dispatch-worker --replicas 1')"
  "the window's run|$(rline2 "secrets='/work/secrets/replay-mix-pw." 'sh -c name=')"
  "the window's webhook sender|$(rline2 "secrets='/work/secrets/webhooks-pw." 'sh -c name=')"
)
prev=0
for at in "${steps[@]}"; do
  { [ -n "${at#*|}" ] && ((${at#*|} > prev)); } || fail "the pre-window phase's ${at%%|*} is not after what comes before it (kubectl.log lines: ${steps[*]})"
  prev=${at#*|}
done
[ "$(grep -c '^background-start-pw ' "$fake/runner-starts")" = 1 ] || fail "the window's start was counted again after the phase counted it: $(grep '^background-start-pw ' "$fake/runner-starts")"

# Each count at M on the copy's DSN by file and its NATS: step 0 at its pending target, step 1
# through the copy's Dispatch with its token by file, the start's raise from steps 0 and 2.
for want in "-phase before -multiple 10 -embed-pending 1500 -out /work/steps/pw/background-before.json -pg-file /work/secrets/background-before-pw." \
  "-phase drain -multiple 10 -url http://dispatch.$ns.svc:8766 -token-file /work/secrets/background-drain-pw." \
  "-phase held -multiple 10 -out /work/steps/pw/background-held.json -pg-file /work/secrets/background-held-pw." \
  "-phase start -multiple 10 -before /work/steps/pw/background-before.json -held /work/steps/pw/background-held.json -out /work/steps/pw/background-start.json -pg-file /work/secrets/background-start-pw."; do
  got=$(grep -F -- "/work/loadgen background $want" "$fake/runner-starts") || fail "the phase ran no loadgen background $want: $(grep '^background-' "$fake/runner-starts")"
  [[ $got == *"/pg-url -nats nats://nats.$ns.svc:4222" ]] || fail "the phase's count does not read the copy's NATS: $got"
done
grep -qF -- '-out /work/steps/pw/background-drain.json' <<<"$(grep '^background-drain-pw ' "$fake/runner-starts")" || fail "step 1 writes no background-drain.json"

# Step 3: the mix's writes for T at the run's hour, M copies of each, with the merges driver, and
# each delivery M times, signed with the listener's secret by file.
got=$(grep '^phase-pw ' "$fake/runner-starts") || fail "step 3 started no loadgen run"
for want in "/work/loadgen run -source mix " " -out /work/steps/pw/phase " " -mix /work/steps/pw/mix-2026-11-30.json " \
  " -mix-hour peak -rate-multiple 1 -session-multiple 1 -duration 5m " " -phase-copies 10 " " -merges-per-day 100 -merge-heads /work/copy/seeded-heads.json "; do
  [[ $got == *"$want"* ]] || fail "step 3's loadgen run lacks '$want': $got"
done
got=$(grep '^webhooks-phase-pw ' "$fake/runner-starts") || fail "step 3 started no webhook sender"
[[ $got == *"/work/loadgen webhooks -listener http://listener.$ns.svc:9020/webhook/github -secret-file /work/secrets/webhooks-phase-pw."*"/github-webhook-secret -rates /work/steps/pw/webhook-rates.json -heads /work/copy/seeded-heads.json -copy /work/copy/copy.json -subscribed /work/steps/pw/pr-subscribers.json -hour peak -duration 5m -phase-copies 10 -out /work/steps/pw/phase/webhooks.json" ]] ||
  fail "step 3's webhook sender is not loadgen webhooks at the run's hour for T, each delivery 10 times, on the subscribed pull requests, into the phase's directory: $got"
# The window: the sender through the warm-up and the window at the run's multiple, and the
# window's writes once each.
got=$(grep '^webhooks-pw ' "$fake/runner-starts") || fail "the window started no webhook sender"
[[ $got == *" -subscribed /work/steps/pw/pr-subscribers.json -hour peak -duration 150s -rate-multiple 10 -out /work/steps/pw/webhooks.json" ]] ||
  fail "the window's webhook sender does not send through the warm-up and the window at the run's multiple, on the subscribed pull requests: $got"
# The pull request subscribers: production's peak times M on the seeded heads, on the listener's
# token by file, from before step 0 (above) to the run's end.
got=$(grep '^pr-subscribers-pw ' "$fake/runner-starts") || fail "replay-mix started no loadgen pr-subscribers"
[[ $got == *"/work/loadgen pr-subscribers -listener http://listener.$ns.svc:9020 -listener-token-file /work/secrets/pr-subscribers-pw."*"/listener-token -nats nats://nats.$ns.svc:4222 -heads /work/copy/seeded-heads.json -copy /work/copy/copy.json -multiple 10 -out /work/steps/pw/pr-subscribers.json" ]] ||
  fail "the subscribers are not loadgen pr-subscribers at the run's multiple on the seeded heads with the listener's token by file: $got"
grep -qx 'pr-subscribers-pw' "$fake/runner-stops" || fail "replay-mix did not stop loadgen pr-subscribers: $(cat "$fake/runner-stops" 2>/dev/null)"
got=$(grep '^replay-mix-pw ' "$fake/runner-starts") || fail "the window ran no loadgen run"
[[ $got == *" -step-parts pod_restarts,pg_statements,hub_store,pr_subscribers "* ]] ||
  fail "the window's run does not name the pull request subscribers' record among its parts: $got"
[[ $got != *-phase-copies* ]] || fail "the window's run sends copies of each write: $got"
for want in webhooks-phase-pw webhooks-pw; do
  grep -qE "^$want github-webhook-secret 600 700 $hook\$" "$fake/runner-credentials" ||
    fail "the sender $want read no webhook secret of mode 600 in a directory of mode 700 holding the listener's: $(grep webhook "$fake/runner-credentials")"
done
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$tmp/out" 2>/dev/null || fail "the webhook secret is on a recorded command line or in the output"
{ cmp -s "$rates" "$fake/runner/work/steps/pw/webhook-rates.json" && cmp -s "$bgbase" "$fake/runner/work/steps/pw/background-base.json"; } ||
  fail "replay-mix did not put --webhook-rates and --background-base into the runner's step directory"

# phase.json: M, T, step 0's target, state.json's stub embedder record, and each api and rooms pod
# step 4 stopped (the worker's is not among them), each found gone no earlier than its scale.
jq -e --slurpfile st "$run_dir/state.json" '.multiple == 10 and .duration == "5m" and .embed_pending == 1500
  and .stub_embed != null and .stub_embed == $st[0].stub_embed
  and [.pods[] | "\(.pod) \(.deployment)"] == ["dispatch-a1 dispatch", "dispatch-a2 dispatch"]
  and all(.pods[]; (.scaled_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")) and .gone_at >= .scaled_at)' \
  "$run_dir/steps/pw/phase.json" >/dev/null ||
  fail "phase.json does not keep M, T, the target, state.json's stub embedder record and each api and rooms pod's stop: $(cat "$run_dir/steps/pw/phase.json" 2>/dev/null)"
cmp -s "$run_dir/steps/pw/phase.json" "$fake/runner/work/steps/pw/phase.json" || fail "phase.json did not reach the runner's step directory"
grep -qF 'background-end.json phase.json background-before.json background-drain.json background-held.json background-base.json webhooks.json' "$fake/kubectl.log" ||
  fail "replay-mix does not ship the phase's files and the window sender's record with the step's files"

# A count that fails stops the run at its step, naming it: the worker is not stopped and no window
# runs.
mark=$(wc -l <"$fake/kubectl.log")
FAKE_RC_FAIL_JOB=background-drain-pf run_cluster replay-mix --namespace "$ns" pf --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500
{ ((RC != 0)) && grep -qF 'replay-mix pf: the pre-window phase stopped at its count at drain: loadgen background -phase drain ended with 1' "$tmp/out"; } ||
  fail "a step 1 that failed did not stop the run naming it: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -qE '^(background-held-pf|phase-pf|replay-mix-pf) ' "$fake/runner-starts" || fail "the run went on past a failed step 1: $(grep -- '-pf ' "$fake/runner-starts")"
! awk -v b="$mark" 'NR > b' "$fake/kubectl.log" | grep -q 'scale deployment dispatch-worker --replicas 0' || fail "the run stopped the worker after a failed step 1"
# A step 3 sender that fails stops the run there, before step 4 and its phase.json.
FAKE_RC_FAIL_JOB=webhooks-phase-ps run_cluster replay-mix --namespace "$ns" ps --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --webhook-rates "$rates" --background-multiple 10 --phase-duration 5m --embed-pending 1500
{ ((RC != 0)) && grep -qF 'replay-mix ps: the pre-window phase stopped at step 3: its webhook sender ended with 1' "$tmp/out"; } ||
  fail "a step 3 sender that failed did not stop the run naming it: exit $RC: $(tail -n 3 "$tmp/out")"
{ [ ! -e "$run_dir/steps/ps/phase.json" ] && ! grep -qE '^(background-start-ps|replay-mix-ps) ' "$fake/runner-starts"; } ||
  fail "the run went on past a failed step 3 sender"
# Subscribers that register no session stop the run before the phase, naming their log.
FAKE_PR_SUBSCRIBERS_DOWN=1 run_cluster replay-mix --namespace "$ns" pd --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 "${embed_args[@]}" \
  --mix-hour peak --duration 2m --background-multiple 10 --phase-duration 5m --embed-pending 1500
{ ((RC != 0)) && grep -qF 'replay-mix pd: loadgen pr-subscribers wrote no record of its sessions and ended with 0, so no pull request is subscribed; its log is /work/logs/pr-subscribers-pd.log' "$tmp/out"; } ||
  fail "subscribers that registered no session did not stop the run naming them: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -qE '^(background-before-pd|replay-mix-pd) ' "$fake/runner-starts" || fail "the run went on past subscribers that registered no session"

# Each malformed or lone phase or sender flag is refused by name before anything is applied.
for bad in "--phase-duration 5m|--phase-duration belongs to --background-multiple" \
  "--embed-pending 1500|--embed-pending belongs to --background-multiple" \
  "--background-base $bgbase|--background-base belongs to --background-multiple" \
  "--background-multiple 101|--background-multiple '101' is not a whole number from 1 to 100" \
  "--background-multiple 10|--background-multiple needs --phase-duration" \
  "--background-multiple 10 --phase-duration 5m|--background-multiple needs --embed-pending" \
  "--background-multiple 10 --phase-duration 5x --embed-pending 1500|--phase-duration '5x' is not a whole number of s, m or h" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 999|--embed-pending '999' is not a whole number of at least 1000" \
  "--background-multiple 1 --phase-duration 5m --embed-pending 1500 --background-base $bgbase|--background-base belongs to a multiple above 1" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $tmp/no-such-base.json|--background-base '$tmp/no-such-base.json' is not a file" \
  "--background-multiple 10 --phase-duration 5m --embed-pending 1500 --background-base $rates|is not the start counts of a run at multiple 1" \
  "--webhook-rates $tmp/no-such-rates.json|--webhook-rates '$tmp/no-such-rates.json' is not a file" \
  "--webhook-rates $bgbase|is not loadgen webhook-rates' file of a day's deliveries"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" bad --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
done
[ ! -d "$run_dir/steps/bad" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the pre-window runs exited $RC: $(cat "$tmp/out")"

# A phase on a copy of layout all, whose worker role is no Deployment of its own, and a sender
# beside no GitHub fake, whose heads it names, are refused before the step is made.
replay_mix_setup "$tmp/root-prewindow-all"
for bad in "--background-multiple 2 --phase-duration 1m --embed-pending 1500|whose step 2 stops the worker role alone, and run $run has layout all" \
  "--webhook-rates $rates|and run $run names no --github-fake"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" bad --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: exit $RC: $(tail -n 3 "$tmp/out")"
done
[ ! -d "$run_dir/steps/bad" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused pre-window runs exited $RC: $(cat "$tmp/out")"
pass "replay-mix --background-multiple runs the pre-window phase's steps 0 to 7 in order before the window: the counts at M on the copy's DSN by file and its NATS, the worker stopped for step 2's count, step 3's writes and the merges each sent M times with the webhook sender sending each delivery M times on the listener's secret by file, every api and rooms pod stopped at once and started again, phase.json (M, T, the target, state.json's stub embedder record, each pod's stop) put where judge-input reads, the raise and the start's count, the worker started, then the window with its sender at the run's multiple; a failed count or step 3 sender stops the run naming it, and each malformed phase or sender flag, a phase on layout all and a sender with no GitHub fake are refused before the step is made"
}

part_rollout_split() {
# ---- a roll of layout split: the migrate step, then each Deployment one pod at a time ------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd d dep new create complete apply_w status_w apply_a status_a pgstop hist_w
export FAKE_MIGRATE=carries
replay_mix_setup "$tmp/root-rollout-split" --layout split --api-replicas 2 --grace-seconds 0 --prestop-seconds 0
split_pods "$(jq -r .images.dispatch "$run_dir/state.json")"
# The control's shutdown, --grace-seconds 0 and --prestop-seconds 0, in each Deployment.
for d in dispatch dispatch-worker; do
  dep=$(doc_of Deployment "$d")
  { grep -qxF '      terminationGracePeriodSeconds: 0' <<<"$dep" && grep -qxF '                command: [sleep, "0"]' <<<"$dep" &&
    grep -qxF '      maxSurge: 1' <<<"$dep" && grep -qxF '      maxUnavailable: 0' <<<"$dep"; } ||
    fail "the Deployment $d is not rolled one pod at a time with the grace and preStop wait of 0: $dep"
done
jq -e '.grace_seconds == 0 and .prestop_seconds == 0' "$run_dir/state.json" >/dev/null || fail "state.json does not keep the grace and preStop seconds"
run_cluster replay-mix --namespace "$ns" rs --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --rollout-at 30s --to-commit "$commit_roll"
((RC == 0)) || fail "replay-mix --rollout-at on layout split exited $RC: $(cat "$tmp/out")"
new=$(jq -r .images.dispatch "$run_dir/state.json")
create=$(job_event create migrate-dispatch "$base"); complete=$(job_event poll migrate-dispatch "$base" Complete)
apply_w=$(awk -v c="${complete:-0}" 'NR > c && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
status_w=$(rline 'rollout status deployment/dispatch-worker ')
apply_a=$(awk -v s="${status_w:-0}" 'NR > s && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
status_a=$(rline 'rollout status deployment/dispatch --timeout')
pgstop=$(rline2 pg-rs 'kill -TERM')
{ [ -n "$create" ] && [ -n "$complete" ] && [ -n "$apply_w" ] && [ -n "$status_w" ] && [ -n "$apply_a" ] && [ -n "$status_a" ] &&
  ((create < complete && complete < apply_w && apply_w < status_w && status_w < apply_a && apply_a < status_a && status_a < pgstop)); } ||
  fail "the roll is not the migrate Job, then dispatch-worker rolled and waited for, then dispatch, inside the window (create $create, complete $complete, worker $apply_w/$status_w, api $apply_a/$status_a, pg-statements stop $pgstop)"
for d in dispatch dispatch-worker; do
  grep -qxF "          image: $new" <<<"$(doc_of Deployment "$d")" || fail "the Deployment $d was not rolled to $new"
done
jq -e --arg old "$commit_ok" '.migrate_job == {name: "migrate-dispatch", completed_at: "2026-12-20T10:00:00Z"}
  and ([.pods[] | "\(.pod) \(.deployment) \(.build)"] | sort) == ["dispatch-a1 dispatch \($old)", "dispatch-a2 dispatch \($old)", "dispatch-worker-w1 dispatch-worker \($old)"]' \
  "$run_dir/steps/rs/rollout.json" >/dev/null || fail "rollout.json does not name the migrate Job and each pod's Deployment and build: $(cat "$run_dir/steps/rs/rollout.json" 2>/dev/null)"
# Each Deployment's rollout history in the run's log, read once its roll is done.
for d in dispatch-worker dispatch; do
  grep -qxF "deployment.apps/$d" "$tmp/out" || fail "replay-mix did not log the rollout history of $d: $(cat "$tmp/out")"
done
hist_w=$(rline 'rollout history deployment/dispatch-worker')
{ [ -n "$hist_w" ] && ((status_w < hist_w && hist_w < apply_a)); } ||
  fail "the rollout history of dispatch-worker was not read after its roll and before dispatch's (status $status_w, history $hist_w, next apply $apply_a)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split roll exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a roll of layout split runs the to-build's migrate Job to completion, then rolls dispatch-worker and then dispatch, each waited for and its rollout history logged, inside the window, and rollout.json names the Job and each pod; --grace-seconds 0 --prestop-seconds 0 render in each Deployment"

# The defaults are production's 35 s of grace and 5 s of preStop wait, and a wait the grace does
# not cover is refused.
reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout-defaults
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
dep=$(doc_of Deployment dispatch)
{ grep -qxF '      terminationGracePeriodSeconds: 35' <<<"$dep" && grep -qxF '                command: [sleep, "5"]' <<<"$dep"; } ||
  fail "the default render is not production's 35 s of grace and 5 s of preStop wait: $dep"
run_cluster down --namespace "$ns"
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --grace-seconds 3 --prestop-seconds 5
{ ((RC != 0)) && grep -qF -- '--prestop-seconds 5 is above --grace-seconds 3' "$tmp/out"; } || fail "up took a preStop wait above the grace: $(cat "$tmp/out")"
no_create || fail "up created something before refusing a preStop wait above the grace"

# rollout.json from a roll's listings: a pod's deletion is its deletionTimestamp, or the first
# listing after the last that named it; a pod still there has none.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  listings=$tmp/rollout-listings.jsonl
  printf '%s\n' \
    '{"at":"T0","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":null},{"pod":"dispatch-worker-x","deployment":"dispatch-worker","image":"img-old","started_at":"S9","ready_at":"R9","deleted_at":null}]}' \
    '{"at":"T1","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":null},{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":null,"deleted_at":null},{"pod":"dispatch-worker-x","deployment":"dispatch-worker","image":"img-old","started_at":"S9","ready_at":"R9","deleted_at":null}]}' \
    '{"at":"T2","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":"D2"},{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":"R2","deleted_at":null}]}' \
    '{"at":"T3","pods":[{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":"R2","deleted_at":null}]}' >"$listings"
  got=$(rollout_json "$listings" '{"name":"migrate-dispatch","completed_at":"C"}' '{"img-old":"aaa","img-new":"ddd"}') || fail "rollout_json failed"
  jq -e '. == {migrate_job: {name: "migrate-dispatch", completed_at: "C"}, pods: [
    {pod: "dispatch-old", deployment: "dispatch", build: "aaa", started_at: "S0", ready_at: "R0", deleted_at: "D2"},
    {pod: "dispatch-worker-x", deployment: "dispatch-worker", build: "aaa", started_at: "S9", ready_at: "R9", deleted_at: "T2"},
    {pod: "dispatch-new", deployment: "dispatch", build: "ddd", started_at: "S1", ready_at: "R2", deleted_at: null}]}' <<<"$got" >/dev/null ||
    fail "rollout_json did not give each pod's build, start, readiness and deletion: $got"
)
pass "the grace and preStop wait default to production's 35 s and 5 s and a wait above the grace is refused; rollout.json gives each pod's build, its start and readiness, and its deletion from its deletionTimestamp or the first listing it was gone from"
}

part_tenfold_seed() {
# ---- tenfold --seed: the harness's seed in place of the dump, in-cluster, nothing of production ---

local incluster_loadgen=$tmp/incluster-loadgen incluster_fixturebuckets=$tmp/incluster-fixturebuckets
local envimg oldimg mix_args incluster_env incluster_args bad flags run_dir created seedfin_at mult_at run_at
local seed_create head_create head_complete head_scale readyz
# The image's baked static loadgen and fixturebuckets, which in-cluster up installs in place of a go
# build (as part incluster-up builds them).
go build -o "$incluster_loadgen" ./loadtest
chmod +x "$incluster_loadgen"
go build -o "$incluster_fixturebuckets" ./internal/testnats/cmd/fixturebuckets
envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
oldimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'a%.0s' {1..64})
incluster_env=(LOADTEST_CLUSTER_IN_CLUSTER=1 "LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets")
incluster_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}"
  --dispatch-image "$envimg" --listener-image "ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'c%.0s' {1..64})"
  --legion-sample "$legion_sample")
mix_args=(--mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 2m --name ts "${embed_args[@]}")

# The seed is a source of its own: beside the dump, a database outside the pod or copy's own flags,
# and --seed-image without it, tenfold refuses by name before anything is created.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-refusals
export "${incluster_env[@]}"
for bad in "--seed --dump-bucket $restore_bucket --dump-prefix $restore_prefix|are two sources of the copy's data" \
  "--seed ${cloudsql_args[*]}|not into --database cloudsql" \
  "--seed --multiple 2|it takes no --multiple" \
  "--seed --private-projects ACME|it takes no --multiple" \
  "--seed --seed-image ghcr.io/cybermonklabs/legion/envoy:old|is not registry/repository@sha256:<digest>" \
  "--seed --seed-multiple 0|--seed-multiple '0' is not a whole number >= 1" \
  "--seed-multiple 2 --dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects none|belong to --seed" \
  "--seed-image $oldimg --dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects none|belong to --seed"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${incluster_args[@]}" "${flags[@]}" "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "tenfold created something before refusing ${bad%%|*}"
done

# The seed source in-cluster: up on the pod's Postgres, the seed (loadgen seed, seed-refs and
# seed-finish in the runner), no restore, database dispatch made again from the seed, then copy at
# multiple 1 with no private project and the seed's own time as its snapshot, replay-mix and down.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed
export FAKE_FAST_SLEEP='70 30'
export "${pod_dsn_env[@]}"
rm -f "$fake/gh.log"
run_cluster tenfold "${incluster_args[@]}" --seed "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
[ ! -s "$fake/gh.log" ] || fail "in-cluster tenfold --seed called gh: $(cat "$fake/gh.log")"
for job in seed seed-refs seed-finish; do
  grep -q "^$job " "$fake/runner-starts" || fail "tenfold --seed ran no loadgen $job: $(cut -d' ' -f1 "$fake/runner-starts" | tr '\n' ' ')"
done
{ [ ! -s "$fake/restore-job.log" ] && [ ! -s "$fake/restore-runs" ]; } || fail "tenfold --seed restored a dump"
grep -q '^ *storage: 100Gi$' "$fake/applied.yaml" || fail "tenfold --seed's claim is not up's 100Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
created=$(jq -r .created_at "$run_dir/seed.meta.json")
jq -e --arg c "$commit_ok" --arg i "$envimg" '.build_commit == $c and .build_image == $i' "$run_dir/seed.meta.json" >/dev/null ||
  fail "seed.meta.json does not name the head's build as the seed's: $(cat "$run_dir/seed.meta.json")"
grep -qE "/work/loadgen copy -target incluster .* -multiple 1 -private-projects none -out /work/copy -copy-id [^ ]+ -run-start [^ ]+ -recovery-point $created -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold --seed's multiply is not at multiple 1, with no private project, from the seed's created_at $created: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
mult_at=$(grep -n -m1 'copy-multiply' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$seedfin_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && ((seedfin_at < mult_at && mult_at < run_at)); } ||
  fail "tenfold --seed's order is not the seed, the copy, replay-mix (kubectl.log lines $seedfin_at, $mult_at, $run_at)"
grep -q 'create database dispatch template dispatch_seed' "$fake/kubectl.log" || fail "tenfold --seed did not make database dispatch again from the seed"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed did not run down (the lock is still there)"
pass "in-cluster tenfold --seed runs up, the seed (loadgen seed, seed-refs, seed-finish) and no restore, makes database dispatch again from it, copies at multiple 1 with no private project from the seed's own created_at, then replay-mix and down; it refuses the dump's flags, --database cloudsql and copy's flags beside it, and --seed-image without it, before anything is created"

# A TERM mid-seed, as Kubernetes sends a Job pod it deletes: tenfold exits 143, not the status of
# whatever ran before the signal, starts nothing after the seed, and tears its run down.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-term
FAKE_TERM_ON=' sh seed ' run_cluster tenfold "${incluster_args[@]}" --seed "${mix_args[@]}"
((RC == 143)) || fail "tenfold --seed stopped by a TERM mid-seed exited $RC, not 143: $(tail -n 5 "$tmp/out")"
[ -e "$fake/term-sent" ] || fail "the fake kubectl sent no TERM: no call held ' sh seed '"
grep -qF 'tenfold: exiting with status 143; tearing run' "$tmp/out" || fail "tenfold's exit after a TERM does not say status 143: $(grep -F 'tenfold: exiting' "$tmp/out")"
! grep -q '^seed-refs ' "$fake/runner-starts" || fail "tenfold went on to loadgen seed-refs after the TERM"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed stopped by a TERM did not run down (the lock is still there)"
pass "a TERM mid-seed ends tenfold with 143, starts nothing after the seed, and tears the run down"

# --seed-image: an older build without migrate makes the seed; the head's build, which carries it, is
# then applied in its place, and its migrate Job completes on the seed before any pod of the head's
# build is scaled. --seed-multiple 2 multiplies the seed twice.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-image
export FAKE_MIGRATE_IMAGE=${envimg#*@}
run_cluster tenfold "${incluster_args[@]}" --seed --seed-image "$oldimg" --seed-multiple 2 "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed --seed-image exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
grep -qE "/work/loadgen copy -target incluster .* -multiple 2 -private-projects none " "$fake/runner-starts" ||
  fail "tenfold --seed-multiple 2 did not multiply the seed twice: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
jq -e --arg o "$oldimg" '.build_commit == null and .build_image == $o' "$run_dir/seed.meta.json" >/dev/null ||
  fail "seed.meta.json does not name the older build's image as the seed's: $(cat "$run_dir/seed.meta.json")"
jq -e --arg o "$oldimg" --arg h "$envimg" '.seed_image == $o and .images.dispatch == $h and .migrate_step == true' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the seed image and run the head's: $(jq -c '{seed_image, images: .images.dispatch, migrate_step}' "$run_dir/state.json")"
grep -qxF "          image: $envimg" <<<"$(doc_of Deployment dispatch)" || fail "the head's build $envimg was not applied after the seed"
seed_create=$(grep -n -m1 ' sh seed ' "$fake/kubectl.log" | cut -d: -f1)
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
head_create=$(job_event create migrate-dispatch)
head_complete=$(job_event poll migrate-dispatch 0 Complete)
head_scale=$(awk -v c="${head_create:-0}" 'NR > c && /scale deployment dispatch --replicas [1-9]/ { print NR; exit }' "$fake/kubectl.log")
readyz=$(awk -v s="${head_scale:-0}" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$seed_create" ] && [ -n "$seedfin_at" ] && [ -n "$head_create" ] && [ -n "$head_complete" ] && [ -n "$head_scale" ] && [ -n "$readyz" ] &&
  ((seed_create < seedfin_at && seedfin_at < head_create && head_create < head_complete && head_complete < head_scale)); } ||
  fail "the head's migrate Job did not run on the seed and complete before any pod of the head's build was scaled (seed $seed_create, seed-finish $seedfin_at, Job create $head_create, complete $head_complete, scale $head_scale, /readyz $readyz)"
grep -qxF "          image: $envimg" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" || fail "the migrate Job does not run the head's image $envimg"
awk -v c="$head_create" 'NR < c && /scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "the older build served no seed before the head's migrate Job"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed --seed-image did not run down"
unset FAKE_MIGRATE_IMAGE
pass "tenfold --seed --seed-image makes the seed with the older build, then applies the head's build in its place, whose migrate Job runs on the seed and completes before any pod of the head's build is scaled, and the head's servers are waited for on /readyz; --seed-multiple 2 multiplies the seed twice"
}

# run_cluster_override CODE ARGS: run_cluster ARGS with cluster.sh sourced and CODE evaluated after
# its definitions and before main, so a case puts a fault where the command reads or renders: a jq
# that fails on one read (jq_fault, with CLUSTER_TEST_JQ_FAULT naming a text of that read's
# arguments), an image of the wrong shape, a constant out of its range.
cat >"$tmp/cluster-override.sh" <<EOF
source "$cluster"
eval "\$CLUSTER_TEST_OVERRIDE"
main "\$@"
EOF
run_cluster_override() {
  local code=$1
  shift
  set +e
  CLUSTER_TEST_OVERRIDE=$code bash "$tmp/cluster-override.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
readonly jq_fault='jq() { local a; for a in "$@"; do [[ $a != *"$CLUSTER_TEST_JQ_FAULT"* ]] || { echo "jq: the read the test fails" >&2; return 5; }; done; command jq "$@"; }'

# kube_after MARK PATTERN: the first kubectl.log line past MARK holding PATTERN, or nothing.
kube_after() { awk -v b="$1" -v p="$2" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
# job_creates NAME AFTER: the kubectl.log line of each create of the Job NAME past line AFTER.
job_creates() { awk -v n="$1" -v a="$2" '$1 == "create" && $2 == n && $3 > a { print $3 }' "$fake/job-events.log" 2>/dev/null || true; }

part_replay_prepare_migrate() {
# ---- R18: replay-prepare migrates its seed before the build serves it (4.1, 5.2) ------------------

local refusal='20261111210103 refuses: ' mark restore creates create first_failed repair second complete scale
local other='migrate: migrate database: apply migration 20261219120000: ERROR: relation "server_processes" does not exist (SQLSTATE 42P01)'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-replay-prepare-migrate
export FAKE_MIGRATE=carries
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image that carries envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"

# The step on the restored seed: the migrate Job of the run's build, created after the restore and
# seen complete before Dispatch is scaled on the seed.
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare on a build that carries migrate exited $RC: $(cat "$tmp/out")"
restore=$(kube_after "$mark" 'pg_restore --no-owner')
creates=$(job_creates migrate-dispatch "$mark")
create=$(head -n1 <<<"$creates")
complete=$(job_event poll migrate-dispatch "$mark" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch --replicas 1')
{ [ -n "$restore" ] && [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && ((restore < create && create < complete && complete < scale)); } ||
  fail "replay-prepare did not run the migrate Job on the restored seed and see it complete before it scaled Dispatch on it (restore $restore, Job ${create:-none}, complete ${complete:-none}, scale ${scale:-none})"
[ "$(wc -l <<<"$creates")" = 1 ] || fail "replay-prepare ran the migrate Job $(wc -l <<<"$creates") times on a seed it migrates in one step"
pass "replay-prepare runs the migrate Job of the run's build on the restored seed and sees it complete before it scales Dispatch on the seed"

# A seed at migration 114 whose project names no default assignee: the step stops at 20261111210103
# once 0116 has added the column, so replay-prepare logs the step's error, fills the null defaults
# and runs the step once more, which completes before Dispatch is scaled.
rm -f -- "$fake/replay-template"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 FAKE_REPLAY_NULL_DEFAULT=person-1@example.com FAKE_MIGRATE_REFUSE_NULL_DEFAULT=once \
  run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare of a seed whose project names no default assignee, on a build that carries migrate, exited $RC: $(cat "$tmp/out")"
creates=$(job_creates migrate-dispatch "$mark")
[ "$(wc -l <<<"$creates")" = 2 ] || fail "replay-prepare ran the migrate Job $(grep -c . <<<"$creates") times, not twice, on a seed the first step refused"
first_failed=$(job_event poll migrate-dispatch "$mark" Failed)
repair=$(kube_after "$mark" 'update projects set default_assignee')
second=$(sed -n 2p <<<"$creates")
complete=$(job_event poll migrate-dispatch "${second:-0}" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch --replicas 1')
{ [ -n "$first_failed" ] && [ -n "$repair" ] && [ -n "$second" ] && [ -n "$complete" ] && [ -n "$scale" ] &&
  ((first_failed < repair && repair < second && second < complete && complete < scale)); } ||
  fail "replay-prepare did not repair the seed after the step's refusal and before a second step that completed before Dispatch was scaled (failed ${first_failed:-none}, repair ${repair:-none}, second Job ${second:-none}, complete ${complete:-none}, scale ${scale:-none})"
{ grep -F 'replay-prepare: the migrate step failed: the Job migrate-dispatch of ' "$tmp/out" | grep -qF "$refusal"; } ||
  fail "replay-prepare did not log the step's own error before its repair: $(cat "$tmp/out")"
grep -qF 'filled null projects.default_assignee on project(s) LINUX with person-1@example.com' "$tmp/out" ||
  fail "replay-prepare did not log the repair, naming the projects and the login: $(cat "$tmp/out")"
[ -z "$(kube_after "$mark" 'delete pod -l')" ] || fail "replay-prepare restarted a crash-looping pod on a build whose servers start only after the step"
pass "on 20261111210103's refusal of the seed, replay-prepare logs the step's error, fills the null default assignees, naming them and the login, and runs the step once more, which completes before Dispatch is scaled"

# A second refusal stops replay-prepare with the step's error, after two steps and with no server
# of the build started.
rm -f -- "$fake/replay-template" "$fake/default-assignee-repaired" "$fake/default-assignee-repair.sql"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 FAKE_REPLAY_NULL_DEFAULT=person-1@example.com FAKE_MIGRATE_REFUSE_NULL_DEFAULT=always \
  run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC != 0)) || fail "replay-prepare went on past a second failure of the migrate step: $(cat "$tmp/out")"
creates=$(job_creates migrate-dispatch "$mark")
[ "$(grep -c . <<<"$creates")" = 2 ] || fail "replay-prepare ran the migrate Job $(grep -c . <<<"$creates") times, not twice, before it stopped on the second refusal"
{ tail -n1 "$tmp/out" | grep -F 'replay-prepare: the migrate step failed: the Job migrate-dispatch of ' | grep -qF "$refusal"; } ||
  fail "replay-prepare's stop does not name the second step's error: $(tail -n1 "$tmp/out")"
[ -z "$(kube_after "$mark" 'scale deployment dispatch --replicas 1')" ] || fail "replay-prepare scaled Dispatch on a seed whose second migrate step failed"
pass "a second failure of the migrate step stops replay-prepare with that step's error, with no server of the build started"

# Any other failure of the step stops replay-prepare with its error at once, repairing nothing, even
# on a seed whose projects name no default assignee; so does 20261111210103's refusal where the seed
# holds no such column with a null row.
rm -f -- "$fake/replay-template" "$fake/default-assignee-repaired" "$fake/default-assignee-repair.sql"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 FAKE_REPLAY_NULL_DEFAULT=person-1@example.com FAKE_MIGRATE_FAIL=$other \
  run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC != 0)) || fail "replay-prepare went on past a migrate step that failed: $(cat "$tmp/out")"
[ ! -e "$fake/default-assignee-repair.sql" ] || fail "replay-prepare repaired the seed on a step failure that is not 20261111210103's refusal"
[ "$(grep -c . <<<"$(job_creates migrate-dispatch "$mark")")" = 1 ] || fail "replay-prepare ran the migrate step again after a failure that is not 20261111210103's refusal"
tail -n1 "$tmp/out" | grep -qF -- "$other" || fail "replay-prepare's stop does not name the step's error: $(tail -n1 "$tmp/out")"
rm -f -- "$fake/replay-template"
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 FAKE_MIGRATE_REFUSE_NULL_DEFAULT=once run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC != 0)) || fail "replay-prepare went on past 20261111210103's refusal of a seed with no null default assignee to fill: $(cat "$tmp/out")"
[ ! -e "$fake/default-assignee-repair.sql" ] || fail "replay-prepare wrote a repair to a seed with no null default assignee"
[ "$(grep -c . <<<"$(job_creates migrate-dispatch "$mark")")" = 1 ] || fail "replay-prepare ran the migrate step again on a seed its repair does not apply to"
tail -n1 "$tmp/out" | grep -qF "$refusal" || fail "replay-prepare's stop does not name the step's error: $(tail -n1 "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-prepare's migrate steps exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "any other failure of the migrate step, and 20261111210103's refusal of a seed with no null default assignee, stop replay-prepare with the step's error at once, repairing nothing"
}

part_copy_rank_migrate() {
# ---- R18: copy step 2 migrates the ranking copy before dispatch-rank serves it (4.2) ---------------

local mark job create complete scale clone make dep image
local err='migrate: migrate database: apply migration 20261219120000: ERROR: relation "server_processes" does not exist (SQLSTATE 42P01)'
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-migrate
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql of a build that carries migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")
mark=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy of a build that carries migrate exited $RC: $(cat "$tmp/out")"
job=$(doc_of Job migrate-dispatch-rank "$fake/jobs.yaml")
[ -n "$job" ] || fail "copy ran no migrate Job of the ranking Dispatch dispatch-rank"
{ grep -qxF "          image: $image" <<<"$job" && grep -qF 'dbname=dispatch_rank sslmode=require' <<<"$job"; } ||
  fail "the ranking Dispatch's migrate Job does not run the run's build $image on the ranking copy dispatch_rank: $job"
make=$(kube_after "$mark" 'loadgen copy -make-rank-copy')
create=$(head -n1 <<<"$(job_creates migrate-dispatch-rank "$mark")")
complete=$(job_event poll migrate-dispatch-rank "$mark" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')
clone=$(kube_after "$mark" '-rank -rank-side clone')
{ [ -n "$make" ] && [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && [ -n "$clone" ] &&
  ((make < create && create < complete && complete < scale && scale < clone)); } ||
  fail "copy step 2 did not make the ranking copy, run its migrate Job and see it complete before it scaled dispatch-rank and ranked through it (make ${make:-none}, Job ${create:-none}, complete ${complete:-none}, scale ${scale:-none}, rank ${clone:-none})"
dep=$(doc_of Deployment dispatch-rank)
{ grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" && grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "dispatch-rank of a build that carries migrate is not rendered with DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
pass "copy step 2 runs the migrate Job of the run's build on the ranking copy dispatch_rank and sees it complete before dispatch-rank, ready on /readyz, is scaled and ranks the source"

# A failed migrate step of the ranking copy stops copy, naming the step's error, before
# dispatch-rank is applied or scaled.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-migrate-failed
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql of a build that carries migrate exited $RC: $(cat "$tmp/out")"
mark=$(wc -l <"$fake/kubectl.log")
rm -f -- "$fake/applied.yaml"
FAKE_MIGRATE_FAIL=$err run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC != 0)) || fail "copy went on past the ranking copy's migrate step that failed: $(cat "$tmp/out")"
{ tail -n1 "$tmp/out" | grep -F 'copy: the migrate step failed: the Job migrate-dispatch-rank of ' | grep -qF -- "$err"; } ||
  fail "copy's stop does not name the ranking copy's migrate step and its error: $(tail -n1 "$tmp/out")"
[ -z "$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')" ] || fail "copy scaled dispatch-rank on a ranking copy whose migrate step failed"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied dispatch-rank on a ranking copy whose migrate step failed"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source through a dispatch-rank whose migrate step failed"
unset FAKE_MIGRATE
pass "a failed migrate step of the ranking copy stops copy with the step's error before dispatch-rank is applied, scaled or ranked through"
}

part_rolling_updates() {
# ---- R22: each Deployment the copy renders from dispatch.yaml rolls one pod at a time --------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local seen=$tmp/dispatch-deployments.txt name type surge unav problems="" path
: >"$seen"
# dispatch_deployments: each Deployment of applied.yaml whose pod runs envoy-dispatch, which only
# manifests/dispatch.yaml makes, as "NAME TYPE MAXSURGE MAXUNAVAILABLE", "-" for a field it does not
# set; every apply of such a Deployment is a line, so a later render that changes it is read too.
dispatch_deployments() {
  awk '
    function flush() {
      if (deployment && dispatch) print name, (type == "" ? "-" : type), (surge == "" ? "-" : surge), (unav == "" ? "-" : unav)
      deployment = dispatch = strategy = 0; name = type = surge = unav = ""
    }
    $0 == "---" { flush(); next }
    $0 == "kind: Deployment" { deployment = 1 }
    /^  name: / && name == "" { name = $2 }
    /^        - name: envoy-dispatch$/ { dispatch = 1 }
    /^  strategy:$/ { strategy = 1; next }
    strategy && /^  [a-z]/ { strategy = 0 }
    strategy && /^    type: / { type = $2 }
    strategy && /^      maxSurge: / { surge = $2 }
    strategy && /^      maxUnavailable: / { unav = $2 }
    END { flush() }' "$fake/applied.yaml"
}

# Layout split's two Deployments, then the ranking Dispatch of copy step 2, then a roll of each
# Deployment in place to another build; and, on layout all, replay-mix --fleet's build Deployments.
replay_mix_setup "$tmp/root-rolling-split" --layout split --api-replicas 2
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy on layout split exited $RC: $(cat "$tmp/out")"
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout on layout split exited $RC: $(cat "$tmp/out")"
dispatch_deployments >>"$seen"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split runs exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-rolling-fleet"
run_cluster replay-mix --namespace "$ns" ru --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:1" "${embed_args[@]}"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
dispatch_deployments >>"$seen"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"

# Each render path these commands take gave a Deployment, so the reading below covers them.
for path in "dispatch layout split's api Deployment" "dispatch-worker layout split's worker Deployment" \
  "dispatch-rank copy step 2's ranking Dispatch" "dispatch-aaaaaaaaaaaa replay-mix --fleet's build"; do
  grep -q "^${path%% *} " "$seen" || fail "the runs rendered no Deployment ${path%% *} (${path#* }), so its strategy was not read: $(cut -d' ' -f1 "$seen" | sort -u | tr '\n' ' ')"
done
while read -r name type surge unav; do
  [ "$type $surge $unav" = "RollingUpdate 1 0" ] ||
    problems+="the Deployment $name the copy rendered from dispatch.yaml rolls as $type (maxSurge $surge, maxUnavailable $unav), not RollingUpdate maxSurge 1 maxUnavailable 0"$'\n'
done <"$seen"
[ -z "$problems" ] || fail "$(sort -u <<<"${problems%$'\n'}")"
pass "each Deployment the copy rendered from dispatch.yaml ($(cut -d' ' -f1 "$seen" | sort -u | paste -sd, -)) rolls as RollingUpdate maxSurge 1 maxUnavailable 0, in each of its $(wc -l <"$seen") applies"
}

part_errexit_gaps() {
# ---- state.json and the roll's steps fail loudly where errexit is off (5.4) -----------------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd mark image fault
# state_set from a function an if runs: a filter that fails leaves state.json as it was and no
# temporary file, and its caller goes no further.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  RUN_DIR=$tmp/state-set
  STATE=$RUN_DIR/state.json
  mkdir -p -- "$RUN_DIR"
  printf '%s\n' '{"secrets": {"pg_password": "kept"}}' >"$STATE"
  chmod 600 "$STATE"
  cp -- "$STATE" "$RUN_DIR/before.json"
  writes() {
    state_set 'error("refused")'
    : >"$RUN_DIR/went-on"
  }
  if (writes) 2>"$RUN_DIR/err"; then :; fi
  cmp -s "$STATE" "$RUN_DIR/before.json" ||
    fail "state_set, run where errexit is off, left state.json as '$(cat "$STATE")' after its filter failed"
  [ ! -e "$RUN_DIR/went-on" ] || fail "a caller where errexit is off went on past state_set's failed filter"
  [ -z "$(find "$RUN_DIR" -name '.state.*')" ] || fail "state_set left its temporary file: $(find "$RUN_DIR" -name '.state.*')"
  grep -qF "state.json: the filter 'error(\"refused\")' failed, so state.json is unchanged" "$RUN_DIR/err" ||
    fail "state_set's stop does not name its filter: $(cat "$RUN_DIR/err")"
)
pass "state_set run where errexit is off stops on a failed filter, naming it, with state.json as it was and no temporary file left"

# A roll's reads and writes, each failed in turn: the roll stops there, naming it, and a failure
# before the roll leaves the run's build in state.json and every Deployment unrolled.
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-errexit-gaps
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")
for fault in ".migrate_job != false|reading .migrate_job != false from state.json failed" \
  "completed_at: .status.completionTime|the Job migrate-dispatch completed, and reading its completion time from kubectl's answer failed"; do
  mark=$(wc -l <"$fake/kubectl.log")
  CLUSTER_TEST_JQ_FAULT=${fault%%|*} run_cluster_override "$jq_fault" rollout --namespace "$ns" --to-commit "$commit_roll"
  ((RC != 0)) || fail "rollout went on past a failed read of '${fault%%|*}': $(cat "$tmp/out")"
  grep -qF -- "${fault#*|}" "$tmp/out" || fail "rollout's stop on a failed read of '${fault%%|*}' does not say '${fault#*|}': $(cat "$tmp/out")"
  [ -z "$(kube_after "$mark" ' apply --server-side ')" ] || fail "rollout rolled a Deployment after a failed read of '${fault%%|*}'"
  [ "$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")" = "$image" ] ||
    fail "state.json moved to the to-build after a failed read of '${fault%%|*}': $(jq -c .images "$LOADTEST_CLUSTER_ROOT/$run/state.json")"
done
CLUSTER_TEST_JQ_FAULT='as $snaps' run_cluster_override "$jq_fault" rollout --namespace "$ns" --to-commit "$commit_roll"
((RC != 0)) || fail "rollout went on past a failed write of its record rollout-$commit_roll.json: $(cat "$tmp/out")"
grep -qF "writing $LOADTEST_CLUSTER_ROOT/$run/rollout-$commit_roll.json from the roll's pod listings failed" "$tmp/out" ||
  fail "rollout's stop on a failed write of its record does not name the record: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed rolls exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a roll stops, naming it, on a failed read of up --no-migrate-job's record or of the migrate Job's completion, with nothing rolled and state.json on the run's build, and on a failed write of rollout.json"
}

part_render_refusals() {
# ---- a render refusal of the migrate step's Jobs stops the run as a render refusal (5.5) ----------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd mark
export FAKE_MIGRATE=carries
# The migrate Job's deadline out of its range: up stops on the render of dispatch-migrate.yaml,
# creating no Job and naming no kubectl failure.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-render-refusal-job
run_cluster_override 'MIGRATE_DEADLINE_SECONDS=9' up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a render refusal of the migrate Job: $(cat "$tmp/out")"
{ grep -qF "render: MIGRATE_DEADLINE value '9' is not a valid migrate_deadline" "$tmp/out" &&
  grep -qF 'rendering manifests/dispatch-migrate.yaml for the Job migrate-dispatch failed (above), so no Job was created' "$tmp/out"; } ||
  fail "up's stop does not name the render refusal of the migrate Job: $(cat "$tmp/out")"
! grep -qF 'kubectl could not create the Job migrate-dispatch' "$tmp/out" || fail "up reported the render refusal of the migrate Job as a kubectl failure: $(cat "$tmp/out")"
[ -z "$(job_creates migrate-dispatch 0)" ] || fail "up created a migrate Job from a render it refused"

# The probe of an image of the wrong shape: rollout stops on the render of migrate-probe.yaml,
# calling no kubectl create.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-render-refusal-probe
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster_override 'image_for_commit() { printf "%s\n" ghcr.io/cybermonklabs/legion/envoy:no-digest; }' rollout --namespace "$ns" --to-commit "$commit_roll"
((RC != 0)) || fail "rollout went on past a render refusal of the probe: $(cat "$tmp/out")"
{ grep -qF "render: ENVOY_IMAGE value 'ghcr.io/cybermonklabs/legion/envoy:no-digest' is not a valid image" "$tmp/out" &&
  grep -qF 'rendering manifests/migrate-probe.yaml for the probe of ghcr.io/cybermonklabs/legion/envoy:no-digest failed (above), so no Job was created' "$tmp/out"; } ||
  fail "rollout's stop does not name the render refusal of the probe: $(cat "$tmp/out")"
! grep -qF 'kubectl could not create the Job migrate-probe' "$tmp/out" || fail "rollout reported the render refusal of the probe as a kubectl failure: $(cat "$tmp/out")"
[ -z "$(kube_after "$mark" ' create -f -')" ] || fail "rollout called kubectl create with a probe it refused to render"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused probe exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a render refusal of the migrate Job or of the probe stops the run naming the render and its refusal, with no kubectl create called and no kubectl failure reported"
}

part_all_flags() {
# ---- all's synopsis names each of up's flags all refuses, and none all takes ----------------------

local lists=() flag refused=" " named=" " synopsis problems=""
# up's flags and the layout's, from cluster.sh's own lists.
mapfile -t lists < <(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  printf '%s\n' "$UP_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS" "$UP_LAYOUT_FLAGS"
)
{ [ "${#lists[@]}" = 3 ] && [ -n "${lists[0]}" ] && [ -n "${lists[1]}" ] && [ -n "${lists[2]}" ]; } ||
  fail "cluster.sh's UP_VALUE_FLAGS, UP_BOOLEAN_FLAGS and UP_LAYOUT_FLAGS were not read: ${lists[*]}"
# Which of them all refuses, by running all with each: a refusal names the flag, and a flag all
# takes reaches the missing --profile, before anything touches the copy.
reset_fake
for flag in ${lists[0]}; do
  run_cluster all --namespace "$ns" "--$flag" x
  ! grep -qF "all takes no --$flag " "$tmp/out" || refused+="$flag "
done
for flag in ${lists[1]}; do
  run_cluster all --namespace "$ns" "--$flag"
  ! grep -qF "all takes no --$flag " "$tmp/out" || refused+="$flag "
done
[ ! -s "$fake/kubectl.log" ] || fail "all called kubectl while its flags were read: $(cat "$fake/kubectl.log")"
[ "$refused" != " " ] || fail "all refused none of up's flags, so the reading of its refusals is broken"
# The flags all's synopsis in cluster.sh --help names as refused: each --flag between "<up's flags
# except" and ">", "the layout flags" standing for UP_LAYOUT_FLAGS.
synopsis=$(bash "$cluster" --help | tr '\n' ' ' | tr -s ' ' | sed -n "s/.*cluster\.sh all --namespace NS <up's flags except \([^>]*\)>.*/\1/p")
[ -n "$synopsis" ] || fail "cluster.sh --help gives all no synopsis of the form '<up's flags except ...>'"
for flag in $(grep -oE -- '--[a-z][a-z-]*' <<<"$synopsis"); do named+="${flag#--} "; done
[[ $synopsis != *"the layout flags"* ]] || for flag in ${lists[2]}; do named+="$flag "; done
for flag in $refused; do
  [[ $named == *" $flag "* ]] || problems+="all refuses --$flag, which its synopsis in cluster.sh --help does not name"$'\n'
done
for flag in $named; do
  [[ $refused == *" $flag "* ]] || problems+="all's synopsis in cluster.sh --help names --$flag as one of up's flags it refuses, but all takes it"$'\n'
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
pass "all's synopsis in cluster.sh --help names each of up's flags that all refuses ($(tr ' ' '\n' <<<"$refused" | grep -c .) of them) and none that it takes"
}

part_run_job_files_sum() {
# ---- run-job refuses files that pass the ConfigMap's 1 MiB together -------------------------------

local image mix=$tmp/sum-mix.json chat=$tmp/sum-chat.json total
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
reset_fake
head -c 600000 /dev/zero | tr '\0' x >"$mix"
head -c 600000 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --chat-sample "$chat" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job carried a --mix and a --chat-sample file of 1200000 bytes together in one ConfigMap"
grep -qF "the files the cluster.sh args name are 1200000 bytes together (--mix '$mix' 600000 bytes, --chat-sample '$chat' 600000 bytes), over the 1 MiB (1048576 bytes)" "$tmp/out" ||
  fail "run-job's refusal of files over 1 MiB together does not name each file and the sum: $(cat "$tmp/out")"
head -c 524288 /dev/zero | tr '\0' x >"$mix"
head -c 524288 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --chat-sample "$chat" --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job refused files of exactly 1048576 bytes together: $(cat "$tmp/out")"
total=$(jq '[.items[] | select(.kind == "ConfigMap") | .data[] | length] | add' "$tmp/out")
[ "$total" = 1048576 ] || fail "run-job's ConfigMap does not carry the two files' 1048576 bytes: $total"
# run-job itself makes no kubectl call; a status call gives part_end_check one to check carries -n.
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status in the run-job-files-sum part exited $RC: $(cat "$tmp/out")"
pass "run-job refuses files that pass the ConfigMap's 1 MiB together, naming each file and the sum, and carries files of exactly 1 MiB together"
}

part_replay_mix_window_pods() {
# ---- replay-mix's pod listings, step parts, pods.json addresses and the sampler's -meta ------------

local sdir f listing start_at run_at end_at stop_at w
replay_mix_setup "$tmp/root-replay-mix-window-pods"
# The Dispatch pod's address, which Kubernetes gives a running pod.
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.name == "dispatch-5d9c" then .status.podIP = "10.1.2.3" else . end)' "$fake/$f" >"$fake/$f.new" &&
    mv -- "$fake/$f.new" "$fake/$f"
done
FAKE_KILL_REMOVES=1 run_cluster replay-mix --namespace "$ns" wp --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill dispatch-pod "${embed_args[@]}"
((RC == 0)) || fail "replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
sdir=$run_dir/steps/wp
# The two listings of every pod of the run: the start one before loadgen run starts, holding the
# Dispatch pod the kill then deletes, the end one after the window and before Dispatch is scaled to
# 0, without it; each in the step and in the runner's step directory.
listing="get pods -l dispatch-loadtest/run=$run -o json"
start_at=$(awk -v b="$base" -v p="$listing" 'NR > b && substr($0, length($0) - length(p) + 1) == p { print NR; exit }' "$fake/kubectl.log")
end_at=$(awk -v b="$base" -v p="$listing" 'NR > b && substr($0, length($0) - length(p) + 1) == p { n = NR } END { print n }' "$fake/kubectl.log")
run_at=$(rline 'run -source mix')
stop_at=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$start_at" ] && [ -n "$end_at" ] && [ -n "$run_at" ] && [ -n "$stop_at" ] && ((start_at < run_at && run_at < end_at && end_at < stop_at)); } ||
  fail "replay-mix did not list the run's pods before loadgen run started and again before Dispatch was scaled to 0 (start listing ${start_at:-none}, run ${run_at:-none}, end listing ${end_at:-none}, scale to 0 ${stop_at:-none})"
for w in start end; do
  [ -s "$sdir/pods-window-$w.json" ] || fail "replay-mix wrote no pods-window-$w.json"
  cmp -s "$sdir/pods-window-$w.json" "$fake/runner/work/steps/wp/pods-window-$w.json" ||
    fail "replay-mix did not put pods-window-$w.json into the runner's step directory"
  jq -e '.items | any(.metadata.labels["dispatch-loadtest/role"] == "postgres")' "$sdir/pods-window-$w.json" >/dev/null ||
    fail "pods-window-$w.json does not list every pod of the run (no postgres pod): $(jq -c '[.items[].metadata.name]' "$sdir/pods-window-$w.json")"
done
jq -e 'any(.items[]; .metadata.name == "dispatch-5d9c")' "$sdir/pods-window-start.json" >/dev/null ||
  fail "pods-window-start.json does not hold the Dispatch pod running as the window opened"
! jq -e 'any(.items[]; .metadata.name == "dispatch-5d9c")' "$sdir/pods-window-end.json" >/dev/null ||
  fail "pods-window-end.json holds the Dispatch pod the kill deleted in the window, so it was not listed at the window's end"
grep -q '^replay-mix-wp .* -step-parts pod_restarts,pg_statements,hub_store ' "$fake/runner-starts" ||
  fail "loadgen run was not given -step-parts pod_restarts,pg_statements,hub_store: $(grep '^replay-mix-wp ' "$fake/runner-starts")"
# The hub store part's file: each hub pod's claim and peak from the run's readings, in the step and
# in the runner's step directory before judge-input reads it, and shipped with the step's files.
jq -e '[.pods[].pod] == ["nats-0", "nats-1", "nats-2"] and .stop_pct == 80' "$sdir/hub-store.json" >/dev/null ||
  fail "replay-mix wrote no hub-store.json of the three hub pods: $(cat "$sdir/hub-store.json" 2>/dev/null)"
cmp -s "$sdir/hub-store.json" "$fake/runner/work/steps/wp/hub-store.json" || fail "replay-mix did not put hub-store.json into the runner's step directory"
put=$(rline ':/work/steps/wp/hub-store.json')
judge=$(rline 'loadgen judge-input')
{ [ -n "$put" ] && [ -n "$judge" ] && ((put < judge)); } || fail "hub-store.json reached the runner after judge-input ran (put ${put:-none}, judge-input ${judge:-none})"
grep -q 'job-files .* stand-ins.json hub-store.json ' "$fake/kubectl.log" || fail "replay-mix did not ship hub-store.json with the step's files"
grep -q '^scrape-wp .* -meta /work/steps/wp/meta.json ' "$fake/runner-starts" ||
  fail "loadgen scrape-processes was not given -meta /work/steps/wp/meta.json: $(grep '^scrape-wp ' "$fake/runner-starts")"
jq -e '.[] | select(.pod == "dispatch-5d9c") | .address == "10.1.2.3:8766" and .ended == true and .final_log == "final-metrics-dispatch-5d9c.log"' "$sdir/pods.json" >/dev/null ||
  fail "pods.json does not give the Dispatch pod the kill deleted its recorded address 10.1.2.3:8766, ended, by its name: $(cat "$sdir/pods.json")"
jq -e 'all(.[]; .pod != null and .pod != "")' "$sdir/pods.json" >/dev/null || fail "a pods.json record names no pod: $(cat "$sdir/pods.json")"
# A window of 3 h at --rate-multiple 10 writes 1351454 × 10 × (30 + 10800) B, a 171Gi claim's worth,
# more than the copy's default 114Gi claims: refused, naming both, before anything starts.
starts_before=$(wc -l <"$fake/runner-starts")
run_cluster replay-mix --namespace "$ns" big --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour day --duration 3h "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix big: run $run's hub claims are 114Gi each, and its window of 30 + 10800 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 1351454 B/s × (10 × (30 + 10800) + 0 × 0) = 146362468200 B (136.3 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 171Gi; nothing was started" "$tmp/out"; } ||
  fail "replay-mix ran a window its copy's hub claims cannot hold: $(cat "$tmp/out")"
[ "$(wc -l <"$fake/runner-starts")" = "$starts_before" ] && [ ! -e "$run_dir/steps/big" ] ||
  fail "replay-mix started something of a run its hub claims cannot hold: $(tail -n 2 "$fake/runner-starts")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix lists every pod of the run before loadgen run starts and before Dispatch is scaled to 0, into the step and the runner, gives loadgen run -step-parts pod_restarts,pg_statements,hub_store and scrape-processes -meta, puts hub-store.json where judge-input reads and ships it, and pods.json gives a pod killed in the window its recorded address, ended, by name"
}

part_apply_render_refusals() {
# ---- a render refusal at an apply stops the run as a render refusal --------------------------------

local mark sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
# refuse_one: valid refuses the one KIND:VALUE CLUSTER_TEST_REFUSE names, as render_manifest checks
# each value, so only the render that passes that value refuses.
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
local refuse_one='eval "$(declare -f valid | sed "1s/^valid /valid_real /")"; valid() { [ "$1:$2" != "$CLUSTER_TEST_REFUSE" ] || return 1; valid_real "$@"; }'

# apply_manifest: layout split's worker Deployment, the one render that passes DISPATCH_ROLES=worker.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-apply-render-refusal
CLUSTER_TEST_REFUSE=roles:worker run_cluster_override "$refuse_one" up "${up_args[@]}" --dispatch-commit "$commit_ok" --layout split --api-replicas 2
((RC != 0)) || fail "up went on past a render refusal of dispatch-worker: $(cat "$tmp/out")"
{ grep -qF "render: DISPATCH_ROLES value 'worker' is not a valid roles" "$tmp/out" &&
  grep -qF 'rendering manifests/dispatch.yaml failed (above), so kubectl apply was not run' "$tmp/out"; } ||
  fail "up's stop does not name the render refusal of manifests/dispatch.yaml: $(cat "$tmp/out")"
! grep -qF 'kubectl apply of manifests/dispatch.yaml failed' "$tmp/out" || fail "up reported the render refusal of manifests/dispatch.yaml as a kubectl failure"
! grep -q '^  name: dispatch-worker$' "$fake/applied.yaml" || fail "up applied dispatch-worker from a render it refused"

# apply_dispatch_rank: copy step 2's ranking Dispatch.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-apply-render-refusal-rank
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
rm -f -- "$fake/applied.yaml"
CLUSTER_TEST_REFUSE=pod:dispatch-rank run_cluster_override "$refuse_one" copy --namespace "$ns" "${copy_args[@]}"
((RC != 0)) || fail "copy went on past a render refusal of dispatch-rank: $(cat "$tmp/out")"
{ grep -qF "value 'dispatch-rank' is not a valid pod" "$tmp/out" &&
  grep -qF 'copy: rendering dispatch-rank (the ranking Dispatch) from manifests/dispatch.yaml failed (above), so it was not applied' "$tmp/out"; } ||
  fail "copy's stop does not name the render refusal of dispatch-rank: $(cat "$tmp/out")"
! grep -qF 'copy: applying dispatch-rank (the ranking Dispatch) failed' "$tmp/out" || fail "copy reported the render refusal of dispatch-rank as an apply failure"
[ ! -s "$fake/applied.yaml" ] || fail "copy applied something from a dispatch-rank render it refused: $(grep -E '^  name:' "$fake/applied.yaml")"

# apply_dispatch_fleet: replay-mix --fleet's first build.
replay_mix_setup "$tmp/root-apply-render-refusal-fleet"
CLUSTER_TEST_REFUSE=pod:dispatch-aaaaaaaaaaaa run_cluster_override "$refuse_one" replay-mix --namespace "$ns" rf --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:1"
((RC != 0)) || fail "replay-mix went on past a render refusal of a fleet build: $(cat "$tmp/out")"
{ grep -qF "value 'dispatch-aaaaaaaaaaaa' is not a valid pod" "$tmp/out" &&
  grep -qF 'replay-mix: rendering the fleet build dispatch-aaaaaaaaaaaa from manifests/dispatch.yaml failed (above), so it was not applied' "$tmp/out"; } ||
  fail "replay-mix's stop does not name the render refusal of the fleet build: $(cat "$tmp/out")"
! grep -qF 'replay-mix: applying the fleet build dispatch-aaaaaaaaaaaa failed' "$tmp/out" || fail "replay-mix reported the render refusal of a fleet build as an apply failure"
! grep -q '^  name: dispatch-aaaaaaaaaaaa$' "$fake/applied.yaml" || fail "replay-mix applied the fleet build from a render it refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused fleet render exited $RC: $(cat "$tmp/out")"
pass "a render refusal of a manifest apply_manifest applies, of the ranking Dispatch or of a --fleet build stops the run naming the render, with nothing of it applied and no kubectl failure reported"
}

part_hub_store() {
# ---- (ccc) the hub's store watch --------------------------------------------------------------------

# The hub's max_file_store is above each pod's claim (nats-values.yaml), so a pod's disk can fill
# before any stream's limit holds. The watch, a loop of the run's sampler from up on, reads each hub
# pod's data volume; the first reading past HUB_STORE_STOP_PCT of a claim stops the run by name:
# each live command of it takes a TERM and says the pod, its use and its claim, and each runner job
# still running takes a TERM. A claim a KiB under the line, and a read that fails, stop nothing,
# and the step's hub-store.json gives each claim's peak and size, a pod no read reached with none.
local hub_run hub_dir hub_df=$fake/hub-df hub_err=$tmp/hub-command.err
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-hub-store
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
hub_run=$(jq -r .data.run "$fake/lock.json")
hub_dir=$LOADTEST_CLUSTER_ROOT/$hub_run
# shellcheck disable=SC2329 # wait_for calls it by name
hub_sampled() { [ "$(jq -rs '[.[] | select(has("used_bytes")) | .pod] | unique | length' "$hub_dir/hub-store.jsonl" 2>/dev/null)" = 3 ]; }
wait_for "the run's sampler to read each hub pod's data volume into hub-store.jsonl" hub_sampled
grep -qF -- "-n $ns exec nats-2 -c nats -- df -Pk /data" "$fake/kubectl.log" ||
  fail "the sampler read no hub pod's data volume by df in its nats container: $(grep -F 'df -Pk' "$fake/kubectl.log" | head -n 3)"
[ "$(jq -r .hub_claim_gi "$hub_dir/state.json")" = 114 ] && [ "$(grep -c '^ *storage: 114Gi$' "$fake/applied.yaml")" = 1 ] ||
  fail "up alone did not record the default hub claim, 114Gi, in state.json and render the hub's claim template of it: $(jq -c .hub_claim_gi "$hub_dir/state.json"), $(grep -n 'storage:' "$fake/applied.yaml")"
pass "the run's sampler reads each hub pod's data volume, from up on, into hub-store.jsonl, and up alone makes the default hub claim, 114Gi, which state.json records"
mkdir -p "$hub_df"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run "$hub_run"
  # The run's own sampler reads these volumes too; each case below watches them alone.
  stop_daemon sampler
  readings=$RUN_DIR/$HUB_STORE_READINGS
  export FAKE_FAST_SLEEP=$HUB_STORE_POLL_SECONDS FAKE_HUB_DF_DIR=$hub_df
  # hub_polls N: whether the readings hold N or more of each hub pod.
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_polls() { [ "$(jq -rs --argjson n "$1" '[group_by(.pod)[] | select(length >= $n)] | length' "$readings" 2>/dev/null)" = 3 ]; }
  # hub_command ERR NAME: a command of the run that stops on a TERM as up, all, tenfold and
  # replay-mix do (exit_on_signal), registered as each command of a run is, its standard error in
  # ERR; its pid in HUB_CMD.
  hub_command() {
    bash -c 'source "$1"; RUN_DIR=$2; CMD=$3; exit_on_signal; while :; do sleep 1; done' hub-command "$cluster" "$RUN_DIR" "$2" 2>"$1" &
    HUB_CMD=$!
    proc_start "$HUB_CMD" >"$RUN_DIR/commands/$HUB_CMD"
  }

  # Under the line: nats-0 at 50% and then just under 70%, nats-1 a KiB under 80% at every read,
  # and nats-2's read failing.
  rm -f -- "$readings"
  printf '%s\n' '119537664 59768832' '119537664 83676364' >"$hub_df/nats-0"
  printf '%s\n' '119537664 95630131' >"$hub_df/nats-1"
  export FAKE_HUB_DF_FAIL=nats-2
  hub_command "$hub_err.under" up
  under=$HUB_CMD
  hub_store_watch "$readings" &
  watch=$!
  wait_for "two readings of each hub pod under the stop line" hub_polls 2
  kill "$watch" 2>/dev/null || true
  wait "$watch" 2>/dev/null || true
  [ ! -e "$RUN_DIR/$HUB_STORE_STOP" ] || fail "a claim a KiB under 80% stopped the run: $(cat "$RUN_DIR/$HUB_STORE_STOP")"
  kill -0 "$under" 2>/dev/null || fail "a command of the run ended with no claim past 80%: $(cat "$hub_err.under")"
  [ ! -s "$fake/runner-stops" ] || fail "the store watch stopped runner jobs with no claim past 80%: $(cat "$fake/runner-stops")"
  jq -se 'map(select(.pod == "nats-2")) | length > 0 and all(has("error") and (.error | test("nats-2")) and (has("used_bytes") | not))' "$readings" >/dev/null ||
    fail "a failed read is not a reading with its error and no number: $(grep nats-2 "$readings" | head -n 2)"
  OPT=([rate-multiple]=10 [background-multiple]=10 [phase-duration]=1h [duration]=1h)
  hub_store_json >"$tmp/hub-store.json"
  jq -e --argjson poll "$HUB_STORE_POLL_SECONDS" '.stop_pct == 80 and .poll_seconds == $poll and [.pods[].pod] == ["nats-0", "nats-1", "nats-2"]
    and .sizing == {write_bytes_per_second: 1351454, rate_multiple: 10, background_multiple: 10, phase_seconds: 3600, warmup_seconds: 30,
      window_seconds: 3600, need_bytes: 97710124200, claim_bytes: 122406567936}
    and (.pods[0] | .size_bytes == 122406567936 and .peak_used_bytes == 85684596736 and .readings >= 2 and .errors == 0 and (.peak_at | test("Z$")))
    and (.pods[1] | .size_bytes == 122406567936 and .peak_used_bytes == 97925254144)
    and (.pods[2] | .size_bytes == null and .peak_used_bytes == null and .readings == 0 and .errors >= 2 and (.last_error | test("nats-2")))' \
    "$tmp/hub-store.json" >/dev/null ||
    fail "hub-store.json does not give the claims' sizing, each claim's size and peak, and the pod no read reached none: $(cat "$tmp/hub-store.json")"
  # The claim a run's inputs need, never below the floor: at both multiples 10, an hour of phase
  # and an hour of window, 114Gi; three hours of phase, 228Gi; a quarter hour of each, 29Gi; a
  # five-minute phase at --background-multiple 2 and a ten-minute window at multiple 1, and a
  # five-minute window alone at multiple 1, the floor, 20Gi.
  for c in "10 10 1h 1h 97710124200 114" "10 10 3h 1h 195014812200 228" "10 10 15m 15m 24731608200 29" \
    "1 2 5m 10m 1662288420 20" "1 - - 5m 445979820 20"; do
    read -r r m t w bytes gi <<<"$c"
    OPT=([rate-multiple]=$r [duration]=$w)
    [ "$m" = - ] || OPT+=([background-multiple]=$m [phase-duration]=$t)
    hub_claim_inputs
    hub_claim_size
    [ "$HUB_NEED_BYTES $HUB_NEED_GI" = "$bytes $gi" ] ||
      fail "a run at --rate-multiple $r, --background-multiple $m, --phase-duration $t and --duration $w needs $HUB_NEED_BYTES B and a ${HUB_NEED_GI}Gi claim, not $bytes B and ${gi}Gi: $HUB_NEED_WORDS"
  done
  OPT=()
  # A TERM that is not the watch's is said as no stop of the watch's.
  kill -TERM "$under"
  rc=0
  wait "$under" || rc=$?
  ((rc == 143)) || fail "a command of the run TERMed exited $rc, not 143"
  ! grep -qF "store watch" "$hub_err.under" || fail "a command TERMed with no claim past 80% named the store watch: $(cat "$hub_err.under")"
  pass "a claim a KiB under 80% and a failed read stop nothing, and hub-store.json gives each claim's size and peak, a pod no read reached with none"

  # Past the line: nats-1 just under 70%, then a KiB past 80%, with two runner jobs still running.
  rm -f -- "$readings"
  unset FAKE_HUB_DF_FAIL
  printf '%s\n' '119537664 59768832' >"$hub_df/nats-0"
  printf '%s\n' '119537664 83676364' '119537664 95630132' >"$hub_df/nats-1"
  printf '%s\n' '119537664 11953766' >"$hub_df/nats-2"
  printf '%s\n' replay-mix-tf webhooks-tf >"$fake/runner-running"
  hub_command "$hub_err" tenfold
  stopped=$HUB_CMD
  hub_store_watch "$readings" &
  watch=$!
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_stopped() { [ -s "$RUN_DIR/$HUB_STORE_STOP" ] && ! kill -0 "$stopped" 2>/dev/null; }
  wait_for "the store watch to stop the run once nats-1's claim passed 80%" hub_stopped
  rc=0
  wait "$stopped" || rc=$?
  ((rc == 143)) || fail "the command the store watch stopped exited $rc, not 143"
  want="the hub's store watch stopped run $hub_run: nats-1's claim holds 91.2 GiB of its 114.0 GiB (80.0%), past the 80% stop line"
  [ "$(cat "$RUN_DIR/$HUB_STORE_STOP")" = "$want" ] ||
    fail "the store watch's stop does not name the pod, its use and its claim: $(cat "$RUN_DIR/$HUB_STORE_STOP")"
  grep -qF "tenfold: $want" "$hub_err" || fail "the command the store watch stopped does not say why: $(cat "$hub_err")"
  [ "$(sort "$fake/runner-stops" 2>/dev/null)" = "$(printf '%s\n' replay-mix-tf webhooks-tf)" ] ||
    fail "the store watch did not send each runner job still running its SIGTERM: $(cat "$fake/runner-stops" 2>/dev/null)"
  # A later reading past the line stops nothing more: a command of the run that starts after the
  # stop runs on through two more polls.
  hub_command "$hub_err.after" tenfold
  after=$HUB_CMD
  seen=$(wc -l <"$readings")
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_more() { (($(wc -l <"$readings") >= seen + 6)); }
  wait_for "two more polls of each hub pod past the stop" hub_more
  kill "$watch" 2>/dev/null || true
  wait "$watch" 2>/dev/null || true
  kill -0 "$after" 2>/dev/null || fail "a reading past the line after the stop stopped a later command again: $(cat "$hub_err.after")"
  [ "$(wc -l <"$fake/runner-stops")" = 2 ] || fail "a reading past the line after the stop stopped runner jobs again: $(cat "$fake/runner-stops")"
  kill "$after" 2>/dev/null || true
  wait "$after" 2>/dev/null || true
)
pass "the first reading past 80% of a claim stops the run by name: each live command of it says the pod, its use and its claim and exits 143, each runner job still running takes a SIGTERM, and a later reading past the line stops nothing more"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the store watch's cases exited $RC: $(cat "$tmp/out")"
}

part_hub_claims() {
# ---- (ddd) up's wait for the hub's claims -----------------------------------------------------------

# A namespace quota below the run's claims refuses the StatefulSet's claims, so the hub's pods never
# come and its rollout wait would hold up for its whole 15 minutes. After its applies up reads the
# run's claims every 10 s for 120 s and dies naming the missing ones, their size and the run's sum
# of claims, before any rollout wait; with every claim there it reads them once and goes on.
local claims_run
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-hub-claims FAKE_FAST_SLEEP=10 FAKE_HUB_PVCS=nats-0
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
claims_run=$(jq -r .data.run "$fake/lock.json")
{ ((RC == 1)) && grep -qF "up: the hub's claims nats-js-nats-1, nats-js-nats-2 (114Gi each) did not exist within 120 s of its apply; the run's claims sum to 442Gi (the Postgres claim of 100Gi and the hub's 3 × 114Gi), and a namespace quota below them (requests.storage, which the runner cannot read) is the usual cause" "$tmp/out"; } ||
  fail "up with the claims of nats-1 and nats-2 missing did not die naming them, their size, the run's sum of claims and the quota (exit $RC): $(cat "$tmp/out")"
! grep -q ' rollout status ' "$fake/kubectl.log" || fail "up waited on a rollout with the hub's claims missing: $(grep ' rollout status ' "$fake/kubectl.log")"
[ "$(grep -cF -- "-n $ns get pvc -l dispatch-loadtest/run=$claims_run -o name" "$fake/kubectl.log")" = 13 ] && [ "$(grep -cx 10 "$fake/sleep.log")" = 12 ] ||
  fail "up did not read the run's claims every 10 s for 120 s: $(grep -c ' get pvc ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused up exited $RC: $(cat "$tmp/out")"
reset_fake
unset FAKE_HUB_PVCS
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with every hub claim there exited $RC: $(cat "$tmp/out")"
{ [ "$(grep -c ' get pvc -l ' "$fake/kubectl.log")" = 1 ] && ! grep -qx 10 "$fake/sleep.log" 2>/dev/null; } ||
  fail "up with every hub claim there did not read them once and go on: $(grep -c ' get pvc -l ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "up reads the run's hub claims after its applies and, with any missing after 120 s, dies naming them, their size and the run's sum of claims before any rollout wait; with every claim there it reads them once and goes on"
}

# ---- scratch Cloud SQL instances: the tool's Job, the restore into one, prepare and shape ------------
#
# The scratch-instance tool's inputs are the deployment's, so the tests take placeholders: its
# ConfigMap, the key that holds its script, and the prefix every scratch name starts with
# (cloudsql_prefix). Its image is the public one cluster.sh pins.
readonly tool_configmap=example-scratch-tool tool_key=scratch-tool.py
tool_args=(--instance-prefix "$cloudsql_prefix" --tool-configmap "$tool_configmap" --tool-key "$tool_key")
readonly scratch_image=gcr.io/google.com/cloudsdktool/google-cloud-cli@sha256:98c1ee595323614b2047419ac313080c65c033d166eca1f8d642ea6925d47a25
readonly scratch_addr=10.9.8.7
# scratch_env NAME: the DSN env the runner and the restore's pod carry for the scratch instance NAME.
scratch_env() {
  export "DSN_HOST=$scratch_addr" DSN_PORT=5432 DSN_USER=postgres "DSN_PASSWORD=$cloudsql_pw" DSN_SSLMODE=require "DSN_INSTANCE=$1"
}
# delete_after HOURS: the UTC time HOURS from now, as the tool's DELETE_AFTER.
delete_after() {
  date -u -d "@$((EPOCHSECONDS + $1 * 3600))" +%Y-%m-%dT%H:%M:%SZ
}
# The suffix the fake tool gives each instance it creates or clones, as the tool gives one of 6
# random characters; scratch_full PART is the full name it gives from PART.
export FAKE_SCRATCH_SUFFIX=q7x2k9
scratch_full() {
  printf '%s%s-%s' "$cloudsql_prefix" "$1" "$FAKE_SCRATCH_SUFFIX"
}
# scratch_doc: the last Job of the scratch-instance tool the fake kubectl created, as JSON.
scratch_doc() {
  awk '/^---$/ { if (doc != "") last = doc; doc = ""; next } { doc = doc $0 "\n" } END { printf "%s", last }' "$fake/scratch-sql.yaml" |
    PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))'
}
# scratch_verbs: each call of the tool so far, its verb and arguments, one a line.
scratch_verbs() { cut -d' ' -f2- "$fake/scratch-sql-calls" 2>/dev/null || true; }
# kline PATTERN [first|last]: the kubectl.log line of PATTERN's first (or last) match, or nothing.
kline() { grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi; }
# in_order NAME=LINE...: each LINE is set and below the next one's; fails naming them all.
in_order() {
  local kv prev="" ok=true
  for kv in "$@"; do
    [ -n "${kv#*=}" ] || ok=false
    if [ -n "$prev" ] && [ -n "${kv#*=}" ] && ((prev >= ${kv#*=})); then ok=false; fi
    prev=${kv#*=}
  done
  "$ok" || fail "out of order or missing (kubectl.log lines): $*"
}

part_scratch_sql() {
# ---- cluster.sh instance: one verb of the scratch-instance tool in a Job of its own ----------------

local part=t1 inst bad args doc job inst_file created read_at deleted other_image da far long
inst=$(scratch_full "$part")
da=$(delete_after 4) far=$(delete_after 37) long=$(printf 'p%.0s' {1..40})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-scratch-sql FAKE_FAST_SLEEP=10
inst_file=$LOADTEST_CLUSTER_ROOT/instances/instance-$inst.json
# Each refusal names what it refuses, before the tool's Job.
for bad in "create Bad_Part $da|PART 'Bad_Part' is not" "create $long $da|PART '$long' is not" \
  "create $part 2020-01-01T00:00:00Z|DELETE_AFTER '2020-01-01T00:00:00Z' is not a UTC time" "create $part $far|DELETE_AFTER '$far' is not a UTC time" \
  "create $part ${da%Z}|DELETE_AFTER '${da%Z}' is not a UTC time" "create $part 4|DELETE_AFTER '4' is not a UTC time" \
  "create $part $da --tier db-custom-2-7680;id|--tier 'db-custom-2-7680;id' is not" "create $part $da --flag max_connections|--flag 'max_connections' is not" \
  "create $part $da --edition STANDARD|--edition 'STANDARD' is not" "set $inst|set takes NAME and at least one SHAPE flag" \
  "set $inst --tier db-custom-2-7680 --zone us-central1-a|--zone is create's alone" "keep $inst $da|VERB 'keep' is not one of" \
  "clone $inst $da|clone takes SOURCE PART DELETE_AFTER" "clone other-instance $part $da|'other-instance' is not a scratch instance's name" \
  "restart other-instance|'other-instance' is not a scratch instance's name"; do
  read -r -a args <<<"${bad%%|*}"
  run_cluster instance --namespace "$ns" "${tool_args[@]}" "${args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "instance took ${bad%%|*}: $(cat "$tmp/out")"
done
run_cluster instance --namespace "$ns" --tool-configmap "$tool_configmap" --tool-key "$tool_key" delete "$inst"
{ ((RC != 0)) && grep -qF -- '--instance-prefix <prefix> is required' "$tmp/out"; } || fail "instance took no --instance-prefix: $(cat "$tmp/out")"
run_cluster instance --namespace "$ns" --instance-prefix "$cloudsql_prefix" --tool-key "$tool_key" delete "$inst"
{ ((RC != 0)) && grep -qF -- '--tool-configmap <name> is required' "$tmp/out"; } || fail "instance took no --tool-configmap: $(cat "$tmp/out")"
run_cluster instance --namespace "$ns" "${tool_args[@]}" --scratch-sql-image not-a-digest delete "$inst"
{ ((RC != 0)) && grep -qF -- "--scratch-sql-image 'not-a-digest' is not" "$tmp/out"; } || fail "instance took an image named by no digest: $(cat "$tmp/out")"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused instance call created the tool's Job: $(cat "$fake/scratch-sql-calls")"

# create: the verb and its arguments as the Job's args list, the tool's instance line kept.
run_cluster instance --namespace "$ns" "${tool_args[@]}" create "$part" "$da" --tier db-custom-N4-48-393216 --edition ENTERPRISE_PLUS --regional \
  --data-cache --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200 --flag max_connections=500 --flag cloudsql.iam_authentication=on --zone us-central1-a
((RC == 0)) || fail "instance create exited $RC: $(cat "$tmp/out")"
doc=$(scratch_doc) || fail "the tool's Job is not YAML: $(cat "$fake/scratch-sql.yaml")"
jq -e --arg p "$part" --arg da "$da" '.spec.template.spec.containers[0].args == ["create", $p, $da, "--tier", "db-custom-N4-48-393216", "--edition", "ENTERPRISE_PLUS",
  "--regional", "--data-cache", "--storage-type", "HYPERDISK_BALANCED", "--iops", "60000", "--throughput", "1200", "--flag", "max_connections=500",
  "--flag", "cloudsql.iam_authentication=on", "--zone", "us-central1-a"]' <<<"$doc" >/dev/null ||
  fail "the tool's Job does not carry the verb and its arguments as its args list: $(jq -c '.spec.template.spec.containers[0].args' <<<"$doc")"
jq -e --arg img "$scratch_image" --arg cm "$tool_configmap" --arg key "$tool_key" '.spec.template.spec as $s | $s.containers[0] as $c
  | $c.image == $img and $c.command == ["python3", ("/opt/dispatch-scratch-sql/" + $key)]
  and $s.serviceAccountName == "dispatch-copy-restore" and $s.automountServiceAccountToken == true and $s.restartPolicy == "Never"
  and $s.hostAliases == [{ip: "199.36.153.8", hostnames: ["sqladmin.googleapis.com"]}]
  and $s.volumes[0].configMap.name == $cm and ($s.volumes[0].configMap | has("items") | not)
  and $c.volumeMounts[0].mountPath == "/opt/dispatch-scratch-sql" and $c.volumeMounts[0].readOnly == true
  and .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 8100
  and ([$c.env[] | select(.name == "DISPATCH_SCRATCH_WAIT") | .value] == ["7200"])' <<<"$doc" >/dev/null ||
  fail "the tool's Job is not the pinned image running the ConfigMap's script from /opt/dispatch-scratch-sql as the restore identity, with the whole ConfigMap mounted there, sqladmin.googleapis.com at Google's private address, backoffLimit 0, the tool's wait and a margin as its deadline and DISPATCH_SCRATCH_WAIT that deadline less the margin: $doc"
jq -e --arg i "$inst" --arg a "$scratch_addr" '.name == $i and .address == $a and .secret == ($i + "-login") and .tier == "db-custom-N4-48-393216"
  and .edition == "ENTERPRISE_PLUS" and .zone == "us-central1-a"' "$inst_file" >/dev/null 2>&1 ||
  fail "instance create did not keep the tool's instance line under the name the tool gave: $(ls "$LOADTEST_CLUSTER_ROOT/instances")"
grep -qF "\"address\":\"$scratch_addr\"" "$tmp/out" || fail "instance create did not print the instance line: $(cat "$tmp/out")"
# The Job's log is read once it has ended, and the Job deleted after.
job=$(jq -r .metadata.name <<<"$doc")
created=$(awk -v j="$job" '$1 == "create" && $2 == j { print $3 }' "$fake/scratch-sql-events")
read_at=$(kline "logs job/$job")
deleted=$(awk -v j="$job" '$1 == "delete" && $2 == j { print $3 }' "$fake/scratch-sql-events")
in_order "create=$created" "log=$read_at" "delete=$deleted"

# A failed create: the tool's reason and exit status, one Job, deleted, never retried, and no
# instance file.
rm -f -- "$inst_file"
: >"$fake/scratch-sql-calls"
FAKE_SCRATCH_SQL_FAIL=create run_cluster instance --namespace "$ns" "${tool_args[@]}" create "$part" "$da"
((RC == 1)) || fail "a failed create exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'Cloud SQL refused the operation: quota exceeded for the tier' "$tmp/out" && grep -qF '(exit 1)' "$tmp/out" && grep -qF 'It is not retried' "$tmp/out"; } ||
  fail "the tool's failure does not carry its reason, its exit status and that it is not retried: $(cat "$tmp/out")"
[ "$(wc -l <"$fake/scratch-sql-calls")" = 1 ] || fail "a failed create ran the tool more than once: $(cat "$fake/scratch-sql-calls")"
[ "$(scratch_verbs)" = "create $part $da" ] || fail "a create without --zone gave the tool a zone: $(scratch_verbs)"
job=$(scratch_doc | jq -r .metadata.name)
grep -q "^delete $job " "$fake/scratch-sql-events" || fail "the failed tool's Job $job was not deleted: $(cat "$fake/scratch-sql-events")"
[ -z "$(ls "$LOADTEST_CLUSTER_ROOT/instances/"instance-*.json 2>/dev/null)" ] || fail "a failed create kept an instance file: $(ls "$LOADTEST_CLUSTER_ROOT/instances")"

# --scratch-sql-image runs the tool of another image; delete prints no instance line.
other_image=gcr.io/example/scratch-tool@sha256:$(printf 'c%.0s' {1..64})
run_cluster instance --namespace "$ns" "${tool_args[@]}" --scratch-sql-image "$other_image" delete "$inst"
((RC == 0)) || fail "instance delete exited $RC: $(cat "$tmp/out")"
[ "$(scratch_doc | jq -c '[.spec.template.spec.containers[0].image, .spec.template.spec.containers[0].args]')" = "[\"$other_image\",[\"delete\",\"$inst\"]]" ] ||
  fail "instance --scratch-sql-image did not run delete in that image: $(scratch_doc | jq -c .spec.template.spec.containers[0])"
pass "cluster.sh instance validates the verb and each argument (create's and clone's PART, every full NAME, and a DELETE_AFTER that is no UTC time after now and within 36 hours among them) before any Job, runs the tool in a Job of the pinned image (or --scratch-sql-image's) as the restore identity with the whole ConfigMap mounted and the verb and its arguments as the args list, keeps a create's instance line under the name the tool gave, names a failed verb's reason and exit status and runs it once, and deletes the Job after reading its log either way"
}

part_restore_cloudsql() {
# ---- restore into a Cloud SQL instance: a guard before every write, the login in the pod alone -----

local run run_dir doc want restore_at runner_guard_at
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf --warmup 45s "${embed_args[@]}")
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --db-empty
{ ((RC != 0)) && grep -qF -- '--db-empty is only for --database cloudsql' "$tmp/out"; } || fail "up on the pod took --db-empty: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --db-empty"
# On an instance that holds no database dispatch yet, up opens nothing on it.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
((RC == 0)) || fail "up --database cloudsql --db-empty exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "up --db-empty ran a target guard on an instance that holds no dispatch yet: $(cat "$fake/guard-runs")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --run-start "$restore_start" --jobs 8
((RC == 0)) || fail "restore into the Cloud SQL instance exited $RC: $(cat "$tmp/out")"
# In the pod, in order: the guard on postgres (-restore-create), the create of dispatch, the guard on
# dispatch, the restore, then pg_stat_statements.
[ "$(sed -n 1,5p "$fake/pod-calls")" = "guard postgres restore-create
psql postgres create database dispatch
guard dispatch
restore
psql dispatch create extension if not exists pg_stat_statements" ] ||
  fail "the restore's pod did not run the guard on postgres before create database, then the guard on dispatch before the restore: $(cat "$fake/pod-calls")"
[ ! -s "$fake/guard-runs" ] || fail "something opened the instance from the runner before the restore's guard: $(cat "$fake/guard-runs")"
# The Job's pod reads the login Secret as secretKeyRef env and the address as values.
doc=$(awk '/^# restore.yaml:/ { on = 1; doc = "" } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml")
for want in "name: $cloudsql_secret" 'key: user' 'key: password' "value: \"$cloudsql_host\"" 'value: require' "value: \"$cloudsql_instance\"" \
  "bucketName: $restore_bucket" 'serviceAccountName: dispatch-copy-restore'; do
  grep -qF -- "$want" <<<"$doc" || fail "the restore Job lacks '$want': $doc"
done
# The login reaches psql in its environment and loadgen in a file, and is on no command line and in
# no recorded file.
! grep -q 'login=none' "$fake/psql-runs" || fail "a psql of the restore's pod had its login from somewhere other than its environment: $(grep login=none "$fake/psql-runs")"
[ "$(grep -c -- ' -dsn-file ' "$fake/loadgen.log")" = 3 ] || fail "loadgen in the restore's pod did not read each DSN from a file: $(cat "$fake/loadgen.log")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/loadgen.log" "$fake/psql-runs" "$fake/restore-runs" "$fake/created.yaml" "$run_dir" ||
  fail "the login's password is on a command line or in a recorded file"
jq -e --arg s "$restore_snapshot" --arg p "$restore_prefix" --arg r "$restore_start" '.restore.snapshot == $s and .restore.dump_prefix == $p
  and .restore.run_start == $r and .restore.size_bytes == 10737418240' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the restore: $(jq -c .restore "$run_dir/state.json")"
grep -qF "restore done: the dump's snapshot $restore_snapshot, the run's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job was not deleted once: $(cat "$fake/restore-job.log")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF 'restored from a dump, whose snapshot the copy reads' "$tmp/out"; } || fail "copy took --recovery-point after the restore: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"

# An instance that already holds dispatch: the first guard refuses, naming it, and nothing is written.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql-held
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
((RC == 0)) || fail "up --db-empty exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
: >"$fake/cloudsql-dispatch-db"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 1)) || fail "restore into an instance that holds dispatch exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'already holds database "dispatch"' "$tmp/out" || fail "the refusal does not name dispatch: $(cat "$tmp/out")"
[ "$(cat "$fake/pod-calls")" = "guard postgres restore-create" ] || fail "the restore's pod went on after its guard refused: $(cat "$fake/pod-calls")"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the refused restore's Job was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the refused restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster down --namespace "$ns"

# tenfold --database cloudsql restores the dump in place of --recovery-point.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql-tenfold FAKE_FAST_SLEEP='70 30'
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA --recovery-point "$copy_recovery" "${mix_args[@]}"
{ ((RC != 0)) && grep -qF -- '--recovery-point is for a source no restore loaded' "$tmp/out"; } ||
  fail "tenfold took --recovery-point beside the dump: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing --recovery-point beside the dump"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA --run-start "$restore_start" "${mix_args[@]}"
((RC == 0)) || fail "tenfold --database cloudsql with the dump exited $RC: $(cat "$tmp/out")"
grep -qF " sh /dump $restore_prefix $restore_start 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump at the run's start: $(cat "$fake/restore-runs" 2>/dev/null)"
restore_at=$(kline 'exec restore-q8x4m -c restore')
runner_guard_at=$(kline "-c runner -- sh -c DSN_DBNAME=")
in_order "restore=$restore_at" "runner-guard=$runner_guard_at"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -run-start $restore_start -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply on the restored instance is not from the dump's snapshot at the default counts: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
! grep -q -- '-recovery-point' "$fake/runner-starts" || fail "a call on the restored instance carries -recovery-point"
grep -q -- '-warmup 45s ' "$fake/runner-starts" || fail "tenfold --warmup 45s did not reach loadgen run: $(grep -- 'run -source mix' "$fake/runner-starts")"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down"
pass "restore on a Cloud SQL instance runs in its pod, in order, the guard on postgres with -restore-create, create database dispatch, the guard on dispatch, loadgen restore and pg_stat_statements, with the login from the run's Secret in the pod's env alone, refuses an instance that holds dispatch before any write, records the restore as the pod's does; up --db-empty opens nothing on the instance, and tenfold --database cloudsql restores the dump in place of --recovery-point"
}

part_prepare() {
# ---- prepare: the copy at ten times on a new scratch instance, as one Job ---------------------------

local part=prep1 inst m1inst verbs clone_at m1_delete_at run_dir bad flags m1 m10 steps before=$tmp/before-multiply.sql fill=$tmp/fill.sql da nprofile=$tmp/neighbour-profile.json
inst=$(scratch_full "$part") m1inst=$(scratch_full "$part-m1")
printf '{"schema": 1, "groups": [{"name": "broker"}, {"name": "daemons"}]}\n' >"$nprofile"
da=$(delete_after 24)
printf 'alter table embeddings add column vector_a2 vector(1536);\n' >"$before"
printf 'call fill_meaning_vectors_to_done();\n' >"$fill"
local prep_base=(--instance-part "$part" --delete-after "$da" --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000
  --flag max_connections=1000 --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --private-projects ACME,BETA --multiple 10
  --run-start "$restore_start" --before-multiply-sql "$before" --before-multiply-sql "$fill"
  --neighbour-profile "$nprofile" "${tool_args[@]}")
local prep_args=("${prep_base[@]}" --prod-address "$cloudsql_prod_addr" --maintenance-work-mem 2GB --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --graph-build-timeout 18h)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare FAKE_FAST_SLEEP='70 30 10' FAKE_COPY_MULTIPLE=12
scratch_env "$inst"
# Each refusal comes before the tool's create.
for bad in "|--prod-address <ip> is required" "--prod-address $cloudsql_prod_addr --db-host 10.1.1.1|prepare takes no --db-host" \
  "--prod-address $cloudsql_prod_addr --database incluster|prepare takes no --database" \
  "--prod-address $cloudsql_prod_addr --flag shared_buffers=50GB|keeps Cloud SQL's default shared_buffers" \
  "--prod-address $cloudsql_prod_addr --recovery-point $copy_recovery|prepare takes no --recovery-point" \
  "--prod-address $cloudsql_prod_addr --maintenance-work-mem 2G|--maintenance-work-mem '2G' is not" \
  "--prod-address $cloudsql_prod_addr --instance $inst|prepare takes no --instance" \
  "--prod-address $cloudsql_prod_addr --graph-wait-estimate 2h|prepare takes no --graph-wait-estimate" \
  "--prod-address $cloudsql_prod_addr --graph-wait-measured 45m|prepare takes no --graph-wait-measured" \
  "--prod-address $cloudsql_prod_addr --graph-build-timeout 2x|--graph-build-timeout '2x' is not" \
  "--prod-address $cloudsql_prod_addr --graph-start-bound 2h|prepare takes no --graph-start-bound"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "prepare took '${bad%%|*}': $(cat "$tmp/out")"
done
write_lock lt-20261201t000000-beef "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC != 0)) && grep -qF 'holds the lock of run lt-20261201t000000-beef' "$tmp/out"; } || fail "prepare created an instance while another run held the namespace: $(cat "$tmp/out")"
rm -f -- "$fake/lock.json"
no_create || fail "a refused prepare created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused prepare ran the tool: $(cat "$fake/scratch-sql-calls")"

FAKE_MIGRATE=carries run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
verbs=$(scratch_verbs)
[ "$(sed -n 1p <<<"$verbs")" = "create $part $da --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000 --flag max_connections=1000" ] &&
  [[ $(sed -n 2p <<<"$verbs") =~ ^clone\ $inst\ $part-m1\ [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] &&
  [ "$(sed -n '3,$p' <<<"$verbs")" = "delete $m1inst" ] ||
  fail "prepare's tool calls are not the create from PART with its SHAPE flags, the 1x clone PART-m1 of the instance and that clone's delete alone: $verbs"
# up named the instance by the name and Secret of the tool's instance line, and opened nothing on it.
jq -e --arg h "$scratch_addr" --arg i "$inst" --arg p "$cloudsql_prod_addr" --arg x "$cloudsql_prefix" '.database == "cloudsql"
  and .cloudsql == {host: $h, port: "5432", instance: $i, login_secret: ($i + "-login"), prod_address: $p, instance_prefix: $x}' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the tool's instance, its address and its login Secret: $(jq -c .cloudsql "$run_dir/state.json")"
# The steps in order: the create, up, the restore's pod (its own guard first), the head's migrate
# Job on dispatch, the SQL before the multiply, the fill's row read, dispatch-fill (a Dispatch with
# no NATS) up until the row reads done, then down and deleted, the drop of the meaning graphs, the
# login's maintenance_work_mem, the 1x clone; then the copy (its ranking copy, the multiply, its
# Dispatch, its seed-finish), the 10x count with -compare, the neighbour seed, the freeze, the
# checkpoint, job-files, down.
clone_at=$(awk '$2 == "clone" { print $1; exit }' "$fake/scratch-sql-calls")
m1_delete_at=$(awk -v i="$m1inst" '$2 == "delete" && $3 == i { print $1; exit }' "$fake/scratch-sql-calls")
in_order "create=$(head -n1 "$fake/scratch-sql-calls" | cut -d' ' -f1)" "up=$(kline 'apply --server-side')" \
  "restore=$(kline 'exec restore-q8x4m -c restore')" "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")" \
  "before-multiply-1=$(kline '/work/before-multiply-1.sql')" "before-multiply-2=$(kline '/work/before-multiply-2.sql')" \
  "fill-read=$(kline 'from public.meaning_vectors_fill where singleton')" \
  "fill-nats-off=$(kline 'set env deployment/dispatch-fill DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE-')" \
  "fill-up=$(kline 'scale deployment dispatch-fill --replicas 1')" "fill-done=$(kline 'from public.meaning_vectors_fill where singleton' last)" \
  "fill-down=$(kline 'scale deployment dispatch-fill --replicas 0')" "fill-deleted=$(kline 'delete deployment/dispatch-fill')" \
  "drop=$(kline 'drop index public."meaning_vectors_p1_hnsw"')" \
  "maintenance-work-mem=$(kline "alter role current_user set maintenance_work_mem = '2GB'")" "clone=$clone_at" \
  "rank-make=$(kline 'copy-rank-make')" "rank-drop=$(kline 'copy-rank-drop')" "multiply=$(kline 'copy-multiply')" \
  "dispatch-up=$(kline 'scale deployment dispatch --replicas 1')" "fills=$(kline 'copy-seed-finish')" "m10=$(kline '-out /work/copy/hnsw-m10.json')" \
  "neighbour-seed=$(kline '/work/loadgen neighbour-seed')" \
  "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" "checkpoint=$(kline 'CHECKPOINT')" "job-files=$(kline 'sh -c cd /work/copy ')" \
  "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
[ "$(grep -c "^psql dispatch select case when done then 'done'" "$fake/pod-calls")" = 2 ] ||
  fail "prepare did not read the fill's row before dispatch-fill and again until it was done: $(grep meaning_vectors_fill "$fake/pod-calls")"
# Beside the copy, on the clone: its guard, dispatch-m1 (a Dispatch with no NATS) up, seed-finish
# -only meaning_vectors, dispatch-m1 down and deleted, the 1x count, the clone's delete; all of it
# before the 10x count, which waits for it (the join). The 1x count, started before the copy's last
# step, returned only after it (the fake holds it), so the two sides ran at once.
in_order "clone=$clone_at" "m1-guard=$(kline "DSN_INSTANCE=$m1inst")" \
  "m1-nats-off=$(kline 'set env deployment/dispatch-m1 DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE-')" \
  "m1-up=$(kline 'scale deployment dispatch-m1 --replicas 1')" "m1-seed-finish=$(kline '-only meaning_vectors')" \
  "m1-down=$(kline 'scale deployment dispatch-m1 --replicas 0')" "m1-deleted=$(kline 'delete deployment/dispatch-m1')" \
  "m1=$(kline '-out /work/copy/hnsw-m1.json')" "m1-delete=$m1_delete_at" "m10=$(kline '-out /work/copy/hnsw-m10.json')"
in_order "m1=$(kline '-out /work/copy/hnsw-m1.json')" "copy-last-step=$(kline 'copy-rank-copy')" "m1-delete=$m1_delete_at"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF '/work/loadgen seed-finish -pg-file "$f" -only meaning_vectors -timeout 18h' "$fake/runner-starts" &&
  grep -A1 -- '^prepare-m1-seed-finish ' "$fake/runner-starts" | grep -qxF 'DSN_HOST=10.9.8.11' ||
  fail "the 1x clone's graph build is not loadgen seed-finish -only meaning_vectors -timeout --graph-build-timeout on the clone's address: $(grep -A3 -- '-seed-finish ' "$fake/runner-starts")"
# --graph-build-timeout is the copy's seed-finish's -timeout too, which builds the graphs at the
# multiple.
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 18h( sh)?$' ||
  fail "the copy's seed-finish does not take --graph-build-timeout as its -timeout: $(grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts")"
grep -qF "DSN_HOST=10.9.8.11" "$fake/guard-runs" && grep -qF "DSN_INSTANCE=$m1inst" "$fake/guard-runs" ||
  fail "no target guard ran on the 1x clone before its server: $(cat "$fake/guard-runs")"
# Each server with no NATS is its own Deployment on its own database's address and login, with no
# GitHub fake's settings.
grep -qx '  name: dispatch-fill' "$fake/applied.yaml" && grep -qx '  name: dispatch-m1' "$fake/applied.yaml" &&
  grep -qF "name: $m1inst-login" "$fake/applied.yaml" && grep -qF '10.9.8.11' "$fake/applied.yaml" ||
  fail "dispatch-fill and dispatch-m1 were not applied, dispatch-m1 on the clone's address and login Secret: $(grep -n 'name: dispatch-\|10.9.8' "$fake/applied.yaml")"
# Each call's script spans lines of hnsw-runs; the first is the count at multiple 1 on the clone, the
# second at ten times on the instance.
m1=$(awk '/^sh -c # hnsw-count$/ { n++ } n == 1' "$fake/hnsw-runs")
m10=$(awk '/^sh -c # hnsw-count$/ { n++ } n == 2' "$fake/hnsw-runs")
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
{ [[ $m1 == *DSN_DBNAME=dispatch$'\n'DSN_HOST=10.9.8.11$'\n'DSN_INSTANCE=$m1inst$'\n'* && $m1 == *'/work/loadgen hnsw-count -pg-file "$f" -multiple 1 -out /work/copy/hnsw-m1.json'* ]] &&
  [[ $m10 == *DSN_DBNAME=dispatch$'\n'* && $m10 != *DSN_HOST=* && $m10 == *'/work/loadgen hnsw-count -pg-file "$f" -multiple 12 -out /work/copy/hnsw-m10.json -compare /work/copy/hnsw-m1.json'* ]]; } ||
  fail "the counts are not at multiple 1 on the clone and at copy.json's multiple with -compare on the instance: $(cat "$fake/hnsw-runs")"
grep -qxF 'psql dispatch drop index public."meaning_vectors_p0_hnsw"' "$fake/pod-calls" && grep -qxF 'psql dispatch drop index public."meaning_vectors_p1_hnsw"' "$fake/pod-calls" ||
  fail "prepare did not drop each meaning graph on dispatch: $(cat "$fake/pod-calls")"
[ "$(grep -c 'VACUUM (FREEZE, ANALYZE)\|CHECKPOINT' "$fake/pod-calls")" = 2 ] && grep -q '^psql dispatch VACUUM (FREEZE, ANALYZE)$' "$fake/pod-calls" ||
  fail "prepare did not freeze and checkpoint database dispatch once each: $(cat "$fake/pod-calls")"
! grep -q 'login=none' "$fake/psql-runs" || fail "a psql of prepare had its login from somewhere other than its environment"
grep -qE "^$(basename "$run_dir") instance.json copy.json hnsw-m1.json hnsw-m10.json prepare.json neighbour-seed.json$" "$fake/job-files-runs" ||
  fail "prepare's job-files does not ship the instance, the copy, the two counts, prepare.json and neighbour-seed.json: $(cat "$fake/job-files-runs")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qxF 'DSN_DBNAME=dispatch' "$fake/neighbour-runs" &&
  grep -qF "/work/loadgen neighbour-seed -dsn-file \"\$f\" -profile /work/copy/neighbour-profile.json -instance $inst -prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix -out /work/copy/neighbour-seed.json" "$fake/neighbour-runs" ||
  fail "loadgen neighbour-seed did not run on the instance's DSN with the profile, the instance, production's address and the prefix: $(cat "$fake/neighbour-runs" 2>/dev/null)"
cmp -s "$nprofile" "$fake/runner/work/copy/neighbour-profile.json" || fail "the neighbour profile was not staged in the runner"
cmp -s "$fake/runner/work/copy/instance.json" "$LOADTEST_CLUSTER_ROOT/instances/instance-$inst.json" ||
  fail "the runner's instance.json is not the tool's instance line: $(cat "$fake/runner/work/copy/instance.json" 2>/dev/null)"
steps=$(jq -r '[.steps[].step] | join(" ")' "$fake/runner/work/copy/prepare.json" 2>/dev/null)
[ "$steps" = "create up restore migrate before-multiply-1 before-multiply-2 fill drop-meaning-graphs maintenance-work-mem clone-m1 copy fills-after-multiply graph-build-1x hnsw-m1 delete-m1 hnsw-m10 neighbour-seed vacuum checkpoint" ] ||
  fail "prepare.json's steps are not each step in order: '$steps'"
grep -q "^psql dispatch .*/work/before-multiply-1.sql$" "$fake/pod-calls" && grep -q "^psql dispatch .*/work/before-multiply-2.sql$" "$fake/pod-calls" ||
  fail "each SQL before the multiply did not run on dispatch: $(cat "$fake/pod-calls")"
{ cmp -s "$before" "$fake/restore/work/before-multiply-1.sql" && cmp -s "$fill" "$fake/restore/work/before-multiply-2.sql"; } ||
  fail "the files before the multiply did not reach the SQL pod in the order given: $(head -n1 "$fake/restore/work/before-multiply-"*.sql 2>/dev/null)"
jq -e --arg i "$inst" --arg s "$restore_snapshot" '.instance.name == $i and .snapshot == $s and .database_size_bytes == 10737418240
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and ([.steps[] | {(.step): .}] | add) as $t | $t["fills-after-multiply"].started_at >= $t.copy.started_at and $t["fills-after-multiply"].ended_at <= $t.copy.ended_at
  and .meaning_graphs_dropped.indexes == ["meaning_vectors_p0_hnsw", "meaning_vectors_p1_hnsw"]
  and .meaning_graphs_dropped.sql == ["drop index public.\"meaning_vectors_p0_hnsw\"", "drop index public.\"meaning_vectors_p1_hnsw\""]
  and (.meaning_graphs_dropped.listed_by | test("pg_inherits") and test("meaning_vectors") and test("_hnsw"))
  and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}
  and .run_start == "2026-12-19T10:00:00Z" and ((has("graph_wait_estimate") or has("graph_wait_measured") or has("first_wave_replay_start")) | not)
  and .frozen_at == ([.steps[] | select(.step == "checkpoint")][0].ended_at) and (.frozen_at | test("^[0-9]{4}-")) and .graph_build_timeout == "18h"' \
  "$fake/runner/work/copy/prepare.json" >/dev/null ||
  fail "prepare.json lacks the instance, the dump's snapshot, the size, a step's times, the fills inside the copy, the dropped graphs, the --dispatch-env, --run-start or frozen_at, or records a graph wait: $(cat "$fake/runner/work/copy/prepare.json")"
# The restore and copy hold the dump's snapshot to 24 hours before --run-start, the time the first
# wave's clones are made.
grep -qF " sh /dump $restore_prefix 2026-12-19T10:00:00Z 4" "$fake/restore-runs" ||
  fail "the restore's run start is not --run-start: $(cat "$fake/restore-runs" 2>/dev/null)"
[ "$(jq -r '"\(.restore.run_start) \(.copy.run_start)"' "$run_dir/state.json")" = "2026-12-19T10:00:00Z 2026-12-19T10:00:00Z" ] &&
  grep -qF -- '-run-start 2026-12-19T10:00:00Z' "$fake/kubectl.log" ||
  fail "the copy's run start is not --run-start: $(jq -c '[.restore.run_start, .copy.run_start]' "$run_dir/state.json")"
# --dispatch-env is set on each Dispatch Deployment prepare starts, the copy's, the ranking one and
# the two with no NATS, before it first serves.
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on')" "dispatch-serves=$(kline 'scale deployment dispatch --replicas 1')"
in_order "rank-env=$(kline 'set env deployment/dispatch-rank DISPATCH_MEANING_VECTOR_ARMS=on')" "rank-serves=$(kline 'scale deployment dispatch-rank --replicas 1')"
in_order "fill-env=$(kline 'set env deployment/dispatch-fill DISPATCH_MEANING_VECTOR_ARMS=on')" "fill-serves=$(kline 'scale deployment dispatch-fill --replicas 1')"
in_order "m1-env=$(kline 'set env deployment/dispatch-m1 DISPATCH_MEANING_VECTOR_ARMS=on')" "m1-serves=$(kline 'scale deployment dispatch-m1 --replicas 1')"
[ ! -f "$fake/lock.json" ] || fail "prepare did not run down"
grep -qF "prepare: the instance $inst holds the prepared copy" "$tmp/out" || fail "prepare did not name the instance it keeps: $(cat "$tmp/out")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/loadgen.log" "$fake/psql-runs" "$fake/hnsw-runs" "$fake/neighbour-runs" "$run_dir" ||
  fail "the instance's password is on a command line or in a recorded file"

# An index whose bytes or distinct indexed values at ten times are below 0.9 times the multiples'
# ratio times its count at multiple 1 is no copy at ten times: prepare stops before the freeze, runs
# down and leaves the instance, naming it and its delete command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-refused
FAKE_HNSW=refuse run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" --prod-address "$cloudsql_prod_addr"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 20h( sh)?$' &&
  grep -qF -- '-only meaning_vectors -timeout 20h' "$fake/runner-starts" ||
  fail "prepare's seed-finishes do not take --graph-build-timeout's default, 20h: $(grep -A8 -- '-seed-finish ' "$fake/runner-starts")"
((RC == 1)) || fail "prepare whose 10x count was refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'index meaning_vectors_p0_hnsw holds 81234567 bytes' "$tmp/out" || fail "prepare's stop does not name the refused index and its basis: $(cat "$tmp/out")"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" || fail "prepare froze a copy the count refused: $(cat "$fake/pod-calls")"
[ ! -f "$fake/lock.json" ] || fail "the refused prepare did not run down"
grep -qF -- "instance --namespace $ns --instance-prefix $cloudsql_prefix --tool-configmap $tool_configmap --tool-key $tool_key delete $inst" "$tmp/out" ||
  fail "the refused prepare does not name the instance's delete command: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create clone delete" ] && grep -qx "delete $m1inst" <(scratch_verbs) ||
  fail "the refused prepare deleted the instance a person reads, or not its 1x clone: $(scratch_verbs)"

# A fill paused for a backup stops prepare before any server starts on it, naming it; the instance
# is left with its delete command, and no clone is made.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-paused
FAKE_FILL_STATE=paused run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare on a paused fill exited $RC, not 1: $(cat "$tmp/out")"
grep -qF "meaning_vectors fill is paused" "$tmp/out" || fail "prepare's stop does not name the paused fill: $(cat "$tmp/out")"
! grep -qF 'dispatch-fill' "$fake/kubectl.log" || fail "prepare started dispatch-fill on a paused fill"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = create ] || fail "prepare on a paused fill cloned or deleted an instance: $(scratch_verbs)"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare on a paused fill does not name the instance's delete command: $(cat "$tmp/out")"

# A failed 1x reading on the clone stops prepare, naming it, deletes the clone once, runs down and
# leaves the instance; nothing is frozen.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-m1-failed
FAKE_HNSW=fail-m1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose 1x reading failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qF "the 1x reading on the clone $m1inst failed" "$tmp/out" && grep -qF 'canceling statement due to statement timeout' "$tmp/out" ||
  fail "prepare's stop does not name the failed 1x reading and its error: $(cat "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] && ! grep -qx "delete $inst" <(scratch_verbs) ||
  fail "the failed 1x reading did not delete its clone once, alone: $(scratch_verbs)"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" && ! grep -qF -- '-out /work/copy/hnsw-m10.json' "$fake/kubectl.log" ||
  fail "prepare went on to the 10x count or the freeze after a failed 1x reading"
[ ! -f "$fake/lock.json" ] || fail "prepare whose 1x reading failed did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare whose 1x reading failed does not name the instance's delete command: $(cat "$tmp/out")"

# A failed multiply stops prepare and deletes the 1x clone once, wherever its reading had got to.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-copy-failed
FAKE_COPY_FULL_FAIL_ONCE=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose multiply failed exited $RC, not 1: $(cat "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] || fail "the failed multiply did not delete the 1x clone once: $(scratch_verbs)"
! grep -qF -- '-out /work/copy/hnsw-m10.json' "$fake/kubectl.log" || fail "prepare counted at ten times after a failed multiply"
[ ! -f "$fake/lock.json" ] || fail "prepare whose multiply failed did not run down"

# A failed SQL before the multiply stops prepare there, before any copy step, runs down and leaves
# the instance.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-sql-failed
FAKE_SQL_FILE_FAIL=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose SQL before the multiply failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'embeddings_missing' "$tmp/out" || fail "prepare's stop does not say why the SQL failed: $(cat "$tmp/out")"
! grep -q 'copy-rank-make\|copy-multiply' "$fake/kubectl.log" || fail "prepare went on to copy after a failed SQL"
[ ! -f "$fake/lock.json" ] || fail "the failed prepare did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "the failed prepare does not name the instance's delete command: $(cat "$tmp/out")"
pass "prepare runs the tool's create from PART, up on the name and login Secret of its instance line (opening nothing there) with --dispatch-env set on every Dispatch it starts before it serves, the restore's guarded steps, the head's migrate Job on dispatch, each --before-multiply-sql in the order given, the meaning_vectors fill by dispatch-fill (a Dispatch with no NATS) until its row reads done, the drop of each meaning graph (in prepare.json), the login's maintenance_work_mem, the 1x clone; then, at once, on the clone its guard, dispatch-m1 with no NATS and seed-finish -only meaning_vectors, the 1x HNSW count and the clone's delete, and on the instance copy with its seed-finish timed as fills-after-multiply, joined before the 10x count with -compare; loadgen neighbour-seed, VACUUM (FREEZE, ANALYZE) and CHECKPOINT, job-files of instance.json, copy.json, the counts, prepare.json (frozen_at among its fields) and neighbour-seed.json, then down, keeping the instance; the restore and copy take --run-start as their run start, and prepare refuses --graph-wait-estimate, --graph-wait-measured and --graph-start-bound; a paused fill stops it before any server, a refused compare before the freeze naming the index, a failed 1x reading or multiply deletes the clone once, a failed SQL stops it before the copy, and each leaves the instance with its delete command"
}

part_shape() {
# ---- shape: one shape's run on a clone of the prepared copy, as one Job ------------------------------

local part=shape1 inst prep=${cloudsql_prefix}prep1-a1b2c3 run_dir bad flags reuse=$tmp/shape-copy.json da
inst=$(scratch_full "$part")
local hot=$tmp/hot-set.txt rels=$tmp/prewarm-relations.txt k down_at delete_at verbs at nprofile=$tmp/shape-neighbour-profile.json
printf '{"schema": 1, "groups": [{"name": "broker"}, {"name": "daemons"}]}\n' >"$nprofile"
da=$(delete_after 6)
# The prepared copy's record: its dump's snapshot an hour ago, 24 hours after which is every graph
# wait's -deadline; one names no snapshot.
local reuse_nosnap=$tmp/shape-copy-nosnap.json deadline
jq -n --arg s "$(date -u -d '-1 hour' +%Y-%m-%dT%H:%M:%SZ)" '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z",
  source: {kind: "dump", snapshot_time: $s}}' >"$reuse"
deadline=$(date -u -d "@$(($(date -u -d "$(jq -r .source.snapshot_time "$reuse")" +%s) + 86400))" +%Y-%m-%dT%H:%M:%SZ)
jq 'del(.source)' "$reuse" >"$reuse_nosnap"
printf '# the search family'"'"'s relations\nembeddings\nissues\n' >"$hot"
printf 'embeddings\nembeddings_embedding_hnsw_idx\n' >"$rels"
local shape_core=(--prepared "$prep" --instance-part "$part" --delete-after "$da" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m "${embed_args[@]}")
local shape_base=("${shape_core[@]}" --wave 1 --run-kind first)
local shape_args=("${shape_base[@]}" --tier db-custom-N4-48-393216 --edition ENTERPRISE --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200
  --hot-set-relations "$hot" --warmup 2m --fault-delay 'GET /api/v1/search=2s' --headroom 1.2,1.5 --headroom-duration 1m
  --prewarm restart,restart:DISPATCH_MEANING_VECTOR_ARMS=off,stop --prewarm-duration 1m --prewarm-at 30s --neighbour-profile "$nprofile"
  --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --dispatch-env DISPATCH_ARMS_NOTE=a=b --graph-bound 4000)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
for bad in "--prewarm restart,bogus --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,bogus' is not" \
  "--prewarm cold --prewarm-duration 1m --prewarm-at 30s|--prewarm 'cold' is not a list of restart, stop and restart:NAME=VALUE" \
  "--prewarm warm --prewarm-duration 1m --prewarm-at 30s|--prewarm 'warm' is not a list of restart, stop and restart:NAME=VALUE" \
  "--prewarm restart,restart --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,restart' is not a list" \
  "--prewarm stop:ARMS=on --prewarm-duration 1m --prewarm-at 30s|--prewarm 'stop:ARMS=on' is not a list" \
  "--prewarm restart:arms=on --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart:arms=on' is not a list" \
  "--prewarm restart:ARMS --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart:ARMS' is not a list" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-relations $rels|shape takes no --prewarm-relations" \
  "--dispatch-env dispatch_arms=on|--dispatch-env 'dispatch_arms=on' is not NAME=VALUE" \
  "--dispatch-env 9ARMS=on|--dispatch-env '9ARMS=on' is not NAME=VALUE" "--dispatch-env ARMS|--dispatch-env 'ARMS' is not NAME=VALUE" \
  "--dispatch-env ARMS=on --dispatch-env ARMS=off|--dispatch-env names ARMS twice" \
  "--graph-bound 0|--graph-bound '0' is not a whole number above 0" "--graph-wait 1h|shape takes no --graph-wait" \
  "--prewarm-at 30s|--prewarm-at belongs to --prewarm" "--flag effective_cache_size=100GB|keeps Cloud SQL's default effective_cache_size" \
  "--tier db-custom-48-393216 --zone us-central1-a|--zone is create's alone" "--dump-bucket $restore_bucket|shape takes no --dump-bucket" \
  "--variant-sql $hot|shape takes no --variant-sql" "--headroom 1.2,0.9 --headroom-duration 1m|--headroom '1.2,0.9' is not" \
  "--headroom 1.2,1.2 --headroom-duration 1m|--headroom '1.2,1.2' is not" "--headroom 1.2|--headroom needs --headroom-duration" \
  "--headroom-duration 1m|--headroom-duration belongs to --headroom" \
  "--neighbour-profile $nprofile --drop-neighbours|--neighbour-profile (a shared run) and --drop-neighbours (an alone run) are refused together" \
  "--warmup 1m|--neighbour-profile FILE (a shared run: loadgen neighbour-drive beside the measured replay) or --drop-neighbours" \
  "--drop-neighbours --graph-start-bound 6h|shape takes no --graph-start-bound"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
for bad in "--drop-neighbours|--wave N is required" "--drop-neighbours --wave 0 --run-kind first|--wave N is required" \
  "--drop-neighbours --wave 1|--run-kind '' is not" "--drop-neighbours --wave 1 --run-kind cold|--run-kind 'cold' is not" \
  "--drop-neighbours --wave 1 --run-kind control|--run-kind control is the base's control run"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#$part/Bad_Part}"
{ ((RC != 0)) && grep -qF -- "PART 'Bad_Part' is not" "$tmp/out"; } || fail "shape took a PART that is no part of an instance's name: $(cat "$tmp/out")"
no_create || fail "a refused shape created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape ran the tool: $(cat "$fake/scratch-sql-calls")"

# The stop step's graphs are not back within the rest of its window: recorded, not fatal.
FAKE_GRAPH_COLD_PREWARM=stop run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 0)) || fail "shape exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
verbs="clone $prep $part $da
set $inst --tier db-custom-N4-48-393216 --edition ENTERPRISE --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200
restart $inst
restart $inst
stop $inst
start $inst
delete $inst"
[ "$(scratch_verbs)" = "$verbs" ] || fail "shape's tool calls are not the clone, the set, each prewarm step's and the delete: $(scratch_verbs)"
# Each --dispatch-env pair is set on the Dispatch Deployment before it first serves, and the run's
# state and shape.json record them.
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_ARMS_NOTE=a=b')" \
  "serves=$(kline 'scale deployment dispatch --replicas 1')"
jq -e '.dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on", DISPATCH_ARMS_NOTE: "a=b"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the run's --dispatch-env: $(jq -c .dispatch_env "$run_dir/state.json")"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the clone by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
grep -q -- '-copy-id copy-20261219T030000Z' "$fake/reuse-checks" || fail "shape did not start the prepared copy (start --reuse-copy)"
# The replay right after the reuse; instance.json is the set's answer.
in_order "reuse=$(kline 'copy -check-complete')" "replay=$(kline 'run -source mix')"
! grep -q 'variant' "$fake/pod-calls" "$fake/job-files-runs" || fail "shape ran or shipped a variant"
jq -e '.tier == "db-custom-N4-48-393216"' "$fake/runner/work/steps/shape/instance.json" >/dev/null ||
  fail "the shape step's instance.json is not the set's answer: $(cat "$fake/runner/work/steps/shape/instance.json" 2>/dev/null)"
# The measured replay takes the warm-up and the hot set; each headroom step is one more replay at
# the factor of both multiples, after it and before the prewarm steps, each one more replay too.
grep -qE '^replay-mix-shape .* -duration 2m -warmup 2m ' "$fake/runner-starts" || fail "the measured replay is not -duration 2m -warmup 2m: $(grep '^replay-mix-' "$fake/runner-starts")"
grep -qF -- '-hot-set-relations /work/steps/shape/hot-set-relations.txt' "$fake/runner-starts" || fail "pg-statements was given no -hot-set-relations"
grep -qF -- 'set env deployment/dispatch DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_ROUTE_DELAY=GET /api/v1/search=2s' "$fake/kubectl.log" ||
  fail "shape did not hand --fault-delay to replay-mix: $(grep -F 'set env' "$fake/kubectl.log")"
# Every pg-statements of the run (the measured, two headroom and three prewarm steps) reads the
# meaning graphs' state at the window's edges.
[ "$(grep -c '^pg-' "$fake/runner-starts")" = 6 ] && ! grep '^pg-' "$fake/runner-starts" | grep -vq -- ' -meaning-graphs' ||
  fail "a pg-statements of the run ran without -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
# The measured step waits, once Dispatch serves after its last roll (the hooks), until the meaning
# graphs are walkable, at most until the dump's snapshot plus 24 hours or until the prewarm log the
# Dispatch pods' lines stream into stalls for 30 min, before anything of its window starts;
# graphs-warm.json goes with the step's files.
grep -qF -- "/work/loadgen graph-walkable -pg-file \"\$f\" -wait -interval 5s -stall-log /work/steps/shape/prewarm-log.txt -stall-after 30m -deadline $deadline -bound 4000 -out /work/steps/shape/graphs-warm.json" "$fake/graph-runs" ||
  fail "the measured step's graph wait is not loadgen graph-walkable -wait -interval 5s with the step's prewarm-log.txt as -stall-log, -stall-after 30m, the dump's snapshot plus 24 hours ($deadline) as -deadline and --graph-bound: $(cat "$fake/graph-runs" 2>/dev/null)"
grep -qxF DSN_DBNAME=dispatch "$fake/graph-runs" || fail "graph-walkable did not run on the clone's dispatch"
in_order "hooks=$(kline 'DISPATCH_TEST_ROUTE_DELAY')" "graphs-warm=$(kline '-out /work/steps/shape/graphs-warm.json')" \
  "neighbour-start=$(kline 'neighbour-drive -dsn-file')" "pg-statements=$(kline 'pg-statements -step /work/steps/shape ')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
awk '/job-files -step/ && /graphs-warm.json/ { found = 1 } END { exit !found }' "$fake/kubectl.log" || fail "the step's job-files does not ship graphs-warm.json"
! grep -q '/work/steps/prewarm-[a-z]*/graphs-warm.json' "$fake/graph-runs" || fail "a prewarm step waited for the graphs before its replay"
# While every graph wait runs, the Dispatch pods' lines of the meaning-vector prewarm stream into the
# step's prewarm-log.txt, which the wait reads as its stall log; after it, loadgen prewarm-rate of
# them, before the step's replay, shipped with its files.
for k in shape headroom-1.2 headroom-1.5 prewarm-restart prewarm-restart-2 prewarm-stop; do
  grep -qxF "/work/steps/$k/prewarm-log.txt: dispatch-5d9c: time=2026-12-22T10:00:01Z level=INFO msg=\"dispatch: prewarming meaning vector partitions\"" "$fake/graph-stall-logs" ||
    fail "the step $k's graph wait did not read the pods' prewarm lines streaming into its stall log while it ran: $(cat "$fake/graph-stall-logs" 2>/dev/null)"
  grep -qxF "/work/loadgen prewarm-rate -log /work/steps/$k/prewarm-log.txt -out /work/steps/$k/prewarm-rate.json" "$fake/prewarm-runs" &&
    grep -qF 'msg="dispatch: prewarming meaning vector partitions"' "$fake/runner/work/steps/$k/prewarm-log.txt" ||
    fail "the step $k has no prewarm-log.txt of the pods' prewarm lines and loadgen prewarm-rate of it: $(grep prewarm-rate "$fake/prewarm-runs")"
done
in_order "graphs-warm=$(kline '-out /work/steps/shape/graphs-warm.json')" "prewarm-rate=$(kline 'prewarm-rate -log /work/steps/shape/prewarm-log.txt')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
awk '/job-files -step/ && /prewarm-log.txt/ && /prewarm-rate.json/ { found = 1 } END { exit !found }' "$fake/kubectl.log" ||
  fail "the step's job-files does not ship prewarm-log.txt and prewarm-rate.json"
cmp -s "$hot" "$fake/runner/work/steps/shape/hot-set-relations.txt" || fail "the hot set's relations were not staged in the runner"
# A shared run: the neighbour load beside the measured replay alone, for its 15 s calibration, the
# warm-up, the window and 2 min (375 s), started before pg-statements and the replay once its log
# says it drives, stopped at the window's end, its neighbour.json in the step's job-files.
grep -qE "^neighbour-shape /work/loadgen neighbour-drive -dsn-file /work/secrets/neighbour-shape\.[0-9a-f]+/pg-url -profile /work/steps/shape/neighbour-profile.json -duration 375s -out /work/steps/shape/neighbour.json$" "$fake/runner-starts" ||
  fail "shape did not start loadgen neighbour-drive with the profile for the calibration, warm-up, window and 2 min: $(grep '^neighbour-' "$fake/runner-starts")"
[ "$(grep -c '^neighbour-' "$fake/runner-starts")" = 1 ] || fail "a headroom or prewarm step ran a neighbour load: $(grep '^neighbour-' "$fake/runner-starts")"
cmp -s "$nprofile" "$fake/runner/work/steps/shape/neighbour-profile.json" || fail "the neighbour profile was not staged in the runner"
in_order "neighbour-start=$(kline 'neighbour-drive -dsn-file')" "driving=$(kline 'grep -qF neighbour-drive: driving')" \
  "pg-statements=$(kline 'pg-statements -step /work/steps/shape ')" "replay=$(kline 'run -source mix -allow-foreign -name shape ')" \
  "neighbour-stop=$(awk '/kill -TERM/ && /neighbour-shape/ { print NR; exit }' "$fake/kubectl.log")" \
  "job-files=$(awk '/job-files -step/ && /neighbour.json/ { print NR; exit }' "$fake/kubectl.log")"
at=$(grep -n '^replay-mix-shape ' "$fake/runner-starts" | cut -d: -f1)
local f r s
for k in "1.2 12 1.2" "1.5 15 1.5"; do
  read -r f r s <<<"$k"
  grep -qE "^replay-mix-headroom-$f .* -rate-multiple $r -session-multiple $s -duration 1m " "$fake/runner-starts" ||
    fail "no headroom step $f at -rate-multiple $r and -session-multiple $s for -duration 1m: $(grep '^replay-mix-' "$fake/runner-starts")"
  in_order "before=$at" "headroom-$f=$(grep -n "^replay-mix-headroom-$f " "$fake/runner-starts" | cut -d: -f1)"
  at=$(grep -n "^replay-mix-headroom-$f " "$fake/runner-starts" | cut -d: -f1)
  grep -qF -- "/work/loadgen graph-walkable -pg-file \"\$f\" -wait -interval 5s -stall-log /work/steps/headroom-$f/prewarm-log.txt -stall-after 30m -bound 4000 -out /work/steps/headroom-$f/graphs-warm.json" "$fake/graph-runs" ||
    fail "the headroom step $f did not wait for the graphs on its stall log with no -deadline: $(cat "$fake/graph-runs" 2>/dev/null)"
  in_order "graphs-warm=$(kline "-out /work/steps/headroom-$f/graphs-warm.json")" "replay=$(kline "run -source mix -allow-foreign -name headroom-$f ")"
done
in_order "headroom=$at" "prewarm=$(grep -n '^replay-mix-prewarm-restart ' "$fake/runner-starts" | cut -d: -f1)"
# Each prewarm step: the tool's restart, or its stop and start, the ready poll, then loadgen
# graph-walkable for the rest of the step's window, whose exit 1 (the stop step's here) the arm's
# record keeps, and prewarm-report with -walkable; job-files ships the report, the arm's record and
# the graph wait's file. The second restart is prewarm-restart-2, and its record names its setting.
local x st
for k in "restart 0 -" "restart-2 0 DISPATCH_MEANING_VECTOR_ARMS=off" "stop 1 -"; do
  read -r k x st <<<"$k"
  grep -qE "^replay-mix-prewarm-$k .* -duration 1m " "$fake/runner-starts" || fail "no prewarm step $k of -duration 1m: $(grep '^replay-mix-' "$fake/runner-starts")"
  grep -qE -- "-wait -stall-log /work/steps/prewarm-$k/prewarm-log.txt -stall-after 30m -timeout [1-9][0-9]*s -bound 4000 -out /work/steps/prewarm-$k/graphs-warm-$k.json" "$fake/graph-runs" ||
    fail "the prewarm step $k did not wait for the graphs for the rest of its window: $(cat "$fake/graph-runs" 2>/dev/null)"
  grep -qxE "/work/loadgen prewarm-report -step /work/steps/prewarm-$k -name $k -restart-at [0-9T:.-]+Z -ready-at [0-9T:.-]+Z -walkable /work/steps/prewarm-$k/graphs-warm-$k.json -out /work/steps/prewarm-$k/prewarm-$k.json" "$fake/prewarm-runs" ||
    fail "no prewarm-report of step $k with -walkable: $(grep prewarm-report "$fake/prewarm-runs")"
  grep -qxE "prewarm-$k [^ ]+ prewarm-$k.json prewarm-arm-$k.json graphs-warm-$k.json prewarm-log.txt prewarm-rate.json" "$fake/job-files-runs" ||
    fail "job-files did not ship prewarm-$k.json, its arm's record and graphs-warm-$k.json: $(cat "$fake/job-files-runs")"
  jq -e --arg k "$k" --argjson x "$x" --arg st "$st" '.step == $k and .kind == ($k | sub("-[0-9]+$"; ""))
    and .setting == (if $st == "-" then null else {name: ($st | split("=")[0]), value: ($st | split("=")[1])} end)
    and .ready_source == "first accepted connection" and (.requested_at | test("^[0-9]{4}-"))
    and (.returned_at | test("^[0-9]{4}-")) and (.ready_at | test("^[0-9]{4}-")) and .graphs_walkable_wait_s > 0 and .graphs_walkable_exit == $x' \
    "$fake/runner/work/steps/prewarm-$k/prewarm-arm-$k.json" >/dev/null ||
    fail "prewarm-arm-$k.json does not record the step, its kind and setting, the request, the tool's return, the ready time and the graph wait: $(cat "$fake/runner/work/steps/prewarm-$k/prewarm-arm-$k.json" 2>/dev/null)"
done
in_order "stop=$(awk -v i="$inst" '$2 == "stop" && $3 == i { print $1 }' "$fake/scratch-sql-calls")" \
  "start=$(awk -v i="$inst" '$2 == "start" && $3 == i { print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(kline '# prewarm-ready' last)" "graphs-warm=$(kline '-out /work/steps/prewarm-stop/graphs-warm-stop.json')" \
  "report=$(kline 'prewarm-report -step /work/steps/prewarm-stop ')"
# The setting of prewarm-restart-2 on Dispatch, Dispatch started with it (a roll keeps it over the
# run's --dispatch-env), then the tool's restart, the ready poll and the graph wait; the stop step,
# which carries none, sets the run's value back before Dispatch starts again.
local set_at
set_at=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=off')
in_order "setting=$set_at" \
  "roll=$(awk -v a="$set_at" 'NR > a && index($0, "scale deployment dispatch --replicas 1") { print NR; exit }' "$fake/kubectl.log")" \
  "restart=$(awk -v i="$inst" '$2 == "restart" && $3 == i { if (++n == 2) print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(awk -v a="$set_at" 'NR > a && index($0, "# prewarm-ready") { print NR; exit }' "$fake/kubectl.log")" \
  "graphs-warm=$(kline '-out /work/steps/prewarm-restart-2/graphs-warm-restart-2.json')" \
  "restore=$(awk '/set env deployment\/dispatch DISPATCH_MEANING_VECTOR_ARMS=on$/ { n = NR } END { print n }' "$fake/kubectl.log")" \
  "stop-replay=$(kline 'run -source mix -allow-foreign -name prewarm-stop ')"
! awk -v a="$set_at" -v b="$(kline '-out /work/steps/prewarm-restart-2/graphs-warm-restart-2.json')" \
  'NR > a && NR < b && index($0, "DISPATCH_MEANING_VECTOR_ARMS=on") { found = 1 } END { exit !found }' "$fake/kubectl.log" ||
  fail "a roll of the prewarm-restart-2 step set the run's DISPATCH_MEANING_VECTOR_ARMS=on over the step's setting"
jq -e 'length == 6 and all(.[]; (.requested_at | test("^[0-9]{4}-")) and (.returned_at | test("^[0-9]{4}-")) and .exit == 0)
  and map(.verb) == ["clone", "set", "restart", "restart", "stop", "start"]' "$fake/runner/work/steps/shape/verbs.json" >/dev/null ||
  fail "verbs.json does not time each verb of the run: $(cat "$fake/runner/work/steps/shape/verbs.json" 2>/dev/null)"
grep -qE "^shape [^ ]+ verbs.json shape.json run.json$" "$fake/job-files-runs" || fail "job-files did not ship verbs.json, shape.json and run.json: $(cat "$fake/job-files-runs")"
jq -e --arg snap "$(jq -r .source.snapshot_time "$reuse")" --arg c "$prep" '.dump_snapshot == $snap and .copy == $c and .wave == 1 and .kind == "first"
  and (.replay_start | test("^[0-9]{4}-"))' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "run.json does not record the dump's snapshot, the copy, the wave, the kind and the measured replay's start: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
jq -e '.prewarm == ["restart", "restart:DISPATCH_MEANING_VECTOR_ARMS=off", "stop"] and .search_request_line_p95_s == 0.8 and .prewarm_skipped == false and .void_step == null
  and .prewarm_steps == [{step: "prewarm-restart", kind: "restart", setting: null},
    {step: "prewarm-restart-2", kind: "restart", setting: {name: "DISPATCH_MEANING_VECTOR_ARMS", value: "off"}},
    {step: "prewarm-stop", kind: "stop", setting: null}]
  and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on", DISPATCH_ARMS_NOTE: "a=b"} and .graph_bound == 4000 and (has("graph_start_bound") | not)
  and ([.steps[].step] == ["graphs-warm-shape", "graphs-warm-headroom-1.2", "graphs-warm-headroom-1.5"])
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and .late == false and .prewarm_rate_exit == {shape: 0, "headroom-1.2": 0, "headroom-1.5": 0, "prewarm-restart": 0, "prewarm-restart-2": 0, "prewarm-stop": 0}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the --dispatch-env, the --graph-bound, each graph wait's times, no void or late step, the search p95, that the prewarm steps ran and each prewarm-rate exit: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
in_order "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$fake/prewarm-runs" "$fake/graph-runs" "$fake/runner-starts" "$run_dir" ||
  fail "the clone's password is on a command line or in a recorded file"

# A measured step whose meaning graphs are not walkable before its prewarm log stalls (graph-walkable's
# exit 1) is void for a cold graph, not failed: no replay of it or of any later step, graphs-warm.json,
# the Dispatch pods' lines of the meaning-vector prewarm and instance.json shipped, then verbs.json
# and shape.json, down and the clone's delete, with exit 0.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-cold
FAKE_GRAPH_COLD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 0)) || fail "shape whose measured step's graphs stayed cold exited $RC, not 0: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a void step's replay, or a later step's, ran: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" && grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" ||
  fail "the void step did not ship graphs-warm.json, prewarm-log.txt and instance.json, then verbs.json, shape.json and run.json: $(cat "$fake/job-files-runs")"
jq -e '.replay_start == null and .kind == "first"' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a void run's run.json does not say it replayed nothing: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
[ "$(cat "$fake/runner/work/steps/shape/prewarm-log.txt" 2>/dev/null)" = 'dispatch-5d9c: time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"
dispatch-5d9c: time=2026-12-22T10:00:03Z level=INFO msg="dispatch: meaning vector prewarm session read 3 partitions"' ] ||
  fail "prewarm-log.txt does not hold the Dispatch pod's lines holding 'meaning vector', each build's, alone: $(cat "$fake/runner/work/steps/shape/prewarm-log.txt" 2>/dev/null)"
jq -e '.void_step == "shape" and [.steps[].step] == ["graphs-warm-shape"] and .walkable_at == null' \
  <(jq -s '.[0] + .[1]' "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/graphs-warm.json") >/dev/null ||
  fail "shape.json does not name the void step, or graphs-warm.json holds a walkable time: $(cat "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/graphs-warm.json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the void run did not end with the clone's delete alone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the void run did not run down"
grep -qF 'void for a cold graph' "$tmp/out" || fail "shape did not say its step is void for a cold graph: $(cat "$tmp/out")"

# A measured step whose graph wait reached the dump's snapshot plus 24 hours (graph-walkable's exit
# 3) is late, not void: no replay, the graph wait's and prewarm files shipped, shape.json's late
# record with the snapshot, the deadline and its sentence, a line naming it for the architect, exit
# 0, down and the clone's delete. Its prewarm-rate's exit 1, no pass ended, is recorded, not fatal.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-late
FAKE_PREWARM_RATE_NONE=1 FAKE_GRAPH_LATE=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 0)) || fail "a late shape exited $RC, not 0: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a late step's replay, or a later step's, ran: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" ||
  fail "the late step did not ship graphs-warm.json, prewarm-log.txt, prewarm-rate.json and instance.json: $(cat "$fake/job-files-runs")"
jq -e --arg snap "$(jq -r .source.snapshot_time "$reuse")" --arg d "$deadline" '.late == true and .late_step == "shape" and .void_step == null
  and .late_note == "the shape'"'"'s own prewarm wait would have started the run after the dump turned 24 hours old: the run is late, and the campaign'"'"'s late-run rule decides whether its shape stops or the run moves to the next dump"
  and .late_times == {dump_snapshot: $snap, replay_start_deadline: $d}
  and .prewarm_rate_exit == {shape: 1}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the late step, the snapshot and deadline, its sentence and prewarm-rate's exit 1: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF 'LATE: the step shape' "$tmp/out" && grep -qF 'Tell the architect' "$tmp/out" || fail "a late shape did not say to tell the architect: $(cat "$tmp/out")"
! grep -qF 'void for a cold graph' "$tmp/out" || fail "a late shape called its step void: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the late run did not end with the clone's delete alone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the late run did not run down"
grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" &&
  jq -e --arg c "$prep" '.replay_start == null and .copy == $c and .wave == 1' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a late run did not ship run.json saying it replayed nothing: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"

# A stall log graph-walkable cannot read (its exit 4) stops the run, naming the file and the error:
# no replay, then down and the clone's delete (the trap).
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-stall-log
FAKE_GRAPH_STALL_BAD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 1)) || fail "a shape whose stall log graph-walkable refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'could not read its stall log /work/steps/shape/prewarm-log.txt (exit 4)' "$tmp/out" && grep -qF 'a pass end line without its partitions' "$tmp/out" ||
  fail "a refused stall log did not stop the run naming the file and graph-walkable's error: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a replay ran after a refused stall log: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the run stopped by its stall log did not delete its clone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the run stopped by its stall log did not run down"
# A prepared copy's record that names no snapshot is refused before the tool's clone.
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#$reuse/$reuse_nosnap}" --drop-neighbours
{ ((RC != 0)) && grep -qF 'names no source.snapshot_time' "$tmp/out"; } || fail "shape took a --reuse-copy that names no snapshot: $(cat "$tmp/out")"

# An alone run whose replay stops the run: each neighbour database of the clone dropped after the
# reuse's guard and before the replay, no neighbour load, then down and the clone deleted (the
# trap); --keep-instance keeps it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-failed
FAKE_JUDGE_INPUT_FAIL=1 FAKE_NEIGHBOUR_DBS='loadtest_neighbour_broker loadtest_neighbour_daemons' \
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 1)) || fail "shape whose replay stopped exited $RC, not 1: $(cat "$tmp/out")"
in_order "reuse=$(kline 'copy -check-complete')" "drop-broker=$(kline 'drop database "loadtest_neighbour_broker" with (force)')" \
  "drop-daemons=$(kline 'drop database "loadtest_neighbour_daemons" with (force)')" "replay=$(kline 'run -source mix')"
grep -qxF 'psql dispatch drop database "loadtest_neighbour_broker" with (force)' "$fake/pod-calls" || fail "the alone run did not drop the neighbour database on its clone: $(cat "$fake/pod-calls")"
! grep -q '^neighbour-' "$fake/runner-starts" || fail "an alone run started a neighbour load: $(grep '^neighbour-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] || fail "shape whose replay stopped did not delete its clone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "shape whose replay stopped did not run down"
in_order "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-kept
FAKE_JUDGE_INPUT_FAIL=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours --keep-instance
((RC == 1)) || fail "shape --keep-instance whose replay stopped exited $RC, not 1: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = clone ] || fail "shape --keep-instance deleted its clone: $(scratch_verbs)"
grep -qF -- "delete $inst" "$tmp/out" || fail "shape --keep-instance does not name the kept clone's delete command: $(cat "$tmp/out")"

# A measured replay whose search p95 already misses its limit: the headroom steps run, the prewarm
# steps are skipped, and shape.json records the p95 and the skip. The second headroom step's graphs
# stay cold here, so that step is void: its graph wait's file and the pods' prewarm lines shipped,
# no replay of it, and the run ends with exit 0.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-skip
FAKE_SEARCH_P95=1.6 FAKE_GRAPH_COLD=headroom-1.5 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 0)) || fail "shape whose search p95 misses its limit exited $RC: $(cat "$tmp/out")"
grep -q '^replay-mix-headroom-1.2 ' "$fake/runner-starts" || fail "the headroom steps did not run after a missed search p95: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -q '^replay-mix-prewarm-' "$fake/runner-starts" || fail "the prewarm steps ran after a missed search p95: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -q '^replay-mix-headroom-1.5 ' "$fake/runner-starts" || fail "the void headroom step's replay ran: $(grep '^replay-mix-' "$fake/runner-starts")"
grep -qxE "headroom-1.5 [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json" "$fake/job-files-runs" ||
  fail "the void headroom step did not ship graphs-warm.json and prewarm-log.txt: $(cat "$fake/job-files-runs")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "shape restarted the instance with its prewarm steps skipped: $(scratch_verbs)"
jq -e '.prewarm == ["restart", "restart:DISPATCH_MEANING_VECTOR_ARMS=off", "stop"] and .search_request_line_p95_s == 1.6 and .prewarm_skipped == true and .void_step == "headroom-1.5"' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the p95, the skip and the void headroom step: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF 'are skipped' "$tmp/out" || fail "shape did not say its prewarm steps are skipped: $(cat "$tmp/out")"
pass "shape sets each --dispatch-env on Dispatch before it serves, clones the prepared instance, sets its shape, brings the copy up on it, starts the prepared copy, waits before the measured and each headroom step's window until loadgen graph-walkable finds the meaning graphs walkable (with the Dispatch pods' prewarm lines, each build's, streaming into the step's prewarm-log.txt as its -stall-log during the wait, -stall-after 30m, and for the measured step alone -deadline the dump's snapshot plus 24 hours; --graph-bound), replays at the warm-up with the hot set and pg-statements -meaning-graphs beside the neighbour load (a shared run) or after dropping the clone's neighbour databases (an alone run), runs each headroom step at its factor of both multiples, then each prewarm step (restart, stop) with its restart or stop and start, ready poll, graph wait on its streamed stall log for the rest of its window (an exit 1 recorded) and prewarm-report -walkable, ships instance.json, verbs.json, shape.json and each step's records, runs down and deletes the clone, also after a replay that stopped the run, unless --keep-instance; a step whose graphs stay cold (exit 1) is void: its files and the pods' prewarm lines shipped, no later replay, exit 0; a measured step whose wait reached the deadline (exit 3) is late, not void: shape.json's late record and sentence, a line for the architect, no later replay, exit 0; a stall log graph-walkable cannot read (exit 4) stops the run, naming it; a measured search p95 above 1 s skips the prewarm steps and records it; it refuses --prewarm cold, --prewarm-relations, a malformed or repeated --dispatch-env, --graph-start-bound, --variant-sql, a malformed --headroom, and both or neither of --neighbour-profile and --drop-neighbours"
}

part_shape_base_build() {
# ---- shape --base-build: the base's control run on a build of main, which has no meaning graphs ----

local part=base1 inst prep=${cloudsql_prefix}prep1-a1b2c3 reuse=$tmp/base-copy.json da bad flags
inst=$(scratch_full "$part")
da=$(delete_after 6)
jq -n '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z"}' >"$reuse"
local base_args=(--prepared "$prep" --instance-part "$part" --delete-after "$da" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m "${embed_args[@]}" --drop-neighbours
  --base-build --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --headroom 1.2 --headroom-duration 1m
  --prewarm restart --prewarm-duration 1m --prewarm-at 30s --wave 2 --run-kind control)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-base FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# The graph waits' flags are refused on a run that has none, before the tool's clone.
for bad in "--graph-bound 4000|--graph-bound belongs to the graph waits, and --base-build runs none" \
  "--prewarm-log-pattern meaning|--prewarm-log-pattern belongs to the graph waits, and --base-build runs none" \
  "--graph-start-bound 6h|shape takes no --graph-start-bound"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape --base-build took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]/#control/first}"
{ ((RC != 0)) && grep -qF -- "--base-build runs the control, so its --run-kind is control, not 'first'" "$tmp/out"; } ||
  fail "shape --base-build took --run-kind first: $(cat "$tmp/out")"
no_create || fail "a refused shape --base-build created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape --base-build ran the tool: $(cat "$fake/scratch-sql-calls")"

run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}"
((RC == 0)) || fail "shape --base-build exited $RC: $(cat "$tmp/out")"
# Each replay step runs, the measured one, a headroom step and a prewarm step, with no graph wait
# before or in any of them.
grep -q '^replay-mix-shape ' "$fake/runner-starts" && grep -q '^replay-mix-headroom-1.2 ' "$fake/runner-starts" &&
  grep -q '^replay-mix-prewarm-restart ' "$fake/runner-starts" || fail "shape --base-build did not run each replay step: $(grep '^replay-mix-' "$fake/runner-starts")"
[ ! -s "$fake/graph-runs" ] || fail "shape --base-build ran loadgen graph-walkable: $(cat "$fake/graph-runs")"
# No meaning graphs read at the window's edges; judge-input of each step and prewarm-report as the
# base's build.
[ "$(grep -c '^pg-' "$fake/runner-starts")" = 3 ] && ! grep '^pg-' "$fake/runner-starts" | grep -q -- ' -meaning-graphs' ||
  fail "shape --base-build ran pg-statements with -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
[ "$(grep -c -- ' -base-build' "$fake/judge-input-runs")" = 3 ] || fail "judge-input of each step did not take -base-build: $(cat "$fake/judge-input-runs")"
grep -qxE '/work/loadgen prewarm-report -step /work/steps/prewarm-restart -name restart -restart-at [0-9T:.-]+Z -ready-at [0-9T:.-]+Z -base-build -out /work/steps/prewarm-restart/prewarm-restart.json' "$fake/prewarm-runs" ||
  fail "the prewarm step's report did not take -base-build in place of -walkable: $(cat "$fake/prewarm-runs")"
grep -qxE 'prewarm-restart [^ ]+ prewarm-restart.json prewarm-arm-restart.json' "$fake/job-files-runs" ||
  fail "job-files did not ship the prewarm step's report and its arm's record alone: $(cat "$fake/job-files-runs")"
jq -e '.ready_source == "first accepted connection" and .graphs_walkable_wait_s == null and .graphs_walkable_exit == null' \
  "$fake/runner/work/steps/prewarm-restart/prewarm-arm-restart.json" >/dev/null ||
  fail "prewarm-arm-restart.json records a graph wait on the base's build: $(cat "$fake/runner/work/steps/prewarm-restart/prewarm-arm-restart.json" 2>/dev/null)"
# The record says it, --dispatch-env still taken.
jq -e '.base_build == true and .base_build_note == "the base'"'"'s build has no meaning-vector reach, prewarm or degraded mark"
  and .steps == [] and .void_step == null and .graph_bound == null and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the base's build and its sentence: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
jq -e --arg c "$prep" '.kind == "control" and .wave == 2 and .copy == $c and .dump_snapshot == null and (.replay_start | test("^[0-9]{4}-"))' \
  "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "the control run's run.json does not record its kind, wave, copy and replay start: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on')" "serves=$(kline 'scale deployment dispatch --replicas 1')"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone restart delete" ] || fail "shape --base-build's tool calls are not the clone, the restart and the delete: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "shape --base-build did not run down"
pass "shape --base-build, the base's control run: every replay step runs with no loadgen graph-walkable before or in it, pg-statements without -meaning-graphs, judge-input -base-build for each step and prewarm-report -base-build in place of -walkable; shape.json records base_build true with its sentence; --dispatch-env is still set before Dispatch serves; --graph-bound and --prewarm-log-pattern are refused with it, and --graph-start-bound by every shape"
}

part_derive() {
# ---- derive: the tool's clone of a prepared copy, changed once and kept for shape runs --------------

local part=hyper1 inst prep=${cloudsql_prefix}prep1-a1b2c3 run_dir bad flags da
inst=$(scratch_full "$part")
da=$(delete_after 30)
local derive_core=(--prepared "$prep" --instance-part "$part" --delete-after "$da" "${tool_args[@]}")
local derive_base=("${derive_core[@]}" --shapes n4-48,n4-48-pd)
local derive_args=("${derive_base[@]}" --prod-address "$cloudsql_prod_addr" --tier db-custom-N4-48-393216 --storage-type HYPERDISK_BALANCED
  --iops 60000 --throughput 1200)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# Each refusal comes before the tool's clone.
for bad in "|--prod-address <ip> is required" "--prod-address $cloudsql_prod_addr --db-host 10.1.1.1|derive takes no --db-host" \
  "--prod-address $cloudsql_prod_addr --variant-sql $replay_mix_file|derive takes no --variant-sql" \
  "--prod-address $cloudsql_prod_addr --flag shared_buffers=50GB|keeps Cloud SQL's default shared_buffers" \
  "--prod-address $cloudsql_prod_addr --zone us-central1-a|--zone is create's alone" \
  "--prod-address $cloudsql_prod_addr --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on|derive takes no --dispatch-env" \
  "--prod-address $cloudsql_prod_addr --mix $replay_mix_file|derive takes no --mix"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive took '${bad%%|*}': $(cat "$tmp/out")"
done
for bad in "--shapes|--shapes needs a value" "--shapes N4|--shapes NAME[,NAME...] is required" \
  "--shapes n4,|--shapes NAME[,NAME...] is required" "--shapes n4,n4|--shapes 'n4,n4' names a shape twice"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_core[@]}" --prod-address "$cloudsql_prod_addr" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]/#$part/Bad_Part}"
{ ((RC != 0)) && grep -qF -- "PART 'Bad_Part' is not" "$tmp/out"; } || fail "derive took a PART that is no part of an instance's name: $(cat "$tmp/out")"
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" --prepared "$prep" --instance-part "$part" "${tool_args[@]}" --prod-address "$cloudsql_prod_addr"
{ ((RC != 0)) && grep -qF -- '--delete-after <time> is required' "$tmp/out"; } || fail "derive took no --delete-after: $(cat "$tmp/out")"
no_create || fail "a refused derive created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused derive ran the tool: $(cat "$fake/scratch-sql-calls")"

run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}"
((RC == 0)) || fail "derive exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(scratch_verbs)" = "clone $prep $part $da
set $inst --tier db-custom-N4-48-393216 --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200" ] ||
  fail "derive's tool calls are not the clone and the set alone, keeping the clone: $(scratch_verbs)"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the clone by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
# Up behind its guard, then the freeze, job-files and down.
in_order "clone=$(awk '$2 == "clone" { print $1 }' "$fake/scratch-sql-calls")" "set=$(awk '$2 == "set" { print $1 }' "$fake/scratch-sql-calls")" \
  "up=$(kline 'apply --server-side')" "guard=$(kline "-c runner -- sh -c DSN_DBNAME=")" \
  "snapshot=$(kline "select record->>'snapshot_time' from loadtest_restore.source")" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" \
  "checkpoint=$(kline 'CHECKPOINT')" "job-files=$(kline 'shift 2; exec /work/loadgen job-files')" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
[ "$(grep -c 'VACUUM (FREEZE, ANALYZE)\|CHECKPOINT' "$fake/pod-calls")" = 2 ] || fail "derive did not freeze and checkpoint dispatch once each: $(cat "$fake/pod-calls")"
grep -qE "^derive [^ ]+ instance.json derive.json$" "$fake/job-files-runs" || fail "derive's job-files does not ship instance.json and derive.json: $(cat "$fake/job-files-runs")"
jq -e --arg p "$prep" --arg i "$inst" '.prepared == $p and .instance.name == $i and .instance.tier == "db-custom-N4-48-393216"
  and .database_size_bytes == 10737418240 and [.steps[].step] == ["clone", "set", "up", "vacuum", "checkpoint"]
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and .dump_snapshot == "2026-12-19T03:00:00.123456Z" and .finished_at == ([.steps[] | select(.step == "checkpoint")][0].ended_at)
  and .disk_type == "HYPERDISK_BALANCED" and .shapes == ["n4-48", "n4-48-pd"]' "$fake/runner/work/steps/derive/derive.json" >/dev/null ||
  fail "derive.json lacks the source, the clone, the size, a step's times, the dump's snapshot, finished_at, the disk type or --shapes: $(cat "$fake/runner/work/steps/derive/derive.json" 2>/dev/null)"
[ ! -f "$fake/lock.json" ] || fail "derive did not run down"
grep -qF "derive: the instance $inst holds the copy derived from $prep until $da" "$tmp/out" || fail "derive did not name the clone it keeps: $(cat "$tmp/out")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$run_dir" ||
  fail "the clone's password is on a command line or in a recorded file"

# A refused guard stops derive before the freeze, runs down and leaves the clone with its delete command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive-failed
FAKE_GUARD=broker run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}"
((RC == 1)) || fail "derive whose guard refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'the copy target guard refused' "$tmp/out" || fail "derive's stop does not say the guard refused: $(cat "$tmp/out")"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" || fail "derive froze a copy its guard refused: $(cat "$fake/pod-calls")"
[ ! -f "$fake/lock.json" ] || fail "the failed derive did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "the failed derive does not name the clone's delete command: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set" ] || fail "the failed derive deleted the clone a person reads: $(scratch_verbs)"
pass "derive clones the prepared instance, sets its shape, brings the copy up on it behind its guard, reads the dump's snapshot the clone holds, freezes and checkpoints, ships instance.json and derive.json (with dump_snapshot, finished_at, disk_type and --shapes), runs down and keeps the clone until its delete-after; it refuses a missing, malformed or repeated --shapes; a refused guard stops it before the freeze and leaves the clone with its delete command; it takes no --variant-sql"
}

part_embed_query_delays() {
# ---- replay-mix --embed-query-delays: the stub embedder's delays by query, and judge-input's --------

local delays=$tmp/query-delays.json name=eqd stop cp judge
printf '{"schema": 1, "delays": []}\n' >"$delays"
replay_mix_setup "$tmp/root-embed-query-delays"
run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-query-delays "$tmp/no-such-delays.json"
{ ((RC != 0)) && grep -qF -- "--embed-query-delays '$tmp/no-such-delays.json' is not a file" "$tmp/out"; } ||
  fail "replay-mix took a missing --embed-query-delays: $(cat "$tmp/out")"
[ ! -d "$run_dir/steps/$name" ] || fail "a refused replay-mix made its step directory"
run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-query-delays "$delays"
((RC == 0)) || fail "replay-mix --embed-query-delays exited $RC: $(cat "$tmp/out")"
cmp -s "$delays" "$fake/runner/work/stub-embed/$name/query-delays" || fail "the delays were not staged in the runner"
grep -qE "^stub-embed-$name .* -query-delays /work/stub-embed/$name/query-delays " "$fake/runner-starts" ||
  fail "the stub embedder was not started with -query-delays: $(grep '^stub-embed-' "$fake/runner-starts")"
stop=$(rline2 "stub-embed-$name" 'kill -TERM') cp=$(rline "cp /work/logs/stub-embed-$name.log /work/steps/$name/stub-embed.log") judge=$(rline 'loadgen judge-input')
in_order "embed-stop=$stop" "embed-log=$cp" "judge-input=$judge"
grep -qF -- "-mix /work/steps/$name/mix-2026-11-30.json -embed-query-delays /work/stub-embed/$name/query-delays" "$fake/judge-input-runs" ||
  fail "judge-input was not given -embed-query-delays: $(cat "$fake/judge-input-runs")"
! grep -F 'job-files' "$fake/kubectl.log" | grep -q 'stub-embed.log\|query-delays' || fail "job-files shipped the stub embedder's log or the delays"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix exited $RC: $(cat "$tmp/out")"
pass "replay-mix --embed-query-delays stages the file in the runner, starts the stub embedder with -query-delays, copies its log into the step directory after its stop and before judge-input, gives judge-input -embed-query-delays and ships neither through job-files; a missing file is refused before the step"
}

part_run_job_shape() {
# ---- run-job carries each local file shape and prepare name in the Job's ConfigMap -----------------

local image doc cm job mountdir flag args=() before1=$tmp/rj-before-1.sql before2=$tmp/rj-before-2.sql
local -A files=([hot-set-relations]=$tmp/rj-hot.txt [reuse-copy]=$tmp/rj-copy.json [mix]=$tmp/rj-mix.json
  [embed-query-delays]=$tmp/rj-delays.json [neighbour-profile]=$tmp/rj-neighbour.json)
# run_job_doc: the printed List's ConfigMap and Job, and the Job's mount of the ConfigMap.
run_job_doc() {
  doc=$(PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$tmp/out") || fail "run-job did not print YAML: $(cat "$tmp/out")"
  cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
  job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
  mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
}
reset_fake
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
for flag in "${!files[@]}"; do
  printf 'the %s file\n' "$flag" >"${files[$flag]}"
  args+=("--$flag" "${files[$flag]}")
done
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- shape "${args[@]}"
((RC == 0)) || fail "run-job -- shape exited $RC: $(cat "$tmp/out")"
run_job_doc
for flag in "${!files[@]}"; do
  [ "$(jq -r --arg k "$flag" '.data[$k]' <<<"$cm")" = "$(cat "${files[$flag]}")" ] || fail "the Job's ConfigMap does not carry --$flag's bytes: $(jq -c .data <<<"$cm")"
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag" '.spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
    fail "the Job's --$flag arg of shape is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
done
# Each --before-multiply-sql of prepare under a key of its own, in the order given.
printf 'the first SQL\n' >"$before1"
printf 'the second SQL\n' >"$before2"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  prepare --before-multiply-sql "$before1" --before-multiply-sql "$before2"
((RC == 0)) || fail "run-job -- prepare exited $RC: $(cat "$tmp/out")"
run_job_doc
jq -e '(.data["before-multiply-sql"] | rtrimstr("\n")) == "the first SQL" and (.data["before-multiply-sql-2"] | rtrimstr("\n")) == "the second SQL"' <<<"$cm" >/dev/null ||
  fail "the Job's ConfigMap does not carry each --before-multiply-sql under a key of its own: $(jq -c .data <<<"$cm")"
jq -e --arg d "$mountdir" '[.spec.template.spec.containers[0].args[] | select(startswith($d))] == [($d + "/before-multiply-sql"), ($d + "/before-multiply-sql-2")]' <<<"$job" >/dev/null ||
  fail "the Job's --before-multiply-sql args are not each its own mounted path, in order: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
run_cluster status --namespace "$ns"
pass "run-job carries shape's --hot-set-relations, --reuse-copy, --mix, --embed-query-delays and --neighbour-profile, and each of prepare's --before-multiply-sql under a key of its own, in the Job's ConfigMap, each arg rewritten to its mounted path"
}

"part_${cluster_test_part//-/_}"
part_end_check "$cluster_test_part" "$CLUSTER_TEST_MARK" "$fake"
