#!/usr/bin/env bash
# cluster.sh: the Dispatch load test on a full-size copy of Dispatch, its Postgres, the Envoy
# listener and a three-pod NATS JetStream hub in a Kubernetes namespace, driven from a Legion
# worker pod (INFRA-598). It installs the copy from manifests/, seeds it, runs loadgen steps from a
# runner pod inside it, samples every copy container's cgroup, collects, and removes the copy.
#
#   cluster.sh -h | --help
#       Print this help. It calls no kubectl and needs no --namespace.
#   cluster.sh up --namespace NS --storage-class SC --dispatch-commit SHA --pg-major 18
#                 --production-repo OWNER/REPO [--pg-volume 100Gi] [--listener-image REF]
#                 [--stored-order-source SHA | --stored-order-checker-commit SHA]
#                 [--browsertype-commit SHA] [--dispatch-memory 32Gi] [--dispatch-replicas 1]
#                 [--attribute-spend]
#       Refuses, before it creates anything, a commit with no released or candidate image (naming
#       the newest first-parent ancestor that has one), a --pg-major other than 18 or one that
#       differs from production's dispatch/database.go databaseVersion, an image tag that does not resolve to a
#       digest, a stored-order checker it cannot build (below: a --dispatch-commit that this
#       checkout's git store does not hold; a dispatch tree without the stored-order command and
#       no --stored-order-source, or with it and a --stored-order-source; a source without
#       INFRA-707's files or registration; a dispatch subcommand table without the registration's
#       anchor; a build failure, naming the commits and the compiler's first error), and a
#       --browsertype-commit that the git store does not hold, whose tree has no
#       packages/envoy/loadtest/browsertype or whose built browsertype has no -protect or no
#       -person flag (below), a loadgen that does not build or whose oidc-mint -h lists no
#       -sub <subject>=<file>, a prebuilt one's too (Dispatch's identity at the copy's listener,
#       and Prebuilt binaries, below), a
#       --pg-volume that is not a whole number of Gi
#       or is above the 240Gi the namespace's quota leaves beside NATS's three 20Gi claims, a
#       --dispatch-memory that is not a whole number of Gi from 1 to 96, a --dispatch-replicas that
#       is not a whole number from 1 to 9, and a session id that is no Kubernetes label value (The
#       session label, below). Refuses with exit 2 while the lock ConfigMap
#       dispatch-loadtest-lock exists. Then takes the lock, mints the copy's own token issuer
#       (Dispatch's identity at the copy's listener, below), installs the copy (Postgres 16 CPU /
#       60Gi on a --pg-volume data volume, default 100Gi, Dispatch 16 / --dispatch-memory, default
#       32Gi, which state.json keeps as dispatch_memory for every later render, on each of
#       --dispatch-replicas pods, which it keeps as dispatch_replicas for every later start
#       (step, series, soak and replay refuse more than one),
#       listener 500m / 512Mi, the token issuer 50m / 64Mi, NATS 3 × 2 / 4Gi, runner 8 / 16Gi), checks that the
#       listener admits Dispatch's token and takes a send's role mark from it, copies the
#       loadgen and (with --browsertype-commit) the static browsertype of that commit for browser
#       typing (below) that it built before the lock into the runner, starts the heartbeat and
#       the sampler, and prints each copy container's requests and limits and the size of the
#       Postgres data volume.
#   cluster.sh seed --namespace NS            loadgen seed, seed-refs and seed-finish, then the template
#                                             database dispatch_seed.
#   cluster.sh step --namespace NS NAME FACTOR [--duration 10m | --schedule 0.5x:60s,10x:60s,...]
#                   [--reads-only] [--typing [--typing-peers 2] [--typing-rate 5] [--typing-docs 20]]
#                   [--open-docs M]
#       Reset, then one loadgen run at FACTOR × (4 events/s, 60 requests/s) with the
#       series-sessions count (--reads-only: 0 events), then the crash check, the stored-order
#       check, cgroup-merge, tables. --typing adds browser typing, and --open-docs M the
#       open-documents drive beside the load (both below).
#       --schedule changes the rate inside the window (loadgen run -schedule: each segment's
#       factor multiplies FACTOR's rates, and the window is the segments' total, so it takes no
#       --duration); summary.json then carries the recovery after the last drop.
#       FACTOR may be fractional (8.5). Postgres's write-out counters (pg_stat_bgwriter, and
#       pg_stat_checkpointer from Postgres 17) go into pg-stats-before.json and pg-stats-after.json.
#   cluster.sh series --namespace NS [--duration 10m]   1x 2x 3x 5x 7x 10x, then 10x-reads, then
#       the refinement: loadgen curves over the series writes refine.txt (one factor per knee whose
#       bracket it can narrow, at most two per knee); each factor F runs as step <F>x for
#       --duration, then curves again, until refine.txt is empty.
#   cluster.sh soak --namespace NS [--duration 60m]     the step 10x-hour.
#   cluster.sh db-size --namespace NS CPU MEMORY        Postgres resized to the Cloud SQL tier of
#                                                       CPU and MEMORY (Gi), on the same PVC.
#   cluster.sh redeploy --namespace NS --dispatch-commit SHA   Dispatch's image only, then a reset.
#       With LOADTEST_CLUSTER_CHECKER set, that file becomes the run's stored-order checker for SHA
#       (Prebuilt binaries, below), so the steps after the redeploy check with SHA's renderer.
#   cluster.sh roll --namespace NS --dispatch-commit SHA   Dispatch's image too, with the copy
#       running and its database kept: SHA's envoy-dispatch migrate runs in the Job migrate, and
#       after a failure of it the old pods stay. Then one pod stops, its successor is ready for ROLL_HOLD_SECONDS,
#       then the next stops, so with two replicas or more both builds serve together. A SHA that
#       already runs replaces every pod all the same. <run>/rolls/<time>.tsv holds what a watch
#       saw of each pod until its removal: the crash check of the step it happens in passes a pod
#       that the roll removed and that never crashed. Exits 1 where the watch missed a removal.
#   cluster.sh replay-prepare --namespace NS [--manifest FILE] [--from-dir DIR]
#       INFRA-639's LINUX replay inputs (default manifest ../replay-2026-10-26.json) into the
#       template database dispatch_replay. Refuses, before it touches the copy, a manifest whose
#       seed is null (INFRA-639's seed is not uploaded yet) or whose seed check failed (check.passed
#       not true, version_size_mismatches or anchors_outside_logged_block not 0), and an unset
#       LOADTEST_REPLAY_ISSUE, which names the issue the parts are file artifacts of (the manifest
#       names none), even with --from-dir. Then downloads
#       (or copies from --from-dir) and verifies the parts with stack.sh replay-get's code
#       (common.sh replay_get_bundle, replay_fetch_parts) under <run>/replay/; streams the dump into
#       the Postgres pod and restores it (pg_restore --no-owner --no-privileges) into a fresh
#       database dispatch; starts the listener, migrates it, then starts Dispatch; waits for /healthz
#       (its schema_version), the block-index backfill and the quiet check (Dispatch below 0.05
#       cores over 30 s in the sampler's cgroup reads); stops both, runs vacuum analyze and
#       loadgen replay-checksum, and renames the database to dispatch_replay. Writes
#       <run>/replay-prepared.json, and keeps the manifest as <run>/replay-manifest.json. A
#       template of the same seed dump is reused. The block-index wait leaves out the same four
#       documents of the same seed dump as stack.sh replay-prepare, and replay-prepared.json names
#       them as block_index_excluded.
#   cluster.sh replay --namespace NS NAME [--from 0] [--to 39m] [--typing [--typing-peers 2]
#                     [--typing-rate 5] [--typing-docs 20]] [--open-docs M]
#       The reset from dispatch_replay (refused without it), the bundle into the runner, then
#       loadgen run -allow-foreign -source replay at rate 1 over the sub-window, then the step's
#       after-work and loadgen codepaths beside the outage (11.1-13.8 cores, 13.8 GiB, the
#       residual <run>/replay-residual.md: replay-residual.md's lines, then the seed check's anchors
#       by placement rule and sign-flipped versions from <run>/replay-manifest.json). --typing
#       adds browser typing, and --open-docs M the open-documents drive beside the replay (both
#       below).
#   cluster.sh open-docs --namespace NS NAME --multiple M [--warmup 5m] [--duration 1h]
#                        [--updates-per-minute 1] [--markers [--qualify-handover]]
#                        [--nats-down DURATION | --count-notifications]
#       The open-documents drive alone (below), into steps/NAME: the reset, a container snapshot,
#       loadgen open-docs in the drive's Job at M × the reading's documents in project LGD, a
#       second snapshot and the crash check, then on this pod loadgen open-docs-series and
#       open-docs-judge with the target M × the reading's rows: open-docs.json, open-docs.log,
#       drive-cgroup.jsonl, series.json, judge.txt, open-docs-judge.json and REPORT.md. A drive
#       exit status other than 0, and a drive that recorded none within its wait (wait_s) and
#       needed the SIGTERM fallback, are open_docs reasons of step-failed.json. Its exit status,
#       once every file is written, is 0 where the judge passes and there is no step-failed.json,
#       else 1; a SIGTERM that ends the hold one cadence (15 s) or more before the window's end is
#       a miss too. Refuses, before it touches the copy, an M that is not a whole number from 1 to
#       100, a --warmup that is not 0 or a whole number of s, m or h, a --duration that is not a
#       whole number of them, an --updates-per-minute not above 0, a step directory that exists,
#       and a pod whose metadata server names no GCP project.
#       --markers: each edit types a marker of its own over sockets spread across the Dispatch pods.
#       The drive checks that each acknowledged marker is once in the stored text, in the copy each
#       Dispatch process served while its pages were open and in each browser's copy, and that all
#       their state vectors are equal. It reads the stored text from the copy's Postgres.
#       markers.json and stored-text.jsonl retain the evidence. Without --qualify-handover, handover
#       is not judged.
#       --qualify-handover requires --markers, reads the documents' owners through the measured
#       window and writes handover.json: those owners, the Dispatch processes that a roll ended and
#       those that still ran. loadgen open-docs -recount judges it (loadgen open-docs -help). Roll
#       the copy inside the measured window, and inside the count's or the outage's time beside one.
#       --nats-down: after the warm-up the StatefulSet nats goes to 0 for DURATION and back to 3;
#       outage/ and outage.json hold the window, Postgres's CPU and the server awareness NOTIFY
#       counter increase. Missing, invalid, changed or zero counters fail. Refused with less than
#       5 minutes of --duration beside it. --count-notifications: for half of --duration, 10 minutes
#       at most, one psql session counts the notifications of Dispatch's room channel
#       (notifications.json, pg-stat-statements.json). It also sends itself one as it begins and
#       one as it ends, on a channel of its own, and fails the run where it does not hear both, so a
#       count of zero is no deaf session's. Either option fails the run where it did not begin and
#       end inside the drive's measured window.
#   cluster.sh collect --namespace NS [--upload-issue KEY]
#       Every step in the order the steps ran (meta.json start): the cross-step STORED-ORDER.md
#       (with each step's browser typing) and TABLES.md, loadgen curves into <run>/curves over
#       every step but the phase replay's, those that ran browser typing and those the
#       open-documents drive ran in (the phase open-docs, and each step with an open-docs.json),
#       loadgen codepaths in each step directory (a replay step's beside the outage, as replay
#       runs it); then each
#       phase's step directories, and the results (curves/, TABLES.md,
#       STORED-ORDER.md, each step's CODEPATHS.md and codepaths.json), as zstd tar parts under
#       24 MiB in <run>/upload/; with --upload-issue, each part goes to that Dispatch issue. When
#       a table, the curves or a codepaths report fails, collect says so, runs the rest and exits
#       1. When a pack or an upload fails, it stops there: the later phases and the results are
#       not packed. It reads the run's directory on this pod and touches nothing of the copy, so
#       --run may name a run the lock does not.
#   cluster.sh status --namespace NS          the lock, the run, its hold, its daemons and its pods.
#   cluster.sh down --namespace NS [--run ID] deletes everything labelled with the run id and the
#       lock, removes the run's hold, and waits until nothing of the run is left. A lock of
#       another run is deleted only when --run names that run. A run another PID namespace
#       started keeps its daemons: down says so, and they stop on their own (below).
#   cluster.sh hold --namespace NS [--for DURATION]   holds the run that is up for DURATION
#       (default 2h), starting its daemons again when they stopped: while the hold lasts its
#       heartbeat renews the lock with no command of the run running, so no other worker's up
#       calls it stale. Without --run it is refused when no run is up. With --run and no lock it
#       does not check that the run is up: it starts the daemons and says that the run is held.
#   cluster.sh all --namespace NS <up's flags> --profile quick|full [--manifest FILE]
#                  [--upload-issue KEY] [--keep [--keep-for DURATION]]
#       up, seed, the series, the refinement (full only), soak, replay-prepare, replay r16,
#       db-size 4 15Gi, step 1x-db4, replay r4, collect, down; any exit runs down unless --keep.
#       quick: 2 min steps, a 5 min hour, replays over 0-5m; full: 10 and 60 min, replays over
#       0-39m. A manifest whose seed is null or fails its check skips the replay phases, one
#       line each. A seed too old for the build fails replay-prepare, then skips both replays.
#       all runs no browser typing; with --browsertype-commit and --keep, the run
#       stays up for typing steps and replays named by the caller, held (--keep-for, default 2h,
#       valid only with --keep) so it does not go stale while they are typed; cluster.sh hold
#       extends that hold.
#
# The flags. Each is taken by the subcommands whose lines above name it, and --run by more:
#   --namespace NS            the copy's Kubernetes namespace; every subcommand needs it (below).
#   --run ID                  the run to act on, in place of the one the lock names (below);
#                             every subcommand but up and all takes it.
#   --storage-class SC        the storage class of the Postgres and NATS claims; for GKE, premium-rwo.
#   --dispatch-commit SHA     the full 40-hex commit whose envoy image Dispatch runs.
#   --pg-major N              Postgres's major version, which must equal production's (above).
#   --production-repo OWNER/REPO
#                             the deployment repository, where up reads production's databaseVersion
#                             and listenerImage.
#   --pg-volume SIZE          the Postgres data volume, a whole number of Gi (default 100Gi, at most
#                             240Gi).
#   --dispatch-memory SIZE    Dispatch's memory request and limit, 1Gi to 96Gi (default 32Gi).
#   --dispatch-replicas N     the Dispatch pods that the copy runs, 1 to 9 (default 1).
#   --listener-image REF      the listener's image (default: production's listenerImage).
#   --stored-order-source SHA the commit whose INFRA-707 files build the stored-order checker into
#                             the --dispatch-commit tree (The stored-order checker, below).
#   --stored-order-checker-commit SHA
#                             build the stored-order checker wholly from SHA instead (below).
#   --browsertype-commit SHA  the commit whose browsertype types for --typing (Browser typing, below).
#   --attribute-spend         require the copy's billing label (below).
#   --profile quick|full      all's step and replay lengths, and whether it refines (above).
#   --manifest FILE           the replay's manifest (default ../replay-2026-10-26.json).
#   --from-dir DIR            copy the replay's parts from DIR instead of downloading them.
#   --upload-issue KEY        the Dispatch issue that each of collect's tar parts goes to.
#   --keep                    all leaves the run up and held instead of running down at its end.
#   --keep-for DURATION       how long --keep holds the run (default 2h).
#   --for DURATION            how long hold holds the run (default 2h).
#   --duration D              the window of a step (default 10m), of each series step (10m) and of
#                             soak (60m), or the drive's measured time in open-docs (1h).
#   --schedule S              a step's rate inside the window, segment by segment: F1x:D1,F2x:D2,...
#   --reads-only              a step's load with no events, only requests.
#   --typing                  browser typing beside a step or a replay (below).
#   --typing-peers N          browser typing's peers (default 2).
#   --typing-rate R           each peer's keystroke updates per second (default 5).
#   --typing-docs K           the documents typed into (default 20).
#   --open-docs M             the open-documents drive at M × the reading beside a step or a replay
#                             (below).
#   --from D, --to D          a replay's sub-window, from the bundle's instant (default 0 and 39m).
#   --multiple M              open-docs: M × the reading's documents held open, M from 1 to 100.
#   --warmup D                open-docs: the drive's warm-up (default 5m).
#   --updates-per-minute U    open-docs: each socket's typing rate (default 1).
#   --markers                 open-docs: each edit is a marker, counted in the stored text at the end.
#   --qualify-handover        open-docs: with --markers, a document's owner must change in the window.
#   --nats-down DURATION      open-docs: NATS stopped for that time after the warm-up.
#   --count-notifications     open-docs: count the notifications of Dispatch's room channel.
#
# The deployment can set LOADTEST_BILLING_LABEL_KEY to attribute the copy's spend to a session.
# up and all accept --attribute-spend to require that setting. With no key, the copy has no
# billing label. With a key, the first nonempty OMP_SESSION_ID, DISPATCH_SESSION_ID or PI_SESSION_ID
# supplies the label value. The run records the key and session in state.json, so later manifests
# use the same label. Before it creates anything, up refuses an invalid key or session and a
# request for attribution without a key or session.
#
# The stored-order checker: up builds a static envoy-dispatch from --dispatch-commit's own tree
# (git archive of this checkout's git store, built in a scratch directory), so the checker's
# renderer is the one Dispatch runs. A dispatch tree without the stored-order command
# (packages/envoy/cmd/dispatch/storedorder.go) needs --stored-order-source SHA, refused otherwise:
# that commit's INFRA-707 files (internal/dispatch/docs/storedorder.go,
# cmd/dispatch/storedorder.go) are copied into the scratch copy, and its stored-order entry of
# cmd/dispatch/subcommands.go's table is inserted after the dispatch tree's table opener `var
# subcommands = []subcommand{` (refused when that line is not there exactly once). The escape
# --stored-order-checker-commit SHA builds the checker wholly from SHA instead; up warns that its
# renderer may differ from Dispatch's and records renderer_matches false. state.json stored_order
# records dispatch_commit, built_from (the commit whose tree was built), overlay_source (or null),
# overlay_files, registration (the file the overlay edited, or null), renderer_matches and the
# binary's sha256; up builds the checker before it takes the lock.
#
# Prebuilt binaries: a build is heavy work for the pod that drives the copy, so these variables let
# the caller build elsewhere (a cluster Job) and name the results. LOADTEST_CLUSTER_LOADGEN names a
# static loadgen, which up copies to the run's loadgen in place of its go build of ./loadtest, and
# checks before the lock as it checks the one it builds (loadgen_mints).
# LOADTEST_CLUSTER_FIXTUREBUCKETS names the static fixturebuckets command, which up copies instead
# of building it to provision the copy's NATS.
# LOADTEST_CLUSTER_CHECKER names a static envoy-dispatch built from the tree the checker would be
# built from (above), which up copies in place of build_at_commit and redeploy installs as the
# checker of the commit it deploys. up refuses, before it creates anything, a variable that names
# no executable file. The caller vouches for the tree a prebuilt checker came from, so state.json
# stored_order records prebuilt true beside the commits up was given.
#
# The stored-order check (INFRA-707's oracle): after each step's and each replay's loadgen run,
# while Dispatch still runs, the runner runs the checker's `stored-order --since <meta.json
# window_start>`, with the copy's DATABASE_URL on its standard input (never on a command line),
# within LOADTEST_STORED_ORDER_SECONDS (a whole number of seconds, default 7200). A step that typed
# runs it twice inside that bound: first over the
# typed documents alone (one --artifact of each), into <step>/stored-order-typed.txt and
# stored-order-typed.json, so their result stands even when the run that follows times out; then
# over every document, into <step>/stored-order.txt and <step>/stored-order.json (the checker's
# fields and its summary line, renderer_matches false when Dispatch was redeployed
# to another commit), with the bound's rest. Each call names its counts in one line. A non-zero
# exit is a correctness finding,
# not a step failure. Before the next reset drops the database, the rows of each mismatched or
# refused document (artifacts, doc_checkpoints, artifact_versions, doc_updates, doc_snapshots),
# its issue's events since window_start (issue-events-in-window), and its doc_checkpoints,
# artifact_versions, doc_updates and doc_snapshots in the template database the step was reset
# from (start-<table>) go into <step>/stored-order-evidence/<artifact uuid>/ as gzipped CSVs.
# artifact_version_forms.csv.gz and start-artifact_version_forms.csv.gz hold the same documents'
# form rows where the respective database has artifact_version_forms. Each mismatched version's
# version-<n>.md reads through Dispatch's accessor (artifact_version_text, or markdown on older
# databases). Exports run through psql in the Postgres pod, CSVs through \copy to stdout, within
# 600 s; stored-order.json evidence names them. A failed export is reported, never a step failure,
# and the evidence is never uploaded. collect writes <run>/STORED-ORDER.md.
#
# Browser typing (step and replay --typing, INFRA-707's race of agent writes and browser typing):
# INFRA-707's browsertype of --browsertype-commit, refused without it, types into the K
# (--typing-docs) documents the step writes most, --typing-peers peers each at --typing-rate
# keystroke updates per second, through Dispatch's document websocket as people: each peer is a
# person of its own, browsertype-<peer>, named in the X-Dispatch-User header the copy's Dispatch
# reads a person from (manifests/dispatch.yaml's DISPATCH_IDENTITY), since Dispatch admits only
# a person into a document room (sjawhar/legion#2541). browsertype is given no token of the
# copy: its peers are the people the header names, and all it holds of the step is the document
# list under /work/typing, removed when typing stops. (The runner does hold the copy's tokens, in
# files of mode 600: loadgen run is given the paths of the files on its command line.) A
# replay's documents are the artifacts with the most agent
# writes (artifact.version events the replay sends) in the bundle's window.jsonl over the
# sub-window, mapped to the copy's ids through public.loadtest_replay_ids; a load step's are the K
# documents `loadgen plan-docs` names from seed.json and the step's own loadgen run flags, those
# its in-window edits and uploads plan the most versions for, and browsertype.json records each
# one's planned count (planned_versions); a Kth document under 10 planned versions, which
# INFRA-707's acceptance 2 needs, is one warning line. It starts detached in the runner just
# before loadgen run, so its peers connect during loadgen's warm-up, with a -duration that
# outlasts loadgen's window, grace and the stored-order check, and stops with SIGTERM right after
# the last stored-order command. Its output goes into
# <step>/browsertype.txt, and its exit and per-peer sums into <step>/browsertype.json; a peer
# error is reported, never a step failure.
#
# The open-documents drive (open-docs, and step and replay --open-docs M; README.md, Cluster copy):
# loadgen open-docs holds M × the documents of the reading open-docs-2026-11-30.json
# (packages/envoy/loadtest) open on the copy's Dispatch at its Service, each of its row's size with
# its row's sockets, each socket typing at --updates-per-minute. It runs in a batch/v1 Job of the
# copy's namespace, the Job drive (manifests/drive.yaml: 4 CPU / 8Gi, its container asleep until
# the Job's deadline, the drive's warm-up and measured time and 30 minutes more), never in this
# pod and never in the runner pod, so its CPU and memory are its own and no load's. cluster.sh
# creates the Job, waits for its pod to run, copies the run's loadgen and the reading file into it
# (kubectl cp), and starts loadgen open-docs there detached, as runner_start starts a runner job,
# its output in /work/logs/drive.log. The copy's Dispatch agent token reaches it on that exec's
# standard input, and the pod's sh writes it into /work/secrets/drive.<random>/dispatch-token
# (mode 600, in a directory of mode 700 that the drive's own shell removes once the drive has
# ended), so it is an argument of nothing there or here. While the Job runs, its container is
# sampled as the role drive into the step directory's drive-cgroup.jsonl, never into the run's
# cgroup.jsonl, whose every role cgroup-merge judges: a later step with no drive would have no
# sample of it. The drive's report (/work/out/open-docs.json) and log come back into the step
# directory as open-docs.json and open-docs.log, whatever its end, and only then is the Job
# deleted, until its pod is gone; a command that exits while its drive runs ends the drive so
# first. Alone (open-docs), the drive seeds its issues into LGD, the seed's smallest project, and
# runs for its --warmup and --duration. Beside a step or a replay (--open-docs M), it starts after
# the reset and before loadgen run, with a 5 min warm-up and a -duration of that load's warm-up,
# window and grace and 10 min more, in LGD for a step and in the project of the replay bundle's
# state.json for a replay; loadgen run starts only once the drive's log holds its holding line
# (`open-docs: holding ...`). A drive that ends before it, or prints none within its warm-up and
# 15 min more, fails the step (step-failed.json kind open_docs) with no load sent, its log named.
# Once the load has ended the drive is sent SIGTERM (it closes its sockets and writes its
# report), copied back and deleted, before the stored-order check; after that check loadgen
# open-docs-series reads it over the load's window (meta.json window_start and window_end) and
# open-docs-judge judges it, and a miss is a step failure of kind open_docs, never a silent pass.
# open-docs-series reads the copy's access lines from Cloud Logging in this pod's GCP project,
# which the metadata server names, never a committed name. REPORT.md sets out the series against
# the target, each Dispatch process's peak against its limit, the drive's own peak from
# drive-cgroup.jsonl, and the documents and sockets the drive held by the reading's size and
# socket bands, beside the reading's own.
#
# Dispatch's identity at the copy's listener: the listener takes a send's role mark from
# Dispatch's verified principal alone (ENVOY_DISPATCH_PRINCIPAL), and verifies Dispatch's token
# against the issuer it discovers (ENVOY_OIDC_ISSUER). A listener that cannot read that issuer's
# discovery document takes no mark from Dispatch: an older one exits, and a newer one starts and
# answers that issuer's tokens 503 until it can read it. The namespace's NetworkPolicy lets the
# copy's pods reach each other and DNS and nothing else, the cluster's own token issuer among the
# rest, so up makes the copy's own issuer (mint_identity): loadgen oidc-mint generates a P-256 key
# and signs Dispatch's token with it (iss http://oidc-issuer.<namespace>.svc:8080, sub
# system:serviceaccount:<namespace>:default, aud ACCOUNT_TOKEN_AUDIENCE, living
# ACCOUNT_TOKEN_LIFETIME), and keeps the private key in its memory alone. state.json keeps the
# issuer (oidc_issuer), the key's public half (oidc_key) and the token (secrets.account_token);
# manifests/oidc-issuer.yaml serves the discovery document and the key set inside the namespace,
# and manifests/dispatch.yaml mounts the token from the run's Secret as Dispatch's
# ENVOY_ACCOUNT_TOKEN_FILE, and as its NATS_SERVICE_TOKEN_FILE: the copy's NATS asks for no login,
# and with one each Dispatch pod renews it every 5 to 9 minutes, as production's do
# (natscred.ServiceLoginRenewBefore). Once the copy is up, up checks that the listener admits that
# token and, where its build reads role marks, takes a send's role mark from it
# (check_dispatch_identity), and stops naming the listener's answer when it does not: the replay's
# role-routed issues need it.
# The mint runs once the lock is taken, so up checks before the lock that the loadgen it will run
# answers oidc-mint -sub (loadgen_mints), and the issuer it renders is this namespace's exact one.
#
# The Postgres data volume (up --pg-volume, default 100Gi; db-size keeps the same claim): a
# replay with browser typing on the reference seed filled a 20Gi volume, and Postgres crash-looped
# with "No space left on device" with the step's load still running. So each step and each replay
# reads the volume (df -B1 of /var/lib/postgresql/copy in the Postgres pod, a read) after its
# reset and before its load, every PG_DISK_POLL_SECONDS (30 s) while the load runs, and once more
# when the load ends. Free space below PG_DISK_MIN_FREE_PCT (15 percent of the volume;
# LOADTEST_PG_DISK_MIN_FREE_PCT overrides it) refuses the step before any load, or, from the
# watcher, stops the step's loadgen run and its browser typing. Either way the step is a failed
# one (step-failed.json kind pg_disk, with the reading), never a crash, so the series goes on and
# shows it, and the step's after-work still runs. Each step and replay writes <step>/pg-disk.json:
# size_bytes, used_before, used_after, used_peak, free_min, samples (each reading with its time)
# and threshold_pct; a read that failed is a sample with error and no number.
#
# A read-only kubectl exec (psql reads, nats-box reads, the runner's file reads) that fails on a
# transient API server error (error dialing backend, a refused or reset connection to the API
# server) is retried once, 5 s later; a write is never retried.
#
# The run's two daemons, started under setsid: the heartbeat renews the lock every 60 s while a
# command of the run is alive or a hold holds it, and the sampler reads every copy container's
# cgroup. The sampler ends with the heartbeat (no live heartbeat of the run for 60 s, or no run
# directory), so a killed or torn-down run leaves neither kubectl execs nor growing cgroup.jsonl
# error lines; the run's next command starts both again. up records its PID namespace in
# state.json (pid_ns); a command of the run from another PID namespace is refused before it
# registers anything or starts a daemon, because the pids of one namespace mean nothing in
# another (a Legion pod gives each role its own over one CLUSTER_ROOT). status and down are not
# refused: neither registers a command, and down deletes the run's objects and the lock.
# The daemons stop on their own; a step's runner jobs do not. A step whose command is killed
# (SIGKILL, an OOM, an interrupted worker turn) leaves loadgen run (job step-NAME, or
# replay-NAME) and, with --typing, browsertype (typing-NAME) running in the runner pod until they
# end by themselves after the step's window, grace and drain, still loading the copy. down ends
# them with the runner pod; to keep the copy, stop each by the pid it recorded before the next
# step: kubectl -n NS exec runner -c runner -- sh -c 'kill -TERM "$(cat /work/logs/JOB.pid)"'
# (README.md, Cluster copy). What the killed step leaves on this pod ends on its
# own and stops no job: its disk watcher (pg_disk_watch) and the wait on its runner job
# (runner_wait, a command substitution the kill does not reach either) are given the step shell's
# pid and start time, and each ends at its next poll once that shell is gone, recording nothing
# and stopping nothing -- step names, job names and pods repeat across runs, so an orphan of one
# run must never TERM another run's job of the same name.
#
# Every name the copy answers to is fixed -- the pods runner and postgres-0, the deployments
# dispatch and listener, the lock ConfigMap -- so each of them reaches whatever run holds the
# namespace now. Everything that writes into, kills in or removes from them goes through six
# helpers, each of which reads the lock first (copy_is_ours) and does nothing unless that read
# names this run or finds no lock: runner_exec and postgres_exec (every kubectl exec that
# writes, kills or removes in the runner or in postgres-0, the replay's two long streams among
# them, which carry the bound kube's 300 s would cut them at: runner_exec -t and postgres_exec
# -t, and the copy's credentials written for a job, by runner_start -c and replay_checksum),
# psql_write (through postgres_exec), runner_put (the kubectl cp into the runner), scale_to
# (the deployments dispatch and listener) and runner_stop (a runner job sent SIGTERM, or
# SIGKILL, by the pid it recorded). The open-documents drive's Job is named drive in every run
# too, so its create reads the lock the same way, and so does every write into its pod: drive_put
# (the kubectl cp into it) and drive_exec (through copy_exec: the drive's start, with its token,
# and its SIGTERM); its pod is found, and its Job deleted, by the run's label. The guard fails
# closed: a read of the lock
# that fails is tried LOCK_READ_TRIES times, LOCK_READ_RETRY_SECONDS apart, and once every try
# has failed the caller stops and removes nothing, since a lock no read answered may name
# another run; the note that says so carries kubectl's own words for that last failed read.
# Failing closed is to act on nothing this time, not to stop watching: copy_is_ours tells a lock
# that names another run (1) from one no read answered (2), and the two pollers that come back,
# a step's disk watcher and its wait on a runner job at the deadline, record nothing and stop
# nothing at a poll that answered 2 and read the lock again at the next one, while a lock that
# names another run ends them. runner_stop answers both pollers in the lock's own terms -- 1 and
# 2 as copy_is_ours answered, 0 once kubectl has delivered the signal and 3 when kubectl itself
# failed -- so each poll of either reads the lock once and acts on that one answer: no second
# read can fail where the first answered and leave the job running.
# Reads are unguarded, the retried ones (psql_at, the kube_read execs that cat, test or
# sha256sum) and the streams that read a pod (a step's files and its heap.txt copied back, the
# bundle verified, the stored-order check) alike, and so is every path
# that is this run's by construction: up before and at kube_lock_take, down's label-scoped
# delete and its refusal of another run's lock, the heartbeat's JSON-patch test op, the
# sampler's and stop_daemon's own processes, nats_box, which picks its pod by the run label,
# apply_manifest, whose callers run after kube_lock_take (up_run), after stop_copy
# (resize_postgres) and after scale_to dispatch 0 (redeploy). A command
# whose --run names a run other than the one the lock names is refused outright, naming both;
# status (which reads), collect (which reads this pod's run directory) and down (whose deletes
# are scoped to the run's label) run then.
#
# No credential of the copy is an argument of anything, here or in the runner pod, where every
# argument of every process is readable by every user of the machine (/proc/<pid>/cmdline). up
# makes them (random_hex, and the token loadgen oidc-mint writes to a file of mode 600) and gives
# each to the jq that writes state.json as a file it reads (--rawfile), never as a value. The
# Dispatch agent token, the listener token and the
# Postgres URL with its password reach the runner on the standard input of the kubectl exec that
# starts the loadgen job reading them (runner_start -c, replay_checksum), whose sh writes them
# into /work/secrets/<job>.<random>, a directory of mode 700 that one start alone claims (mkdir
# fails on one that is there) with each file mode 600, and loadgen is given their -…-file forms
# (endpoints). Once the job has ended, however it ended, the sh that waits on it removes that
# directory, and on a HUP or TERM of that sh too, so none outlives the job that read it and no
# start removes another's (a detached job's sh ignores INT, as sh does in every background job, so
# an INT leaves it running with its job); loadgen refuses -token, -listener-token and a -pg that
# sets a password outright (guard.go). Each manifest's credentials go into its sed script on sed's
# standard input (render_manifest), the stored-order check takes its URL on standard input too
# (STORED_ORDER_SCRIPT), browser typing is given none, and the open-documents drive the Dispatch
# agent token alone, on its start's standard input (DRIVE_START).
#
# Every subcommand needs --namespace (no default; a Legion pod's own namespace is builds), and
# every kubectl call names it. Subcommands after up find the run from the lock's `run` and its
# directory ${LOADTEST_CLUSTER_ROOT:-$TMPDIR/dispatch-loadtest-cluster}/<run id>/ (state.json, mode
# 600, holds the digests and the run's random credentials; cgroup.jsonl; steps/; logs/); --run ID
# names the run instead. Needs kubectl, jq, curl, gh, go, setsid, timeout, tar, gzip, base64,
# sha256sum, uv (collect), git (up), python3 3.9 or later (up --stored-order-source), dispatch
# (collect --upload-issue), and LOADTEST_REPLAY_ISSUE with DISPATCH_URL and DISPATCH_TOKEN_FILE
# (replay-prepare's downloads; the issue even with --from-dir, since the manifest names none).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
SELF=$here/cluster.sh
MANIFESTS=$here/manifests
ENVOY_DIR=$(cd -- "$here/../.." && pwd)
REPO_DIR=$(cd -- "$ENVOY_DIR/../.." && pwd)
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/../common.sh"
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  case ${1:-} in
    -h | --help) help_text ;;
  esac
fi
export LC_ALL=C TZ=UTC

CLUSTER_ROOT=${LOADTEST_CLUSTER_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest-cluster}
LOCK=dispatch-loadtest-lock
STALE_SECONDS=900
LOCK_READ_TRIES=3
LOCK_READ_RETRY_SECONDS=2
RUNNER_STOP_GRACE_SECONDS=120
RUNNER_RUN_SLACK_SECONDS=900
RUN_LABEL=dispatch-loadtest/run
ROLE_LABEL=dispatch-loadtest/role
LEGION_REPO=cybermonklabs/legion
ENVOY_IMAGE_REPO=ghcr.io/cybermonklabs/legion/envoy
PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
SOCAT_IMAGE=mirror.gcr.io/alpine/socat:1.8.0.3
RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim
ACCOUNT_TOKEN_AUDIENCE=envoy-listener-loadtest
ACCOUNT_TOKEN_LIFETIME=168h
MANIFEST_TYPES='application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.docker.distribution.manifest.v2+json,application/vnd.oci.image.manifest.v1+json'
SAMPLE_ROLES=(dispatch pprof postgres nats-0 nats-1 nats-2 listener runner)
PG_DATA_MOUNT=/var/lib/postgresql/copy
PG_VOLUME_DEFAULT=100Gi
PG_QUOTA_STORAGE_GI=300
NATS_VOLUME_GI=60
PG_VOLUME_MAX_GI=$((PG_QUOTA_STORAGE_GI - NATS_VOLUME_GI))
DISPATCH_MEMORY_DEFAULT=32Gi
ROLL_SECONDS=1800
ROLL_HOLD_SECONDS=60
ROLL_REMOVAL_SECONDS=120
PG_DISK_MIN_FREE_PCT=${LOADTEST_PG_DISK_MIN_FREE_PCT:-15}
[[ $PG_DISK_MIN_FREE_PCT =~ ^[1-9][0-9]?$ ]] ||
  { printf 'cluster.sh: LOADTEST_PG_DISK_MIN_FREE_PCT must be a whole percent from 1 to 99, not %s\n' "$PG_DISK_MIN_FREE_PCT" >&2; exit 2; }
PG_DISK_POLL_SECONDS=30
PG_DISK_STOP_SECONDS=300
PG_DISK_STOP_FINE_POLLS=20
PG_DISK_STOP_FINE_SECONDS=0.05
PG_DISK_SIZE="" PG_DISK_USED="" PG_DISK_FREE=""
PG_DISK_WATCHER="" PG_DISK_WATCH_STEP=""
REPLAY_MANIFEST=$here/../replay-2026-10-26.json
REPLAY_TEMPLATE=dispatch_replay
REPLAY_POD_DUMP=/var/lib/postgresql/copy/replay-seed.dump
OUTAGE_CORES=11.1,13.8
OUTAGE_MEMORY_GIB=13.8
STORED_ORDER_COMMAND=packages/envoy/cmd/dispatch/storedorder.go
STORED_ORDER_FILES=(packages/envoy/internal/dispatch/docs/storedorder.go "$STORED_ORDER_COMMAND")
STORED_ORDER_REGISTRY=packages/envoy/cmd/dispatch/subcommands.go
STORED_ORDER_ANCHOR='var subcommands = []subcommand{'
CHECKER_TMP="" STORED_ORDER_STATE=""
STORED_ORDER_SECONDS=${LOADTEST_STORED_ORDER_SECONDS:-7200}
[[ $STORED_ORDER_SECONDS =~ ^[1-9][0-9]*$ ]] ||
  { printf 'cluster.sh: LOADTEST_STORED_ORDER_SECONDS must be a whole number of seconds, not %s\n' "$STORED_ORDER_SECONDS" >&2; exit 2; }
STORED_ORDER_EVIDENCE_SECONDS=600
STORED_ORDER_TABLES=(artifacts:id doc_checkpoints:artifact_id artifact_versions:artifact_id:number doc_updates:artifact_id:version doc_snapshots:artifact_id:name)
STORED_ORDER_START_TABLES=(doc_checkpoints:artifact_id artifact_versions:artifact_id:number doc_updates:artifact_id:version doc_snapshots:artifact_id:name)
TYPING_PERSON=browsertype
TYPING_IDENTITY_HEADER=X-Dispatch-User
TYPING_DIR=/work/typing
TYPING_PROTECT="Revision token"
TYPING=""
TYPING_PEERS="" TYPING_RATE="" TYPING_DOCS=""
TYPING_LIST=()
TYPING_PLANNED=null
TYPING_STEP=()
DRIVE_JOB=drive
DRIVE_MIX=$here/../open-docs-2026-11-30.json
DRIVE_MIX_POD=/work/open-docs-2026-11-30.json
DRIVE_PROJECT=LGD
DRIVE_DEADLINE_SLACK_SECONDS=1800
DRIVE_BESIDE_WARMUP=5m
DRIVE_BESIDE_EXTRA_SECONDS=600
DRIVE_POD_SECONDS=900
DRIVE_HOLD_MARGIN_SECONDS=900
DRIVE_STOP_GRACE_SECONDS=300
DRIVE_POLL_SECONDS=10
DRIVE_STOP_POLL_SECONDS=1
GCP_PROJECT_URL=http://metadata.google.internal/computeMetadata/v1/project/project-id
DRIVE_MARKERS=""
DRIVE_HANDOVER=""
MIGRATE_SECONDS=1800
# shellcheck disable=SC2016 # expanded by the pod's sh
MIGRATE_SCRIPT='answer=$("$0" migrate --help 2>&1) && exec "$0" migrate; probe=$?
if [ "$probe" -gt 125 ]; then echo "$0 migrate --help ended with status $probe: $answer" >&2; exit "$probe"; fi
echo "$0 has no migrate command, so no step runs"'
# shellcheck disable=SC2016 # jq's variables
MIGRATE_JOB_JQ='select(.metadata.labels[$run_label] == $run) | .spec.template
  | .metadata.labels[$role_label] = "migrate"
  | .spec.restartPolicy = "Never"
  | .spec.containers |= map(select(.name == "envoy-dispatch") | .image = $image
      | .command = ["/bin/sh", "-c", $script] + .command
      | .resources |= map_values(. + {cpu: "500m", memory: "2Gi"})
      | del(.readinessProbe, .livenessProbe, .startupProbe, .lifecycle))
  | {apiVersion: "batch/v1", kind: "Job", metadata: {name: "migrate", labels: .metadata.labels},
      spec: {backoffLimit: 0, activeDeadlineSeconds: $seconds, template: .}}'
NATS_DOWN=""
NOTIFICATION_COUNTER=""
ROLL_HOLDS=""
NATS_DOWN_SLACK_SECONDS=300
NOTIFICATION_CHANNELS=(dispatch_doc_awareness)
NOTIFICATION_COUNT_MARKER=loadtest_notification_count
NOTIFICATION_COUNT_MAX_SECONDS=600
DRIVE_DIR="" DRIVE_POD="" DRIVE_ENDS_AT="" DRIVE_SAMPLER="" DRIVE_RC="" DRIVE_TERMED="" DRIVE_ROWS=""
OPEN_DOCS="" OPEN_DOCS_GCP="" OPEN_DOCS_PROJECT="" OPEN_DOCS_SECONDS=""
COPY_KINDS=pods,services,deployments,statefulsets,replicasets,jobs,persistentvolumeclaims,configmaps,secrets
DELETE_KINDS=deployments,statefulsets,jobs,pods,services,persistentvolumeclaims,configmaps,secrets
SSA=(apply --server-side --force-conflicts --field-manager=dispatch-loadtest -f -)
NATS_BOX_POD=""
TRANSIENT_RE='^(Error from server: error dialing backend: |The connection to the server .* was refused|Unable to connect to the server: |error: .*(connect: connection refused|connection reset by peer))'
TRANSIENT_RETRY_SECONDS=5

utc_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

now() { printf %s "$EPOCHSECONDS"; }

timer_now() { NOW=$EPOCHSECONDS; }

kube() { timeout 300 kubectl -n "$NS" "$@"; }
kube_for() {
  local seconds=$1
  shift
  timeout "$seconds" kubectl -n "$NS" "$@"
}

kube_read() {
  local out err rc try
  out=$(mktemp "${TMPDIR:-/tmp}/cluster-read.XXXXXX") || return 1
  err=$(mktemp "${TMPDIR:-/tmp}/cluster-read.XXXXXX") || {
    rm -f -- "$out"
    return 1
  }
  for try in 1 2; do
    rc=0
    kube "$@" >"$out" 2>"$err" || rc=$?
    if ((rc == 0 || try == 2)) || ! grep -qE -- "$TRANSIENT_RE" "$err"; then break; fi
    note "kubectl $1 failed on a transient API server error ($(grep -m1 -E -- "$TRANSIENT_RE" "$err")); retrying once in $TRANSIENT_RETRY_SECONDS s"
    sleep "$TRANSIENT_RETRY_SECONDS"
  done
  cat -- "$out"
  cat -- "$err" >&2
  rm -f -- "$out" "$err"
  return "$rc"
}

valid() {
  local re
  case $1 in
    namespace) re='^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$' ;;
    storage_class) re='^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$' ;;
    run) re='^lt-[0-9]{8}t[0-9]{6}-[0-9a-f]{4}$' ;;
    commit) re='^[0-9a-f]{40}$' ;;
    repo) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$' ;;
    image) re='^[a-z0-9.-]+\.[a-z]+(:[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$' ;;
    hex) re='^[0-9a-f]{32,128}$' ;;
    issuer) [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ && $2 == "http://oidc-issuer.$NS.svc:8080" ]]; return ;;
    b64url256) re='^[A-Za-z0-9_-]{43}$' ;;
    jwt) re='^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$' ;;
    cpu) re='^[1-9][0-9]?$' ;;
    memory) re='^[1-9][0-9]{0,2}Gi$' ;;
    volume) re='^[1-9][0-9]{0,3}Gi$' ;;
    tier) re='^db-custom-[1-9][0-9]*-[1-9][0-9]*$' ;;
    pg_setting) re='^[1-9][0-9]*(kB|MB|GB)?$' ;;
    duration) re='^[1-9][0-9]*(s|m|h)$' ;;
    offset) re='^(0|[1-9][0-9]*(s|m|h))$' ;;
    step) re='^[A-Za-z0-9._-]{1,63}$' ;;
    factor) re='^[0-9]+(\.[0-9]+)?$' ;;
    issue) re="^$ISSUE_KEY_PATTERN\$" ;;
    pod) re='^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$' ;;
    uid) re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' ;;
    label_value) re='^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$' ;;
    billing_label_key)
      case $2 in
        dispatch-loadtest/* | app.kubernetes.io/* | helm.sh/chart) return 1 ;;
      esac
      valid label_value "${2##*/}" || return 1
      [[ $2 == */* ]] || return 0
      local prefix=${2%/*}
      [[ ${#prefix} -le 253 && $prefix =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$ ]]
      return
      ;;
    rfc3339) re='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$' ;;
    dispatch_memory) re='^([1-9]|[1-8][0-9]|9[0-6])Gi$' ;;
    replicas) re='^[1-9]$' ;;
    switch) re='^[01]$' ;;
    drive_deadline) re='^[1-9][0-9]{0,6}$' ;;
    multiple) re='^([1-9][0-9]?|100)$' ;;
    project) re="^$PROJECT_KEY_PATTERN\$" ;;
    gcp_project) re='^[a-z][-a-z0-9]{4,28}[a-z0-9]$' ;;
    *) die "valid: no kind $1" ;;
  esac
  [[ $2 =~ $re ]]
}

positive_rate() {
  [[ $1 =~ ^(0|[1-9][0-9]{0,3})(\.[0-9]{1,3})?$ ]] && awk -v r="$1" 'BEGIN { exit !(r > 0) }'
}

duration_seconds() {
  local n=${1%?}
  case $1 in
    0) echo 0 ;;
    *s) echo "$n" ;;
    *m) echo $((n * 60)) ;;
    *h) echo $((n * 3600)) ;;
  esac
}


declare -A OPT=()
POS=()

parse() {
  local vflags=" $1 " bflags=" $2 " flag
  shift 2
  OPT=() POS=()
  while [ $# -gt 0 ]; do
    case $1 in
      --*)
        flag=${1#--}
        if [[ $vflags == *" $flag "* ]]; then
          [ $# -ge 2 ] || die "$CMD: --$flag needs a value"
          [ -z "${OPT[$flag]+set}" ] || die "$CMD: --$flag is given twice"
          OPT[$flag]=$2
          shift 2
        elif [[ $bflags == *" $flag "* ]]; then
          OPT[$flag]=1
          shift
        else
          die "$CMD takes no $1 (cluster.sh with no arguments prints the usage)"
        fi
        ;;
      *)
        POS+=("$1")
        shift
        ;;
    esac
  done
  [ -n "${OPT[namespace]:-}" ] || die "$CMD: --namespace is required: name the copy's namespace (there is no default; a Legion pod's own namespace is builds)"
  valid namespace "${OPT[namespace]}" || die "$CMD: --namespace '${OPT[namespace]}' is not a namespace name"
  NS=${OPT[namespace]}
}

positional() {
  [ ${#POS[@]} -eq "$1" ] || die "$CMD takes $2 (got ${#POS[@]} arguments: ${POS[*]:-none})"
}


registry_digest() {
  local registry=$1 repo=$2 ref=$3 url headers first realm="" service="" token
  url="https://$registry/v2/$repo/manifests/$ref"
  headers=$(curl -sSI --max-time 30 -H "Accept: $MANIFEST_TYPES" "$url" | tr -d '\r') || return 1
  first=${headers%%$'\n'*}
  if [[ $first =~ ^HTTP/[0-9.]+\ 401 ]]; then
    local auth
    auth=$(grep -i '^www-authenticate:' <<<"$headers" || true)
    [[ $auth =~ realm=\"([^\"]+)\" ]] && realm=${BASH_REMATCH[1]}
    [[ $auth =~ service=\"([^\"]+)\" ]] && service=${BASH_REMATCH[1]}
    [ -n "$realm" ] || return 1
    token=$(curl -fsS --max-time 30 "$realm?service=$service&scope=repository:$repo:pull" | jq -r '.token // .access_token // empty') || return 1
    [ -n "$token" ] || return 1
    headers=$(printf 'Authorization: Bearer %s' "$token" | curl -sSI --max-time 30 -H @- -H "Accept: $MANIFEST_TYPES" "$url" | tr -d '\r') || return 1
    first=${headers%%$'\n'*}
  fi
  [[ ! $first =~ ^HTTP/[0-9.]+\ 404 ]] || return 3
  [[ $first =~ ^HTTP/[0-9.]+\ 200 ]] || return 1
  sed -n 's/^docker-content-digest:[[:space:]]*\(sha256:[0-9a-f]\{64\}\).*$/\1/Ip' <<<"$headers" | grep -m1 .
}

resolve_image() {
  local ref=$1
  if ! [[ $ref =~ ^([a-z0-9.-]+\.[a-z]+(:[0-9]+)?)/([a-z0-9._/-]+)(:([A-Za-z0-9._-]{1,128}))?(@(sha256:[0-9a-f]{64}))?$ ]]; then
    note "image '$ref' is not registry/repository:tag or registry/repository@sha256:<digest>"
    return 1
  fi
  local registry=${BASH_REMATCH[1]} repo=${BASH_REMATCH[3]} tag=${BASH_REMATCH[5]} digest=${BASH_REMATCH[7]} got status=0
  if [ -z "$tag$digest" ]; then
    note "image '$ref' names neither a tag nor a digest"
    return 1
  fi
  got=$(registry_digest "$registry" "$repo" "${digest:-$tag}") || status=$?
  case $status in
    0) ;;
    3) note "image '$ref' does not resolve: $registry holds no manifest for it"; return 3 ;;
    *) note "image '$ref' does not resolve: could not read its manifest from $registry"; return 1 ;;
  esac
  if [ -n "$digest" ] && [ "$got" != "$digest" ]; then
    note "image '$ref' resolves to $got, not to the digest it names"
    return 1
  fi
  printf '%s/%s@%s\n' "$registry" "$repo" "$got"
}

image_for_commit() {
  local commit=$1 image c i status=0
  image=$(resolve_image "$ENVOY_IMAGE_REPO:$commit") || status=$?
  [ "$status" -eq 0 ] || [ "$status" -eq 3 ] ||
    die "could not read the production image for $commit"
  if [ "$status" -eq 3 ]; then
    status=0
    image=$(resolve_image "$ENVOY_IMAGE_REPO:test-$commit") || status=$?
    [ "$status" -eq 0 ] || [ "$status" -eq 3 ] ||
      die "could not read the candidate image for $commit"
  fi
  if [ "$status" -eq 0 ]; then
    printf '%s\n' "$image"
    return 0
  fi
  c=$commit
  for ((i = 0; i < 100; i++)); do
    c=$(gh api "repos/$LEGION_REPO/commits/$c" --jq '.parents[0].sha // empty') ||
      die "no image $ENVOY_IMAGE_REPO:$commit, and gh api could not read commit $c of $LEGION_REPO"
    [[ $c =~ ^[0-9a-f]{40}$ ]] || die "no image $ENVOY_IMAGE_REPO:$commit, and no first-parent ancestor of it on $LEGION_REPO within $i commits has one"
    if resolve_image "$ENVOY_IMAGE_REPO:$c" >/dev/null 2>&1; then
      die "no production or candidate image for $commit; the newest first-parent ancestor with a production image is $c: pass --dispatch-commit $c or publish an image of $commit"
    fi
  done
  die "no production or candidate image for $commit, and none of its 100 newest first-parent ancestors on $LEGION_REPO has a production image"
}

production_file() {
  gh api "repos/$PRODUCTION_REPO/contents/$1?ref=main" -H 'Accept: application/vnd.github.raw' ||
    die "gh api could not read $1 on $PRODUCTION_REPO main"
}


declare -A PLACEHOLDER_KIND=(
  [NAMESPACE]=namespace [RUN_ID]=run [STORAGE_CLASS]=storage_class [OIDC_ISSUER]=issuer
  [ENVOY_IMAGE]=image [LISTENER_IMAGE]=image [PG_IMAGE]=image [SOCAT_IMAGE]=image [RUNNER_IMAGE]=image
  [PG_TIER]=tier [PG_CPU]=cpu [PG_MEMORY]=memory [PG_VOLUME]=volume
  [PG_MAX_CONNECTIONS]=pg_setting [PG_SHARED_BUFFERS]=pg_setting [PG_EFFECTIVE_CACHE_SIZE]=pg_setting
  [PG_WORK_MEM]=pg_setting [PG_MAINTENANCE_WORK_MEM]=pg_setting [PG_MAX_WAL_SIZE]=pg_setting
  [PG_PASSWORD]=hex [DISPATCH_TOKEN]=hex [LISTENER_TOKEN]=hex [SIGNING_KEY]=hex [ACCOUNT_JWT]=jwt
  [OIDC_KEY_ID]=b64url256 [OIDC_KEY_X]=b64url256 [OIDC_KEY_Y]=b64url256
  [DISPATCH_MEMORY]=dispatch_memory [DRIVE_DEADLINE]=drive_deadline
)

BILLING_LABEL_MARKER='^([[:blank:]]*)[-A-Za-z0-9_.\/]+: __OMP_SESSION__$'

render_manifest() {
  local file=$1 kv key value kind script="" out left
  local billing_key="" session=""
  shift
  for kv in "$@"; do
    key=${kv%%=*} value=${kv#*=}
    case $key in
      BILLING_LABEL_KEY) billing_key=$value; continue ;;
      OMP_SESSION) session=$value; continue ;;
    esac
    kind=${PLACEHOLDER_KIND[$key]:-}
    [ -n "$kind" ] || die "render: no placeholder $key"
    if ! valid "$kind" "$value"; then
      case $kind in hex | jwt) value='<redacted>' ;; esac
      die "render: $key value '$value' is not a valid $kind"
    fi
    script+="s|__${key}__|${value}|g"$'\n'
  done
  [[ -z $session ]] || valid label_value "$session" ||
    die "render: OMP_SESSION value '$session' is not a valid label_value"
  if [[ -n $billing_key ]]; then
    valid billing_label_key "$billing_key" || die "render: '$billing_key' is not an available Kubernetes billing label key"
    [[ -n $session ]] || die "render: billing label '$billing_key' requires a session"
    script+="s|$BILLING_LABEL_MARKER|\\1\"$billing_key\": \"$session\"|"$'\n'
  else
    script+="/$BILLING_LABEL_MARKER/d"$'\n'
  fi
  out=$(sed -E -f - "$file" <<<"$script") || return 1
  left=$(grep -o '__[A-Z][A-Z0-9_]*__' <<<"$out" | sort -u | tr '\n' ' ' || true)
  [ -z "$left" ] || die "render: $file still holds ${left% } once filled"
  printf '%s\n' "$out"
}

run_billing_label_key() {
  local setting key
  setting=$(state 'if has("billing_label_key") or (.session // "") == "" then "key=\(.billing_label_key // "")" else "legacy" end') ||
    return 1
  key=${setting#key=}
  if [[ $setting == legacy ]]; then
    key=${LOADTEST_BILLING_LABEL_KEY:-}
    [[ -n $key ]] || {
      note "$CMD: run $RUN already attributes spend and requires LOADTEST_BILLING_LABEL_KEY"
      return 1
    }
  fi
  [[ -z $key ]] || valid billing_label_key "$key" || {
    note "$CMD: '$key' is not an available Kubernetes billing label key for run $RUN"
    return 1
  }
  printf '%s\n' "$key"
}

manifest_values() {
  local billing_key
  billing_key=$(run_billing_label_key) || return 1
  # shellcheck disable=SC2016 # $dispatch_memory and $billing_key are jq variables
  jq -r --arg dispatch_memory "$DISPATCH_MEMORY_DEFAULT" --arg billing_key "$billing_key" \
    '"NAMESPACE=\(.namespace)", "RUN_ID=\(.run)", "STORAGE_CLASS=\(.storage_class)", "OIDC_ISSUER=\(.oidc_issuer)",
    "ENVOY_IMAGE=\(.images.dispatch)", "LISTENER_IMAGE=\(.images.listener)",
    "PG_IMAGE=\(.images.postgres)", "SOCAT_IMAGE=\(.images.socat)", "RUNNER_IMAGE=\(.images.runner)",
    "PG_TIER=\(.postgres.tier)", "PG_CPU=\(.postgres.cpu)", "PG_MEMORY=\(.postgres.memory)",
    "PG_VOLUME=\(.postgres.volume)", "DISPATCH_MEMORY=\(.dispatch_memory // $dispatch_memory)",
    "PG_MAX_CONNECTIONS=\(.postgres.settings.max_connections)",
    "PG_SHARED_BUFFERS=\(.postgres.settings.shared_buffers)",
    "PG_EFFECTIVE_CACHE_SIZE=\(.postgres.settings.effective_cache_size)",
    "PG_WORK_MEM=\(.postgres.settings.work_mem)",
    "PG_MAINTENANCE_WORK_MEM=\(.postgres.settings.maintenance_work_mem)",
    "PG_MAX_WAL_SIZE=\(.postgres.settings.max_wal_size)",
    "ACCOUNT_JWT=\(.secrets.account_token)",
    "OIDC_KEY_ID=\(.oidc_key.kid)", "OIDC_KEY_X=\(.oidc_key.x)", "OIDC_KEY_Y=\(.oidc_key.y)",
    "BILLING_LABEL_KEY=\($billing_key)", "OMP_SESSION=\(.session // "")",
    "PG_PASSWORD=\(.secrets.pg_password)", "DISPATCH_TOKEN=\(.secrets.dispatch_token)",
    "LISTENER_TOKEN=\(.secrets.listener_token)", "SIGNING_KEY=\(.secrets.signing_key)"' "$STATE"
}

require_own_issuer() {
  [ -n "$(state '.oidc_key.kid // empty')" ] ||
    die "$CMD: run $RUN's state.json holds no oidc_key: a cluster.sh from before the copy served its own token issuer made it, so its manifests no longer render. Nothing was changed. Take it down and start a new run: cluster.sh down --namespace $NS, then cluster.sh up"
}

apply_manifest() {
  local name=$1 values=() input try err
  shift
  [ $# -gt 0 ] || set -- "${SSA[@]}"
  input=$(manifest_values) || return 1
  mapfile -t values <<<"$input"
  err=$RUN_DIR/tmp/apply-$name.err
  mkdir -p -- "$RUN_DIR/tmp"
  for try in 1 2 3 4 5; do
    if render_manifest "$MANIFESTS/$name" "${values[@]}" | kube "$@" >/dev/null 2>"$err"; then
      return 0
    fi
    if ! grep -q 'the object has been modified' "$err" || ((try == 5)); then break; fi
    note "kubectl $1 of manifests/$name: the quota was updated under it (try $try of 5); retrying in 3 s"
    sleep 3
  done
  cat -- "$err" >&2
  die "kubectl $1 of manifests/$name failed"
}

pg_tier() {
  local cpu=$1 gi=$2 mb=$(($2 * 1024)) conns
  ((gi >= 4)) || die "db-size: Cloud SQL's max_connections table starts its custom tiers at 3.75 GB; give at least 4Gi"
  if ((gi >= 120)); then conns=1000
  elif ((gi >= 60)); then conns=800
  elif ((gi >= 30)); then conns=600
  elif ((gi >= 15)); then conns=500
  elif ((mb * 10 >= 75 * 1024)); then conns=400
  elif ((gi >= 6)); then conns=200
  else conns=100
  fi
  jq -n --argjson cpu "$cpu" --argjson mb "$mb" --argjson gi "$gi" --argjson conns "$conns" '{
    tier: "db-custom-\($cpu)-\($mb)", cpu: "\($cpu)", memory: "\($gi)Gi",
    settings: {max_connections: "\($conns)", shared_buffers: "\($mb / 3 | floor)MB",
      effective_cache_size: "\($mb * 4 / 10 | floor)MB", work_mem: "4MB",
      maintenance_work_mem: "64MB", max_wal_size: "1504MB"}}'
}


use_run() {
  local run=${OPT[run]:-} lock lock_run=""
  if [ -z "$run" ] || [ "${1:-}" != any-run ]; then
    lock=$(kube_lock_get)
    [ -z "$lock" ] || lock_run=$(jq -r '.data.run // ""' <<<"$lock")
  fi
  if [ -z "$run" ]; then
    [ -n "$lock_run" ] || die "namespace $NS has no lock ConfigMap $LOCK, so no run is up there (cluster.sh up first, or name a run with --run)"
    run=$lock_run
  elif [ -n "$lock_run" ] && [ "$run" != "$lock_run" ]; then
    note "the lock ConfigMap $LOCK in $NS names run $lock_run; --run names run $run."
    die "$CMD: run $run is not the run that is up in $NS: run $lock_run is, and the copy's fixed names (the pods runner and postgres-0, the deployments dispatch and listener) all reach its copy, so a command of run $run would drive run $lock_run's. cluster.sh status --namespace $NS reads run $lock_run; cluster.sh collect --namespace $NS --run $run packs run $run's results; cluster.sh down --namespace $NS --run $run removes what is left of run $run."
  fi
  valid run "$run" || die "run id '$run' is not one cluster.sh makes"
  set_run "$run"
  [ -f "$STATE" ] || die "no $STATE: run $run was not started from this pod (LOADTEST_CLUSTER_ROOT $CLUSTER_ROOT)"
  [ "$(jq -r .namespace "$STATE")" = "$NS" ] || die "run $run is in namespace $(jq -r .namespace "$STATE"), not $NS"
  pid_ns_check
  register_command
}

pid_ns() { readlink /proc/self/ns/pid 2>/dev/null || true; }

pid_ns_foreign() {
  PID_NS_RECORDED=""
  [ ! -f "$STATE" ] || PID_NS_RECORDED=$(jq -r '.pid_ns // ""' "$STATE")
  PID_NS_HERE=$(pid_ns)
  [ -n "$PID_NS_RECORDED" ] && [ -n "$PID_NS_HERE" ] && [ "$PID_NS_RECORDED" != "$PID_NS_HERE" ]
}

pid_ns_check() {
  pid_ns_foreign || return 0
  note "run $RUN was started in PID namespace $PID_NS_RECORDED by pod $(state '.holder_pod // "?"'), and this command runs in $PID_NS_HERE."
  die "$CMD: only the role that ran up can drive run $RUN: its pids mean nothing in this PID namespace, so a command from here would hold a heartbeat it cannot see. Run your own copy in another namespace, or ask that role's holder (issue $(lock_issue)) to run it. cluster.sh status and cluster.sh down work from here."
}

lock_issue() {
  local lock
  lock=$(kube_lock_get 2>/dev/null) || lock=""
  [ -n "$lock" ] || {
    echo '?'
    return 0
  }
  jq -r '.data.issue // "?"' <<<"$lock"
}

proc_start() { sed -E 's/^.*\) //' "/proc/$1/stat" 2>/dev/null | cut -d' ' -f20; }

register_command() {
  [[ $CMD == _* ]] && return 0
  mkdir -p -- "$RUN_DIR/commands"
  proc_start "$$" >"$RUN_DIR/commands/$$"
}

run_command_alive() {
  local f pid until alive=1
  for f in "$RUN_DIR"/commands/*; do
    [ -f "$f" ] || continue
    pid=${f##*/}
    if [[ $pid =~ ^[0-9]+$ ]] && [ -n "$(<"$f")" ] && [ "$(proc_start "$pid")" = "$(<"$f")" ]; then
      alive=0
    else
      rm -f -- "$f"
    fi
  done
  if ((alive != 0)); then
    until=$(hold_until)
    [ -z "$until" ] || ((EPOCHSECONDS >= until)) || alive=0
  fi
  return "$alive"
}

KEEP_FOR_DEFAULT=2h

hold_until() {
  local until
  until=$(cat -- "$RUN_DIR/hold-until" 2>/dev/null) || return 0
  [[ $until =~ ^[0-9]+$ ]] || return 0
  printf '%s\n' "$until"
}

hold_set() {
  [ -d "$RUN_DIR" ] || return 1
  printf '%s\n' "$((EPOCHSECONDS + $1))" >"$RUN_DIR/hold-until"
}

hold_at() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

set_run() {
  RUN=$1
  RUN_DIR=$CLUSTER_ROOT/$RUN
  STATE=$RUN_DIR/state.json
  LOADGEN=$RUN_DIR/loadgen
  FIXTUREBUCKETS=$RUN_DIR/fixturebuckets
  STORED_ORDER_BIN=$RUN_DIR/envoy-dispatch
  BROWSERTYPE_BIN=$RUN_DIR/browsertype
}

state() { jq -r "$1" "$STATE"; }

state_set() {
  local filter=$1 tmp
  shift
  tmp=$(umask 077 && mktemp "$RUN_DIR/.state.XXXXXX")
  jq "$@" "$filter" "$STATE" >"$tmp"
  mv -- "$tmp" "$STATE"
}

dispatch_patch() { workload_patch deployment dispatch "$1"; }

# shellcheck disable=SC2016 # jq's variables
workload_patch() {
  local kind=$1 name=$2 patch=$3 workload version guarded out try
  for try in 1 2 3 4 5; do
    workload=$(kube_read get "$kind" "$name" -o json) || return 1
    version=$(jq -er --arg run "$RUN" '.metadata | select(.labels["dispatch-loadtest/run"] == $run) | .resourceVersion | select(type == "string" and length > 0)' <<<"$workload") || {
      note "$kind $name does not name run $RUN or has no resourceVersion. Refusing its patch."
      return 1
    }
    guarded=$(jq -c --arg version "$version" '.metadata.resourceVersion = $version' <<<"$patch") || return 1
    copy_is_ours "$kind $name" || return 1
    if out=$(kube patch "$kind" "$name" --type strategic -p "$guarded" 2>&1); then
      return 0
    fi
    if [[ $out != *"the object has been modified"* ]] || ((try == 5)); then
      note "$out"
      return 1
    fi
    sleep 3
  done
}

dispatch_replicas() { state '.dispatch_replicas // 1'; }

require_one_replica() {
  local replicas
  replicas=$(dispatch_replicas)
  [ "$replicas" = 1 ] ||
    die "$CMD: run $RUN's Dispatch has $replicas replicas, and $CMD runs on one alone: it reads Dispatch's profiles and /metrics through a Service, which picks a pod for each connection. Nothing was changed. open-docs runs on several"
}

loadgen_local() { LOADTEST_ROOT=$RUN_DIR "$LOADGEN" "$@"; }

endpoints() {
  JOB_SECRETS=$RUNNER_SECRETS/$1.$(random_hex 8)
  [[ $JOB_SECRETS =~ ^/work/secrets/[A-Za-z0-9._-]+$ ]] || die "the runner job name '$1' is not letters, digits, '.', '_' and '-' alone"
  ENDPOINTS=(
    -url "http://dispatch.$NS.svc:8766" -token-file "$JOB_SECRETS/dispatch-token"
    -listener "http://listener.$NS.svc:9020" -listener-token-file "$JOB_SECRETS/listener-token"
    -nats "nats://nats.$NS.svc:4222" -nats-mon "http://nats-0.nats-headless.$NS.svc:8222"
    -pprof "http://dispatch-pprof.$NS.svc:6061" -metrics "http://dispatch.$NS.svc:8766"
    -pg-file "$JOB_SECRETS/pg-url" -nats-server-name nats-0
  )
}

pg_url() { printf 'postgres://dispatch:%s@postgres.%s.svc:5432/dispatch?sslmode=disable\n' "$(state .secrets.pg_password)" "$NS"; }

credentials() {
  state .secrets.dispatch_token && state .secrets.listener_token && pg_url
}

RUNNER_SECRETS=/work/secrets

# shellcheck disable=SC2016 # expanded by the runner's sh
RUNNER_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && for f in dispatch-token listener-token pg-url; do IFS= read -r v && printf "%s\n" "$v" >"$secrets/$f" || exit 1; done) || { rm -rf -- "$secrets"; exit 1; }'

# shellcheck disable=SC2016 # expanded by the runner's sh
RUNNER_SECRETS_CLEANUP='trap "rm -rf -- \"\$secrets\"" EXIT; trap "exit 143" HUP INT TERM; '


kube_lock_get() {
  kube get configmap "$LOCK" --ignore-not-found -o json || die "kubectl could not read ConfigMap $LOCK in $NS"
}

copy_is_ours() {
  local lock try rc err ans=2 errs
  errs=$(mktemp "${TMPDIR:-/tmp}/lock-read.XXXXXX" 2>/dev/null) || errs=/dev/null
  for ((try = 1; try <= LOCK_READ_TRIES; try++)); do
    rc=0
    lock=$(kube_lock_get 2>"$errs") || rc=$?
    if ((rc == 0)); then
      ans=0
      if [ -n "$lock" ] && [ "$(jq -r '.data.run // ""' <<<"$lock")" != "$RUN" ]; then
        ans=1
        note "the lock no longer names run $RUN, so $1 is another run's now; this run stops and removes nothing of it"
      fi
      break
    fi
    ((try == LOCK_READ_TRIES)) || sleep "$LOCK_READ_RETRY_SECONDS"
  done
  if ((ans == 2)); then
    err=$(<"$errs")
    err=${err//$'\n'/ }
    note "could not read the lock $LOCK in $NS after $LOCK_READ_TRIES tries (the last one said: ${err:-nothing}), so whether $1 is still this run's is not known; this run stops and removes nothing"
  fi
  [ "$errs" = /dev/null ] || rm -f -- "$errs"
  return "$ans"
}

step_gone() {
  [ "$(proc_start "$1")" != "$2" ] || [ ! -d "$RUN_DIR" ]
}

heartbeat_age() {
  local t
  t=$(date -u -d "$1" +%s 2>/dev/null) || {
    echo unknown
    return
  }
  echo $(($(now) - t))
}

refuse_lock() {
  local pod uid issue run started hb age
  IFS=$'\t' read -r pod uid issue run started hb < <(jq -r '.data | [."holder-pod", ."holder-uid", .issue, .run, .started, .heartbeat] | map(. // "?") | @tsv' <<<"$1")
  age=$(heartbeat_age "$hb")
  note "namespace $NS is locked: ConfigMap $LOCK names run $run, holder pod $pod (uid $uid, issue $issue), started $started, last heartbeat $hb, $age s ago."
  if [[ $age =~ ^[0-9]+$ ]] && ((age > STALE_SECONDS)); then
    note "that heartbeat is older than $((STALE_SECONDS / 60)) min, so the holder is stale: pod $pod, issue $issue."
    note "confirm with issue $issue's holder that run $run is abandoned before you clear it (ask on $issue: a kept run holds its copy for typing steps and replays, and the down below deletes it)."
    note "once they confirm, clear its copy and the lock with: cluster.sh down --namespace $NS --run $run"
  else
    note "one copy at a time: wait for that run to end (its holder updates the heartbeat every 60 s)"
  fi
  exit 2
}

kube_lock_take() {
  local now existing
  now=$(utc_now)
  existing=$(kube_lock_get)
  [ -z "$existing" ] || refuse_lock "$existing"
  if ! jq -n --arg name "$LOCK" --arg run "$RUN" --arg pod "$HOLDER_POD" --arg uid "$POD_UID" \
    --arg issue "$LEGION_ISSUE" --arg now "$now" --arg run_label "$RUN_LABEL" '{apiVersion: "v1", kind: "ConfigMap",
      metadata: {name: $name, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($run_label): $run}},
      data: {"holder-pod": $pod, "holder-uid": $uid, issue: $issue, run: $run, started: $now, heartbeat: $now}}' |
    kube create -f - >/dev/null; then
    existing=$(kube_lock_get)
    [ -z "$existing" ] || refuse_lock "$existing"
    die "kubectl could not create the lock ConfigMap $LOCK in $NS"
  fi
}


start_daemon() {
  local name=$1 daemon
  local -
  set +m
  setsid bash "$SELF" "_$name" --namespace "$NS" --run "$RUN" >>"$RUN_DIR/logs/$name.log" 2>&1 </dev/null &
  daemon=$!
  until daemon_alive "$name"; do
    pid_running "$daemon" || {
      daemon_alive "$name" && return 0
      die "the $name daemon ended before this command saw its pidfile name it running; see $RUN_DIR/logs/$name.log"
    }
    sleep 0.1
  done
}

pid_running() {
  local stat
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}

daemon_pid() {
  local pid
  pid=$(cat -- "$RUN_DIR/$1.pid" 2>/dev/null) || return 1
  [[ $pid =~ ^[0-9]+$ ]] || return 1
  tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null | grep -qF -- "_$1 --namespace $NS --run $RUN" || return 1
  printf '%s\n' "$pid"
}

daemon_alive() {
  daemon_pid "$1" >/dev/null
}

ensure_daemons() {
  local name
  for name in heartbeat sampler; do
    daemon_alive "$name" || {
      note "the $name daemon is not running; starting it"
      start_daemon "$name"
    }
  done
}

stop_daemon() {
  local name=$1 pid i
  if pid=$(daemon_pid "$name"); then
    kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
    for ((i = 0; i < 100; i++)); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.1
    done
  fi
  rm -f -- "$RUN_DIR/$name.pid"
}

cmd__heartbeat() {
  parse "namespace run" "" "$@"
  use_run any-run
  printf '%s\n' "$$" >"$RUN_DIR/heartbeat.pid"
  local patch out lock
  while :; do
    sleep 60
    if ! run_command_alive; then
      note "heartbeat: no command of run $RUN is alive and no hold holds it; stopping, so the lock ages and goes stale"
      rm -f -- "$RUN_DIR/heartbeat.pid"
      exit 0
    fi
    patch=$(jq -nc --arg run "$RUN" --arg now "$(utc_now)" \
      '[{op: "test", path: "/data/run", value: $run}, {op: "replace", path: "/data/heartbeat", value: $now}]')
    if ! out=$(kube patch configmap "$LOCK" --type json -p "$patch" 2>&1); then
      lock=$(kube_lock_get 2>/dev/null) || {
        note "heartbeat: $out"
        continue
      }
      if [ -z "$lock" ] || [ "$(jq -r .data.run <<<"$lock")" != "$RUN" ]; then
        note "heartbeat: the lock no longer names run $RUN; stopping"
        exit 0
      fi
      note "heartbeat: $out"
    fi
  done
}


SAMPLER_GRACE_CHECKS=2

# shellcheck disable=SC2016 # expanded by the container's sh
SAMPLE_SCRIPT='while :; do
  for f in cpu.stat cpu.max memory.current memory.stat memory.max; do [ -r "/sys/fs/cgroup/$f" ] || echo "error /sys/fs/cgroup/$f is not readable"; done
  grep -E "^(usage_usec|throttled_usec) " /sys/fs/cgroup/cpu.stat
  echo "cpu_max $(cat /sys/fs/cgroup/cpu.max)"
  echo "memory_current $(cat /sys/fs/cgroup/memory.current)"
  grep "^inactive_file " /sys/fs/cgroup/memory.stat
  m=; read -r m </sys/fs/cgroup/memory.max; echo "memory_max $m"
  echo end
  sleep 5
done'

role_target() {
  T_POD=""
  case $1 in
    dispatch) T_ROLE=dispatch T_CONTAINER=envoy-dispatch ;;
    pprof) T_ROLE=dispatch T_CONTAINER=pprof ;;
    postgres) T_ROLE=postgres T_CONTAINER=postgres ;;
    nats-[0-2]) T_ROLE=nats T_CONTAINER=nats T_POD=$1 ;;
    listener) T_ROLE=listener T_CONTAINER=envoy-listener ;;
    runner) T_ROLE=runner T_CONTAINER=runner ;;
    drive) T_ROLE=drive T_CONTAINER=drive ;;
    *) die "no sampled role $1" ;;
  esac
}

find_pod() {
  local pods
  pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$1" -o json) || return 1
  running_pod "$pods" "$1" "${2:-}"
}

find_pods() {
  local pods
  pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$1" -o json) || return 1
  running_pods "$pods" "$1"
}

running_pod() {
  local pods
  pods=$(running_pods "$@") || return 1
  printf '%s\n' "${pods%%$'\n'*}"
}

running_pods() {
  jq -r --arg role_label "$ROLE_LABEL" --arg role "$2" --arg name "${3:-}" '.items[] | select(.metadata.deletionTimestamp == null
    and .status.phase == "Running" and .metadata.labels[$role_label] == $role and ($name == "" or .metadata.name == $name))
    | .metadata.name' <<<"$1"
}

sample_at() {
  local now=$EPOCHREALTIME
  printf -v AT '%(%Y-%m-%dT%H:%M:%S)T' "${now%.*}"
  AT+=".${now#*.}Z"
}

emit_error() {
  local msg=$4
  msg=${msg//\\/\\\\}
  msg=${msg//\"/\\\"}
  msg=${msg//[$'\001'-$'\037']/ }
  sample_at
  printf '{"at":"%s","role":"%s","pod":"%s","container":"%s","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"memory_max":"","error":"%s"}\n' \
    "$AT" "$1" "$2" "$3" "$msg" >>"$5"
}

parse_samples() {
  local role=$1 pod=$2 ctr=$3 out=$4 line usage="" thr="" cmax="" cur="" inact="" mmax="" err=""
  while IFS= read -r -t 30 line; do
    case $line in
      "usage_usec "*) usage=${line#* } ;;
      "throttled_usec "*) thr=${line#* } ;;
      "cpu_max "*) cmax=${line#* } ;;
      "memory_current "*) cur=${line#* } ;;
      "inactive_file "*) inact=${line#* } ;;
      "memory_max "*) mmax=${line#* } ;;
      "error "*) err+="${err:+; }${line#* }" ;;
      end)
        if [ -z "$err" ] && [[ $usage =~ ^[0-9]+$ && $thr =~ ^[0-9]+$ && $cur =~ ^[0-9]+$ && $inact =~ ^[0-9]+$ ]] &&
          [[ $cmax =~ ^(max|[0-9]+)\ [0-9]+$ && $mmax =~ ^(max|[0-9]+)$ ]]; then
          sample_at
          printf '{"at":"%s","role":"%s","pod":"%s","container":"%s","usage_usec":%s,"throttled_usec":%s,"cpu_max":"%s","memory_current":%s,"inactive_file":%s,"memory_max":"%s","error":""}\n' \
            "$AT" "$role" "$pod" "$ctr" "$usage" "$thr" "$cmax" "$cur" "$inact" "$mmax" >>"$out"
        else
          emit_error "$role" "$pod" "$ctr" "incomplete read: ${err:-usage_usec=$usage throttled_usec=$thr cpu.max=$cmax memory.current=$cur inactive_file=$inact memory.max=$mmax}" "$out"
        fi
        usage="" thr="" cmax="" cur="" inact="" mmax="" err=""
        ;;
    esac
  done
}

sample_pod() {
  local role=$1 pod=$2 out=$3 errf=$4 kpid
  parse_samples "$role" "$pod" "$T_CONTAINER" "$out" < <(exec kubectl -n "$NS" exec "$pod" -c "$T_CONTAINER" -- sh -c "$SAMPLE_SCRIPT" 2>"$errf")
  kpid=$!
  kill "$kpid" 2>/dev/null || true
  wait "$kpid" 2>/dev/null || true
  emit_error "$role" "$pod" "$T_CONTAINER" "the kubectl exec stream ended or went silent for 30 s: $(tr '\n' ' ' <"$errf" | tail -c 400)" "$out"
}

sample_role_once() {
  local role=$1 out=$2 pod errf
  role_target "$role"
  errf=$(mktemp "$RUN_DIR/tmp/sampler.XXXXXX")
  if ! pod=$(find_pod "$T_ROLE" "$T_POD" 2>"$errf"); then
    emit_error "$role" "" "$T_CONTAINER" "pod lookup failed: $(tr '\n' ' ' <"$errf")" "$out"
  elif [ -z "$pod" ]; then
    emit_error "$role" "" "$T_CONTAINER" "no running pod with labels $RUN_LABEL=$RUN,$ROLE_LABEL=$T_ROLE${T_POD:+ named $T_POD}" "$out"
  else
    sample_pod "$role" "$pod" "$out" "$errf"
  fi
  rm -f -- "$errf"
}

sample_each_pod_loop() {
  local role=$1 out=$2 pods pod errf=""
  local -A samplers=()
  trap '[ -z "${errf:-}" ] || rm -f -- "$errf"; exit 143' TERM
  role_target "$role"
  errf=$(mktemp "$RUN_DIR/tmp/sampler.XXXXXX")
  while :; do
    if ! pods=$(find_pods "$T_ROLE" 2>"$errf"); then
      emit_error "$role" "" "$T_CONTAINER" "pod lookup failed: $(tr '\n' ' ' <"$errf")" "$out"
    elif [ -z "$pods" ]; then
      emit_error "$role" "" "$T_CONTAINER" "no running pod with labels $RUN_LABEL=$RUN,$ROLE_LABEL=$T_ROLE" "$out"
    fi
    for pod in $pods; do
      if [ -n "${samplers[$pod]:-}" ] && kill -0 "${samplers[$pod]}" 2>/dev/null; then continue; fi
      (
        errf=""
        trap '[ -z "${errf:-}" ] || rm -f -- "$errf"; exit 143' TERM
        errf=$(mktemp "$RUN_DIR/tmp/sampler.XXXXXX")
        sample_pod "$role" "$pod" "$out" "$errf"
        rm -f -- "$errf"
      ) &
      samplers[$pod]=$!
    done
    sleep 5
  done
}

sample_role_loop() {
  local role=$1 out=$2 pid=${3:-} start=${4:-} errf=""
  trap '[ -z "${errf:-}" ] || rm -f -- "$errf"; exit 143' TERM
  while [ -z "$pid" ] || ! step_gone "$pid" "$start"; do
    sample_role_once "$role" "$out" || true
    [ -z "$pid" ] || ! step_gone "$pid" "$start" || break
    sleep 5
  done
}

cmd__sampler() {
  parse "namespace run" "" "$@"
  use_run any-run
  printf '%s\n' "$$" >"$RUN_DIR/sampler.pid"
  local role
  for role in "${SAMPLE_ROLES[@]}"; do
    case $role in
      dispatch | pprof) sample_each_pod_loop "$role" "$RUN_DIR/cgroup.jsonl" & ;;
      *) sample_role_loop "$role" "$RUN_DIR/cgroup.jsonl" & ;;
    esac
  done
  sampler_wait
}

sampler_wait() {
  local misses=0 why=""
  while [ -z "$why" ]; do
    sleep 60
    if [ ! -d "$RUN_DIR" ]; then
      why="the run directory $RUN_DIR is gone"
    elif daemon_alive heartbeat; then
      misses=0
    elif ((++misses >= SAMPLER_GRACE_CHECKS)); then
      why="no heartbeat of run $RUN has been alive for $((SAMPLER_GRACE_CHECKS * 60)) s"
    fi
  done
  note "sampler: $why; stopping every role loop with its kubectl exec, and exiting"
  rm -f -- "$RUN_DIR/sampler.pid"
  trap '' TERM
  kill -TERM -- "-$$" 2>/dev/null || true
  exit 0
}


psql_at() {
  kube_read exec postgres-0 -c postgres -- psql -X -U dispatch -d "$1" -v ON_ERROR_STOP=1 -At -c "$2"
}
psql_write() {
  postgres_exec psql -X -U dispatch -d "$1" -v ON_ERROR_STOP=1 -At -c 'set statement_timeout = 0' -c "$2"
}

copy_exec() {
  local pod=$1 container=$2 what=$3 seconds=300 stdin=()
  shift 3
  while :; do
    case ${1:-} in
    -t)
      seconds=$2
      shift 2
      ;;
    -i)
      stdin=(-i)
      shift
      ;;
    *) break ;;
    esac
  done
  copy_is_ours "$what" || return 1
  kube_for "$seconds" exec "${stdin[@]}" "$pod" -c "$container" -- "$@"
}

postgres_exec() { copy_exec postgres-0 postgres "the Postgres pod postgres-0" "$@"; }

db_exists() {
  local count
  count=$(psql_at postgres "select count(*) from pg_database where datname = '$1'") ||
    die "could not read whether the copy's Postgres holds database $1 (kubectl's or psql's words above)"
  case $count in
    0) return 1 ;;
    1) return 0 ;;
    *) die "could not tell whether the copy's Postgres holds database $1: its count in pg_database reads '$count', not 0 or 1" ;;
  esac
}

pg_has_table() { [ "$(psql_at "$1" "select to_regclass('public.$2') is not null")" = t ]; }

pg_stats() {
  local file=$1 has sql
  if ! has=$(psql_at postgres "select to_regclass('pg_catalog.pg_stat_checkpointer') is not null"); then
    note "reading Postgres's write-out counters failed; no ${file##*/}"
    return 0
  fi
  sql="select json_build_object('at', now(), 'bgwriter', (select row_to_json(b) from pg_stat_bgwriter b)"
  [ "$has" != t ] || sql+=", 'checkpointer', (select row_to_json(c) from pg_stat_checkpointer c)"
  if psql_at postgres "$sql)" >"$file.tmp" && jq -e .bgwriter "$file.tmp" >/dev/null 2>&1; then
    mv -- "$file.tmp" "$file"
  else
    rm -f -- "$file.tmp"
    note "reading Postgres's write-out counters failed; no ${file##*/}"
  fi
}


pg_disk() {
  local out rc=0
  out=$(kube_read exec postgres-0 -c postgres -- df -B1 --output=size,used,avail "$PG_DATA_MOUNT" 2>&1) || rc=$?
  if ((rc != 0)); then
    printf 'df of %s in postgres-0 failed (exit %s): %s\n' "$PG_DATA_MOUNT" "$rc" "$(tr '\n' ' ' <<<"$out")"
    return 1
  fi
  if awk '$1 ~ /^[0-9]+$/ && $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ { print $1, $2, $3; found = 1; exit }
    END { exit !found }' <<<"$out"; then
    return 0
  fi
  printf 'df of %s in postgres-0 gave no size, used and free bytes: %s\n' "$PG_DATA_MOUNT" "$(tr '\n' ' ' <<<"$out")"
  return 1
}

pg_disk_sample() {
  local file=$1 out
  PG_DISK_SIZE="" PG_DISK_USED="" PG_DISK_FREE=""
  if out=$(pg_disk); then
    read -r PG_DISK_SIZE PG_DISK_USED PG_DISK_FREE <<<"$out"
    jq -nc --arg at "$(utc_now)" --argjson size "$PG_DISK_SIZE" --argjson used "$PG_DISK_USED" --argjson free "$PG_DISK_FREE" \
      '{at: $at, size_bytes: $size, used_bytes: $used, free_bytes: $free}' >>"$file"
    return 0
  fi
  jq -nc --arg at "$(utc_now)" --arg why "$out" '{at: $at, error: $why}' >>"$file"
  note "reading the Postgres data volume failed: $out"
  return 1
}

pg_disk_low() {
  [ -n "$PG_DISK_SIZE" ] && ((PG_DISK_SIZE > 0)) || return 1
  ((PG_DISK_FREE * 100 < PG_DISK_SIZE * PG_DISK_MIN_FREE_PCT))
}

pg_disk_gib() { awk -v b="$1" 'BEGIN { printf "%.1f GiB", b / 1073741824 }'; }

pg_disk_detail() {
  printf '%s is %s, %s used, %s free (%s%% of it), under the %s%% (%s) a step needs; up --pg-volume SIZE gives a bigger volume (default %s, at most %sGi)' \
    "$PG_DATA_MOUNT" "$(pg_disk_gib "$PG_DISK_SIZE")" "$(pg_disk_gib "$PG_DISK_USED")" "$(pg_disk_gib "$PG_DISK_FREE")" \
    "$((PG_DISK_FREE * 100 / PG_DISK_SIZE))" "$PG_DISK_MIN_FREE_PCT" "$(pg_disk_gib $((PG_DISK_SIZE * PG_DISK_MIN_FREE_PCT / 100)))" \
    "$PG_VOLUME_DEFAULT" "$PG_VOLUME_MAX_GI"
}

pg_disk_write() {
  local dir=$1 file=$2
  [ -f "$file" ] || return 0
  # shellcheck disable=SC2016 # $read and $pct are jq's variables
  if jq -s --argjson pct "$PG_DISK_MIN_FREE_PCT" '[.[] | select(has("error") | not)] as $read
    | {size_bytes: ($read | last | .size_bytes), used_before: ($read | first | .used_bytes),
      used_after: ($read | last | .used_bytes), used_peak: ($read | map(.used_bytes) | max),
      free_min: ($read | map(.free_bytes) | min), samples: ., threshold_pct: $pct}' "$file" >"$dir/pg-disk.json.tmp"; then
    mv -- "$dir/pg-disk.json.tmp" "$dir/pg-disk.json"
    rm -f -- "$file"
  else
    rm -f -- "$dir/pg-disk.json.tmp"
    note "step ${dir##*/}: summing the Postgres data volume's readings failed; no pg-disk.json"
  fi
}

pg_disk_watch() {
  local name=$1 dir=$2 job=$3 file=$4 pid=$5 start=$6 nap="" guard stopped=0 committed=0 recorded=0
  trap 'stopped=1; [ -z "$nap" ] || kill -- "$nap" 2>/dev/null' TERM
  while :; do
    ((stopped == 0)) || return 0
    sleep "$PG_DISK_POLL_SECONDS" &
    nap=$!
    ((stopped == 0)) || { kill -- "$nap" 2>/dev/null; return 0; }
    wait "$nap" || true
    nap=""
    ((stopped == 0)) || return 0
    if step_gone "$pid" "$start"; then
      note "step $name: the step that started this disk watcher is gone; it stops, recording nothing and stopping no job"
      return 0
    fi
    if ((committed == 0)); then
      pg_disk_sample "$file" || continue
      pg_disk_low || continue
      committed=1
    fi
    ((stopped == 0)) || return 0
    guard=0
    runner_stop "$job" || guard=$?
    if ((guard == 0 || guard == 3)) && ((recorded == 0)); then
      record_failure "$dir" pg_disk postgres "$(pg_disk_detail); the step's loadgen run was stopped before Postgres filled the volume"
      recorded=1
    fi
    case $guard in
    0)
      typing_stop "$name" "$dir" || note "step $name: stopping browser typing after the disk watcher fired failed"
      return 0
      ;;
    1)
      note "step $name: the disk watcher stops, recording nothing and stopping no job"
      return 0
      ;;
    2)
      note "step $name: the disk watcher records nothing and stops no job at this poll; it reads the lock again at the next one"
      continue
      ;;
    *)
      note "step $name: kubectl could not send the runner job $job its SIGTERM; the disk watcher tries again at its next poll"
      continue
      ;;
    esac
  done
}

pg_disk_watch_stop() {
  local pid=$PG_DISK_WATCHER name=$PG_DISK_WATCH_STEP deadline kids=() NOW fine_naps=0
  [ -n "$pid" ] || return 0
  PG_DISK_WATCHER="" PG_DISK_WATCH_STEP=""
  kill -- "$pid" 2>/dev/null || true
  timer_now "stop $name term"
  deadline=$((NOW + PG_DISK_STOP_SECONDS))
  while kill -0 -- "$pid" 2>/dev/null; do
    timer_now "stop $name poll deadline=$deadline"
    if ((NOW >= deadline)); then
      read -ra kids <"/proc/$pid/task/$pid/children" 2>/dev/null || true
      kill -KILL -- "$pid" "${kids[@]}" 2>/dev/null || true
      note "step $name: the disk watcher did not end within $PG_DISK_STOP_SECONDS s of its SIGTERM, so it was killed"
      break
    fi
    if ((fine_naps < PG_DISK_STOP_FINE_POLLS)); then
      sleep "$PG_DISK_STOP_FINE_SECONDS"
      fine_naps=$((fine_naps + 1))
    else
      sleep 1
    fi
  done
  wait "$pid" 2>/dev/null || true
}

nats_box() {
  local pod=${NATS_BOX_POD:-}
  if [ -z "$pod" ]; then
    pod=$(find_pod nats-box) || die "kubectl could not list the nats-box pod"
    [ -n "$pod" ] || die "no running nats-box pod in $NS"
  fi
  case "${1:-} ${2:-}" in
    "stream info" | "stream ls" | "kv ls") kube_read exec "$pod" -c nats-box -- nats --server "nats://nats.$NS.svc:4222" "$@" ;;
    *) kube exec "$pod" -c nats-box -- nats --server "nats://nats.$NS.svc:4222" "$@" ;;
  esac
}

scale_to() {
  local d=$1 n=$2 seconds=${3:-900} deadline pods
  copy_is_ours "deployment $d" ||
    die "refusing to scale deployment $d to $n in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  kube scale deployment "$d" --replicas "$n" >/dev/null || die "kubectl could not scale deployment $d to $n"
  if ((n == 0)); then
    deadline=$((EPOCHSECONDS + 180))
    while :; do
      pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$d" -o name) || pods="(kubectl get failed)"
      [ -n "$pods" ] || break
      ((EPOCHSECONDS < deadline)) || die "deployment $d still has pods 180 s after it was scaled to 0: $pods"
      sleep 2
    done
  else
    kube_for $((seconds + 60)) rollout status "deployment/$d" --timeout="${seconds}s" >/dev/null ||
      die "deployment $d was not ready within $seconds s (kubectl -n $NS describe deployment $d says why)"
  fi
}

wait_dispatch_healthy() {
  local seconds=${1:-180} want healthy pods pod="" body=""
  local deadline=$((EPOCHSECONDS + seconds))
  want=$(dispatch_replicas)
  while :; do
    pods=$(find_pods dispatch) || pods=""
    healthy=0
    for pod in $pods; do
      body=$(kube exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/healthz 2>/dev/null) || body=""
      jq -e '.ok and .nats' <<<"$body" >/dev/null 2>&1 || break
      ((++healthy))
    done
    if ((healthy == want)) && [ "$(wc -w <<<"$pods")" -eq "$want" ]; then
      HEALTHZ=$body
      return 0
    fi
    ((EPOCHSECONDS < deadline)) || die "Dispatch's /healthz did not report ok and nats on each of $want pods within $seconds s (last answer: ${body:-none}, of ${pod:-no pod}); kubectl -n $NS logs deployment/dispatch -c envoy-dispatch says why"
    sleep 3
  done
}

wait_notification_stream() {
  local deadline=$((EPOCHSECONDS + 180)) given=${NATS_BOX_POD:-} NATS_BOX_POD
  while :; do
    NATS_BOX_POD=$given
    if [ -z "$NATS_BOX_POD" ]; then
      NATS_BOX_POD=$(find_pod nats-box) || die "kubectl could not list the nats-box pod"
      [ -n "$NATS_BOX_POD" ] || die "no running nats-box pod in $NS"
    fi
    nats_box stream info ENVOY_NOTIFICATIONS --json >/dev/null 2>&1 && return 0
    ((EPOCHSECONDS < deadline)) ||
      die "JetStream did not report ENVOY_NOTIFICATIONS within 180 s; kubectl -n $NS logs deployment/listener says why"
    sleep 3
  done
}

check_stream_replicas() {
  local info n
  info=$(nats_box stream info ENVOY_NOTIFICATIONS --json) || die "nats stream info ENVOY_NOTIFICATIONS failed through nats-box"
  n=$(jq -r '.config.num_replicas // "none"' <<<"$info")
  [ "$n" = 3 ] || die "stream ENVOY_NOTIFICATIONS has config.num_replicas $n, not 3, so the step refuses to start (the listener starts first, with ENVOY_NATS_REPLICAS=3, to create it on three)"
}

each_kv_bucket() {
  local names b
  names=$(nats_box kv ls --names) || die "nats kv ls failed through nats-box"
  while read -r b; do
    [ -n "$b" ] || continue
    [[ $b =~ ^[A-Za-z0-9_-]+$ ]] || die "nats kv ls named '$b', which is not a bucket name"
    "$@" "$b"
  done <<<"$names"
}

kv_replicas() {
  local obj='{}'
  each_kv_bucket kv_replicas_add
  printf '%s\n' "$obj"
}

kv_replicas_add() {
  local n
  n=$(nats_box stream info "KV_$1" --json | jq -r '.config.num_replicas // "none"') || n=error
  obj=$(jq -c --arg b "$1" --arg n "$n" '. + {($b): ($n | tonumber? // .)}' <<<"$obj")
}

nats_purge() {
  local streams s
  streams=$(nats_box stream ls --names) || die "nats stream ls failed through nats-box"
  for s in ENVOY_NOTIFICATIONS ENVOY_TEST_FIXTURE; do
    if grep -qx "$s" <<<"$streams"; then
      nats_box stream rm "$s" -f >/dev/null || die "nats stream rm $s failed"
    fi
  done
  each_kv_bucket kv_delete
}

kv_delete() { nats_box kv del "$1" -f >/dev/null || die "nats kv del $1 failed"; }

nats_provision() {
  local log=$RUN_DIR/logs/nats-provision.log pf port="" deadline rc=0
  copy_is_ours "the copy's NATS" ||
    die "refusing to create the KV buckets of the copy's NATS in $NS: the lock does not give this run that NATS (above)"
  [ -x "$FIXTUREBUCKETS" ] || die "no fixturebuckets at $FIXTUREBUCKETS; cluster.sh up builds it"
  : >"$log"
  timeout 300 kubectl -n "$NS" port-forward svc/nats :4222 >"$log" 2>&1 &
  pf=$!
  deadline=$((EPOCHSECONDS + 60))
  while :; do
    port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9][0-9]*\) -> 4222$/\1/p' "$log")
    port=${port%%$'\n'*}
    [ -z "$port" ] || break
    if ! kill -0 "$pf" 2>/dev/null || ((EPOCHSECONDS >= deadline)); then
      kill "$pf" 2>/dev/null || true
      wait "$pf" 2>/dev/null || true
      die "kubectl port-forward of svc/nats in $NS forwarded no local port within 60 s: $(tr '\n' ' ' <"$log")"
    fi
    sleep 0.5
  done
  "$FIXTUREBUCKETS" -url "nats://127.0.0.1:$port" -replicas 3 >>"$log" 2>&1 || rc=$?
  kill "$pf" 2>/dev/null || true
  wait "$pf" 2>/dev/null || true
  ((rc == 0)) || die "fixturebuckets could not create the KV buckets of the copy's NATS on 3 replicas: $(tail -n 3 "$log" | tr '\n' ' ')"
  note "the copy's NATS holds the operator-managed buckets, on 3 replicas (fixturebuckets through a port-forward of svc/nats)"
}

dispatch_migrate() {
  local image=$1 job ended deadline
  job=$(kube_read get deployment dispatch -o json | jq -ce --arg run_label "$RUN_LABEL" --arg run "$RUN" --arg role_label "$ROLE_LABEL" \
    --arg image "$image" --arg script "$MIGRATE_SCRIPT" --argjson seconds "$MIGRATE_SECONDS" "$MIGRATE_JOB_JQ") ||
    die "kubectl gave no deployment dispatch of run $RUN to make the Job migrate from"
  copy_is_ours "the Job migrate" ||
    die "refusing to run the release step in $NS: the lock does not give this run the copy (above)"
  kube delete job -l "$RUN_LABEL=$RUN,$ROLE_LABEL=migrate" --ignore-not-found --cascade=foreground >/dev/null ||
    die "kubectl could not delete the run's earlier Job migrate"
  kube create -f - <<<"$job" >/dev/null || die "kubectl could not create the Job migrate"
  note "the Job migrate runs the release step of $image"
  deadline=$(($(now) + MIGRATE_SECONDS + 120))
  while :; do
    ended=$(kube_read get job migrate -o json | jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed"))
      | "\(.type) \(.reason // "no reason")"][0] // ""') || ended=""
    case $ended in
      Complete*) return 0 ;;
      Failed*)
        kube logs job/migrate -c envoy-dispatch --tail=40 >&2 || true
        die "the release step of $image failed (${ended#Failed }), so nothing starts that image; the end of its log is above"
        ;;
    esac
    (($(now) < deadline)) ||
      die "the Job migrate had not ended $((MIGRATE_SECONDS + 120)) s after its start (kubectl -n $NS describe job migrate says why)"
    sleep 3
  done
}

start_copy() {
  nats_provision
  scale_to listener 1
  wait_notification_stream
  dispatch_migrate "$(state .images.dispatch)"
  scale_to dispatch "$(dispatch_replicas)"
  wait_dispatch_healthy
  check_stream_replicas
}

stop_copy() {
  scale_to dispatch 0
  scale_to listener 0
}

loadgen_mints() {
  local help
  help=$("$1" oidc-mint -h 2>&1 || true)
  [[ $help == *"-sub <subject>=<file>"* ]] ||
    die "up: the loadgen up would run ($1) answers no 'oidc-mint -sub <subject>=<file>', which mints the copy's token issuer once the lock is taken; give a loadgen built from a tree that has loadgen oidc-mint"
}

mint_identity() {
  local token key
  token=$(umask 077 && mktemp "$RUN_DIR/tmp/account-token.XXXXXX") || die "up: making a file for Dispatch's minted token failed"
  if ! key=$(loadgen_local oidc-mint -issuer "$(state .oidc_issuer)" -audience "$ACCOUNT_TOKEN_AUDIENCE" \
    -lifetime "$ACCOUNT_TOKEN_LIFETIME" -sub "system:serviceaccount:$NS:default=$token") ||
    ! jq -e '[.kid, .x, .y] | all(type == "string")' <<<"$key" >/dev/null 2>&1; then
    rm -f -- "$token"
    die "up: loadgen oidc-mint failed, so the copy has no token issuer for its listener"
  fi
  # shellcheck disable=SC2016 # $key and $t are jq's variables
  state_set '.oidc_key = ($key | {kid, x, y}) | .secrets.account_token = $t' --argjson key "$key" --rawfile t "$token"
  rm -f -- "$token"
  valid b64url256 "$(state '.oidc_key.kid // empty')" && valid b64url256 "$(state '.oidc_key.x // empty')" &&
    valid b64url256 "$(state '.oidc_key.y // empty')" && valid jwt "$(state '.secrets.account_token // empty')" ||
    die "up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
  note "minted the copy's token issuer $(state .oidc_issuer) (key $(state .oidc_key.kid)) and Dispatch's token of it for system:serviceaccount:$NS:default, audience $ACCOUNT_TOKEN_AUDIENCE, living $ACCOUNT_TOKEN_LIFETIME"
}

# shellcheck disable=SC2016 # expanded by the pod's sh
IDENTITY_PROBE_SCRIPT='printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" |
  curl -sS --max-time 10 -H @- -H "Content-Type: application/json" \
    --data "{\"message\":\"identity probe\",\"role\":\"-identity-probe\"}" \
    -w "\n%{http_code}" "$ENVOY_URL/v1/messages/send"'

IDENTITY_CHECK_SECONDS=120
check_dispatch_identity() {
  local principal pod answer status body ran deadline=$(($(now) + IDENTITY_CHECK_SECONDS))
  principal=$(kube get deployment listener -o 'jsonpath={.spec.template.spec.containers[0].env[?(@.name=="ENVOY_DISPATCH_PRINCIPAL")].value}') ||
    die "reading the listener's ENVOY_DISPATCH_PRINCIPAL (kubectl get deployment listener) failed"
  [ -n "$principal" ] ||
    die "the listener names no ENVOY_DISPATCH_PRINCIPAL (kubectl -n $NS get deployment listener), so it takes a send's source dispatch from no one: it refuses every send Dispatch makes, and Dispatch sends no direct message through its send route (a message to a session no store of the listener knows still goes, as Dispatch publishes it itself). manifests/listener.yaml sets it to Dispatch's principal"
  pod=$(find_pod dispatch) && [ -n "$pod" ] || die "found no running Dispatch pod to check Dispatch's identity at the listener from"
  while :; do
    ran=1
    answer=$(kube exec "$pod" -c envoy-dispatch -- sh -c "$IDENTITY_PROBE_SCRIPT") || ran=0
    status=${answer##*$'\n'} body=${answer%$'\n'*}
    if ((ran == 0)); then
      (($(now) < deadline)) ||
        die "the check of Dispatch's identity at the listener did not run in $pod within $IDENTITY_CHECK_SECONDS s (kubectl's or curl's words above)"
      note "the check of Dispatch's identity at the listener did not run in $pod (kubectl's or curl's words above); trying again in 3 s"
    elif [ "$status" != 503 ] || (($(now) >= deadline)); then
      break
    fi
    sleep 3
  done
  if [ "$status" = 400 ] && jq -e '.expected == ["role"] and (.error | contains("-identity-probe"))' <<<"$body" >/dev/null 2>&1; then
    note "the listener takes a send's role mark from Dispatch's token: $principal, issued by $(state .oidc_issuer)"
  elif [ "$status" = 400 ] && jq -e '.expected == ["target_session"]' <<<"$body" >/dev/null 2>&1; then
    note "the listener admits Dispatch's token ($principal, issued by $(state .oidc_issuer)); its build reads no send's role mark, so the replay's role-routed sends reach their targets unmarked"
  else
    die "the listener does not take a send's role mark from Dispatch's token: a send marked with the role -identity-probe, which no claim can name, on the token Dispatch's ENVOY_ACCOUNT_TOKEN_FILE holds was answered $status $body. A 400 naming the role means the mark was taken from $principal, and one naming target_session a listener that admitted the token and reads no mark; a 401 is a token the listener did not verify against $(state .oidc_issuer), a 403 another principal, and a 503 for all of $IDENTITY_CHECK_SECONDS s a listener that cannot read its issuer or a listener build without the delivery lease still starting. The replay's role-routed issues need it; kubectl -n $NS logs deployment/listener says why"
  fi
}

elapsed_since() { awk -v a="$1" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.1f", b - a }'; }

reset_copy() {
  local template=${2:-dispatch_seed}
  if ! db_exists "$template"; then
    [ "$template" = "$REPLAY_TEMPLATE" ] && die "the copy's Postgres has no template database $template; cluster.sh replay-prepare first"
    die "the copy's Postgres has no template database $template; cluster.sh seed first"
  fi
  reset_from_template "$1" "$template"
}

reset_from_template() {
  local record=$1 template=$2 started t0 kv checksum=null lock_inherited
  lock_root "$RUN_DIR"
  lock_inherited=$LOCK_INHERITED
  started=$(utc_now) t0=$EPOCHREALTIME
  seed_template_check psql_at "$template" "$(commit_migration_versions "$REPO_DIR" "$(state .dispatch_commit)")"
  stop_copy
  psql_write postgres 'drop database if exists dispatch with (force)' >/dev/null || die "drop database dispatch failed"
  psql_write postgres "create database dispatch template $template" >/dev/null || die "create database dispatch from $template failed"
  if [ "$template" = "$REPLAY_TEMPLATE" ]; then
    checksum=$(replay_checksum dispatch) || die "loadgen replay-checksum of database dispatch failed"
  fi
  psql_write dispatch "$(<"$here/../commit-trigger.sql")" >/dev/null || die "could not install commit-trigger.sql on database dispatch"
  NATS_BOX_POD=$(find_pod nats-box 2>/dev/null || true)
  nats_purge
  start_copy
  kv=$(kv_replicas)
  NATS_BOX_POD=""
  jq -n --arg started "$started" --arg ended "$(utc_now)" --argjson seconds "$(elapsed_since "$t0")" --argjson kv "$kv" \
    --arg template "$template" --argjson checksum "$checksum" \
    '{started: $started, ended: $ended, seconds: $seconds, template: $template,
      stream: {name: "ENVOY_NOTIFICATIONS", num_replicas: 3}, kv_buckets: $kv}
      + (if $checksum == null then {} else {checksum: $checksum} end)' >"$record"
  note "reset done in $(jq -r .seconds "$record") s: database dispatch from $template, NATS purged, listener and Dispatch ready, ENVOY_NOTIFICATIONS on 3 replicas"
  if ! "$lock_inherited"; then
    exec 9>&-
    unset LOADTEST_LOCK_TOKEN
  fi
}


runner_exec() { copy_exec runner runner "the runner pod" "$@"; }

runner_put() {
  copy_is_ours "the runner pod" || die "refusing to copy $1 into the runner: the lock does not give this run that pod (above)"
  kube cp "$1" "runner:$2" -c runner >/dev/null || die "kubectl cp of $1 into the runner failed"
}

runner_has() {
  local got
  # shellcheck disable=SC2016 # expanded by the runner's sh
  got=$(kube_read exec runner -c runner -- sh -c 'test "$1" "$2" && sha256sum "$2"' sh "$3" "$2" 2>/dev/null) || return 1
  [ "${got%% *}" = "$(sha256_of "$1")" ]
}

put_executable() {
  if runner_has "$1" "$2" -x; then return 0; fi
  runner_put "$1" "$2"
  runner_exec chmod 755 "$2" || die "chmod of $2 in the runner failed"
}

put_loadgen() { put_executable "$LOADGEN" /work/loadgen; }

runner_start() {
  local input="" stdin=() creds="" on_exit="" dir="" name
  if [ "$1" = -c ]; then
    dir=$2
    shift 2
    [[ $dir =~ ^/work/secrets/[A-Za-z0-9._-]+$ ]] || die "runner_start -c: '$dir' is no directory endpoints gave"
    input=$(credentials) || die "reading the copy's credentials from $STATE failed"
    stdin=(-i) creds="$RUNNER_CREDENTIALS; trap - HUP INT TERM; " on_exit=$RUNNER_SECRETS_CLEANUP
  fi
  name=$1
  shift
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec "${stdin[@]}" sh -c 'name=$1; shift; secrets='"'$dir'"'; mkdir -p /work/logs; rm -f "/work/logs/$name.rc"; '"$creds"'
    ( '"$on_exit"'cd /work || exit 1; "$@" >"/work/logs/$name.log" 2>&1 & child=$!; echo "$child" >"/work/logs/$name.pid"; wait "$child"; echo "$?" >"/work/logs/$name.rc" ) </dev/null >/dev/null 2>&1 &' \
    sh "$name" "$@" <<<"$input" || die "$name was not started in the runner pod of $NS"
}

runner_stop() {
  local guard=0
  copy_is_ours "the runner job $1 in the runner pod" || guard=$?
  ((guard == 0)) || return "$guard"
  kube_for 300 exec runner -c runner -- \
    sh -c "pid=\$(cat \"/work/logs/\$1.pid\" 2>/dev/null); kill -${2:-TERM} \"\$pid\" 2>/dev/null; exit 0" sh "$1" >/dev/null ||
    return 3
}

runner_wait() {
  local name=$1 deadline log_dir=${3:-$RUN_DIR/logs} pid=${4:-} start=${5:-} rc guard NOW
  timer_now "wait $name start"
  deadline=$((NOW + $2))
  local signal=TERM due=$deadline sent=0
  while :; do
    if [ -n "$pid" ] && step_gone "$pid" "$start"; then
      note "job $name: the step that started this wait is gone; the wait ends, stopping no job"
      return 1
    fi
    if rc=$(kube_read exec runner -c runner -- cat "/work/logs/$name.rc" 2>/dev/null) && [[ $rc =~ ^[0-9]+$ ]]; then
      ((sent == 0)) || rc=timeout
      break
    fi
    timer_now "wait $name poll signal=${signal:-none} due=$due"
    if [ -n "$signal" ] && ((NOW >= due)); then
      guard=0
      runner_stop "$name" "$signal" || guard=$?
      case $guard in
      0)
        if [ "$signal" = TERM ]; then
          note "job $name: the wait is past its deadline, so the runner job was sent its SIGTERM; it keeps polling for the job's exit status"
          signal=KILL
        else
          note "job $name: no exit status within $RUNNER_STOP_GRACE_SECONDS s of the SIGTERM at its deadline, so the wait sent SIGKILL; it keeps polling for the job's exit status"
          signal=""
        fi
        sent=1
        timer_now "wait $name sent"
        due=$((NOW + RUNNER_STOP_GRACE_SECONDS))
        ;;
      1)
        note "job $name: the wait ends, sending no SIG$signal and giving no exit status"
        return 1
        ;;
      2) note "job $name: no read of the lock answered, so the wait sends no SIG$signal at this poll; it reads the lock again at the next one" ;;
      *)
        timer_now "wait $name unsent due=$due"
        ((NOW - due < RUNNER_STOP_GRACE_SECONDS)) || {
          note "job $name: no SIG$signal reached the runner job within $RUNNER_STOP_GRACE_SECONDS s of when it fell due, because kubectl could not exec into the runner pod; the wait ends and gives no exit status"
          return 1
        }
        note "job $name: kubectl could not send the runner job its SIG$signal; the wait tries again at its next poll"
        ;;
      esac
    elif [ -z "$signal" ] && ((NOW >= due)); then
      note "job $name: no exit status was read from the runner pod within $RUNNER_STOP_GRACE_SECONDS s of the SIGKILL; the wait ends and gives no exit status"
      return 1
    fi
    sleep 15
  done
  kube_read exec runner -c runner -- cat "/work/logs/$name.log" >"$log_dir/$name.log" 2>/dev/null || true
  printf '%s\n' "$rc"
}

commit_source() {
  command -v git >/dev/null || die "up: --$1 needs git on PATH"
  git -C "$REPO_DIR" cat-file -e "$2^{commit}" 2>/dev/null ||
    die "up: --$1 $2 is not a commit in this checkout's git store ($REPO_DIR); fetch it (jj git fetch) or name another"
  git -C "$REPO_DIR" cat-file -e "$2:$3" 2>/dev/null ||
    die "up: --$1 $2 has no $3, $4; name a commit that has it"
}

tree_has() { git -C "$REPO_DIR" cat-file -e "$1:$2" 2>/dev/null; }

prebuilt_valid() {
  local path=${!1:-}
  [ -z "$path" ] || { [ -f "$path" ] && [ -x "$path" ]; } ||
    die "$2: $1='$path' names no executable file; build the binary first, or unset $1 to build it here"
}

build_at_commit() {
  local commit=$1 pkg=$2 out=$3 source=${4:-} src rc=0 module_files path
  local archive_paths=(packages/envoy)
  module_files=$(git -C "$REPO_DIR" ls-tree --name-only "$commit" -- go.mod go.sum dispatch) || return 1
  while IFS= read -r path; do
    [ -z "$path" ] || archive_paths+=("$path")
  done <<<"$module_files"
  src=$(mktemp -d "${out%/*}/.build-src.XXXXXX") || return 1
  { git -C "$REPO_DIR" archive "$commit" "${archive_paths[@]}" | tar -C "$src" -xf - &&
    in_tree_go_module "$src" "$commit" &&
    { [ -z "$source" ] || stored_order_overlay "$src" "$commit" "$source"; } &&
    (cd -- "$src/packages/envoy" && CGO_ENABLED=0 GOWORK=off go build -buildvcs=false -o "$out" "$pkg"); } || rc=$?
  rm -rf -- "$src"
  return "$rc"
}

stored_order_entry() {
  local table
  table=$(git -C "$REPO_DIR" cat-file -p "$1:$STORED_ORDER_REGISTRY" 2>/dev/null) || return 1
  awk '/^\t\{(name: )?"stored-order", (run: )?func\(/ { n++; on = 1 } on { print } on && $0 == "\t}}," { on = 0; closed++ }
    END { exit !(n == 1 && closed == 1) }' <<<"$table"
}

stored_order_register() {
  local file=$1 entry=$2 commit=$3 n opener=$'^\t\\{(name: )?"stored-order", (run: )?func\\('
  if [ ! -f "$file" ]; then
    printf 'the overlay: dispatch commit %s has no %s, the subcommand table that registers stored-order\n' "$commit" "$STORED_ORDER_REGISTRY" >&2
    return 1
  fi
  n=$(grep -cxF -- "$STORED_ORDER_ANCHOR" "$file") || true
  if ((n != 1)); then
    printf "the overlay: dispatch commit %s's %s holds the registration's anchor \`%s\` on %s lines, not 1, so the overlay cannot register stored-order there\n" \
      "$commit" "$STORED_ORDER_REGISTRY" "$STORED_ORDER_ANCHOR" "$n" >&2
    return 1
  fi
  if grep -qE -- "$opener" "$file"; then
    printf "the overlay: dispatch commit %s's %s registers stored-order already\n" "$commit" "$STORED_ORDER_REGISTRY" >&2
    return 1
  fi
  ENTRY=$entry awk -v anchor="$STORED_ORDER_ANCHOR" '{ print } $0 == anchor { print ENVIRON["ENTRY"] }' "$file" >"$file.tmp" &&
    mv -- "$file.tmp" "$file" || return 1
  n=$(grep -cE -- "$opener" "$file") || true
  if ((n != 1)); then
    printf "the overlay: dispatch commit %s's %s registers stored-order on %s lines after the edit, not 1\n" "$commit" "$STORED_ORDER_REGISTRY" "$n" >&2
    return 1
  fi
}

stored_order_overlay() {
  local dir=$1 commit=$2 source=$3 entry envoy_prefix
  local target_go_dir=${1%/*}/.target-go
  if ! entry=$(stored_order_entry "$source"); then
    printf "the overlay: source commit %s's %s holds no single stored-order entry to register\n" "$source" "$STORED_ORDER_REGISTRY" >&2
    return 1
  fi
  if ! git -C "$REPO_DIR" archive "$source" "${STORED_ORDER_FILES[@]}" | tar -C "$dir" -xf -; then
    printf 'the overlay: git archive of %s from source commit %s failed\n' "${STORED_ORDER_FILES[*]}" "$source" >&2
    return 1
  fi
  # shellcheck source=scripts/e2e/lib/target-go.sh
  declare -F target_go_prefix >/dev/null || . "$ENVOY_DIR/../../scripts/e2e/lib/target-go.sh"
  envoy_prefix=$(target_go_prefix "$dir" packages/envoy) || return 1
  local -a sources=()
  target_go_pairs sources "$dir" "$dir" "${STORED_ORDER_FILES[@]}"
  target_go_rewrite github.com/sjawhar/envoy "$envoy_prefix" "${sources[@]}" || return 1
  target_go_rewrite github.com/cybermonklabs/legion/packages/envoy "$envoy_prefix" "${sources[@]}" || return 1
  stored_order_register "$dir/$STORED_ORDER_REGISTRY" "$entry" "$commit"
}

stored_order_args() {
  local commit=$1 source=$2 checker=$3 f
  git -C "$REPO_DIR" cat-file -e "$commit^{commit}" 2>/dev/null ||
    die "up: --dispatch-commit $commit is not a commit in this checkout's git store ($REPO_DIR), and the stored-order checker is built from its tree; fetch it (jj git fetch)"
  if [ -n "$checker" ]; then
    [ -z "$source" ] || die "up: --stored-order-source and --stored-order-checker-commit exclude each other: the source adds INFRA-707's files to the dispatch tree, the checker commit replaces that tree; give one"
    valid commit "$checker" || die "up: --stored-order-checker-commit '$checker' is not a full 40-hex commit sha"
    [ "$checker" != "$commit" ] || die "up: --stored-order-checker-commit $checker is --dispatch-commit itself; drop it: the checker is built from the dispatch commit by default"
    commit_source stored-order-checker-commit "$checker" "$STORED_ORDER_COMMAND" "so its envoy-dispatch has no stored-order command (INFRA-707)"
  elif tree_has "$commit" "$STORED_ORDER_COMMAND"; then
    [ -z "$source" ] || die "up: --stored-order-source $source is refused: --dispatch-commit $commit's tree has the stored-order command ($STORED_ORDER_COMMAND), so the checker is built from that tree alone"
  else
    [ -n "$source" ] || die "up: --dispatch-commit $commit's tree has no stored-order command ($STORED_ORDER_COMMAND); give --stored-order-source <commit>, whose INFRA-707 files (${STORED_ORDER_FILES[*]}) and stored-order registration are added to it, or, naming the renderer mismatch, --stored-order-checker-commit <commit> to build the checker wholly from another commit"
    valid commit "$source" || die "up: --stored-order-source '$source' is not a full 40-hex commit sha"
    for f in "${STORED_ORDER_FILES[@]}" "$STORED_ORDER_REGISTRY"; do
      commit_source stored-order-source "$source" "$f" "so it lacks INFRA-707's stored-order command"
    done
    stored_order_entry "$source" >/dev/null ||
      die "up: --stored-order-source $source's $STORED_ORDER_REGISTRY holds no single stored-order entry (a line starting {name: \"stored-order\", run: func( or {\"stored-order\", func( and the }}, that closes it); name a commit that registers the command"
  fi
}

stored_order_build() {
  local commit=$1 source=$2 checker=$3 from what err first files='[]' registry="" matches=true
  (umask 077 && mkdir -p -- "$CLUSTER_ROOT") || die "up: cannot create $CLUSTER_ROOT"
  CHECKER_TMP=$(mktemp -d "$CLUSTER_ROOT/.checker.XXXXXX") || die "up: cannot create a scratch directory in $CLUSTER_ROOT"
  err=$CHECKER_TMP/build.err
  if [ -n "$checker" ]; then
    from=$checker matches=false what="checker commit $checker, not dispatch commit $commit"
    note "WARNING: --stored-order-checker-commit $checker: the stored-order checker is built wholly from $checker, not from dispatch commit $commit, so its renderer may differ from Dispatch's and a mismatch it reports may be renderer skew; state.json records renderer_matches false"
  elif [ -n "$source" ]; then
    from=$commit what="dispatch commit $commit with INFRA-707's files of source commit $source (${STORED_ORDER_FILES[*]}, registered in $STORED_ORDER_REGISTRY)"
    files=$(printf '%s\n' "${STORED_ORDER_FILES[@]}" | jq -Rnc '[inputs]')
    registry=$STORED_ORDER_REGISTRY
  else
    from=$commit what="dispatch commit $commit"
  fi
  if [ -n "${LOADTEST_CLUSTER_CHECKER:-}" ]; then
    note "the stored-order checker: the prebuilt $LOADTEST_CLUSTER_CHECKER (LOADTEST_CLUSTER_CHECKER), named as envoy-dispatch (static) of $what; nothing is built here"
    install -m 755 -- "$LOADTEST_CLUSTER_CHECKER" "$CHECKER_TMP/envoy-dispatch" ||
      die "up: copying the prebuilt checker $LOADTEST_CLUSTER_CHECKER (LOADTEST_CLUSTER_CHECKER) failed"
  else
    note "building the stored-order checker, envoy-dispatch (static) of $what"
  fi
  if [ -z "${LOADTEST_CLUSTER_CHECKER:-}" ] && ! build_at_commit "$from" ./cmd/dispatch "$CHECKER_TMP/envoy-dispatch" "$source" 2>"$err"; then
    cat -- "$err" >&2
    first=$(grep -v -m1 -e '^#' -e '^[[:space:]]*$' "$err") || first="go build failed with no error line"
    die "up: the stored-order checker does not build (dispatch commit $commit, source commit ${source:-none}${checker:+, checker commit $checker}): $first"
  fi
  # shellcheck disable=SC2016 # $d, $b, $s, $f, $r, $m and $sha are jq's variables
  STORED_ORDER_STATE=$(jq -nc --arg d "$commit" --arg b "$from" --arg s "$source" --argjson f "$files" --arg r "$registry" \
    --argjson m "$matches" --arg sha "$(sha256_of "$CHECKER_TMP/envoy-dispatch")" --arg p "${LOADTEST_CLUSTER_CHECKER:-}" \
    '{dispatch_commit: $d, built_from: $b, overlay_source: (if $s == "" then null else $s end), overlay_files: $f,
      registration: (if $r == "" then null else $r end), renderer_matches: $m, sha256: $sha}
      + (if $p == "" then {} else {prebuilt: true} end)')
  note "the stored-order checker's sha256 is $(jq -r .sha256 <<<"$STORED_ORDER_STATE"), renderer_matches $matches"
}

checker_tmp_remove() {
  [ -z "$CHECKER_TMP" ] || rm -rf -- "$CHECKER_TMP"
  CHECKER_TMP=""
}


# shellcheck disable=SC2016 # expanded by the runner's sh
STORED_ORDER_SCRIPT='IFS= read -r DATABASE_URL; export DATABASE_URL; seconds=$1; since=$2; shift 2; exec timeout "$seconds" /work/envoy-dispatch stored-order --since "$since" "$@"'

stored_order_summary() {
  jq -Rn --argjson checker "$2" --argjson exit "${3:-null}" --arg since "$4" '
    ([inputs | capture("^stored-order: documents=(?<documents>[0-9]+) clean=(?<clean>[0-9]+) mismatched=(?<mismatched>[0-9]+) refused=(?<refused>[0-9]+) failed=(?<failed>[0-9]+)( unchecked=(?<unchecked>[0-9]+))?$")] | last) as $s
    | $checker + {exit: $exit, since: (if $since == "" then null else $since end)}
      + (if $s == null or $exit == 124 then {documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null}
        else $s | map_values(if . == null or . == "" then null else tonumber end) end)' <"$1"
}

stored_order_checker() {
  jq -c '.dispatch_commit as $running | .stored_order // empty
    | .renderer_matches = (.renderer_matches and .dispatch_commit == $running)' "$STATE"
}

# shellcheck disable=SC2016 # jq's program
STORED_ORDER_LABEL='def checker_label: if .overlay_source != null
    then "dispatch commit \(.built_from[0:12]) + INFRA-707 files of \(.overlay_source[0:12])"
  elif .built_from == .dispatch_commit then "dispatch commit \(.built_from[0:12])"
  else "checker commit \(.built_from[0:12]), not dispatch commit \(.dispatch_commit[0:12])" end
  + ", renderer_matches \(.renderer_matches)";'

stored_order_flagged() {
  local line id rest
  local re_line='^stored-order: ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) (.*)$'
  local re_doc='^base=[0-9]+ .* mismatches=([0-9]+)( refused=.*)?$'
  local re_version='^version number=([0-9]+) ' re_update='^(class|pending) update=[0-9]+ '
  local order=()
  local -A versions=()
  while IFS= read -r line; do
    [[ $line =~ $re_line ]] || continue
    id=${BASH_REMATCH[1]} rest=${BASH_REMATCH[2]}
    if [[ $rest =~ $re_doc ]]; then
      [[ ${BASH_REMATCH[1]} != 0 || -n ${BASH_REMATCH[2]} ]] || continue
    elif [[ $rest =~ $re_version ]]; then
      versions[$id]+=" ${BASH_REMATCH[1]}"
    elif ! [[ $rest =~ $re_update ]]; then
      continue
    fi
    [ -n "${versions[$id]+x}" ] || order+=("$id")
    versions[$id]+=""
  done <"$1"
  for id in "${order[@]}"; do printf '%s%s\n' "$id" "${versions[$id]}"; done
}

csv_rows() { awk '{ q += gsub(/"/, "") } q % 2 == 0 { n++ } END { print (n > 0 ? n - 1 : 0) }' "$1"; }

stored_order_psql() {
  local seconds=$1 out=$2 db=$3 sql rc=0 args=()
  shift 3
  args=(-c "set statement_timeout = '${seconds}s'")
  for sql in "$@"; do args+=(-c "$sql"); done
  kube_for "$seconds" exec postgres-0 -c postgres -- psql -X -q -U dispatch -d "$db" -v ON_ERROR_STOP=1 "${args[@]}" \
    </dev/null >"$out" 2>"$out.err" || rc=$?
  ((rc != 0)) || rm -f -- "$out.err"
  return "$rc"
}

stored_order_failure() {
  local why
  if (($2 == 124)); then
    why="timed out (exit 124)"
  else
    why="exit $2: $(head -n1 -- "$1.err" 2>/dev/null)"
  fi
  rm -f -- "$1" "$1.err"
  printf '%s\n' "$why"
}

stored_order_csv() {
  local name=$1.gz file=$out/$1 db=$2 sql=$3 rows left rc=0
  left=$((deadline - EPOCHSECONDS))
  if ((left <= 0)); then
    errors+=("$name: not exported: the export's $STORED_ORDER_EVIDENCE_SECONDS s ran out")
    return 0
  fi
  stored_order_psql "$left" "$file" "$db" "\\copy ($sql) to stdout with csv header" || rc=$?
  if ((rc != 0)); then
    errors+=("$name: $(stored_order_failure "$file" "$rc")")
  elif rows=$(csv_rows "$file") && gzip -f -- "$file"; then
    files=$(jq -c --arg f "$name" --argjson n "$rows" '. + {($f): $n}' <<<"$files")
  else
    errors+=("$name: counting or compressing its rows failed")
    rm -f -- "$file" "$file.gz"
  fi
}

stored_order_probe() {
  local label=$1 subject=$2 db=$3 sql=$4 file=$5 left=$6 answer rc=0
  probe_answer=''
  stored_order_psql "$left" "$file" "$db" "\\pset tuples_only on" "\\pset format unaligned" "$sql" || rc=$?
  if ((rc != 0)); then
    errors+=("$label: not exported: reading whether $subject exists failed: $(stored_order_failure "$file" "$rc")")
    return 1
  fi
  answer=$(<"$file")
  rm -f -- "$file"
  case $answer in
    true|false) probe_answer=$answer ;;
    *)
      answer=${answer//$'\n'/ }
      errors+=("$label: not exported: reading whether $subject exists answered '$answer', not true or false")
      return 1
      ;;
  esac
}

stored_order_forms() {
  local name=$1.gz file=$out/.$1.presence db=$2 left probe_answer
  left=$((deadline - EPOCHSECONDS))
  if ((left <= 0)); then
    errors+=("$name: not exported: the export's $STORED_ORDER_EVIDENCE_SECONDS s ran out")
    return 0
  fi
  stored_order_probe "$name" artifact_version_forms "$db" \
    "select (to_regclass('public.artifact_version_forms') is not null)::text" "$file" "$left" || return 0
  if [ "$probe_answer" = true ]; then
    stored_order_csv "$1" "$db" \
      "select f.* from artifact_version_forms f join artifact_versions v on v.id = f.version_id where v.artifact_id = '$id' order by v.number"
  fi
}

stored_order_export() {
  local id=$1 out=$2 deadline=$3 since=$4 template=$5 spec table key order file left rc n probe_answer what files='{}' errors=() written=()
  local text=markdown
  shift 5
  mkdir -p -- "$out" || return 1
  for spec in "${STORED_ORDER_TABLES[@]}"; do
    IFS=: read -r table key order <<<"$spec"
    stored_order_csv "$table.csv" dispatch "select * from $table where $key = '$id'${order:+ order by $order}"
  done
  stored_order_forms artifact_version_forms.csv dispatch
  stored_order_csv issue-events-in-window.csv dispatch \
    "select e.* from events e where (e.artifact_id = '$id' or e.issue_key = (select issue_key from artifacts where id = '$id')) and e.created_at >= '$since' order by e.seq"
  left=$((deadline - EPOCHSECONDS))
  if (($# > 0 && left > 0)); then
    file=$out/.text-accessor
    what="version $1"
    (($# == 1)) || what="versions $*"
    if ! stored_order_probe "$what" artifact_version_text dispatch \
      "select (to_regprocedure('public.artifact_version_text(uuid, integer)') is not null)::text" "$file" "$left"; then
      set --
    elif [ "$probe_answer" = true ]; then
      text="artifact_version_text(artifact_id, number)"
    fi
  fi
  for n in "$@"; do
    file=$out/.version-$n.base64
    left=$((deadline - EPOCHSECONDS))
    if ((left <= 0)); then
      errors+=("version $n: not exported: the export's $STORED_ORDER_EVIDENCE_SECONDS s ran out")
      continue
    fi
    rc=0
    stored_order_psql "$left" "$file" dispatch "\\pset tuples_only on" "\\pset format unaligned" \
      "select t from (select encode(convert_to($text, 'UTF8'), 'base64') as t from artifact_versions where artifact_id = '$id' and number = $n offset 0) s where t is not null" || rc=$?
    if ((rc != 0)); then
      errors+=("version $n: $(stored_order_failure "$file" "$rc")")
    elif [ -s "$file" ]; then
      if base64 -d <"$file" >"$out/version-$n.md"; then
        written+=("$n")
      else
        errors+=("version $n: its text did not decode from base64")
        rm -f -- "$out/version-$n.md"
      fi
    fi
    rm -f -- "$file"
  done
  for spec in "${STORED_ORDER_START_TABLES[@]}"; do
    IFS=: read -r table key order <<<"$spec"
    if [ -z "$template" ]; then
      errors+=("start-$table.csv.gz: not exported: the step's reset.json names no template database")
      continue
    fi
    stored_order_csv "start-$table.csv" "$template" "select * from $table where $key = '$id'${order:+ order by $order}"
  done
  if [ -n "$template" ]; then
    stored_order_forms start-artifact_version_forms.csv "$template"
  fi
  jq -nc --arg a "$id" --argjson f "$files" \
    --argjson e "$(printf '%s\n' "${errors[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')" \
    '{artifact: $a, files: $f, versions: ($ARGS.positional | map(tonumber))} + (if $e == [] then {} else {error: $e} end)' \
    --args "${written[@]}"
}

stored_order_evidence() {
  local name=$1 txt=$2 out=$3/stored-order-evidence since=$4 template deadline entry why entries=() flagged=() words=() line
  rm -rf -- "$out"
  mapfile -t flagged < <(stored_order_flagged "$txt")
  if ((${#flagged[@]} == 0)); then
    echo '[]'
    return 0
  fi
  template=$(jq -r '.template // empty' "$3/reset.json" 2>/dev/null || true)
  case $template in
    dispatch_seed | "$REPLAY_TEMPLATE") ;;
    *) template="" ;;
  esac
  deadline=$((EPOCHSECONDS + STORED_ORDER_EVIDENCE_SECONDS))
  for line in "${flagged[@]}"; do
    read -ra words <<<"$line"
    entry=$(stored_order_export "${words[0]}" "$out/${words[0]}" "$deadline" "$since" "$template" "${words[@]:1}") ||
      entry=$(jq -nc --arg a "${words[0]}" '{artifact: $a, files: {}, versions: [], error: ["the export did not complete"]}')
    entries+=("$entry")
    why=$(jq -r '(.error // []) | join("; ")' <<<"$entry")
    [ -z "$why" ] || note "step $name: the stored-order evidence of ${words[0]} is incomplete: $why"
  done
  note "step $name: the stored-order evidence of ${#flagged[@]} mismatched or refused documents is in $out (kept on this pod, not uploaded)"
  printf '%s\n' "${entries[@]}" | jq -sc .
}

stored_order_run() {
  local seconds=$1 since=$2 txt=$3 rc=0
  shift 3
  printf '%s\n' "$(pg_url)" | kube_for $((seconds + 60)) exec -i runner -c runner -- \
    sh -c "$STORED_ORDER_SCRIPT" sh "$seconds" "$since" "$@" >"$txt" 2>&1 || rc=$?
  ((rc != 124)) || printf 'stored-order: timed out after %s s (exit 124)\n' "$seconds" >>"$txt"
  printf '%s\n' "$rc"
}

stored_order_note() {
  note "$(jq -r --arg name "$1" --arg what "$2" --arg txt "$4" --arg why "$5" "$STORED_ORDER_LABEL"' def n: if . == null then "null" else tostring end;
    "step \($name): \($what) (envoy-dispatch of \(checker_label)) since \(.since | n): "
    + if .exit == null then "not run: \($why)"
      else "exit \(.exit)\(if .exit == 124 then " (timed out)" else "" end), documents=\(.documents | n) clean=\(.clean | n) mismatched=\(.mismatched | n) refused=\(.refused | n) failed=\(.failed | n) unchecked=\(.unchecked | n)"
        + (if .exit == 0 then "" else "; a correctness finding, not a step failure: \($txt)" end) end' "$3")"
}

stored_order_check() {
  local name=$1 dir=$2 checker since deadline left id evidence rc=0 why="" typed=() txt=$2/stored-order.txt
  checker=$(stored_order_checker)
  if [ -z "$checker" ]; then
    note "step $name: the stored-order check is not run: $STATE records no stored-order checker"
    return 0
  fi
  since=$(jq -r '.window_start // empty' "$dir/meta.json" 2>/dev/null || true)
  if valid rfc3339 "$since"; then
    put_executable "$STORED_ORDER_BIN" /work/envoy-dispatch
    left=$STORED_ORDER_SECONDS
    if [ -n "$TYPING" ] && ((${#TYPING_LIST[@]})); then
      deadline=$((EPOCHSECONDS + STORED_ORDER_SECONDS))
      for id in "${TYPING_LIST[@]}"; do typed+=(--artifact "$id"); done
      rc=$(stored_order_run "$STORED_ORDER_SECONDS" "$since" "$dir/stored-order-typed.txt" "${typed[@]}")
      stored_order_summary "$dir/stored-order-typed.txt" "$checker" "$rc" "$since" >"$dir/stored-order-typed.json"
      stored_order_note "$name" "stored-order over the ${#TYPING_LIST[@]} typed documents" \
        "$dir/stored-order-typed.json" "$name/stored-order-typed.txt" ""
      rc=0
      left=$((deadline - EPOCHSECONDS))
    fi
    if ((left > 0)); then
      rc=$(stored_order_run "$left" "$since" "$txt")
    else
      why="the typed documents' check used the whole bound of $STORED_ORDER_SECONDS s"
      printf 'stored-order: not run: %s\n' "$why" >"$txt"
      rc=null
    fi
  else
    why="meta.json holds no window_start"
    printf 'stored-order: not run: %s/meta.json holds no RFC 3339 window_start\n' "$name" >"$txt"
    since="" rc=null
  fi
  typing_stop "$name" "$dir"
  stored_order_summary "$txt" "$checker" "$rc" "$since" >"$dir/stored-order.json"
  stored_order_note "$name" stored-order "$dir/stored-order.json" "$name/stored-order.txt" "$why"
  evidence=$(stored_order_evidence "$name" "$txt" "$dir" "$since") || {
    note "step $name: the stored-order evidence export did not complete"
    evidence='[]'
  }
  jq --argjson evidence "$evidence" '. + {evidence: $evidence}' "$dir/stored-order.json" >"$dir/stored-order.json.tmp"
  mv -- "$dir/stored-order.json.tmp" "$dir/stored-order.json"
}

stored_order_table() {
  local bt d typing typed out=$RUN_DIR/STORED-ORDER.md
  bt=$(state '.browsertype.commit // empty')
  {
    printf '# Stored order\n\n'
    jq -r '.stored_order | if . == null then "No step ran INFRA-707'\''s oracle `envoy-dispatch stored-order`: state.json records no stored-order checker."
      else "INFRA-707'\''s oracle `envoy-dispatch stored-order` ran on each step after its window, while Dispatch still ran, with `--since` the window start. Exit 1 (a mismatch, a refused document, a failed read, or a document the checker compared no update and no version of) is a correctness finding, not a failed step; `<step>/stored-order.txt` holds its lines. Unchecked counts those documents; it is `null` for a checker older than INFRA-707'\''s eb0fe0be, whose summary line has no such count.\n\n"
        + "The checker was built for dispatch commit \(.dispatch_commit) "
        + (if .overlay_source != null then "from that commit'\''s tree with INFRA-707'\''s files of source commit \(.overlay_source) added (\(.overlay_files | map("`\(.)`") | join(", ")); its stored-order entry registered in `\(.registration)`)"
          elif .built_from == .dispatch_commit then "from that commit'\''s own tree (no overlay)"
          else "wholly from checker commit \(.built_from) (`--stored-order-checker-commit`), whose renderer may differ from Dispatch'\''s: a mismatch may be renderer skew" end)
        + ". renderer_matches: \(.renderer_matches). Binary sha256 \(.sha256)." end' "$STATE" || return 1
    printf '\n'
    if [ -n "$bt" ]; then
      printf "Typing: the keystroke updates that INFRA-707's \`browsertype\`, built from commit %s, sent into the step's documents from its warm-up until the check ended (\`<step>/browsertype.json\`); \`none\` for a step run without \`--typing\`.\n\n" "$bt"
    else
      printf "Typing: \`none\` for every step: up was given no \`--browsertype-commit\`.\n\n"
    fi
    printf "Typed: the counts of the call that runs first over the step's typed documents alone (\`stored-order --since <window start> --artifact <id>\`, \`<step>/stored-order-typed.json\`), so their result stands even when the run over every document then times out; \`none\` for a step that typed into no document.\n\n"
    printf '| Step | Since | Exit | Documents | Clean | Mismatched | Refused | Failed | Unchecked | Typed documents | Typed clean | Typed mismatched | Typed refused | Typed failed | Typed unchecked | Renderer matches | Typing |\n'
    printf '| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n'
    for d in "$@"; do
      typing=none typed='none | none | none | none | none | none'
      if [ -f "$d/browsertype.json" ]; then
        typing=$(jq -r '.sent | if . == null then "null" else tostring end' "$d/browsertype.json") || return 1
      fi
      if [ -f "$d/stored-order-typed.json" ]; then
        typed=$(jq -r 'def n: if . == null then "null" else tostring end;
          "\(.documents | n) | \(.clean | n) | \(.mismatched | n) | \(.refused | n) | \(.failed | n) | \(.unchecked | n)"' "$d/stored-order-typed.json") || return 1
      fi
      if [ -f "$d/stored-order.json" ]; then
        jq -r --arg step "${d##*/}" --arg typed "$typed" --arg typing "$typing" 'def n: if . == null then "null" else tostring end;
          "| \($step) | \(.since | n) | \(if .exit == null then "not run" else .exit | tostring end) | \(.documents | n) | \(.clean | n) | \(.mismatched | n) | \(.refused | n) | \(.failed | n) | \(.unchecked | n) | \($typed) | \(.renderer_matches | n) | \($typing) |"' \
          "$d/stored-order.json" || return 1
      else
        printf '| %s |  | not run |  |  |  |  |  |  | %s |  | %s |\n' "${d##*/}" "$typed" "$typing"
      fi
    done
  } >"$out.tmp" || return 1
  mv -- "$out.tmp" "$out"
}


typing_parse() {
  local f
  TYPING="" TYPING_PLANNED=null
  if [ -z "${OPT[typing]:-}" ]; then
    for f in typing-peers typing-rate typing-docs; do
      [ -z "${OPT[$f]+set}" ] || die "$CMD: --$f needs --typing"
    done
    return 0
  fi
  TYPING_PEERS=${OPT[typing-peers]:-2} TYPING_RATE=${OPT[typing-rate]:-5} TYPING_DOCS=${OPT[typing-docs]:-20}
  [[ $TYPING_PEERS =~ ^[1-9][0-9]{0,2}$ ]] || die "$CMD: --typing-peers '$TYPING_PEERS' is not a whole number from 1 to 999"
  positive_rate "$TYPING_RATE" ||
    die "$CMD: --typing-rate '$TYPING_RATE' is not a number of keystroke updates per second above 0 (for example 5 or 2.5)"
  [[ $TYPING_DOCS =~ ^[1-9][0-9]{0,3}$ ]] || die "$CMD: --typing-docs '$TYPING_DOCS' is not a whole number from 1 to 9999"
  [ -n "$(state '.browsertype.commit // empty')" ] ||
    die "$CMD: --typing needs INFRA-707's browsertype, and up was given no --browsertype-commit; bring the copy up with --browsertype-commit <sha>"
  TYPING=1
}

TYPING_MIN_VERSIONS=10

typing_plan_step() {
  local name=$1 k=$4 plan count
  plan=$(loadgen_local plan-docs -json -seed "$2" -sessions "$3" -top "$k" -events "$5" -warmup "$6" -duration "$7" -rng-seed "$8" "${@:9}") ||
    die "step $name: loadgen plan-docs failed; it names the documents browser typing types into"
  mapfile -t TYPING_LIST < <(jq -r '.[].artifact | strings' <<<"$plan")
  TYPING_PLANNED=$(jq -c 'map({key: .artifact, value: .versions}) | from_entries' <<<"$plan") ||
    die "step $name: reading loadgen plan-docs' planned versions failed"
  count=$(jq -r --argjson k "$k" 'if length < $k then 0 else .[$k - 1].versions end' <<<"$plan")
  ((count >= TYPING_MIN_VERSIONS)) ||
    note "WARNING: step $name: typed document number $k has $count planned versions, under the $TYPING_MIN_VERSIONS versions INFRA-707's acceptance 2 needs of every typed document (loadgen plan-docs named ${#TYPING_LIST[@]} documents of --typing-docs $k); the step runs on"
}

# shellcheck disable=SC2016 # jq's variables
TYPING_REPLAY_JQ='def secs: capture("^(?<d>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?<f>\\.[0-9]+)?(?<z>Z|[+-][0-9]{2}:[0-9]{2})$") as $c
    | ($c.d + "Z" | fromdateiso8601) + ("0" + ($c.f // "") | tonumber)
      - (if $c.z == "Z" then 0 else ($c.z[0:1] | if . == "-" then -1 else 1 end) * (($c.z[1:3] | tonumber) * 3600 + ($c.z[4:6] | tonumber) * 60) end);
  ($state[0].at | secs) as $at
  | ([$state[0].issues[]? | .artifacts[]? | select(.kind == "doc") | {key: .id, value: true}] | from_entries) as $docs
  | ([$ids | split("\n")[] | select(. != "") | split("|") | select(length == 2) | {key: .[0], value: .[1]}] | from_entries) as $local
  | [inputs | select(.type == "artifact.version" and .actor.kind != "user")
      | select((.created_at | secs) - $at | . >= $from and . < $to)
      | .payload | select((.version.named == true and .diff == null) | not) | .artifact_id
      | select(type == "string" and $docs[.] == true and $local[.] != null)]
  | group_by(.) | map({id: .[0], n: length}) | sort_by(-.n, .id) | .[:$k][] | $local[.id]'

typing_docs_replay() {
  jq -nr --slurpfile state "$1/state.json" --rawfile ids "$5" --argjson from "$2" --argjson to "$3" --argjson k "$4" \
    "$TYPING_REPLAY_JQ" "$1/window.jsonl"
}

typing_replay_ids() {
  psql_at dispatch "select logged_id, local_id from public.loadtest_replay_ids where kind = 'artifact' order by logged_id" >"$1"
}

typing_chosen() {
  ((${#TYPING_LIST[@]})) || die "step $1: --typing found no document to type into"
  note "step $1: browser typing into ${#TYPING_LIST[@]} documents (of --typing-docs $TYPING_DOCS): ${TYPING_LIST[*]}"
}

typing_start() {
  local name=$1 dir=$2 seconds=$3 docs
  [ -n "$TYPING" ] || return 0
  put_executable "$BROWSERTYPE_BIN" /work/browsertype
  docs=$RUN_DIR/tmp/typing-$name.docs
  printf '%s\n' "${TYPING_LIST[@]}" >"$docs"
  runner_put "$docs" "$TYPING_DIR/$name.docs"
  rm -f -- "$docs"
  runner_start "typing-$name" /work/browsertype -url "http://dispatch.$NS.svc:8766" \
    -identity-header "$TYPING_IDENTITY_HEADER" -person "$TYPING_PERSON" \
    -artifacts-file "$TYPING_DIR/$name.docs" -peers "$TYPING_PEERS" -rate "$TYPING_RATE" \
    -duration "$((seconds + STORED_ORDER_SECONDS + 600))s" -seed 1 -protect "$TYPING_PROTECT"
  note "step $name: browsertype (commit $(state '.browsertype.commit[0:12]')) started: $TYPING_PEERS peers on each of ${#TYPING_LIST[@]} documents at $TYPING_RATE keystroke updates/s, until the stored-order check ends"
  TYPING_STEP=("$name" "$dir")
}

typing_stop_at_exit() {
  ((${#TYPING_STEP[@]} == 2)) || return 0
  typing_stop "${TYPING_STEP[@]}" || true
}

typing_summary() {
  jq -Rn --arg commit "$(state '.browsertype.commit')" --argjson exit "$2" --argjson peers "$TYPING_PEERS" \
    --argjson rate "$TYPING_RATE" --argjson planned "$TYPING_PLANNED" '
    [inputs | capture("^artifact=[^ ]+ peer=[0-9]+ sent=(?<sent>[0-9]+) skipped=(?<skipped>[0-9]+) errors=(?<errors>[0-9]+) ") | map_values(tonumber)] as $l
    | {commit: $commit, docs: $ARGS.positional, planned_versions: $planned, peers: $peers, rate: $rate, exit: $exit}
      + (if $l == [] then {sent: null, skipped: null, errors: null}
        else {sent: ($l | map(.sent) | add), skipped: ($l | map(.skipped) | add), errors: ($l | map(.errors) | add)} end)' \
    --args "${TYPING_LIST[@]}" <"$1"
}

typing_stop() {
  local name=$1 dir=$2 job=typing-$1 rc
  { [ -n "$TYPING" ] && [ ! -f "$dir/browsertype.json" ]; } || return 0
  runner_stop "$job" || {
    note "step $name: the browser typing job $job was not stopped (above), so this run waits for none and writes no browsertype.json of it"
    return 0
  }
  rc=$(runner_wait "$job" 120 "$dir") || rc=timeout
  if [ -f "$dir/$job.log" ]; then mv -f -- "$dir/$job.log" "$dir/browsertype.txt"; else : >"$dir/browsertype.txt"; fi
  runner_exec rm -f "$TYPING_DIR/$name.docs" >/dev/null ||
    note "step $name: removing the step's typing document list from the runner failed"
  [[ $rc =~ ^[0-9]+$ ]] || rc=null
  if ! typing_summary "$dir/browsertype.txt" "$rc" >"$dir/browsertype.json.tmp"; then
    rm -f -- "$dir/browsertype.json.tmp"
    note "step $name: summing browsertype's output failed; no browsertype.json"
    return 0
  fi
  mv -- "$dir/browsertype.json.tmp" "$dir/browsertype.json"
  note "$(jq -r --arg name "$name" 'def n: if . == null then "null" else tostring end;
    "step \($name): browsertype \(if .exit == null then "gave no exit status within 120 s of SIGTERM" else "exit \(.exit)" end): sent=\(.sent | n) skipped=\(.skipped | n) errors=\(.errors | n)"
    + (if .exit == 0 and .errors == 0 then "" else "; a peer error is reported, not a step failure: \($name)/browsertype.txt" end)' "$dir/browsertype.json")"
}


# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_START='secrets=$1; shift; mkdir -p /work/logs /work/out && rm -f /work/logs/drive.rc || exit 1; (umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && IFS= read -r v && printf "%s\n" "$v" >"$secrets/dispatch-token" && { ! IFS= read -r v || printf "%s\n" "$v" >"$secrets/database-url"; }) || { rm -rf -- "$secrets"; exit 1; }; trap - HUP INT TERM; ( '"$RUNNER_SECRETS_CLEANUP"'cd /work || exit 1; "$@" >/work/logs/drive.log 2>&1 & child=$!; echo "$child" >/work/logs/drive.pid; wait "$child"; echo "$?" >/work/logs/drive.rc ) </dev/null >/dev/null 2>&1 &'

# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_STATE_SCRIPT='if [ -f /work/logs/drive.rc ]; then echo "ended $(cat /work/logs/drive.rc)"; elif grep -q "^open-docs: holding " /work/logs/drive.log 2>/dev/null; then echo holding; else echo starting; fi'

# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_TERM_SCRIPT='pid=$(cat /work/logs/drive.pid 2>/dev/null) && kill -TERM "$pid" 2>/dev/null; exit 0'

drive_rows() {
  [ -n "$DRIVE_ROWS" ] || DRIVE_ROWS=$(jq '.rows | length' "$DRIVE_MIX")
}

gcp_project() {
  local project
  project=$(curl -s --max-time 10 -H 'Metadata-Flavor: Google' "$GCP_PROJECT_URL") || return 1
  valid gcp_project "$project" || return 1
  printf '%s\n' "$project"
}

die_no_gcp_project() {
  die "$1: open-docs-series reads the copy's access lines in this pod's GCP project, which no read from the metadata server ($GCP_PROJECT_URL) gave; run cluster.sh from a pod of the cluster"
}

drive_exec() { copy_exec "$DRIVE_POD" drive "the drive's pod $DRIVE_POD" "$@"; }

drive_put() {
  copy_is_ours "the drive's pod $DRIVE_POD" || {
    note "refusing to copy $1 into the drive's pod $DRIVE_POD: the lock does not give this run the copy (above)"
    return 1
  }
  kube cp "$1" "$DRIVE_POD:$2" -c drive >/dev/null || {
    note "kubectl cp of $1 into the drive's pod $DRIVE_POD failed"
    return 1
  }
}

drive_pod_wait() {
  local deadline=$(($(now) + DRIVE_POD_SECONDS)) pod
  while :; do
    pod=$(find_pod drive 2>/dev/null) || pod=""
    if [ -n "$pod" ]; then
      valid pod "$pod" || {
        note "the drive's Job runs a pod whose name '$pod' is not a pod name"
        return 1
      }
      DRIVE_POD=$pod
      return 0
    fi
    (($(now) < deadline)) || {
      note "the drive's Job $DRIVE_JOB ran no pod within $DRIVE_POD_SECONDS s (kubectl -n $NS describe job $DRIVE_JOB says why)"
      return 1
    }
    sleep 3
  done
}

drive_sample_start() {
  local out=$DRIVE_DIR/drive-cgroup.jsonl shell_pid=$BASHPID shell_start
  shell_start=$(proc_start "$shell_pid")
  sample_role_loop drive "$out" "$shell_pid" "$shell_start" &
  DRIVE_SAMPLER=$!
}

drive_sample_stop() {
  background_stop "$DRIVE_SAMPLER"
  DRIVE_SAMPLER=""
}

background_stop() {
  local pid=$1 kids=()
  [ -n "$pid" ] || return 0
  read -ra kids 2>/dev/null <"/proc/$pid/task/$pid/children" || true
  kill -TERM -- "$pid" "${kids[@]}" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

drive_create() {
  local dir=$1 seconds=$2 values=() input job ends_at
  input=$(manifest_values) || return 1
  mapfile -t values <<<"$input"
  job=$(render_manifest "$MANIFESTS/drive.yaml" "${values[@]}" "DRIVE_DEADLINE=$seconds") || return 1
  copy_is_ours "the drive's Job $DRIVE_JOB" || {
    note "refusing to create the drive's Job $DRIVE_JOB: the lock does not give this run the copy (above)"
    return 1
  }
  ends_at=$(($(now) + seconds))
  kube create -f - <<<"$job" >/dev/null || {
    note "kubectl create of the drive's Job $DRIVE_JOB (manifests/drive.yaml) failed; if a killed command left a drive Job behind, remove it with: kubectl -n $NS delete job -l $RUN_LABEL=$RUN,$ROLE_LABEL=drive"
    return 1
  }
  DRIVE_DIR=$dir DRIVE_ENDS_AT=$ends_at
  drive_pod_wait || return 1
  note "the drive's Job $DRIVE_JOB runs pod $DRIVE_POD, until its deadline of $seconds s"
  drive_sample_start
}

drive_start() {
  local name=$1 multiple=$2 project=$3 warmup=$4 duration=$5 rate=$6 token secrets url=http://dispatch.$NS.svc:8766 extra=() input
  drive_put "$LOADGEN" /work/loadgen || return 1
  drive_exec chmod 755 /work/loadgen || {
    note "chmod of /work/loadgen in the drive's pod failed"
    return 1
  }
  drive_put "$DRIVE_MIX" "$DRIVE_MIX_POD" || return 1
  secrets=$RUNNER_SECRETS/drive.$(random_hex 8)
  token=$(state .secrets.dispatch_token) || token=""
  valid hex "$token" || {
    note "$STATE holds no Dispatch agent token of the copy's shape"
    return 1
  }
  input=$token
  if [ -n "$DRIVE_MARKERS" ]; then
    url=http://dispatch-pods.$NS.svc:8766 extra=(-markers -pg-file "$secrets/database-url") input+=$'\n'$(pg_url)
  fi
  drive_exec -i sh -c "$DRIVE_START" sh "$secrets" /work/loadgen open-docs -url "$url" \
    -multiple "$multiple" -mix "$DRIVE_MIX_POD" -project "$project" -token-file "$secrets/dispatch-token" \
    -warmup "$warmup" -duration "$duration" -updates-per-minute "$rate" "${extra[@]}" -out /work/out <<<"$input" || {
    note "open-docs $name: the drive was not started in its pod $DRIVE_POD"
    return 1
  }
  drive_rows
  note "open-docs $name: loadgen open-docs started in $DRIVE_POD: $multiple × the $DRIVE_ROWS documents of ${DRIVE_MIX##*/} in project $project, warm-up $warmup, measured $duration, $rate updates a minute on each socket"
}

drive_state() {
  local got pod
  got=$(kube_read exec "$DRIVE_POD" -c drive -- sh -c "$DRIVE_STATE_SCRIPT" 2>/dev/null) || got=""
  if [ -z "$got" ] && pod=$(find_pod drive "$DRIVE_POD" 2>/dev/null) && [ -z "$pod" ]; then
    echo gone
    return 0
  fi
  printf '%s' "$got"
}

drive_wait_measured() {
  local name=$1 deadline=$(($(now) + $2)) log from="" to="" begins ends
  while :; do
    log=$(kube_read exec "$DRIVE_POD" -c drive -- cat /work/logs/drive.log) || return 1
    read -r from to < <(sed -n 's/^open-docs: measured from=\([^ ]*\) to=\([^ ]*\)$/\1 \2/p' <<<"$log") || true
    if [ -n "$from" ] && [ -n "$to" ]; then
      begins=$(date -u -d "$from" +%s) && ends=$(date -u -d "$to" +%s) || return 1
      if (($(now) >= begins + 1)); then
        (($(now) < ends)) || {
          note "open-docs $name: the measured window ended before the measurement started"
          return 1
        }
        return 0
      fi
    fi
    (($(now) < deadline)) || {
      note "open-docs $name: the drive gave no active measured window within $2 s"
      return 1
    }
    case $(drive_state) in "ended "* | gone) return 1 ;; esac
    sleep 1
  done
}

drive_owner_snapshot() {
  [ -n "$DRIVE_HANDOVER" ] || return 0
  local rows
  if rows=$(psql_at dispatch "select coalesce(json_agg(s), '[]') from (
    select artifact_id::text as doc, to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') as at,
      owner::text as owner, owner_fence as fence from doc_room_state where owner is not null and owner_fence > 0) s") &&
    jq -c '.[]' <<<"$rows" >>"$DRIVE_DIR/owners.jsonl"; then
    return 0
  fi
  note "could not read document owners for the marker run. See $DRIVE_DIR/owners.jsonl."
  utc_now >>"$DRIVE_DIR/owners-failed"
}

drive_handover() {
  local dir=$1 files=() file unread=0
  for file in "$RUN_DIR"/rolls/*.tsv.json; do
    [ ! -f "$file" ] || [ ! "$file" -nt "$dir/containers-before.tsv" ] || files+=("$file")
  done
  [ ! -f "$dir/owners-failed" ] || unread=$(wc -l <"$dir/owners-failed")
  # shellcheck disable=SC2016 # jq's variables
  cat -- /dev/null "${files[@]}" | jq -n --slurpfile owners "$dir/owners.jsonl" --rawfile after "$dir/containers-after.tsv" --argjson unread "$unread" '
    {ends: [inputs | select(.type == "DELETED") | .object | .metadata.name as $process | .status.containerStatuses[]?
        | select(.name == "envoy-dispatch" and .state.terminated.finishedAt != null) | {process: $process, ended: .state.terminated.finishedAt}],
      running: [$after | split("\n")[] | split("\t") | select(.[0] == "dispatch") | .[1]],
      owners: $owners, owners_unread: $unread}' >"$dir/handover.json" || return 1
  loadgen_local open-docs -recount "$dir" -handover "$dir/handover.json"
}

# shellcheck disable=SC2016 # jq's variables
STAMP_JQ='def stamp: capture("^(?<s>[0-9T:-]+)(?<f>\\.[0-9]+)?Z$") | (.s + "Z" | fromdateiso8601) + ("0" + (.f // "") | tonumber);'

measured_in_window() {
  local dir=$1 what=$2 from=$3 to=$4
  # shellcheck disable=SC2016 # jq's variables
  jq -en --slurpfile drive "$dir/open-docs.json" --arg from "$from" --arg to "$to" "$STAMP_JQ"'
    $drive[0] as $d | (($d.started | stamp) + $d.warmup_s) as $begins
    | ($from | stamp) >= $begins and ($to | stamp) <= $begins + $d.duration_s' >/dev/null || {
    note "$what ran from $from to $to, not inside the measured window of $dir/open-docs.json"
    return 1
  }
}

drive_wait_holding() {
  local name=$1 deadline=$(($(now) + $2)) got
  while :; do
    got=$(drive_state)
    case $got in
      holding)
        note "open-docs $name: the drive holds its documents"
        return 0
        ;;
      "ended "*)
        note "open-docs $name: the drive ended (exit ${got#ended }) before it held its documents; its log: $DRIVE_DIR/open-docs.log"
        return 1
        ;;
      gone)
        note "open-docs $name: the drive's pod $DRIVE_POD is gone before it held its documents"
        DRIVE_POD=""
        return 1
        ;;
    esac
    (($(now) < deadline)) || {
      note "open-docs $name: the drive printed no holding line within $2 s; its log: $DRIVE_DIR/open-docs.log"
      return 1
    }
    sleep "$DRIVE_POLL_SECONDS"
  done
}

drive_wait_end() {
  local seconds=$1 poll=${2:-$DRIVE_POLL_SECONDS} deadline got
  deadline=$(($(now) + seconds))
  while :; do
    got=$(drive_state)
    if [[ $got =~ ^ended\ ([0-9]+)$ ]]; then
      printf '%s\n' "${BASH_REMATCH[1]}"
      return 0
    fi
    if [ "$got" = gone ]; then
      echo gone
      return 0
    fi
    (($(now) < deadline)) || {
      echo timeout
      return 0
    }
    drive_owner_snapshot
    sleep "$poll"
  done
}

drive_copy_back() {
  local file
  drive_copy_file /work/logs/drive.log "$DRIVE_DIR/open-docs.log" ||
    record_failure "$DRIVE_DIR" open_docs "" "copying open-docs.log from the drive pod failed"
  drive_copy_file /work/out/open-docs.json "$DRIVE_DIR/open-docs.json" ||
    record_failure "$DRIVE_DIR" open_docs "" "copying open-docs.json from the drive pod failed"
  [ -n "$DRIVE_MARKERS" ] || return 0
  for file in markers.json stored-text.jsonl; do
    drive_copy_file "/work/out/$file" "$DRIVE_DIR/$file" ||
      record_failure "$DRIVE_DIR" open_docs "" "copying required marker evidence $file from the drive pod failed"
  done
}

drive_copy_file() {
  if kube_read exec "$DRIVE_POD" -c drive -- cat "$1" >"$2.tmp" 2>/dev/null; then
    mv -- "$2.tmp" "$2"
  else
    rm -f -- "$2.tmp"
    note "copying $1 back from the drive's pod $DRIVE_POD failed: the drive wrote none, or the read failed"
    return 1
  fi
}

drive_delete() {
  local deadline pods
  drive_sample_stop
  if kube delete job -l "$RUN_LABEL=$RUN,$ROLE_LABEL=drive" --ignore-not-found --wait=false >/dev/null; then
    deadline=$((EPOCHSECONDS + 300))
    while :; do
      pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=drive" -o name) || pods="(kubectl get failed)"
      [ -n "$pods" ] || break
      ((EPOCHSECONDS < deadline)) || {
        note "the drive's pod is still there 300 s after its Job was deleted: $(tr '\n' ' ' <<<"$pods")"
        break
      }
      sleep 3
    done
  else
    note "kubectl delete of the drive's Job $DRIVE_JOB failed; cluster.sh down --namespace $NS removes it with the run"
  fi
  DRIVE_DIR="" DRIVE_POD="" DRIVE_ENDS_AT=""
}

drive_finish() {
  local name=$1 seconds=$2 how=${3:-} pod
  DRIVE_RC=timeout DRIVE_TERMED=""
  if [ -n "$DRIVE_POD" ]; then
    [ "$how" = term ] || DRIVE_RC=$(drive_wait_end "$seconds")
    if [ "$DRIVE_RC" = timeout ]; then
      if [ "$how" != term ]; then
        DRIVE_TERMED=1
        note "open-docs $name: the drive recorded no exit status within $seconds s, so it is sent SIGTERM"
      fi
      if drive_exec sh -c "$DRIVE_TERM_SCRIPT" >/dev/null; then
        DRIVE_RC=$(drive_wait_end "$DRIVE_STOP_GRACE_SECONDS" "$DRIVE_STOP_POLL_SECONDS")
      elif pod=$(find_pod drive "$DRIVE_POD" 2>/dev/null) && [ -z "$pod" ]; then
        DRIVE_RC=gone
      else
        note "open-docs $name: the drive was not sent its SIGTERM (above)"
        DRIVE_RC=$(drive_wait_end "$DRIVE_STOP_GRACE_SECONDS" "$DRIVE_STOP_POLL_SECONDS")
      fi
    fi
    case $DRIVE_RC in
      gone) note "open-docs $name: the drive's pod $DRIVE_POD is gone with no exit status recorded; its Job is deleted all the same" ;;
      timeout) note "open-docs $name: the drive recorded no exit status within $DRIVE_STOP_GRACE_SECONDS s of its SIGTERM; its Job is deleted all the same" ;;
      *) note "open-docs $name: the drive ended with exit status $DRIVE_RC" ;;
    esac
    [ "$DRIVE_RC" = gone ] || drive_copy_back
  fi
  drive_delete
}

drive_at_exit() {
  [ -n "$DRIVE_DIR" ] || return 0
  drive_finish "${DRIVE_DIR##*/}" 0 term || true
}

# shellcheck disable=SC2016 # jq's program
DRIVE_REPORT_JQ='def n: if . == null then "-" else tostring end;
  def pct($a; $b): if $a == null or $b == null or $b == 0 then "-" else "\($a * 10000 / $b | round / 100)%" end;
  def inband($v): .min <= $v and (.max == null or (if .by == "size" then $v < .max else $v <= .max end));
  $s[0] as $s | $d[0] as $d | $m[0] as $m | ($f[0].reasons // []) as $failed
  | ([$d.sockets[] | {doc, caller}] | group_by(.doc) | map({key: .[0].doc, value: (map(.caller) | unique | length)}) | from_entries) as $open
  | [$d.documents[] | {bytes: .stored_bytes, sockets: ($open[.id] // 0)}] as $held
  | [$c[] | select(.error == "" and .memory_current != null and .inactive_file != null)
      | . + {ws: (.memory_current - .inactive_file)}] as $mem
  | "# Open documents: \($name)",
    "",
    "Run \($run), namespace \($ns): loadgen open-docs held \($multiple) × the \($m.rows | length) documents of the reading `\($mix)` (its peak: \($m.peak.documents) documents and \($m.peak.sockets) sockets at \($m.peak.at)) open on the copy of Dispatch, a target of \($target) documents. The judge\u0027s verdict: \($verdict) (`judge.txt`, `open-docs-judge.json`)."
      + (if $failed == [] then "" else " The run failed, whatever the judge says." end),
    "",
    (if $failed == [] then empty else
      "## Why the run failed", "", ($failed[] | "- \(.kind)\(if .role then " of \(.role)" else "" end): \(.detail)"), "" end),
    "## The judge",
    "",
    "```",
    ($judge | rtrimstr("\n")),
    "```",
    "",
    "## Open documents against the target",
    "",
    "Measured from \($s.measured.from) to \($s.measured.to), a reading each \($s.cadence_s.documents) s (`series.json`).",
    "",
    "| Reading | Documents of the drive | All documents | Of the target |",
    "| --- | --- | --- | --- |",
    ($s.documents[] | "| \(.at) | \(.drive | n) | \(.all | n) | \(pct(.drive; $target)) |"),
    "",
    "## Each Dispatch process: its peak against its limit",
    "",
    "| Process | Ended | Peak working set (bytes) | Limit (bytes) | Of the limit | At |",
    "| --- | --- | --- | --- | --- | --- |",
    ($s.processes[] | ([.readings[] | select(.working_set != null)] | max_by(.working_set)) as $p
      | "| \(.name) | \(.ended) | \($p.working_set | n) | \(if $p.limit == null then ($p.limit_text // "-") else $p.limit end) | \(pct($p.working_set; $p.limit)) | \($p.at | n) |"),
    "",
    "## The memory of the drive",
    "",
    (if $mem == [] then "The container of the drive gave no good sample (`drive-cgroup.jsonl`)."
      else ($mem | max_by(.ws)) as $p
        | "The container of the drive (`drive-cgroup.jsonl`, \($mem | length) good samples of \($c | length)): peak working set \($p.ws) bytes of its limit of \($p.memory_max // "-") (\(if ($p.memory_max // "" | test("^[0-9]+$")) then pct($p.ws; $p.memory_max | tonumber) else "no limit" end)) at \($p.at)." end),
    "",
    "## The mix held beside the reading",
    "",
    "Each band of the reading `\($mix)`: its documents and sockets, the same × \($multiple), and the documents the drive held in it by their stored size, with the sockets it opened to each (`open-docs.json`).",
    "",
    "| Band | Reading documents | Reading sockets | × \($multiple) documents | × \($multiple) sockets | Held documents | Held sockets |",
    "| --- | --- | --- | --- | --- | --- | --- |",
    ($m.bands[] | . as $b
      | [$held[] | (if $b.by == "size" then .bytes else .sockets end) as $v | select($v != null and ($b | inband($v)))] as $in
      | "| \(.by): \(.label) | \(.documents) | \(.sockets | n) | \(.documents * $multiple) | \(if .sockets == null then "-" else .sockets * $multiple end) | \($in | length) | \($in | map(.sockets) | add // 0) |")'

drive_report() {
  local name=$1 dir=$2 verdict
  verdict=$(jq -r '.verdict // empty' "$dir/open-docs-judge.json" 2>/dev/null) || verdict=""
  if jq -nr --slurpfile s "$dir/series.json" --slurpfile d "$dir/open-docs.json" --slurpfile m "$DRIVE_MIX" \
    --slurpfile c <(cat -- "$dir/drive-cgroup.jsonl" 2>/dev/null || true) --rawfile judge <(cat -- "$dir/judge.txt" 2>/dev/null || true) \
    --slurpfile f <(cat -- "$dir/step-failed.json" 2>/dev/null || true) \
    --arg name "$name" --arg run "$RUN" --arg ns "$NS" --arg mix "${DRIVE_MIX##*/}" --argjson multiple "$3" --argjson target "$4" \
    --arg verdict "${verdict:-none, open-docs-judge wrote no open-docs-judge.json}" "$DRIVE_REPORT_JQ" >"$dir/REPORT.md.tmp"; then
    mv -- "$dir/REPORT.md.tmp" "$dir/REPORT.md"
  else
    rm -f -- "$dir/REPORT.md.tmp"
    return 1
  fi
}

drive_verdict() {
  local name=$1 dir=$2 gcp=$3 multiple=$4 target rc=0
  shift 4
  [ ! -f "$dir/containers-rolled.tsv" ] || set -- -snapshot-rolled "$dir/containers-rolled.tsv" "$@"
  drive_rows
  target=$((multiple * DRIVE_ROWS))
  if [ ! -f "$dir/open-docs.json" ]; then
    note "open-docs $name: the drive wrote no report (open-docs.json), so it has no series and no verdict"
    return 2
  fi
  if [ -f "$dir/markers.json" ]; then
    if [ -n "$DRIVE_HANDOVER" ]; then
      drive_handover "$dir" || record_failure "$dir" open_docs "" "the recount of the markers or of the handover failed (above; markers.json, stored-text.jsonl, handover.json)"
    else
      note "open-docs $name: handover not judged"
      loadgen_local open-docs -recount "$dir" ||
        record_failure "$dir" open_docs "" "the recount of the markers failed (above; markers.json, stored-text.jsonl)"
    fi
  fi
  if ! loadgen_local open-docs-series -cgroup "$RUN_DIR/cgroup.jsonl" -role dispatch -drive "$dir/open-docs.json" \
    -project "$gcp" -namespace "$NS" -run "$RUN" -snapshot-before "$dir/containers-before.tsv" \
    -snapshot-after "$dir/containers-after.tsv" "$@" -out "$dir"; then
    note "open-docs $name: loadgen open-docs-series failed (above), so the drive has no series and no verdict"
    return 2
  fi
  loadgen_local open-docs-judge -series "$dir/series.json" -target "$target" -out "$dir" || rc=$?
  drive_report "$name" "$dir" "$multiple" "$target" || note "open-docs $name: writing $dir/REPORT.md failed"
  case $rc in
    0)
      note "open-docs $name: the judge passes the drive against the target $target ($dir/REPORT.md)"
      return 0
      ;;
    1)
      note "open-docs $name: the judge names a miss against the target $target ($dir/judge.txt, $dir/REPORT.md)"
      return 1
      ;;
    *)
      note "open-docs $name: loadgen open-docs-judge ended with exit status $rc, so the drive has no verdict"
      return 2
      ;;
  esac
}

open_docs_parse() {
  OPEN_DOCS=${OPT[open-docs]:-} OPEN_DOCS_GCP=""
  [ -n "$OPEN_DOCS" ] || return 0
  valid multiple "$OPEN_DOCS" || die "$CMD: --open-docs '$OPEN_DOCS' is not a whole number from 1 to 100"
  run_billing_label_key >/dev/null || return 1
  OPEN_DOCS_GCP=$(gcp_project) || die_no_gcp_project "$CMD: --open-docs"
}

drive_beside_start() {
  local name=$1 dir=$2 warmup
  [ -n "$OPEN_DOCS" ] || return 0
  warmup=$(duration_seconds "$DRIVE_BESIDE_WARMUP")
  if drive_create "$dir" $((warmup + OPEN_DOCS_SECONDS + DRIVE_DEADLINE_SLACK_SECONDS)) &&
    drive_start "$name" "$OPEN_DOCS" "$OPEN_DOCS_PROJECT" "$DRIVE_BESIDE_WARMUP" "${OPEN_DOCS_SECONDS}s" 1 &&
    drive_wait_holding "$name" $((warmup + DRIVE_HOLD_MARGIN_SECONDS)); then
    return 0
  fi
  [ -z "$DRIVE_DIR" ] || drive_finish "$name" 0 term
  record_failure "$dir" open_docs "" "the open-documents drive did not hold its documents before the load (above; its log is ${dir##*/}/open-docs.log), so the step sent no load"
  return 1
}

drive_beside_stop() {
  local name=$1 dir=$DRIVE_DIR
  [ -n "$dir" ] || return 0
  drive_finish "$name" 0 term
  [ "$DRIVE_RC" = 0 ] || record_failure "$dir" open_docs "" "loadgen open-docs ended with exit status $DRIVE_RC after its SIGTERM (see open-docs.log)"
}

drive_beside_verdict() {
  local name=$1 dir=$2 from="" to="" rc=0
  [ -n "$OPEN_DOCS" ] || return 0
  {
    read -r from
    read -r to
  } < <(jq -r '(.window_start // ""), (.window_end // "")' "$dir/meta.json" 2>/dev/null) || true
  if ! valid rfc3339 "$from" || ! valid rfc3339 "$to"; then
    record_failure "$dir" open_docs "" "meta.json holds no RFC 3339 window_start and window_end, so the drive's series has no measured window and no verdict"
    return 0
  fi
  drive_verdict "$name" "$dir" "$OPEN_DOCS_GCP" "$OPEN_DOCS" -from "$from" -to "$to" || rc=$?
  case $rc in
    0) ;;
    1) record_failure "$dir" open_docs "" "loadgen open-docs-judge names a miss of the drive beside the load (judge.txt, REPORT.md)" ;;
    *) record_failure "$dir" open_docs "" "the drive beside the load has no verdict: its report, its series or its judge failed (above)" ;;
  esac
}

nats_scale() { workload_patch statefulset nats "{\"spec\":{\"replicas\":$1}}"; }

nats_back() {
  nats_scale 3 || {
    note "NATS was not started again; start it with: kubectl -n $NS scale statefulset nats --replicas 3"
    return 1
  }
  NATS_DOWN=""
  kube_for 660 rollout status statefulset/nats --timeout=600s >/dev/null || {
    note "NATS was not ready within 600 s of its start"
    return 1
  }
  (wait_dispatch_healthy 600)
}

outage_awareness_snapshot() {
  local dir=$1 pod uid container restarts count rows
  mkdir -p -- "$dir"
  kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json >"$dir/pods-before.json" || return 1
  # shellcheck disable=SC2016 # jq's variables
  rows=$(jq -er '[.items[] | select(.metadata.deletionTimestamp == null and .status.phase == "Running")
    | .metadata as $m | .status.containerStatuses[] | select(.name == "envoy-dispatch")
    | {pod:$m.name, uid:$m.uid, container_id:.containerID, restarts:.restartCount}]
    | if length > 0 and all(.[]; (.pod | type == "string" and length > 0) and (.uid | type == "string" and length > 0)
        and (.container_id | type == "string" and length > 0) and (.restarts | type == "number" and . >= 0 and floor == .))
      then sort_by(.pod) else error("missing Dispatch process identity") end' "$dir/pods-before.json") || return 1
  printf '%s\n' "$rows" >"$dir/processes.json"
  : >"$dir/counters.jsonl"
  while IFS=$'\t' read -r pod uid container restarts; do
    kube_read exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/metrics \
      >"$dir/$pod.prom" 2>"$dir/$pod.stderr" || return 1
    count=$(awk '$1 == "envoy_dispatch_room_sync_sends_total{channel=\"dispatch_doc_awareness\"}" {
      if (NF != 2) exit 1; print $2; n++ } END { if (n != 1) exit 1 }' "$dir/$pod.prom") || return 1
    [[ $count =~ ^[0-9]+$ ]] || return 1
    # shellcheck disable=SC2016 # jq's variables
    jq -en --arg pod "$pod" --arg uid "$uid" --arg container "$container" --argjson restarts "$restarts" --arg count "$count" '
      ($count | tonumber) as $n | if ($n | type == "number" and . >= 0 and floor == .)
      then {pod:$pod, uid:$uid, container_id:$container, restarts:$restarts, counter:$n}
      else error("invalid awareness notification counter") end' >>"$dir/counters.jsonl" || return 1
  done < <(jq -r '.[] | [.pod, .uid, .container_id, .restarts] | @tsv' <<<"$rows")
  kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json >"$dir/pods-after.json" || return 1
  # shellcheck disable=SC2016 # jq's variables
  jq -e --slurpfile before "$dir/processes.json" '[.items[] | select(.metadata.deletionTimestamp == null and .status.phase == "Running")
    | .metadata as $m | .status.containerStatuses[] | select(.name == "envoy-dispatch")
    | {pod:$m.name, uid:$m.uid, container_id:.containerID, restarts:.restartCount}] | sort_by(.pod) == $before[0]' \
    "$dir/pods-after.json" >/dev/null || return 1
  jq -s . "$dir/counters.jsonl" >"$dir/awareness.json"
}

outage_awareness_delta() {
  local dir=$1
  # shellcheck disable=SC2016 # jq's variables
  jq -en --slurpfile before "$dir/outage/before/awareness.json" --slurpfile after "$dir/outage/after/awareness.json" \
    --slurpfile meta "$dir/outage/meta.json" '
    def valid:
      type == "array" and length > 0 and all(.[];
        (.pod | type == "string" and length > 0) and (.uid | type == "string" and length > 0)
        and (.container_id | type == "string" and length > 0)
        and (.restarts | type == "number" and . >= 0 and floor == .)
        and (.counter | type == "number" and . >= 0 and floor == .));
    $before[0] as $b | $after[0] as $a
    | if ($b | valid) and ($a | valid) and ($b | length) == $meta[0].dispatch_replicas
        and ($b | map(.pod) | unique | length) == ($b | length)
        and ($b | map(del(.counter)) | sort_by(.pod)) == ($a | map(del(.counter)) | sort_by(.pod))
      then [$b[] as $p | $a[] | select(.pod == $p.pod)
        | if .counter >= $p.counter then {pod:.pod, uid:.uid, container_id:.container_id, restarts:.restarts,
            before:$p.counter, after:.counter, delta:(.counter - $p.counter)}
          else error("awareness notification counter reset") end]
      else error("missing, invalid or changed Dispatch process counters") end
    | if (map(.delta) | add) > 0 then . else error("no awareness notifications during the outage") end' \
    >"$dir/outage/awareness-deltas.json"
}

nats_outage() {
  local name=$1 dir=$2/outage rc=0
  mkdir -p -- "$dir"
  NATS_DOWN=1
  nats_outage_measure "$name" "$dir" "$3" || rc=1
  note "open-docs $name: NATS starts again at $(utc_now)"
  nats_back || rc=1
  return "$rc"
}

nats_outage_measure() {
  local name=$1 dir=$2 seconds=$3 deadline pods start end early=""
  nats_scale 0 || {
    note "open-docs $name: kubectl did not scale NATS to 0"
    return 1
  }
  deadline=$(($(now) + 180))
  while :; do
    pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=nats" -o name) || pods="(kubectl get failed)"
    [ -n "$pods" ] || break
    (($(now) < deadline)) || {
      note "open-docs $name: NATS still has pods 180 s after it was scaled to 0: $(tr '\n' ' ' <<<"$pods")"
      return 1
    }
    sleep 2
  done
  start=$(utc_now)
  outage_awareness_snapshot "$dir/before" || {
    note "open-docs $name: reading awareness notification counters before the outage failed ($dir/before)"
    return 1
  }
  deadline=$(($(now) + seconds))
  note "open-docs $name: NATS is stopped from $start, for $seconds s"
  while (($(now) < deadline)); do
    drive_owner_snapshot
    case $(drive_state) in
      "ended "* | gone)
        early=1
        break
        ;;
    esac
    sleep "$DRIVE_POLL_SECONDS"
  done
  outage_awareness_snapshot "$dir/after" || {
    note "open-docs $name: reading awareness notification counters after the outage failed ($dir/after)"
    return 1
  }
  end=$(utc_now)
  # shellcheck disable=SC2016 # jq's variables
  jq --arg start "$start" --arg end "$end" --argjson requested "$seconds" '{window_start: $start, window_end: $end, end: $end,
    requested_s: $requested, run, namespace, dispatch_commit, dispatch_image: .images.dispatch,
    dispatch_replicas: (.dispatch_replicas // 1)}' "$STATE" >"$dir/meta.json" || return 1
  [ -z "$early" ] || {
    note "open-docs $name: the drive ended in the NATS outage"
    return 1
  }
}

outage_report() {
  local dir=$1 restarts from to
  { read -r from && read -r to; } < <(jq -r '.window_start, .window_end' "$dir/outage/meta.json") || return 1
  measured_in_window "$dir" "the NATS outage" "$from" "$to" || return 1
  outage_awareness_delta "$dir" || {
    note "the outage has no proven awareness notification delta (see $dir/outage/{before,after})"
    return 1
  }
  grep -F '"role":"postgres"' "$RUN_DIR/cgroup.jsonl" >"$dir/outage/cgroup.jsonl" || true
  loadgen_local cgroup-merge "$dir/outage" "$dir/outage/cgroup.jsonl" || return 1
  restarts=$(awk -F'\t' '$1 == "listener" { n[FILENAME] += $4 } END { print n[ARGV[2]] - n[ARGV[1]] }' \
    "$dir/containers-before.tsv" "$dir/containers-after.tsv") || return 1
  # shellcheck disable=SC2016 # jq's program
  jq --slurpfile meta "$dir/outage/meta.json" --slurpfile awareness "$dir/outage/awareness-deltas.json" --argjson restarts "$restarts" '.failed as $failed | .roles.postgres as $p | $meta[0] as $window
    | (($window.window_end | fromdate) - ($window.window_start | fromdate)) as $s | ($s / 60 | floor) as $expected
    | ([$p.minutes[]? | select(. != null) | .cores] | sort) as $cores | ($cores | length) as $n
    | ($failed == false and $n > 0 and $n == $expected and ($p.limit_cores // 0) > 0 and $s >= $window.requested_s) as $complete
    | ($window | del(.end)) + {window_s: $s, expected_minutes: $expected, minutes: $n, unsampled_minutes: ($expected - $n), postgres_limit_cores: $p.limit_cores,
        measurement_complete: $complete,
        postgres_cpu_p95_percent: (if $complete
          then ($cores[(($n * 95 + 99) / 100 | floor) - 1] * 10000 / $p.limit_cores | round) / 100 else null end),
        listener_restarts: $restarts, awareness_sent: ($awareness[0] | map(.delta) | add)}' "$dir/outage/cgroup.json" >"$dir/outage.json.tmp" || return 1
  mv -- "$dir/outage.json.tmp" "$dir/outage.json"
  jq -e .measurement_complete "$dir/outage.json" >/dev/null || {
    note "the NATS outage has no complete Postgres CPU measurement (see $dir/outage.json)"
    return 1
  }
  note "the NATS outage: Postgres's CPU at the 95th percentile of its minutes is $(jq -r .postgres_cpu_p95_percent "$dir/outage.json") % of its limit ($dir/outage.json)"
}

# shellcheck disable=SC2016 # expanded by the Postgres pod's sh
NOTIFICATION_COUNT_SCRIPT='seconds=$1; marker=$2; shift
{
  for channel in "$@"; do printf "listen \"%s\";\n" "$channel"; done
  printf "notify \"%s\";\n" "$marker"
  at="to_char(now() at time zone \$\$UTC\$\$, \$\$YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"\$\$)"
  echo "select \$\$began \$\$ || $at;"
  end=$(($(date +%s) + seconds))
  while [ "$(date +%s)" -lt "$end" ]; do echo "select 1;"; sleep 1; done
  printf "notify \"%s\";\n" "$marker"
  echo "select \$\$ended \$\$ || $at;"
} | psql -X -q -U dispatch -d dispatch -At -v ON_ERROR_STOP=1 | awk -F \" "
  /^(began|ended) / { print }
  /^Asynchronous notification / { count[\$2]++ }
  END { for (name in count) print \"count\", name, count[name] }"'

notification_count() {
  local name=$1 dir=$2 seconds=$3 got=$2/notification-count.txt heard dealloc statements=$2/pg-stat-statements.json
  if ! psql_write postgres 'create extension if not exists pg_stat_statements' >/dev/null ||
    ! psql_write postgres 'select pg_stat_statements_reset()' >/dev/null; then
    note "open-docs $name: pg_stat_statements could not be reset"
    return 1
  fi
  note "open-docs $name: counting the notifications of ${NOTIFICATION_CHANNELS[*]} for $seconds s"
  postgres_exec -t $((seconds + 120)) sh -c "$NOTIFICATION_COUNT_SCRIPT" sh "$seconds" "$NOTIFICATION_COUNT_MARKER" "${NOTIFICATION_CHANNELS[@]}" >"$got" &
  NOTIFICATION_COUNTER=$!
  while kill -0 "$NOTIFICATION_COUNTER" 2>/dev/null; do
    drive_owner_snapshot
    sleep "$DRIVE_POLL_SECONDS"
  done
  wait "$NOTIFICATION_COUNTER" || : >"$got"
  NOTIFICATION_COUNTER=""
  grep -q '^ended ' "$got" || {
    note "open-docs $name: the listening session ended before its $seconds s"
    return 1
  }
  heard=$(sed -n "s/^count $NOTIFICATION_COUNT_MARKER //p" "$got")
  [ "$heard" = 2 ] || {
    note "open-docs $name: the listening session heard ${heard:-0} of the 2 notifications it sent itself, so its count proves nothing"
    return 1
  }
  psql_at postgres "select coalesce(json_agg(s order by s.total_exec_ms desc), '[]') from (select d.datname as database, t.calls, t.rows, t.total_exec_time as total_exec_ms, t.query from pg_stat_statements t join pg_database d on d.oid = t.dbid) s" >"$statements" &&
    dealloc=$(psql_at postgres 'select dealloc from pg_stat_statements_info') && [[ $dealloc =~ ^[0-9]+$ ]] || {
    note "open-docs $name: pg_stat_statements could not be read"
    return 1
  }
  # shellcheck disable=SC2016 # jq's program
  jq -Rn --arg channels "${NOTIFICATION_CHANNELS[*]}" --argjson dealloc "$dealloc" --slurpfile statements "$statements" "$STAMP_JQ"'
    [inputs | split(" ")] as $lines
    | ([$lines[] | select(.[0] == "count") | {key: .[1], value: (.[2] | tonumber)}] | from_entries) as $counted
    | (reduce ($channels | split(" ") | .[]) as $name ({}; .[$name] = ($counted[$name] // 0))) as $by
    | ([$lines[] | select(.[0] == "began") | .[1]][0]) as $began | ([$lines[] | select(.[0] == "ended") | .[1]][0]) as $ended
    | {began: $began, ended: $ended, seconds: ((($ended | stamp) - ($began | stamp)) * 1000 | round / 1000),
        channels: $by, total: ([$by[]] | add), pg_stat_statements_dealloc: $dealloc,
        pg_stat_activity_calls: ([$statements[0][] | select(.query | test("pg_stat_activity"; "i")) | .calls] | add // 0),
        pg_stat_activity_statements: [$statements[0][] | select(.query | test("pg_stat_activity"; "i"))]}' \
    "$got" >"$dir/notifications.json.tmp" || return 1
  mv -- "$dir/notifications.json.tmp" "$dir/notifications.json"
  note "open-docs $name: $(jq -r .total "$dir/notifications.json") notifications in $(jq -r .seconds "$dir/notifications.json") s ($dir/notifications.json)"
  ((dealloc == 0)) || note "open-docs $name: pg_stat_statements dropped its least used statements $dealloc times in the count, so its calls are a lower bound"
}

open_docs_at_exit() {
  background_stop "$NOTIFICATION_COUNTER"
  if [ -n "$NATS_DOWN" ]; then
    NATS_DOWN=""
    nats_scale 3 || note "NATS is still stopped; start it with: kubectl -n $NS scale statefulset nats --replicas 3"
  fi
  drive_at_exit
}

open_docs_run() {
  local name=$1 multiple=$2 warmup=$3 duration=$4 rate=$5 nats_down=$6 count=$7 dir=$RUN_DIR/steps/$1 gcp seconds wait_s verdict=0
  DRIVE_MARKERS=$8 DRIVE_HANDOVER=$9
  [ ! -e "$dir" ] || die "$dir exists: name another step, or remove it"
  [ -f "$RUN_DIR/seed.json" ] || die "no $RUN_DIR/seed.json: cluster.sh seed first (the drive seeds its issues into the seed's project $DRIVE_PROJECT)"
  run_billing_label_key >/dev/null || return 1
  gcp=$(gcp_project) || die_no_gcp_project open-docs
  seconds=$(($(duration_seconds "$warmup") + $(duration_seconds "$duration") + DRIVE_DEADLINE_SLACK_SECONDS))
  ensure_daemons
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/open-docs"
  drive_rows
  note "open-docs $name: the drive alone at multiple $multiple, the target $((multiple * DRIVE_ROWS)) documents, in project $DRIVE_PROJECT"
  reset_copy "$dir/reset.json"
  container_snapshot "$dir/containers-before.tsv"
  trap open_docs_at_exit EXIT
  drive_create "$dir" "$seconds" || die "open-docs $name: the drive's Job did not start (above)"
  drive_start "$name" "$multiple" "$DRIVE_PROJECT" "$warmup" "$duration" "$rate" || die "open-docs $name: the drive did not start (above)"
  [ -z "$DRIVE_HANDOVER" ] || : >"$dir/owners.jsonl"
  if [ -n "$nats_down$count$DRIVE_HANDOVER" ]; then
    warmup=$(duration_seconds "$warmup") seconds=$(($(duration_seconds "$duration") / 2))
    if ! drive_wait_holding "$name" $((warmup + DRIVE_HOLD_MARGIN_SECONDS)) ||
      ! drive_wait_measured "$name" $((warmup + DRIVE_HOLD_MARGIN_SECONDS)); then
      record_failure "$dir" open_docs "" "the drive gave no held documents in an active measured window; no measurement or handover qualification can start (above)"
    else
      drive_owner_snapshot
      if [ -n "$nats_down" ]; then
        nats_outage "$name" "$dir" "$(duration_seconds "$nats_down")" || record_failure "$dir" open_docs "" "the NATS outage did not run to its end (above)"
      elif [ -n "$count" ]; then
        ((seconds <= NOTIFICATION_COUNT_MAX_SECONDS)) || seconds=$NOTIFICATION_COUNT_MAX_SECONDS
        notification_count "$name" "$dir" "$seconds" || record_failure "$dir" open_docs "" "the notification count failed (above)"
      fi
    fi
  fi
  wait_s=$((DRIVE_ENDS_AT - $(now) - DRIVE_STOP_GRACE_SECONDS - 60))
  ((wait_s > 0)) || wait_s=0
  drive_finish "$name" "$wait_s"
  [ -z "$DRIVE_TERMED" ] ||
    record_failure "$dir" open_docs "" "loadgen open-docs recorded no exit status within $wait_s s, so it was sent SIGTERM, which can end its hold inside its measured window (see open-docs.log)"
  [ "$DRIVE_RC" = 0 ] || record_failure "$dir" open_docs "" "loadgen open-docs ended with exit status $DRIVE_RC (see open-docs.log)"
  [ -z "$nats_down" ] || kube_for 660 rollout status deployment/listener --timeout=600s >/dev/null ||
    record_failure "$dir" open_docs "" "the listener was not ready within 600 s after the NATS outage"
  container_snapshot "$dir/containers-after.tsv"
  crash_check "$dir/containers-before.tsv" "$dir/containers-after.tsv" "$dir" "$nats_down"
  [ -z "$nats_down" ] || outage_report "$dir" || record_failure "$dir" open_docs "" "the NATS outage has no complete measure of Postgres's CPU and awareness notifications (above)"
  if [ -f "$dir/notifications.json" ]; then
    measured_in_window "$dir" "the notification count" "$(jq -r .began "$dir/notifications.json")" "$(jq -r .ended "$dir/notifications.json")" ||
      record_failure "$dir" open_docs "" "the notification count did not run inside the drive's measured window (above)"
  fi
  drive_verdict "$name" "$dir" "$gcp" "$multiple" || verdict=$?
  ((verdict != 2)) || die "open-docs $name: the drive has no verdict (above); its files are in $dir"
  if [ -e "$dir/step-failed.json" ]; then
    note "open-docs $name: the run failed, whatever the judge says ($dir/step-failed.json)"
    return 1
  fi
  return "$verdict"
}


# shellcheck disable=SC2016 # $m, $r, $role and $role_label are jq's variables
CONTAINER_ROLE_JQ='def container_role($m): ($m.labels[$role_label] // "") as $r
  | if $r == "dispatch" and .name == "envoy-dispatch" then "dispatch"
    elif $r == "dispatch" and .name == "pprof" then "pprof"
    elif $r == "postgres" and .name == "postgres" then "postgres"
    elif $r == "nats" and .name == "nats" then $m.name
    elif $r == "listener" and .name == "envoy-listener" then "listener"
    elif $r == "runner" and .name == "runner" then "runner"
    else empty end;'
# shellcheck disable=SC2016 # jq's program
SNAPSHOT_JQ=$CONTAINER_ROLE_JQ'
  .items[] | select(.metadata.deletionTimestamp == null) | .metadata as $m | .status.containerStatuses[]?
  | container_role($m) as $role
  | [$role, $m.name, .name, (.restartCount | tostring), (.lastState.terminated.reason // "-")] | @tsv'
# shellcheck disable=SC2016 # jq's program
ROLL_EVENTS_JQ=$CONTAINER_ROLE_JQ'
  foreach inputs as $pod ({};
    $pod.object.metadata as $m
    | if $m.deletionTimestamp != null then
        (($m.deletionTimestamp | fromdate) - ($m.deletionGracePeriodSeconds // 0)) as $start
        | .[$m.uid] = ([.[$m.uid], $start] | map(select(. != null)) | min)
      else . end;
    .[$pod.object.metadata.uid] as $start
    | $pod.type as $event | $pod.object | .metadata as $m | .status.containerStatuses[]?
    | container_role($m) as $role | .state.terminated as $end
    | ($event == "DELETED" and $end == null) as $unseen
    | ($unseen or ($end != null and ($end.exitCode != 0 and $end.exitCode != 143 or $start == null
        or ($end.finishedAt | fromdate) < $start))) as $crashed
    | [$event, $role, $m.name, .name, (.restartCount + (if $crashed then 1 else 0 end) | tostring),
        (if $crashed | not then .lastState.terminated.reason // "-"
         elif $unseen then "unseen removal"
         elif $end.reason == "OOMKilled" then $end.reason
         else "exit \($end.exitCode)" end)] | @tsv)'

container_snapshot() {
  COPY_PODS=$(kube get pods -l "$RUN_LABEL=$RUN" -o json) || die "kubectl could not list the copy's pods"
  jq -r --arg role_label "$ROLE_LABEL" "$SNAPSHOT_JQ" <<<"$COPY_PODS" | sort >"$1"
}

record_failure() {
  local dir=$1 f=$1/step-failed.json tmp
  tmp=$(mktemp "$dir/.step-failed.XXXXXX")
  if [ -f "$f" ]; then
    jq --arg k "$2" --arg r "$3" --arg d "$4" \
      '.reasons = ((.reasons // []) + [{kind: $k} + (if $r == "" then {} else {role: $r} end) + {detail: $d}])' "$f" >"$tmp"
  else
    jq -n --arg k "$2" --arg r "$3" --arg d "$4" '{reasons: [{kind: $k} + (if $r == "" then {} else {role: $r} end) + {detail: $d}]}' >"$tmp"
  fi
  mv -- "$tmp" "$f"
  note "step ${dir##*/} failed: $2${3:+ of $3}: $4"
}

crash_check() {
  local before=$1 after=$2 dir=$3 outage=${4:-} rolled=$3/containers-rolled.tsv role pod ctr n reason was
  local -A had=() has=() left=() running=() came=()
  find "$RUN_DIR/rolls" -name '*.tsv' -newer "$before" -exec sed -n 's/^DELETED\t//p' {} + >"$rolled" 2>/dev/null || true
  while IFS=$'\t' read -r role pod ctr n reason; do
    had[$role/$pod]=$n
  done <"$before"
  while IFS=$'\t' read -r role pod ctr n reason; do
    has[$role/$pod]=1 running[$role]=1 was=${had[$role/$pod]:-}
    [ -n "$was" ] || came[$role]+="${came[$role]:+, }$pod"
    ((n > ${was:-0})) || continue
    if [ -n "$outage" ] && [ "$role" = listener ] && [ "$reason" != OOMKilled ]; then
      note "the listener restarted in the NATS outage, as it does without NATS: restartCount ${was:-0} -> $n"
      continue
    fi
    record_failure "$dir" restart "$role" "container $ctr of pod $pod restarted during the step: restartCount ${was:-0} -> $n, lastState.terminated.reason $reason"
  done <"$after"
  while IFS=$'\t' read -r role pod ctr n reason; do
    left[$role/$pod]=1 was=${had[$role/$pod]:-0}
    if [ -z "${has[$role/$pod]:-}" ] && ((n > was)); then
      record_failure "$dir" restart "$role" "container $ctr of pod $pod crashed before the roll removed it: restarts $was -> $n, $reason"
    fi
  done <"$rolled"
  while IFS=$'\t' read -r role pod ctr n reason; do
    if [ -n "${has[$role/$pod]:-}" ] || [ -n "${left[$role/$pod]:-}" ]; then
      continue
    elif [ -z "${running[$role]:-}" ]; then
      record_failure "$dir" restart "$role" "container $ctr of pod $pod: the role has no running pod after the step"
    else
      record_failure "$dir" restart "$role" "pod $pod was replaced by ${came[$role]:-no pod} during the step (container $ctr)"
    fi
  done <"$before"
  [ -s "$rolled" ] || rm -f -- "$rolled"
}

cpu_model() {
  kube_read exec "$1" -c "$2" -- grep -m1 '^model name' /proc/cpuinfo | sed 's/^model name[[:space:]]*:[[:space:]]*//' || echo unknown
}

save_pg_settings() { psql_at postgres 'show all' >"$1" || die "SHOW ALL failed in the copy's Postgres"; }

write_copy_meta() {
  local file=$1 dir=$2 phase=$3 reads=$4 version sha dpod cpu_d cpu_p pods
  [ "$reads" = true ] || [ "$reads" = false ] || die "write_copy_meta: reads_only '$reads' is not true or false"
  version=$(psql_at postgres 'select version()') || die "select version() failed in the copy's Postgres"
  save_pg_settings "$dir/postgres-settings.txt"
  sha=$(sha256_of "$dir/postgres-settings.txt")
  dpod=$(running_pod "$COPY_PODS" dispatch)
  [ -n "$dpod" ] || die "no running Dispatch pod for the copy meta"
  cpu_d=$(cpu_model "$dpod" envoy-dispatch)
  cpu_p=$(cpu_model postgres-0 postgres)
  pods=$(jq -c '[.items[] | select(.metadata.deletionTimestamp == null)
    | {pod: .metadata.name, node: .spec.nodeName, containers: [.spec.containers[] | {name, image, resources}]}]' <<<"$COPY_PODS")
  jq --arg version "$version" --arg sha "$sha" --arg cpu_d "$cpu_d" --arg cpu_p "$cpu_p" --argjson pods "$pods" \
    --arg phase "$phase" --argjson reads "$reads" \
    '{namespace, run_id: .run, phase: $phase, reads_only: $reads, dispatch_commit, production_repo, pg_major, images,
      postgres: {version: $version, settings_sha256: $sha, settings_file: "postgres-settings.txt", tier: .postgres.tier, cpu: .postgres.cpu, memory: .postgres.memory, volume: .postgres.volume, settings: .postgres.settings},
      node_cpu_model: {dispatch: $cpu_d, postgres: $cpu_p}, pods: $pods}' "$STATE" >"$file"
}

save_pod_logs() {
  local dir=$1 since=$2 pod i pids=() logs=() pods
  pods=$(running_pods "$COPY_PODS" dispatch)
  for pod in $pods; do
    logs+=("$dir/$pod.log")
    kube logs "$pod" -c envoy-dispatch --since-time="$since" >"$dir/$pod.log" 2>&1 &
    pids+=($!)
  done
  pod=$(running_pod "$COPY_PODS" listener)
  if [ -n "$pod" ]; then
    kube logs "$pod" -c envoy-listener --since-time="$since" >"$dir/listener.log" 2>&1 &
    pids+=($!)
  fi
  kube logs postgres-0 -c postgres --since-time="$since" >"$dir/postgres.log" 2>&1 &
  pids+=($!)
  for i in 0 1 2; do
    kube logs "nats-$i" -c nats --since-time="$since" >"$dir/nats-$i.log" 2>&1 &
    pids+=($!)
  done
  wait "${pids[@]}" || true
  case ${#logs[@]} in
    0) ;;
    1) mv -- "${logs[0]}" "$dir/dispatch.log" ;;
    *) cat -- "${logs[@]}" >"$dir/dispatch.log" ;;
  esac
}

run_step() {
  local name=$1 factor=$2 duration=$3 reads=$4 phase=$5 schedule=${6:-}
  local scheduled=()
  if [ -n "$schedule" ]; then
    [[ $schedule =~ ^[0-9]+(\.[0-9]+)?x:[1-9][0-9]*(s|m|h)(,[0-9]+(\.[0-9]+)?x:[1-9][0-9]*(s|m|h))*$ ]] ||
      die "--schedule '$schedule' is not <factor>x:<duration>,... with whole s, m or h durations"
    local segment total=0
    for segment in ${schedule//,/ }; do
      total=$((total + $(duration_seconds "${segment#*:}")))
    done
    duration=${total}s
    scheduled=(-schedule "$schedule")
  fi
  valid step "$name" || die "step name '$name' may hold only letters, digits, '.', '_' and '-'"
  if ! valid factor "$factor" || ! awk -v f="$factor" 'BEGIN { exit !(f > 0) }'; then
    die "factor '$factor' is not a number above 0"
  fi
  valid duration "$duration" || die "--duration '$duration' is not a whole number of s, m or h"
  local dir=$RUN_DIR/steps/$name
  [ ! -e "$dir" ] || die "$dir exists: name another step, or remove it"
  [ -f "$RUN_DIR/seed.json" ] || die "no $RUN_DIR/seed.json: cluster.sh seed first"
  ensure_daemons
  local events requests sessions rng_seed=1 warmup=30s
  events=$(awk -v f="$factor" 'BEGIN { printf "%g", 4 * f }')
  requests=$(awk -v f="$factor" 'BEGIN { printf "%g", 60 * f }')
  sessions=$(loadgen_local series-sessions "$factor") || die "loadgen series-sessions $factor failed"
  [ "$reads" = true ] && events=0
  if [ -n "$TYPING" ]; then
    [ "$events" != 0 ] ||
      die "step $name: --typing with --reads-only has no agent write to choose the typed documents by; run it without --reads-only"
    typing_plan_step "$name" "$RUN_DIR/seed.json" "$sessions" "$TYPING_DOCS" "$events" "$warmup" "$duration" "$rng_seed" "${scheduled[@]}"
    typing_chosen "$name"
  fi
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/$phase"
  note "step $name: factor $factor, $events events/s, $sessions sessions, $requests requests/s, window $duration"

  reset_copy "$dir/reset.json"
  container_snapshot "$dir/containers-before.tsv"
  write_copy_meta "$dir/copy-meta.json" "$dir" "$phase" "$reads"
  put_loadgen
  runner_has "$RUN_DIR/seed.json" /work/seed.json -f || runner_put "$RUN_DIR/seed.json" /work/seed.json
  runner_exec mkdir -p /work/meta /work/steps "$TYPING_DIR" || die "mkdir in the runner failed"
  runner_put "$dir/copy-meta.json" "/work/meta/$name.json"

  endpoints "step-$name"
  local step_seconds=$((30 + $(duration_seconds "$duration") + 20))
  OPEN_DOCS_PROJECT=$DRIVE_PROJECT OPEN_DOCS_SECONDS=$((step_seconds + DRIVE_BESIDE_EXTRA_SECONDS))
  run_in_runner "$name" "$dir" "step-$name" $((step_seconds + RUNNER_RUN_SLACK_SECONDS)) \
    /work/loadgen run -allow-foreign -name "$name" -out "/work/steps/$name" \
    -seed /work/seed.json -copy-meta "/work/meta/$name.json" -build-commit "$(state .dispatch_commit)" \
    -events "$events" -sessions "$sessions" -requests "$requests" -duration "$duration" \
    -warmup "$warmup" -grace 20s -rng-seed "$rng_seed" -heap-samples "${scheduled[@]}" "${ENDPOINTS[@]}"
  note "step $name done: $dir"
}

runner_step_remove() {
  local name=$1 src="/work/steps/$1"
  runner_exec rm -rf "$src" "/work/meta/$name.json" || {
    note "step $name: removing the step's files from the runner failed; they stay at $src"
    return 1
  }
}

runner_heap_note() {
  note "step $1: $3"
  printf '%s\n' "$3" >"$2/heap-missing.txt"
}

runner_copy_back() {
  local name=$1 dir=$2 src="/work/steps/$1" try scratch copied has got kept
  for try in 1 2; do
    scratch=$(mktemp -d "$dir/.copy-back.XXXXXX") || return 1
    copied=no
    if kube exec runner -c runner -- tar -C "$src" --exclude=./heap.txt -czf - . | tar -C "$scratch" -xzf - &&
      find "$scratch" -mindepth 1 -maxdepth 1 -exec mv -f -t "$dir" -- {} +; then
      copied=yes
    fi
    rm -rf -- "$scratch"
    [ "$copied" = no ] || break
    ((try < 2)) || return 1
    note "step $name: copying $src back failed (try $try of 2); retrying"
  done
  # shellcheck disable=SC2016 # expanded by the runner's sh
  has=$(kube_read exec runner -c runner -- sh -c 'if test -f "$1"; then echo yes; else echo no; fi' sh "$src/heap.txt") || {
    runner_heap_note "$name" "$dir" "could not read whether $src/heap.txt exists; the rest of the step is here, and codepaths shows - for the MemStats rows. Nothing of the step was removed from the runner."
    return 0
  }
  if [ "$has" = yes ]; then
    got=no
    for try in 1 2; do
      if kube exec runner -c runner -- gzip -1 -c "$src/heap.txt" | gzip -d >"$dir/heap.txt.part" &&
        mv -- "$dir/heap.txt.part" "$dir/heap.txt"; then
        got=yes
        break
      fi
      rm -f -- "$dir/heap.txt.part"
      note "step $name: copying $src/heap.txt back failed (try $try of 2)"
    done
    if [ "$got" = no ]; then
      kept="heap.txt (the step-end heap profile in text) was not copied back; it stays in the runner at $src/heap.txt; every other file of the step is here"
      # shellcheck disable=SC2016 # expanded by the runner's sh
      if runner_exec sh -c 'rm -f "/work/meta/$1.json" &&
        find "/work/steps/$1" -mindepth 1 -maxdepth 1 ! -name heap.txt -exec rm -rf -- {} +' sh "$name"; then
        runner_heap_note "$name" "$dir" "$kept and was removed from the runner, and codepaths shows - for the MemStats rows."
      else
        runner_heap_note "$name" "$dir" "$kept; removing them from the runner failed, so they stay at $src, and codepaths shows - for the MemStats rows."
      fi
      return 0
    fi
  fi
  runner_step_remove "$name" || true
  return 0
}

step_at_exit() {
  pg_disk_watch_stop
  typing_stop_at_exit
  drive_at_exit
}

run_in_runner() {
  local name=$1 dir=$2 job=$3 seconds=$4 started rc readings=$2/.pg-disk.jsonl
  local shell_pid=$BASHPID shell_start
  shell_start=$(proc_start "$shell_pid")
  shift 4
  trap step_at_exit EXIT
  pg_disk_sample "$readings" || true
  if pg_disk_low; then
    record_failure "$dir" pg_disk postgres "$(pg_disk_detail); the step sent no load, so Postgres keeps the room it has left"
    pg_disk_write "$dir" "$readings"
    return 1
  fi
  pg_stats "$dir/pg-stats-before.json"
  started=$(utc_now)
  drive_beside_start "$name" "$dir" || {
    pg_disk_write "$dir" "$readings"
    return 1
  }
  typing_start "$name" "$dir" "$seconds"
  runner_start -c "$JOB_SECRETS" "$job" "$@"
  pg_disk_watch "$name" "$dir" "$job" "$readings" "$shell_pid" "$shell_start" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=$name
  rc=$(runner_wait "$job" "$seconds" "$dir" "$shell_pid" "$shell_start")
  pg_disk_watch_stop
  drive_beside_stop "$name"
  pg_disk_sample "$readings" || true
  pg_disk_write "$dir" "$readings"
  pg_stats "$dir/pg-stats-after.json"
  [ ! -f "$dir/$job.log" ] || mv -- "$dir/$job.log" "$dir/loadgen.out"
  runner_copy_back "$name" "$dir" ||
    record_failure "$dir" copy_back "" "copying /work/steps/$name back from the runner failed, so the step's files are missing here; they stay in the runner at /work/steps/$name"

  container_snapshot "$dir/containers-after.tsv"
  crash_check "$dir/containers-before.tsv" "$dir/containers-after.tsv" "$dir"
  save_pod_logs "$dir" "$started"
  [ "$rc" = 0 ] || record_failure "$dir" loadgen_exit "" "loadgen run ended with exit status $rc (see run.log and loadgen.out)"
  go_on "step $name: the stored-order check" stored_order_check "$name" "$dir"
  go_on "step $name: stopping browser typing" typing_stop "$name" "$dir"
  go_on "step $name: the open-documents drive's verdict" drive_beside_verdict "$name" "$dir"
  loadgen_local cgroup-merge "$dir" "$RUN_DIR/cgroup.jsonl" || note "step $name: loadgen cgroup-merge failed"
  loadgen_local tables "$dir" || note "step $name: loadgen tables failed"
}

isolated() {
  set +e
  (
    set -e
    "$@"
  )
  ISOLATED_RC=$?
  set -e
}

go_on() {
  local what=$1
  shift
  isolated "$@"
  ((ISOLATED_RC == 0)) || note "$what did not complete (exit $ISOLATED_RC); the run goes on"
}

run_step_logged() { go_on "step $1" run_step "$@"; }

run_series() {
  local duration=$1 f
  for f in 1 2 3 5 7 10; do
    run_step_logged "${f}x" "$f" "$duration" false series
  done
  run_step_logged 10x-reads 10 "$duration" true series
}

phase_dirs() {
  local p name
  DIRS=()
  for p in "$@"; do
    [ -f "$RUN_DIR/phases/$p" ] || continue
    while read -r name; do
      if [ -d "$RUN_DIR/steps/$name" ]; then DIRS+=("$RUN_DIR/steps/$name"); fi
    done <"$RUN_DIR/phases/$p"
  done
}

steps_in_run_order() {
  local d key
  DIRS=()
  while IFS=$'\t' read -r key d; do
    DIRS+=("$d")
  done < <(
    for d in "$RUN_DIR"/steps/*/; do
      [ -d "$d" ] || continue
      d=${d%/}
      key=$(jq -r '.start // empty' "$d/meta.json" 2>/dev/null || true)
      [ -n "$key" ] || key=$(jq -r '.started // empty' "$d/reset.json" 2>/dev/null || true)
      printf '%s\t%s\n' "${key:-~}" "$d"
    done | sort
  )
}

refine_run() {
  local duration=$1 f factors=()
  while :; do
    phase_dirs series refinement
    ((${#DIRS[@]})) || die "refinement: no step of the series has a directory, so there is nothing to refine"
    loadgen_local curves -out "$RUN_DIR/curves" "${DIRS[@]}" || die "refinement: loadgen curves failed"
    [ -f "$RUN_DIR/curves/refine.txt" ] || die "refinement: loadgen curves wrote no $RUN_DIR/curves/refine.txt"
    mapfile -t factors < <(grep -v '^[[:space:]]*$' "$RUN_DIR/curves/refine.txt")
    ((${#factors[@]})) || break
    note "refinement: refine.txt names the factors ${factors[*]}"
    for f in "${factors[@]}"; do
      valid factor "$f" || die "refinement: refine.txt line '$f' is not a factor"
      [ ! -e "$RUN_DIR/steps/${f}x" ] || die "refinement: refine.txt names factor $f again, but step ${f}x has run; stopping"
      run_step_logged "${f}x" "$f" "$duration" false refinement
      [ -d "$RUN_DIR/steps/${f}x" ] || die "refinement: step ${f}x did not start; stopping"
    done
  done
  phase_dirs refinement
  note "refinement done: refine.txt is empty; refinement steps run: ${#DIRS[@]}; $RUN_DIR/curves/KNEES.md names the knees"
}

resize_postgres() {
  local cpu=$1 gi=$2 tier got want
  tier=$(pg_tier "$cpu" "$gi")
  # shellcheck disable=SC2016 # $tier is jq's variable
  state_set '.postgres = $tier + {volume: .postgres.volume}' --argjson tier "$tier"
  stop_copy
  apply_manifest postgres.yaml
  kube_for 960 rollout status statefulset/postgres --timeout=900s >/dev/null ||
    die "the Postgres StatefulSet did not roll out within 15 min"
  kube_for 960 wait --for=condition=Ready pod/postgres-0 --timeout=900s >/dev/null ||
    die "postgres-0 was not ready within 15 min"
  want="$((cpu * 100000)) 100000"
  got=$(kube_read exec postgres-0 -c postgres -- cat /sys/fs/cgroup/cpu.max) || die "reading postgres-0's cpu.max failed"
  [ "$got" = "$want" ] || die "postgres-0's cpu.max reads '$got', not '$want'"
  save_pg_settings "$RUN_DIR/postgres-settings.txt"
  note "Postgres at $(state .postgres.tier): cpu.max $got; SHOW ALL in $RUN_DIR/postgres-settings.txt"
}


replay_manifest_valid() {
  [ -f "$1" ] || die "no replay manifest at $1"
  [ "$(jq -r .schema "$1" 2>/dev/null)" = 1 ] || die "$1 is not a schema 1 replay manifest"
}

replay_seed_refusal() {
  if [ "$(jq '.seed == null' "$1")" = true ]; then
    printf "the manifest %s names no seed (seed is null): INFRA-639's seed is not uploaded yet\n" "${1##*/}"
    return 0
  fi
  jq -r '.seed.check as $c | if ($c | type) != "object" then "the manifest'"'"'s seed has no check"
    else [(if $c.passed != true then "check.passed is \($c.passed)" else empty end),
      (if $c.version_size_mismatches != 0 then "version_size_mismatches is \($c.version_size_mismatches)" else empty end),
      (if $c.anchors_outside_logged_block != 0 then "anchors_outside_logged_block is \($c.anchors_outside_logged_block)" else empty end)]
      | if length == 0 then empty else "the seed check failed: \(join(", "))" end end' "$1"
}

replay_checksum() {
  local out input
  input=$(credentials) || return 1
  endpoints replay-checksum
  # shellcheck disable=SC2016 # expanded by the runner's sh
  out=$(runner_exec -t 1800 -i sh -c 'secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; '"$RUNNER_SECRETS_CLEANUP"'"$@"' \
    sh "$JOB_SECRETS" /work/loadgen replay-checksum -allow-foreign "${ENDPOINTS[@]}" -db "$1" <<<"$input") || return 1
  jq -ce . <<<"$out"
}

# shellcheck disable=SC2016 # jq's variables
QUIET_JQ='def secs: (sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) + ((capture("\\.(?<f>[0-9]+)Z$").f // "0") | "0." + . | tonumber);
  [inputs | fromjson? | objects | select(.role == "dispatch" and .pod == $pod and .error == "" and .usage_usec != null)
    | {t: (.at | secs), u: .usage_usec} | select(.t >= $since)] | sort_by(.t)
  | (last // empty) as $l | (map(select(.t <= $l.t - 30)) | last // empty) as $f
  | map(select(.t >= $f.t)) as $s
  | if any(range(1; $s | length); $s[.].u < $s[. - 1].u) then empty else ($l.u - $f.u) / 1e6 / ($l.t - $f.t) end'

wait_dispatch_quiet() {
  local since=$EPOCHSECONDS pod cores=""
  local deadline=$((since + 900)) logged=$since
  pod=$(find_pod dispatch) || die "kubectl could not list the Dispatch pod"
  [ -n "$pod" ] || die "no running Dispatch pod for the quiet check"
  note "waiting for Dispatch ($pod) to idle below 0.05 cores over 30 s in the sampler's cgroup reads"
  while :; do
    cores=$(tail -n 2000 -- "$RUN_DIR/cgroup.jsonl" 2>/dev/null | jq -nRr --arg pod "$pod" --argjson since "$since" "$QUIET_JQ") || cores=""
    if [ -n "$cores" ] && awk -v c="$cores" 'BEGIN { exit !(c < 0.05) }'; then break; fi
    ((EPOCHSECONDS < deadline)) || die "Dispatch did not idle below 0.05 cores over 30 s within 900 s (last: ${cores:-no 30 s span of good reads})"
    if ((EPOCHSECONDS - logged >= 30)); then
      note "Dispatch: ${cores:-no 30 s span of good reads yet} cores over the last 30 s; waiting"
      logged=$EPOCHSECONDS
    fi
    sleep 5
  done
  QUIET_SECONDS=$((EPOCHSECONDS - since))
  note "Dispatch is quiet: $cores cores over 30 s, after $QUIET_SECONDS s"
}

wait_block_index() {
  local db=$1 skip='' counts='' pending started=$EPOCHSECONDS logged=$EPOCHSECONDS
  BLOCK_INDEX_EXCLUDED=null
  if pg_has_table "$db" document_block_versions; then
    skip=$(replay_block_index_skip "$2")
    if [ -n "$skip" ]; then
      BLOCK_INDEX_EXCLUDED=$(jq -cn --arg seed "$2" '{seed_dump_sha256: $seed, artifact_ids: $ARGS.positional}' \
        --args "${REPLAY_UNINDEXABLE_ARTIFACTS[@]}")
      note "seed dump $2: the block-index wait leaves out its unindexable documents ${REPLAY_UNINDEXABLE_ARTIFACTS[*]}"
    fi
    counts="(select count(*) from document_block_versions where version is null$skip)"
  fi
  if pg_has_table "$db" refs_forms_owed; then counts="${counts:+$counts+}(select count(*) from refs_forms_owed where kind not in ('artifact', 'message'))"; fi
  if [ -z "$counts" ]; then
    note "database $db has no block-index backfill tables"
    return 0
  fi
  note "waiting for Dispatch's block-index backfill in $db (at most 3600 s)"
  while :; do
    pending=$(psql_at "$db" "select $counts") || die "counting the block-index entries owed in $db failed"
    [ "$pending" != 0 ] || break
    ((EPOCHSECONDS - started < 3600)) || die "Dispatch still owes $pending block-index entries after 3600 s"
    if ((EPOCHSECONDS - logged >= 30)); then
      note "block-index backfill: $pending entries owed after $((EPOCHSECONDS - started)) s"
      logged=$EPOCHSECONDS
    fi
    sleep 2
  done
  note "block-index backfill done after $((EPOCHSECONDS - started)) s"
}

replay_prepare_start_dispatch() {
  local seconds=$1 deadline n
  dispatch_migrate "$(state .images.dispatch)"
  n=$(dispatch_replicas)
  copy_is_ours "deployment dispatch" ||
    die "refusing to scale deployment dispatch to $n in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  kube scale deployment dispatch --replicas "$n" >/dev/null || die "kubectl could not scale deployment dispatch to $n"
  deadline=$(($(now) + seconds))
  while :; do
    if kube rollout status deployment/dispatch --timeout=5s >/dev/null 2>&1; then
      return 0
    fi
    (($(now) < deadline)) ||
      die "deployment dispatch was not ready within $seconds s (kubectl -n $NS describe deployment dispatch says why)"
    sleep 3
  done
}

replay_prepare_move_ids() {
  local old sql gone left
  old=$(psql_at dispatch "select to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null") ||
    die "replay-prepare: reading where the restored seed keeps its id map failed"
  [ "$old" = t ] || return 0
  sql='begin; alter table loadtest.replay_ids set schema public; alter table public.replay_ids rename to loadtest_replay_ids;'
  sql+=' alter table loadtest.replay_anchors set schema public; alter table public.replay_anchors rename to loadtest_replay_anchors;'
  # shellcheck disable=SC2016 # SQL's dollar quotes
  sql+=' do $$ begin drop schema loadtest; exception when dependent_objects_still_exist then null; end $$; commit'
  psql_write dispatch "$sql" >/dev/null ||
    die "replay-prepare: moving the seed's loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors failed"
  gone=$(psql_at dispatch "select to_regnamespace('loadtest') is null") ||
    die "replay-prepare: reading whether the schema loadtest is left failed"
  left='kept the schema loadtest, which holds other objects'
  [ "$gone" != t ] || left='dropped the schema loadtest, which held nothing else'
  note "replay-prepare: moved the seed's loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors, the names loadgen reads (the seed is older than their move into public), and $left"
}

replay_prepare_run() {
  local manifest=$1 from_dir=$2 rdir=$RUN_DIR/replay rec=$RUN_DIR/replay-prepared.json
  local dump_sha t0 total0=$EPOCHREALTIME
  local build_versions
  build_versions=$(commit_migration_versions "$REPO_DIR" "$(state .dispatch_commit)")
  seed_reuse_check "$build_versions" "$(jq -er .seed.migration "$manifest")" "manifest $manifest" manifest
  dump_sha=$(jq -er .seed.dump_sha256 "$manifest")
  cp -- "$manifest" "$RUN_DIR/replay-manifest.json"
  if [ -f "$rec" ] && [ "$(jq -r .seed_dump_sha256 "$rec")" = "$dump_sha" ] && db_exists "$REPLAY_TEMPLATE"; then
    seed_template_check psql_at "$REPLAY_TEMPLATE" "$build_versions"
    note "replay-prepare: the template $REPLAY_TEMPLATE of seed dump $dump_sha exists ($rec); reused"
    return 0
  fi
  ensure_daemons

  local s_inputs s_stream s_restore s_migrate s_backfill s_vacuum s_checksum bundle_meta_sha seed_parts
  t0=$EPOCHREALTIME
  replay_get_bundle "$manifest" "$rdir" "$from_dir" loadgen_local
  bundle_meta_sha=$(jq -r '.bundle_meta_sha256 // ""' <<<"$REPLAY_BUNDLE_VERIFIED")
  replay_fetch_parts "$manifest" seed "$rdir/parts" "$from_dir"
  seed_parts=("${REPLAY_PARTS[@]}")
  s_inputs=$(elapsed_since "$t0")

  rm -f -- "$rec"
  stop_copy
  psql_write postgres "drop database if exists $REPLAY_TEMPLATE with (force)" >/dev/null || die "drop database $REPLAY_TEMPLATE failed"
  psql_write postgres 'drop database if exists dispatch with (force)' >/dev/null || die "drop database dispatch failed"
  psql_write postgres 'create database dispatch' >/dev/null || die "create database dispatch failed"
  t0=$EPOCHREALTIME
  note "streaming the seed dump (sha256 $dump_sha) into postgres-0:$REPLAY_POD_DUMP"
  # shellcheck disable=SC2016 # expanded by the pod's sh
  cat -- "${seed_parts[@]}" | postgres_exec -t 3600 -i sh -c 'cat >"$1"' sh "$REPLAY_POD_DUMP" ||
    die "streaming the seed dump into the Postgres pod failed"
  local got
  got=$(kube_for 900 exec postgres-0 -c postgres -- sha256sum "$REPLAY_POD_DUMP" | cut -d' ' -f1)
  [ "$got" = "$dump_sha" ] || die "the dump in the Postgres pod has sha256 '$got', not the manifest's $dump_sha"
  s_stream=$(elapsed_since "$t0")
  t0=$EPOCHREALTIME
  local log=$RUN_DIR/logs/replay-restore.log
  note "pg_restore --no-owner --no-privileges -j 8 of the seed dump into database dispatch; log $log"
  if ! postgres_exec -t 7200 pg_restore --no-owner --no-privileges -j 8 -U dispatch -d dispatch "$REPLAY_POD_DUMP" >"$log" 2>&1; then
    postgres_exec rm -f "$REPLAY_POD_DUMP" >/dev/null ||
      note "removing $REPLAY_POD_DUMP from the Postgres pod failed too; it stays there"
    tail -n 20 -- "$log" >&2 || true
    die "pg_restore of the replay seed failed; see $log"
  fi
  postgres_exec rm -f "$REPLAY_POD_DUMP" ||
    die "removing $REPLAY_POD_DUMP from the Postgres pod failed"
  local before want_before
  before=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the restored seed's migration failed"
  want_before=$(jq -r .seed.migration "$manifest")
  [ "$before" = "$want_before" ] || die "the restored seed is at migration $before, the manifest says $want_before"
  seed_template_check psql_at dispatch "$build_versions"
  replay_prepare_move_ids
  s_restore=$(elapsed_since "$t0")

  t0=$EPOCHREALTIME
  nats_purge
  nats_provision
  scale_to listener 1
  wait_notification_stream
  note "starting Dispatch at $(state .dispatch_commit) on the seed (migration $before); the Job migrate migrates it forward first"
  replay_prepare_start_dispatch 1800
  wait_dispatch_healthy 1800
  check_stream_replicas
  local schema
  schema=$(jq -r '.schema_version // empty' <<<"$HEALTHZ")
  [[ $schema =~ ^[0-9]+$ ]] || die "Dispatch's /healthz reports no schema_version: $HEALTHZ"
  s_migrate=$(elapsed_since "$t0")
  t0=$EPOCHREALTIME
  wait_block_index dispatch "$dump_sha"
  s_backfill=$(elapsed_since "$t0")
  wait_dispatch_quiet
  stop_copy

  t0=$EPOCHREALTIME
  psql_write dispatch 'vacuum analyze' >/dev/null || die "vacuum analyze of database dispatch failed"
  s_vacuum=$(elapsed_since "$t0")
  local after checksum
  after=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the migrated seed's migration failed"
  t0=$EPOCHREALTIME
  put_loadgen
  checksum=$(replay_checksum dispatch) || die "loadgen replay-checksum of the restored template failed"
  s_checksum=$(elapsed_since "$t0")
  psql_write postgres "alter database dispatch rename to $REPLAY_TEMPLATE" >/dev/null || die "renaming dispatch to $REPLAY_TEMPLATE failed"
  jq -n --arg template "$REPLAY_TEMPLATE" --arg manifest "${manifest##*/}" --arg dump "$dump_sha" \
    --arg tar "$(jq -r .bundle.tar_zst_sha256 "$manifest")" --arg meta "$bundle_meta_sha" \
    --arg commit "$(state .dispatch_commit)" --arg image "$(state .images.dispatch)" \
    --argjson before "$before" --argjson after "$after" --argjson schema "$schema" --argjson checksum "$checksum" \
    --arg pg "$(psql_at postgres 'select version()')" --arg at "$(utc_now)" \
    --argjson inputs "$s_inputs" --argjson stream "$s_stream" --argjson restore "$s_restore" \
    --argjson migrate "$s_migrate" --argjson backfill "$s_backfill" --argjson quiet "$QUIET_SECONDS" \
    --argjson vacuum "$s_vacuum" --argjson csum "$s_checksum" --argjson total "$(elapsed_since "$total0")" \
    --argjson excluded "$BLOCK_INDEX_EXCLUDED" \
    '{template: $template, manifest: $manifest, seed_dump_sha256: $dump, bundle_tar_zst_sha256: $tar,
      bundle_meta_sha256: $meta, dispatch_commit: $commit, dispatch_image: $image,
      migration_before: $before, migration_after: $after, schema_version: $schema, checksum: $checksum,
      postgres_version: $pg, prepared_at: $at, block_index_excluded: $excluded,
      seconds: {inputs: $inputs, stream: $stream, restore: $restore, migrate: $migrate, backfill: $backfill,
        quiet: $quiet, vacuum: $vacuum, checksum: $csum, total: $total}}' >"$rec"
  note "replay-prepare done: template $REPLAY_TEMPLATE; $(jq -c '{migration_before, migration_after, schema_version, checksum, seconds}' "$rec")"
}

replay_residual_notes() {
  cat -- "$1" || return 1
  { if [ -f "$2" ]; then cat -- "$2"; else echo null; fi; } | jq -r '
    def count: if type == "number" then tostring else "not recorded" end;
    (try .seed.check catch null) as $c
    | (if ($c | type) == "object" then $c else {} end) as $c
    | (if ($c.anchor_rules | type) == "object" then $c.anchor_rules else {} end) as $r
    | [$r.logged_quote, $r.in_logged_block, $r.nearest_surviving_block] as $n
    | (if all($n[]; type == "number") then
        ($n | add) as $sum
        | if $sum == 0 then "0 (none placed approximately)"
          else (($n[2] * 1000 / $sum) | round) as $t | "\($sum) (\($t / 10 | floor).\($t % 10)% placed approximately)" end
      else "not recorded (share placed approximately not recorded)" end) as $of
    | "- Anchors by placement rule (seed check): \($n[0] | count) on the logged quote, \($n[1] | count) on a sentence in the logged block, \($n[2] | count) on the nearest surviving block, of \($of).",
      "- Seed versions with the size change'"'"'s sign flipped (seed check): \($c.sign_flipped | count)."'
}

replay_codepaths() {
  local notes=$RUN_DIR/replay-residual.md
  replay_residual_notes "$here/replay-residual.md" "$RUN_DIR/replay-manifest.json" >"$notes" || return 1
  loadgen_local codepaths -step "$1" -out "$1" -heap-start "$1/heap-start.pprof" -heap-end "$1/heap-end.pprof" \
    -outage-cores "$OUTAGE_CORES" -outage-memory "$OUTAGE_MEMORY_GIB" -residual-notes "$notes" -window-offset "$2"
}

run_replay() {
  local name=$1 from=$2 to=$3 phase=$4 window
  valid step "$name" || die "step name '$name' may hold only letters, digits, '.', '_' and '-'"
  valid offset "$from" || die "--from '$from' is not 0 or a whole number of s, m or h"
  valid duration "$to" || die "--to '$to' is not a whole number of s, m or h"
  window=$(($(duration_seconds "$to") - $(duration_seconds "$from")))
  ((window > 0)) || die "--to $to is not after --from $from"
  local dir=$RUN_DIR/steps/$name rec=$RUN_DIR/replay-prepared.json
  [ ! -e "$dir" ] || die "$dir exists: name another step, or remove it"
  { [ -f "$rec" ] && [ -f "$RUN_DIR/replay/bundle/bundle.meta.json" ]; } || die "no prepared replay ($rec and the bundle): cluster.sh replay-prepare first"
  seed_template_check psql_at "$REPLAY_TEMPLATE" "$(commit_migration_versions "$REPO_DIR" "$(state .dispatch_commit)")"
  if [ -n "$OPEN_DOCS" ]; then
    OPEN_DOCS_PROJECT=$(jq -r '.project // empty' "$RUN_DIR/replay/bundle/state.json" 2>/dev/null || true)
    valid project "$OPEN_DOCS_PROJECT" ||
      die "replay $name: --open-docs seeds the drive into the replay bundle's project, and $RUN_DIR/replay/bundle/state.json names none"
    OPEN_DOCS_SECONDS=$((30 + window + 20 + DRIVE_BESIDE_EXTRA_SECONDS))
  fi
  ensure_daemons
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/$phase"
  note "replay $name: LINUX's write log from $from to $to after 22:55 at rate 1, on Postgres $(state .postgres.tier)"

  put_loadgen
  reset_copy "$dir/reset.json" "$REPLAY_TEMPLATE"
  container_snapshot "$dir/containers-before.tsv"
  write_copy_meta "$dir/copy-meta.json" "$dir" "$phase" false
  cp -- "$rec" "$dir/replay-prepared.json"
  if [ -n "$TYPING" ]; then
    local ids=$RUN_DIR/tmp/replay-ids-$name.txt
    typing_replay_ids "$ids" || die "replay $name: reading public.loadtest_replay_ids for browser typing failed"
    mapfile -t TYPING_LIST < <(typing_docs_replay "$RUN_DIR/replay/bundle" "$(duration_seconds "$from")" "$(duration_seconds "$to")" "$TYPING_DOCS" "$ids")
    rm -f -- "$ids"
    typing_chosen "$name"
  fi
  jq -n --slurpfile p "$rec" --slurpfile r "$dir/reset.json" \
    '{template: $r[0].template, seed_dump_sha256: $p[0].seed_dump_sha256, checksum: $r[0].checksum,
      migration: $p[0].migration_after, prepared: $p[0], reset_at: $r[0].ended}' >"$dir/last-reset.json"
  jq -n --slurpfile p "$rec" '{dispatch_commit: $p[0].dispatch_commit, dispatch_image: $p[0].dispatch_image,
    newest_migration: $p[0].schema_version}' >"$dir/envoy-dispatch.json"
  # shellcheck disable=SC2016 # $1 is expanded by the runner's sh
  runner_exec sh -c 'rm -rf /work/bundle /work/root && mkdir -p /work/meta /work/steps /work/root/replay /work/root/bin "$1"' sh "$TYPING_DIR" ||
    die "replay $name: preparing the runner's directories failed"
  tar -C "$RUN_DIR/replay" -cf - bundle | runner_exec -t 900 -i tar -C /work -xf - ||
    die "copying the bundle into the runner failed"
  kube exec runner -c runner -- /work/loadgen replay-verify-bundle -dir /work/bundle >/dev/null ||
    die "the bundle copied into the runner does not verify"
  runner_put "$dir/last-reset.json" /work/root/replay/last-reset.json
  runner_put "$dir/envoy-dispatch.json" /work/root/bin/envoy-dispatch.json
  runner_put "$dir/copy-meta.json" "/work/meta/$name.json"
  local dpod cmax gomaxprocs
  dpod=$(find_pod dispatch) || die "kubectl could not list the Dispatch pod"
  cmax=$(kube_read exec "$dpod" -c envoy-dispatch -- cat /sys/fs/cgroup/cpu.max) || die "reading Dispatch's cpu.max failed"
  [[ $cmax =~ ^([0-9]+)\ ([0-9]+)$ ]] || die "Dispatch's cpu.max reads '$cmax': no CPU limit, so its GOMAXPROCS is not known"
  gomaxprocs=$(((BASH_REMATCH[1] + BASH_REMATCH[2] - 1) / BASH_REMATCH[2]))

  endpoints "replay-$name"
  run_in_runner "$name" "$dir" "replay-$name" $((30 + window + 300 + RUNNER_RUN_SLACK_SECONDS)) \
    env LOADTEST_ROOT=/work/root "LOADTEST_GOMAXPROCS=$gomaxprocs" \
    /work/loadgen run -allow-foreign -source replay -name "$name" -out "/work/steps/$name" \
    -events 0 -requests 0 -replay-inputs /work/bundle -replay-rate 1 -replay-from "$from" -replay-to "$to" \
    -rng-seed 1 -warmup 30s -copy-meta "/work/meta/$name.json" -build-commit "$(state .dispatch_commit)" "${ENDPOINTS[@]}"
  replay_codepaths "$dir" "$from" || note "replay $name: loadgen codepaths failed"
  note "replay $name done: $dir"
}

run_replay_logged() { go_on "replay $1" run_replay "$@"; }


ZSTD_WHEEL=zstandard==0.23.0
ZSTD_FETCH_SECONDS=60
zstd_compress() {
  local rc=0 why
  timeout "$ZSTD_FETCH_SECONDS" uv run -q --with "$ZSTD_WHEEL" --no-project python3 -c 'import zstandard' </dev/null >&2 || rc=$?
  if ((rc != 0)); then
    case $rc in
      124) why="it did not end within $ZSTD_FETCH_SECONDS s" ;;
      125) why="timeout failed (exit 125, its words above)" ;;
      126 | 127) why="uv could not be run (exit $rc, the words above say why)" ;;
      *) why="uv exited $rc (its words above)" ;;
    esac
    note "fetching $ZSTD_WHEEL into uv's cache failed: $why"
    return 1
  fi
  uv run -q --offline --with "$ZSTD_WHEEL" --no-project python3 -c \
    'import sys, zstandard; zstandard.ZstdCompressor(level=19, threads=-1).copy_stream(sys.stdin.buffer, sys.stdout.buffer)'
}

pack_tar() {
  local name=$1 issue=$2 stamp=$3 dir=$4 up=$RUN_DIR/upload base part
  shift 4
  mkdir -p -- "$up"
  base=$up/cluster-load-test-$RUN-raw-$name.tar.zst.part
  if [ -z "$stamp" ] || ! cmp -s -- "$stamp" "$up/$name.packed"; then
    rm -f -- "$base"[0-9][0-9] "$up/$name.uploaded" "$up/$name.packed"
    tar -C "$dir" --exclude=stored-order-evidence -cf - "$@" | zstd_compress | split -b 24000000 -d -a 2 - "$base" ||
      die "packing phase $name failed"
    if [ -n "$stamp" ]; then cp -- "$stamp" "$up/$name.packed"; else : >"$up/$name.packed"; fi
    note "phase $name packed: $(printf '%s ' "$base"[0-9][0-9])"
  fi
  if [ -n "$issue" ] && [ ! -f "$up/$name.uploaded" ]; then
    for part in "$base"[0-9][0-9]; do
      dispatch artifact --issue "$issue" --name "${part##*/}" --path "$part" --force >/dev/null ||
        die "dispatch artifact of ${part##*/} to $issue failed"
    done
    : >"$up/$name.uploaded"
    note "phase $name uploaded to $issue"
  fi
}

pack_phase() {
  phase_dirs "$1"
  ((${#DIRS[@]})) || return 0
  pack_tar "$1" "${2:-}" "$RUN_DIR/phases/$1" "$RUN_DIR/steps" "${DIRS[@]##*/}"
}

pack_results() {
  local paths=() f
  [ ! -d "$RUN_DIR/curves" ] || paths+=(curves)
  [ ! -f "$RUN_DIR/TABLES.md" ] || paths+=(TABLES.md)
  [ ! -f "$RUN_DIR/STORED-ORDER.md" ] || paths+=(STORED-ORDER.md)
  for f in "$RUN_DIR"/steps/*/CODEPATHS.md "$RUN_DIR"/steps/*/codepaths.json; do
    if [ -f "$f" ]; then paths+=("${f#"$RUN_DIR"/}"); fi
  done
  ((${#paths[@]})) || return 0
  pack_tar results "${1:-}" "" "$RUN_DIR" "${paths[@]}"
}

collect_run() {
  local issue=${1:-} ran=() names=() curve_dirs=() replays=" " drives=" " d p rc=0
  [ ! -f "$RUN_DIR/phases/replay" ] || replays+="$(tr '\n' ' ' <"$RUN_DIR/phases/replay")"
  [ ! -f "$RUN_DIR/phases/open-docs" ] || drives+="$(tr '\n' ' ' <"$RUN_DIR/phases/open-docs")"
  steps_in_run_order
  for d in "${DIRS[@]}"; do
    if [ -f "$d/summary.json" ]; then ran+=("$d") names+=("${d##*/}"); fi
    if [[ $replays != *" ${d##*/} "* && $drives != *" ${d##*/} "* ]] && [ ! -f "$d/browsertype.json" ] && [ ! -f "$d/open-docs.json" ]; then
      curve_dirs+=("$d")
    fi
  done
  if stored_order_table "${DIRS[@]}"; then
    note "wrote $RUN_DIR/STORED-ORDER.md over ${#DIRS[@]} steps, in the order they ran"
  else
    note "writing $RUN_DIR/STORED-ORDER.md failed"
    rc=1
  fi
  if ((${#ran[@]})); then
    if loadgen_local tables -tops=false -out "$RUN_DIR/TABLES.md" "${ran[@]}"; then
      note "wrote $RUN_DIR/TABLES.md over ${#ran[@]} steps, in the order they ran: ${names[*]}"
    else
      note "loadgen tables across the steps failed"
      rc=1
    fi
  else
    note "no step directory holds summary.json; no TABLES.md"
  fi
  if ((${#curve_dirs[@]})); then
    if loadgen_local curves -out "$RUN_DIR/curves" "${curve_dirs[@]}"; then
      note "wrote $RUN_DIR/curves over ${#curve_dirs[@]} step directories"
    else
      note "loadgen curves over the step directories failed"
      rc=1
    fi
  else
    note "no step directory outside the replay; no curves"
  fi
  for d in "${ran[@]}"; do
    if [[ $replays == *" ${d##*/} "* ]]; then
      replay_codepaths "$d" "$(jq -r '.replay.inputs.from_s // 0' "$d/summary.json")s"
    else
      loadgen_local codepaths -step "$d" -out "$d"
    fi || {
      note "step ${d##*/}: loadgen codepaths failed"
      rc=1
    }
  done
  for p in "$RUN_DIR"/phases/*; do
    if [ -f "$p" ]; then pack_phase "${p##*/}" "$issue"; fi
  done
  pack_results "$issue"
  ((rc == 0)) || note "collect: a command failed (above); every other output was written"
  return "$rc"
}


down_run() {
  local name deadline listing
  if [ -d "$RUN_DIR" ]; then
    rm -f -- "$RUN_DIR/hold-until"
    if pid_ns_foreign; then
      note "down: run $RUN was started in PID namespace $PID_NS_RECORDED, not this one ($PID_NS_HERE), so this command can stop no daemon of it: it drops their pidfiles here, and they stop on their own, the heartbeat once the lock below is gone and the sampler once that heartbeat is."
      rm -f -- "$RUN_DIR/heartbeat.pid" "$RUN_DIR/sampler.pid"
    else
      for name in sampler heartbeat; do stop_daemon "$name"; done
    fi
  fi
  kube delete "$DELETE_KINDS" -l "$RUN_LABEL=$RUN" --ignore-not-found --wait=false >/dev/null ||
    die "kubectl delete of run $RUN's objects failed"
  deadline=$((EPOCHSECONDS + 900))
  while :; do
    listing=$(kube get "$COPY_KINDS" -l "$RUN_LABEL=$RUN" -o name) || listing="(kubectl get failed)"
    [ -n "$listing" ] || break
    ((EPOCHSECONDS < deadline)) || die "15 min after the delete, run $RUN still has: $(tr '\n' ' ' <<<"$listing")"
    sleep 5
  done
  printf '$ kubectl -n %s get %s -l %s=%s\n' "$NS" "$COPY_KINDS" "$RUN_LABEL" "$RUN"
  kube get "$COPY_KINDS" -l "$RUN_LABEL=$RUN" 2>&1
}


cmd_up() {
  parse "namespace storage-class dispatch-commit pg-major production-repo pg-volume dispatch-memory dispatch-replicas listener-image stored-order-source stored-order-checker-commit browsertype-commit" "attribute-spend" "$@"
  positional 0 "no positional arguments"
  trap up_exit EXIT
  up_run
  trap - EXIT
}

up_exit() {
  local rc=$?
  checker_tmp_remove
  if ((rc != 0)) && [ -n "${RUN_TAKEN:-}" ]; then
    note "up failed after it took the lock for run $RUN; cluster.sh down --namespace $NS --run $RUN removes what it made"
  fi
}

up_session() {
  local name
  RUN_BILLING_LABEL_KEY=${LOADTEST_BILLING_LABEL_KEY:-}
  if [[ -n $RUN_BILLING_LABEL_KEY ]]; then
    valid billing_label_key "$RUN_BILLING_LABEL_KEY" ||
      die "up: LOADTEST_BILLING_LABEL_KEY '$RUN_BILLING_LABEL_KEY' is not an available Kubernetes label key"
  elif [[ -n ${OPT[attribute-spend]:-} ]]; then
    die "up: --attribute-spend requires a nonempty LOADTEST_BILLING_LABEL_KEY"
  fi
  RUN_SESSION=""
  for name in OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID; do
    [ -n "${!name:-}" ] || continue
    valid label_value "${!name}" ||
      die "up: $name '${!name}' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit); set $name to the session's id, or unset it"
    RUN_SESSION=${!name}
    break
  done
  if [[ -z $RUN_BILLING_LABEL_KEY ]]; then
    note "LOADTEST_BILLING_LABEL_KEY is empty or unset, so the copy's pods carry no billing label"
    return
  fi
  [[ -n $RUN_SESSION ]] ||
    die "up: LOADTEST_BILLING_LABEL_KEY requires a session in OMP_SESSION_ID, DISPATCH_SESSION_ID or PI_SESSION_ID"
  note "the copy's pods carry $RUN_BILLING_LABEL_KEY=$RUN_SESSION ($name) for spend attribution"
}

up_run() {
  local sc=${OPT[storage-class]:-} commit=${OPT[dispatch-commit]:-} major=${OPT[pg-major]:-}
  local so_source=${OPT[stored-order-source]:-} so_checker=${OPT[stored-order-checker-commit]:-} bt_commit=${OPT[browsertype-commit]:-}
  local pg_volume=${OPT[pg-volume]:-$PG_VOLUME_DEFAULT} dispatch_memory=${OPT[dispatch-memory]:-$DISPATCH_MEMORY_DEFAULT}
  local dispatch_replicas=${OPT[dispatch-replicas]:-1}
  PRODUCTION_REPO=${OPT[production-repo]:-}
  local tool
  for tool in kubectl jq curl gh go git setsid timeout sha256sum awk tar gzip base64; do
    command -v "$tool" >/dev/null || die "up needs $tool on PATH"
  done
  [ -n "$sc" ] || die "up: --storage-class is required (for GKE: premium-rwo)"
  valid storage_class "$sc" || die "up: --storage-class '$sc' is not a storage class name"
  valid volume "$pg_volume" ||
    die "up: --pg-volume '$pg_volume' is not a whole number of Gi (for example $PG_VOLUME_DEFAULT)"
  ((${pg_volume%Gi} <= PG_VOLUME_MAX_GI)) ||
    die "up: --pg-volume $pg_volume is more than the ${PG_VOLUME_MAX_GI}Gi the namespace's quota leaves for the Postgres claim (requests.storage ${PG_QUOTA_STORAGE_GI}Gi, of which NATS's three claims take ${NATS_VOLUME_GI}Gi)"
  valid dispatch_memory "$dispatch_memory" ||
    die "up: --dispatch-memory '$dispatch_memory' is not a whole number of Gi from 1 to 96 (for example 21Gi; default $DISPATCH_MEMORY_DEFAULT): Dispatch's memory request and limit"
  valid replicas "$dispatch_replicas" || die "up: --dispatch-replicas '$dispatch_replicas' is not a whole number from 1 to 9"
  [ -n "$commit" ] || die "up: --dispatch-commit is required: the 40-hex commit whose envoy image Dispatch runs"
  valid commit "$commit" || die "up: --dispatch-commit '$commit' is not a full 40-hex commit sha"
  case $major in
    18) ;;
    "") die "up: --pg-major is required: 18, production's Postgres major" ;;
    *) die "up: --pg-major '$major' is not 18, the only major with a pinned pgvector-textsearch image" ;;
  esac
  [ -n "$PRODUCTION_REPO" ] || die "up: --production-repo is required: the owner/repo whose main pins production's Dispatch"
  valid repo "$PRODUCTION_REPO" || die "up: --production-repo '$PRODUCTION_REPO' is not owner/repo"
  HOLDER_POD=$(hostname)
  valid pod "$HOLDER_POD" || die "up: this pod's name '$HOLDER_POD' is not a pod name"
  valid uid "${POD_UID:-}" || die "up: POD_UID ('${POD_UID:-}') is not a pod uid; the lock names its holder's uid (a Legion pod sets POD_UID)"
  valid issue "${LEGION_ISSUE:-}" || die "up: LEGION_ISSUE ('${LEGION_ISSUE:-}') is not an issue key; the lock names it (a Legion pod sets LEGION_ISSUE)"
  up_session
  stored_order_args "$commit" "$so_source" "$so_checker"
  prebuilt_valid LOADTEST_CLUSTER_LOADGEN up
  prebuilt_valid LOADTEST_CLUSTER_CHECKER up
  prebuilt_valid LOADTEST_CLUSTER_FIXTUREBUCKETS up
  if [ -n "$bt_commit" ]; then
    valid commit "$bt_commit" || die "up: --browsertype-commit '$bt_commit' is not a full 40-hex commit sha"
    commit_source browsertype-commit "$bt_commit" packages/envoy/loadtest/browsertype \
      "so it has no browsertype for browser typing (INFRA-707)"
  fi

  local prod_major listener_ref
  prod_major=$(production_file dispatch/database.go | sed -n 's/^[[:space:]]*databaseVersion[[:space:]]*=[[:space:]]*"POSTGRES_\([0-9][0-9]*\)".*$/\1/p' | head -n1)
  [ -n "$prod_major" ] || die "up: $PRODUCTION_REPO main's dispatch/database.go holds no databaseVersion = \"POSTGRES_<n>\""
  [ "$prod_major" = "$major" ] || die "up: --pg-major $major differs from production's Postgres $prod_major ($PRODUCTION_REPO main, dispatch/database.go databaseVersion POSTGRES_$prod_major); the copy runs production's major"
  listener_ref=${OPT[listener-image]:-}
  if [ -z "$listener_ref" ]; then
    listener_ref=$(production_file dispatch/Pulumi.prod.yaml | sed -n 's/^[[:space:]]*[A-Za-z0-9_.-]*:listenerImage:[[:space:]]*"\{0,1\}\([^"[:space:]]*\)"\{0,1\}.*$/\1/p' | head -n1)
    [ -n "$listener_ref" ] || die "up: $PRODUCTION_REPO main's dispatch/Pulumi.prod.yaml holds no <project>:listenerImage; give --listener-image"
  fi

  local dispatch_image listener_image socat_image runner_image nats_images
  dispatch_image=$(image_for_commit "$commit")
  listener_image=$(resolve_image "$listener_ref") || die "up: the listener image does not resolve"
  socat_image=$(resolve_image "$SOCAT_IMAGE") || die "up: the pprof sidecar image does not resolve"
  runner_image=$(resolve_image "$RUNNER_IMAGE") || die "up: the runner image does not resolve"
  nats_images=$(nats_manifest_images) || die "up: manifests/nats.yaml names an image that does not resolve"

  stored_order_build "$commit" "$so_source" "$so_checker"
  if [ -n "$bt_commit" ]; then
    note "building browsertype (static) of commit $bt_commit, for browser typing"
    build_at_commit "$bt_commit" ./loadtest/browsertype "$CHECKER_TMP/browsertype" || die "up: go build of browsertype at commit $bt_commit failed"
    local bt_help
    bt_help=$("$CHECKER_TMP/browsertype" -help 2>&1 || true)
    [[ $bt_help == *-protect* ]] ||
      die "up: browsertype of commit $bt_commit has no -protect flag: it would type into loadgen's '$TYPING_PROTECT' paragraph and fail every later edit and upload of the typed documents; give a commit of INFRA-707's driver that has -protect"
    [[ $bt_help == *-person* ]] ||
      die "up: browsertype of commit $bt_commit has no -person flag: Dispatch admits only the identity service's person into a document room (sjawhar/legion#2541), so a driver that connects with the copy's agent token types nothing; give a commit of INFRA-707's driver at or after 67ac05a4, which takes -person and -identity-header"
  fi
  if [ -n "${LOADTEST_CLUSTER_LOADGEN:-}" ]; then
    note "loadgen: the prebuilt $LOADTEST_CLUSTER_LOADGEN (LOADTEST_CLUSTER_LOADGEN), the run's; nothing is built here"
    install -m 755 -- "$LOADTEST_CLUSTER_LOADGEN" "$CHECKER_TMP/loadgen" ||
      die "up: copying the prebuilt loadgen $LOADTEST_CLUSTER_LOADGEN (LOADTEST_CLUSTER_LOADGEN) failed"
  else
    note "building loadgen (static), the run's"
    (cd -- "$ENVOY_DIR" && CGO_ENABLED=0 go build -o "$CHECKER_TMP/loadgen" ./loadtest) || die "up: go build of loadgen failed"
  fi
  loadgen_mints "$CHECKER_TMP/loadgen"

  set_run "lt-$(date -u +%Y%m%dt%H%M%S)-$(random_hex 2)"
  kube_lock_take
  RUN_TAKEN=1
  note "took the lock $LOCK in $NS for run $RUN"
  (umask 077 && mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps")
  register_command
  mv -- "$CHECKER_TMP/envoy-dispatch" "$STORED_ORDER_BIN" || die "moving the stored-order checker into $STORED_ORDER_BIN failed"
  [ -z "$bt_commit" ] || mv -- "$CHECKER_TMP/browsertype" "$BROWSERTYPE_BIN" || die "moving browsertype into $BROWSERTYPE_BIN failed"
  mv -- "$CHECKER_TMP/loadgen" "$LOADGEN" || die "moving loadgen into $LOADGEN failed"
  checker_tmp_remove
  local oidc_issuer=http://oidc-issuer.$NS.svc:8080
  local tier
  tier=$(pg_tier 16 60)
  tier=$(jq -c --arg v "$pg_volume" '. + {volume: $v}' <<<"$tier")
  (umask 077 && jq -n --arg ns "$NS" --arg run "$RUN" --arg sc "$sc" --arg commit "$commit" --arg major "$major" \
    --arg issuer "$oidc_issuer" \
    --argjson stored_order "$STORED_ORDER_STATE" \
    --arg repo "$PRODUCTION_REPO" --arg created "$(utc_now)" --arg holder "$HOLDER_POD" --arg pidns "$(pid_ns)" \
    --arg session "$RUN_SESSION" --arg billing_key "$RUN_BILLING_LABEL_KEY" --arg dispatch_memory "$dispatch_memory" \
    --argjson dispatch_replicas "$dispatch_replicas" --arg dispatch "$dispatch_image" --arg listener "$listener_image" --arg listener_ref "$listener_ref" \
    --arg pg "$PG_IMAGE" --arg socat "$socat_image" --arg runner "$runner_image" --argjson nats "$nats_images" \
    --argjson tier "$tier" --rawfile pgpw <(random_hex 24) --rawfile dt <(random_hex 32) --rawfile lt <(random_hex 32) \
    --rawfile sk <(random_hex 32) '{namespace: $ns, run: $run, storage_class: $sc, dispatch_commit: $commit, oidc_issuer: $issuer,
      pg_major: $major, production_repo: $repo, created: $created, holder_pod: $holder, pid_ns: $pidns,
      session: (if $session == "" then null else $session end),
      billing_label_key: (if $billing_key == "" then null else $billing_key end),
      images: ({dispatch: $dispatch, listener: $listener, postgres: $pg, socat: $socat, runner: $runner} + $nats),
      image_sources: {listener: $listener_ref}, postgres: $tier, dispatch_memory: $dispatch_memory, dispatch_replicas: $dispatch_replicas, stored_order: $stored_order, browsertype: null,
      secrets: {pg_password: $pgpw, dispatch_token: $dt, listener_token: $lt, signing_key: $sk}}' >"$STATE")
  chmod 600 "$STATE"
  start_daemon heartbeat

  if [ -n "${LOADTEST_CLUSTER_FIXTUREBUCKETS:-}" ]; then
    install -m 755 -- "$LOADTEST_CLUSTER_FIXTUREBUCKETS" "$FIXTUREBUCKETS" ||
      die "up: copying the prebuilt fixturebuckets $LOADTEST_CLUSTER_FIXTUREBUCKETS (LOADTEST_CLUSTER_FIXTUREBUCKETS) failed"
  else
    note "building fixturebuckets (static) into $FIXTUREBUCKETS"
    (cd -- "$ENVOY_DIR" && CGO_ENABLED=0 go build $(scripts/nats-server-stamp.sh) -o "$FIXTUREBUCKETS" ./internal/testnats/cmd/fixturebuckets) ||
      die "go build of fixturebuckets failed"
  fi
  mint_identity
  if [ -n "$bt_commit" ]; then
    # shellcheck disable=SC2016 # $c and $s are jq's variables
    state_set '.browsertype = {commit: $c, sha256: $s}' --arg c "$bt_commit" --arg s "$(sha256_of "$BROWSERTYPE_BIN")"
  fi

  note "installing the copy in $NS"
  apply_manifest secrets.yaml.tmpl
  apply_manifest postgres.yaml
  apply_manifest nats.yaml
  apply_manifest oidc-issuer.yaml
  apply_manifest listener.yaml
  apply_manifest dispatch.yaml
  apply_manifest runner.yaml create -f -
  kube_for 960 rollout status statefulset/postgres --timeout=900s >/dev/null || die "Postgres was not ready within 15 min"
  kube_for 960 rollout status statefulset/nats --timeout=900s >/dev/null || die "NATS was not ready within 15 min"
  kube_for 960 rollout status deployment/nats-box --timeout=900s >/dev/null || die "nats-box was not ready within 15 min"
  kube_for 960 wait --for=condition=Ready pod/runner --timeout=900s >/dev/null || die "the runner was not ready within 15 min"
  kube_for 960 rollout status deployment/oidc-issuer --timeout=900s >/dev/null ||
    die "the copy's token issuer (deployment oidc-issuer) was not ready within 15 min, and without it the listener takes no send's role mark from Dispatch (an older listener exits, a newer one answers Dispatch's token 503)"
  start_copy
  check_dispatch_identity
  put_loadgen
  put_executable "$STORED_ORDER_BIN" /work/envoy-dispatch
  [ -z "$bt_commit" ] || put_executable "$BROWSERTYPE_BIN" /work/browsertype
  save_pg_settings "$RUN_DIR/postgres-settings.txt"
  psql_at postgres 'select version()' >"$RUN_DIR/postgres-version.txt" || die "select version() failed"
  start_daemon sampler
  note "the copy is up: run $RUN, $(<"$RUN_DIR/postgres-version.txt")"
  print_resources
}

nats_manifest_images() {
  local nats reloader box ref
  nats=$(grep -oE 'image: [^ ]+/library/nats@sha256:[0-9a-f]{64}' "$MANIFESTS/nats.yaml" | head -n1)
  reloader=$(grep -oE 'image: [^ ]+/nats-server-config-reloader@sha256:[0-9a-f]{64}' "$MANIFESTS/nats.yaml" | head -n1)
  box=$(grep -oE 'image: [^ ]+/nats-box@sha256:[0-9a-f]{64}' "$MANIFESTS/nats.yaml" | head -n1)
  for ref in "$nats" "$reloader" "$box"; do
    [ -n "$ref" ] || {
      note "manifests/nats.yaml lacks one of its three images by digest (render-nats.sh writes them)"
      return 1
    }
    resolve_image "${ref#image: }" >/dev/null || return 1
  done
  jq -n --arg n "${nats#image: }" --arg r "${reloader#image: }" --arg b "${box#image: }" '{nats: $n, nats_reloader: $r, nats_box: $b}'
}

print_resources() {
  local jp='{range .items[*]}{.metadata.name}{range .spec.containers[*]}{"\t"}{.name}{": requests "}{.resources.requests}{", limits "}{.resources.limits}{end}{"\n"}{end}'
  printf 'postgres-0\tdata volume (claim data-postgres-0 on %s): %s\n' "$(state .storage_class)" "$(state .postgres.volume)"
  printf '$ kubectl -n %s get pod -l %s=%s -o jsonpath='"'"'%s'"'"'\n' "$NS" "$RUN_LABEL" "$RUN" "$jp"
  kube get pod -l "$RUN_LABEL=$RUN" -o jsonpath="$jp" || die "kubectl could not read the copy's pods"
}

cmd_seed() {
  parse "namespace run" "" "$@"
  positional 0 "no positional arguments"
  use_run
  seed_run
}

seed_run() {
  [ ! -f "$RUN_DIR/seed.json" ] || die "run $RUN is seeded already ($RUN_DIR/seed.json)"
  ! db_exists dispatch_seed || die "the copy's Postgres already holds the template database dispatch_seed"
  commit_migration_versions "$REPO_DIR" "$(state .dispatch_commit)" >/dev/null
  local started t0 rc
  ensure_daemons
  started=$(utc_now) t0=$EPOCHREALTIME
  wait_dispatch_healthy
  put_loadgen
  endpoints seed
  note "seeding through Dispatch's Service from the runner (the harness's 4 projects, 1,000 issues, 8 comments each)"
  runner_start -c "$JOB_SECRETS" seed /work/loadgen seed -allow-foreign "${ENDPOINTS[@]}" -out /work/seed.json
  rc=$(runner_wait seed 5400)
  [ "$rc" = 0 ] || die "loadgen seed ended with $rc; see $RUN_DIR/logs/seed.log"
  note "writing the production-shaped references through Dispatch's Service from the runner"
  endpoints seed-refs
  runner_start -c "$JOB_SECRETS" seed-refs /work/loadgen seed-refs -allow-foreign "${ENDPOINTS[@]}" -seed /work/seed.json
  rc=$(runner_wait seed-refs 5400)
  [ "$rc" = 0 ] || die "loadgen seed-refs ended with $rc; see $RUN_DIR/logs/seed-refs.log"
  endpoints seed-finish
  runner_start -c "$JOB_SECRETS" seed-finish /work/loadgen seed-finish -pg-file "$JOB_SECRETS/pg-url" -timeout 15m
  rc=$(runner_wait seed-finish 2400)
  [ "$rc" = 0 ] || die "loadgen seed-finish ended with $rc; see $RUN_DIR/logs/seed-finish.log"
  kube_read exec runner -c runner -- cat /work/seed.json >"$RUN_DIR/seed.json.tmp" || die "copying seed.json back failed"
  mv -- "$RUN_DIR/seed.json.tmp" "$RUN_DIR/seed.json"
  local migration counts
  migration=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the seed's migration failed"
  counts=$(psql_at dispatch "$SEED_COUNTS_SQL") || die "counting the seed failed"
  stop_copy
  psql_write postgres 'alter database dispatch rename to dispatch_seed' >/dev/null || die "renaming dispatch to dispatch_seed failed"
  jq -n --argjson migration "$migration" --arg commit "$(state .dispatch_commit)" --arg at "$started" \
    --argjson seconds "$(elapsed_since "$t0")" --argjson counts "$counts" \
    '{migration: $migration, build_commit: $commit, created_at: $at, seed_seconds: $seconds, counts: $counts}' >"$RUN_DIR/seed.meta.json"
  note "seed done: template database dispatch_seed; $(jq -c . "$RUN_DIR/seed.meta.json")"
}

cmd_step() {
  parse "namespace run duration schedule typing-peers typing-rate typing-docs open-docs" "reads-only typing" "$@"
  positional 2 "NAME FACTOR"
  use_run
  require_one_replica
  typing_parse
  open_docs_parse || return 1
  local reads=false
  [ -z "${OPT[reads-only]:-}" ] || reads=true
  [ -z "${OPT[schedule]:-}" ] || [ -z "${OPT[duration]:-}" ] ||
    die "step: --schedule sets the window, so give it without --duration"
  run_step "${POS[0]}" "${POS[1]}" "${OPT[duration]:-10m}" "$reads" steps "${OPT[schedule]:-}"
}

cmd_series() {
  parse "namespace run duration" "" "$@"
  positional 0 "no positional arguments"
  use_run
  require_one_replica
  local d=${OPT[duration]:-10m}
  valid duration "$d" || die "--duration '$d' is not a whole number of s, m or h"
  run_series "$d"
  refine_run "$d"
}

cmd_soak() {
  parse "namespace run duration" "" "$@"
  positional 0 "no positional arguments"
  use_run
  require_one_replica
  run_step 10x-hour 10 "${OPT[duration]:-60m}" false soak
}

cmd_db_size() {
  parse "namespace run" "" "$@"
  positional 2 "CPU MEMORY (for example 4 15Gi)"
  valid cpu "${POS[0]}" || die "db-size: CPU '${POS[0]}' is not a whole number of cores"
  valid memory "${POS[1]}" || die "db-size: MEMORY '${POS[1]}' is not a whole number of Gi (for example 15Gi)"
  use_run
  require_own_issuer
  run_billing_label_key >/dev/null || return 1
  ensure_daemons
  resize_postgres "${POS[0]}" "${POS[1]%Gi}"
}

stored_order_deployed() {
  local commit=$2
  if [ -n "${LOADTEST_CLUSTER_CHECKER:-}" ]; then
    install -m 755 -- "$LOADTEST_CLUSTER_CHECKER" "$STORED_ORDER_BIN" ||
      die "$1: copying the prebuilt checker $LOADTEST_CLUSTER_CHECKER (LOADTEST_CLUSTER_CHECKER) failed"
    # shellcheck disable=SC2016 # $c and $s are jq's variables
    state_set '.stored_order = {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null,
      renderer_matches: true, sha256: $s, prebuilt: true}' --arg c "$commit" --arg s "$(sha256_of "$STORED_ORDER_BIN")"
    note "the stored-order checker is now the prebuilt $LOADTEST_CLUSTER_CHECKER, named as dispatch commit $commit's (sha256 $(state .stored_order.sha256))"
  elif [ "$(state '.stored_order.dispatch_commit // empty')" != "$commit" ]; then
    note "WARNING: the stored-order checker was built for dispatch commit $(state '.stored_order.dispatch_commit // "none"'), not $commit: its renderer may differ from this Dispatch's, so each step's stored-order.json records renderer_matches false"
  fi
}

cmd_redeploy() {
  parse "namespace run dispatch-commit" "" "$@"
  positional 0 "no positional arguments"
  local commit=${OPT[dispatch-commit]:-} image has_seed=false
  [ -n "$commit" ] || die "redeploy: --dispatch-commit is required"
  valid commit "$commit" || die "redeploy: --dispatch-commit '$commit' is not a full 40-hex commit sha"
  use_run
  require_own_issuer
  run_billing_label_key >/dev/null || return 1
  prebuilt_valid LOADTEST_CLUSTER_CHECKER redeploy
  image=$(image_for_commit "$commit")
  if db_exists dispatch_seed; then
    has_seed=true
    seed_template_check psql_at dispatch_seed "$(commit_migration_versions "$REPO_DIR" "$commit")"
  fi
  ensure_daemons
  # shellcheck disable=SC2016 # $c and $i are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i' --arg c "$commit" --arg i "$image"
  scale_to dispatch 0
  apply_manifest dispatch.yaml
  note "Dispatch now runs $image (commit $commit)"
  stored_order_deployed redeploy "$commit"
  if [ "$has_seed" = true ]; then
    reset_from_template "$RUN_DIR/logs/redeploy-$commit-reset.json" dispatch_seed
  else
    start_copy
  fi
}

roll_unseen() {
  awk -F'\t' -v event="$1" 'FILENAME == ARGV[1] { if ($1 == "dispatch") left[$2]; next }
    $1 == event { delete left[$3] }
    END { for (pod in left) print pod }' "$2" "$3"
}

ROLL_WATCH="" ROLL_READER=""
roll_watch_stop() {
  if [ -n "$ROLL_WATCH" ]; then
    kill "$ROLL_WATCH" 2>/dev/null || true
    wait "$ROLL_WATCH" 2>/dev/null || true
    ROLL_WATCH=""
  fi
  if [ -n "$ROLL_READER" ]; then
    wait "$ROLL_READER" 2>/dev/null || true
    ROLL_READER=""
  fi
}

roll_hold_clear() {
  [ -n "$ROLL_HOLDS" ] || return 0
  ROLL_HOLDS=""
  dispatch_patch '{"spec":{"minReadySeconds":null}}' || {
    note "kubectl could not clear minReadySeconds on deployment dispatch. Later starts still require $ROLL_HOLD_SECONDS s more."
    return 1
  }
}

roll_at_exit() {
  roll_hold_clear || true
  roll_watch_stop
}

cmd_roll() {
  parse "namespace run dispatch-commit" "" "$@"
  positional 0 "no positional arguments"
  local commit=${OPT[dispatch-commit]:-} image at patch rc=0 old events errs watched deadline unseen
  [ -n "$commit" ] || die "roll: --dispatch-commit is required"
  valid commit "$commit" || die "roll: --dispatch-commit '$commit' is not a full 40-hex commit sha"
  use_run
  prebuilt_valid LOADTEST_CLUSTER_CHECKER roll
  image=$(image_for_commit "$commit")
  ensure_daemons
  lock_root "$RUN_DIR"
  dispatch_migrate "$image"
  at=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  mkdir -p -- "$RUN_DIR/rolls"
  old=$RUN_DIR/tmp/roll.tsv events=$RUN_DIR/rolls/$at.tsv errs=$RUN_DIR/tmp/roll.err
  container_snapshot "$old"
  copy_is_ours "deployment dispatch" ||
    die "refusing to roll deployment dispatch in $NS: the lock does not give this run that deployment (above)"
  : >"$events"
  trap roll_at_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  exec {watched}< <(exec timeout $((ROLL_SECONDS + 600)) kubectl -n "$NS" get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" \
    --watch --output-watch-events -o json 2>"$errs")
  ROLL_WATCH=$!
  tee "$events.json" <&"$watched" | jq --unbuffered -nr --arg role_label "$ROLE_LABEL" "$ROLL_EVENTS_JQ" >>"$events" &
  ROLL_READER=$!
  exec {watched}<&-
  deadline=$((EPOCHSECONDS + 60))
  while [ -n "$(roll_unseen ADDED "$old" "$events")" ]; do
    ((EPOCHSECONDS < deadline)) ||
      die "roll: kubectl's watch did not name each Dispatch pod within 60 s, so a crash in the roll could go unseen; nothing is changed: $(tr '\n' ' ' <"$errs")"
    sleep 1
  done
  # shellcheck disable=SC2016 # jq's variables
  patch=$(jq -nc --arg image "$image" --arg at "$at" --argjson hold "$ROLL_HOLD_SECONDS" '{spec: {minReadySeconds: $hold, template: {
    metadata: {annotations: {"kubectl.kubernetes.io/restartedAt": $at}}, spec: {containers: [{name: "envoy-dispatch", image: $image}]}}}}')
  ROLL_HOLDS=1
  dispatch_patch "$patch" || die "kubectl could not patch deployment dispatch to $image. Local state is unchanged."
  copy_is_ours "deployment dispatch" || die "refusing to record Dispatch's image after losing the copy's lock"
  # shellcheck disable=SC2016 # jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i' --arg c "$commit" --arg i "$image"
  note "Dispatch rolls to $image (commit $commit), one pod at a time, each new pod ready for $ROLL_HOLD_SECONDS s before the next one stops"
  stored_order_deployed roll "$commit"
  kube_for $((ROLL_SECONDS + 60)) rollout status deployment/dispatch --timeout="${ROLL_SECONDS}s" >/dev/null || rc=$?
  roll_hold_clear || rc=1
  ((rc == 0)) ||
    die "deployment dispatch did not complete its roll and cleanup. See kubectl -n $NS describe deployment dispatch. The database is kept."
  wait_dispatch_healthy
  deadline=$((EPOCHSECONDS + ROLL_REMOVAL_SECONDS))
  while unseen=$(roll_unseen DELETED "$old" "$events") && [ -n "$unseen" ] && ((EPOCHSECONDS < deadline)); do
    sleep 1
  done
  roll_watch_stop
  [ -z "$unseen" ] ||
    die "roll: Dispatch runs commit $commit, but the watch did not see the removal of $(tr '\n' ' ' <<<"$unseen")within $ROLL_REMOVAL_SECONDS s, so a step in this roll fails its crash check: $(tr '\n' ' ' <"$errs")"
  note "the roll is done: $(dispatch_replicas) Dispatch pods run commit $commit on the same database"
}

cmd_collect() {
  parse "namespace run upload-issue" "" "$@"
  positional 0 "no positional arguments"
  local issue=${OPT[upload-issue]:-}
  [ -z "$issue" ] || valid issue "$issue" || die "--upload-issue '$issue' is not an issue key"
  use_run any-run
  collect_run "$issue"
}

cmd_replay_prepare() {
  parse "namespace run manifest from-dir" "" "$@"
  positional 0 "no positional arguments"
  local manifest=${OPT[manifest]:-$REPLAY_MANIFEST} from_dir=${OPT[from-dir]:-} why
  replay_manifest_valid "$manifest"
  why=$(replay_seed_refusal "$manifest")
  [ -z "$why" ] || die "replay-prepare: $why; refusing before it touches the copy"
  [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "replay-prepare: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none); refusing before it touches the copy"
  [ -z "$from_dir" ] || [ -d "$from_dir" ] || die "replay-prepare: --from-dir $from_dir is not a directory"
  use_run
  replay_prepare_run "$manifest" "$from_dir"
}

cmd_replay() {
  parse "namespace run from to typing-peers typing-rate typing-docs open-docs" "typing" "$@"
  positional 1 "NAME"
  use_run
  require_one_replica
  typing_parse
  open_docs_parse || return 1
  run_replay "${POS[0]}" "${OPT[from]:-0}" "${OPT[to]:-39m}" replay
}

cmd_open_docs() {
  parse "namespace run multiple warmup duration updates-per-minute nats-down" "count-notifications markers qualify-handover" "$@"
  positional 1 "NAME"
  local name=${POS[0]} multiple=${OPT[multiple]:-} warmup=${OPT[warmup]:-5m} duration=${OPT[duration]:-1h} rate=${OPT[updates-per-minute]:-1}
  local nats_down=${OPT[nats-down]:-}
  valid step "$name" || die "step name '$name' may hold only letters, digits, '.', '_' and '-'"
  [ -n "$multiple" ] || die "open-docs: --multiple is required: how many times the drive holds the reading's documents open, a whole number from 1 to 100"
  valid multiple "$multiple" || die "open-docs: --multiple '$multiple' is not a whole number from 1 to 100"
  valid offset "$warmup" || die "open-docs: --warmup '$warmup' is not 0 or a whole number of s, m or h"
  valid duration "$duration" || die "open-docs: --duration '$duration' is not a whole number of s, m or h"
  positive_rate "$rate" ||
    die "open-docs: --updates-per-minute '$rate' is not a number of updates per minute above 0 (for example 1 or 0.5)"
  [ -z "${OPT[qualify-handover]:-}" ] || [ -n "${OPT[markers]:-}" ] ||
    die "open-docs: --qualify-handover requires --markers"
  if [ -n "$nats_down" ]; then
    valid duration "$nats_down" || die "open-docs: --nats-down '$nats_down' is not a whole number of s, m or h"
    (($(duration_seconds "$duration") >= $(duration_seconds "$nats_down") + NATS_DOWN_SLACK_SECONDS)) ||
      die "open-docs: --nats-down $nats_down needs a --duration of 5 minutes more, so that NATS stops and starts again in the measured time"
    [ -z "${OPT[count-notifications]:-}" ] ||
      die "open-docs: --count-notifications and --nats-down cannot be given together: the count is of a run with NATS up."
  fi
  use_run
  open_docs_run "$name" "$multiple" "$warmup" "$duration" "$rate" "$nats_down" "${OPT[count-notifications]:-}" "${OPT[markers]:-}" "${OPT[qualify-handover]:-}"
}

cmd_status() {
  parse "namespace run" "" "$@"
  positional 0 "no positional arguments"
  local lock run=${OPT[run]:-} name hold pid
  lock=$(kube_lock_get)
  if [ -n "$lock" ]; then
    jq -r '.data | "lock: run \(.run), holder pod \(."holder-pod") (uid \(."holder-uid"), issue \(.issue)), started \(.started), heartbeat \(.heartbeat)"' <<<"$lock"
    printf 'heartbeat age: %s s\n' "$(heartbeat_age "$(jq -r .data.heartbeat <<<"$lock")")"
    [ -n "$run" ] || run=$(jq -r .data.run <<<"$lock")
  else
    printf 'lock: none in %s\n' "$NS"
  fi
  [ -n "$run" ] || return 0
  valid run "$run" || die "run id '$run' is not one cluster.sh makes"
  set_run "$run"
  if [ -f "$STATE" ]; then
    jq -r '"run \(.run): commit \(.dispatch_commit), Postgres \(.postgres.tier), created \(.created)"' "$STATE"
    printf 'run directory: %s\n' "$RUN_DIR"
    if pid_ns_foreign; then
      printf 'PID namespace: %s, not this one (%s): only the role that ran up can drive this run; status and down work from here\n' "$PID_NS_RECORDED" "$PID_NS_HERE"
    fi
    hold=$(hold_until)
    if [ -z "$hold" ]; then
      printf 'hold: none\n'
    elif ((EPOCHSECONDS < hold)); then
      printf 'hold: until %s (%s s left; cluster.sh hold --namespace %s --for DURATION extends it)\n' "$(hold_at "$hold")" "$((hold - EPOCHSECONDS))" "$NS"
    else
      printf 'hold: expired at %s (%s s ago)\n' "$(hold_at "$hold")" "$((EPOCHSECONDS - hold))"
    fi
    for name in heartbeat sampler; do
      if pid=$(daemon_pid "$name"); then printf '%s: running (pid %s)\n' "$name" "$pid"; else printf '%s: not running\n' "$name"; fi
    done
  else
    printf 'run %s has no directory in %s on this pod\n' "$run" "$CLUSTER_ROOT"
  fi
  kube get pods -l "$RUN_LABEL=$run" -o wide || die "kubectl could not list the run's pods"
}

cmd_down() {
  parse "namespace run" "" "$@"
  positional 0 "no positional arguments"
  local lock lock_run="" run=${OPT[run]:-} holder
  lock=$(kube_lock_get)
  [ -z "$lock" ] || lock_run=$(jq -r '.data.run // ""' <<<"$lock")
  if [ -z "$run" ]; then
    [ -n "$lock_run" ] || die "down: namespace $NS has no lock ConfigMap $LOCK; name the run to remove with --run"
    run=$lock_run
    valid run "$run" || die "down: the lock names run '$run', which is not one cluster.sh makes"
    if [ "$(jq -r '.data."holder-uid" // ""' <<<"$lock")" != "${POD_UID:-}" ] || [ ! -f "$CLUSTER_ROOT/$run/state.json" ]; then
      note "down: the lock is held by another run:"
      holder=$(jq -r '.data | "run \(.run), holder pod \(."holder-pod") (uid \(."holder-uid"), issue \(.issue)), heartbeat \(.heartbeat)"' <<<"$lock")
      note "  $holder"
      die "down: refusing to remove another run's copy and lock; pass --run $run to remove them"
    fi
  fi
  valid run "$run" || die "down: run id '$run' is not one cluster.sh makes"
  set_run "$run"
  if [ -n "$lock_run" ] && [ "$lock_run" != "$run" ]; then
    note "down: the lock names run $lock_run, not $run; it stays, and only run $run's objects go"
  fi
  down_run
}

cmd_hold() {
  parse "namespace run for" "" "$@"
  positional 0 "no positional arguments"
  local d=${OPT[for]:-$KEEP_FOR_DEFAULT}
  valid duration "$d" || die "hold: --for '$d' is not a whole number of s, m or h (for example 2h)"
  use_run
  hold_set "$(duration_seconds "$d")"
  ensure_daemons
  note "run $RUN is held until $(hold_at "$(hold_until)") ($d from now): its heartbeat renews the lock with no command of it running. cluster.sh hold --namespace $NS --for DURATION extends it; cluster.sh down --namespace $NS --run $RUN removes the copy."
}

cmd_all() {
  parse "namespace storage-class dispatch-commit pg-major production-repo pg-volume dispatch-memory listener-image stored-order-source stored-order-checker-commit browsertype-commit profile manifest upload-issue keep-for" "keep attribute-spend" "$@"
  positional 0 "no positional arguments"
  local step_d hour_d replay_to refine collect_rc issue=${OPT[upload-issue]:-} manifest=${OPT[manifest]:-$REPLAY_MANIFEST} why
  case ${OPT[profile]:-} in
    quick) step_d=2m hour_d=5m replay_to=5m refine=false ;;
    full) step_d=10m hour_d=60m replay_to=39m refine=true ;;
    *) die "all: --profile quick or --profile full is required" ;;
  esac
  ALL_KEEP=${OPT[keep]:-}
  ALL_KEEP_FOR=${OPT[keep-for]:-$KEEP_FOR_DEFAULT}
  [ -n "$ALL_KEEP" ] || [ -z "${OPT[keep-for]:-}" ] ||
    die "all: --keep-for is valid only with --keep: without --keep the run is torn down at the end, so there is nothing to hold"
  valid duration "$ALL_KEEP_FOR" || die "all: --keep-for '$ALL_KEEP_FOR' is not a whole number of s, m or h (for example 2h)"
  [ -z "$issue" ] || valid issue "$issue" || die "--upload-issue '$issue' is not an issue key"
  replay_manifest_valid "$manifest"
  [ "$(jq '.seed == null' "$manifest")" = true ] || [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "all: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none)"
  RUN_TAKEN=""
  trap all_exit EXIT
  up_run
  seed_run
  run_series "$step_d"
  pack_phase series "$issue"
  if [ "$refine" = true ]; then
    go_on "the refinement" refine_run "$step_d"
    pack_phase refinement "$issue"
  else
    note "skipped phase refinement: profile quick runs no refinement steps"
  fi
  run_step_logged 10x-hour 10 "$hour_d" false soak
  pack_phase soak "$issue"
  local replay_ready=false
  why=$(replay_seed_refusal "$manifest")
  if [ -n "$why" ]; then
    note "skipped phase replay-prepare: $why"
    note "skipped phase replay r16: replay-prepare was skipped, so there is no template $REPLAY_TEMPLATE"
  else
    isolated replay_prepare_run "$manifest" ""
    if ((ISOLATED_RC == 0)); then
      replay_ready=true
      run_replay_logged r16 0 "$replay_to" replay
      pack_phase replay "$issue"
    else
      why="replay-prepare did not complete (exit $ISOLATED_RC)"
      note "skipped phase replay r16: $why"
    fi
  fi
  isolated resize_postgres 4 15
  if ((ISOLATED_RC == 0)); then
    run_step_logged 1x-db4 1 "$step_d" false db4
  else
    note "db-size 4 15Gi failed (exit $ISOLATED_RC); step 1x-db4 is skipped"
  fi
  pack_phase db4 "$issue"
  if [ "$replay_ready" = true ]; then
    run_replay_logged r4 0 "$replay_to" replay
    pack_phase replay "$issue"
  else
    note "skipped phase replay r4: $why"
  fi
  isolated collect_run "$issue"
  collect_rc=$ISOLATED_RC
  if [ -z "$ALL_KEEP" ]; then
    down_run
    RUN_TAKEN=""
  fi
  ((collect_rc == 0)) || die "all: collect ended with exit $collect_rc; its messages above name what failed"
}

all_exit() {
  local rc=$?
  trap - EXIT
  checker_tmp_remove
  if [ -n "${RUN_TAKEN:-}" ] && [ -z "${ALL_KEEP:-}" ]; then
    note "all: exiting with status $rc; tearing run $RUN down (--keep skips this)"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "all: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  elif [ -n "${RUN_TAKEN:-}" ]; then
    if hold_set "$(duration_seconds "$ALL_KEEP_FOR")"; then
      note "all: --keep: run $RUN stays up, held until $(hold_at "$(hold_until)") (--keep-for $ALL_KEEP_FOR): until then its heartbeat renews the lock with no command running, so no other worker's up calls it stale. cluster.sh hold --namespace $NS --for DURATION extends the hold."
    else
      note "all: --keep: run $RUN stays up, with no hold: it has no directory in $CLUSTER_ROOT on this pod"
    fi
    note "all: cluster.sh down --namespace $NS --run $RUN removes run $RUN"
  fi
  exit "$rc"
}

main() {
  CMD=${1:-}
  [ $# -eq 0 ] || shift
  case $CMD in
    up) cmd_up "$@" ;;
    seed) cmd_seed "$@" ;;
    step) cmd_step "$@" ;;
    series) cmd_series "$@" ;;
    soak) cmd_soak "$@" ;;
    db-size) cmd_db_size "$@" ;;
    redeploy) cmd_redeploy "$@" ;;
    roll) cmd_roll "$@" ;;
    replay-prepare) cmd_replay_prepare "$@" ;;
    replay) cmd_replay "$@" ;;
    open-docs) cmd_open_docs "$@" ;;
    collect) cmd_collect "$@" ;;
    status) cmd_status "$@" ;;
    down) cmd_down "$@" ;;
    all) cmd_all "$@" ;;
    hold) cmd_hold "$@" ;;
    _heartbeat) cmd__heartbeat "$@" ;;
    _sampler) cmd__sampler "$@" ;;
    *) usage ;;
  esac
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
