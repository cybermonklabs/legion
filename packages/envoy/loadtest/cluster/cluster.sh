#!/usr/bin/env bash
# cluster.sh: the Dispatch load test on a full-size copy of Dispatch, its Postgres, the Envoy
# listener and a three-pod NATS JetStream hub in a Kubernetes namespace, driven from a Legion
# worker pod (INFRA-598). It installs the copy from manifests/, seeds it, runs loadgen steps from a
# runner pod inside it, samples every copy container's cgroup, collects, and removes the copy.
#
#   cluster.sh -h | --help | help
#   cluster.sh <subcommand> -h | --help
#
#   cluster.sh up --namespace NS --storage-class SC --dispatch-commit SHA --pg-major 18
#                 --production-repo OWNER/REPO [--pg-volume 100Gi | --source-size-gib G --claim-multiple M]
#                 [--pg-cpu 32] [--pg-memory 208Gi] [--pg-compute-class dispatch-scratch-db|none]
#                 [--listener-image REF]
#                 [--stored-order-source SHA | --stored-order-checker-commit SHA]
#                 [--browsertype-commit SHA] [--dispatch-memory 32Gi]
#                 [--grace-seconds 35] [--prestop-seconds 5] [--no-migrate-job] [--dispatch-env NAME=VALUE]...
#                 [--layout all | --layout split [--api-replicas 1] [--api-cpu 16] [--api-memory GI]
#                  [--api-pools SETTING=N,...] [--worker-replicas 1] [--worker-cpu 16]
#                  [--worker-memory GI] [--worker-pools SETTING=N,...]]
#       Refuses, before it creates anything, a commit with no ghcr.io envoy:<commit> image (naming
#       the newest first-parent ancestor that has one), a --pg-major other than 18 or one that
#       differs from production's dispatch/main.go databaseVersion, an image tag that does not resolve to a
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
#       or is above the 6690Gi the namespace's quota (requests.storage 7032Gi) leaves beside
#       the hub's three claims (114Gi each, or tenfold's sized from its run), a claim of
#       --source-size-gib and --claim-multiple above it too (tenfold's default, 6426Gi, fits
#       beside the default hub claims),
#       a --pg-cpu, --pg-memory or --pg-compute-class that is no CPU count, Gi or ComputeClass
#       name, a --dispatch-memory that is not a whole number of Gi from 1 to 96, and a session id
#       that is no Kubernetes label value (The session label, below).
#       Refuses with exit 2 while the lock ConfigMap
#       dispatch-loadtest-lock exists. Then takes the lock, mints the copy's own token issuer
#       (Dispatch's identity at the copy's listener, below), installs the copy (Postgres at
#       production's Cloud SQL tier by default, db-custom-32-212992: --pg-cpu 32 / --pg-memory
#       208Gi, requests equal to limits, on a node of the ComputeClass --pg-compute-class, default
#       dispatch-scratch-db, whose nodeSelector Autopilot answers with its toleration; Dispatch 16 /
#       --dispatch-memory, default 32Gi, which state.json keeps as dispatch_memory for every later
#       render, listener 500m / 512Mi, the token issuer 50m / 64Mi, NATS 3 × 2 / 4Gi, runner 8 /
#       16Gi), checks that the
#       listener admits Dispatch's token and takes a send's role mark from it, copies the
#       loadgen and (with --browsertype-commit) the static browsertype of that commit for browser
#       typing (below) that it built before the lock into the runner, starts the heartbeat and
#       the sampler, whose store watch reads each hub pod's data volume from then on (The hub's
#       data volumes, below), and prints each copy container's requests and limits and the size
#       of the Postgres data volume.
#       The Postgres claim is --pg-volume (default 100Gi), or, for a run at a multiple, the copy
#       at multiple M with 30% free: ceil(G × M / 0.7) Gi, G the source's size on disk in GiB
#       (production's dispatch database, 642.6 GiB on 2026-12-18, until a restored dump's size is
#       known); state.json keeps M, and copy refuses a chosen multiple above it.
#       Budget 63.25 CPUs, 269.31Gi of memory and 14.5Gi of ephemeral storage for the default
#       32-vCPU Postgres copy. These are the sums of container requests in manifests/, including
#       the pprof sidecar and the reloader on each of the three NATS pods. The 9 pods count
#       Postgres, Dispatch, the listener, the issuer, three NATS pods, nats-box and the runner.
#       up creates 12 Services, stub-chat, stub-broker, stub-identity and storage among them.
#       replay-mix adds dispatch-pods, stub-legion and stub-embed. The 4 claims request
#       442Gi on --storage-class by default: three NATS claims at 114Gi each, one run's writes
#       (nats-values.yaml), and Postgres at 100Gi.
#       Changing the Postgres claim changes only the Postgres claim. db-size 4 15Gi resizes the
#       Postgres requests to 4 CPUs and 15Gi without changing its claim or its ComputeClass.
#       The layout: --layout all (the default) is the one Deployment dispatch of every role, as
#       before the roles; --layout split is the Deployment dispatch of the roles api,rooms and the
#       Deployment dispatch-worker of worker, each with its own replicas (--api-replicas,
#       --worker-replicas, default 1), pod size (--api-cpu/--worker-cpu, whole cores or millicores,
#       default 16; --api-memory/--worker-memory, default --dispatch-memory) and pool sizes
#       (--api-pools/--worker-pools SETTING=N,..., each SETTING one of INFRA-7369's
#       DISPATCH_POOL_SIZE_SHARED, _ROOMS, _ROOM_APPENDS, _COMPACTION, _EVENT_HORIZON, _OUTBOX,
#       _TEXT_TREES and _LEASES; _OUTBOX and _TEXT_TREES open for worker alone, so --api-pools
#       refuses them), and DISPATCH_ROLES set to its roles. state.json keeps the layout and each
#       Deployment (layout, deployments) for every later render. The Services dispatch and
#       dispatch-pprof, which the load generator calls, select only the pods whose
#       dispatch-loadtest/api label is "true", the api pods; every Dispatch pod carries
#       dispatch-loadtest/deployment, its Deployment's name, which the sampler writes into its
#       cgroup lines. A layout flag beside --layout all, an unknown setting, a size that is no whole
#       number from 1 to 99999 and a setting given twice are refused by name.
#       The migrate step: before it renders Dispatch, up runs the Job migrate-probe, one pod of
#       Dispatch's image running `envoy-dispatch migrate --help` with no env (manifests/
#       migrate-probe.yaml): migrate's usage means the image carries envoy-dispatch migrate, and a
#       refusal of migrate as an unknown subcommand means it does not; any other end stops up.
#       state.json keeps the answer (migrate_step). For an image that carries it, every start of the
#       copy's Dispatch on a database (up, a step's reset, copy's step 4 and the ranking Dispatch of
#       its step 2, start --reuse-copy, redeploy, replay-prepare) first runs the Job migrate-<deployment>
#       (manifests/dispatch-migrate.yaml, production's migrate Job: the build's image, production's
#       command /usr/local/bin/envoy-dispatch migrate, backoffLimit 2, the copy's Dispatch env but
#       for the Deployment's roles and pool sizes, as the namespace's default ServiceAccount) and
#       waits for it; a Job that fails stops the command,
#       naming the step's error (its pod's termination message, the tail of its log, which
#       logs/migrate-<deployment>.log keeps). Only then does it scale the build's servers, which run
#       with DISPATCH_MIGRATE_STEP=on and readiness on /readyz, and wait for them on /readyz,
#       stopping with /readyz's answer when they are not ready within 900 s. One line of its log
#       then gives the Job's completionTime beside each server pod's startTime. The Job stays until down.
#       For an image without it, no migrate command runs and Dispatch starts as before, migrating at
#       boot and waited for on /healthz. replay-mix probes the image of each --fleet build and of the
#       --rollback-after-ddl build for itself, and starts each so too. --no-migrate-job runs no Job
#       for an image that carries it, so its servers start on the database as it is: the negative
#       control of c-copy-migrate.
#       --grace-seconds (default 35) and --prestop-seconds (default 5, at most the grace) are each
#       Dispatch pod's terminationGracePeriodSeconds and preStop wait, production's by default;
#       0 and 0 are the control under which a roll loses requests.
#       Each --dispatch-env NAME=VALUE (NAME of upper-case letters, digits and '_', not first a
#       digit, each NAME once) is set on every Dispatch Deployment of the run as it is applied at 0
#       replicas (dispatch-rank and a --fleet build's among them), so no pod serves without it;
#       state.json keeps the pairs (dispatch_env) for every later start of the run.
#       With --database cloudsql, the database is one outside the pod that the run names by
#       address and login, such as a scratch regional copy of production, rather than a Postgres pod:
#   cluster.sh up ... --database cloudsql --db-host HOST --db-instance INSTANCE --db-login-secret NAME
#                 --prod-address IP --instance-prefix P [--db-port 5432] [--db-empty]
#       --db-host and --db-port are its address, --db-instance its Cloud SQL instance (the guard
#       holds it to --instance-prefix, and the judge reads its CPU from Cloud Monitoring by it),
#       and --db-login-secret the Secret in the run's namespace whose keys user and password are
#       its login. up reads nothing of Google, no value of the Secret, and calls no instance or
#       database creation or deletion. It installs no Postgres pod; Dispatch reads the login from
#       that Secret as secretKeyRef env and composes the DSN in its own command (keyword/value,
#       sslmode=require), and the runner reads the same Secret to run the target guard (loadgen
#       copy -check-target) before anything opens the DSN: the guard refuses production's
#       --prod-address, an instance outside --instance-prefix, and a database still holding broker.
#       Dispatch stays at 0 replicas through up (only cluster.sh copy scales it up, after its own
#       guard), so a refused target never starts Dispatch. --db-host, --db-instance,
#       --db-login-secret, --prod-address and --instance-prefix are required with --database
#       cloudsql and no private name is a default; --database incluster (the default) is the
#       Postgres pod path above. No value of the Secret ever reaches a command line of cluster.sh.
#       --db-empty says the instance holds no database dispatch yet (a new scratch instance that
#       cluster.sh restore loads): up then opens nothing on it, since its guard on dispatch has
#       nothing to open, and the restore's own guard (-restore-create) is the first to open it.
#   cluster.sh up ... --github-fake sample|0 --github-fake-image REF@sha256 [--ci-revisions-seed]
#       The copy's GitHub is the fake (loadgen github-fake of the loadtest image REF, a Deployment
#       and Service github-fake), answering at the latency sample's delay or at once. up makes the
#       run's throwaway App key (openssl genpkey) and client id into state.json and the run's
#       Secret, and the copy's Dispatch names the fake's Service as DISPATCH_GITHUB_API_BASE with
#       that App and no DISPATCH_DEV_SIGNIN. Before the copy's Dispatch starts, copy (and start
#       --reuse-copy) write the copy's pull request heads at its multiple (loadgen pr-heads, into
#       /work/copy/seeded-heads.json) and start the fake on their repositories, which reads the
#       copy's open and merged heads from the copy's database (the fake's -pg-file), lists the open
#       ones and finds the merged ones; with
#       --ci-revisions-seed, once Dispatch serves, loadgen ci-revisions-seed fills the copy of
#       intake's CI record for every head through Dispatch's own reader. replay-mix then reads the
#       fake's counts at the window's start and end (loadgen run -github-fake), and with
#       --merges-per-day merges those heads, telling the fake of each merge first; before it, a
#       replay-mix with --merges-per-day has loadgen delivery-settings give a copy that holds no
#       delivery settings those of theorem-labs/agent-infra through Dispatch's route, and the
#       report's hub.views line says the copy was given them. A run without
#       --github-fake has no App, no fake and no heads seed. With the fake, production's merge
#       window runs for its repositories the copy holds under their names, asking loadgen
#       stub-merge-window (Deployment and Service stub-merge-window) in place of its worker, and
#       the copy's listener runs production's GitHub route with ENVOY_CI_VERIFY=on and a throwaway
#       webhook secret.
#   cluster.sh up ... --chat-sample FILE | --chat-no-record WHY, --gateway-sample FILE | --gateway-no-record WHY,
#                     --broker-sample FILE | --broker-no-record WHY [--merge-window-sample FILE | --merge-window-no-record WHY]
#                     --identity-sample FILE | --identity-no-record WHY
#       The copy calls a stand-in in place of each of production's answerer, model gateway, secrets
#       broker, merge-window worker, Google sign-in, file store and Legion daemons, and, from each
#       replay-mix, embedder. On every run the model gateway that the command bar's card and
#       Rewrite and Define call is loadgen stub-chat in the runner pod (Service stub-chat), and the
#       secrets broker is loadgen stub-broker in the runner pod (Service stub-broker), each of which
#       up starts, and waits to serve, before any Dispatch pod; the copy's Dispatch calls the
#       stand-in's Messages route with the run's throwaway token as its key, for the card under the
#       base /command-bar, naming the deployment production answers with, paced at its quota, and
#       for Rewrite and Define at production's deployment and tokens-per-minute ceiling, and calls
#       the broker's stand-in with the run's other throwaway token as its account token. People
#       sign in to the copy's Dispatch as production's do, with Google: production's
#       DISPATCH_SIGNIN_* settings, the issuer https://accounts.google.com, whose host each
#       Dispatch pod alone resolves to
#       loadgen stub-identity in the runner pod (Service stub-identity, its cluster IP in the pods'
#       hostAliases, its certificate in ConfigMap stub-identity-cert), and the run's client, secret
#       and domain; every loadgen and browsertype of the runner and the drive signs its people in
#       through it (LOADTEST_SIGN_IN_ISSUER), and no person is named in a header. Each of the
#       answerer, the gateway, the broker, the merge-window worker and the sign-in takes a sample
#       of production's record of the named day, or, where that record lacks the day, the words
#       that say so, never both:
#       --chat-sample FILE is production's answerer runs (its "going: the short answer's steps"
#       lines), from which each model call takes its time and its tokens;
#       --gateway-sample FILE its runs of Rewrite and Define (its "dispatch: model aid run" lines of
#       aid rewrite and define); --broker-sample FILE Dispatch's request lines of the routes that
#       call the broker; --merge-window-sample FILE, with --github-fake, the merge window's worker's
#       answered requests (its "merge window: answered ... questions" lines); --identity-sample FILE
#       production's sign-ins (Dispatch's request lines of a /auth/callback that answered 302), from
#       which each answer of the sign-in stand-in's token endpoint takes its time. loadgen
#       stub-chat -h, stub-broker -h, stub-merge-window -h and stub-identity -h give each file's
#       shape. Each is at most 1 MiB (run-job carries it, beside the mix, into the Job's one
#       ConfigMap, and refuses those files over 1 MiB together), and one loadgen refuses stops up
#       before anything is taken. With --<name>-no-record WHY the stand-in answers after its stated
#       fallback, and WHY is the reason the report gives. state.json keeps each answer time
#       (stub_chat, stub_model_gateway, stub_broker, stub_merge_window, stub_identity), and each
#       replay-mix step's stand-ins.json names it, and the stub embedder's, for the report.
#   cluster.sh up ... --file-store-sample FILE | --file-store-no-record WHY [--file-store-latency D]
#                     [--legion-sample FILE] [--mix FILE]
#       On every run the copy's file store is loadgen stub-file-store in the runner pod (Service
#       storage), which up starts before any Dispatch pod: the copy's Dispatch runs production's
#       Cloud Storage client in a universe of the copy's own (GOOGLE_CLOUD_UNIVERSE_DOMAIN), whose
#       endpoint is that Service, with a throwaway service account of that universe (Secret
#       stub-file-store-account), with which it signs its own token. Each call waits a time drawn
#       from --file-store-sample FILE, Dispatch's request lines of the named day of the routes that
#       call the store (loadgen stub-file-store -h gives the shape, at most 1 MiB), or, where that
#       record lacks the day, the stated fallback, --file-store-latency or loadgen's, which
#       --file-store-no-record (one line) states why; one of the two is required. Before each
#       replay-mix window, loadgen file-store-rewrite gives each version whose row holds no bytes
#       generated bytes of its recorded size in the stand-in. --legion-sample FILE is production's
#       "legion intake: whole read" lines of one day (loadgen stub-legion -h gives the shape, at most
#       1 MiB), which replay-mix and tenfold require: up gives each of its projects a throwaway
#       bearer (Secret stub-legion-tokens, bound to the stand-in's URL alone), and each replay-mix
#       starts loadgen stub-legion in the runner pod (Service stub-legion), names it in each such
#       project's Legion setting through Dispatch's own route (making a project a seed lacks), and
#       stops it after the window; it answers each whole read at the day's times and sizes and
#       publishes each project's state events and a gap for each of its whole reads of the day, at
#       the run's --rate-multiple, but through the pre-window phase (replay-mix, below). state.json
#       keeps each answer time (stub_file_store, stub_legion) and the sample's projects
#       (stub_legion_projects).
#       The named day: a run replays one day, its mix's (loadgen mix-fetch's source.from to
#       source.to, 04:00Z to 04:00Z), and each sample must be of it: of a window of from to to where
#       it states one, else of its day's UTC date, which is no mix's day. With --mix FILE (tenfold
#       gives up its own), up refuses, before anything is created, each sample (--chat-sample,
#       --gateway-sample, --broker-sample, --merge-window-sample, --identity-sample, --legion-sample,
#       --file-store-sample) of another day, naming it, its day and the mix's; it keeps each
#       sample's day in state.json (named_days), against which replay-mix holds its own mix.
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
#                                                       CPU and MEMORY (Gi), on the same PVC and
#                                                       ComputeClass.
#   cluster.sh redeploy --namespace NS --dispatch-commit SHA   Dispatch's image only (probed for
#       envoy-dispatch migrate as up probes it), then a reset, which starts it through its migrate
#       step for an image that carries one.
#       With LOADTEST_CLUSTER_CHECKER set, that file becomes the run's stored-order checker for SHA
#       (Prebuilt binaries, below), so the steps after the redeploy check with SHA's renderer.
#   cluster.sh rollout --namespace NS --to-commit SHA [--to-image REF@sha256]   SHA's image released
#       onto the running copy as production releases a build: the image probed for envoy-dispatch
#       migrate; for one that carries it, its migrate Job (migrate-dispatch) run and waited for on
#       the copy's database while the old build serves, and a Job that fails stops the rollout,
#       naming the step's error, with nothing rolled; then each Dispatch Deployment rolled in place,
#       dispatch-worker first and dispatch last under --layout split, each one pod at a time
#       (dispatch.yaml's RollingUpdate maxSurge 1 maxUnavailable 0, a new pod ready on /readyz for a
#       build with the step before an old one goes), with no scale to zero and no reset, so a
#       replay-mix window keeps its replicas and the clone's database through the roll (the
#       --rollout-at arm). Its record, <run>/rollout-SHA.json, is replay-mix's rollout.json (Output
#       files, below). With LOADTEST_CLUSTER_CHECKER set, that file becomes the run's stored-order
#       checker for SHA (Prebuilt binaries, below).
#   cluster.sh restore --namespace NS --dump-bucket BUCKET --dump-prefix dumps/<snapshot>/
#                      [--restore-service-account dispatch-copy-restore] [--jobs 4]
#       Loads a dump of production's dispatch database (agent-infra's dump Job writes one prefix of
#       the bucket per snapshot) into the run's database. For the copy's Postgres pod it stops
#       Dispatch and the listener, makes database dispatch empty, creates the restore Job
#       (manifests/restore.yaml: one pod of the Postgres image, as the restore identity's
#       ServiceAccount, the one account of the namespace that may read the bucket, with the dump's
#       prefix alone mounted read-only through the Cloud Storage FUSE CSI driver), copies the run's
#       loadgen into it and runs loadgen restore there, with the copy's DSN on the exec's standard
#       input. For a database outside the pod (up --database cloudsql, and --db-empty for a new
#       instance), the restore Job's pod reads the run's login Secret (state.json cloudsql
#       login_secret, keys user and password) as secretKeyRef env and composes each DSN in its own
#       sh, with sslmode=require, so no part of the login is on a command line or in a recorded file;
#       psql takes it in its environment. There it runs, in order, each step stopping it: the target
#       guard on database postgres with -restore-create, which admits it only while the server holds
#       no database dispatch, so an instance that holds one is refused before anything is written,
#       naming it; create database dispatch; the guard on dispatch; loadgen restore; and create
#       extension pg_stat_statements; then it reads the recorded source and the database's size.
#       loadgen restore refuses, before it loads anything, a manifest that lacks a field, has another
#       format or names other masked columns than the masking decision's, a part whose SHA-256 or
#       size differs (naming it), a dump whose snapshot is more than 24 hours before the restore's
#       own start, which starts the copy's build, printing both times, and an extension the dump
#       creates that the server does not offer; it then creates the dump's extensions, loads the
#       parts in the manifest's load order and records the dump, with the restore's start, as the
#       copy's source in the database. restore deletes its Job, records the dump's snapshot, the
#       restore's start and the database's size in state.json, prints both times and the size, and,
#       on the pod, refuses a restored database that the claim up sized
#       (--source-size-gib, --claim-multiple) cannot hold at that multiple with 30% free. Its log is
#       <run>/logs/restore.log. A restore that fails leaves state.json's restore unfinished, which
#       copy refuses; one that succeeds leaves the dump's snapshot, which copy reads in place of
#       --recovery-point.
#   cluster.sh copy --namespace NS --private-projects KEYS|none
#                   [--multiple M | --baseline-documents N --baseline-comments N --baseline-asks N]
#                   [--recovery-point RFC3339-UTC [--build-start RFC3339-UTC]] [--resume]
#       Makes production's data at a multiple on the run's database -- the copy's Postgres pod,
#       which restore loaded, or the database outside the pod that up named -- and ranks both the
#       source and the copy, in five steps, every loadgen step run in the runner pod, which
#       composes the database's DSN from its own secretKeyRef env (no part of the login is on a
#       command line): (1) the target guard (again, since copy may run in a later shell than up);
#       (2) the source's ranking -- loadgen copy -make-rank-copy makes dispatch_rank, a file copy of
#       the source on the same server, the guard checks it, dispatch-rank (manifests/dispatch.yaml
#       rendered a second time with DISPATCH_NAME=dispatch-rank on dispatch_rank) is applied, scaled
#       to one and waited on, loadgen copy -rank -rank-side clone runs through it, then dispatch-rank
#       is scaled to 0 and deleted and loadgen copy -drop-rank-copy drops dispatch_rank, whose disk
#       the multiply needs; (3) the multiply, loadgen copy at --multiple M, or, without it, at the
#       smallest whole multiple that brings every kind the copy counts to its floor, ten times its count of
#       2026-12-01 (the --baseline-* counts of documents, comments and asks are read from
#       production and have no default; the other kinds' counts are the baseline of 2026-12-01), with
#       -private-projects KEYS, resumable through public.loadtest_copy_progress under the run id,
#       and refused before it writes when the chosen multiple is above the --claim-multiple up
#       sized the claim for; (4) scale the copy's Dispatch up (one replica), wait until it serves,
#       then loadgen copy -probe-projects through it and loadgen seed-finish; (5) loadgen copy
#       -rank -rank-side copy through it, so copy.json is complete: it ends the copy's build and
#       records the time the copy is ready, once (copy.json's ready_at). The copy's source is the
#       restored dump, whose snapshot and build start (the restore's start) the copy reads, or, on
#       a database no restore loaded, a source whose snapshot time --recovery-point gives (required
#       there, refused after a restore) and whose build start, that database's creation,
#       --build-start gives (required for a database outside the pod, refused after a restore; a
#       seed's is its snapshot). The copy refuses a build that starts more than 24 hours after the
#       snapshot. copy.json records the source with its build start and how the multiple was chosen
#       (floors, source and copy counts), and copy prints the snapshot time, the build's start, each
#       kind's count in the source and the copy beside its floor, the multiple and, in step 5, the
#       time the copy is ready. A missing or malformed flag is refused by name before any
#       step. A refused target guard ends copy with the guard's message, exit 1, and no Dispatch
#       scaled above 0. copy creates and deletes no database but dispatch_rank.
#       --private-projects 'none' means no private project. The runner leaves copy.json,
#       census-<snapshot>.md and the two rankings in its step directory /work/copy; the Job has
#       no Dispatch credential, so replay-mix writes them to the Job's log rather than uploading
#       them. --resume skips the source's ranking when it is already in /work/copy and runs the
#       multiply again (which itself resumes).
#   cluster.sh replay-mix --namespace NS NAME --mix FILE --rate-multiple R --session-multiple S
#                 --mix-hour day|peak|HH --duration D [--warmup 30s] [--probe both|one]
#                 [--hot-set-relations FILE] [--graph-bound KIND>N|KIND>=N]...
#                 [--merges-per-day N [--merge-views N]]
#                 [--fault-delay '<METHOD> <route>=<duration>'] [--fault-plant '<METHOD> <route>=<key>']
#                 [--kill-at OFFSET --kill dispatch-pod|outbox-holder]
#                 [--rollout-at OFFSET --to-commit SHA [--to-image REF@sha256]]
#                 [--fleet SHAa:N,SHAb:N [--fleet-image SHAa=REF,SHAb=REF] [--drain-at OFFSET --drain SHA]]
#                 [--rollback-after-ddl SHA [--to-image REF@sha256]]
#                 [--mix-change 'move F <METHOD> <route> -> <METHOD> <route>' | 'add ...']
#                 --embed-sample FILE | --embed-no-record WHY --stub-embed-latency D [--embed-query-delays FILE]
#                 --stub-embed-documents-latency D [--webhook-rates FILE | --webhook-no-record WHY]
#                 [--background-multiple M --phase-duration T --embed-pending N
#                  [--background-base FILE --phase-pending P]]
#       For a run whose copy is up (its Dispatch scaled above 0), on either database. Replays
#       the saved day's mix FILE (loadgen mix-fetch) against the copy inside the run's Job, into
#       steps/NAME. It applies the headless Service dispatch-pods so the sampler reaches each
#       Dispatch process on its API port, 8766, where Dispatch serves /metrics (the copy's Dispatch
#       carries DISPATCH_FINAL_METRICS_LOG=1 from up), follows
#       each Dispatch pod's log for its life (kubectl logs -f, a pod a rollout or kill replaces its
#       own file), starts the per-process sampler (loadgen scrape-processes) and loadgen
#       pg-statements (statements and the lock waits and, with -meaning-graphs -bound of each
#       --graph-bound as given, the meaning graphs' state) at the window's start, runs loadgen run
#       -source mix with the mix, the copy's copy.json and the copy's DSN, sends pg-statements its
#       SIGTERM at the measured window's end before the drain, keeps every Dispatch process up for a
#       drain of 60 s and two scrape intervals, writes pods.json, lists every pod of the run and
#       records each pod the cluster disturbed (disturbed-pods.json, below), stops the sampler,
#       writes <step>/images.json and runs loadgen fleet-peers (the copy's DSN) for
#       <step>/fleet.json, stops each Dispatch pod so it writes its final metrics lines, collects
#       the step's files, and,
#       where the database is the copy's Postgres pod, writes the database's CPU over the window,
#       db-cpu.json, from the Postgres container's cgroup samples (loadgen pod-cpu; a database
#       outside the pod has its CPU read from Cloud Monitoring by the judge), then runs loadgen
#       judge-input and loadgen job-files in the runner so the judge's input, fleet.json, copy.json,
#       db-cpu.json, layout.json, rollout.json, hub-store.json, the background counts and the final
#       metrics lines reach the Job's log; layout.json, rollout.json, hub-store.json and the run's
#       cgroup.jsonl go into the runner's step directory first, where judge-input reads them. The
#       judge is no cluster.sh command: loadgen judge, in the issue pod, reads that log and gives
#       the verdict (-floors tenfold for the ten-times run). With --probe both|one it
#       passes -probe to loadgen run (the access probe). --warmup D is loadgen run's warm-up before
#       the measured window (default 30s). --hot-set-relations FILE (one relation a line, # a
#       comment) goes into the step directory and to loadgen pg-statements -hot-set-relations,
#       which sizes each listed relation at the window's start. Each --graph-bound is a kind's
#       exact-read bound in the server's build, as loadgen meaning-bounds prints it, KIND>N or
#       KIND>=N, held to that form alone (graph-walkable and pg-statements refuse a kind they do not
#       know, and a catalog holding a kind given no bound); with none, pg-statements reads no
#       meaning graph, and the step's meaning-graphs.json, which job-files ships, records
#       meaning_graphs null and why. --embed-query-delays FILE goes into
#       the runner, to loadgen stub-embed -query-delays (the stub embedder's delays by query) and to
#       loadgen judge-input -embed-query-delays, which reads it beside the stub embedder's log, copied
#       into the step directory as stub-embed.log; the run's build must carry stub-embed
#       -query-delays. --merges-per-day N runs loadgen run's
#       merges driver, merging the copy's open heads that the GitHub fake's run seeded
#       (/work/copy/seeded-heads.json) at N a day, with --merge-views N delivery views open while
#       it does; it needs a run with --github-fake. Before the pre-window phase and the window,
#       loadgen delivery-settings gives a copy that holds none the delivery settings the driver
#       reads, as the replay's personal token, and keeps its record beside the copy
#       (/work/copy/delivery-settings.json, loadgen run -merge-settings); a refusal stops the run,
#       naming its message. The arms: --fault-delay and
#       --fault-plant set the server's two test hooks (DISPATCH_TEST_HOOKS=1) before the run;
#       --kill-at deletes, with --grace-period=0, one Dispatch pod (--kill dispatch-pod) or the pod
#       holding the outbox publisher's lease dispatch-outbox (--kill outbox-holder, the Dispatch
#       process whose /healthz reports outbox_publisher true, read per pod); --rollout-at releases
#       --to-commit's image onto the copy at its offset as cluster.sh rollout does (its migrate Job
#       first, then each Deployment one pod at a time), into <step>/rollout.json, and a migrate Job
#       that fails stops the run's loadgen jobs and the run, naming the step's error; --fleet runs
#       two builds, each a dispatch-<short sha> Deployment of SHA's image at N replicas behind the
#       one dispatch Service, each started with its own probe, migrate step, setting and readiness
#       (the migrate step, above), a failed step stopping the run before the window, and --drain-at
#       scales the build of --drain's SHA to 0 at its offset;
#       --mix-change is loadgen run's -mix-change, the run's own change of the saved mix.
#       --rollback-after-ddl starts SHA's server on the head-migrated copy after the run, with its own
#       probe, migrate step, setting and readiness (a failed step stops the run), and reports
#       whether it serves (its /readyz or /healthz answer, or the refusal it logged). images.json
#       and loadgen fleet-peers run for every run, a --fleet run's two builds or the one build. Each
#       build's image comes from image_for_commit, the route up uses, which reads GitHub (gh api) to
#       walk to an image; in in-cluster mode, which has no GitHub credential, each build's image
#       comes by digest as a flag instead (--fleet-image <sha>=<ref@sha256> per --fleet build,
#       --to-image for a --rollout-at or --rollback-after-ddl build), refused by name when missing
#       before anything is applied; tenfold passes these through.
#       The background work: each step counts every loop the load test covers at the window's start
#       and end (loadgen background -phase start|end -multiple M, 1 without --background-multiple, in the runner, on the copy's DSN and
#       its NATS, into <step>/background-start.json and background-end.json), and each file lists
#       each loop it leaves out, with its reason. Every run first starts the copy's stub embedder,
#       before the start's count: loadgen stub-embed in the runner pod, with the run's throwaway key
#       (state.json secrets.stub_embed_key, the run's Secret STUB_EMBED_KEY, on the job's standard
#       input), answering each meaning search's embeddings call at times drawn from --embed-sample
#       FILE (Dispatch's request lines of meaning searches of the named day, at most 1 MiB), or,
#       with --embed-no-record WHY, after --stub-embed-latency D (a whole number of ms or s above
#       0), the answer time state.json keeps as stub_embed, and each document embedding call, which
#       production's record holds no line of, after --stub-embed-documents-latency D (required, the
#       same shape; stub_embed_documents); behind the Service stub-embed, its certificate
#       in ConfigMap stub-embed-cert; and rolls each Dispatch Deployment to the embedder
#       (DISPATCH_EMBEDDER=azure at https://stub-embed.<namespace>.svc:8443, SSL_CERT_FILE its
#       certificate), so the window embeds in production's form. The stub embedder stops at the
#       run's end. A run of a copy with --github-fake holds, from before the pre-window phase to the
#       run's end, the copy's sessions subscribed to pull request topics, whose pull requests the
#       listener owes merge-state reads of: loadgen pr-subscribers in the runner pod, on the
#       listener's token by file, holding production's peak of subscribed pull requests and their
#       sessions on the named day (the binary's pr-subscriptions-2026-11-30.json) times M (the
#       run's --background-multiple, else the copy's multiple) on the seeded heads, its record
#       <step>/pr-subscribers.json; a job that registers none stops the run, naming its log.
#       --webhook-rates FILE (loadgen webhook-rates' file, the named day's deliveries to
#       production's listener; it needs --github-fake) runs loadgen webhooks through the warm-up and
#       the window at --rate-multiple times the day's rate of each event, signed with the listener's
#       secret (state.json secrets.github_webhook_secret, on the job's standard input), each delivery
#       naming a seeded head, those that owe a merge-state read at the day's shares of the subscribed
#       pull requests (-subscribed <step>/pr-subscribers.json), into <step>/webhooks.json. The sender
#       is the only producer of what CI verify and the intakes work on, so a run of the pre-window
#       phase on a copy with --github-fake needs --webhook-rates, or --webhook-no-record WHY, the
#       words that state the named day holds no delivery, which the log gives; a run without the
#       phase, a control or a reduced one, may leave both out.
#       The named day: --embed-sample and --webhook-rates are of the mix's named day (its
#       source.from to source.to), and so is each sample up kept the day of (state.json
#       named_days, up's help); one of another day, or a state.json that records none, is refused
#       by name before anything of the replay is made.
#       --background-multiple M (1 to 100; it needs --phase-duration T, --embed-pending N and a copy
#       of --layout split) is at most the copy's multiple, read from
#       the runner's /work/copy/copy.json before anything of the replay is made, since the phase
#       writes each of its items to M replicas; a larger M is refused, naming both. It
#       runs the pre-window phase before the window, each step stopping the run on a failure, naming
#       it: step 0 drains the work the copy left owed in each loop the phase feeds, one read of each
#       live document the compaction sweep owes through Dispatch (one deleted or with no document
#       row is counted apart, and so is one whose read answers 410, or 404 in a project the agent
#       token does not see, as step 1 counts them, each left to the server's hourly sweep), each
#       loop beginning within its step 1 bound, or its begin bound where the server holds the work
#       back until it is due (the compaction sweep's documents), and then within twice the time its
#       first minute of draining's rate gives its work, then waits for the embedding queue to come down to N
#       pending rows, above step 0's floor (-embed-floor): 1,000 rows, or, with --background-base,
#       the larger of that and four times --phase-pending P, the pending rows the base's phase
#       added to the queue at multiple 1 for T. P is the base run's background-start.json's
#       embedding_at_raise.pending less its background-held.json's embedding.pending, given by
#       hand since the base file holds the queue at step 5 and not at step 2; and reads each loop's count B
#       (loadgen background -phase before); step 1 drains each loop the phase feeds by the server's
#       own path, each within its bound, 15 minutes in all, the coverage counts' rows at or below
#       the largest id at its start and the compaction sweep's live documents (-phase drain), then,
#       after every other drain, the check states settler until no issue holds a mark of it due now,
#       read at 0 twice, since every Dispatch pod settles and the other drains feed it; step 2
#       holds the Legion daemons' stand-in's publishing (POST /loadgen/publishing?mode=hold),
#       scales dispatch-worker to 0 and reads R
#       (-phase held); step 3 replays the mix's writes for T at --mix-hour, each sent M times at its
#       offset to a different replica (loadgen run -phase-copies M, with the merges driver under
#       --merges-per-day, which tells the GitHub fake of each merge, -github-fake), and, with
#       --webhook-rates, each delivery M times (loadgen webhooks
#       -phase-copies M), into <step>/phase/, while the Legion stand-in publishes the day at
#       multiple 1 for T, each message M times (mode=phase&copies=M&for=T);
#       step 4 scales every other Dispatch Deployment to 0 at once, recording each
#       pod's first poll (each second) that finds it gone, then back to its replicas; step 5 raises
#       each re-mark loop by M × max(B, R) − R and step 6 counts the start (-phase start -before
#       -held -multiple M, the start's count of the window); step 7 scales dispatch-worker back up
#       and the Legion stand-in's publishing to the run's multiple (mode=window),
#       and the window starts. <step>/phase.json keeps M, T, N, the stub embedder's answer time as
#       state.json records it (stub_embed) and each pod's stop; --background-base FILE (a run at
#       multiple 1's background-start.json, for M above 1) goes into <step>/background-base.json,
#       each loop's base. Each run writes
#       <step>/layout.json, and logs, as the window starts, `kubectl get deployments,pods
#       -l dispatch-loadtest/run=RUN -L dispatch-loadtest/deployment,dispatch-loadtest/api -o wide`
#       and, apart, Service dispatch's EndpointSlices with each endpoint's pod;
#       under --layout split it refuses --fleet and --rollback-after-ddl, which run a build as one
#       Deployment of every role.
#   cluster.sh replay-prepare --namespace NS [--manifest FILE] [--from-dir DIR]
#       INFRA-639's LINUX replay inputs (default manifest ../replay-2026-10-26.json) into the
#       template database dispatch_replay. Refuses, before it touches the copy, a manifest whose
#       seed is null (INFRA-639's seed is not uploaded yet) or whose seed check failed (check.passed
#       not true, version_size_mismatches or anchors_outside_logged_block not 0), an unset
#       LOADTEST_REPLAY_ISSUE, which names the issue the parts are file artifacts of (the manifest
#       names none), even with --from-dir, and a run of --layout split. Then downloads
#       (or copies from --from-dir) and verifies the parts with stack.sh replay-get's code
#       (common.sh replay_get_bundle, replay_fetch_parts) under <run>/replay/; streams the dump into
#       the Postgres pod and restores it (pg_restore --no-owner --no-privileges) into a fresh
#       database dispatch; prepares the checksum-matched immutable fixture's project creator,
#       recording the changed-event count; starts the listener, then Dispatch, which migrates it
#       (one fail-fast migrate Job for an image that carries envoy-dispatch migrate); waits for /healthz
#       (its schema_version), the block-index backfill and the quiet check (Dispatch below 0.05
#       cores over 30 s in the sampler's cgroup reads); stops both, runs vacuum analyze and
#       loadgen replay-checksum, and renames the database to dispatch_replay. Writes
#       <run>/replay-prepared.json, and keeps the manifest as <run>/replay-manifest.json. A
#       template of the same seed dump is reused.
#   cluster.sh replay --namespace NS NAME [--from 0] [--to 39m] [--typing [--typing-peers 2]
#                     [--typing-rate 5] [--typing-docs 20]] [--open-docs M]
#       The reset from dispatch_replay (refused without it), the bundle into the runner, then
#       loadgen run -allow-foreign -source replay at rate 1 over the sub-window, then the step's
#       after-work and loadgen codepaths beside the outage (historical replay readings:
#       dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md).
#       The residual <run>/replay-residual.md combines replay-residual.md's lines with the seed
#       check's anchors by placement rule and sign-flipped versions from <run>/replay-manifest.json.
#       --typing adds browser typing, and --open-docs M the open-documents drive beside the replay
#       (both below).
#   cluster.sh open-docs --namespace NS NAME --multiple M [--warmup 5m] [--duration 1h]
#                        [--updates-per-minute 1]
#       The open-documents drive alone (below), into steps/NAME: the reset, a container snapshot,
#       loadgen open-docs in the drive's Job at M × the reading's documents in project LGD, a
#       second snapshot and the crash check, then on this pod loadgen open-docs-series and
#       open-docs-judge with the target M × the reading's rows: open-docs.json, open-docs.log,
#       drive-cgroup.jsonl, series.json, judge.txt, open-docs-judge.json and REPORT.md. A drive
#       exit status other than 0, and a drive that recorded none within its wait (wait_s) and
#       needed the SIGTERM fallback, are open_docs reasons of step-failed.json. Its exit status is
#       the judge's, once every file is written: 0 on a pass, 1 on a miss; a SIGTERM that ends the
#       hold one cadence (15 s) or more before the window's end is a miss too. Refuses,
#       before it touches the copy, an M that is not a whole number from 1 to 100, a --warmup
#       that is not 0 or a whole number of s, m or h, a --duration that is not a whole number of
#       them, an --updates-per-minute not above 0, a step directory that exists, and a pod whose
#       metadata server names no GCP project.
#   cluster.sh collect --namespace NS [--upload-issue KEY]
#       Every step in the order the steps ran (meta.json start): the cross-step STORED-ORDER.md
#       (with each step's browser typing) and TABLES.md, loadgen curves into <run>/curves over
#       every step but the phase replay's, those that ran browser typing and those the
#       open-documents drive ran in (the phase open-docs, and each step with an open-docs.json),
#       loadgen codepaths in each step directory (a replay step's beside the outage, as replay
#       runs it); then each
#       phase's step directories, and the results (curves/, TABLES.md,
#       STORED-ORDER.md, each step's CODEPATHS.md and codepaths.json), as zstd tar parts under
#       24 MiB in <run>/upload/; with --upload-issue, each part goes to that Dispatch issue. A
#       failure is reported, the rest still runs, and collect exits 1. It reads the run's
#       directory on this pod and touches nothing of the copy, so --run may name a run the lock
#       does not.
#   cluster.sh status --namespace NS          the lock, the run, its hold, its daemons and its pods.
#   cluster.sh down --namespace NS [--run ID] deletes everything labelled with the run id and the
#       lock, removes the run's hold, and waits until nothing of the run is left. Before it deletes
#       anything it records each pod of the run the cluster disturbed (disturbed-pods.json, below)
#       into the run's last replay-mix step where that step wrote none, having stopped before its
#       end, else into the run's directory, and says each in its log; so does every teardown of all
#       and tenfold, the one after a failure too. A lock of
#       another run is deleted only when --run names that run. A run another PID namespace
#       started keeps its daemons: down says so, and they stop on their own (below).
#   cluster.sh hold --namespace NS [--for DURATION]   holds the run that is up for DURATION
#       (default 2h), starting its daemons again when they stopped: while the hold lasts its
#       heartbeat renews the lock with no command of the run running, so no other worker's up
#       calls it stale. Refused when no run is up.
#   cluster.sh all --namespace NS <up's flags except --dispatch-image, the layout flags, --github-fake,
#                  --github-fake-image, --ci-revisions-seed, --merge-window-sample,
#                  --merge-window-no-record, --mix and --db-empty> --profile quick|full [--manifest FILE]
#                  [--upload-issue KEY] [--keep [--keep-for DURATION]]
#       up, seed, the series, the refinement (full only), soak, replay-prepare, replay r16,
#       db-size 4 15Gi, step 1x-db4, replay r4, collect, down; any exit runs down unless --keep.
#       all packs each load phase as it ends and uploads it when --upload-issue is set. It packs
#       the replay phase after each replay.
#       Profiles: quick runs 2 min steps, a 5 min soak and 5 min replays without refinement.
#       full runs 10 min steps, a 60 min soak and 39 min replays, refining until refine.txt
#       is empty. For measured timings see
#       dispatch://INFRA-514/artifact/loadtest-historical-readings-2026-10-md.
#       A full run takes hours. Start it with setsid and redirect stdout and stderr to a file.
#       A manifest whose seed is null or fails its check skips all replay phases. If
#       replay-prepare fails, all reports the reason for skipping both replays and continues.
#       all runs no browser typing; with --browsertype-commit and --keep, the run
#       stays up for typing steps and replays named by the caller, held (--keep-for, default 2h,
#       valid only with --keep) so it does not go stale while they are typed; cluster.sh hold
#       extends that hold.
#   cluster.sh start --namespace NS --reuse-copy copy.json
#       Brings a finished copy's Dispatch up again without copying: it guards the target (the
#       copy's own guard), checks that copy.json's copy-id is a complete copy in the run's
#       database's public.loadtest_copy_progress (loadgen copy -check-complete, which refuses a
#       foreign or unfinished copy-id), stages the validated record at /work/copy/copy.json for
#       replay, and only then scales Dispatch up (one replica). A refused check or failed transfer
#       scales nothing. Once Dispatch serves, it runs loadgen seed-finish as copy does, so a copy
#       whose first run stopped before seed-finish has every fill seed-finish waits for done before
#       replay-mix: the search items fill among them, until which Dispatch refuses every search
#       (503 SEARCH_ITEMS_NOT_FILLED).
#   cluster.sh tenfold --namespace NS <up's flags except the checker and browser-typing flags>
#                  (--dump-bucket BUCKET --dump-prefix dumps/<snapshot>/ [restore's flags]
#                   --private-projects KEYS|none [copy's --multiple, --baseline-*]
#                   | --seed [--seed-multiple 1] [--seed-image REF@sha256:DIGEST]
#                   | --database cloudsql ... (--recovery-point RFC3339 --build-start RFC3339
#                     --private-projects KEYS|none [copy's flags] | --reuse-copy copy.json
#                     | --dump-bucket BUCKET --dump-prefix dumps/<snapshot>/ [restore's flags]
#                     --private-projects KEYS|none [copy's flags]))
#                  --mix FILE --rate-multiple R --session-multiple S --mix-hour day|peak|HH
#                  --duration D [--warmup 30s] [--probe both|one] [--hot-set-relations FILE] [--mix-change C] [--name tenfold]
#                  [--merges-per-day N [--merge-views N]] --embed-sample FILE | --embed-no-record WHY --stub-embed-latency D [--embed-query-delays FILE]
#                  --stub-embed-documents-latency D [--webhook-rates FILE | --webhook-no-record WHY]
#                  [--background-multiple M --phase-duration T --embed-pending N [--background-base FILE --phase-pending P]]
#                  [replay-mix fault, rollout, fleet or rollback flags]
#       The ten-times run as one Job: up, restore (on the copy's Postgres pod, the default, or, with
#       the dump's flags, into a database outside the pod that holds none yet, which up opens
#       nothing on, as with --db-empty), copy (or start --reuse-copy, on a database outside the pod),
#       replay-mix and down, in one process. Each hub claim holds this run's writes, sized from
#       --phase-duration, --duration and the two multiples before up makes it (The hub's data
#       volumes, below). On the pod, the claim defaults to the copy of
#       production's 642.6 GiB at multiple 7 with 30% free (--source-size-gib 642.6
#       --claim-multiple 7, about 6426Gi; --pg-volume or either flag overrides it), and the
#       --baseline-* counts default to the read of production's (documents 130089, comments
#       268870, asks 13293, created on or before 2026-12-01), so without --multiple the copy
#       chooses the smallest multiple that reaches every floor. The restore refuses a dump more
#       than 24 hours before its own start, the start of the copy's build; copy.json, which
#       --reuse-copy carries, records that start and the time the copy was ready, and loadgen judge
#       -floors tenfold holds the build to 24 hours after the snapshot and the replay's start to 24
#       hours after the copy was ready. The copy census uses the
#       mix's source.from / source.to for write targets. It leaves the judge's input, copy.json,
#       db-cpu.json and the final metrics lines in the Job's log and runs no judge: loadgen judge
#       -floors tenfold, in the issue pod, reads that log and gives the verdict. Any exit after up
#       runs down.
#       --seed is the source that copies nothing of production: in place of the restore, the
#       harness's seed in the copy's Postgres pod (what cluster.sh seed does: loadgen seed, seed-refs
#       and seed-finish in the runner, the template database dispatch_seed), then database dispatch
#       made again from it with the head's build serving it, then copy at --seed-multiple (default
#       1) with -private-projects none, recording the seed's created_at (seed.meta.json) as its
#       snapshot and its build's start, so the run gives no time of its own; its write targets are
#       the seed's own events before that time, since the seed wrote none on the mix's day.
#       --seed-image names an older
#       build by digest that up starts in place of the head's: it makes the seed, and the head's
#       build (--dispatch-image, or --dispatch-commit's image) is then applied in its place and
#       started on the seed, its migrate step first, so that step runs on a database the older
#       build's migrations made.
#       --seed refuses the dump's flags, --database cloudsql, --reuse-copy, and copy's --multiple,
#       --baseline-*, --private-projects, --recovery-point and --build-start, by name, and a
#       --background-multiple above --seed-multiple (the phase writes each item to that many
#       replicas), before anything is created; the claim is up's --pg-volume (default 100Gi).
#       Every sample, --webhook-rates and --embed-sample is held to --mix's named day before anything
#       is created (up's help, the named day). --background-multiple is held to the copy's multiple
#       before anything is created where the run gives it (--multiple, --seed-multiple) or reads it
#       from --reuse-copy's copy.json, and, where the copy chooses it, once it has chosen, before any
#       step of the replay. With --github-fake, a tenfold of production's data, or of the pre-window
#       phase, needs --webhook-rates or --webhook-no-record (replay-mix's help); tenfold --seed with
#       no phase, a reduced run, may leave both out.
#   cluster.sh instance --namespace NS --instance-prefix P --tool-configmap NAME --tool-key KEY
#                  [--scratch-sql-image REF@sha256:DIGEST] VERB ARGS...
#       One verb of the deployment's scratch-instance tool, the script the namespace's ConfigMap
#       NAME holds under KEY, against Cloud SQL's admin API, in a Job of its own (manifests/
#       scratch-sql.yaml: the pinned Google Cloud CLI image, or --scratch-sql-image, as the restore
#       identity's ServiceAccount, which may act on the scratch instances alone; its pod resolves
#       sqladmin.googleapis.com to Google's private API address). The prefix, the ConfigMap and the
#       key are the deployment's and so required, with no default. VERB is create PART DELETE_AFTER
#       [SHAPE] [--zone ZONE] (zone us-west1-b unless --zone names another), clone SOURCE PART
#       DELETE_AFTER (a fast clone in SOURCE's zone, SOURCE's login Secret copied under the clone's),
#       set NAME SHAPE (in place; no --zone), restart NAME, failover NAME, stop NAME, start NAME or
#       delete NAME. create and clone name the new instance themselves, P<PART>-<6 random
#       characters>, PART lower-case letters, digits and '-', at most 39 characters; its full name
#       and its login Secret come from their instance line alone. Neither is ever retried: a retried
#       one makes another instance, and the sweeper deletes an instance a failed one made at its
#       DELETE_AFTER. SHAPE is --tier TIER, --edition ENTERPRISE|ENTERPRISE_PLUS, --zonal,
#       --regional, --storage-type PD_SSD|HYPERDISK_BALANCED, --storage-gb N, --iops N, --throughput
#       MBPS, --data-cache, --no-data-cache and --flag NAME=VALUE (again for each flag). Every NAME
#       and SOURCE starts with P (lower-case letters, digits and '-', at most 78 characters),
#       DELETE_AFTER is a UTC time YYYY-MM-DDTHH:MM:SSZ after now and at most 36 hours ahead (the
#       deployment's sweeper deletes the instance and its Secret then; it is never moved), and each
#       value is checked before the Job: the verb and its arguments are the container's args list,
#       never read by a shell. The Job mounts the whole ConfigMap, whose file source-instance the tool
#       reads beside its script. The tool waits for each operation (up to 7200 s); cluster.sh waits
#       for the Job up to that and 900 s more, reads its pod's log and deletes the Job either way.
#       create, clone, set and start end with the tool's line `instance {json}` (name, its login
#       Secret, its private address, version, zone, tier, edition, availability, disk, data cache and
#       flags), kept as instance-<NAME>.json in CLUSTER_ROOT/instances (in a run, the run's
#       directory) and printed; a verb that fails exits 1 with the last lines of the tool's log (its
#       reason) and its exit status. A person runs it in a Job of run-job, as
#       dispatch-scratch-runner, which may create Jobs that run as the restore identity.
#   cluster.sh prepare --namespace NS --instance-part PART --delete-after TIME [create's SHAPE flags]
#                  --instance-prefix P --tool-configmap NAME --tool-key KEY [--scratch-sql-image REF]
#                  --prod-address IP (--dump-bucket BUCKET --dump-prefix dumps/<snapshot>/
#                     | --seed-manifest FILE --seed-issue KEY [--seed-wait D]) [restore's flags]
#                  --mark-sql FILE --guard-sql FILE --neighbour-prefix P
#                  --private-projects KEYS|none [copy's --multiple, --baseline-*]
#                  [--before-multiply-sql FILE]... [--neighbour-profile FILE --neighbour-schema FILE]
#                  [--graph-build-timeout D] [--dispatch-env NAME=VALUE]... <up's flags but the database's>
#       The prepared copy at ten times on a new scratch instance, as one Job (run-job), each step
#       timed in prepare.json: the tool's create from PART with the SHAPE flags (instance.json, its
#       name and login Secret from the tool's instance line); up --database cloudsql on them,
#       --db-instance its name and --db-empty (no default for --prod-address or the prefix; prepare
#       takes none of up's database flags itself); the restore of the dump into it (restore's steps,
#       its guard first), whose snapshot loadgen restore holds to 24 hours before the restore's own
#       start, which starts the copy's build, as the copy records it; the restored size
#       against the instance's disk: the restored bytes times --multiple (1 without it) over 0.7
#       above instance.json's dataDiskSizeGb (in GiB) stops prepare, naming both, and the largest
#       multiple the disk holds with 30% free is the multiply's -max-multiple, so a multiple the
#       floors choose above it is refused before the multiply writes (prepare.json's disk); the
#       mark, right after the restore and the target guard and before anything else connects (mark):
#       in the SQL pod as the restoring login, the copy's guard --guard-sql FILE (psql -v copy_host,
#       prod_address, neighbour_prefix --neighbour-prefix and instance_prefix --instance-prefix),
#       then the mark --mark-sql FILE (psql -X -v copy_host the instance's address, prod_address
#       --prod-address and copy_instance its name), which makes copy_scratch.marker and refuses
#       another client session or database or a copy already marked, so a mark that fails stops
#       prepare naming psql's error, then the guard again (prepare.json's mark {sha256, at,
#       instance}, guard_sha256, guard_before and guard_after, each refused or passed); the
#       head's migrate Job on dispatch (migrate, for a build that carries the step; a build without
#       it migrates at its fill server's boot); each --before-multiply-sql FILE, in the order given,
#       once on dispatch in the SQL pod (psql -v ON_ERROR_STOP=1) behind the target guard
#       (before-multiply-1, -2, ...), in a session of its own, while a second session, once the
#       first holds a lock on a table, takes on that table the lock a write takes (ROW EXCLUSIVE)
#       with lock_timeout 1s in a transaction it rolls back: prepare.json's before_multiply gives
#       each file's table and blocks_writes (true where that lock timed out, false where it was
#       taken or the file held no lock on a table while the second session looked, null with
#       lock_error where it failed otherwise); dispatch's settings and extensions (settings: the
#       sha256 of SHOW ALL's name=setting lines in byte order, their count, track_io_timing and each
#       extension's name and version), where a track_io_timing off stops prepare, naming it, as
#       the statements' read times are zero without it (before up, the instance's track_io_timing
#       flag as the tool's create answers it, and where that is not on the tool's set of --flag
#       track_io_timing=on, which keeps its other flags, with its answer read again: a flag still not
#       on stops prepare, naming it; prepare.json's track_io_flag {read, set, after}); the meaning_vectors fill on dispatch by
#       dispatch-fill, a Dispatch with no NATS,
#       until public.meaning_vectors_fill is done, read in the SQL pod every 30 s for at most
#       --graph-build-timeout (default 20h, the most a fill or a meaning-graph build at ten times may
#       take; it is also each seed-finish's -timeout below, its job bounded by it and 30 min more),
#       then dispatch-fill stopped and deleted (fill), where a fill paused for a backup stops
#       prepare before that server starts; every meaning graph its pass built, each index named
#       <partition>_hnsw on a partition of meaning_vectors, dropped, the list, its query and each
#       drop in prepare.json's meaning_graphs_dropped (drop-meaning-graphs); the tool's clone of the
#       instance, PART-m1, which the sweeper deletes
#       12 hours on (clone-m1). Then two sides at once, of which a failure of either stops prepare
#       and deletes the clone: on the clone, behind its guard, dispatch-m1, a Dispatch with no NATS,
#       and loadgen seed-finish -only meaning_vectors, which waits for the graphs built at multiple
#       1, then dispatch-m1 deleted (graph-build-1x), loadgen hnsw-count -multiple 1 on the clone
#       into hnsw-m1.json, of each HNSW index of embeddings and of meaning_vectors' partitions
#       (hnsw-m1), and the clone deleted (delete-m1); and on the instance, copy at --multiple or the
#       floors' multiple (copy, and its steps: ranking, the source's; multiply; probe, the probe
#       projects), whose ranking of the copy runs with -defer-ready, as the copy's build goes on past
#       it, and whose seed-finish waits for the fills after the multiply and for the graphs
#       built at the multiple (fills-after-multiply), and its parts, each from the copy's Dispatch's
#       start, which begins them, to seed-finish's read of it settled (the line after its wait in
#       its log): graph-build-sized (meaning_vectors), search-items-rebuild (search_items_fill) and
#       word-counts (the term statistics totals). Once both are done, loadgen hnsw-count at
#       copy.json's multiple on dispatch
#       with -compare hnsw-m1.json (hnsw-m10), which refuses each index whose bytes or distinct
#       indexed values are below 0.9 times the multiples' ratio times its count at multiple 1,
#       naming it (loadgen hnsw-count -h), and prepare stops there, before the freeze: such a copy
#       is no copy at ten times. Then the largest meaning graph's build time: the meaning graph of
#       the most bytes in hnsw-m10.json, and the took= of the copy's Dispatch pods' log line
#       'dispatch: built a meaning vector index' whose index= names it (prepare.json's
#       largest_graph: index, bytes and build_took_s; null, with largest_graph_note saying why,
#       where no such line names it). A Dispatch with no NATS is dispatch.yaml rendered under its own
#       name, Services and role label, as dispatch-rank is, on its database's address and login,
#       without the GitHub fake's settings (the App's and the merge window's), with the run's
#       --dispatch-env and DISPATCH_NATS_DISABLED=1 set on it and ENVOY_ACCOUNT_TOKEN_FILE taken off:
#       it fills and builds the graphs, and opens no NATS connection, publishes nothing and resends
#       nothing through the copy's listener. The instance's databases, pg_database's names, read in
#       the SQL pod (databases; prepare.json's databases_before_neighbours). With
#       --neighbour-profile FILE (loadgen neighbour-profile's) and --neighbour-schema FILE (loadgen
#       neighbour-schema's; each needs the other), loadgen neighbour-seed -profile -schema then makes
#       the test-owned databases loadtest_neighbour_* the shared shape runs' neighbour load runs on,
#       from the runner on the instance's DSN (neighbour-seed). Then VACUUM (FREEZE, ANALYZE) and
#       CHECKPOINT on dispatch in the SQL pod, which end the copy's build: its ready time is frozen_at,
#       the copy server's now() read once the checkpoint has ended, which loadgen copy -mark-ready
#       writes once into copy.json's ready_at (a ready_at already there stops prepare); loadgen
#       job-files of instance.json, copy.json, the
#       census and the rankings, hnsw-m1.json, hnsw-m10.json, prepare.json (the instance, whose name
#       is the prepared copy's; the dump's snapshot, as snapshot; each step's start and end;
#       frozen_at; the database's size,
#       the dropped graphs, the run's
#       --dispatch-env, the restore's start (build_started_at) and --graph-build-timeout, and the records above) and
#       neighbour-seed.json to the Job's log; and down, which keeps the instance
#       until --delete-after, when the sweeper deletes it: shape and derive clone it before then, and
#       every shape run starts within 24 hours of the copy's ready time, which the judge holds it to
#       (run.ready_to_start_hours). Any failure after the create runs down and leaves the instance for a
#       person to read, naming it and its delete command. prepare refuses a --flag of
#       shared_buffers or effective_cache_size: every shape keeps Cloud SQL's default of each. Each
#       --dispatch-env NAME=VALUE is up's (above): set on every Dispatch Deployment the run starts,
#       dispatch-rank among them, before it serves. derive takes none: it starts no Dispatch. The
#       instance's memory over each step is Cloud Monitoring's, which the issue pod reads over the
#       step's times: the Job has no Google identity.
#       --seed-manifest FILE (a schema 1 replay manifest, the named day's, whose seed the dry run
#       copies) restores the manifest's seed in place of a dump: --seed-issue KEY is the issue whose
#       file artifacts its parts are, and --seed-wait D (default 60m, below the restore's own
#       deadline) how long the restore waits for them; --dump-bucket and --dump-prefix are refused
#       beside it, and so are a manifest with no seed, a failed seed check or no seed.bytes and a
#       --multiple other than 1, which it copies at (1 without it), each before the create. After
#       up, loadgen replay-creator-sql must accept the seed's dump_sha256, the immutable fixture it
#       prepares, or prepare stops before the restore. The restore Job is the dump's, as the
#       restore identity, with no dump mounted and its /work sized for the seed's parts and their
#       joined dump; behind the same guards, loadgen restore -seed-manifest writes
#       /work/seed/waiting and waits at most --seed-wait for the parts the issue pod's carrier
#       (seed-carry --job, the name of the run-job --own-names Job that runs prepare) copies into /work/seed, until its ready; with none it
#       ends, naming the wait (on one line of RUN_DIR/logs/restore.log, whose last lines prepare's
#       error quotes); then it refuses a part whose size or SHA-256 differs and joined parts that
#       are not the seed's dump_sha256, before it loads anything, and records the seed as the
#       copy's source (kind seed, the manifest's name, the dump's SHA-256, the issue, the end of the
#       replay window as its snapshot, the restore's start). After the mark, replay-prepare's
#       preparation of the seed, in the SQL pod behind the copy's guard (seed-fixture): the restored
#       seed's migration held to the manifest's seed.migration, loadgen replay-creator-sql's
#       statement, whose record must say it ran on that dump and changed LINUX's one creation event
#       to person-seed, and the older id map moved under the names loadgen reads; then the head's
#       migrate step and the copy as above. state.json's restore and prepare.json's seed ({manifest,
#       dump_sha256, issue, fixture_preparation}) name the seed; prepare.json's snapshot is null.
#   cluster.sh seed-fetch --namespace NS --manifest FILE --issue KEY --dir DIR
#       In the issue pod: the manifest's seed's parts, file artifacts of KEY, fetched one at a time
#       into DIR, each kept where its SHA-256 matches, else downloaded (through the dispatch CLI,
#       dispatch api --path, where DISPATCH_TOKEN_FILE is unset), and refused and deleted where its
#       SHA-256 differs; then the joined parts held to seed.dump_sha256.
#   cluster.sh seed-carry --namespace NS --job JOB --manifest FILE --dir DIR [--wait D]
#       In the issue pod: seed-fetch's parts in DIR carried into the restore pod of prepare's Job JOB,
#       which run-job --own-names must run (seed-carry finds the one running pod of the restore role
#       of the Job JOB-restore; several refused), once its restore waits (/work/seed/waiting), at most
#       --wait (default 3h) from its start: each part in the manifest's order copied to
#       /work/seed/<part>.part and moved to its name, one already there whose SHA-256 matches
#       skipped, then /work/seed/ready, last. A refused kubectl call stops it, quoting kubectl's
#       answer: a missing grant to report.
#   cluster.sh derive --namespace NS --prepared NAME --instance-part PART --delete-after TIME [set's SHAPE flags]
#                  --instance-prefix P --tool-configmap NAME --tool-key KEY [--scratch-sql-image REF]
#                  --prod-address IP --shapes NAME[,NAME...] <up's flags but the database's>
#       A derived copy, made once for shape runs to clone, as one Job (run-job): the tool's clone of
#       the prepared (or derived) instance --prepared, its full name, from PART (its name and login
#       Secret from the tool's instance line) and, given SHAPE flags, its set to them (for example a
#       clone of the PD-SSD prepared copy set to N4 and HYPERDISK_BALANCED);
#       up --database cloudsql on the clone, behind its target guard; the dump's snapshot the clone
#       holds, its restore record's snapshot_time (loadtest_restore.source), read in the SQL pod;
#       VACUUM (FREEZE, ANALYZE) and CHECKPOINT on dispatch; loadgen job-files of instance.json and
#       derive.json (the instance cloned, the clone, each step's start and end, the database's size,
#       and for the campaign's move route dump_snapshot, finished_at, the end of the checkpoint,
#       frozen_at, the copy server's now() once the checkpoint ended,
#       disk_type, the clone's dataDiskType, and shapes, --shapes: the shapes it serves, each of
#       lower-case letters, digits and '-', once) to the Job's log; and down, which keeps the clone
#       until --delete-after. Any failure after the clone runs down and leaves the clone for a person
#       to read, naming it and its delete command.
#   cluster.sh shape --namespace NS --prepared NAME --instance-part PART --delete-after TIME [set's SHAPE flags]
#                  --instance-prefix P --tool-configmap NAME --tool-key KEY [--scratch-sql-image REF]
#                  --prod-address IP --reuse-copy copy.json (--neighbour-profile FILE
#                  [--neighbour-conns N] [--neighbour-start-minute S] | --drop-neighbours)
#                  --wave N --run-kind first|second|control|control-delay|rerun|ladder
#                  [--keep-instance] [--base-build] [--dispatch-env NAME=VALUE]... [--graph-bound KIND>N|KIND>=N]...
#                  [--prewarm-log-pattern TEXT] [--headroom F[,F...] --headroom-duration D]
#                  [--prewarm STEP[,STEP...] --prewarm-duration D --prewarm-at OFFSET
#                   [--prewarm-past-60 ID [--prewarm-past-60-size D] --prewarm-scope-bytes N]]
#                  [--hub-claim-bytes N] [--pause-after-measured --pause-max D]
#                  [--start-by T]
#                  <up's flags but the database's> <replay-mix's flags, --warmup of 30m or more>
#       One shape's run, as one Job: the tool's clone of the prepared (or derived) instance from
#       PART (its full name and login Secret from the tool's instance line, which every later verb
#       and up take) and, given SHAPE flags, its set to them, each verb's request and return times in
#       verbs.json; up --database cloudsql on the clone's address and its login Secret (the clone's
#       own, which the tool names), with --dispatch-env on every Dispatch Deployment before it
#       serves; start --reuse-copy with the copy.json of the copy the run clones (a derived copy's runs,
#       its prepared copy's); dispatch's settings and
#       extensions, read in the SQL pod as prepare reads them (shape.json's settings), where a
#       track_io_timing off stops the run before its replay, naming it (before up, the clone's
#       track_io_timing flag as the tool's last answer gives it, set on through the tool where it is
#       not, as prepare does: shape.json's track_io_flag); replay-mix shape with every
#       replay-mix flag given (its arms, --fault-delay among them, --warmup, --hot-set-relations and
#       --embed-query-delays), which ships instance.json (the tool's last answer) with the step's
#       files; the headroom steps; the prewarm steps; with the clone still there (with
#       --keep-instance too, before the campaign's delete), every column of each related_checks row
#       created in the measured window (the measured step's meta.json window_start to window_end), read
#       in a SQL pod as psql's one JSON document {"columns": [names in the table's order, from the
#       catalog], "rows": [[values in that order]]} into related-checks.json (none where the
#       measured step replayed nothing, and a failed read is said, not fatal); verbs.json, shape.json
#       (the run's --dispatch-env, each --graph-bound, the neighbour load's connections, each graph
#       wait's start and end, the void or late step, each prewarm-rate exit, the prewarm gate's read,
#       the settings, and the measured warm-up), run.json and related-checks.json to the Job's log;
#       down; and the tool's delete of the clone unless --keep-instance. Any exit after the clone
#       runs down and that delete (or, with --keep-instance, names the clone and its delete
#       command). The measured replay's warm-up at the ten-times rate is --warmup, which shape
#       refuses under 30 minutes.
#       On a clone whose data cache is on (instance.json's dataCacheEnabled) it lasts until the
#       cache grows by under 1% in 10 minutes, for at most 2 hours: the Job has no Google identity
#       and reads no Cloud Monitoring series, so the campaign in the issue pod reads the cache's
#       growth (cloudsql.googleapis.com/database/data_cache/bytes_used) and, once it holds, touches
#       /work/steps/shape/warmup-done in the runner pod, the one pod of the Job <run's prefix>runner
#       (kubectl -n NS get pod -l job-name=<run's prefix>runner; state.json's runner_pod, and a line
#       of the run names it): kubectl -n NS exec <pod> -c runner -- touch
#       /work/steps/shape/warmup-done. The measured replay's loadgen run and its neighbour load take
#       -warmup 7200s -warmup-min <--warmup> -warmup-end-file that file, and end their warm-up at it,
#       once --warmup has passed, or at 2 hours. shape.json's warmup gives whether the cache is on,
#       that file (null without the cache), the warm-up's least and most seconds, and the measured
#       replay's own record of it (summary.json's warmup: its start, its end and what ended it).
#       What follows the window follows the one loadgen run opened, as its meta.json gives it once
#       written: a timed arm of the measured replay at or past --warmup waits for the window and
#       fires that far past --warmup into it, and pg-statements and the neighbour load stop when the
#       run ends its window. --webhook-rates, which sends for a planned time, is refused with
#       --data-cache. The hub's claims hold that warm-up where the SHAPE flags give --data-cache; a
#       clone with the cache on that no --data-cache turned on stops the run before its replay. Before the
#       measured replay's warm-up and each headroom step's, once Dispatch serves, the Dispatch pods'
#       log lines holding --prewarm-log-pattern (default 'meaning vector', which the prewarm's lines
#       of each build hold, its pass's and its session reads'), each after "<pod>: ", stream into
#       the runner's /work/steps/<step>/prewarm-log.txt as they come (a step after the measured
#       one's is prewarm-log-<step>.txt, a prewarm step's <step> its id: one Job log holds every
#       step's files, and a name there is one file), while loadgen
#       graph-walkable -pg-file <the clone's DSN> -wait -interval 5s -stall-log that file
#       -stall-after 30m [-deadline T] -bound 'KIND>N'... -out /work/steps/<step>/graphs-warm.json
#       (graphs-warm-<step>.json after the measured step, which also ships its judge-input.json,
#       meta.json and summary.json as judge-input-<step>.json, meta-<step>.json and
#       summary-<step>.json, and its fleet.json, images.json, layout.json, stand-ins.json,
#       hub-store.json, background-start.json, background-end.json and meaning-graphs.json, where
#       it has them, likewise as <name>-<step>.json) waits in the runner until the meaning graphs are walkable. Each -bound is a --graph-bound as
#       given, a kind's exact-read bound in the server's build (replay-mix's), and shape needs one at
#       least; graph-walkable refuses a catalog holding copies of a kind no bound names (exit 4,
#       below). T, given to the measured step's wait
#       alone, is --start-by where given, else the dump's snapshot (--reuse-copy's
#       source.snapshot_time) plus 24 hours, after which its replay may not start, since the judge
#       holds the measured replay's start to 24 hours of it (run.dump_age_hours); a headroom step may
#       start after it, so its wait has no
#       deadline. The stream stops when it returns, and loadgen prewarm-rate -log <that
#       file> -out prewarm-rate.json (prewarm-rate-<step>.json after the measured step) reads the
#       log whatever its end (its exit 1, no pass ended, is recorded in shape.json's
#       prewarm_rate_exit, not fatal); job-files ships graphs-warm.json and
#       both prewarm files with the step's files. Exit 0 goes on. Exit 1 (gave up: the log stalled)
#       makes the step void for a cold graph, not failed, and exit 3 (the measured step's deadline
#       reached) makes the run late, not void: either way job-files ships those three files, no
#       replay of that step or any later one runs, and the run ends with exit 0 (but a run late
#       from its own steps, below), its record, down
#       and the clone's delete; for a late run without --start-by shape.json records late true, the step, the
#       snapshot, the deadline
#       and "the shape's own prewarm wait would have started the run after the dump turned 24
#       hours old: the run is late, and the campaign's late-run rule decides whether its shape stops
#       or the run moves to the next dump", and a line says to tell the architect. Exit 4 (a stall
#       log it cannot read, or a catalog kind no --graph-bound bounds) and any other exit stop the
#       run. Each --headroom factor F (a number above 1) is one more replay-mix step, headroom-F,
#       after the measured one, at --rate-multiple and --session-multiple times F for
#       --headroom-duration, with no timed arm of the measured replay.
#       Each --prewarm step, restart, stop, restart:NAME=VALUE[,NAME=VALUE...] or
#       stop:NAME=VALUE[,NAME=VALUE...] (a restart, or a stop and start, whose step carries server
#       settings: each NAME a DISPATCH_ setting, at most once in the step, each VALUE on one line,
#       holding no comma, and a NAME=VALUE item belongs to the KIND: step before it), each at most
#       once, whatever the order of its settings, is one prewarm step,
#       prewarm-ID in the order given, ID its kind or, for a later one of a kind, KIND-N
#       (prewarm-restart-2): one more replay-mix step at the same mix and multiples for
#       --prewarm-duration, with no timed arm of the measured replay, after Dispatch is started
#       again. Before that start, one set env on every Dispatch Deployment sets each of the step's
#       settings, and each setting an earlier step set that this one does not carry goes back to
#       the run's --dispatch-env value (or is unset), so Dispatch serves with all of them before
#       the restart; prewarm-arm-<step>.json and shape.json (prewarm_steps) name them as settings,
#       {NAME: VALUE}; a stop step is timed, as a restart is, from the first connection accepted
#       after the instance's start (accepting_at), and nothing restarts Dispatch or the instance
#       between its stop and that connection. A malformed step or setting, a NAME twice in a step
#       and a step twice (but the step --prewarm-past-60 names, below, which may repeat an earlier
#       one) are refused, naming
#       it. At --prewarm-at into the
#       step the run calls the tool, restart for a restart, and stop then start for stop, which
#       empties Enterprise Plus's data cache, recording the request and the tool's return; from the
#       request on the runner tries a fresh connection to dispatch once a second, and the first one
#       accepted after one refused is when the instance accepts connections again (restart_at,
#       accepting_at and restart_to_accepting_s in prewarm-arm-<step>.json and shape.json's
#       prewarm_steps, and prewarm-report's -accepting-at, at most 1800 s); after the tool's return the
#       runner tries a fresh connection to dispatch once a second until one is accepted (the ready
#       time, its source the first accepted connection, at most 1800 s); then, with the pods'
#       prewarm lines streaming into the step's prewarm-log.txt as above, loadgen graph-walkable
#       -wait -interval 5s -stall-log that file -stall-after 30m -timeout <the rest of the step's
#       window> -bound 'KIND>N'... -out graphs-warm-<step>.json, a runner job, waits until the meaning
#       graphs are walkable again (its exit 1, not back by then, the log stalled or the step's yield,
#       is recorded, not fatal; exit 4 stops the run), and loadgen prewarm-rate reads the log;
#       prewarm-arm-<step>.json records the times and that exit. After the step, loadgen
#       prewarm-report -step <its directory> -name <step> -restart-at <request time> -ready-at <ready
#       time> -walkable graphs-warm-<step>.json -out prewarm-<step>.json in the runner, which
#       job-files ships with the arm's record and graphs-warm-<step>.json. A replay running while
#       Cloud SQL restarts meets failed requests: a prewarm step is never the judged window.
#       Each replay-mix step writes its name, one line, into the runner's /work/steps/current as it
#       starts, which the campaign reads (kubectl -n NS exec <runner pod> -c runner -- cat
#       /work/steps/current) before it touches a step's yield file, /work/steps/<step>/yield, when a
#       run waits for this run's place, or its fix-room file, /work/steps/<step>/fix-room, where a
#       named fix to the recall check would no longer fit after step 5. Each prewarm step's loadgen
#       run takes -window-end-file
#       /work/steps/<step>/window-end (a stale one removed first), and every 10 s, from the step's
#       start until its loadgen run ends, the step looks for its yield file, then its fix-room file
#       (the step past 60
#       minutes, below, from its ready time on): at either the step touches window-end, at which loadgen
#       run ends the window (at its next look, or at its opening while its warm-up runs), fires no
#       restart it has not fired yet, and stops a graph wait still running; shape.json's
#       prewarm_steps gives the step's yield_at, or its fix_room_at, and a step that ended at either
#       before its restart has no prewarm report. A yield or a fix-room end, also one that comes in a
#       step's after-work, leaves every
#       later prewarm step unrun, each in prewarm_steps with skipped true and skip_reason naming it.
#       --prewarm-past-60 ID names the one prewarm step, by its id (restart-3 for the third
#       restart, or stop), that runs past --prewarm-duration until the prewarm's end: its loadgen
#       run takes -duration up to the instance's life, --delete-after less
#       SHAPE_PAST_60_LIFE_MARGIN_SECONDS (1800 s: the step's after-work, the run's record, down and
#       the delete), never under --prewarm-duration. After its ready time its graph wait runs as a
#       runner job bound by its stall alone, and every 10 s the step looks for its end, in this
#       order, at which it touches window-end and loadgen run ends the window: its yield file
#       (yield); its fix-room file (fix_room); the hub's store watch past its stop line (hub_store:
#       while the step runs, the watch cuts it in place of stopping the run, and after a cut it stops
#       nothing more of the run); the instance's life (instance_life); and the prewarm's end, the
#       graph wait's end (the meaning graphs walkable, or the prewarm log stalled), once the window
#       has run --prewarm-duration (prewarm_end). Once the prewarm has ended, any end is prewarm_end.
#       A graph wait still running then gets a SIGTERM. The step writes prewarm-end-<id>.json:
#       {"ended": "prewarm_end"|"yield"|"fix_room"|"instance_life"|"hub_store", "at": RFC3339,
#       "bytes_read": the
#       prewarm log's read bytes as prewarm-rate reads them (0 where it wrote none), "bytes_left":
#       --prewarm-scope-bytes less those (at least 0), "projected_end": for a cut, at plus bytes_left
#       at prewarm-rate's rate_bytes_per_s (null for prewarm_end or where it has no rate)}, which
#       job-files ships with the step's files. Its prewarm-report takes -prewarm-rate
#       prewarm-rate-<id>.json where prewarm-rate wrote one, and shape.json's prewarm_steps gives
#       the step's past_60 {ended, at}. Its end at instance_life or hub_store (or a cut that came in
#       its after-work) leaves every later prewarm step unrun as a yield does, so no replay follows a
#       cut of the store watch, which stops nothing more of the run. A prewarm step that is not the
#       step past 60 minutes does not start where the hub's store left cannot hold it: where, for a
#       hub pod, its growth so far (the store watch's first and last readings of its used bytes, per
#       second) over the step's warm-up and --prewarm-duration passes the room left below the stop
#       line; it and every later prewarm step are skipped, its skip_reason naming the pod, those
#       bytes and the room. --prewarm-past-60-size D, at least --prewarm-duration, sizes
#       the hub's claims and replay-mix's check of them for that step's window, and is no cap; it is
#       required without --hub-claim-bytes and sizes nothing with it.
#       --prewarm-scope-bytes N is the copy's bytes in the restart's prewarm scope. Both are
#       refused without --prewarm-past-60, it without --prewarm, and --webhook-rates with it. A shape
#       whose measured replay already misses the search limit (judge-input.json's
#       request_line_p95.search above 1 s) skips the prewarm steps, which measure the time back
#       within it; shape.json records that p95 and the skip, and the headroom steps still run. A
#       shape is shared or alone, and shape takes exactly one of --neighbour-profile FILE (shared:
#       loadgen neighbour-drive in the runner, on the clone's DSN, -start-minute --neighbour-start-minute
#       (default 0, from 0 to 59) and -minutes the measured replay's --duration in whole minutes,
#       from 1 to 60, with their sum at most 60; -warmup the measured replay's warm-up and -duration
#       that warm-up, the window and 2 min; -conns --neighbour-conns (default 64, so 256 calls in
#       flight on each database), into neighbour.json, which job-files ships. Warm-up and the
#       post-window load use the hour's mean. The replay starts once its log says it drives, and
#       it gets a SIGTERM at the window's end; the headroom and prewarm steps run without it)
#       and --drop-neighbours (alone: each database
#       loadtest_neighbour_* of the clone dropped with (force) after start --reuse-copy's guard,
#       before the replay). A second run, a control and a control-delay run (--run-kind second,
#       control, control-delay) take no --headroom and no --prewarm: they hold the warm-up, the
#       graph wait and the measured hour alone. control-delay is the head's run with a delay on the
#       search route, and needs --fault-delay. run.json in the shape step, which job-files ships with verbs.json and
#       shape.json, is the campaign command's read of the run for its late-run rule: dump_snapshot
#       (--reuse-copy's source.snapshot_time), copy (--prepared), wave (--wave, 1 or more), kind
#       (--run-kind) and replay_start, the measured replay's start or null where it replayed
#       nothing (void or late); job-files ships it also as run-measured.json right after the measured
#       step's files, as their last, since the campaign judges that step while the Job runs on.
#       --pause-after-measured --pause-max D (a whole number of s, m or h; each refused without the
#       other): once run-measured.json is in the Job's log, the runner's /work/steps/paused holds
#       one line, "shape <UTC time>", and the run looks every 10 s for /work/steps/resume, which the
#       campaign touches (one there already ends the pause at the first look), for at most D; then
#       paused is removed and the run goes on. shape.json's pause gives {start, end, ended_by:
#       resume or max, max_s} (null without it). A run whose measured step replayed nothing (void
#       or late) hosts no recall check, so it takes no pause: no paused file and no look for
#       resume, and shape.json's pause gives {skipped: true, skip_reason, max_s}. --hub-claim-bytes N (a whole number of bytes above
#       0) makes each hub replica's claim N in whole GiB, the store watch's stop line 80% of it, and
#       replay-mix makes no check of every byte sent against it; without it each claim holds every
#       byte the run sends, as above. shape.json's hub_claim gives {basis: hub_claim_bytes or
#       every_byte_sent, bytes, claim_gi} and, for every_byte_sent, the inputs that sized it:
#       write_bytes_per_second, rate_multiple, warmup_seconds, window_seconds (every replay's window
#       the claims hold) and past_60_size_seconds (--prewarm-past-60-size, null without it). In a
#       run-job Job (LOADTEST_JOB_DEADLINE_SECONDS, which run-job sets to its
#       --active-deadline-seconds), prepare, derive, shape and calibrate give the runner's Job and each SQL
#       pod's and restore's Job that deadline in place of their own 12 and 24 hours.
#       shape refuses a --flag of shared_buffers or effective_cache_size,
#       and --zone, which set does not move. --base-build is the base's control run on a build of
#       main, whose --run-kind is control, as no other run's is; the base's build has no meaning-vector reach,
#       prewarm or degraded mark: no graph wait (each warm-up
#       starts once the instance accepts a connection), pg-statements without -meaning-graphs,
#       loadgen judge-input -base-build, and shape.json records base_build true with that
#       sentence; it refuses --graph-bound and --prewarm-log-pattern, and, as a control, --headroom
#       and --prewarm.
#       The copy's build start, its ready time and its source's kind are the --reuse-copy
#       copy.json's source.build_started_at, ready_at and source.kind, copied as it gives them and
#       never measured again; shape.json records them as copy_build_started_at, copy_ready_at and
#       copy_source_kind (null where it gives none), the last telling a seed's copy, whose snapshot
#       bounds no build, from a dump's. --start-by T (a UTC time YYYY-MM-DDTHH:MM:SSZ, refused by name, and refused where that
#       copy.json names no ready_at or before it) is the latest the measured replay's warm-up may
#       start (the campaign gives the copy's ready time plus 24 hours); shape.json records it as
#       start_by (null without it), and run_started_at, the measured replay's warm-up start
#       (summary.json's warmup start: when its replay began to send load; null where the replay
#       wrote none). A run whose clock is past --start-by just before its replay, or once its
#       measured graph wait ends (walkable, or at its -deadline, --start-by), is late from its own
#       steps and sends no load: no replay runs, shape.json's late is {"cause": "own_steps", "at":
#       <that time>, "start_by": <--start-by>}, job-files ships instance.json (with the graph
#       wait's files where it waited), then run-measured.json, verbs.json, shape.json and run.json
#       (replay_start null), down and the clone's delete (or, with --keep-instance, its delete
#       command) follow as for a late run, and shape exits 75, a status no other end of shape
#       gives, so a run-job Job of it ends Failed.
#   cluster.sh calibrate --namespace NS --instance-part PART --delete-after TIME --tier TIER
#                  --instance-prefix P --tool-configmap NAME --tool-key KEY [--scratch-sql-image REF]
#                  --prod-address IP --neighbour-profile FILE --neighbour-schema FILE --profile-wait D
#                  [--warmup D] [--neighbour-conns N] [--keep-instance] <up's flags but the database's and --mix>
#       The neighbour load's calibration alone on a scratch instance of its own, as one Job (run-job),
#       each step timed in calibrate.json: the tool's create from PART at --tier, one of production's
#       series (db-custom-32-212992, db-custom-48-319488, db-custom-64-425984 or db-custom-96-638976:
#       32, 48, 64 or 96 vCPUs at 6,656 MiB each), Enterprise, zonal, on PD_SSD that holds the
#       profile's relation sizes with 30% free in whole GiB, with --flag track_io_timing=on (the flag
#       read from its answer, and set on through the tool where it is not, as prepare does); up
#       --database cloudsql on it with --db-empty, which opens nothing there; the target guard on the
#       instance's postgres in the runner (loadgen copy -check-target -restore-create: the instance
#       holds no dispatch); create extension pg_stat_statements on postgres in the SQL pod, from
#       which loadgen neighbour-drive reads the server's statements; the neighbour databases made as
#       prepare makes them, by loadgen neighbour-seed on the instance's postgres DSN with
#       --neighbour-schema (loadgen neighbour-schema's) and --neighbour-profile (loadgen
#       neighbour-profile's); loadgen neighbour-drive -writes-only in the runner on that DSN with the
#       profile, -warmup --warmup (default 30m), -duration that warm-up, the hour and 2 min, -conns
#       --neighbour-conns (default 64), into neighbour-writes.json, which job-files ships at once with
#       instance.json and neighbour-seed.json; then the pause: the runner's
#       /work/steps/calibrate/paused holds one line, "calibrate <UTC time>", and every 10 s the run
#       looks for /work/steps/calibrate/profile.json, for at most --profile-wait D (a whole number of
#       s, m or h): the profile the issue pod makes again with loadgen neighbour-profile -writes-work
#       from the writes' neighbour-cpu.json and copies in (kubectl cp to profile.json.part, then
#       kubectl exec mv to profile.json, so the run never reads half a file). No file by then stops
#       the run, and so does one whose writes_work.profile_sha256 is not --neighbour-profile's sha256,
#       the profile the writes ran on. Then the whole load, loadgen neighbour-drive on that profile
#       with the same warm-up, duration and connections, into neighbour.json; loadgen job-files of
#       neighbour.json and calibrate.json (the instance's name, --tier, the relations' bytes and the
#       disk sized from them, the track_io_timing flag as the tool answered it, the warm-up, duration
#       and connections, --profile-wait, the sha256 of each profile driven and each step's start and
#       end); down; and the tool's delete of the instance unless --keep-instance, which names its
#       delete command. Any exit after the create runs down and that delete. calibrate takes no other
#       SHAPE flag and no --dispatch-env: it starts no Dispatch.
#   cluster.sh catalog --namespace NS --image REF@sha256:DIGEST --out FILE [--restore-service-account SA]
#       Cloud SQL's SKU list from the Cloud Billing Catalog API into FILE, read by a Job of its own
#       (manifests/catalog.yaml): one pod, backoffLimit 0, a deadline of 900 s, the copy's labels
#       and a name of its own (catalog-<4 random bytes>, after the run's prefix with --own-names'
#       LOADTEST_RUN_NAME), as the restore identity's ServiceAccount (--restore-service-account,
#       default dispatch-copy-restore, as restore's), which the Catalog answers where it answers a
#       federated workload identity token, such as the issue pod's, 401; its pod resolves
#       cloudbilling.googleapis.com to Google's private API address. In it loadgen catalog-fetch of
#       --image (the loadtest image) writes the list as one JSON file and loadgen job-files frames
#       it into the pod's log, the Job's name the frame's run. Once the Job has ended, catalog reads
#       its log (kept in CLUSTER_ROOT/catalog), deletes the Job either way, and writes FILE only
#       where the frame reassembles to its header's bytes and sha256; a Job that failed or did not
#       end, or a frame that does not reassemble, exits 1 naming it and writes no FILE.
#   cluster.sh recall --namespace NS --instance NAME --instance-file FILE --deadline D --check-commit SHA
#                  (--check-binary FILE | --command-file FILE [--check-input FILE]...)
#                  [--check-arg ARG]... [--check-env NAME=VALUE]... [--check-dsn-env NAME]
#                  [--dry-run | --ready-max D] [--name RUN] [--image REF@sha256:DIGEST]
#       The recall check on the scratch instance NAME, in a Job of its own (manifests/recall.yaml):
#       one pod, backoffLimit 0, a deadline of D (a whole number of s, m or h: the check's given
#       time and a margin) and, for a counted check, --ready-max, a name of its own
#       (recall-<4 random bytes>, after the run's prefix with --own-names' LOADTEST_RUN_NAME) and
#       --image (default LOADTEST_IMAGE, the image of run-job's
#       Job), with no ServiceAccount token and the instance's DSN in the env under NAME
#       (--check-dsn-env, default DATABASE_URL) and nothing else of the copy: the form the shape
#       replay's Dispatch takes (dbname dispatch, sslmode require), composed in the pod from the
#       address and the login Secret of --instance-file, the tool's instance line of NAME (the
#       instance.json of the shape run that kept it), which recall refuses unless it names NAME.
#       The check is one of: --check-binary FILE, a test binary the pod waits for (at most 900 s),
#       which recall copies in (kubectl cp, its sha256 checked in the pod) once the pod runs, so it
#       runs only where FILE is, never in a Job of run-job; or --command-file FILE, a script run with
#       bash beside each --check-input FILE, each under its own name. Each --check-arg goes after the
#       binary or the script, in order; each --check-env NAME=VALUE (no line break; never the DSN's
#       NAME) is in the check's env. A counted check (no --dry-run) starts only once the copy is
#       ready for it: the pod reads, with the instance's login, every 30 s up to --ready-max (a whole
#       number of s, m or h, default 30m), that search_items_fill is done and that each pass index is
#       a valid, ready and live btree index on its table with its key columns in order, read by its
#       columns and never by its name: search_items (project_key, kind, (author->>'id')),
#       (project_key, kind, written_at) and (project_key, kind, issue_key), and issues (project_key,
#       status); then the check runs with its whole bound. A --dry-run skips that wait and takes no
#       --ready-max. The script, its files, the args, the env and the wait go in a ConfigMap,
#       the Job's name and -command, under 1 MiB together. Once the Job has ended, recall reads its
#       pod's log, recall.log, and its container's end, deletes the Job and the ConfigMap either way,
#       and writes recall.json: instance; check (kind binary or psql, sha256 of the binary or the
#       script, server_commit the --check-commit, inputs each --check-input's name and sha256);
#       command_sha256 (the script's, or null); started_at and ended_at (the container's), took_s,
#       exit_status (null for a Job cut at D); depths_passed (each -v <kind>_l, _d, _one or _x of the
#       args); outcome: pass, miss, invalid or control_never_falls from the check's one verdict line
#       (V|pass, V|miss, V|invalid, V|no_proof; both kinds print the same lines, and no other line
#       decides it); setup_stop, on a --dry-run alone, for a check that exits 4 with one
#       STOPPED|not_ready|<what> line; and no_result, with
#       reason, for a Job cut at D, a non-zero exit (a counted check's setup stop among them, the
#       reason naming its line), no verdict line or more than one, an M line whose
#       head, main or multiple is not the HEAD_SHA, MAIN_SHA or COPY_MULTIPLE --check-env gives, a
#       K line at depths other than those passed, or a copy not ready within --ready-max ("not ready
#       after" that --ready-max, and no check run); verdict, m, readings (each K line by its fields'
#       names), controls (each D line), wrapper
#       (the E line), errors (psql's error lines), unparsed (a line of these forms that does not
#       parse), refused_input (the name of a REFUSED|input|<name> line, as printed, wherever it is
#       in the output, else null), not_ready (what the wait found missing, search_items_fill or
#       pass_index:<table>(<columns>), or a setup stop's <what>, else null), ready_at and
#       ready_waited_s (when the wait found the copy ready and how long it waited, else null),
#       post (the whole output after exit 0, else the E and error lines alone) and
#       output_tail (the log's last 200 lines). loadgen job-files frames recall.json and recall.log
#       into its own log under RUN (default LOADTEST_RUN_NAME, the name of run-job's Job), and both
#       stay in CLUSTER_ROOT/recall/<the Job>. It exits 0 for any recorded outcome. A Job that did
#       not end within its deadline and a minute, or whose container holds no exit status, and a
#       binary whose copy failed, record no check and exit 1, naming it. It takes no lock and deletes
#       no instance (cluster.sh instance ... delete NAME does).
#   cluster.sh run-job --name RUN --namespace dispatch-scratch --image REF@sha256:DIGEST
#                  --active-deadline-seconds N [--create] [--own-names] -- <cluster.sh args...>
#       Prints (and, without --create, never applies) the run's manifest for INFRA's controller to
#       submit from a comment: a v1 List of one batch/v1 Job and, when the
#       args name a local
#       --mix or --reuse-copy file, a stand-in's sample (--chat-sample, --gateway-sample,
#       --broker-sample, --merge-window-sample, --embed-sample, --identity-sample, --legion-sample,
#       --file-store-sample),
#       --webhook-rates, --background-base, --hot-set-relations, --embed-query-delays,
#       --neighbour-profile, prepare's and calibrate's --neighbour-schema, --mark-sql, --guard-sql and --before-multiply-sql
#       (each of them, under keys
#       before-multiply-sql, before-multiply-sql-2, ...) or recall's --instance-file, --command-file
#       and --check-input (the last two each under its own name in a directory of its key), one
#       ConfigMap holding them, mounted read-only. The gzip --neighbour-schema goes in binaryData
#       as base64; other inputs go in data. Files over 1 MiB, alone or together before base64
#       encoding, are refused, since Kubernetes holds one ConfigMap's decoded data to 1 MiB.
#       Carrying a sample needs loadgen sample-filter on PATH or the prebuilt
#       LOADTEST_CLUSTER_LOADGEN; in-cluster it uses the baked loadgen. Raw inputs stay unchanged;
#       only filtered timing/window fields enter the ConfigMap, and its cap applies after filtering.
#       The Job:
#       serviceAccountName dispatch-scratch-runner (the one manifest that names a ServiceAccount)
#       with its token mounted, backoffLimit 0, restartPolicy Never, activeDeadlineSeconds N, a pod
#       the cluster autoscaler may not evict (safe-to-evict false), the --image (the loadtest image,
#       loadtest:<sha> by digest) carrying cluster.sh, kubectl, jq and a static loadgen and
#       fixturebuckets, resources for cluster.sh alone, and the command cluster.sh <args...> in
#       in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1), with the --image as LOADTEST_IMAGE. The
#       output is plain YAML with no secret
#       value. Submit it with kubectl create -f: kubectl apply's copy of each object in an annotation
#       passes that annotation's 256 KiB limit for a ConfigMap holding a day's mix.
#       --create creates the List itself (kubectl create -f -) in place of printing it, and prints
#       the Job's name once it is made; an object of that name already there is not replaced.
#       --own-names gives the run a name of its own, RUN, which the Job's command reads from
#       LOADTEST_RUN_NAME: the run's lock and every object of its copy take the prefix RUN-, so
#       runs given names of their own go at once in one namespace, each with its own lock, NATS hub,
#       Dispatch, listener, runner and stand-ins. RUN is then at most 30 characters, and the run
#       takes --database cloudsql (the in-cluster guard reads the namespace's one lock).
#       Prepare, replay and step output frames use that Job name as their run id; retrieve them
#       with job-files-fetch -job RUN -run RUN. Without --own-names, frames use the generated
#       lt-... run id. The run id for local directories and teardown stays generated in both cases.
#
# An image for a commit
# Outside in-cluster mode, up resolves --dispatch-commit to
# ghcr.io/cybermonklabs/legion/envoy:<full sha> by digest. A push to main that changes the image's
# inputs builds and publishes it. For a branch head, run:
#   gh workflow run release-envoy-listener.yaml --ref <branch>
# The release run builds and smoke-tests the images. After it succeeds,
# .github/workflows/image-candidate.yaml publishes the candidate envoy image without attestation
# and ghcr.io/cybermonklabs/legion/loadtest:<full sha>. The latter contains cluster.sh, its
# manifests, kubectl, jq and a static loadgen; pass its digest to `cluster.sh run-job --image`.
# If the envoy image is unavailable, up refuses before creating anything and looks for the newest
# first-parent ancestor with an image.
#
# In-cluster mode (the run's Job in dispatch-scratch, LOADTEST_CLUSTER_IN_CLUSTER=1): cluster.sh
# runs kubectl on the pod's own ServiceAccount token -- the in-cluster config kubectl reads from
# KUBERNETES_SERVICE_HOST and the mounted token, with no kubeconfig and no --context (kube passes
# neither) -- and needs no gh, no GitHub credential and no Google credential. up takes the head's
# image by digest as --dispatch-image (image_for_commit's gh walk is skipped), requires
# --listener-image rather than reading production's Pulumi file over gh, trusts --pg-major rather
# than checking it against production's main over gh, and builds nothing (no go, no git): it uses
# the image's baked static loadgen and fixturebuckets (INCLUSTER_LOADGEN and
# INCLUSTER_FIXTUREBUCKETS, overridable by LOADTEST_CLUSTER_LOADGEN and
# LOADTEST_CLUSTER_FIXTUREBUCKETS) and
# builds and stages no stored-order checker and no browsertype (the in-cluster runs are restore,
# copy, replay-mix and tenfold, which run neither), so --stored-order-source, --stored-order-checker-commit
# and --browsertype-commit are refused. state.json records in_cluster true and the image by digest;
# replay-mix's --fleet-image <sha>=<ref@sha256> gives each --fleet build's image by digest, since
# image_for_commit cannot walk to it. The namespace's egress reaches no registry, so resolve_image
# reads none: it takes each image's digest as given (--listener-image, the pinned images and
# manifests/nats.yaml's) and refuses an image without one, which the submitter resolves before it
# submits the Job. The copy's manifests name no ServiceAccount but the restore
# Job's (the restore identity's, the one account that may read the dump's bucket), so their pods run
# as the namespace's default account (dispatch://INFRA-7289/comment/21be0339-8d74-429d-8a28-4110f39f0ff6).
#
# The session label: every pod of the copy -- each Deployment's and StatefulSet's pod template and
# the runner Job's pod -- carries theorem.dev/omp-session=<session> (SESSION_LABEL) beside
# dispatch-loadtest/run=<run id> and dispatch-loadtest/role, so the compute spend accounting
# (agent_spend) charges its cost to the session that ran up. The session is the first of
# OMP_SESSION_ID, DISPATCH_SESSION_ID and PI_SESSION_ID that is set and not empty, the order this
# repository's builds Jobs take for their own (up_session). up records it in state.json (session),
# and every render of a manifest takes it from there, so the pods a later command of the run makes
# (db-size's Postgres, redeploy's Dispatch) carry the session that ran up, whoever runs them. up
# refuses, before it creates anything, a value that is no Kubernetes label value (at most 63
# characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit),
# naming the variable. With none of the three set (a person running cluster.sh by hand), up says
# so in one note, state.json records session null, and no pod carries the label.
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
# with a timeout of LOADTEST_STORED_ORDER_SECONDS (default 7200, in whole seconds).
# A step that typed runs it twice inside that bound: first over the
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
# person of its own, browsertype-<peer>, signed in with Google through the copy's sign-in stand-in
# (the runner's LOADTEST_SIGN_IN_ISSUER), since Dispatch admits only a person into a document room
# (sjawhar/legion#2541). browsertype is given no token of the copy: its peers are the people it
# signs in, and all it holds of the step is the document
# list under /work/typing, removed when typing stops. `loadgen run` reads the runner's credentials
# from files named by -token-file, -listener-token-file and -pg-file, not from argument values.
# A replay's documents are the artifacts with the most agent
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
# During replay, typing can change the logged text replay edits look for. -protect guards the
# generated load's Revision token paragraph, not that replay text. Do not compare a replay
# with --typing to the outage.
#
# The open-documents drive (open-docs, and step and replay --open-docs M; README "Open
# documents"): loadgen open-docs holds M × the documents of the reading open-docs-2026-11-30.json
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
# ENVOY_ACCOUNT_TOKEN_FILE. Once the copy is up, up checks that the listener admits that token and,
# where its build reads role marks, takes a send's role mark from it (check_dispatch_identity), and
# stops naming the listener's answer when it does not: the replay's role-routed issues need it.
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
# The hub's data volumes: each hub pod's claim holds the run's own writes into its replica, the
# topology's measured loads at multiple 1 (HUB_WRITE_BYTES_PER_SECOND, 1,351,454 B/s) at
# --background-multiple M over the pre-window phase T and at --rate-multiple R over the window's
# 30 s warm-up and its --duration W, under the store watch's 80% stop line:
# ⌈1,351,454 × (R × (30 + W) + M × T) / 0.8⌉ bytes in whole GiB. up alone makes the 114Gi default
# (R = M = 10, T = W = 1 h); tenfold sizes the claims from its own inputs, never below 20Gi for
# NATS's own state, the KV buckets and the Raft logs, before up, which refuses claims the
# namespace's quota cannot hold beside the Postgres claim, naming the inputs; replay-mix refuses,
# before anything starts, a run whose inputs need more than the copy's claims, naming T, the
# window, the claim and the bytes. state.json keeps the claim (hub_claim_gi). After its applies up
# waits 120 s for the hub's claims, and dies naming those still missing, their size and the run's
# sum of claims, since a namespace quota below them (which the runner cannot read) refuses them and
# the hub's rollout would wait its 15 minutes. JetStream's max_file_store (225Gi, production's rule
# applied to the topology's streams) is above the claim, so a pod's disk can fill before any
# stream's limit holds. So the sampler's store watch reads each hub pod's data volume (df -Pk of
# /data in its nats container, a read) every HUB_STORE_POLL_SECONDS (20 s) from up until the run
# ends, through the pre-window phase and the window, into hub-store.jsonl. The first reading past
# HUB_STORE_STOP_PCT (80 percent) of a claim stops the run, before its window or in it:
# hub-store-stop.txt holds the sentence naming the pod, its use and its claim; each live command of
# the run gets a SIGTERM, and up, all, tenfold and replay-mix say that sentence and exit 143
# (tenfold then tears the copy down); and each runner job with no exit status gets a SIGTERM. Each
# replay-mix step writes <step>/hub-store.json: stop_pct, poll_seconds, sizing
# {write_bytes_per_second, rate_multiple, background_multiple, phase_seconds, warmup_seconds,
# window_seconds, need_bytes, claim_bytes},
# pods [{pod, size_bytes, peak_used_bytes, peak_at, readings, errors, last_error}], each hub pod's
# claim and its peak use from up to the window's end, a pod no read reached with a null size and
# peak, which the judge's report gives (its hub_store part, loadgen run -step-parts), and, from the
# store watch's reads of each stream through the run's nats-box (nats stream info --json of each
# stream nats stream ls names, at its first poll and every 3 polls after, within the step's window), streams [{stream,
# replicas, first_at, last_at, first_bytes, last_bytes, growth_bytes_per_hour, max_bytes,
# discard}]: each stream's stored bytes, which hold no message its retention dropped, at its first
# and last read, their growth an hour between them (null within one second), which each replica of
# it stores, and its own limit (config.max_bytes, -1 for none, and config.discard, old or new);
# stream_growth_bytes_per_hour_per_replica, the streams' growth times their replicas over the hub's
# 3 pods; and max_file_store, the hub's JetStream max_storage in bytes from nats-0's /varz (null
# where that read fails).
#
# Output files
# The worker keeps each run under LOADTEST_CLUSTER_ROOT/<run id>/ (root defaults to
# ${TMPDIR:-/tmp}/dispatch-loadtest-cluster). state.json (mode 600) records the namespace, build,
# image digests, Postgres settings, checker and browser binaries' origins, and run credentials, and
# the Dispatch the run renders: layout and deployments (each {name, roles, replicas, cpu, memory,
# pools}), grace_seconds and prestop_seconds, migrate_step (whether the running image carries
# envoy-dispatch migrate), migrate_job (false under --no-migrate-job), seed_image (tenfold
# --seed-image's build, else null), stub_chat (the answerer's stand-in's answer time, as loadgen
# stub-chat -describe gives it for --chat-sample or --chat-no-record), stub_model_gateway (Rewrite
# and Define's stand-in's, for --gateway-sample or --gateway-no-record, likewise), stub_broker (the
# secrets broker's stand-in's, for --broker-sample or --broker-no-record), stub_merge_window (the
# merge window's stand-in's, under --github-fake, likewise), stub_identity (the sign-in stand-in's,
# for --identity-sample or --identity-no-record), named_days (each sample flag up was given and its
# named day, "FROM TO"), sign_in_issuer_ip (the cluster IP of Service
# stub-identity, which each Dispatch pod resolves accounts.google.com to),
# secrets.stub_chat_token and secrets.stub_broker_token (the stand-ins' throwaway tokens),
# secrets.sign_in_client_secret (the sign-in client's throwaway secret), secrets.push_vapid_key (the
# run's Web Push key, 32 random bytes as unpadded base64url, production's form) and, once a
# replay-mix has started the stub embedder, stub_embed and stub_embed_documents (its answer times,
# likewise) and secrets.stub_embed_key.
# The directory has the binaries staged in the runner (loadgen and, when built, envoy-dispatch
# and browsertype), seed.json, and Postgres's settings and version.
# seed.meta.json records migration (highest version), build_commit (Dispatch commit; null for a
# seed tenfold --seed-image's build made), build_image (the image that made it), created_at (seed
# start time in UTC) and seed_seconds (elapsed time). counts holds projects, issues,
# comments, artifacts, artifact_versions, ref_targets, ref_target_versions, ref_sources,
# artifact_refs and events.
# logs/ holds heartbeat.log, sampler.log, seed.log, seed-finish.log, replay-restore.log
# (pg_restore output), the reset records redeploy-<commit>-reset.json and tenfold --seed's
# seed-reset.json, and the last 200 lines of each migrate Job's log, migrate-<deployment>.log.
# rollout-<commit>.json is cluster.sh rollout's record, as replay-mix's rollout.json below.
# cgroup.jsonl holds each container's samples every 5 s, every Dispatch pod's of every replica:
# at, role, deployment (a Dispatch pod's Deployment, "" for any other), pod, container,
# usage_usec, throttled_usec, cpu_max, memory_current, inactive_file and memory_max, or an error
# with no numbers. hub-store.jsonl holds each hub pod's data volume every 20 s: at, pod,
# size_bytes and used_bytes, or an error with no number; hub-streams.jsonl each stream's read: at,
# stream, replicas, bytes, max_bytes and discard; hub-store-stop.txt, the store watch's stop
# of the run, where it stopped it (The hub's data volumes, above).
# phases/<phase> lists steps in starting order; steps/<name>/ holds each step. replay/ holds the
# parts and unpacked bundle; replay-prepared.json records the template, input digests, build,
# migrations, checksum and phase timings. commands/<pid> and hold-until keep the heartbeat
# active; heartbeat.pid and sampler.pid identify the daemons in the run's PID namespace.
#
# A step directory holds the `loadgen run` files (see `loadgen run -h`), including cpu.pprof for
# the window and goroutines.txt, heap.pprof and heap.txt taken at its end. The runner streams
# heap.txt separately; if that alone is missing, heap-missing.txt says what happened and the
# step is not marked failed for it. cgroup.json supplies cores, throttling and working set for
# TABLES.md (see `loadgen cgroup-merge -h`). copy-meta.json describes the copy and its resources;
# meta.json includes it and the offset between Postgres and loadgen clocks. reset.json describes
# the database template and NATS replicas (and the reset checksum for a replay). A step also keeps
# Postgres settings and before/after write counters, disk samples, before/after container restarts,
# container logs and loadgen.out. step-failed.json records failures with kind, role and detail.
# Replay steps also keep replay-prepared.json, last-reset.json and envoy-dispatch.json; stored-order
# and browser typing files are described above.
# A replay-mix step also keeps layout.json: {layout, deployments: [{name, roles, replicas, cpu,
# memory, pools}], pods: [{pod, deployment, roles}]}, each Dispatch Deployment with its pod size and
# the pool sizes the run set (by setting), and each Dispatch pod the step saw; background-start.json
# and background-end.json, loadgen background's counts of each loop's owed work (see `loadgen
# background -h`), and for a run of --background-multiple the pre-window phase's phase.json
# ({multiple, duration, embed_pending, stub_embed, pods: [{pod, deployment, scaled_at,
# gone_at}]}), background-before.json, background-drain.json and background-held.json, phase/ (step
# 3's loadgen run directory, with loadgen webhooks' webhooks.json) and, given --background-base,
# background-base.json; webhooks.json, the window's webhook sender's record (--webhook-rates);
# pr-subscribers.json, loadgen pr-subscribers' record of the subscribed pull requests and their
# sessions (see `loadgen pr-subscribers -h`), under --github-fake;
# stand-ins.json, each stand-in's answer time and what it served in the window (replay_stand_ins:
# merge_window, chat, model_gateway, identity, secrets_broker, embed, embed_documents, legion and
# file_store, each {answer_time: "sample", day, source, answers, p50_seconds, p95_seconds} or
# {answer_time: "fallback", latency, why}, with served: {alive, answered, refused, abandoned,
# failed_publishes}, a stand-in the run did not
# start absent); hub-store.json, each hub pod's claim and its peak use (The hub's data volumes,
# above); pods-window-start.json and pods-window-end.json, kubectl's -o json List of every pod of
# the run as loadgen run starts and after the drain, before Dispatch is scaled to 0, which
# judge-input reads each pod's restarts and the image each Dispatch pod ran from (a listing kubectl
# refused is noted and not written);
# disturbed-pods.json, {read_at, events_error, pods: [{pod, deployment, node, reason, message, at,
# from}]}, each pod of the run the cluster preempted, evicted or lost, read beside the end listing
# from the run's pods, the Deployments, StatefulSets and Jobs that own them and the namespace's pod
# events (disturbed_pods_json), and put into the runner, where judge-input places each before,
# inside or after the window for the report: an event that names one is its time and source
# ("event"), else the pod's status ("status"); events kubectl refused leave the statuses alone,
# with its refusal in events_error, and a pod listing it refused leaves no file, noted;
# pods.json, [{pod, address, start_time, ended, final_log, unstamped}], each Dispatch pod the step
# followed, a pod gone before it was written ended at the address its follower recorded; and, for a
# --rollout-at run, rollout.json: {migrate_job: {name, completed_at} or
# null, pods: [{pod, deployment, build, started_at, ready_at, deleted_at}]}, each Dispatch pod seen
# while the roll ran (every 2 s) with its build (the commit of its image), when it started and became
# ready as Kubernetes recorded it, and when it was deleted (its deletionTimestamp, else the first
# listing it was gone from), null where it did not.
#
# collect writes TABLES.md and STORED-ORDER.md across steps, CODEPATHS.md and codepaths.json per
# step, and curves/{CURVES.md,curves.csv,KNEES.md,refine.txt}, plus TREND.md for an hour step.
# See `loadgen tables -h`, `loadgen codepaths -h` and `loadgen curves -h` for what they report.
# upload/ holds 24 MiB-or-smaller archive parts by phase and the .packed and .uploaded markers.
#
# A read-only kubectl exec (psql reads, nats-box reads, the runner's file reads) that fails on a
# transient API server error (error dialing backend, a refused or reset connection to the API
# server) is retried once, 5 s later; a write is never retried.
#
# The run's two daemons, started under setsid: the heartbeat renews the lock every 60 s while a
# command of the run is alive or a hold holds it, and the sampler reads every copy container's
# cgroup and, by its store watch, each hub pod's data volume. The sampler ends with the heartbeat
# (no live heartbeat of the run for 60 s, or no run directory), so a killed or torn-down run
# leaves neither kubectl execs nor growing cgroup.jsonl error lines; the run's next command starts
# both again. up records its PID namespace in
# state.json (pid_ns); a command of the run from another PID namespace is refused before it
# registers anything or starts a daemon, because the pids of one namespace mean nothing in
# another (a Legion pod gives each role its own over one CLUSTER_ROOT). status and down are not
# refused: neither registers a command, and down deletes the run's objects and the lock.
#
# Clean up after a killed run
# A killed run leaves the copy and the lock when it cannot run down. Once the last heartbeat is
# more than 15 minutes old, up reports a stale holder; that alone does not prove abandonment.
# Ask the issue's holder to confirm before deleting the copy:
#   cluster.sh down --namespace <ns> --run <id>
# down removes the run's labelled objects and lock. To keep a copy, use `cluster.sh hold` instead.
#
# The daemons stop on their own; a step's runner jobs do not. A step whose command is killed
# (SIGKILL, an OOM, an interrupted worker turn) leaves loadgen run (job step-NAME, or
# replay-NAME) and, with --typing, browsertype (typing-NAME) running in the runner pod until they
# end by themselves after the step's window, grace and drain, still loading the copy. down ends
# them with the runner pod; to keep the copy, stop each by the pid it recorded before the next
# step, in the runner Job's pod (its generated name is state.json's runner_pod):
#   kubectl -n NS exec RUNNER_POD -c runner -- sh -c 'kill -TERM "$(cat /work/logs/JOB.pid)"'
# /work/logs in that pod lists the jobs; a job with a .rc file has ended. On the worker pod, the
# killed step's disk watcher (pg_disk_watch) and wait on its runner job
# (runner_wait, a command substitution the kill does not reach either) are given the step shell's
# pid and start time, and each ends at its next poll once that shell is gone, recording nothing
# and stopping nothing -- step names, job names and pods repeat across runs, so an orphan of one
# run must never TERM another run's job of the same name.
#
# The names the copy answers to are fixed -- the Job runner and the pod postgres-0, the
# deployments dispatch and listener, the lock ConfigMap -- except the runner Job's one pod, whose
# generated name up resolves once and records in state.json (runner_pod, RUNNER_POD), so each name
# reaches whatever run holds the namespace now and the runner pod reaches this run's own pod.
# Everything that writes into, kills in or removes from them goes through six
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
# (resize_postgres), after the Dispatch Deployments are scaled to 0 (redeploy), or after a read
# of the lock of their own (a roll's dispatch_roll, replay-mix's stub embedder). The migrate
# step's two Jobs, whose names repeat across runs, are created after a read of the lock too. A
# command
# whose --run names a run other than the one the lock names is refused outright, naming both;
# status (which reads), collect (which reads this pod's run directory) and down (whose deletes
# are scoped to the run's label) run then.
#
# No credential of the copy is an argument of anything, here or in the runner pod, where every
# argument of every process is readable by every user of the machine (/proc/<pid>/cmdline). up
# makes them (random_hex, base64 of random bytes for the Web Push key, and the token loadgen
# oidc-mint writes to a file of mode 600) and gives each to the jq that writes state.json as a
# file it reads (--rawfile), never as a value. The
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
# Commands against a copy need --namespace (no default; a Legion pod's own namespace is builds).
# Every kubectl call names it. Subcommands after up find the run from the lock's `run`; --run ID
# names the run instead. up reads POD_UID and LEGION_ISSUE to identify the lock holder; a Legion
# pod sets both. run-job passes LEGION_ISSUE to the printed Job, which reads POD_UID from Kubernetes.
#
# Namespace rights (check with `kubectl -n <ns> auth can-i <verb> <resource>`):
#   configmaps, secrets, services: create, get, list, watch, patch, delete
#   deployments.apps, statefulsets.apps: create, get, list, watch, patch, delete
#   deployments.apps/scale: patch
#   pods: create, get, list, watch, delete
#   pods/exec: create
#   pods/log: get
#   jobs.batch: create, get, list, delete
#   persistentvolumeclaims: get, list, delete
#   replicasets.apps: get, list
# down names these kinds one by one (never `kubectl get all`, which requires listing kinds such as
# replicationcontrollers and daemonsets that the load-test Role may not hold).
#
# Operator tools: kubectl, jq, curl, gh, go, setsid, timeout, tar, gzip, base64, sha256sum,
# uv (collect), git (up) and dispatch (collect --upload-issue). For replay-prepare downloads,
# set DISPATCH_URL and DISPATCH_TOKEN_FILE. Set LOADTEST_REPLAY_ISSUE even with --from-dir, since
# the manifest does not name the issue. In-cluster mode needs no gh, go or git; run-job needs jq
# and, when carrying samples, loadgen sample-filter (PATH or LOADTEST_CLUSTER_LOADGEN).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
SELF=$here/cluster.sh
MANIFESTS=$here/manifests
ENVOY_DIR=$(cd -- "$here/../.." && pwd)
REPO_DIR=$(cd -- "$ENVOY_DIR/../.." && pwd)
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/../common.sh"
# shellcheck source=packages/envoy/loadtest/cluster/standins.sh disable=SC1091 # followed under shellcheck -x
source "$here/standins.sh"
# shellcheck source=packages/envoy/loadtest/cluster/prewindow.sh disable=SC1091 # followed under shellcheck -x
source "$here/prewindow.sh"

# Help needs no run or valid environment. Check the command's own flags and the slot right
# after a subcommand, before loading settings or parsing required options such as --namespace.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  case ${1:-} in
    -h | --help | help) help_text ;;
  esac
  case ${2:-} in
    -h | --help) help_text ;;
  esac
fi

export LC_ALL=C TZ=UTC

CLUSTER_ROOT=${LOADTEST_CLUSTER_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest-cluster}
# A run's own name, LOADTEST_RUN_NAME (run-job --own-names sets it to the Job's --name): every
# object of its copy and its lock take the prefix P, NAME-, so runs with names of their own go at
# once in one namespace. With none set, P is empty and every name is the namespace's one run's. At
# most RUN_NAME_MAX characters, so the longest prefixed name stays a DNS label. The run id stays
# one cluster.sh makes: down deletes by it, and the run-job Job's own label is its name.
RUN_NAME=${LOADTEST_RUN_NAME:-} RUN_NAME_MAX=30
P=${RUN_NAME:+$RUN_NAME-}
# The deadline of the run-job Job this command runs in, LOADTEST_JOB_DEADLINE_SECONDS (run-job sets
# it to its --active-deadline-seconds; empty outside one), and the runner's own where no such Job
# deadline applies (job_pod_deadline).
JOB_DEADLINE_SECONDS=${LOADTEST_JOB_DEADLINE_SECONDS:-} RUNNER_DEADLINE_SECONDS=43200
# job_pod_deadline SECONDS: the activeDeadlineSeconds of a pod a run starts (its runner, its SQL pods
# and its restore): in a run of the campaign's copies, shapes and calibration (prepare, derive,
# shape, calibrate) inside a run-job Job, that Job's own deadline, which outlasts the instance's
# life, so no pod of the run ends before the run; else SECONDS, as a pod-database run's (tenfold,
# replay-mix) keeps.
job_pod_deadline() {
  if [[ " prepare derive shape calibrate " == *" ${CMD:-} "* ]] && [ -n "$JOB_DEADLINE_SECONDS" ]; then
    [[ $JOB_DEADLINE_SECONDS =~ ^[1-9][0-9]{0,6}$ ]] ||
      die "$CMD: LOADTEST_JOB_DEADLINE_SECONDS '$JOB_DEADLINE_SECONDS' is not a whole number of seconds: the run-job Job's own deadline, which its pods take"
    echo "$JOB_DEADLINE_SECONDS"
  else
    echo "$1"
  fi
}
# The lock's name and data keys are a contract with prove-loadtest (INFRA-690), which refuses to
# run while it exists: holder-pod, holder-uid, issue, run, started, heartbeat. A run with a name of
# its own holds a lock of its own, which prove-loadtest does not read.
LOCK=${P}dispatch-loadtest-lock
STALE_SECONDS=900
# What the guard (copy_is_ours) gives a read of the lock that fails: how many tries in all, and
# how long it waits between two of them. A guarded write that reaches this many failed reads
# stops, since a lock that cannot be read may name another run.
LOCK_READ_TRIES=3
LOCK_READ_RETRY_SECONDS=2
# How long runner_wait gives a runner job to record an exit status after the SIGTERM it sent at
# its deadline, before it sends one SIGKILL and goes on polling: a job that ends on the TERM
# (loadgen's drain, browsertype's summary) is well inside it, and a job that ignores it leaves
# the wait with the load still running, which is what the KILL ends. It is also what each step
# of that stop is given when kubectl cannot reach the runner pod at all: no TERM delivered
# within it of the deadline, no SIGKILL within a second one of the TERM, or no exit status
# within one of the SIGKILL ends the wait non-zero, naming the pod it could not reach.
RUNNER_STOP_GRACE_SECONDS=120
# The slack a step's and a replay's wait gives its loadgen run over the bound that run was
# started with (its warm-up, window, grace and drain): a job that is slow to come back is still
# the step's to measure, and past it the wait stops the job at its deadline.
RUNNER_RUN_SLACK_SECONDS=900
RUN_LABEL=dispatch-loadtest/run
ROLE_LABEL=dispatch-loadtest/role
BUILD_LABEL=dispatch-loadtest/build
# A pod in a terminal phase runs no container, yet its object stays: the kubelet marks a pod it
# preempts to admit a critical pod Failed rather than deleting it, and its ReplicaSet leaves it. So
# a wait for a scaled-down Deployment's pods to go counts only the pods not in one.
LIVE_PODS=--field-selector=status.phase!=Succeeded,status.phase!=Failed
# The runner Job's one pod, resolved by up (resolve_runner_pod) and loaded from state.json by
# set_run; every exec and cp into the runner names it. Bound to "" at load so a context that
# sources this file without a run (cluster.test.sh) reads it under set -u.
RUNNER_POD=""
# The label that names the session that ran up on every pod of the copy (The session label, above).
SESSION_LABEL=theorem.dev/omp-session
LEGION_REPO=cybermonklabs/legion
ENVOY_IMAGE_REPO=ghcr.io/cybermonklabs/legion/envoy
# PostgreSQL 18 with pgvector and pg_textsearch 1.5.1 preloaded (.github/ci-images.yaml).
PG_IMAGE=ghcr.io/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
SOCAT_IMAGE=mirror.gcr.io/alpine/socat:1.8.0.3@sha256:beb4a68d9e4fe6b0f21ea774a0fde6c31f580dde6368939ed70100c5385b015e
RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
# In-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1, the run's Job in dispatch-scratch): the header's
# in-cluster section documents it -- the pod's ServiceAccount token, no gh/GitHub/Google credential,
# the head's image by digest, the baked loadgen, no checker, and --fleet-image for fleet builds.
IN_CLUSTER=${LOADTEST_CLUSTER_IN_CLUSTER:-}
# die_context: in-cluster, the Job's log is the run's one record, since the run's directory and the
# runner pod go with the Job's pod, so a stop that names a log of the run prints that log's last
# lines too, and one that names a log in the runner pod reads that log's last lines from the pod.
# It prints a run's .log file alone: a stop can name state.json, whose credentials the Job's log,
# which leaves the cluster, must never hold.
if [ -n "$IN_CLUSTER" ]; then
  die_context() {
    local word words
    read -ra words <<<"$1"
    for word in "${words[@]}"; do
      while [[ $word == *[\;,:.\)] ]]; do word=${word%?}; done
      if [[ -n ${RUN_DIR:-} && $word == "$RUN_DIR"/*.log && $word != */../* && -f $word && ! -L $word ]]; then
        printf '%s: the last 40 lines of %s:\n' "${0##*/}" "$word" >&2
        tail -n 40 -- "$word" >&2 || true
      elif [[ $word == /work/logs/*.log && ${word#/work/logs/} != */* && -n "$RUNNER_POD" ]]; then
        printf '%s: the last 40 lines of %s in the runner pod:\n' "${0##*/}" "$word" >&2
        kube_read exec "$RUNNER_POD" -c runner -- tail -n 40 -- "$word" >&2 2>/dev/null ||
          printf '%s: (kubectl could not read it)\n' "${0##*/}" >&2
      fi
    done
  }
fi
INCLUSTER_LOADGEN=/usr/local/bin/loadgen
INCLUSTER_FIXTUREBUCKETS=/usr/local/bin/fixturebuckets
# The images a fleet or rollout arm names by digest (--fleet-image, --to-image), by build commit, so
# image_for_commit answers from flags rather than gh in in-cluster mode.
declare -A INCLUSTER_IMAGES=()
# run-job: the ServiceAccount the run's Job runs as -- the one manifest that names one
# (dispatch-scratch-runner holds the namespace's loadTestRules and its pods' log reads and has no
# Google identity) -- the image path that carries cluster.sh, and the Job's resources (cluster.sh
# drives the other pods, so it is sized for itself alone).
RUNJOB_SERVICE_ACCOUNT=dispatch-scratch-runner
RUNJOB_CLUSTER_SH=/usr/local/bin/cluster.sh
RUNJOB_CPU_REQUEST=500m RUNJOB_CPU_LIMIT=1
RUNJOB_MEM_REQUEST=512Mi RUNJOB_MEM_LIMIT=1Gi
# run-job's directory of filtered samples, which its EXIT trap removes. It is a global, since a stop
# by errexit leaves the function's locals before the trap runs.
RUNJOB_SAMPLE_SCRATCH=""
# Dispatch's identity token at the copy's listener (mint_identity): its audience, the listener's
# ENVOY_OIDC_AUDIENCE in manifests/listener.yaml, and its life. The life outlasts any run: the
# runner pod, which every step needs, ends 12 h after up starts its Job (manifests/runner.yaml), and
# the token verifies at no listener but this run's, the one that reads this run's key.
ACCOUNT_TOKEN_AUDIENCE=envoy-listener-loadtest
ACCOUNT_TOKEN_LIFETIME=168h
MANIFEST_TYPES='application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.docker.distribution.manifest.v2+json,application/vnd.oci.image.manifest.v1+json'
# The copy containers the sampler reads and the crash check compares, by role (cgroup.go).
SAMPLE_ROLES=(dispatch pprof postgres nats-0 nats-1 nats-2 listener runner)
# The hub's store watch (hub_store_watch): the hub's pods by role (each named P<role>), where each
# mounts its claim, how often the watch reads each, the percent of a claim past which it stops the
# run, the run's readings and its stop, and each replay-mix step's hub_store file (loadgen's
# hubStoreFile); and whether this watch has stopped the run, which holds where the stop's file could
# not be written. While shape's step past 60 minutes runs, HUB_STORE_CUT_STEP names it, and the watch
# cuts that step in place of stopping the run, its sentence in HUB_STORE_CUT (hub_store_stop).
HUB_PODS=(nats-0 nats-1 nats-2)
HUB_DATA_MOUNT=/data HUB_MONITOR_PORT=8222
HUB_STORE_POLL_SECONDS=20
HUB_STORE_STOP_PCT=80
HUB_STORE_READINGS=hub-store.jsonl
HUB_STORE_STOP=hub-store-stop.txt
HUB_STORE_CUT_STEP=hub-store-cut-step.txt HUB_STORE_CUT=hub-store-cut.txt
HUB_STORE_FILE=hub-store.json
HUB_STORE_STOPPED=""
# Each stream's stored bytes, read with the store watch every HUB_STREAM_EVERY_POLLS polls into
# HUB_STREAM_READINGS (hub_stream_poll), from which hub-store.json gives each stream's growth.
HUB_STREAM_EVERY_POLLS=3 HUB_STREAM_READINGS=hub-streams.jsonl
# Each hub pod's claim holds the run's own writes into its replica (nats-values.yaml): the
# topology's measured loads at multiple 1, in bytes a second rounded up, at --background-multiple
# over the pre-window phase and at --rate-multiple over the window's warm-up and its --duration,
# under the store watch's stop line (hub_claim_size), never below HUB_CLAIM_FLOOR_GI, which holds
# NATS's own state, the KV buckets and the Raft logs beside a short run's writes. up alone, which
# knows no run's inputs, makes the default claim, the claim of a run at both multiples 10 with a
# phase and a window of an hour each; tenfold sets HUB_CLAIM_GI from its own inputs before up, and
# replay-mix refuses a run its copy's claims (state.json hub_claim_gi) cannot hold. shape --hub-claim-bytes
# gives each claim's bytes itself (HUB_CLAIM_BYTES, state.json hub_claim_bytes), from the campaign's
# measured store growth, which leaves fewer bytes than every byte sent: replay-mix then refuses
# nothing, and the store watch alone guards the claims. A quota below
# the claims refuses the StatefulSet's claims, and the runner's Role reads claims but neither the
# quota nor its events, so up waits HUB_CLAIM_WAIT_SECONDS for the claims (hub_claims_wait).
HUB_WRITE_BYTES_PER_SECOND=1351454
HUB_WARMUP_SECONDS=30
HUB_CLAIM_DEFAULT_GI=114
HUB_CLAIM_FLOOR_GI=20
HUB_CLAIM_GI=$HUB_CLAIM_DEFAULT_GI HUB_CLAIM_WHY="" HUB_CLAIM_BYTES=""
HUB_CLAIM_WAIT_SECONDS=120
HUB_CLAIM_POLL_SECONDS=10
# The Postgres data volume: where postgres.yaml mounts the claim (PGDATA is under it), the
# default and the largest --pg-volume, and what the namespace's ResourceQuota leaves for it.
# The quota allows requests.storage 7032Gi (theorem-labs/agent-infra cluster-grants/
# dispatchscratchrun.go, dispatchScratchQuota, which counts the hub's three default claims), so at
# the default claims the Postgres claim may ask for at most 7032 - 3 × 114 = 6690Gi, which holds
# tenfold's default claim, 642.6 GiB at multiple 7 with 30% free, 6426Gi; up takes the run's own
# claims from the quota in their place. db-size keeps the claim it finds.
PG_DATA_MOUNT=/var/lib/postgresql/copy
PG_VOLUME_DEFAULT=100Gi
PG_QUOTA_STORAGE_GI=7032
PG_VOLUME_MAX_GI=$((PG_QUOTA_STORAGE_GI - ${#HUB_PODS[@]} * HUB_CLAIM_DEFAULT_GI))
# The Postgres pod's tier when up is given no --pg-cpu or --pg-memory: production's Cloud SQL
# tier, db-custom-32-212992 (32 vCPU, 208 GiB, gcloud sql instances describe on 2026-12-18), and
# the ComputeClass whose nodes hold a pod of it when up is given no --pg-compute-class (none names
# no class). The claim of a ten-times run holds the copy at its multiple with 30% free: the
# source's size on disk (--source-size-gib) times the multiple over PG_CLAIM_FILL.
PG_CPU_DEFAULT=32
PG_MEMORY_DEFAULT=208Gi
PG_COMPUTE_CLASS_DEFAULT=dispatch-scratch-db
PG_CLAIM_FILL=0.7
# tenfold's claim on the pod when it is given no --pg-volume: the source's size, production's
# dispatch database (690,024,183,487 bytes, pg_database_size at 2026-12-18T20:07:51Z, read by
# INFRA's controller), and the multiple the ten-times floor of issues takes of production's 26,499
# issues of 2026-12-18:
# ceil(163,710 / 26,499). copy's -max-multiple refuses a chosen multiple above it, naming the need.
SOURCE_SIZE_GIB_DEFAULT=642.6
TENFOLD_CLAIM_MULTIPLE=7
# The restore (cluster.sh restore): the ServiceAccount the restore Job runs as, the one account of
# the namespace that may read the dump's bucket; where its pod mounts the dump's prefix; the Job's
# deadline, which outlasts a restore of production's dump; and how long its pod may take to run
# (Autopilot may add a node for it, and the Cloud Storage FUSE sidecar starts first).
RESTORE_SERVICE_ACCOUNT_DEFAULT=dispatch-copy-restore
RESTORE_DUMP_MOUNT=/dump
RESTORE_SECONDS=86400
RESTORE_POD_SECONDS=900
# The SQL pod (manifests/restore.yaml rendered with no dump), in which prepare and shape run psql on
# a database outside the pod: the account it runs as, which needs no Google identity, and the bound
# on each psql there, which a VACUUM (FREEZE, ANALYZE) of a copy at ten times needs.
SQL_POD_SERVICE_ACCOUNT=default
SQL_POD_PSQL_SECONDS=86400
# prepare's servers with no NATS (prepare_natsfree_apply): the fill's row on dispatch as one word
# (done, paused or filling; public.meaning_vectors_fill's singleton row, whose done column the
# server reads as the fill's end), read every PREPARE_FILL_POLL_SECONDS
# for at most PREPARE_FILL_SECONDS (prepare's --graph-build-timeout) while dispatch-fill fills it;
# and how many hours on the sweeper deletes the 1x clone, PART-m1, which prepare deletes once its
# count is done. --graph-build-timeout's default is the most a fill or a meaning-graph build at ten
# times may take, and each detached seed-finish's job is bounded by it and the margin.
PREPARE_FILL_SQL="select case when done then 'done' when paused then 'paused' else 'filling' end from public.meaning_vectors_fill where singleton"
PREPARE_FILL_SECONDS=14400 PREPARE_FILL_POLL_SECONDS=30 PREPARE_M1_HOURS=12
PREPARE_GRAPH_BUILD_TIMEOUT_DEFAULT=20h PREPARE_GRAPH_BUILD_MARGIN_SECONDS=1800 PREPARE_GRAPH_BUILD_TIMEOUT=""
# loadgen seed-finish's -timeout (seed_finish_script) and the bound on copy's detached job of it,
# which prepare raises to its --graph-build-timeout; every other command keeps these.
SEED_FINISH_TIMEOUT=15m SEED_FINISH_JOB_SECONDS=2400
# The 1x clone prepare made (PREPARE_M1, with its address and login Secret), the pid of the side that
# reads it beside the copy's multiply (prepare_m1_build), and its step times and die file.
PREPARE_M1="" PREPARE_M1_ADDRESS="" PREPARE_M1_SECRET="" PREPARE_M1_PID=""
# render_manifest leaves the GitHub fake's block out where this is set, as for a run with no fake.
RENDER_WITHOUT_GITHUB_FAKE=""
# The scratch-instance tool (manifests/scratch-sql.yaml, cluster.sh instance): its image, the Google
# Cloud CLI by its public digest, which --scratch-sql-image overrides; its verbs; the longest it
# waits for an operation (DISPATCH_SCRATCH_WAIT in its Job), the margin its Job's deadline and
# cluster.sh's wait on it give past that, so the tool gives up inside the deadline, and how often
# that wait reads the Job; and how far ahead a create's or a clone's DELETE_AFTER may be, the time
# at which the deployment's sweeper deletes the instance (never moved after).
SCRATCH_SQL_IMAGE_DEFAULT=gcr.io/google.com/cloudsdktool/google-cloud-cli@sha256:98c1ee595323614b2047419ac313080c65c033d166eca1f8d642ea6925d47a25
SCRATCH_SQL_VERBS=" create clone set restart failover stop start delete "
SCRATCH_SQL_WAIT_SECONDS=7200
SCRATCH_SQL_MARGIN_SECONDS=900
SCRATCH_SQL_POLL_SECONDS=10
SCRATCH_DELETE_AFTER_MAX_HOURS=36
# The longest PART create and clone take, of which the tool makes SCRATCH_PREFIX<PART>-<6 random
# characters>.
SCRATCH_PART_MAX=39
# The tool's inputs (scratch_tool_opts: the deployment's names, required flags with no default):
# its image, its ConfigMap, the key that holds its script, and the prefix every scratch instance's
# name starts with; where a command records them, the file each verb's times go into; and the full
# name of the instance the last create or clone made, from its instance line.
SCRATCH_SQL_IMAGE="" SCRATCH_TOOL_CONFIGMAP="" SCRATCH_TOOL_KEY="" SCRATCH_PREFIX="" SCRATCH_SQL_RECORD="" SCRATCH_SQL_NAME=""
# The scratch instance a run deletes as it exits, unless --keep-instance (scratch_delete_exit), what
# the run's notes call it, and when the deployment's sweeper deletes it.
SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="" SCRATCH_DELETE_AFTER=""
# The settings every shape run keeps at Cloud SQL's default, so the shapes compare at the defaults
# each tier sets: prepare and shape refuse a --flag of either.
SCRATCH_DEFAULT_FLAGS=" shared_buffers effective_cache_size "
# cluster.sh catalog (manifests/catalog.yaml): the bound on its Job, which loadgen catalog-fetch's
# read of every page of the Catalog's SKU list fits in, and how often cluster.sh reads the Job.
CATALOG_SECONDS=900
CATALOG_POLL_SECONDS=5
# cluster.sh recall (manifests/recall.yaml): how often cluster.sh reads the Job, how many of the
# log's last lines recall.json keeps, how long the pod of a --check-binary check waits for its
# binary before it ends without running it, should the cluster.sh that copies it in have gone, and
# how long a counted check's pod waits for the copy to be ready (--ready-max's default).
RECALL_POLL_SECONDS=5
RECALL_TAIL_LINES=200
RECALL_COPY_WAIT_SECONDS=900
RECALL_READY_MAX_DEFAULT=30m
# shape --prewarm: the steps it takes, and how long a step's poll of a fresh connection to the
# restarted instance goes on before the step stops the run.
PREWARM_KINDS=" restart stop "
PREWARM_READY_SECONDS=1800
# shape --prewarm: how often a running prewarm step looks for its yield file (and the step past 60
# minutes for its other ends: the graph wait's end, the store watch's cut and the instance's life),
# and how long before --delete-after the instance's life ends the step past 60 minutes: the step's
# after-work, the run's record, down and the clone's delete fit in that margin.
SHAPE_PREWARM_POLL_SECONDS=10
SHAPE_PAST_60_LIFE_MARGIN_SECONDS=1800
# The graph wait before a shape run's measured replay and each headroom step: loadgen graph-walkable
# polls every SHAPE_GRAPH_INTERVAL until the clone's meaning graphs are walkable, reading the
# Dispatch pods' prewarm lines streamed into the step's prewarm-log.txt (-stall-log), and gives up
# when that log stops growing for SHAPE_GRAPH_STALL_AFTER (exit 1, stalled) or, for the measured
# replay alone, at its -deadline, the dump's snapshot plus 24 hours, after which that replay may not
# start (exit 3, late); exit 4 is a stall log it cannot read. The runner's exec of it is bounded by
# the deadline, or for a headroom step's wait, which has none, by SHAPE_GRAPH_NO_DEADLINE_SECONDS,
# and SHAPE_GRAPH_EXEC_MARGIN seconds more. --prewarm-log-pattern's default is the text every line
# of Dispatch's meaning-vector prewarm holds, its pass's start and end lines and its session reads'
# lines; the readers of the log skip any other line it lets in.
SHAPE_GRAPH_INTERVAL=5s
SHAPE_GRAPH_STALL_AFTER=30m
SHAPE_GRAPH_EXEC_MARGIN=600 SHAPE_GRAPH_NO_DEADLINE_SECONDS=86400
PREWARM_LOG_PATTERN_DEFAULT='meaning vector'
# --graph-bound's form, graph-walkable's -bound: KIND>N or KIND>=N. Which kinds a build bounds is
# graph-walkable's to judge, against the catalog it reads, so cluster.sh holds no list of them.
GRAPH_BOUND_RE='^[a-z_]+>=?[0-9]+$'
# --dispatch-env NAME=VALUE: the pairs (prepare, shape, up and tenfold; state.json dispatch_env) set
# on every Dispatch Deployment of the run before it serves (dispatch_env_set); DISPATCH_ENV_JSON is
# the command's pairs as one JSON object, which up_run records.
DISPATCH_ENV_NAME_RE='^[A-Z_][A-Z0-9_]*$'
DISPATCH_ENV_JSON='{}'
# The search family's p95 limit, in seconds: a shape whose measured replay's search p95 of its
# request lines is above it already misses the limit, so its prewarm steps, which measure the time
# until the p95 is back within it, are skipped.
SHAPE_SEARCH_P95_MAX_S=1
# The measured replay's warm-up at the ten-times rate: at least SHAPE_WARMUP_MIN_SECONDS, and on a
# shape with the data cache on until the cache grows by under 1% in 10 minutes, for at most
# SHAPE_CACHE_WARMUP_SECONDS. The run's Job has no Google identity and so reads no Cloud Monitoring
# series: the campaign in the issue pod watches the cache's growth and, once it holds, touches
# SHAPE_WARMUP_END_FILE in the runner, at which loadgen run and loadgen neighbour-drive end their
# warm-up (-warmup-end-file), once --warmup has passed.
SHAPE_WARMUP_MIN_SECONDS=1800
SHAPE_CACHE_WARMUP_SECONDS=7200
SHAPE_WARMUP_END_FILE=/work/steps/shape/warmup-done
# The neighbour load's connections to each test-owned database (shape --neighbour-conns,
# neighbour-drive -conns), whose calls in flight are 4 times that.
NEIGHBOUR_CONNS_DEFAULT=64
# The neighbour load (shape --neighbour-profile): the line loadgen neighbour-drive's log prints once
# its schedule starts, how long the replay waits for that line, how long the schedule runs past the
# measured window, and how long the driver gets to write neighbour.json after its SIGTERM.
NEIGHBOUR_DRIVING_LINE='neighbour-drive: driving '
NEIGHBOUR_START_SECONDS=600
NEIGHBOUR_AFTER_SECONDS=120
NEIGHBOUR_STOP_SECONDS=120
# calibrate: the tiers of production's series it runs on (32, 48, 64 and 96 vCPUs at 6,656 MiB
# each), and the runner's step directory its files ship from, into which the issue pod copies the
# profile made again from the writes' work.
CALIBRATE_TIERS=" db-custom-32-212992 db-custom-48-319488 db-custom-64-425984 db-custom-96-638976 "
CALIBRATE_DIR=/work/steps/calibrate
# The counts of documents, comments and asks created on or before 2026-12-01 that a read of
# production gave through the read-only login at 2026-12-18T20:07Z: tenfold's
# defaults of --baseline-documents, --baseline-comments and --baseline-asks, ten times each of
# which is that kind's floor.
BASELINE_DOCUMENTS_DEFAULT=130089
BASELINE_COMMENTS_DEFAULT=268870
BASELINE_ASKS_DEFAULT=13293
# Dispatch's memory request and limit when up is given no --dispatch-memory, and the one a
# state.json that records no dispatch_memory renders; and its CPU, production's 16, which a
# Deployment of layout split may set apart (--api-cpu, --worker-cpu).
DISPATCH_MEMORY_DEFAULT=32Gi
DISPATCH_CPU_DEFAULT=16
# up --layout split: the Deployment of the worker role (the one of api,rooms keeps the name
# dispatch, which the Service and DISPATCH_SERVER_URL name, as production's entry that runs api
# is named for its host), and INFRA-7369's pool size settings, which each Deployment's
# --<role>-pools names. The outbox and display tree fill pools open for worker alone, so the
# server refuses a size for either on the Deployment of api,rooms; up refuses it first.
# loadtest's TestClusterShSizesEachPoolOfThePoolTable holds both lists to the pool table in its
# sizing_test.go (dispatchPoolTable).
DISPATCH_WORKER=${P}dispatch-worker
POOL_SETTINGS=(DISPATCH_POOL_SIZE_SHARED DISPATCH_POOL_SIZE_ROOMS DISPATCH_POOL_SIZE_ROOM_APPENDS DISPATCH_POOL_SIZE_COMPACTION
  DISPATCH_POOL_SIZE_EVENT_HORIZON DISPATCH_POOL_SIZE_OUTBOX DISPATCH_POOL_SIZE_TEXT_TREES DISPATCH_POOL_SIZE_LEASES)
POOL_SETTINGS_JSON="[$(printf '"%s",' "${POOL_SETTINGS[@]}")"
POOL_SETTINGS_JSON="${POOL_SETTINGS_JSON%,}]"
POOL_WORKER_ONLY=" DISPATCH_POOL_SIZE_OUTBOX DISPATCH_POOL_SIZE_TEXT_TREES "
# Each Dispatch pod's label naming its Deployment, which the sampler writes into its cgroup lines,
# and the one the Services select the pods that serve api by.
DEPLOYMENT_LABEL=dispatch-loadtest/deployment
API_LABEL=dispatch-loadtest/api
# Production's shutdown of a Dispatch pod (dispatch_kube.go): the preStop wait while its removal
# from the Service reaches every proxy, and the grace period that covers it and the 30 s Dispatch
# builds its shutdown for (up --grace-seconds, --prestop-seconds; 0 and 0 is the control under
# which a roll loses requests).
GRACE_SECONDS_DEFAULT=35
PRESTOP_SECONDS_DEFAULT=5
# The migrate step (manifests/dispatch-migrate.yaml): the Job's activeDeadlineSeconds,
# production's migrateDeadlineSeconds default, and what the wait on it gives past that deadline
# for the Job to say it failed; the bound on the probe of an image (manifests/migrate-probe.yaml,
# whose pod may wait for a node and its image's pull); and the bound on a build's servers coming
# ready on /readyz once the step has run.
MIGRATE_DEADLINE_SECONDS=1800
MIGRATE_WAIT_SLACK_SECONDS=300
MIGRATE_PROBE_SECONDS=1200
READY_SECONDS=900
# The readiness probe of a Dispatch pod (manifests/dispatch.yaml), production's for each path
# (infra/gcp's dispatch_kube.go): initialDelaySeconds, periodSeconds and timeoutSeconds on /readyz
# for a build with the migrate step, and on /healthz for one without.
READY_PROBE_READYZ=(2 5 2)
READY_PROBE_HEALTHZ=(5 10 3)
# replay-mix's background work (loadgen background): the bound on each count, the start's and the
# end's, and each of the pre-window phase's.
# shellcheck disable=SC2034 # standins.sh and prewindow.sh read it
BACKGROUND_SECONDS=3600
# The pre-window phase's base and the webhook sender's record in a step, as loadgen judge-input
# reads them (background_report.go).
BACKGROUND_BASE_FILE=background-base.json
WEBHOOKS_FILE=webhooks.json
# The conflict worker of production's merge window (MERGE_WINDOW_REPOS_PRODUCTION) is loadgen
# stub-merge-window (manifests/stub-merge-window.yaml), on the loadtest image: production's worker
# fetches the repositories' commits from GitHub, which the copy cannot reach and the fake serves no
# git of. The stand-in answers on STUB_MERGE_WINDOW_PORT, after a time drawn from the run's sample
# of production's worker's answers (--merge-window-sample), or, where that record lacks the named
# day (--merge-window-no-record), after loadgen stub-merge-window's stated fallback.
STUB_MERGE_WINDOW_PORT=8780
STUB_MERGE_WINDOW_SAMPLE_PATH=/etc/stub-merge-window/sample.json
# The copy's Legion daemons: loadgen stub-legion in the runner pod (manifests/stub-legion.yaml),
# which replay-mix starts for each step, on up's --legion-sample, with a throwaway bearer for each
# project of the sample (state.json secrets.stub_legion_tokens, Secret stub-legion-tokens), and
# names in each such project's Legion setting through Dispatch's own route; its port.
STUB_LEGION_PORT=8782
# The throwaway service account that Dispatch's client of the copy's file store (loadgen
# stub-file-store) signs its token as (state.json secrets.file_store_account, Secret
# stub-file-store-account).
STUB_FILE_STORE_ACCOUNT=dispatch-copy@loadtest.invalid
# The disk guard (pg_disk): the free space, as a percent of the volume, that a step needs before
# it sends load and keeps while it does (LOADTEST_PG_DISK_MIN_FREE_PCT overrides it), and how
# often the watcher reads the volume while the load runs. A step with less is a failed step
# (kind pg_disk) that sends no load, or whose load the watcher stops: a Postgres that fills its
# volume crash-loops, which loses the step and every later one until the copy is reset.
PG_DISK_MIN_FREE_PCT=${LOADTEST_PG_DISK_MIN_FREE_PCT:-15}
[[ $PG_DISK_MIN_FREE_PCT =~ ^[1-9][0-9]?$ ]] ||
  { printf 'cluster.sh: LOADTEST_PG_DISK_MIN_FREE_PCT must be a whole percent from 1 to 99, not %s\n' "$PG_DISK_MIN_FREE_PCT" >&2; exit 2; }
PG_DISK_POLL_SECONDS=30
# How long pg_disk_watch_stop waits for the watcher to leave after the TERM it sends, before it
# kills it outright. A watcher that is acting takes the TERM as a flag (so it never stops half
# way through recording the failure or stopping the job), and that act is the longest wait here:
# the guard's 3 tries, the failure record, the kill in the runner and typing_stop's wait of up
# to 120 s. Past this bound the watcher is stuck, and no path out of a step may hang on it.
PG_DISK_STOP_SECONDS=300
# Most watchers leave as soon as TERM ends their nap, so check sooner at first.
# Count short naps because the harness's fake clock advances only on whole-second naps.
PG_DISK_STOP_FINE_POLLS=20
PG_DISK_STOP_FINE_SECONDS=0.05
# The last reading of the volume (pg_disk_sample), in bytes, each empty when that read failed,
# and the pid of the step's watcher while one runs, with the step it watches, for the line
# pg_disk_watch_stop writes when it has to kill it.
PG_DISK_SIZE="" PG_DISK_USED="" PG_DISK_FREE=""
PG_DISK_WATCHER="" PG_DISK_WATCH_STEP=""
# replay-mix (the ten-times mix replay against the copy): the port the sampler scrapes /metrics on
# in each Dispatch process, the API port, where Dispatch serves it; the sampler's scrape interval
# (loadgen metrics.go judgeScrapeInterval) and the extra drain cluster.sh keeps every Dispatch
# process up for after the load stops, so each frame of the window lands in the live histogram and
# the last scrape is taken after it (loadgen metrics.go judgeDrain, 60 s), beside two scrape
# intervals. REPLAY_LOG_PIDS and REPLAY_LOG_SEEN are the kubectl-logs-f followers of each Dispatch
# pod of a replay-mix run and the pods already followed, so a pod a rollout or kill replaces gets
# its own follower and its own file; REPLAY_POD_DEPLOYMENT names each followed pod's Deployment,
# which layout.json gives it after the pod is gone, and REPLAY_POD_ADDRESS its sampler address
# (<podIP>:REPLAY_METRICS_PORT) as its follower started, which pods.json gives it after it is gone.
REPLAY_METRICS_PORT=8766
REPLAY_SCRAPE_INTERVAL=5
REPLAY_DRAIN_SECONDS=60
REPLAY_LOG_PIDS=()
REPLAY_LOG_SEEN=" "
# A shape run's own files that replay-mix stages in its step directory, where job-files ships them
# (instance.json); none outside shape.
REPLAY_STEP_FILES=()
# A shape run's --neighbour-profile while its measured replay runs, which loadgen neighbour-drive
# drives beside it (replay_neighbour_start) on REPLAY_NEIGHBOUR_CONNS connections to each test-owned
# database (--neighbour-conns, empty for an alone run); empty for any other replay.
REPLAY_NEIGHBOUR_PROFILE="" REPLAY_NEIGHBOUR_CONNS=""
# A shape run's measured replay and headroom steps start only once loadgen graph-walkable finds the
# clone's meaning graphs walkable (replay_graphs_warm): REPLAY_GRAPHS_WARM is deadline for the
# measured replay, whose wait also ends at --start-by, or without it at the dump's snapshot plus 24
# hours, stall for a headroom step, which may start after that, and empty for any other replay;
# REPLAY_VOID names the step whose graphs it gave up on, after which no replay runs.
REPLAY_GRAPHS_WARM="" REPLAY_VOID=""
# A shape run's late step (REPLAY_LATE): its graph wait reached the dump's snapshot (SHAPE_DUMP_SNAPSHOT,
# --reuse-copy's source.snapshot_time) plus 24 hours (SHAPE_DUMP_DEADLINE_S), after which no replay may
# start (graph-walkable's exit 3), so neither it nor any later step's replay runs; SHAPE_LATE is
# shape.json's record of it, with SHAPE_LATE_NOTE. SHAPE_PREWARM_RATES holds each step's loadgen
# prewarm-rate exit; PREWARM_STREAM_PIDS the followers streaming the Dispatch pods' prewarm lines.
REPLAY_LATE="" SHAPE_LATE='{"late": false}' SHAPE_DUMP_SNAPSHOT="" SHAPE_DUMP_DEADLINE_S=0 SHAPE_PREWARM_RATES='{}' PREWARM_STREAM_PIDS=()
SHAPE_LATE_NOTE="the shape's own prewarm wait would have started the run after the dump turned 24 hours old: the run is late, and the campaign's late-run rule decides whether its shape stops or the run moves to the next dump"
# shape's copy times, the --reuse-copy copy.json's source.build_started_at and ready_at as it gives
# them (empty where it gives none), and --start-by as given (empty without it) with its epoch
# second: a run on a copy starts within 24 hours of the copy's ready time, so no
# measured warm-up starts past it. A run that would is late from its own steps (shape_own_late,
# SHAPE_OWN_LATE) and ends with SHAPE_OWN_LATE_EXIT, which no other end of shape uses.
SHAPE_COPY_BUILD_START="" SHAPE_COPY_READY_AT="" SHAPE_COPY_SOURCE_KIND="" SHAPE_START_BY="" SHAPE_START_BY_S=0 SHAPE_OWN_LATE="" SHAPE_OWN_LATE_EXIT=75
# --graph-bound KIND>N|KIND>=N, each as given (GRAPH_BOUNDS, graph_bound_split), every
# graph-walkable call's and pg-statements -meaning-graphs' -bound; and shape's --prewarm-log-pattern
# (PREWARM_LOG_PATTERN_DEFAULT unless given).
GRAPH_BOUNDS=() SHAPE_PREWARM_LOG_PATTERN=""
# shape's measured warm-up: --warmup's seconds (SHAPE_WARMUP_S); whether the shape's flags turn the
# data cache on (--data-cache, SHAPE_CACHE_PLANNED), which sizes the hub's claims; and whether the
# clone has it on (SHAPE_CACHE_ON, shape_warmup_plan). REPLAY_WARMUP_MIN and REPLAY_WARMUP_END_FILE
# are the measured replay's -warmup-min and -warmup-end-file, given to its loadgen run and its
# neighbour load where the cache is on, empty otherwise. SCRATCH_SETTINGS is scratch_settings' record
# of the database's settings and extensions, and SCRATCH_TRACK_IO scratch_track_io's of the instance's
# track_io_timing flag.
SHAPE_WARMUP_S=0 SHAPE_CACHE_PLANNED="" SHAPE_CACHE_ON="" REPLAY_WARMUP_MIN="" REPLAY_WARMUP_END_FILE="" SCRATCH_SETTINGS=null SCRATCH_TRACK_IO=null
# shape --base-build: the run is the base's control on a build of main, whose build has no meaning-vector
# reach, prewarm or degraded mark, so its replays run no graph wait, read no meaning graphs
# (pg-statements without -meaning-graphs) and are judged as the base's (judge-input -base-build);
# empty for any other replay. SHAPE_BASE_BUILD_NOTE is the sentence shape.json records with it.
REPLAY_BASE_BUILD=""
SHAPE_BASE_BUILD_NOTE="the base's build has no meaning-vector reach, prewarm or degraded mark"
# The epoch second the replay running now started its loadgen run, and the window it measures: as
# planned from its warm-up and window when it starts, then, once its meta.json in the runner holds
# the window loadgen run writes as the window opens (replay_window_read), that window, which a
# warm-up that ends at a file (REPLAY_WARMUP_END_FILE) opens at its own time. The timed arms inside
# the window fire from its start, and a prewarm step's graph wait is bounded by its end.
# REPLAY_STARTED_AT is the time its loadgen run was started, which shape's run.json records for the
# measured replay. REPLAY_WINDOW_POLL_SECONDS is how often a wait for the window reads meta.json.
REPLAY_START_S=0 REPLAY_WINDOW_START_S=0 REPLAY_WINDOW_END_S=0 REPLAY_STARTED_AT="" REPLAY_WINDOW_POLL_SECONDS=10
# A shape run's prewarm step id (restart, stop, restart-2, ...; shape_prewarm_opts) that the replay
# running now fires at its offset, PREWARM_AT seconds into it (replay_arm_prewarm); empty for any
# other replay. The arm leaves the tool's request time, the time the instance accepted connections
# again and the ready time in PREWARM_REQUESTED_AT, PREWARM_ACCEPTING_AT and
# PREWARM_READY_AT. PREWARM_KIND, PREWARM_SETTING and PREWARM_ITEM map each step id to its kind, its
# server settings NAME=VALUE joined by commas (or nothing) and the step as --prewarm gave it;
# PREWARM_SET holds the settings the running step set on Dispatch, joined by commas
# (shape_prewarm_setting), which every roll keeps (dispatch_env_set).
# PREWARM_YIELD_AT and PREWARM_FIX_ROOM_AT are when the running prewarm step saw its yield file or its
# fix-room file (prewarm_yielded), each empty while it has not, PREWARM_CUT_WHY the reason a cut
# gives the later steps' skip (prewarm_cut_record), and PREWARM_WRC the exit of its graph wait after
# the ready time (prewarm_graph_wait) where it is not the step past 60 minutes.
PREWARM_STEP="" PREWARM_AT=0 PREWARM_REQUESTED_AT="" PREWARM_ACCEPTING_AT="" PREWARM_READY_AT="" PREWARM_STEPS_JSON='[]' PREWARM_SET=""
PREWARM_YIELD_AT="" PREWARM_FIX_ROOM_AT="" PREWARM_CUT_WHY="" PREWARM_WRC=""
declare -A PREWARM_KIND=() PREWARM_SETTING=() PREWARM_ITEM=()
# shape --prewarm-past-60 ID: the prewarm step that runs past --prewarm-duration until the
# prewarm's end (SHAPE_PAST_60, empty for none), --prewarm-past-60-size's seconds, which size the
# hub's claims where no --hub-claim-bytes does (--prewarm-duration's with it and no size), and --prewarm-scope-bytes. SHAPE_PAST_60_LIFE_END is the epoch second the instance's
# life ends that step and SHAPE_PAST_60_DURATION its window at the most (shape_past_60_plan);
# SHAPE_PAST_60_ENDED is how it ended, SHAPE_PAST_60_AT when, and SHAPE_PAST_60_WRC its graph wait's
# exit (shape_past_60_watch). While it runs the replay's loadgen run ends its window at
# REPLAY_WINDOW_END_FILE, empty for every other replay.
SHAPE_PAST_60="" SHAPE_PAST_60_SIZE_SECONDS=0 SHAPE_SCOPE_BYTES=0 SHAPE_PAST_60_LIFE_END=0 SHAPE_PAST_60_DURATION=""
SHAPE_PAST_60_ENDED="" SHAPE_PAST_60_AT="" SHAPE_PAST_60_WRC=null REPLAY_WINDOW_END_FILE=""
# shape --pause-after-measured: --pause-max's seconds and the pause's record (shape_pause), null
# without the flag; SHAPE_PAUSE_SKIP_WHY, why a run with no measured step takes none; and the hub
# claims' sizing shape.json records (SHAPE_HUB_CLAIM).
SHAPE_PAUSE_SKIP_WHY="the measured step replayed nothing (void or late), so the run hosts no recall check"
SHAPE_PAUSE_MAX_SECONDS=0 SHAPE_PAUSE=null SHAPE_PAUSE_POLL_SECONDS=10 SHAPE_HUB_CLAIM=null
declare -A REPLAY_POD_DEPLOYMENT=() REPLAY_POD_ADDRESS=()
REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
# The values a render of manifests/dispatch.yaml or dispatch-migrate.yaml takes over
# manifest_values' (apply_manifest: the Deployment of layout split it renders, a roll's replicas).
MANIFEST_OVERRIDES=()
# What the migrate step's helpers leave for their callers: whether the image the probe ran
# carries envoy-dispatch migrate (migrate_probe_result), the Job that ran, {name, completed_at} or
# null, and the step's error (migrate_job_run); and the pod watcher of a roll (rollout_watch_start).
MIGRATE_CARRIES=false MIGRATE_JOB=null MIGRATE_ERROR="" ROLLOUT_WATCHER=""
# The LINUX replay: INFRA-639's manifest, the template database replay-prepare makes,
# where the dump goes in the Postgres pod (on its claim), and the outage's Dispatch figures that
# loadgen codepaths sets a replay beside (production profile §5: 11.1-13.8 cores, 13.8 GiB).
REPLAY_MANIFEST=$here/../replay-2026-10-26.json
REPLAY_TEMPLATE=dispatch_replay
REPLAY_POD_DUMP=/var/lib/postgresql/copy/replay-seed.dump
OUTAGE_CORES=11.1,13.8
OUTAGE_MEMORY_GIB=13.8
# The stored-order checker (INFRA-707's command): the file whose presence in a tree means the tree
# has the command, the files an overlay copies from --stored-order-source into a dispatch tree
# without it, the subcommand table the overlay registers it in, and the table's opener, after
# which the overlay inserts the source's stored-order entry. CHECKER_TMP is up's scratch
# directory for the checker until the run directory exists (removed on every exit), and
# STORED_ORDER_STATE the checker's state.json stored_order (stored_order_build).
STORED_ORDER_COMMAND=packages/envoy/cmd/dispatch/storedorder.go
STORED_ORDER_FILES=(packages/envoy/internal/dispatch/docs/storedorder.go "$STORED_ORDER_COMMAND")
STORED_ORDER_REGISTRY=packages/envoy/cmd/dispatch/subcommands.go
STORED_ORDER_ANCHOR='var subcommands = []subcommand{'
CHECKER_TMP="" STORED_ORDER_STATE=""
# The stored-order check's bound, in seconds (its timeout's exit status is 124). A step with browser
# typing gives each typed document thousands of stored updates: at 10x with 20 typed documents the
# check took 1800 s for 976 of 1000 documents (run lt-20261029t115927-655c), so the bound is 7200 s.
# LOADTEST_STORED_ORDER_SECONDS overrides it.
STORED_ORDER_SECONDS=${LOADTEST_STORED_ORDER_SECONDS:-7200}
[[ $STORED_ORDER_SECONDS =~ ^[1-9][0-9]*$ ]] ||
  { printf 'cluster.sh: LOADTEST_STORED_ORDER_SECONDS must be a whole number of seconds, not %s\n' "$STORED_ORDER_SECONDS" >&2; exit 2; }
# The stored-order evidence export's bound for all of one step's documents, in seconds, and the
# tables it exports for each document at the step's end, as table:key column[:order]: every table
# that `envoy-dispatch stored-order` reads of a document (INFRA-707's
# internal/dispatch/docs/storedorder.go), and doc_snapshots. STORED_ORDER_START_TABLES are the ones
# it exports again from the template database the step was reset from, as start-<table>.csv.gz.
STORED_ORDER_EVIDENCE_SECONDS=600
STORED_ORDER_TABLES=(artifacts:id doc_checkpoints:artifact_id artifact_versions:artifact_id:number doc_updates:artifact_id:version doc_snapshots:artifact_id:name)
STORED_ORDER_START_TABLES=(doc_checkpoints:artifact_id artifact_versions:artifact_id:number doc_updates:artifact_id:version doc_snapshots:artifact_id:name)
# Browser typing: the login prefix of the people INFRA-707's browsertype peers are (peer n of
# every document is <prefix>-<n>), the header browsertype takes a person's name in, which it
# sends only where its environment names no sign-in issuer (the runner's names stub-identity, so
# each peer signs its person in), and the runner's directory, which holds each step's document
# list. browsertype is given no token of the copy: its people are its peers.
TYPING_PERSON=browsertype
TYPING_IDENTITY_HEADER=X-Dispatch-User
TYPING_DIR=/work/typing
# The text browsertype must never type into: loadgen's edits replace the spec's "Revision token
# rN" and its uploads read it, so one keystroke there fails every later edit and upload to the
# document (404 TARGET_NOT_FOUND). browsertype -protect skips each paragraph that holds it; up
# refuses a browsertype without that flag.
TYPING_PROTECT="Revision token"
# A step's --typing settings (typing_parse); TYPING is empty for a step without --typing. The
# step's documents (TYPING_LIST), a load step's planned versions of each of them (TYPING_PLANNED,
# typing_plan_step; null for a replay, whose documents come from its bundle) and, once
# browsertype runs, the step's name and directory for typing_stop_at_exit (TYPING_STEP).
TYPING=""
TYPING_PEERS="" TYPING_RATE="" TYPING_DOCS=""
TYPING_LIST=()
TYPING_PLANNED=null
TYPING_STEP=()
# The open-documents drive (above): its Job's name, the reading file whose rows it holds open (and
# where its pod holds it), and the project a step's and open-docs' drive seeds its issues into
# (LGD, the seed's smallest: seed.go seedProjects). The Job's deadline is the drive's warm-up and
# measured time and DRIVE_DEADLINE_SLACK_SECONDS more, for its seeding and its close. A drive
# beside a load warms up for DRIVE_BESIDE_WARMUP and holds DRIVE_BESIDE_EXTRA_SECONDS past that
# load's warm-up, window and grace. The wait for its pod gives the cluster DRIVE_POD_SECONDS to
# schedule it (a node added for it, the image's pull); the wait for its holding line gives its
# seeding DRIVE_HOLD_MARGIN_SECONDS beside the warm-up; the wait for its end after a SIGTERM gives
# it DRIVE_STOP_GRACE_SECONDS to close its sockets and write its report; those waits poll every
# DRIVE_POLL_SECONDS, and every DRIVE_STOP_POLL_SECONDS once the drive has been sent SIGTERM.
# GCP_PROJECT_URL is the metadata server's answer for this pod's GCP project, whose Cloud Logging
# open-docs-series reads the copy's access lines from.
DRIVE_JOB=${P}drive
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
# The drive of this command once its Job exists: the step directory it reports into (DRIVE_DIR,
# empty while no Job of this command is up), its pod, the epoch second its Job's deadline expires
# (DRIVE_ENDS_AT, counted from before its create), the pid of its sampling loop, its exit status
# ("gone" when its pod disappeared, "timeout" when it recorded none), whether its end needed a
# SIGTERM (DRIVE_TERMED, drive_finish) and the cached row count of DRIVE_MIX (DRIVE_ROWS).
# A step's or a replay's --open-docs (open_docs_parse): OPEN_DOCS is its multiple (empty without
# it), OPEN_DOCS_GCP the GCP project open-docs-series reads, and the step or the replay sets
# OPEN_DOCS_PROJECT, the project its drive seeds into, and OPEN_DOCS_SECONDS, its -duration.
DRIVE_DIR="" DRIVE_POD="" DRIVE_ENDS_AT="" DRIVE_SAMPLER="" DRIVE_RC="" DRIVE_TERMED="" DRIVE_ROWS=""
OPEN_DOCS="" OPEN_DOCS_GCP="" OPEN_DOCS_PROJECT="" OPEN_DOCS_SECONDS=""
# What down deletes and then lists: the kinds of `kubectl get all` that the load-test Role may
# read (it may not list replicationcontrollers, daemonsets, horizontalpodautoscalers or
# cronjobs, so `get all` itself is refused), and the claims, ConfigMaps and Secrets.
COPY_KINDS=pods,services,deployments,statefulsets,replicasets,jobs,persistentvolumeclaims,configmaps,secrets
# The runner Job is left out: down deletes it with --cascade=foreground (down_run), so its pod goes
# with it, rather than being orphaned by a background delete that returns before the pod is gone.
DELETE_KINDS=deployments,statefulsets,pods,services,persistentvolumeclaims,configmaps,secrets
SSA=(apply --server-side --force-conflicts --field-manager=dispatch-loadtest -f -)
# The nats-box pod that reset_copy looked up for nats_box; empty outside a reset.
NATS_BOX_POD=""
# The transient API server errors on which kube_read retries a read-only kubectl call once: the
# API server could not dial the kubelet ("error dialing backend: dial timeout, backstop", or a
# refused dial), or the connection to the API server was refused or reset.
TRANSIENT_RE='^(Error from server: error dialing backend: |The connection to the server .* was refused|Unable to connect to the server: |error: .*(connect: connection refused|connection reset by peer))'
TRANSIENT_RETRY_SECONDS=5

utc_now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
# utc_ms: utc_now to the millisecond, for the times of a step a run records (a tool's verb, a restart).
utc_ms() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }

# now: the epoch second check_dispatch_identity, the drive's waits and deadline, and
# replay_prepare_start_dispatch read their bounds by, and heartbeat_age a lock's age by.
# cluster.test.sh replaces it with a clock that its fake sleep moves, so a long bound costs a test
# no real second, and an age the test asserts is the age it wrote the lock at, however long a
# loaded machine took between that write and this read.
now() { printf %s "$EPOCHSECONDS"; }

# timer_now WHAT: sets NOW to the second, $EPOCHSECONDS, that a bounded wait of a step's stop
# (runner_wait, pg_disk_watch_stop) judges its bound by; each of those reads its clock only
# through this, once per judgment, and WHAT says which wait reads it and what it judges. A test
# that sources this file replaces it to keep each reading, so it holds a wait to its bound by the
# wait's own clock rather than its own (cluster.test.sh's (dd) and (ee)).
timer_now() { NOW=$EPOCHSECONDS; }

# kube ARGS: kubectl in the copy's namespace, bounded by timeout (never --request-timeout, which
# drops a pod's in-cluster config: kubernetes/kubernetes#93474). kube_for SECONDS ARGS: the same
# with its own bound.
kube() { timeout 300 kubectl -n "$NS" "$@"; }
kube_for() {
  local seconds=$1
  shift
  timeout "$seconds" kubectl -n "$NS" "$@"
}

# kube_read ARGS: kube ARGS for a call that only reads (an exec that reads a file, a psql query,
# a nats-box listing), retried once TRANSIENT_RETRY_SECONDS later when it fails with a
# TRANSIENT_RE line on its standard error, saying so. Its standard output and error are those of
# the last try (held in files until then, so a failed try leaves nothing on them); its exit
# status is the last try's. Never for a write: a write's failure is never retried.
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

# valid KIND VALUE: VALUE has KIND's shape. Every value cluster.sh puts into a manifest, a URL or a
# command passes one of these first. An issuer is the copy's own alone, the one exact URL of the
# namespace NS names (manifests/oidc-issuer.yaml): another namespace's would leave the copy's
# listener verifying against keys outside its namespace.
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
    issuer) [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ && $2 == "http://${P}oidc-issuer.$NS.svc:8080" ]]; return ;;
    b64url256) re='^[A-Za-z0-9_-]{43}$' ;;
    # A Web Push key: 32 bytes as unpadded base64url, the form production's Secret holds
    # (infra/gcp dispatch_kube.go).
    vapid_key) re='^[A-Za-z0-9_-]{43}$' ;;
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
    issue) re='^[A-Z][A-Z0-9]*-[0-9]+$' ;;
    pod) re='^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$' ;;
    uid) re='^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' ;;
    label_value) re='^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$' ;;
    rfc3339) re='^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$' ;;
    # A Cloud SQL instance name, a Google project id and a clone-name prefix: lowercase letters,
    # digits and '-', beginning with a letter or digit (a prefix may end in '-').
    gcpname) re='^[a-z0-9][-a-z0-9]*$' ;;
    # A Kubernetes Secret data key: letters, digits, '-', '_' and '.'.
    secret_key) re='^[-._A-Za-z0-9]+$' ;;
    # An IPv4 or IPv6 address, loosely (the target guard parses it strictly with netip.ParseAddr).
    ip) re='^[0-9A-Fa-f:.]+$' ;;
    # The run's database by address: a host (the outside database's IP, or the copy's Postgres
    # Service), a port, its TLS mode, the database a Dispatch of the copy reads (dispatch, or the
    # ranking copy) and the key of the run's Secret that holds its URL.
    dsn_host) re='^[a-z0-9][-a-z0-9.:]*$' ;;
    port) re='^[1-9][0-9]{0,4}$' ;;
    sslmode) re='^(disable|require)$' ;;
    dbname) re='^[a-z_][a-z0-9_]*$' ;;
    # The dump's bucket and its prefix (the restore's mount): a bucket name, and a path of the
    # bucket with no comma, which would end the FUSE mount's option.
    bucket) re='^[a-z0-9][-a-z0-9_.]{1,220}[a-z0-9]$' ;;
    dump_prefix) re='^[A-Za-z0-9._:-]+(/[A-Za-z0-9._:-]+)*/?$' ;;
    restore_deadline) re='^[1-9][0-9]{0,6}$' ;;
    gib) re='^[1-9][0-9]{0,5}(\.[0-9]+)?$' ;;
    count) re='^[1-9][0-9]{0,11}$' ;;
    # The scratch-instance tool's verb and its arguments as its Job's args list: a JSON array of
    # strings of letters, digits and _ . : = / + , - alone (scratch_sql_check validates each first).
    scratch_args) re='^\["[a-z]+"(,"[A-Za-z0-9_.:=/+,-]+")*\]$' ;;
    # The envoy-dispatch container's command, a YAML flow sequence ([/usr/local/bin/envoy-dispatch],
    # [/usr/local/bin/envoy-dispatch, migrate] or [/bin/sh, -ec]); render_manifest fills
    # __DISPATCH_COMMAND__ and the migrate Job's __MIGRATE_COMMAND__ with the database shape's.
    command) re='^\[[-/A-Za-z0-9, ._]+\]$' ;;
    # An environment variable's name, and what the recall check's pod runs: the test binary
    # cluster.sh copies into its /work/check, or the ConfigMap's script with bash.
    env_name) re='^[A-Za-z_][A-Za-z0-9_]*$' ;;
    recall_exec) re='^(/work/check/recall\.test|bash /etc/recall/[-._A-Za-z0-9]+)$' ;;
    dispatch_memory) re='^([1-9]|[1-8][0-9]|9[0-6])Gi$' ;;
    drive_deadline) re='^[1-9][0-9]{0,6}$' ;;
    multiple) re='^([1-9][0-9]?|100)$' ;;
    project) re='^[A-Z][A-Z0-9]{0,15}$' ;;
    gcp_project) re='^[a-z][-a-z0-9]{4,28}[a-z0-9]$' ;;
    # The GitHub fake's delay (loadgen github-fake -latency), the copy's repositories it serves
    # (-repos), and the run's throwaway App: its client id and its private key's PEM in base64.
    latency) re='^(sample|0)$' ;;
    repos) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)*$' ;;
    app_client_id) re='^Iv1\.[0-9a-f]{16}$' ;;
    pem_b64) re='^[A-Za-z0-9+/]{100,}={0,2}$' ;;
    # A Dispatch Deployment (dispatch.yaml): its CPU (whole cores or millicores), its replicas, its
    # roles (layout split's two; layout all sets none), whether it serves api, a pool size, the
    # migrate step's setting, the path its readiness reads, its grace and preStop seconds; and the
    # migrate Job's deadline (dispatch-migrate.yaml).
    dispatch_cpu) re='^([1-9][0-9]?|[1-9][0-9]{2,4}m)$' ;;
    replicas) re='^(0|[1-9][0-9]?)$' ;;
    roles) re='^(api,rooms|worker)$' ;;
    api_flag) re='^(true|false)$' ;;
    pool_size) re='^[1-9][0-9]{0,4}$' ;;
    step_on) re='^on$' ;;
    ready_path) re='^/(healthz|readyz)$' ;;
    seconds) re='^(0|[1-9][0-9]{0,3})$' ;;
    migrate_deadline) re='^[1-9][0-9]{2,5}$' ;;
    # The stub embedder's fallback answer time (loadgen stub-embed -latency), a Go duration of one
    # unit above 0: a stand-in that answers at once stands for no service.
    embed_latency) re='^[1-9][0-9]{0,4}(ms|s)$' ;;
    # The merge window's stand-in's answer time, as its argument: its sample's mounted file, or
    # its fallback, a Go duration of one unit above 0.
    answer_time) [[ $2 == "-sample=$STUB_MERGE_WINDOW_SAMPLE_PATH" || $2 =~ ^-latency=[1-9][0-9]{0,4}(ms|s)$ ]]; return ;;
    # A stand-in's --<name>-no-record words, which a manifest carries in a double-quoted string
    # and render_manifest's sed writes there: no quote, backslash, |, & or control character.
    words) re='^[^[:space:]"\\|&[:cntrl:]][^"\\|&[:cntrl:]]{0,199}$' ;;
    # The merge window under --github-fake: its worker, the stand-in's Service alone, and its
    # merge bot's modes and group sizes, owner/name=<value> entries.
    worker_url) [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ && $2 == "http://${P}stub-merge-window.$NS.svc:$STUB_MERGE_WINDOW_PORT" ]]; return ;;
    bot_modes) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=(off|print|stage|drain|land)(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=(off|print|stage|drain|land))*$' ;;
    bot_sizes) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=[1-9][0-9]{0,9}(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+=[1-9][0-9]{0,9})*$' ;;
    cancels) re='^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_][A-Za-z0-9_.-]*\.ya?ml(,[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_][A-Za-z0-9_.-]*\.ya?ml)*$' ;;
    # The Legion bearers' bindings (DISPATCH_LEGION_STATE_TOKEN_URLS): KEY=URL entries, each a
    # project key bound to the Legion stand-in's Service alone.
    legion_urls)
      [[ ${NS:-} =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || return 1
      re="^[A-Z][A-Z0-9]{1,9}=http://${P}stub-legion\\.$NS\\.svc:$STUB_LEGION_PORT(,[A-Z][A-Z0-9]{1,9}=http://${P}stub-legion\\.$NS\\.svc:$STUB_LEGION_PORT)*\$"
      ;;
    *) die "valid: no kind $1" ;;
  esac
  [[ $2 =~ $re ]]
}

# positive_rate VALUE: true when VALUE is a decimal number above 0 with up to 4 integer and 3
# fractional digits (typing --typing-rate, open-docs --updates-per-minute).
positive_rate() {
  [[ $1 =~ ^(0|[1-9][0-9]{0,3})(\.[0-9]{1,3})?$ ]] && awk -v r="$1" 'BEGIN { exit !(r > 0) }'
}

# duration_seconds D: a Go duration of one unit (90s, 10m, 1h), or 0, in seconds.
duration_seconds() {
  local n=${1%?}
  case $1 in
    0) echo 0 ;;
    *s) echo "$n" ;;
    *m) echo $((n * 60)) ;;
    *h) echo $((n * 3600)) ;;
  esac
}

# positive_number N: succeeds when N is a decimal number above 0 (0.5 passes; 0, 0.0 and a
# non-number fail). valid's factor is regex-only and cannot make the > 0 test, so this is its own.
positive_number() {
  awk -v n="$1" 'BEGIN { exit !(n ~ /^[0-9]+(\.[0-9]+)?$/ && n > 0) }'
}

# ---- arguments ----------------------------------------------------------------------------------

declare -A OPT=()
POS=()

# parse "VALUE FLAGS" "BOOLEAN FLAGS" ARGS...: OPT[flag] and POS, then the required --namespace
# into NS. Every subcommand calls it first, so each refuses a missing namespace before anything
# else.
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
          die "$CMD takes no $1 (see cluster.sh --help)"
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

# positional N WHAT: refuse anything but N positional arguments.
positional() {
  [ ${#POS[@]} -eq "$1" ] || die "$CMD takes $2 (got ${#POS[@]} arguments: ${POS[*]:-none})"
}

# ---- registry -------------------------------------------------------------------------------------

# registry_digest REGISTRY REPO REF: the digest that a manifest read of REF (a tag or a digest)
# answers, with an anonymous pull token when the registry asks for one (ghcr.io does). Fails when
# the registry does not answer 200 with a digest.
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
    # The token reaches curl on standard input from printf, a shell builtin, in no command line.
    headers=$(printf 'Authorization: Bearer %s' "$token" | curl -sSI --max-time 30 -H @- -H "Accept: $MANIFEST_TYPES" "$url" | tr -d '\r') || return 1
    first=${headers%%$'\n'*}
  fi
  [[ $first =~ ^HTTP/[0-9.]+\ 200 ]] || return 1
  sed -n 's/^docker-content-digest:[[:space:]]*\(sha256:[0-9a-f]\{64\}\).*$/\1/Ip' <<<"$headers" | grep -m1 .
}

# resolve_image REF: REF (registry/repository:tag or @sha256:digest) as registry/repository@digest,
# read from the registry. Fails, naming REF, when it does not resolve. In-cluster mode reaches no
# registry: it answers REF's own digest unread, and fails, naming REF, when REF names none.
resolve_image() {
  local ref=$1
  if ! [[ $ref =~ ^([a-z0-9.-]+\.[a-z]+(:[0-9]+)?)/([a-z0-9._/-]+)(:([A-Za-z0-9._-]{1,128}))?(@(sha256:[0-9a-f]{64}))?$ ]]; then
    note "image '$ref' is not registry/repository:tag or registry/repository@sha256:<digest>"
    return 1
  fi
  local registry=${BASH_REMATCH[1]} repo=${BASH_REMATCH[3]} tag=${BASH_REMATCH[5]} digest=${BASH_REMATCH[7]} got
  if [ -z "$tag$digest" ]; then
    note "image '$ref' names neither a tag nor a digest"
    return 1
  fi
  if [ -n "$IN_CLUSTER" ]; then
    if [ -z "$digest" ]; then
      note "image '$ref' names no digest: in-cluster mode reaches no registry, so give it as registry/repository@sha256:<digest>"
      return 1
    fi
    printf '%s/%s@%s\n' "$registry" "$repo" "$digest"
    return 0
  fi
  if ! got=$(registry_digest "$registry" "$repo" "${digest:-$tag}"); then
    note "image '$ref' does not resolve: $registry answered no manifest for it, or could not be reached"
    return 1
  fi
  if [ -n "$digest" ] && [ "$got" != "$digest" ]; then
    note "image '$ref' resolves to $got, not to the digest it names"
    return 1
  fi
  printf '%s/%s@%s\n' "$registry" "$repo" "$got"
}

# image_for_commit SHA: ghcr.io's envoy image of SHA by digest. It answers from INCLUSTER_IMAGES
# first (a digest a flag gave). Outside in-cluster mode, with none there, it resolves the tag or
# walks SHA's first-parent ancestors on cybermonklabs/legion (gh api) to the newest that has one and
# dies naming both; in in-cluster mode, which has no GitHub credential, it dies naming the flag to
# pass. Nothing has been created by then.
image_for_commit() {
  local commit=$1 image c i
  if [ -n "${INCLUSTER_IMAGES[$commit]:-}" ]; then
    printf '%s\n' "${INCLUSTER_IMAGES[$commit]}"
    return 0
  fi
  [ -z "$IN_CLUSTER" ] ||
    die "in-cluster mode has no GitHub credential to walk to an image of $commit: pass its image by digest (--dispatch-image for up, --fleet-image $commit=<ref@sha256> for replay-mix --fleet, --to-image for a rollout)"
  if image=$(resolve_image "$ENVOY_IMAGE_REPO:$commit" 2>/dev/null); then
    printf '%s\n' "$image"
    return 0
  fi
  c=$commit
  for ((i = 0; i < 100; i++)); do
    c=$(gh api "repos/$LEGION_REPO/commits/$c" --jq '.parents[0].sha // empty') ||
      die "no image $ENVOY_IMAGE_REPO:$commit, and gh api could not read commit $c of $LEGION_REPO"
    [[ $c =~ ^[0-9a-f]{40}$ ]] || die "no image $ENVOY_IMAGE_REPO:$commit, and no first-parent ancestor of it on $LEGION_REPO within $i commits has one"
    if resolve_image "$ENVOY_IMAGE_REPO:$c" >/dev/null 2>&1; then
      die "no image $ENVOY_IMAGE_REPO:$commit (a main commit that touches packages/envoy gets one on push, and a branch head once a run of release-envoy-listener.yaml on its branch ends green, pushed by image-candidate.yaml); the newest first-parent ancestor on $LEGION_REPO main that has one is $c: pass --dispatch-commit $c, or publish an image of $commit"
    fi
  done
  die "no image $ENVOY_IMAGE_REPO:$commit, and none of its 100 newest first-parent ancestors on $LEGION_REPO has one"
}

# incluster_arm_image CMD COMMIT FLAG: in in-cluster mode, record the image OPT[FLAG] gives for
# COMMIT in INCLUSTER_IMAGES, so image_for_commit answers it (in-cluster has no gh to walk);
# required and validated by name before anything is applied. Outside in-cluster mode, FLAG is
# refused, since image_for_commit walks to the image there.
incluster_arm_image() {
  local cmd=$1 commit=$2 flag=$3 val=${OPT[$3]:-}
  if [ -n "$IN_CLUSTER" ]; then
    [ -n "$val" ] || die "$cmd (in-cluster): --$flag <ref@sha256> is required for commit $commit: in-cluster mode has no GitHub credential to walk to its image"
    valid image "$val" || die "$cmd: --$flag '$val' is not registry/repository@sha256:<digest>"
    INCLUSTER_IMAGES[$commit]=$val
  else
    [ -z "$val" ] || die "$cmd: --$flag is only for in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1); outside it image_for_commit walks to the image"
  fi
}

# incluster_fleet_images SPEC: in in-cluster mode, record each --fleet build's image by digest from
# --fleet-image (<sha>=<ref@sha256>,<sha>=<ref@sha256>) in INCLUSTER_IMAGES, refusing by name a pair
# that is malformed, names a commit SPEC does not, or leaves a build with no image; outside
# in-cluster mode --fleet-image is refused, since image_for_commit walks. Refuses before anything is
# applied.
incluster_fleet_images() {
  local spec=$1 fi=${OPT[fleet-image]:-} pairs pair sha ref
  if [ -z "$IN_CLUSTER" ]; then
    [ -z "$fi" ] || die "replay-mix: --fleet-image is only for in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1); outside it image_for_commit walks to each build's image"
    return 0
  fi
  [ -n "$fi" ] || die "replay-mix (in-cluster): --fleet-image <sha>=<ref@sha256>,... is required: in-cluster mode has no GitHub credential to walk to each --fleet build's image"
  IFS=, read -r -a pairs <<<"$fi"
  for pair in "${pairs[@]}"; do
    sha=${pair%%=*} ref=${pair#*=}
    { [ "$sha" != "$pair" ] && [ -n "$ref" ]; } || die "replay-mix: --fleet-image '$pair' is not <sha>=<ref@sha256>"
    valid commit "$sha" || die "replay-mix: --fleet-image '$pair' names '$sha', which is not a full 40-hex commit sha"
    valid image "$ref" || die "replay-mix: --fleet-image '$pair' image '$ref' is not registry/repository@sha256:<digest>"
    replay_fleet_has "$spec" "$sha" || die "replay-mix: --fleet-image names build $sha, which is no build of --fleet ($spec)"
    INCLUSTER_IMAGES[$sha]=$ref
  done
  while read -r sha _; do
    [ -n "${INCLUSTER_IMAGES[$sha]:-}" ] || die "replay-mix (in-cluster): --fleet build $sha has no --fleet-image; give each build's image by digest (--fleet-image $sha=<ref@sha256>)"
  done < <(replay_fleet_builds "$spec")
}

# production_file PATH: PATH on the production repository's main (--production-repo).
production_file() {
  gh api "repos/$PRODUCTION_REPO/contents/$1?ref=main" -H 'Accept: application/vnd.github.raw' ||
    die "gh api could not read $1 on $PRODUCTION_REPO main"
}

# ---- manifests ------------------------------------------------------------------------------------

# Every placeholder the manifests hold, and the kind (valid) its value must be.
declare -A PLACEHOLDER_KIND=(
  [NAMESPACE]=namespace [RUN_ID]=run [STORAGE_CLASS]=storage_class [OIDC_ISSUER]=issuer
  [ENVOY_IMAGE]=image [LISTENER_IMAGE]=image [PG_IMAGE]=image [SOCAT_IMAGE]=image [RUNNER_IMAGE]=image
  [PG_TIER]=tier [PG_CPU]=cpu [PG_MEMORY]=memory [PG_VOLUME]=volume [NATS_CLAIM]=volume
  [PG_MAX_CONNECTIONS]=pg_setting [PG_SHARED_BUFFERS]=pg_setting [PG_EFFECTIVE_CACHE_SIZE]=pg_setting
  [PG_WORK_MEM]=pg_setting [PG_MAINTENANCE_WORK_MEM]=pg_setting [PG_MAX_WAL_SIZE]=pg_setting
  [PG_PASSWORD]=hex [DISPATCH_TOKEN]=hex [LISTENER_TOKEN]=hex [SIGNING_KEY]=hex [PUSH_VAPID_KEY]=vapid_key [ACCOUNT_JWT]=jwt
  [OIDC_KEY_ID]=b64url256 [OIDC_KEY_X]=b64url256 [OIDC_KEY_Y]=b64url256 [OMP_SESSION]=label_value
  [DSN_HOST]=dsn_host [DSN_PORT]=port [DSN_LOGIN_SECRET]=pod [DSN_SSLMODE]=sslmode [DSN_INSTANCE]=pod
  [DSN_DBNAME]=dbname [DATABASE_URL_KEY]=secret_key [PG_COMPUTE_CLASS]=label_value
  [RESTORE_SERVICE_ACCOUNT]=pod [RESTORE_DEADLINE]=restore_deadline [RUNNER_DEADLINE]=restore_deadline [DUMP_BUCKET]=bucket [DUMP_PREFIX]=dump_prefix
  [RESTORE_WORK]=volume [RESTORE_EPHEMERAL]=volume
  [SCRATCH_SQL_JOB]=pod [SCRATCH_SQL_RUN]=run [SCRATCH_SQL_IMAGE]=image [SCRATCH_SQL_ARGS]=scratch_args
  [SCRATCH_SQL_DEADLINE]=restore_deadline [SCRATCH_SQL_WAIT]=restore_deadline [SCRATCH_SQL_CONFIGMAP]=pod [SCRATCH_SQL_KEY]=secret_key
  [CATALOG_JOB]=pod [CATALOG_IMAGE]=image [CATALOG_DEADLINE]=restore_deadline
  [RECALL_JOB]=pod [RECALL_IMAGE]=image [RECALL_DEADLINE]=restore_deadline [RECALL_CONFIGMAP]=pod
  [RECALL_DSN_ENV]=env_name [RECALL_COPY_WAIT]=seconds [RECALL_EXEC]=recall_exec
  [DISPATCH_NAME]=pod [DISPATCH_ROLE]=pod [DISPATCH_BUILD]=label_value [DISPATCH_COMMAND]=command [MIGRATE_COMMAND]=command
  [DISPATCH_MEMORY]=dispatch_memory [DRIVE_DEADLINE]=drive_deadline
  [GITHUB_FAKE_IMAGE]=image [GITHUB_FAKE_LATENCY]=latency [GITHUB_FAKE_REPOS]=repos
  [GITHUB_APP_CLIENT_ID]=app_client_id [GITHUB_APP_PEM_B64]=pem_b64
  [DISPATCH_SERVICE]=pod [DISPATCH_API]=api_flag [DISPATCH_ROLES]=roles [DISPATCH_CPU]=dispatch_cpu
  [DISPATCH_REPLICAS]=replicas [DISPATCH_MIGRATE_STEP]=step_on [READY_PATH]=ready_path
  [READY_DELAY]=seconds [READY_PERIOD]=seconds [READY_TIMEOUT]=seconds
  [GRACE_SECONDS]=seconds [PRESTOP_SECONDS]=seconds [MIGRATE_NAME]=pod [MIGRATE_DEADLINE]=migrate_deadline
  [STUB_EMBED_KEY]=hex [STUB_MERGE_WINDOW_ANSWER_TIME]=answer_time [STUB_MERGE_WINDOW_NO_RECORD]=words [STUB_CHAT_KEY]=hex [STUB_BROKER_KEY]=hex [GITHUB_WEBHOOK_SECRET]=hex
  [MERGE_WINDOW_REPOS]=repos [MERGE_WINDOW_WORKER_URL]=worker_url [MERGE_BOT_MODES]=bot_modes [MERGE_BOT_GROUP_SIZES]=bot_sizes
  [SIGN_IN_CLIENT_SECRET]=hex [SIGN_IN_ISSUER_IP]=ip [FILE_STORE_IP]=ip
  [MERGE_GROUP_CANCELS]=cancels [CANCEL_APP_CLIENT_ID]=app_client_id [CANCEL_APP_PEM_B64]=pem_b64
  [LEGION_STATE_TOKEN_URLS]=legion_urls
)
for setting in "${POOL_SETTINGS[@]}"; do PLACEHOLDER_KIND[$setting]=pool_size; done
unset setting

# The placeholders that are a label's whole value, on that label's own line
# (`theorem.dev/omp-session: __OMP_SESSION__`): an empty value leaves the line out, as a run with
# no session labels no pod with one, and any other value is written in double quotes, so YAML
# reads it as the string a label value must be (123 and true are label values, which YAML would
# read as a number and a boolean). The Postgres pod's ComputeClass is one too: a run that names
# none selects no class; and so is the run of the scratch-instance tool's Job, which `cluster.sh
# instance` runs in no run.
LABEL_PLACEHOLDERS=" OMP_SESSION DISPATCH_BUILD PG_COMPUTE_CLASS SCRATCH_SQL_RUN "
# The placeholders a manifest may leave out, each on a line of its own: a Dispatch setting a
# Deployment may leave unset (`- {name: DISPATCH_ROLES, value: "__DISPATCH_ROLES__"}`), so the
# server takes its default, and the merge window's stand-in's -no-record words, which a run on its
# sample has none of. An empty value leaves the line out, and any other value is written as it is.
OPTIONAL_PLACEHOLDERS=" DISPATCH_ROLES DISPATCH_MIGRATE_STEP ${POOL_SETTINGS[*]} MERGE_WINDOW_REPOS MERGE_WINDOW_WORKER_URL MERGE_BOT_MODES MERGE_BOT_GROUP_SIZES MERGE_GROUP_CANCELS STUB_MERGE_WINDOW_NO_RECORD "
OPTIONAL_PLACEHOLDERS+="LEGION_STATE_TOKEN_URLS "

# manifest_markers_ok FILE: FILE's # @incluster / # @cloudsql / # @githubfake / # @stubembed /
# # @dump blocks are each closed by a # @end, none nested and none left open. Returns non-zero when
# a marker is unclosed, nested or an # @end stands with no open block, so render_manifest can refuse
# it rather than delete to end of file.
manifest_markers_ok() {
  awk '
    /^[[:space:]]*# @(incluster|cloudsql|githubfake|stubembed|dump)$/ { if (open) exit 1; open = 1; next }
    /^[[:space:]]*# @end$/ { if (!open) exit 1; open = 0; next }
    END { if (open) exit 1 }' "$1"
}

# render_manifest FILE KEY=VALUE...: FILE with each __KEY__ replaced by its VALUE, which must have
# the key's shape (a LABEL_PLACEHOLDERS or OPTIONAL_PLACEHOLDERS key's empty value leaves its line
# out); dies when a placeholder is left. It first chooses the database shape by state.json's
# database (incluster when no state file): it deletes the other mode's # @<mode> ... # @end blocks,
# the GitHub fake's for a run that names none or under RENDER_WITHOUT_GITHUB_FAKE (a server with no
# NATS, which refuses the merge window's settings), the stub embedder's for a run that starts none
# (state.json stub_embed, which each replay-mix writes as it starts it) and the dump's for a render
# given no DUMP_BUCKET (restore.yaml as the SQL pod), and every marker line, so a file holding both
# shapes renders as one. The sed script goes through stdin, so no credential is on a command line.
render_manifest() {
  local file=$1 kv key value kind script="" out left mode=incluster fake_latency="" embed=""
  shift
  [ ! -f "${STATE:-}" ] || mode=$(jq -r '.database // "incluster"' "$STATE") || die "render: reading the run's database from state.json failed"
  [ ! -f "${STATE:-}" ] || fake_latency=$(jq -r '.github_fake // empty | .latency' "$STATE") || die "render: reading the GitHub fake from state.json failed"
  [ ! -f "${STATE:-}" ] || embed=$(jq -c '.stub_embed // empty' "$STATE") || die "render: reading the stub embedder from state.json failed"
  manifest_markers_ok "$file" || die "render: $file holds a # @incluster/# @cloudsql/# @githubfake/# @stubembed/# @dump marker left unclosed or an # @end with no open block"
  # These lead the sed script so the substitutions below run on the kept lines alone; a manifest
  # with no marker is unchanged.
  if [ "$mode" = cloudsql ]; then
    script+='/^[[:space:]]*# @incluster$/,/^[[:space:]]*# @end$/d'$'\n'
  else
    script+='/^[[:space:]]*# @cloudsql$/,/^[[:space:]]*# @end$/d'$'\n'
  fi
  [ -n "$fake_latency" ] && [ -z "$RENDER_WITHOUT_GITHUB_FAKE" ] || script+='/^[[:space:]]*# @githubfake$/,/^[[:space:]]*# @end$/d'$'\n'
  [ -n "$embed" ] || script+='/^[[:space:]]*# @stubembed$/,/^[[:space:]]*# @end$/d'$'\n'
  [[ " $* " == *" DUMP_BUCKET="* ]] || script+='/^[[:space:]]*# @dump$/,/^[[:space:]]*# @end$/d'$'\n'
  script+='/^[[:space:]]*# @\(incluster\|cloudsql\|githubfake\|stubembed\|dump\|end\)$/d'$'\n'
  for kv in "$@"; do
    key=${kv%%=*} value=${kv#*=}
    kind=${PLACEHOLDER_KIND[$key]:-}
    [ -n "$kind" ] || die "render: no placeholder $key"
    if [[ $LABEL_PLACEHOLDERS$OPTIONAL_PLACEHOLDERS == *" $key "* && -z $value ]]; then
      script+="/__${key}__/d"$'\n'
      continue
    fi
    if ! valid "$kind" "$value"; then
      case $kind in hex | jwt | pem_b64 | vapid_key) value='<redacted>' ;; esac
      die "render: $key value '$value' is not a valid $kind"
    fi
    [[ $LABEL_PLACEHOLDERS != *" $key "* ]] || value=\"$value\"
    script+="s|__${key}__|${value}|g"$'\n'
  done
  script+="s|__P__|${P}|g"$'\n'
  out=$(sed -f - "$file" <<<"$script") || die "render: filling $file's placeholders failed"
  left=$(grep -o '__[A-Z][A-Z0-9_]*__' <<<"$out" | sort -u | tr '\n' ' ' || true)
  [ -z "$left" ] || die "render: $file still holds ${left% } once filled"
  printf '%s\n' "$out"
}

# DEPLOYMENTS_JQ: a jq def of the run's Dispatch Deployments (up --layout), state.json's
# deployments, each {name, roles, replicas, cpu, memory, pools}, or, for a state.json that records
# none, the one Deployment of every role that up made before the layouts, at its
# dispatch_memory. deployments_jq passes it the defaults it reads.
# shellcheck disable=SC2016 # $cpu and $memory are jq's variables
DEPLOYMENTS_JQ='def deployments: . as $s | (.deployments // [{name: "dispatch", roles: ["all"], replicas: 1, cpu: $cpu, pools: {}}])
    | map(if .roles == ["all"] then .memory = ($s.dispatch_memory // $memory) else . end);
  def serves_api: (.roles | index("api") != null or . == ["all"]);
  def dispatch_values: "DISPATCH_NAME=\(.name)", "DISPATCH_API=\(serves_api)", "DISPATCH_ROLES=\(if .roles == ["all"] then "" else .roles | join(",") end)",
    "DISPATCH_CPU=\(.cpu)", "DISPATCH_MEMORY=\(.memory)", (.pools as $p | $pools[] | "\(.)=\($p[.] // "")");'

# deployments_jq FILTER [JQ ARGS...]: FILTER (raw output) on state.json with DEPLOYMENTS_JQ's
# defs.
deployments_jq() {
  local filter=$1
  shift
  jq -r --arg cpu "$DISPATCH_CPU_DEFAULT" --arg memory "$DISPATCH_MEMORY_DEFAULT" --argjson pools "$POOL_SETTINGS_JSON" "$@" \
    "$DEPLOYMENTS_JQ $filter" "$STATE"
}

# manifest_values: every placeholder's value from state.json, as KEY=VALUE lines. A state.json
# that records no session (session null, or a run up started before it recorded one) gives
# OMP_SESSION an empty value, so no pod carries the session label; one that records no
# dispatch_memory gives DISPATCH_MEMORY_DEFAULT, and one that records no compute class selects
# none. The run's database is the copy's Postgres pod (its Service and postgres-credentials) or
# the database outside the pod that up's flags named. The Dispatch values are those of the run's
# first Deployment, the one that serves api, at 0 replicas (apply_dispatch_one sets another
# Deployment's over them); a build whose image carries envoy-dispatch migrate (state.json
# migrate_step) gets DISPATCH_MIGRATE_STEP=on and readiness on /readyz, at READY_PROBE_READYZ's
# timings, and any other build readiness on /healthz at READY_PROBE_HEALTHZ's. The drive's, the
# restore's and the migrate Job's own values are their callers' (drive_create, restore_run,
# migrate_job_run).
manifest_values() {
  local readyz healthz
  readyz=$(IFS=,; echo "[${READY_PROBE_READYZ[*]}]") healthz=$(IFS=,; echo "[${READY_PROBE_HEALTHZ[*]}]")
  # shellcheck disable=SC2016 # $grace and $prestop are jq's variables
  deployments_jq '"NAMESPACE=\(.namespace)", "RUN_ID=\(.run)", "STORAGE_CLASS=\(.storage_class)", "OIDC_ISSUER=\(.oidc_issuer)",
    (deployments[0] | dispatch_values), "DISPATCH_SERVICE=\($p)dispatch", "DISPATCH_ROLE=dispatch", "DISPATCH_BUILD=", "DISPATCH_REPLICAS=0",
    "DISPATCH_COMMAND=\(if .database == "cloudsql" then "[/bin/sh, -ec]" else "[/usr/local/bin/envoy-dispatch]" end)",
    "MIGRATE_COMMAND=\(if .database == "cloudsql" then "[/bin/sh, -ec]" else "[/usr/local/bin/envoy-dispatch, migrate]" end)",
    "DISPATCH_MIGRATE_STEP=\(if .migrate_step == true then "on" else "" end)",
    "READY_PATH=\(if .migrate_step == true then "/readyz" else "/healthz" end)",
    ((if .migrate_step == true then $readyz else $healthz end) as $probe
      | "READY_DELAY=\($probe[0])", "READY_PERIOD=\($probe[1])", "READY_TIMEOUT=\($probe[2])"),
    "GRACE_SECONDS=\(.grace_seconds // $grace)", "PRESTOP_SECONDS=\(.prestop_seconds // $prestop)",
    "ENVOY_IMAGE=\(.images.dispatch)", "LISTENER_IMAGE=\(.images.listener)",
    "PG_IMAGE=\(.images.postgres)", "SOCAT_IMAGE=\(.images.socat)", "RUNNER_IMAGE=\(.images.runner)",
    "PG_TIER=\(.postgres.tier)", "PG_CPU=\(.postgres.cpu)", "PG_MEMORY=\(.postgres.memory)",
    "PG_VOLUME=\(.postgres.volume)", "PG_COMPUTE_CLASS=\(.postgres.compute_class // "")",
    "NATS_CLAIM=\(.hub_claim_gi // $hub_claim_default)Gi", "RUNNER_DEADLINE=\(.runner_deadline_seconds // $runner_deadline)",
    "PG_MAX_CONNECTIONS=\(.postgres.settings.max_connections)",
    "PG_SHARED_BUFFERS=\(.postgres.settings.shared_buffers)",
    "PG_EFFECTIVE_CACHE_SIZE=\(.postgres.settings.effective_cache_size)",
    "PG_WORK_MEM=\(.postgres.settings.work_mem)",
    "PG_MAINTENANCE_WORK_MEM=\(.postgres.settings.maintenance_work_mem)",
    "PG_MAX_WAL_SIZE=\(.postgres.settings.max_wal_size)",
    "ACCOUNT_JWT=\(.secrets.account_token)",
    "OIDC_KEY_ID=\(.oidc_key.kid)", "OIDC_KEY_X=\(.oidc_key.x)", "OIDC_KEY_Y=\(.oidc_key.y)", "OMP_SESSION=\(.session // "")",
    "PG_PASSWORD=\(.secrets.pg_password)", "DISPATCH_TOKEN=\(.secrets.dispatch_token)",
    "LISTENER_TOKEN=\(.secrets.listener_token)", "SIGNING_KEY=\(.secrets.signing_key)", "PUSH_VAPID_KEY=\(.secrets.push_vapid_key)",
    "DSN_DBNAME=dispatch", "DATABASE_URL_KEY=DATABASE_URL",
    (if .database == "cloudsql" then
       "DSN_HOST=\(.cloudsql.host)", "DSN_PORT=\(.cloudsql.port)", "DSN_LOGIN_SECRET=\(.cloudsql.login_secret)",
       "DSN_SSLMODE=require", "DSN_INSTANCE=\(.cloudsql.instance)"
     else
       "DSN_HOST=postgres.\(.namespace).svc", "DSN_PORT=5432", "DSN_LOGIN_SECRET=postgres-credentials",
       "DSN_SSLMODE=disable", "DSN_INSTANCE=postgres"
     end),
    (if .github_fake != null then
       "GITHUB_FAKE_IMAGE=\(.github_fake.image)", "GITHUB_FAKE_LATENCY=\(.github_fake.latency)",
       "GITHUB_APP_CLIENT_ID=\(.github_fake.client_id)", "GITHUB_APP_PEM_B64=\(.secrets.github_app_pem_b64)",
       "GITHUB_WEBHOOK_SECRET=\(.secrets.github_webhook_secret)",
       (if .github_fake.repos != null then "GITHUB_FAKE_REPOS=\(.github_fake.repos)" else empty end),
       "MERGE_WINDOW_REPOS=\(.github_fake.merge_window.repos // "")",
       "MERGE_WINDOW_WORKER_URL=\(if (.github_fake.merge_window.repos // "") == "" then "" else "http://\($p)stub-merge-window.\(.namespace).svc:\($stub_port)" end)",
       "MERGE_BOT_MODES=\(.github_fake.merge_window.bot_modes // "")", "MERGE_BOT_GROUP_SIZES=\(.github_fake.merge_window.bot_group_sizes // "")",
       "MERGE_GROUP_CANCELS=\(.github_fake.merge_group_cancels // "")",
       "CANCEL_APP_CLIENT_ID=\(.github_fake.cancel_client_id)", "CANCEL_APP_PEM_B64=\(.secrets.cancel_app_pem_b64)",
       (if .stub_merge_window != null then
          "STUB_MERGE_WINDOW_ANSWER_TIME=\(if .stub_merge_window.answer_time == "sample" then "-sample=\($mw_sample)" else "-latency=\(.stub_merge_window.latency)" end)",
          "STUB_MERGE_WINDOW_NO_RECORD=\(.stub_merge_window.why // "")"
        else empty end)
     else empty end),
    "STUB_CHAT_KEY=\(.secrets.stub_chat_token)", "STUB_BROKER_KEY=\(.secrets.stub_broker_token)",
    "LEGION_STATE_TOKEN_URLS=\(.namespace as $ns | [(.stub_legion_projects // [])[] | "\(.project)=http://\($p)stub-legion.\($ns).svc:\($legion_port)"] | join(","))",
    (if .secrets.sign_in_client_secret != null then "SIGN_IN_CLIENT_SECRET=" + .secrets.sign_in_client_secret else empty end),
    (if .sign_in_issuer_ip != null then "SIGN_IN_ISSUER_IP=\(.sign_in_issuer_ip)" else empty end),
    (if .file_store_ip != null then "FILE_STORE_IP=\(.file_store_ip)" else empty end),
    (if .stub_embed != null then "STUB_EMBED_KEY=\(.secrets.stub_embed_key)" else empty end)' \
    --arg grace "$GRACE_SECONDS_DEFAULT" --arg prestop "$PRESTOP_SECONDS_DEFAULT" --arg stub_port "$STUB_MERGE_WINDOW_PORT" \
    --arg mw_sample "$STUB_MERGE_WINDOW_SAMPLE_PATH" --arg legion_port "$STUB_LEGION_PORT" --arg hub_claim_default "$HUB_CLAIM_DEFAULT_GI" --arg p "$P" \
    --arg runner_deadline "$RUNNER_DEADLINE_SECONDS" --argjson readyz "$readyz" --argjson healthz "$healthz"
}

# require_own_issuer: refuse, before anything changes, a run whose state.json a cluster.sh from
# before the copy's own token issuer wrote. Such a state.json holds the cluster's https issuer and
# no oidc_key and no account token, so no manifest of it renders again: db-size and redeploy, which
# render one after they have scaled the copy down, would stop there with the copy left down.
require_own_issuer() {
  [ -n "$(state '.oidc_key.kid // empty')" ] ||
    die "$CMD: run $RUN's state.json holds no oidc_key: a cluster.sh from before the copy served its own token issuer made it, so its manifests no longer render. Nothing was changed. Take it down and start a new run: cluster.sh down --namespace $NS, then cluster.sh up"
}

# apply_manifest NAME [KUBECTL ARGS...]: manifests/NAME rendered from state.json, MANIFEST_OVERRIDES
# taken over its values, applied server-side, or given to the kubectl arguments named instead (the
# runner Job is created, not applied: the load-test Role may not patch it, and a server-side apply
# patches). Admission charges every
# new object to the namespace's ResourceQuota, and two objects admitted at once race on the
# quota's status: the loser is refused with "the object has been modified" and nothing of it is
# created. That refusal alone is retried, up to 5 tries 3 s apart; any other failure stops. The
# manifest is rendered before kubectl runs, so a render refusal stops the run as one.
apply_manifest() {
  local name=$1 values=() try err text manifest
  shift
  [ $# -gt 0 ] || set -- "${SSA[@]}"
  values=(${MANIFEST_OVERRIDES[@]+"${MANIFEST_OVERRIDES[@]}"})
  text=$(manifest_values) || die "reading state.json's values for manifests/$name failed"
  mapfile -t -O "${#values[@]}" values <<<"$text"
  manifest=$(render_manifest "$MANIFESTS/$name" "${values[@]}") ||
    die "rendering manifests/$name failed (above), so kubectl $1 was not run"
  err=$RUN_DIR/tmp/apply-$name.err
  mkdir -p -- "$RUN_DIR/tmp" || die "making $RUN_DIR/tmp for kubectl's errors failed"
  for try in 1 2 3 4 5; do
    if kube "$@" >/dev/null 2>"$err" <<<"$manifest"; then
      return 0
    fi
    if ! grep -q 'the object has been modified' "$err" || ((try == 5)); then break; fi
    note "kubectl $1 of manifests/$name: the quota was updated under it (try $try of 5); retrying in 3 s"
    sleep 3
  done
  cat -- "$err" >&2
  die "kubectl $1 of manifests/$name failed"
}

# pg_tier CPU MEMORY_GI: the Cloud SQL tier db-custom-<CPU>-<MB> and its documented default
# settings (https://cloud.google.com/sql/docs/postgres/flags; manifests/postgres.yaml cites
# each), as the JSON object state.json keeps under postgres.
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

# ---- run state --------------------------------------------------------------------------------------

# use_run [any-run]: RUN from --run, else from the lock. A --run that names a run other than the
# lock's is refused: the fixed names its commands would reach (the pods runner and postgres-0,
# the deployments dispatch and listener) belong to the run the lock names. Two kinds of command
# pass any-run, so that a --run of theirs neither compares nor reads the lock: collect, which
# only reads the run's directory on this pod (cmd_collect, collect_run), and the daemons, whose
# parent came through here already -- a lock read of theirs would be an API call with no retry
# before they write the pidfile that start_daemon waits for, and a lock that names another
# run ends the heartbeat at its patch's test op and the sampler with it. Then the run's directory
# and state.json, which must name NS and, when it records one, this PID namespace
# (pid_ns_check); then this command is registered as one that holds the run alive.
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

# pid_ns: this process's PID namespace (readlink /proc/self/ns/pid), empty where /proc gives none.
pid_ns() { readlink /proc/self/ns/pid 2>/dev/null || true; }

# pid_ns_foreign: the run was started in a PID namespace that is not this command's, so the pids
# it recorded (its command files, its daemons' pidfiles) name nothing here. It sets
# PID_NS_RECORDED (state.json's pid_ns, empty without state.json or without one in it) and
# PID_NS_HERE (this process's), which its callers name in their messages, and returns 0 only when
# both are set and differ: a state.json from before pid_ns (an older run) and a pod whose /proc
# gives no namespace are never foreign.
pid_ns_foreign() {
  PID_NS_RECORDED=""
  [ ! -f "$STATE" ] || PID_NS_RECORDED=$(jq -r '.pid_ns // ""' "$STATE")
  PID_NS_HERE=$(pid_ns)
  [ -n "$PID_NS_RECORDED" ] && [ -n "$PID_NS_HERE" ] && [ "$PID_NS_RECORDED" != "$PID_NS_HERE" ]
}

# pid_ns_check: refuse, before anything is registered or started, a command of a run that another
# PID namespace started (pid_ns_foreign). A Legion pod runs each role in a PID namespace of its
# own over one CLUSTER_ROOT, so a command from here would register itself as alive for a heartbeat
# it cannot see. Only the role that ran up drives its run; another role runs a copy of its own.
# status (read-only) and down (which deletes the run's objects and the lock without reading a pid)
# never come through here.
pid_ns_check() {
  pid_ns_foreign || return 0
  note "run $RUN was started in PID namespace $PID_NS_RECORDED by pod $(state '.holder_pod // "?"'), and this command runs in $PID_NS_HERE."
  die "$CMD: only the role that ran up can drive run $RUN: its pids mean nothing in this PID namespace, so a command from here would hold a heartbeat it cannot see. Run your own copy in another namespace, or ask that role's holder (issue $(lock_issue)) to run it. cluster.sh status and cluster.sh down work from here."
}

# lock_issue: the issue the lock names, "?" when there is no lock or no issue in it.
lock_issue() {
  local lock
  lock=$(kube_lock_get 2>/dev/null) || lock=""
  [ -n "$lock" ] || {
    echo '?'
    return 0
  }
  jq -r '.data.issue // "?"' <<<"$lock"
}

# proc_start PID: the process's start time (field 22 of /proc/PID/stat, read after the command name,
# which may hold spaces), so a pid the kernel reused for another process is told apart.
proc_start() { sed -E 's/^.*\) //' "/proc/$1/stat" 2>/dev/null | cut -d' ' -f20; }

# register_command: this command of RUN (never one of its daemons) is alive: its pid in
# <run>/commands/, holding its start time. The heartbeat renews the lock only while one is.
register_command() {
  [[ $CMD == _* ]] && return 0
  mkdir -p -- "$RUN_DIR/commands"
  proc_start "$$" >"$RUN_DIR/commands/$$"
}

# run_command_alive: the run is being driven: some command of RUN that registered itself is still
# the same live process, or a hold (--keep-for, cluster.sh hold) has not expired yet. The file of
# each command that is not that live process any more is removed.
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

# The hold: <run>/hold-until, the epoch second a hold of the run ends. run_command_alive calls a
# held run alive, so its heartbeat keeps renewing the lock with no command of it running and the
# copy stays whole for the steps and replays its caller types by hand; after the hold expires an
# abandoned run ages and goes stale as any other. all --keep writes one for --keep-for (default
# KEEP_FOR_DEFAULT), cluster.sh hold sets or extends it, and down removes it.
KEEP_FOR_DEFAULT=2h

# hold_until: the run's hold's end as epoch seconds; empty when it holds none.
hold_until() {
  local until
  until=$(cat -- "$RUN_DIR/hold-until" 2>/dev/null) || return 0
  [[ $until =~ ^[0-9]+$ ]] || return 0
  printf '%s\n' "$until"
}

# hold_set SECONDS: hold the run for SECONDS from now. It fails when the run has no directory here.
hold_set() {
  [ -d "$RUN_DIR" ] || return 1
  printf '%s\n' "$((EPOCHSECONDS + $1))" >"$RUN_DIR/hold-until"
}

# hold_at EPOCH: an epoch second as RFC 3339 UTC.
hold_at() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

set_run() {
  RUN=$1
  RUN_DIR=$CLUSTER_ROOT/$RUN
  STATE=$RUN_DIR/state.json
  LOADGEN=$RUN_DIR/loadgen
  FIXTUREBUCKETS=$RUN_DIR/fixturebuckets
  STORED_ORDER_BIN=$RUN_DIR/envoy-dispatch
  BROWSERTYPE_BIN=$RUN_DIR/browsertype
  # The runner Job's one pod, read from state.json so a command run after up in a new shell names
  # the same generated pod every exec and cp of the run reached; up resolves it (resolve_runner_pod)
  # and every later call reads it from here. Empty until up has resolved it, or for a run whose
  # state.json a cluster.sh from before the runner was a Job wrote.
  RUNNER_POD=""
  [ ! -f "$STATE" ] || RUNNER_POD=$(jq -r '.runner_pod // ""' "$STATE")
}

# state FILTER: one value of state.json.
state() { jq -r "$1" "$STATE"; }

# state_is FILTER: whether FILTER on state.json is true. A read that fails dies, naming FILTER,
# rather than reading as false inside an if, where neither errexit nor the test would see it.
state_is() {
  local v
  v=$(state "$1") || die "reading $1 from state.json failed"
  [ "$v" = true ]
}

# state_set FILTER [jq args...]: rewrite state.json through a filter, keeping it mode 600. A filter
# or write that fails dies with state.json as it was and no temporary file left: the callers that
# run with errexit off (dispatch_rollout, migrate_job_run) would otherwise move an empty file over
# the run's secrets and layout.
state_set() {
  local filter=$1 tmp
  shift
  tmp=$(umask 077 && mktemp "$RUN_DIR/.state.XXXXXX") || die "state.json: making a temporary file in $RUN_DIR failed"
  jq "$@" "$filter" "$STATE" >"$tmp" || {
    rm -f -- "$tmp"
    die "state.json: the filter '$filter' failed, so state.json is unchanged"
  }
  mv -- "$tmp" "$STATE" || {
    rm -f -- "$tmp"
    die "state.json: moving the rewritten file over $STATE failed, so state.json is unchanged"
  }
}

# loadgen_local ARGS: the run's loadgen on the worker pod, with its root in the run directory.
loadgen_local() { LOADTEST_ROOT=$RUN_DIR "$LOADGEN" "$@"; }

# endpoints JOB: every endpoint flag of loadgen seed and run (guard.go), into ENDPOINTS, and the
# directory in the runner that the job's credentials go in, into JOB_SECRETS: RUNNER_SECRETS/
# JOB.<random>, so two starts of one job name, of this command or of another one of the run, never
# share one. The three credentials are their -…-file forms, naming the files runner_start -c and
# replay_checksum write there (RUNNER_CREDENTIALS), so no credential is an argument of kubectl here
# or of anything in the runner pod. -metrics is Dispatch's API port, where it serves /metrics; a
# build that serves no /metrics there gives each sample empty metrics, which the sampler records
# as a failed read.
endpoints() {
  JOB_SECRETS=$RUNNER_SECRETS/$1.$(random_hex 8)
  [[ $JOB_SECRETS =~ ^/work/secrets/[A-Za-z0-9._-]+$ ]] || die "the runner job name '$1' is not letters, digits, '.', '_' and '-' alone"
  ENDPOINTS=(
    -url "http://${P}dispatch.$NS.svc:8766" -token-file "$JOB_SECRETS/dispatch-token"
    -listener "http://${P}listener.$NS.svc:9020" -listener-token-file "$JOB_SECRETS/listener-token"
    -nats "nats://${P}nats.$NS.svc:4222" -nats-mon "http://${P}nats-0.${P}nats-headless.$NS.svc:8222"
    -pprof "http://${P}dispatch-pprof.$NS.svc:6061" -metrics "http://${P}dispatch.$NS.svc:8766"
    -pg-file "$JOB_SECRETS/pg-url" -nats-server-name "${P}nats-0"
  )
}

pg_url() { printf 'postgres://dispatch:%s@postgres.%s.svc:5432/dispatch?sslmode=disable\n' "$(state .secrets.pg_password)" "$NS"; }

# credentials: the copy's Dispatch agent token, listener token and Postgres URL, one a line, in the
# order RUNNER_CREDENTIALS writes them: the standard input of the runner call that writes them.
credentials() {
  replay_api_tokens && pg_url
}

# replay_api_tokens: the copy's Dispatch agent token and listener token, one a line, in the order
# REPLAY_RUN_CREDENTIALS writes them. A --database cloudsql run's loadgen (replay-mix's run and its
# pg-statements) composes the clone's DSN from the runner's secretKeyRef env (as copy and Dispatch
# do), not from a Postgres URL this pod holds, so these two tokens are the whole of its standard
# input.
replay_api_tokens() {
  state .secrets.dispatch_token && state .secrets.listener_token
}

# RUNNER_SECRETS is where the runner jobs' credentials live: one directory per start under it
# (endpoints).
RUNNER_SECRETS=/work/secrets

# RUNNER_CREDENTIALS: the runner sh's own lines that claim the directory $secrets names and write
# the three lines of its standard input (credentials) into it, at mode 700, each file mode 600:
# dispatch-token, listener-token and pg-url, the files endpoints names. The claim is one mkdir,
# which fails on a directory that is there, so a start never writes into, or removes, another
# start's. Only sh builtins (read, printf) touch a credential, so none is an argument of a process
# there either. A claim that fails ends the sh with 1 and removes nothing; a read or a write that
# fails, or a HUP or TERM that reaches it while it writes, removes the directory and ends the sh,
# before anything is started (a signal that comes while read waits on standard input is taken once
# that read returns).
# shellcheck disable=SC2016 # expanded by the runner's sh
RUNNER_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && for f in dispatch-token listener-token pg-url; do IFS= read -r v && printf "%s\n" "$v" >"$secrets/$f" || exit 1; done) || { rm -rf -- "$secrets"; exit 1; }'

# REPLAY_RUN_CREDENTIALS: like RUNNER_CREDENTIALS, but for the replay's jobs (runner_start -C:
# replay-mix's loadgen run and its pg-statements). It claims the directory $secrets names, reads
# the two API tokens of replay_api_tokens into dispatch-token and listener-token, and composes the
# run's database's DSN into pg-url from the runner's own env (DSN_HOST, DSN_PORT, DSN_USER,
# DSN_PASSWORD and DSN_SSLMODE, as copy does) as a postgres:// URL, the user and the password
# percent-encoded byte by byte, since loadgen's -pg-file readers take a URL alone (parsePG).
# loadgen is given their -token-file, -listener-token-file and -pg-file forms (endpoints). No
# credential is an argument of any process: the tokens come on standard input and the DSN parts
# from env, sh builtins (read, printf) hand them on, and od, tr and sed read them on a pipe.
# shellcheck disable=SC2016 # expanded by the runner's sh
REPLAY_RUN_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; enc() { printf %s "$1" | od -An -tx1 -v | tr -d '"'"' \n'"'"' | sed '"'"'s/../%&/g'"'"'; }; (umask 077 && for f in dispatch-token listener-token; do IFS= read -r v && printf "%s\n" "$v" >"$secrets/$f" || exit 1; done && printf "postgres://%s:%s@%s:%s/dispatch?sslmode=%s\n" "$(enc "$DSN_USER")" "$(enc "$DSN_PASSWORD")" "$DSN_HOST" "$DSN_PORT" "$DSN_SSLMODE" >"$secrets/pg-url") || { rm -rf -- "$secrets"; exit 1; }'

# RUNNER_SECRETS_CLEANUP: the traps of the runner sh that waits on a job given credentials: its
# EXIT removes the directory $secrets names, and a HUP, INT or TERM exits through that EXIT, which
# dash, the runner image's sh, runs on no signal it does not trap. A sh started ignoring a signal
# cannot trap it: a detached job's sh ignores INT, as sh does in every background job, so an INT
# leaves it and its job running, and the directory goes when the job ends.
# shellcheck disable=SC2016 # expanded by the runner's sh
RUNNER_SECRETS_CLEANUP='trap "rm -rf -- \"\$secrets\"" EXIT; trap "exit 143" HUP INT TERM; '

# STUB_EMBED_CREDENTIALS: like RUNNER_CREDENTIALS, but for the stub embedder's job (runner_start -k):
# it claims the directory $secrets names and writes the one line of its standard input, the run's
# stub embedder key, into stub-embed-key, the file loadgen stub-embed's -key-file names.
# shellcheck disable=SC2016 # expanded by the runner's sh
STUB_EMBED_CREDENTIALS='(umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && IFS= read -r v && printf "%s\n" "$v" >"$secrets/stub-embed-key") || { rm -rf -- "$secrets"; exit 1; }'

# STUB_CHAT_CREDENTIALS: STUB_EMBED_CREDENTIALS for the answerer's stand-in (runner_start -t): the
# one line of its standard input, the run's stub-chat token, goes into stub-chat-token, the file
# loadgen stub-chat's -token-file names.
STUB_CHAT_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/stub-chat-token}
# STUB_LEGION_CREDENTIALS: the same for the Legion daemons' stand-in (runner_start -l): the one line
# of its standard input, the run's bearer of each project as one JSON object, goes into
# stub-legion-tokens, the file loadgen stub-legion's -token-file names.
STUB_LEGION_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/stub-legion-tokens}

# STUB_IDENTITY_CREDENTIALS: STUB_EMBED_CREDENTIALS for the sign-in stand-in (runner_start -i):
# the one line of its standard input, the run's sign-in client secret, goes into
# sign-in-client-secret, the file loadgen stub-identity's -client-secret-file names.
STUB_IDENTITY_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/sign-in-client-secret}
# WEBHOOK_SECRET_CREDENTIALS: STUB_EMBED_CREDENTIALS for the webhook sender (runner_start -w): the
# one line of its standard input, the listener's GitHub webhook secret, goes into
# github-webhook-secret, the file loadgen webhooks' -secret-file names.
WEBHOOK_SECRET_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/github-webhook-secret}
# STUB_BROKER_CREDENTIALS: STUB_EMBED_CREDENTIALS for the secrets broker's stand-in (runner_start
# -b): the one line of its standard input, the run's stub-broker token, goes into
# stub-broker-token, the file loadgen stub-broker's -token-file names.
STUB_BROKER_CREDENTIALS=${STUB_EMBED_CREDENTIALS//stub-embed-key/stub-broker-token}

# ---- the lock -------------------------------------------------------------------------------------

# kube_lock_get: the lock ConfigMap as JSON, empty when there is none.
kube_lock_get() {
  kube get configmap "$LOCK" --ignore-not-found -o json || die "kubectl could not read ConfigMap $LOCK in $NS"
}

# copy_is_ours WHAT: the lock still names this run, so WHAT -- a pod, a deployment, a runner job
# or a file of the copy, each of which carries the same fixed name in every run -- is this run's
# to stop, kill or remove. It reads the lock itself, LOCK_READ_TRIES tries
# LOCK_READ_RETRY_SECONDS apart, and never dies: a read of its own is the one thing a guarded
# write may not be refused for. It answers in three ways, the last two naming WHAT and why:
#
#   0  the copy is this run's. A read that found no lock at all (the namespace has none) says
#      nothing, and the caller acts as it would have.
#   1  the lock names another run, so the copy those fixed names reach is that run's.
#   2  no try answered, so nothing here knows whose that copy is. The note carries the words of
#      the last try's own failure (kubectl's, and kube_lock_get's die), which is all anyone is
#      told about a lock that could not be read.
#
# Every guarded helper refuses on either (copy_exec, through it runner_exec, postgres_exec and
# psql_write, runner_put, scale_to and runner_stop, which the header lists). The two pollers
# that come back -- pg_disk_watch and runner_wait's stop at its deadline -- end on 1 and act on
# nothing at a poll that answered 2, reading again at the next one: no answer is no reason to
# stop watching a step that still runs. Each of their polls asks this once and no more: both
# stop a job through runner_stop, which reads the lock here and, on 0, sends the signal itself
# and says whether kubectl delivered it, so no second read can fail where the first answered
# and leave the job running.
copy_is_ours() {
  local lock try rc err ans=2 errs
  # kubectl's own words for a read that failed, kept through a file: one command substitution
  # gives back the lock or that text, never both. /dev/null when this pod has nowhere to write,
  # and then the note below has no words to carry.
  errs=$(mktemp "${TMPDIR:-/tmp}/lock-read.XXXXXX" 2>/dev/null) || errs=/dev/null
  for ((try = 1; try <= LOCK_READ_TRIES; try++)); do
    rc=0
    # kube_lock_get dies in this command substitution's subshell alone, so a failed read is this
    # loop's to answer for, and each try leaves its standard error in errs for the note.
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

# step_gone PID START: the process PID is gone, or is another process now (its start time is no
# longer the START proc_start read when it was the step shell), or the run directory is gone. A
# step killed outright (a SIGKILL, an OOM, a worker turn cut short) runs neither
# pg_disk_watch_stop nor its EXIT trap, so what it left on this pod -- its disk watcher, the wait
# on its runner job (a command substitution the kill does not reach either) and the drive's sampler
# loop -- would poll on for ever. Step names, job names and pods repeat across runs, so such an
# orphan would later record a failure in a dead step's directory, sample a later drive into an old
# file, or TERM a new run's job of the same name. Each poll of pg_disk_watch, runner_wait and
# sample_role_loop asks this, and ends once it is true.
step_gone() {
  [ "$(proc_start "$1")" != "$2" ] || [ ! -d "$RUN_DIR" ]
}

# heartbeat_age RFC3339: seconds since it, or "unknown".
heartbeat_age() {
  local t
  t=$(date -u -d "$1" +%s 2>/dev/null) || {
    echo unknown
    return
  }
  echo $(($(now) - t))
}

# refuse_lock JSON: exit 2, naming the lock's holder and its heartbeat's age; past 15 min it is
# stale, and then the holder to confirm with before the down command that clears it is named. A
# stale heartbeat is not proof that the run is abandoned: a held run (--keep-for) whose hold
# expired, or a holder whose pod is wedged, still owns the copy its issue is measuring, and the
# down deletes a seeded copy that took an hour to make.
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

# kube_lock_take: create the lock ConfigMap for RUN; refuse_lock when another run holds it.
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

# ---- background daemons -------------------------------------------------------------------------------

# start_daemon NAME: `cluster.sh _NAME` in a session of its own, so it outlives this command and
# down stops it with its children by its process group. It writes its pidfile itself, and this
# waits for whichever comes first, that pidfile or the daemon's end, with no count of naps: a
# daemon a loaded machine is slow to start is still starting, not failed. setsid runs the daemon
# in place, since this shell's background job leads no process group of its own, so $! is the
# daemon itself; a daemon that has ended is gone or a zombie (pid_running). Job control is off for
# the start (set +m, undone at return by local -): with it on, as SHELLOPTS=monitor or a sourcing
# interactive shell gives it, the job would lead its own group, setsid would fork, and $! would be
# a launcher that exits at once while its daemon lives on.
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

# pid_running PID: PID is a process that has not ended. A child that has ended stays a zombie,
# which kill -0 still finds, until this shell reaps it. The 2>/dev/null comes before the read's
# input, so bash's own message for a /proc/PID that is gone is silenced too.
pid_running() {
  local stat
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}

# daemon_pid NAME: prints the pid that NAME's pidfile names when that is a live `cluster.sh _NAME`
# of this run, and fails otherwise. It reads the pidfile once. A daemon removes its own pidfile when
# it ends (the heartbeat's and the sampler's ends), so a second read can find no file.
daemon_pid() {
  local pid
  pid=$(cat -- "$RUN_DIR/$1.pid" 2>/dev/null) || return 1
  [[ $pid =~ ^[0-9]+$ ]] || return 1
  tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null | grep -qF -- "_$1 --namespace $NS --run $RUN" || return 1
  printf '%s\n' "$pid"
}

# daemon_alive NAME: NAME's pidfile names a live `cluster.sh _NAME` of this run.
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

# The heartbeat: every 60 s, the lock's heartbeat, by a JSON patch that first tests that the lock
# still names this run; it ends when the lock is gone or another run's, and when nothing drives the
# run any more (run_command_alive: no registered command of it is alive, and no hold holds it). A
# command that dies without its EXIT trap (killed, an OOM, a worker turn interrupted) then leaves a
# lock that ages, so after 15 min the next up names it stale with the down command; the run's next
# command restarts the heartbeat (ensure_daemons), and the sampler ends with the heartbeat.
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

# ---- the cgroup sampler ---------------------------------------------------------------------------

# SAMPLER_GRACE_CHECKS: the sampler ends by the heartbeat's rule (sampler_wait), so no role loop of
# a killed or torn-down run samples on: every 60 s it looks for a live heartbeat of the run, and
# stops after this many checks in a row with none, a grace of at least 60 s for a heartbeat that
# the run's next command is restarting.
SAMPLER_GRACE_CHECKS=2

# The script each copy container runs under one long-lived kubectl exec: every 5 s, its cgroup v2
# counters as "key value" lines, then "end". One exec per container for the whole run, not one per
# sample, keeps the worker's CPU low; the worker stamps each sample with its own clock. memory_max
# is memory.max as the kernel writes it: the limit in bytes, or max for a container with none.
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

# role_target ROLE: the pod role label, the container and (NATS) the pod name of a sampled role.
# drive, the open-documents drive's Job, is sampled only while that Job runs (drive_sample_start),
# never by the sampler, whose roles are SAMPLE_ROLES.
role_target() {
  T_POD=""
  case $1 in
    dispatch) T_ROLE=dispatch T_CONTAINER=envoy-dispatch ;;
    pprof) T_ROLE=dispatch T_CONTAINER=pprof ;;
    postgres) T_ROLE=postgres T_CONTAINER=postgres ;;
    nats-[0-2]) T_ROLE=nats T_CONTAINER=nats T_POD=$P$1 ;;
    listener) T_ROLE=listener T_CONTAINER=envoy-listener ;;
    runner) T_ROLE=runner T_CONTAINER=runner ;;
    drive) T_ROLE=drive T_CONTAINER=drive ;;
    *) die "no sampled role $1" ;;
  esac
}

# find_pod ROLE [NAME]: a running pod of the run with that role label (and that name), not being
# deleted; empty when none.
find_pod() {
  local pods
  pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$1" -o json) || return 1
  running_pod "$pods" "$1" "${2:-}"
}

# running_pod PODS ROLE [NAME]: in PODS (kubectl get pods -o json), a running pod with that role
# label (and that name), not being deleted; empty when none.
running_pod() {
  jq -r --arg role_label "$ROLE_LABEL" --arg role "$2" --arg name "${3:-}" '[.items[] | select(.metadata.deletionTimestamp == null
    and .status.phase == "Running" and .metadata.labels[$role_label] == $role and ($name == "" or .metadata.name == $name))
    | .metadata.name][0] // empty' <<<"$1"
}

# sample_at: the worker's clock, RFC 3339 with microseconds, into AT.
sample_at() {
  local now=$EPOCHREALTIME
  printf -v AT '%(%Y-%m-%dT%H:%M:%S)T' "${now%.*}"
  AT+=".${now#*.}Z"
}

# emit_error ROLE POD CONTAINER MESSAGE OUT [DEPLOYMENT]: a failed read: the error, and no number.
emit_error() {
  local msg=$4
  msg=${msg//\\/\\\\}
  msg=${msg//\"/\\\"}
  msg=${msg//[$'\001'-$'\037']/ }
  sample_at
  printf '{"at":"%s","role":"%s","deployment":"%s","pod":"%s","container":"%s","usage_usec":null,"throttled_usec":null,"cpu_max":"","memory_current":null,"inactive_file":null,"memory_max":"","error":"%s"}\n' \
    "$AT" "$1" "${6:-}" "$2" "$3" "$msg" >>"$5"
}

# parse_samples ROLE POD CONTAINER OUT [DEPLOYMENT]: SAMPLE_SCRIPT's blocks from stdin, one
# cgroupSample line per block, naming the Deployment of a Dispatch pod ("" for any other); a block
# missing a number, or whose memory.max is neither digits nor max, is an error line. Returns when
# the stream ends or stays silent for 30 s.
parse_samples() {
  local role=$1 pod=$2 ctr=$3 out=$4 dep=${5:-} line usage="" thr="" cmax="" cur="" inact="" mmax="" err=""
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
          printf '{"at":"%s","role":"%s","deployment":"%s","pod":"%s","container":"%s","usage_usec":%s,"throttled_usec":%s,"cpu_max":"%s","memory_current":%s,"inactive_file":%s,"memory_max":"%s","error":""}\n' \
            "$AT" "$role" "$dep" "$pod" "$ctr" "$usage" "$thr" "$cmax" "$cur" "$inact" "$mmax" >>"$out"
        else
          emit_error "$role" "$pod" "$ctr" "incomplete read: ${err:-usage_usec=$usage throttled_usec=$thr cpu.max=$cmax memory.current=$cur inactive_file=$inact memory.max=$mmax}" "$out" "$dep"
        fi
        usage="" thr="" cmax="" cur="" inact="" mmax="" err=""
        ;;
    esac
  done
}

# sample_role_once ROLE OUT [POD]: find the role's pod (POD, the one a Dispatch pod's loop names),
# stream its samples into OUT until the stream ends, then write the error line that says why. Pods
# change on every reset, so each stream starts with a fresh lookup by label. A Dispatch pod's lines
# name its Deployment, from its dispatch-loadtest/deployment label.
sample_role_once() {
  local role=$1 out=$2 pods pod dep="" errf kpid
  role_target "$role"
  [ -z "${3:-}" ] || T_POD=$3
  errf=$(mktemp "$RUN_DIR/tmp/sampler.XXXXXX")
  if ! pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=$T_ROLE" -o json 2>"$errf"); then
    emit_error "$role" "" "$T_CONTAINER" "pod lookup failed: $(tr '\n' ' ' <"$errf")" "$out"
  elif pod=$(running_pod "$pods" "$T_ROLE" "$T_POD") && [ -z "$pod" ]; then
    emit_error "$role" "" "$T_CONTAINER" "no running pod with labels $RUN_LABEL=$RUN,$ROLE_LABEL=$T_ROLE${T_POD:+ named $T_POD}" "$out"
  else
    [ "$T_ROLE" != dispatch ] ||
      dep=$(jq -r --arg p "$pod" --arg l "$DEPLOYMENT_LABEL" '[.items[] | select(.metadata.name == $p) | .metadata.labels[$l] // ""][0] // ""' <<<"$pods")
    parse_samples "$role" "$pod" "$T_CONTAINER" "$out" "$dep" < <(exec kubectl -n "$NS" exec "$pod" -c "$T_CONTAINER" -- sh -c "$SAMPLE_SCRIPT" 2>"$errf")
    kpid=$!
    kill "$kpid" 2>/dev/null || true
    wait "$kpid" 2>/dev/null || true
    emit_error "$role" "$pod" "$T_CONTAINER" "the kubectl exec stream ended or went silent for 30 s: $(tr '\n' ' ' <"$errf" | tail -c 400)" "$out" "$dep"
  fi
  rm -f -- "$errf"
}

# sample_role_loop ROLE OUT [PID START]: sample ROLE into OUT in a loop until TERM (removing any
# temp file sample_role_once holds) or, when PID and START are given, until step_gone says that
# shell is gone (an open stream still ends with its pod).
sample_role_loop() {
  local role=$1 out=$2 pid=${3:-} start=${4:-} errf=""
  trap '[ -z "${errf:-}" ] || rm -f -- "$errf"; exit 143' TERM
  while [ -z "$pid" ] || ! step_gone "$pid" "$start"; do
    # In an || context errexit is off inside, so no failed read ends the role's loop.
    sample_role_once "$role" "$out" || true
    [ -z "$pid" ] || ! step_gone "$pid" "$start" || break
    sleep 5
  done
}

# sample_dispatch_loop ROLE OUT: ROLE (dispatch, or its pprof sidecar) of every Dispatch pod of the
# run, each pod in a loop of its own (sample_pod_loop) from the first listing that names it
# running, so each replica of each Deployment is sampled, until TERM. A poll that finds no Dispatch
# pod running writes the error line any role's loop writes then.
sample_dispatch_loop() {
  local role=$1 out=$2 pods names pod
  local -A loops=()
  while :; do
    names=""
    if pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json 2>/dev/null); then
      names=$(jq -r '.items[] | select(.metadata.deletionTimestamp == null and .status.phase == "Running") | .metadata.name' <<<"$pods")
    fi
    if [ -z "$names" ]; then
      sample_role_once "$role" "$out" || true
    fi
    for pod in $names; do
      if [ -n "${loops[$pod]:-}" ] && kill -0 "${loops[$pod]}" 2>/dev/null; then continue; fi
      sample_pod_loop "$role" "$out" "$pod" &
      loops[$pod]=$!
    done
    sleep 5
  done
}

# sample_pod_loop ROLE OUT POD: ROLE of the Dispatch pod POD into OUT, stream after stream, until a
# listing no longer names POD running (a lookup that fails is tried again) or TERM.
sample_pod_loop() {
  local role=$1 out=$2 pod=$3 errf=""
  trap '[ -z "${errf:-}" ] || rm -f -- "$errf"; exit 143' TERM
  while [ -n "$(find_pod dispatch "$pod" 2>/dev/null || echo unread)" ]; do
    sample_role_once "$role" "$out" "$pod" || true
    sleep 5
  done
}

# The sampler: one role loop per sampled container (one per Dispatch pod for dispatch and pprof),
# each holding its own kubectl exec, and the hub's store watch, until sampler_wait says the run is
# over.
cmd__sampler() {
  parse "namespace run" "" "$@"
  use_run any-run
  printf '%s\n' "$$" >"$RUN_DIR/sampler.pid"
  # cloudsql has no Postgres pod (the clone is the database), so the sampler drops that role.
  local role roles=("${SAMPLE_ROLES[@]}")
  [ "$(state '.database // "incluster"')" != cloudsql ] || roles=("${roles[@]/postgres/}")
  for role in "${roles[@]}"; do
    case $role in
      "") ;;
      dispatch | pprof) sample_dispatch_loop "$role" "$RUN_DIR/cgroup.jsonl" & ;;
      *) sample_role_loop "$role" "$RUN_DIR/cgroup.jsonl" & ;;
    esac
  done
  hub_store_watch "$RUN_DIR/$HUB_STORE_READINGS" "$RUN_DIR/$HUB_STREAM_READINGS" &
  sampler_wait
}

# sampler_wait: hold the role loops while a heartbeat of the run lives, then stop every one of them
# and exit. Without it, a run whose commands and heartbeat are gone (killed, or a down from another
# pod) keeps eight kubectl execs open for ever and appends an error line of each to cgroup.jsonl
# every 5 s. The sampler is a session of its own (start_daemon), so one TERM of its process group
# ends every role loop with its kubectl exec; the pidfile goes first, so the run's next command
# starts a sampler again (ensure_daemons), and TERM is ignored here (the loops were started before
# that, so they still take it) so this process reaches its own exit.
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

# ---- the copy -------------------------------------------------------------------------------------

# psql_at DB SQL: one value per line, through psql in the Postgres pod, for SQL that only reads
# (kube_read retries it once on a transient API server error). psql_write DB SQL: the same for
# SQL that writes, through postgres_exec and never retried.
psql_at() {
  kube_read exec postgres-0 -c postgres -- psql -X -U dispatch -d "$1" -v ON_ERROR_STOP=1 -At -c "$2"
}
psql_write() {
  postgres_exec psql -X -U dispatch -d "$1" -v ON_ERROR_STOP=1 -At -c "$2"
}

# copy_exec POD CONTAINER WHAT [-t SECONDS] [-i] ARGS: ARGS in POD's CONTAINER, for a call that
# writes, kills or removes something there. The two options come in either order and end at the
# first argument that is neither: with -t the call is bounded at SECONDS (kube_for) instead of
# kube's 300 s, which a long stream, a pg_restore or the replay's bundle would be cut at; with
# -i, ARGS read this command's standard input. POD carries the same name in every run, so the
# lock is read first (copy_is_ours WHAT): once it names another run, or no read of it answered,
# nothing runs, and the status is 1 with that note, which the caller's own die or note follows.
# A read of either pod goes through psql_at or kube_read exec instead, unguarded and retried.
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

# postgres_exec [-t SECONDS] [-i] ARGS: ARGS in the Postgres pod's postgres container, for a
# call that writes or removes something there (psql_write's SQL, the replay dump streamed in,
# restored and removed), guarded by the lock (copy_exec).
postgres_exec() { copy_exec postgres-0 postgres "the Postgres pod postgres-0" "$@"; }

db_exists() { [ "$(psql_at postgres "select count(*) from pg_database where datname = '$1'")" = 1 ]; }

# pg_has_table DB TABLE: DB holds public.TABLE.
pg_has_table() { [ "$(psql_at "$1" "select to_regclass('public.$2') is not null")" = t ]; }

# pg_stats FILE: Postgres's write-out counters as one JSON object (the time read, pg_stat_bgwriter,
# and pg_stat_checkpointer where it exists: Postgres 17 and later), so a disk-bound step shows. A
# failed read is said and leaves no file; the step goes on.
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

# ---- the Postgres data volume -----------------------------------------------------------------

# pg_disk: the Postgres data volume's size, used and free bytes, as one line "SIZE USED FREE",
# from df in the Postgres pod (a read, so kube_read retries a transient API server error). When
# the read or its parse fails it prints why, in one line, and returns 1, so the caller records a
# reading with that error and no number.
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

# pg_disk_sample FILE: one reading of the volume, into the step's readings FILE (one JSON object
# per line) and into PG_DISK_SIZE, PG_DISK_USED and PG_DISK_FREE. A read that failed is a sample
# with error and no number (never 0), leaves the three empty, is said, and returns 1.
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

# pg_disk_low: the last reading leaves less than PG_DISK_MIN_FREE_PCT of the volume free. A
# reading that failed holds no number, and is never low: a read that did not happen measures
# nothing.
pg_disk_low() {
  [ -n "$PG_DISK_SIZE" ] && ((PG_DISK_SIZE > 0)) || return 1
  ((PG_DISK_FREE * 100 < PG_DISK_SIZE * PG_DISK_MIN_FREE_PCT))
}

# pg_disk_gib BYTES: BYTES in GiB with one decimal, for a message.
pg_disk_gib() { awk -v b="$1" 'BEGIN { printf "%.1f GiB", b / 1073741824 }'; }

# pg_disk_detail: the last reading as one phrase, for the step failure it is the detail of: the
# volume and its size, what is used and what is free, the threshold, and the flag that gives a
# bigger volume.
pg_disk_detail() {
  printf '%s is %s, %s used, %s free (%s%% of it), under the %s%% (%s) a step needs; up --pg-volume SIZE gives a bigger volume (default %s, at most %sGi)' \
    "$PG_DATA_MOUNT" "$(pg_disk_gib "$PG_DISK_SIZE")" "$(pg_disk_gib "$PG_DISK_USED")" "$(pg_disk_gib "$PG_DISK_FREE")" \
    "$((PG_DISK_FREE * 100 / PG_DISK_SIZE))" "$PG_DISK_MIN_FREE_PCT" "$(pg_disk_gib $((PG_DISK_SIZE * PG_DISK_MIN_FREE_PCT / 100)))" \
    "$PG_VOLUME_DEFAULT" "$PG_VOLUME_MAX_GI"
}

# pg_disk_write DIR FILE: DIR/pg-disk.json from the step's readings FILE: the volume's size, the
# used bytes before and after the load and the highest of them, the least free, every reading with
# its time, and the threshold the step held to. A reading that failed is a sample with error and
# no number, and counts for none of the figures, which are null (never 0) when no reading gave a
# number. FILE is removed once the file is written.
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

# pg_disk_watch NAME DIR JOB FILE PID START: a reading of the volume into FILE every
# PG_DISK_POLL_SECONDS while the step's loadgen run JOB runs in the runner. The first reading
# under the threshold stops JOB and the step's browser typing, records the step failed (kind
# pg_disk) with the reading, and ends the watch: Postgres never reaches a full volume with load
# still arriving, and the step's after-work runs as it does for any step. run_in_runner starts it
# in the background, and pg_disk_watch_stop ends it on every path out of the step.
#
# PID and START are the step shell's pid and its start time (proc_start): each poll ends the
# watch, recording nothing and stopping nothing, once step_gone says that shell is gone, which
# step_gone explains; and the lock, which costs an exec, is read only once the watcher is
# committed, never once a poll before that.
#
# The first reading under the threshold commits the watcher: from that poll on it reads the
# volume no more (the reading it records is the one that committed it) and, step_gone asked
# first, stops the job through runner_stop, which reads the lock once at that poll, no more and
# no less, and answers in four terms:
#
#   0  kubectl sent the job its SIGTERM. The watcher records the step failed (once, however
#      many polls the stop took), stops the step's browser typing and ends the watch.
#   1  the lock names another run, so the job that name reaches is that run's: the watch ends
#      there, recording nothing and stopping no job, as every other guarded path does.
#   2  no read of the lock answered: this poll records nothing and stops no job, and the next
#      one reads again, since the volume is still filling and the job is still this run's to
#      stop once a read answers.
#   3  the lock named this run and kubectl itself failed. The step failed on the volume all the
#      same, so the watcher records that once, says the TERM did not leave this pod, and tries
#      the stop again at its next poll, with that poll's own single read of the lock.
#
# One TERM trap holds for the whole function: it sets stopped and ends the nap the watcher is in,
# and the watcher leaves at the next check -- the top of every poll, right after the nap starts and
# again after it ends, and right before it acts, after the volume read. So a TERM from
# pg_disk_watch_stop never cuts an act in half (the failure recorded, the job stopped, the typing
# stopped); a TERM that lands between an act that failed and the next nap leaves the watcher without
# acting again; a TERM during the volume read leaves it without acting at all; and the step leaves
# no sleep of its own behind.
pg_disk_watch() {
  local name=$1 dir=$2 job=$3 file=$4 pid=$5 start=$6 nap="" guard stopped=0 committed=0 recorded=0
  trap 'stopped=1; [ -z "$nap" ] || kill -- "$nap" 2>/dev/null' TERM
  while :; do
    ((stopped == 0)) || return 0
    sleep "$PG_DISK_POLL_SECONDS" &
    nap=$!
    # A TERM between the fork and that assignment found no nap to end, so it is ended here.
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
    # The volume read is a foreground exec, so a TERM that came during it runs its trap only once
    # the read is over: the step it watched has ended, so no failure is recorded and no job is
    # stopped (the reading itself stays in the step's .pg-disk.jsonl, as every reading does).
    ((stopped == 0)) || return 0
    guard=0
    runner_stop "$job" || guard=$?
    # The lock named this run, so the step failed on the volume whether or not kubectl took the
    # TERM: that is recorded once, however many polls the stop takes.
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

# pg_disk_watch_stop: the step's disk watcher ended and reaped, with the nap it is in; nothing
# when none runs, so every path out of a step may call it. A watcher that is acting takes the
# TERM as a flag and leaves at the end of that act. This checks after short naps first, then
# after whole-second naps, up to PG_DISK_STOP_SECONDS -- longer than the longest act. At the
# bound it kills the watcher and the children of its act so no path out of a step hangs. The
# line it writes names the step, since a watcher killed there left its work in the copy half done.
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

# ---- the hub's store watch ------------------------------------------------------------------------

# The hub's max_file_store is above each pod's claim, which holds one run's writes (nats-values.yaml
# gives both sizes), so a pod's disk can fill before any stream's limit refuses a write, and a
# JetStream server whose disk is full takes no write on any stream it holds. So the sampler reads
# each hub pod's data volume every HUB_STORE_POLL_SECONDS from up until the run ends, through the
# pre-window phase and the window, into the run's HUB_STORE_READINGS, and the first reading past
# HUB_STORE_STOP_PCT of a volume stops the run, naming the pod, its use and its claim
# (hub_store_stop). Each replay-mix step's hub-store.json gives each claim's size and peak
# (hub_store_json), which the judge's report gives.

# hub_store_read POD: POD's data volume as one line "SIZE USED" in bytes, from df -Pk of
# HUB_DATA_MOUNT in its nats container (a read): the nats image's df is busybox's, which has no
# --output. When the read or its parse fails it prints why, in one line, and returns 1.
hub_store_read() {
  local out rc=0 kib size used
  out=$(kube_read exec "$P$1" -c nats -- df -Pk "$HUB_DATA_MOUNT" 2>&1) || rc=$?
  if ((rc != 0)); then
    printf 'df of %s in %s failed (exit %s): %s\n' "$HUB_DATA_MOUNT" "$1" "$rc" "$(tr '\n' ' ' <<<"$out")"
    return 1
  fi
  if kib=$(awk 'NR > 1 && $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ { print $2, $3; found = 1; exit } END { exit !found }' <<<"$out"); then
    read -r size used <<<"$kib"
    printf '%s %s\n' "$((size * 1024))" "$((used * 1024))"
    return 0
  fi
  printf 'df of %s in %s gave no size and used blocks: %s\n' "$HUB_DATA_MOUNT" "$1" "$(tr '\n' ' ' <<<"$out")"
  return 1
}

# hub_store_poll FILE: one reading of each hub pod's data volume into FILE, one JSON object a line,
# {at, pod, size_bytes, used_bytes}, or {at, pod, error} with no number for a read that failed; a
# reading past HUB_STORE_STOP_PCT of its volume stops the run (hub_store_stop).
hub_store_poll() {
  local file=$1 pod out size used
  for pod in "${HUB_PODS[@]}"; do
    if ! out=$(hub_store_read "$pod"); then
      jq -nc --arg at "$(utc_now)" --arg pod "$pod" --arg why "$out" '{at: $at, pod: $pod, error: $why}' >>"$file"
      continue
    fi
    read -r size used <<<"$out"
    jq -nc --arg at "$(utc_now)" --arg pod "$pod" --argjson size "$size" --argjson used "$used" \
      '{at: $at, pod: $pod, size_bytes: $size, used_bytes: $used}' >>"$file"
    ((size == 0 || used * 100 <= size * HUB_STORE_STOP_PCT)) || hub_store_stop "$pod" "$size" "$used"
  done
}

# hub_store_watch FILE [STREAMS]: hub_store_poll into FILE every HUB_STORE_POLL_SECONDS, a loop of the
# sampler, which ends it with the run; with STREAMS, at the first poll and every
# HUB_STREAM_EVERY_POLLS polls after it, hub_stream_poll into STREAMS too. A poll that fails ends no
# watch.
hub_store_watch() {
  local polls=0
  while :; do
    hub_store_poll "$1" || true
    [ -z "${2:-}" ] || ((polls % HUB_STREAM_EVERY_POLLS)) || hub_stream_poll "$2" || true
    polls=$((polls + 1))
    sleep "$HUB_STORE_POLL_SECONDS"
  done
}

# hub_stream_poll FILE: each JetStream stream's stored bytes (nats stream info's state.bytes, which
# hold no message its retention dropped: an acknowledged one of a work queue, a KV bucket's
# revisions past its history) and its limit (config.max_bytes, -1 for none, and config.discard, old
# or new), read in one exec of the run's nats-box, into FILE, one JSON object a line, {at, stream,
# replicas, bytes, max_bytes, discard}. A read that fails writes nothing and returns 1.
hub_stream_poll() {
  local pod out at
  pod=$(find_pod nats-box) && [ -n "$pod" ] || return 1
  at=$(utc_now)
  # shellcheck disable=SC2016 # $1 and $s are the nats-box's sh's
  out=$(kube_read exec "$pod" -c nats-box -- sh -c 'for s in $(nats --server "$1" stream ls --names); do nats --server "$1" stream info "$s" --json; done' \
    sh "nats://${P}nats.$NS.svc:4222") || return 1
  # shellcheck disable=SC2016 # $at is jq's variable
  jq -c --arg at "$at" '{at: $at, stream: .config.name, replicas: .config.num_replicas, bytes: .state.bytes, max_bytes: .config.max_bytes,
    discard: .config.discard}' <<<"$out" >>"$1"
}

# hub_max_file_store: the hub's JetStream max_file_store in bytes, as its first pod's monitoring
# endpoint gives it (/varz jetstream.config.max_storage), read in its nats container; null where the
# read fails.
hub_max_file_store() {
  kube_read exec "$P${HUB_PODS[0]}" -c nats -- wget -qO- "http://127.0.0.1:$HUB_MONITOR_PORT/varz" 2>/dev/null |
    jq -e '.jetstream.config.max_storage | numbers' 2>/dev/null || echo null
}

# hub_store_stop POD SIZE USED: the run stopped once, naming POD, its use and its claim: the stop's
# sentence into the run's HUB_STORE_STOP, which each command it stops says on its way out
# (exit_on_signal); a TERM to each live command of the run, as run_command_alive tells them; and a
# TERM to each runner job that has recorded no exit status, each through runner_stop's read of the
# lock, so no load the run started goes on writing into the hub. While HUB_STORE_CUT_STEP names
# shape's step past 60 minutes, the watch cuts that step instead: its sentence into HUB_STORE_CUT,
# which the step reads as its end (shape_past_60_watch), and nothing is stopped, since that step's
# --prewarm-past-60-size sized the claims and no step runs after a cut. A later reading past the
# line does nothing more. A stop's sentence it cannot write is said in its own log, and the run
# still stops.
hub_store_stop() {
  local pod=$1 size=$2 used=$3 why f pid jobs job guard held
  [ ! -e "$RUN_DIR/$HUB_STORE_STOP" ] && [ ! -e "$RUN_DIR/$HUB_STORE_CUT" ] && [ -z "$HUB_STORE_STOPPED" ] || return 0
  held="$pod's claim holds $(pg_disk_gib "$used") of its $(pg_disk_gib "$size") ($(awk -v u="$used" -v s="$size" 'BEGIN { printf "%.1f", u * 100 / s }')%), past the $HUB_STORE_STOP_PCT% stop line"
  if [ -s "$RUN_DIR/$HUB_STORE_CUT_STEP" ]; then
    printf "the hub's store watch cut the step %s of run %s: %s\n" "$(<"$RUN_DIR/$HUB_STORE_CUT_STEP")" "$RUN" "$held" >"$RUN_DIR/$HUB_STORE_CUT"
    note "$(<"$RUN_DIR/$HUB_STORE_CUT")"
    return 0
  fi
  HUB_STORE_STOPPED=1
  why="the hub's store watch stopped run $RUN: $held"
  if printf '%s\n' "$why" 2>/dev/null >"$RUN_DIR/$HUB_STORE_STOP"; then
    note "$why"
  else
    note "$why; writing that to $RUN_DIR/$HUB_STORE_STOP failed, so the commands it stops exit without saying why"
  fi
  for f in "$RUN_DIR"/commands/*; do
    [ -f "$f" ] || continue
    pid=${f##*/}
    [[ $pid =~ ^[0-9]+$ ]] && [ -n "$(<"$f")" ] && [ "$(proc_start "$pid")" = "$(<"$f")" ] || continue
    kill -TERM "$pid" 2>/dev/null || true
  done
  RUNNER_POD=$(state '.runner_pod // ""')
  [ -n "$RUNNER_POD" ] || return 0
  # shellcheck disable=SC2016 # expanded by the runner's sh
  if ! jobs=$(kube_read exec "$RUNNER_POD" -c runner -- sh -c 'for p in /work/logs/*.pid; do [ -e "$p" ] || continue; j=${p##*/}; j=${j%.pid}; [ -e "/work/logs/$j.rc" ] || echo "$j"; done'); then
    note "the store watch could not list the runner's jobs, so it stopped none of them"
    return 0
  fi
  for job in $jobs; do
    guard=0
    runner_stop "$job" TERM || guard=$?
    ((guard == 0)) || note "the store watch could not send the runner job $job its SIGTERM (runner_stop answered $guard)"
  done
}

# hub_store_stop_say: the store watch's stop of this run, said by a command it stopped; nothing
# where it stopped none.
hub_store_stop_say() {
  [ -n "${RUN_DIR:-}" ] && [ -f "$RUN_DIR/$HUB_STORE_STOP" ] || return 0
  note "${CMD:-cluster.sh}: $(<"$RUN_DIR/$HUB_STORE_STOP")"
}

# hub_store_json [FROM TO]: hub-store.json from the run's readings, from up to now: the stop line and the
# poll; the claims' sizing, the run's inputs (hub_claim_inputs), the bytes they write into each
# replica and the claim each pod has (state.json hub_claim_gi); and each hub pod's claim (its
# volume's size at its last reading), its peak use and when, its readings that gave a number, and
# its failed reads with the last one's words; a pod no read reached has a null size and peak; and
# each stream's growth over its reads (HUB_STREAM_READINGS) from the epoch second FROM to TO, a
# step's window (every read without them): its replicas, its first and last reads' times and bytes
# and the bytes an hour between them (null with one read or none), which each replica of it
# stores, with its limit as its last read gives it (max_bytes, -1 for none, and discard, old or
# new); stream_growth_bytes_per_hour_per_replica, the sum of each stream's growth times its
# replicas over the hub's pods: one pod's growth an hour; and the hub's max_file_store
# (hub_max_file_store), the most every stream together may hold.
hub_store_json() {
  local readings=$RUN_DIR/$HUB_STORE_READINGS streams=$RUN_DIR/$HUB_STREAM_READINGS claim mfs
  [ -f "$readings" ] || readings=/dev/null
  [ -f "$streams" ] || streams=/dev/null
  claim=$(state ".hub_claim_gi // $HUB_CLAIM_DEFAULT_GI") || return 1
  hub_claim_inputs
  hub_claim_size
  mfs=$(hub_max_file_store)
  # shellcheck disable=SC2016 # $all, $r, $ok, $peak, $failed, $p, $pct, $poll, $sizing, $s, $f, $l, $dt, $g, $n, $mfs, $from, $to and $t are jq's variables
  jq -s --argjson pct "$HUB_STORE_STOP_PCT" --argjson poll "$HUB_STORE_POLL_SECONDS" --slurpfile s "$streams" --argjson n "${#HUB_PODS[@]}" --argjson mfs "$mfs" \
    --argjson from "${1:-0}" --argjson to "${2:-253402300799}" \
    --argjson sizing "{\"write_bytes_per_second\": $HUB_WRITE_BYTES_PER_SECOND, \"rate_multiple\": $HUB_R, \"background_multiple\": $HUB_M,
      \"phase_seconds\": $HUB_T, \"warmup_seconds\": $HUB_WU, \"window_seconds\": $HUB_W, \"need_bytes\": $HUB_NEED_BYTES,
      \"claim_bytes\": $((claim * 1073741824))}" '. as $all | {stop_pct: $pct, poll_seconds: $poll, sizing: $sizing,
    pods: [$ARGS.positional[] as $p | [$all[] | select(.pod == $p)] as $r | [$r[] | select(has("error") | not)] as $ok
      | ($ok | max_by(.used_bytes)) as $peak | [$r[] | select(has("error")) | .error] as $failed
      | {pod: $p, size_bytes: ($ok | last | .size_bytes), peak_used_bytes: $peak.used_bytes, peak_at: $peak.at,
        readings: ($ok | length), errors: ($failed | length), last_error: ($failed | last)}]}
    + ([$s[] | select((.at | fromdateiso8601) as $t | $t >= $from and $t <= $to)] | group_by(.stream) | map(sort_by(.at) | first as $f | last as $l
        | (($l.at | fromdateiso8601) - ($f.at | fromdateiso8601)) as $dt
        | {stream: $l.stream, replicas: $l.replicas, first_at: $f.at, last_at: $l.at, first_bytes: $f.bytes, last_bytes: $l.bytes,
           growth_bytes_per_hour: (if $dt > 0 then (($l.bytes - $f.bytes) * 3600 / $dt | round) else null end), max_bytes: $l.max_bytes, discard: $l.discard}) as $g
      | {streams: $g, stream_growth_bytes_per_hour_per_replica:
          (if ($g | length) == 0 or any($g[]; .growth_bytes_per_hour == null) then null
           else ([$g[] | .growth_bytes_per_hour * .replicas] | add) / $n | round end), max_file_store: $mfs})' --args "${HUB_PODS[@]}" <"$readings"
}

# hub_claim_inputs: the run's inputs to its hub claims, from its flags: HUB_R its --rate-multiple,
# HUB_M its --background-multiple (0 with no pre-window phase), HUB_T its --phase-duration in
# seconds (0 with no pre-window phase), HUB_W its window's --duration in seconds and HUB_WU its
# --warmup in seconds (HUB_WARMUP_SECONDS by default).
hub_claim_inputs() {
  HUB_R=${OPT[rate-multiple]:-1} HUB_M=${OPT[background-multiple]:-0} HUB_T=0 HUB_W=0
  HUB_WU=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  [ -z "${OPT[background-multiple]:-}" ] || HUB_T=$(duration_seconds "${OPT[phase-duration]}")
  [ -z "${OPT[duration]:-}" ] || HUB_W=$(duration_seconds "${OPT[duration]}")
}

# hub_claim_size: what the run's inputs (hub_claim_inputs) write into each hub pod's replica,
# HUB_WRITE_BYTES_PER_SECOND × (HUB_R × (HUB_WU + HUB_W) + HUB_M × HUB_T) bytes, into
# HUB_NEED_BYTES, and the claim that holds them under the store watch's stop line, in whole GiB and
# never below HUB_CLAIM_FLOOR_GI, into HUB_NEED_GI; HUB_NEED_WORDS says both with their inputs.
hub_claim_size() {
  read -r HUB_NEED_BYTES HUB_NEED_GI < <(awk -v b="$HUB_WRITE_BYTES_PER_SECOND" -v r="$HUB_R" -v m="$HUB_M" -v t="$HUB_T" -v w="$HUB_W" \
    -v warm="$HUB_WU" -v pct="$HUB_STORE_STOP_PCT" -v floor="$HUB_CLAIM_FLOOR_GI" \
    'BEGIN { n = b * (r * (warm + w) + m * t); g = n * 100 / pct / 1073741824; c = int(g); if (c < g) c++; if (c < floor) c = floor; printf "%.0f %d\n", n, c }')
  HUB_NEED_WORDS="its window of $HUB_WU + $HUB_W s at --rate-multiple $HUB_R and its pre-window phase of $HUB_T s at --background-multiple $HUB_M write $HUB_WRITE_BYTES_PER_SECOND B/s × ($HUB_R × ($HUB_WU + $HUB_W) + $HUB_M × $HUB_T) = $HUB_NEED_BYTES B ($(pg_disk_gib "$HUB_NEED_BYTES")) into each hub pod, which under the store watch's $HUB_STORE_STOP_PCT% stop line need a claim of ${HUB_NEED_GI}Gi"
}

# hub_claims_wait PG_GI: within HUB_CLAIM_WAIT_SECONDS of up's applies, the StatefulSet has made the
# claim of each hub pod (nats-js-<pod>, carrying the run's label), or up dies naming the missing
# ones, their size and the run's sum of claims beside the Postgres claim of PG_GI (0 for none).
hub_claims_wait() {
  local pg_gi=$1 deadline=$(($(now) + HUB_CLAIM_WAIT_SECONDS)) have pod missing
  while :; do
    have=$(kube_read get pvc -l "$RUN_LABEL=$RUN" -o name) || have=""
    missing=""
    for pod in "${HUB_PODS[@]}"; do
      grep -qxF "persistentvolumeclaim/nats-js-$P$pod" <<<"$have" || missing+="${missing:+, }nats-js-$P$pod"
    done
    [ -n "$missing" ] || return 0
    (($(now) < deadline)) || break
    sleep "$HUB_CLAIM_POLL_SECONDS"
  done
  local hub_gi=$((${#HUB_PODS[@]} * HUB_CLAIM_GI)) pg_words=""
  ((pg_gi == 0)) || pg_words="the Postgres claim of ${pg_gi}Gi and "
  die "up: the hub's claims $missing (${HUB_CLAIM_GI}Gi each) did not exist within $HUB_CLAIM_WAIT_SECONDS s of its apply; the run's claims sum to $((pg_gi + hub_gi))Gi (${pg_words}the hub's ${#HUB_PODS[@]} × ${HUB_CLAIM_GI}Gi), and a namespace quota below them (requests.storage, which the runner cannot read) is the usual cause${HUB_CLAIM_WHY}"
}

# nats_box ARGS: the nats CLI in the run's nats-box pod: NATS_BOX_POD when reset_copy has looked it
# up, else the one running now.
nats_box() {
  local pod=${NATS_BOX_POD:-}
  if [ -z "$pod" ]; then
    pod=$(find_pod nats-box) || die "kubectl could not list the nats-box pod"
    [ -n "$pod" ] || die "no running nats-box pod in $NS"
  fi
  # The server named explicitly, so no nats-box context decides which NATS this purges. A listing
  # or an info only reads, so kube_read retries it; a removal is never retried.
  case "${1:-} ${2:-}" in
    "stream info" | "stream ls" | "kv ls") kube_read exec "$pod" -c nats-box -- nats --server "nats://${P}nats.$NS.svc:4222" "$@" ;;
    *) kube exec "$pod" -c nats-box -- nats --server "nats://${P}nats.$NS.svc:4222" "$@" ;;
  esac
}

# scale_to DEPLOYMENT N [SECONDS [POD_SELECTOR]]: scale it; with 0, wait until none of its pods is
# left (those matching POD_SELECTOR, default $ROLE_LABEL=DEPLOYMENT; a --fleet build's pods carry
# $ROLE_LABEL=dispatch and $BUILD_LABEL=DEPLOYMENT, not $ROLE_LABEL=DEPLOYMENT, so its caller passes
# the build selector), else until its rollout is done (at most SECONDS, default 900). Deployment
# names repeat across runs, so a copy the lock no longer gives this run, or that the guard could not
# read the lock for (copy_is_ours), is not scaled at all: no command may start or stop another run's
# Dispatch or listener under it.
scale_to() {
  local d=$1 n=$2 seconds=${3:-900} selector=${4:-} deadline pods
  [ -n "$selector" ] || selector=$ROLE_LABEL=$d
  copy_is_ours "deployment $d" ||
    die "refusing to scale deployment $d to $n in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  kube scale deployment "$d" --replicas "$n" >/dev/null || die "kubectl could not scale deployment $d to $n"
  if ((n == 0)); then
    deadline=$((EPOCHSECONDS + 180))
    while :; do
      pods=$(kube get pods -l "$RUN_LABEL=$RUN,$selector" -o name "$LIVE_PODS") || pods="(kubectl get failed)"
      [ -n "$pods" ] || break
      ((EPOCHSECONDS < deadline)) || die "deployment $d still has pods 180 s after it was scaled to 0: $pods"
      sleep 2
    done
  else
    kube_for $((seconds + 60)) rollout status "deployment/$d" --timeout="${seconds}s" >/dev/null ||
      die "deployment $d was not ready within $seconds s (kubectl -n $NS describe deployment $d says why)"
  fi
}

# wait_dispatch_healthy [SECONDS]: until the copy's Dispatch reports /healthz ok and nats (at most
# SECONDS, default 180); its answer goes into HEALTHZ. (The ranking Dispatch of cluster.sh copy is
# instead waited for by scale_to's rollout status on its readinessProbe, READY_PATH: /readyz for a
# build with the migrate step, else /healthz.)
wait_dispatch_healthy() {
  local seconds=${1:-180} pod body=""
  local deadline=$((EPOCHSECONDS + seconds))
  while :; do
    pod=$(find_pod dispatch || true)
    if [ -n "$pod" ] && body=$(kube exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/healthz 2>/dev/null) &&
      jq -e '.ok and .nats' <<<"$body" >/dev/null 2>&1; then
      HEALTHZ=$body
      return 0
    fi
    ((EPOCHSECONDS < deadline)) || die "Dispatch /healthz did not report ok and nats within $seconds s (last answer: ${body:-none}); kubectl -n $NS logs deployment/${P}dispatch -c envoy-dispatch says why"
    sleep 3
  done
}

# wait_notification_stream: a listener's rollout can complete while it is still starting.
# Dispatch needs the stream itself, so wait for JetStream to answer before scaling Dispatch up.
wait_notification_stream() {
  local deadline=$((EPOCHSECONDS + 180)) given=${NATS_BOX_POD:-} NATS_BOX_POD
  while :; do
    # A caller's pod (a step's reset looks it up once) is read as it is. Otherwise the pod is found
    # on each poll, outside the read's redirect, so a failed lookup dies naming why; only the
    # read's own refusal, while the listener has not made the stream yet, is waited out.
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

# check_stream_replicas: ENVOY_NOTIFICATIONS must run on 3 replicas, else no step starts.
check_stream_replicas() {
  local info n
  info=$(nats_box stream info ENVOY_NOTIFICATIONS --json) || die "nats stream info ENVOY_NOTIFICATIONS failed through nats-box"
  n=$(jq -r '.config.num_replicas // "none"' <<<"$info")
  [ "$n" = 3 ] || die "stream ENVOY_NOTIFICATIONS has config.num_replicas $n, not 3, so the step refuses to start (the listener starts first, with ENVOY_NATS_REPLICAS=3, to create it on three)"
}

# each_kv_bucket CMD...: CMD BUCKET for each KV bucket, in nats kv ls's order; a name that is not a
# bucket name stops it there.
each_kv_bucket() {
  local names b
  names=$(nats_box kv ls --names) || die "nats kv ls failed through nats-box"
  while read -r b; do
    [ -n "$b" ] || continue
    [[ $b =~ ^[A-Za-z0-9_-]+$ ]] || die "nats kv ls named '$b', which is not a bucket name"
    "$@" "$b"
  done <<<"$names"
}

# kv_replicas: each KV bucket's replicas, as a JSON object, for the reset's record.
kv_replicas() {
  local obj='{}'
  each_kv_bucket kv_replicas_add
  printf '%s\n' "$obj"
}

# kv_replicas_add BUCKET: BUCKET's replicas into kv_replicas' obj.
kv_replicas_add() {
  local n
  n=$(nats_box stream info "KV_$1" --json | jq -r '.config.num_replicas // "none"') || n=error
  obj=$(jq -c --arg b "$1" --arg n "$n" '. + {($b): ($n | tonumber? // .)}' <<<"$obj")
}

# nats_purge: ENVOY_NOTIFICATIONS, every KV bucket and the fixture's marker stream
# (internal/bus/bustest's ENVOY_TEST_FIXTURE) removed, so the reset's nats_provision makes the
# buckets again: fixturebuckets leaves a server that holds the marker as it is.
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

# nats_provision: the buckets a listener copies, made on the copy's NATS on three replicas, since
# no listener creates one: before up's first start of the listener, and before each
# reset's, after nats_purge deleted them. fixturebuckets provisions only a server on this
# machine's loopback, so it reaches NATS through a kubectl port-forward of the nats Service on a
# local port the kernel chose, which ends with it. The buckets are the copy's, so the lock is read
# first, as for every write into the copy.
nats_provision() {
  local log=$RUN_DIR/logs/nats-provision.log pf port="" deadline rc=0
  copy_is_ours "the copy's NATS" ||
    die "refusing to create the KV buckets of the copy's NATS in $NS: the lock does not give this run that NATS (above)"
  [ -x "$FIXTUREBUCKETS" ] || die "no fixturebuckets at $FIXTUREBUCKETS; cluster.sh up builds it"
  # The log is made here, before the port-forward starts: the background shell opens it only when
  # it runs, and the read of the port below, under errexit, stops this script on a missing file.
  : >"$log"
  timeout 300 kubectl -n "$NS" port-forward "svc/${P}nats" :4222 >"$log" 2>&1 &
  pf=$!
  deadline=$((EPOCHSECONDS + 60))
  while :; do
    port=$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9][0-9]*\) -> 4222$/\1/p' "$log")
    port=${port%%$'\n'*}
    [ -z "$port" ] || break
    if ! kill -0 "$pf" 2>/dev/null || ((EPOCHSECONDS >= deadline)); then
      kill "$pf" 2>/dev/null || true
      wait "$pf" 2>/dev/null || true
      die "kubectl port-forward of svc/${P}nats in $NS forwarded no local port within 60 s: $(tr '\n' ' ' <"$log")"
    fi
    sleep 0.5
  done
  "$FIXTUREBUCKETS" -url "nats://127.0.0.1:$port" -replicas 3 >>"$log" 2>&1 || rc=$?
  kill "$pf" 2>/dev/null || true
  wait "$pf" 2>/dev/null || true
  ((rc == 0)) || die "fixturebuckets could not create the KV buckets of the copy's NATS on 3 replicas: $(tail -n 3 "$log" | tr '\n' ' ')"
  note "the copy's NATS holds the buckets a listener copies, on 3 replicas (fixturebuckets through a port-forward of svc/nats)"
}

# start_copy: the buckets a listener copies (nats_provision), then the listener, so it creates
# ENVOY_NOTIFICATIONS on three replicas, then Dispatch (dispatch_start); then the replica check.
start_copy() {
  nats_provision
  scale_to "${P}listener" 1
  wait_notification_stream
  dispatch_start
  check_stream_replicas
}

# stop_copy: Dispatch and the listener scaled to 0, each until none of its pods is left.
stop_copy() {
  dispatch_stop
  scale_to "${P}listener" 0
}

# ---- Dispatch's Deployments, the migrate step and the roll ---------------------------------------

# dispatch_count: how many Dispatch Deployments the run's layout has (1 for all, 2 for split).
dispatch_count() { deployments_jq 'deployments | length'; }

# dispatch_replicas: each Dispatch Deployment's name and replicas, "NAME N" a line, the one that
# serves api first.
dispatch_replicas() { deployments_jq 'deployments[] | "\(.name) \(.replicas)"'; }

# dispatch_roll_order: the Deployments' indices in production's order of a release, each other
# role's first and the one that serves api last (dispatch_kube.go makes the entry that runs api wait
# for every other entry's Deployment).
dispatch_roll_order() { deployments_jq 'deployments | to_entries | sort_by(.value | serves_api) | .[].key'; }

# apply_dispatch_one I [current]: the run's Dispatch Deployment I rendered from dispatch.yaml with its
# own name, roles, size and pool sizes, and applied: at 0 replicas, or with current at the replicas
# the run gives it, which rolls a running Deployment in place to whatever its render changed (the
# build's image, the migrate step's setting and readiness, the embedder); then the run's
# --dispatch-env set on it (dispatch_env_set).
apply_dispatch_one() {
  local i=$1 values=() text replicas name
  # shellcheck disable=SC2016 # $i is jq's variable
  text=$(deployments_jq 'deployments[$i] | dispatch_values' --argjson i "$i") ||
    die "reading the values of the run's Dispatch Deployment $i from state.json failed"
  mapfile -t values <<<"$text"
  # shellcheck disable=SC2016 # $i is jq's variable
  name=$(deployments_jq 'deployments[$i].name' --argjson i "$i") || die "reading the name of the run's Dispatch Deployment $i from state.json failed"
  if [ "${2:-}" = current ]; then
    # shellcheck disable=SC2016 # $i is jq's variable
    replicas=$(deployments_jq 'deployments[$i].replicas' --argjson i "$i") ||
      die "reading the replicas of the run's Dispatch Deployment $i from state.json failed"
    values+=("DISPATCH_REPLICAS=$replicas")
  fi
  MANIFEST_OVERRIDES=("${values[@]}")
  apply_manifest dispatch.yaml
  MANIFEST_OVERRIDES=()
  dispatch_env_set "$name"
}

# dispatch_env_set DEPLOYMENT: state.json's dispatch_env (--dispatch-env), with the settings a shape
# run's prewarm step has set over it (PREWARM_SET), set on DEPLOYMENT, which its caller has just
# applied, at 0 replicas before it first serves or rolling. dispatch.yaml holds no such setting, so
# it is a set env, and a later server-side apply of the Deployment keeps it, owning none of it; on a
# Deployment that already holds the pairs it changes nothing, so it rolls nothing.
dispatch_env_set() {
  local pairs=() text
  # shellcheck disable=SC2016 # $o is jq's variable
  text=$(jq -r --argjson o "$(prewarm_settings_json "$PREWARM_SET")" '(.dispatch_env // {}) + $o | to_entries[] | "\(.key)=\(.value)"' "$STATE") ||
    die "reading dispatch_env from state.json failed"
  [ -n "$text" ] || return 0
  mapfile -t pairs <<<"$text"
  note "deployment $1: setting the run's --dispatch-env${PREWARM_SET:+ and the settings of the running prewarm step} before it serves (${pairs[*]})"
  kube set env "deployment/$1" "${pairs[@]}" >/dev/null || die "kubectl could not set the run's --dispatch-env on deployment $1"
}

# dispatch_env_split ARGS...: each --dispatch-env NAME=VALUE of ARGS into DISPATCH_ENV_JSON (NAME
# matching DISPATCH_ENV_NAME_RE and given once, VALUE on one line) and every other argument into
# REST_ARGS in its order, so parse reads the command's own flags and --dispatch-env may come again.
dispatch_env_split() {
  local pair key
  REST_ARGS=() DISPATCH_ENV_JSON='{}'
  while [ $# -gt 0 ]; do
    if [ "$1" != --dispatch-env ]; then
      REST_ARGS+=("$1")
      shift
      continue
    fi
    [ $# -ge 2 ] || die "$CMD: --dispatch-env needs a value: NAME=VALUE"
    pair=$2 key=${2%%=*}
    shift 2
    [[ $pair == *=* && $key =~ $DISPATCH_ENV_NAME_RE && $pair != *$'\n'* ]] ||
      die "$CMD: --dispatch-env '$pair' is not NAME=VALUE, NAME of upper-case letters, digits and '_' and not starting with a digit, VALUE on one line"
    # shellcheck disable=SC2016 # $k is jq's variable
    jq -e --arg k "$key" 'has($k) | not' <<<"$DISPATCH_ENV_JSON" >/dev/null || die "$CMD: --dispatch-env names $key twice; give each name once"
    # shellcheck disable=SC2016 # $k and $v are jq's variables
    DISPATCH_ENV_JSON=$(jq -c --arg k "$key" --arg v "${pair#*=}" '. + {($k): $v}' <<<"$DISPATCH_ENV_JSON") ||
      die "$CMD: recording --dispatch-env $key failed"
  done
}

# apply_dispatch: every Dispatch Deployment of the run applied at 0 replicas (apply_dispatch_one).
apply_dispatch() {
  local i n
  n=$(dispatch_count)
  for ((i = 0; i < n; i++)); do apply_dispatch_one "$i"; done
}

# dispatch_stop: each Dispatch Deployment scaled to 0, until none of its pods is left.
dispatch_stop() {
  local d
  for d in $(dispatch_replicas | cut -d' ' -f1); do scale_to "$d" 0 "" "$DEPLOYMENT_LABEL=$d"; done
}

# dispatch_start: the copy's Dispatch started on its database, each Deployment at its replicas. For a
# build whose image carries envoy-dispatch migrate (state.json migrate_step) the migrate step runs
# first (migrate_job_run) and the run stops with its error when it fails, so no server of the build
# starts on a database the step did not migrate; its servers are then waited for on /readyz. Any
# other build starts as before the step, waited for on /healthz. up --no-migrate-job (state.json
# migrate_job false) runs no step: the control under which a build with the step serves nothing on a
# database behind it.
dispatch_start() {
  local lines=() line text
  text=$(dispatch_replicas) || die "reading the run's Dispatch Deployments from state.json failed"
  mapfile -t lines <<<"$text"
  if state_is '.migrate_step // false'; then
    if state_is '.migrate_job != false'; then
      migrate_job_run "${P}dispatch" || die "$MIGRATE_ERROR"
    else
      note "migrate step: up --no-migrate-job, so no migrate Job runs and the build's servers start on the database as it is"
    fi
    for line in "${lines[@]}"; do dispatch_scale_ready "${line% *}" "${line#* }"; done
    [ "$MIGRATE_JOB" = null ] || migrate_order_note
  else
    for line in "${lines[@]}"; do scale_to "${line% *}" "${line#* }"; done
    wait_dispatch_healthy
  fi
}

# migrate_order_note: one line of the run's log giving the migrate Job's completion and each server
# pod's start (kubectl get job,pod -o json's completionTime and startTime), so the log shows the step
# ended before any server of the build started.
migrate_order_note() {
  local pods
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json 2>/dev/null |
    jq -r '[.items[] | select(.metadata.deletionTimestamp == null) | "\(.metadata.name) \(.status.startTime // "not started")"] | join(", ")') ||
    pods="unread (kubectl get pods failed)"
  note "migrate step: the Job $(jq -r .name <<<"$MIGRATE_JOB") completed at $(jq -r .completed_at <<<"$MIGRATE_JOB"); the build's server pods started at: ${pods:-none}"
}

# dispatch_scale_ready DEPLOYMENT N: DEPLOYMENT of a build with the migrate step scaled to N and
# waited for until its rollout is done, which its readiness on /readyz gates (READY_SECONDS). A pod
# not ready by then stops the run, naming /readyz's answer, whose missing list says what the build
# waits for. Guarded as scale_to is.
dispatch_scale_ready() {
  local d=$1 n=$2 body
  copy_is_ours "deployment $d" ||
    die "refusing to scale deployment $d to $n in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  kube scale deployment "$d" --replicas "$n" >/dev/null || die "kubectl could not scale deployment $d to $n"
  if ! kube_for $((READY_SECONDS + 60)) rollout status "deployment/$d" --timeout="${READY_SECONDS}s" >/dev/null; then
    body=$(readyz_of "$d")
    die "deployment $d: its pods were not ready on /readyz within $READY_SECONDS s; /readyz answers ${body:-nothing} (kubectl -n $NS describe deployment $d says more)"
  fi
  note "deployment $d: $n pod(s) ready on /readyz: $(readyz_of "$d")"
}

# readyz_of DEPLOYMENT: /readyz's answer from one pod of DEPLOYMENT on one line, empty when no pod
# answers.
readyz_of() {
  local pod
  pod=$(kube get pods -l "$RUN_LABEL=$RUN,$DEPLOYMENT_LABEL=$1" -o json 2>/dev/null |
    jq -r --arg l "$DEPLOYMENT_LABEL" --arg d "$1" '[.items[] | select(.metadata.deletionTimestamp == null and .metadata.labels[$l] == $d) | .metadata.name][0] // empty') || pod=""
  [ -n "$pod" ] || return 0
  kube_read exec "$pod" -c envoy-dispatch -- curl -sS --max-time 5 http://127.0.0.1:8766/readyz 2>/dev/null | tr -d '\n' || true
}

# JOB_END_JQ: a Job's end from its JSON: Complete or Failed, or nothing while it runs.
JOB_END_JQ='[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty'

# migrate_pod_message JOB: the last termination message a container of JOB's pods left, of its
# current attempt or the one before it, or nothing. The Job controller deletes an OnFailure pod
# once the Job reaches its backoff limit or deadline, so only a read while the Job runs sees it.
migrate_pod_message() {
  kube_read get pods -l "job-name=$1" -o json 2>/dev/null |
    jq -r '[.items[].status.containerStatuses[]? | .state.terminated.message, .lastState.terminated.message | select(. != null and . != "")] | last // empty' 2>/dev/null || true
}

# migrate_probe_start IMAGE: the probe of IMAGE (manifests/migrate-probe.yaml) created, after any
# earlier one is deleted; migrate_probe_result reads it. Its name repeats across runs, so the lock is
# read first. It renders before kubectl runs, so a render refusal stops the run as one, naming no
# kubectl failure.
migrate_probe_start() {
  local values=() text job
  copy_is_ours "the Job ${P}migrate-probe" ||
    die "refusing to create the Job ${P}migrate-probe in $NS: the lock does not give this run the copy (above)"
  kube delete job "${P}migrate-probe" --ignore-not-found --cascade=foreground --wait=true >/dev/null ||
    die "kubectl could not delete the earlier Job ${P}migrate-probe"
  text=$(manifest_values) || die "reading state.json's values for the probe of $1 failed"
  mapfile -t values <<<"$text"
  job=$(render_manifest "$MANIFESTS/migrate-probe.yaml" "ENVOY_IMAGE=$1" "${values[@]}") ||
    die "rendering manifests/migrate-probe.yaml for the probe of $1 failed (above), so no Job was created"
  kube create -f - <<<"$job" >/dev/null || die "kubectl could not create the Job ${P}migrate-probe of $1"
}

# migrate_probe_result IMAGE: whether IMAGE carries envoy-dispatch migrate, into MIGRATE_CARRIES, once
# the probe has ended: Complete with migrate's usage is true, and a refusal of migrate as an unknown
# subcommand is false. Any other end, or none within MIGRATE_PROBE_SECONDS, stops the run, naming
# what the probe printed. The probe is deleted.
migrate_probe_result() {
  local image=$1 deadline cond="" log
  deadline=$(($(now) + MIGRATE_PROBE_SECONDS))
  while :; do
    cond=$(kube_read get job "${P}migrate-probe" -o json 2>/dev/null | jq -r "$JOB_END_JQ" 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    (($(now) < deadline)) ||
      die "the probe of $image (Job ${P}migrate-probe) did not end within $MIGRATE_PROBE_SECONDS s; kubectl -n $NS describe job ${P}migrate-probe says why"
    sleep 3
  done
  log=$(kube_read logs "job/${P}migrate-probe" 2>&1 | tail -n 20) || true
  if [ "$cond" = Complete ] && [[ $log == *"Usage: envoy-dispatch migrate"* ]]; then
    MIGRATE_CARRIES=true
    note "the image $image carries envoy-dispatch migrate: its servers start only after its migrate step, and are waited for on /readyz"
  elif [[ $log == *'unknown subcommand "migrate"'* ]]; then
    MIGRATE_CARRIES=false
    note "the image $image carries no envoy-dispatch migrate: no migrate step runs for it, and its servers migrate at boot and are waited for on /healthz"
  else
    die "the probe of $image (Job ${P}migrate-probe) ended $cond with neither migrate's usage nor a refusal of migrate; its log: $(tr '\n' ' ' <<<"$log")"
  fi
  kube delete job "${P}migrate-probe" --ignore-not-found --cascade=foreground --wait=false >/dev/null ||
    note "deleting the Job ${P}migrate-probe failed; down deletes it with the run"
}

# migrate_job_run NAME [KEY=VALUE...]: the migrate step for the Dispatch Deployment NAME: the Job
# migrate-NAME (manifests/dispatch-migrate.yaml, production's migrate Job) rendered with the values
# that Deployment renders with, KEY=VALUE taken over them (the ranking copy's database, the image a
# roll brings), created after any earlier one is deleted, and waited for; its log goes to
# logs/migrate-NAME.log. Returns 0 once the Job is Complete, MIGRATE_JOB holding {name,
# completed_at}. Returns 1 once it is Failed or has not ended past its deadline, MIGRATE_ERROR naming
# the step's error: its pod's termination message, which is the tail of its log on an error
# (FallbackToLogsOnError), read after the wait or else the last one read during it, or else the
# tail of the log kubectl gave. Every caller runs it in a condition, where errexit is off, so each
# command here that can fail is checked: a failure of the harness itself dies, naming it, and only
# the step's own end returns 1.
migrate_job_run() {
  local name=$1 job=migrate-$1 log=$RUN_DIR/logs/migrate-$1.log image values=() text manifest kv deadline body="" cond="" why msg="" seen logs_read=true
  shift
  image=$(state .images.dispatch) || die "migrate step: reading the run's image from state.json failed"
  for kv in "$@"; do [[ $kv != ENVOY_IMAGE=* ]] || image=${kv#*=}; done
  MIGRATE_JOB=null MIGRATE_ERROR=""
  copy_is_ours "the Job $job" ||
    die "refusing to create the Job $job in $NS: the lock does not give this run the copy (above)"
  kube delete job "$job" --ignore-not-found --cascade=foreground --wait=true >/dev/null ||
    die "kubectl could not delete the earlier Job $job"
  text=$(manifest_values) || die "migrate step: reading state.json's values for the Job $job failed"
  mapfile -t values <<<"$text"
  manifest=$(render_manifest "$MANIFESTS/dispatch-migrate.yaml" "MIGRATE_NAME=$job" "MIGRATE_DEADLINE=$MIGRATE_DEADLINE_SECONDS" \
    "DISPATCH_NAME=$name" "$@" "${values[@]}") ||
    die "migrate step: rendering manifests/dispatch-migrate.yaml for the Job $job failed (above), so no Job was created"
  kube create -f - <<<"$manifest" >/dev/null || die "kubectl could not create the Job $job"
  note "migrate step: the Job $job runs envoy-dispatch migrate of $image; no server of it starts until it completes"
  deadline=$(($(now) + MIGRATE_DEADLINE_SECONDS + MIGRATE_WAIT_SLACK_SECONDS))
  while :; do
    cond=""
    if body=$(kube_read get job "$job" -o json 2>/dev/null); then
      cond=$(jq -r "$JOB_END_JQ" <<<"$body" 2>/dev/null) || cond=""
    fi
    [ -z "$cond" ] || break
    (($(now) < deadline)) || break
    seen=$(migrate_pod_message "$job")
    [ -z "$seen" ] || msg=$seen
    sleep 3
  done
  kube_read logs "job/$job" -c envoy-dispatch --tail=200 >"$log" 2>&1 || logs_read=false
  case $cond in
    Complete)
      MIGRATE_JOB=$(jq -c --arg n "$job" '{name: $n, completed_at: .status.completionTime}' <<<"$body") ||
        die "migrate step: the Job $job completed, and reading its completion time from kubectl's answer failed"
      note "migrate step: the Job $job completed at $(jq -r .completed_at <<<"$MIGRATE_JOB")"
      return 0
      ;;
    Failed) why=failed ;;
    *) why="did not end within $((MIGRATE_DEADLINE_SECONDS + MIGRATE_WAIT_SLACK_SECONDS)) s" ;;
  esac
  seen=$(migrate_pod_message "$job")
  [ -z "$seen" ] || msg=$seen
  if ! $logs_read; then
    printf 'kubectl gave no log of the Job (above). The last termination message read from its container, the tail of its log: %s\n' "${msg:-none was read}" >>"$log" ||
      note "migrate step: writing the Job's last termination message to $log failed"
  elif [ -z "$msg" ]; then
    msg=$(tail -n 20 "$log") || msg=""
  fi
  [ -n "$msg" ] || msg="no pod of the Job left a termination message, and kubectl gave no log of it"
  MIGRATE_ERROR="the migrate step failed: the Job $job of $image $why: $(tr '\n' ' ' <<<"$msg" | tail -c 2000)"
  return 1
}

# dispatch_roll I: the run's Dispatch Deployment I rolled in place to the build state.json names
# (apply_dispatch_one I current) and waited for until its rollout is done: one pod at a time, each
# new pod ready (on /readyz for a build with the migrate step) before an old one goes. A roll that
# does not finish stops the run, naming /readyz's answer for a build with the step. The Deployment's
# rollout history goes into the run's log, which outlives the copy.
dispatch_roll() {
  local i=$1 d body=""
  # shellcheck disable=SC2016 # $i is jq's variable
  d=$(deployments_jq 'deployments[$i].name' --argjson i "$i") || die "reading the name of the run's Dispatch Deployment $i from state.json failed"
  copy_is_ours "deployment $d" ||
    die "refusing to roll deployment $d in $NS: the lock does not give this run that deployment (above), and rolling it would replace another run's copy under it"
  apply_dispatch_one "$i" current
  if ! kube_for 960 rollout status "deployment/$d" --timeout=900s >/dev/null; then
    [ "$(state '.migrate_step // false')" != true ] || body=$(readyz_of "$d")
    die "deployment $d did not finish rolling to $(state .images.dispatch) within 900 s${body:+; /readyz answers $body} (kubectl -n $NS describe deployment $d says why)"
  fi
  note "deployment $d rolled to $(state .images.dispatch), one pod at a time (RollingUpdate maxSurge 1 maxUnavailable 0); kubectl rollout history deployment/$d:"$'\n'"$(kube_read rollout history "deployment/$d" 2>&1 || true)"
}

# ROLLOUT_SNAPSHOT_JQ: one listing of the Dispatch pods as a line of rollout_json's input: its time
# and each pod's Deployment, image, start, readiness and deletion as Kubernetes holds them.
# shellcheck disable=SC2016 # $at and $l are jq's variables
ROLLOUT_SNAPSHOT_JQ='{at: $at, pods: [.items[] | {pod: .metadata.name, deployment: (.metadata.labels[$l] // ""),
  image: ([.spec.containers[]? | select(.name == "envoy-dispatch") | .image][0] // ""), started_at: (.status.startTime // null),
  ready_at: ([.status.conditions[]? | select(.type == "Ready" and .status == "True") | .lastTransitionTime][0] // null),
  deleted_at: (.metadata.deletionTimestamp // null)}]}'

# rollout_snapshot FILE: one listing of the run's Dispatch pods appended to FILE; a listing that
# fails appends nothing.
rollout_snapshot() {
  local pods
  pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json 2>/dev/null) || return 0
  jq -c --arg at "$(utc_now)" --arg l "$DEPLOYMENT_LABEL" "$ROLLOUT_SNAPSHOT_JQ" <<<"$pods" >>"$1" 2>/dev/null || true
}

# rollout_watch_start FILE: the run's Dispatch pods listed into FILE now and every 2 s until
# rollout_watch_stop, or until this command is gone, so a pod a roll deletes is seen going.
rollout_watch_start() {
  : >"$1" || die "the roll's pod listings cannot be written to $1"
  rollout_snapshot "$1"
  (while kill -0 "$$" 2>/dev/null; do
    sleep 2
    rollout_snapshot "$1"
  done) &
  ROLLOUT_WATCHER=$!
}

# rollout_watch_stop FILE: the watcher ended, and one last listing appended to FILE.
rollout_watch_stop() {
  if [ -n "$ROLLOUT_WATCHER" ]; then
    kill "$ROLLOUT_WATCHER" 2>/dev/null || true
    wait "$ROLLOUT_WATCHER" 2>/dev/null || true
  fi
  ROLLOUT_WATCHER=""
  rollout_snapshot "$1"
}

# rollout_json LISTINGS MIGRATE_JOB BUILDS: rollout.json from a roll's listings (rollout_watch_*):
# the migrate Job ({name, completed_at}, or null where no step ran) and each pod the listings named,
# in the order they first named it, with its Deployment, its build (BUILDS maps an image to its
# commit; an image it does not hold is named as it is), its start and readiness as Kubernetes
# recorded them, and its deletion: the deletionTimestamp a listing showed, else the time of the
# first listing after the last that named it, or null for a pod still there.
rollout_json() {
  # shellcheck disable=SC2016 # $migrate, $builds, $snaps, $order, $p, $xs and $last are jq's variables
  jq -s --argjson migrate "$2" --argjson builds "$3" '
    . as $snaps
    | (reduce ($snaps[].pods[].pod) as $p ([]; if index([$p]) then . else . + [$p] end)) as $order
    | {migrate_job: $migrate, pods: [$order[] as $p
        | [$snaps[].pods[] | select(.pod == $p)] as $xs
        | ([$snaps | to_entries[] | select(any(.value.pods[]; .pod == $p)) | .key] | last) as $last
        | {pod: $p,
           deployment: ([$xs[].deployment | select(. != "")][0] // ""),
           build: (([$xs[].image | select(. != "")][0] // "") | $builds[.] // .),
           started_at: ([$xs[].started_at | select(. != null)][0]),
           ready_at: ([$xs[].ready_at | select(. != null)][0]),
           deleted_at: ([$xs[].deleted_at | select(. != null)][0]
             // (if $last < ($snaps | length) - 1 then $snaps[$last + 1].at else null end))}]}' "$1"
}

# dispatch_rollout COMMIT IMAGE RECORD: IMAGE released onto the running copy as production releases a
# build: the probe of IMAGE; for one that carries envoy-dispatch migrate, its migrate step on the
# copy's database while the old build serves (none under up --no-migrate-job); then each Deployment
# rolled in place to it (dispatch_roll), the other roles' first and the one that serves api last.
# The Dispatch pods are watched throughout, and RECORD gets rollout.json (rollout_json). Returns 1,
# MIGRATE_ERROR naming the step's error, when the step fails, having rolled nothing. Its callers run
# it in a condition, where errexit is off, so each command here that can fail is checked and dies,
# naming it.
dispatch_rollout() {
  local commit=$1 image=$2 record=$3 builds old_image old_commit order i
  old_image=$(state .images.dispatch) || die "the roll to $image: reading the run's image from state.json failed"
  old_commit=$(state .dispatch_commit) || die "the roll to $image: reading the run's commit from state.json failed"
  # shellcheck disable=SC2016 # $a, $ac, $b and $bc are jq's variables
  builds=$(jq -nc --arg a "$old_image" --arg ac "$old_commit" --arg b "$image" --arg bc "$commit" '{($a): $ac, ($b): $bc}') ||
    die "the roll to $image: writing the map of the two builds' images failed"
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  rollout_watch_start "$record.pods"
  MIGRATE_JOB=null
  if "$MIGRATE_CARRIES" && state_is '.migrate_job != false'; then
    if ! migrate_job_run "${P}dispatch" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on; then
      rollout_watch_stop "$record.pods"
      rm -f -- "$record.pods" || note "the roll to $image: removing the pod listings $record.pods failed"
      return 1
    fi
  fi
  # shellcheck disable=SC2016 # $c, $i and $s are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i | .migrate_step = $s' --arg c "$commit" --arg i "$image" --argjson s "$MIGRATE_CARRIES"
  order=$(dispatch_roll_order) || die "the roll to $image: reading the order of the run's Dispatch Deployments from state.json failed"
  for i in $order; do dispatch_roll "$i"; done
  rollout_watch_stop "$record.pods"
  rollout_json "$record.pods" "$MIGRATE_JOB" "$builds" >"$record" || die "the roll to $image: writing $record from the roll's pod listings failed"
  rm -f -- "$record.pods" || note "the roll to $image: removing the pod listings $record.pods failed"
}

# runner_check NOTE DIE_PRE DIE_POST SCRIPT [ARG...]: the shared body of the copy's target and
# completeness checks -- note NOTE, run SCRIPT in the runner (its positional params ARG...), echo
# the runner's output, and on a non-zero exit die "DIE_PRE (exit <rc>)DIE_POST".
runner_check() {
  local note=$1 die_pre=$2 die_post=$3 script=$4 out rc=0
  shift 4
  note "$note"
  out=$(runner_exec -i sh -c "$script" sh "$@" 2>&1) || rc=$?
  [ -z "$out" ] || note "$out"
  ((rc == 0)) || die "$die_pre (exit $rc)$die_post"
}

# copy_guard WHAT DIE_POST [DBNAME [HEAD]]: the copy target guard, in the runner, before anything
# opens the run's database for a write or starts a Dispatch on it. The runner composes the DSN of
# DBNAME (default dispatch) from its own env (COPY_DSN_ENV_PREFIX) into a mode-600 file and runs
# loadgen copy HEAD (default -check-target) against it, so no part of the login is on a command
# line. A refused guard ends the command with the guard's message, exit 1, and DIE_POST.
copy_guard() {
  local what=$1 die_post=$2 db=${3:-dispatch} head=${4:--check-target} script
  copy_load_state
  script=$(copy_script "" "$db" "$head" "")
  runner_check "$what: checking the copy target guard in the runner (loadgen copy $head, $COPY_TARGET_NOTE, database $db)" \
    "$what: the copy target guard refused the database $db" "$die_post" "$script"
}

# ---- the scratch-instance tool (cluster.sh instance) ----------------------------------------------
#
# A scratch instance is a Cloud SQL instance a run makes, changes and deletes through the
# deployment's tool, one verb at a time, each in a Job of its own (manifests/scratch-sql.yaml) as
# the restore identity, which may act on the instances under the deployment's name prefix alone.
# cluster.sh validates the verb and each of its arguments, renders them as the container's args
# list, waits for the Job to end, reads its pod's log and deletes the Job. create, clone, set and
# start end with the tool's line `instance {json}`, which the run keeps.

# scratch_tool_opts CMD: the tool's inputs from OPT, each the deployment's own and so a required flag
# with no default: --instance-prefix (the prefix every scratch instance's name starts with),
# --tool-configmap and --tool-key (the ConfigMap and its key that hold the tool's script); and
# --scratch-sql-image, the tool's image by digest, over the pinned one.
scratch_tool_opts() {
  local cmd=$1
  SCRATCH_PREFIX=${OPT[instance-prefix]:-} SCRATCH_TOOL_CONFIGMAP=${OPT[tool-configmap]:-} SCRATCH_TOOL_KEY=${OPT[tool-key]:-}
  SCRATCH_SQL_IMAGE=${OPT[scratch-sql-image]:-$SCRATCH_SQL_IMAGE_DEFAULT}
  [ -n "$SCRATCH_PREFIX" ] || die "$cmd: --instance-prefix <prefix> is required: the deployment's name prefix of the scratch instances, the only instances the tool acts on"
  [[ $SCRATCH_PREFIX =~ ^[a-z][-a-z0-9]*$ ]] ||
    die "$cmd: --instance-prefix '$SCRATCH_PREFIX' is not an instance-name prefix (lower-case letters, digits and '-', beginning with a letter)"
  [ -n "$SCRATCH_TOOL_CONFIGMAP" ] || die "$cmd: --tool-configmap <name> is required: the namespace's ConfigMap that holds the scratch-instance tool's script"
  valid pod "$SCRATCH_TOOL_CONFIGMAP" || die "$cmd: --tool-configmap '$SCRATCH_TOOL_CONFIGMAP' is not a ConfigMap name"
  [ -n "$SCRATCH_TOOL_KEY" ] || die "$cmd: --tool-key <key> is required: the key of --tool-configmap that holds the tool's script"
  valid secret_key "$SCRATCH_TOOL_KEY" || die "$cmd: --tool-key '$SCRATCH_TOOL_KEY' is not a ConfigMap key"
  valid image "$SCRATCH_SQL_IMAGE" || die "$cmd: --scratch-sql-image '$SCRATCH_SQL_IMAGE' is not registry/repository@sha256:<digest>"
}

# scratch_name NAME: NAME is a scratch instance's name as the tool takes it: SCRATCH_PREFIX and then
# lower-case letters, digits and '-', at most 78 characters.
scratch_name() {
  [[ $1 == "$SCRATCH_PREFIX"?* && $1 =~ ^[a-z][-a-z0-9]*$ ]] && ((${#1} <= 78))
}

# scratch_shape_split ARGS...: the SHAPE flags of ARGS, and --zone, into SHAPE_ARGS in their order,
# and every other argument into REST_ARGS, so parse reads the command's own flags and --flag may
# come more than once.
scratch_shape_split() {
  SHAPE_ARGS=() REST_ARGS=()
  while [ $# -gt 0 ]; do
    case $1 in
      --zonal | --regional | --data-cache | --no-data-cache)
        SHAPE_ARGS+=("$1")
        shift
        ;;
      --tier | --edition | --storage-type | --storage-gb | --iops | --throughput | --flag | --zone)
        [ $# -ge 2 ] || die "$CMD: $1 needs a value"
        SHAPE_ARGS+=("$1" "$2")
        shift 2
        ;;
      *)
        REST_ARGS+=("$1")
        shift
        ;;
    esac
  done
}

# scratch_shape_check CMD VERB ARGS...: each of ARGS a SHAPE flag VERB takes (create alone also takes
# --zone) with a value of its shape, each refusal naming the flag; and no --flag of a setting every
# shape run keeps at Cloud SQL's default (SCRATCH_DEFAULT_FLAGS).
scratch_shape_check() {
  local cmd=$1 verb=$2 v
  shift 2
  while [ $# -gt 0 ]; do
    case $1 in
      --zonal | --regional | --data-cache | --no-data-cache)
        shift
        continue
        ;;
      --tier | --edition | --storage-type | --storage-gb | --iops | --throughput | --flag | --zone)
        [ $# -ge 2 ] || die "$cmd: $1 needs a value"
        v=$2
        ;;
      *) die "$cmd: '$1' is not a SHAPE flag of $verb (--tier, --edition, --zonal, --regional, --storage-type, --storage-gb, --iops, --throughput, --data-cache, --no-data-cache or --flag; create also takes --zone)" ;;
    esac
    case $1 in
      --tier) [[ $v =~ ^db-[A-Za-z0-9-]{1,60}$ ]] || die "$cmd: --tier '$v' is not a Cloud SQL tier (for example db-custom-32-212992)" ;;
      --edition) [[ $v =~ ^(ENTERPRISE|ENTERPRISE_PLUS)$ ]] || die "$cmd: --edition '$v' is not ENTERPRISE or ENTERPRISE_PLUS" ;;
      --storage-type) [[ $v =~ ^(PD_SSD|HYPERDISK_BALANCED)$ ]] || die "$cmd: --storage-type '$v' is not PD_SSD or HYPERDISK_BALANCED" ;;
      --storage-gb | --iops | --throughput) [[ $v =~ ^[1-9][0-9]{0,6}$ ]] || die "$cmd: $1 '$v' is not a whole number above 0" ;;
      --flag)
        [[ $v =~ ^([a-z][a-z0-9_.]{0,62})=[A-Za-z0-9_.:/+,-]{1,200}$ ]] ||
          die "$cmd: --flag '$v' is not NAME=VALUE (a database flag's name, and a value of letters, digits and _ . : / + , -)"
        [[ $SCRATCH_DEFAULT_FLAGS != *" ${BASH_REMATCH[1]} "* ]] ||
          die "$cmd: --flag $v: every shape run keeps Cloud SQL's default ${BASH_REMATCH[1]}, the tier's own, so the shapes compare at their defaults; give no --flag ${BASH_REMATCH[1]}"
        ;;
      --zone)
        [ "$verb" = create ] || die "$cmd: --zone is create's alone: a clone takes its source's zone, and set moves no instance"
        [[ $v =~ ^[a-z]+-[a-z]+[0-9]+-[a-z]$ ]] || die "$cmd: --zone '$v' is not a zone (for example us-central1-a)"
        ;;
    esac
    shift 2
  done
}

# scratch_delete_after DELETE_AFTER: DELETE_AFTER is a UTC time YYYY-MM-DDTHH:MM:SSZ after now and at
# most SCRATCH_DELETE_AFTER_MAX_HOURS ahead, as the tool takes it.
scratch_delete_after() {
  local t
  [[ $1 =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && t=$(date -u -d "$1" +%s 2>/dev/null) &&
    [ "$(date -u -d "@$t" +%Y-%m-%dT%H:%M:%SZ)" = "$1" ] && ((t > $(now) && t <= $(now) + SCRATCH_DELETE_AFTER_MAX_HOURS * 3600))
}

# scratch_part PART: PART is the part of a new instance's name that create and clone take, which
# the tool completes as SCRATCH_PREFIX<PART>-<6 random characters>: lower-case letters, digits and
# '-', at most SCRATCH_PART_MAX characters.
scratch_part() {
  [[ $1 =~ ^[a-z0-9-]+$ ]] && ((${#1} <= SCRATCH_PART_MAX))
}

# scratch_sql_check CMD VERB ARGS...: VERB is one of the tool's and ARGS are the arguments it takes,
# each of its shape: create's and clone's PART as scratch_part takes it, every NAME and clone's
# SOURCE under SCRATCH_PREFIX, and DELETE_AFTER as scratch_delete_after takes it; each refusal names
# CMD and what it refuses.
scratch_sql_check() {
  local cmd=$1 verb=$2 n part="" names=()
  shift 2
  [[ $SCRATCH_SQL_VERBS == *" $verb "* ]] || die "$cmd: VERB '$verb' is not one of$SCRATCH_SQL_VERBS"
  case $verb in
    create) (($# >= 2)) || die "$cmd: create takes PART DELETE_AFTER [SHAPE] [--zone ZONE]" ;;
    clone) (($# == 3)) || die "$cmd: clone takes SOURCE PART DELETE_AFTER" ;;
    set) (($# >= 2)) || die "$cmd: set takes NAME and at least one SHAPE flag" ;;
    *) (($# == 1)) || die "$cmd: $verb takes NAME alone" ;;
  esac
  case $verb in
    create) part=$1 ;;
    clone) names=("$1") part=$2 ;;
    *) names=("$1") ;;
  esac
  [ -z "$part" ] || scratch_part "$part" ||
    die "$cmd: PART '$part' is not lower-case letters, digits and '-', at most $SCRATCH_PART_MAX characters: the part of the new instance's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  for n in ${names[@]+"${names[@]}"}; do
    scratch_name "$n" ||
      die "$cmd: '$n' is not a scratch instance's name ($SCRATCH_PREFIX and lower-case letters, digits and '-', at most 78 characters)"
  done
  case $verb in
    create | clone)
      n=$2
      [ "$verb" = create ] || n=$3
      scratch_delete_after "$n" ||
        die "$cmd: DELETE_AFTER '$n' is not a UTC time YYYY-MM-DDTHH:MM:SSZ after now and at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead: the time the deployment's sweeper deletes the instance"
      ;;
  esac
  case $verb in
    create) scratch_shape_check "$cmd" create "${@:3}" ;;
    set) scratch_shape_check "$cmd" set "${@:2}" ;;
  esac
}

# scratch_sql_run VERB ARGS...: the tool's VERB with ARGS (scratch_sql_check first) in a Job of
# manifests/scratch-sql.yaml of a name of its own, waited for to its end within the tool's wait and
# a margin. Its pod's log is kept as scratch-sql-<VERB>-<NAME or PART>.log and the instance line of
# a create, clone, set or start as instance-<NAME>.json, each in the run's directory or, in no run,
# in CLUSTER_ROOT/instances. create and clone name the new instance themselves: its full name comes
# from their instance line alone, into SCRATCH_SQL_NAME, and neither is ever retried, since a
# retried one makes another instance. A verb that fails dies with the log's last lines and the
# tool's exit status. The Job is deleted either way. In a run the lock is read before the create,
# as for the restore's Job; where SCRATCH_SQL_RECORD names a file, the verb's request and return
# times go into its array.
scratch_sql_run() {
  local verb=$1 name="" part="" label args dir job manifest log cond="" code="" deadline requested returned line session="" lost=""
  shift
  scratch_sql_check "$CMD" "$verb" "$@"
  case $verb in
    create) part=$1 ;;
    clone) part=$2 ;;
    *) name=$1 ;;
  esac
  label=${name:-$part}
  SCRATCH_SQL_NAME=""
  args=$(printf '%s\n' "$verb" "$@" | jq -R . | jq -sc .) || die "$CMD: rendering the tool's arguments failed"
  if [ -n "${RUN:-}" ]; then
    dir=$RUN_DIR
    session=$(state '.session // ""')
  else
    dir=$CLUSTER_ROOT/instances
    (umask 077 && mkdir -p -- "$dir") || die "$CMD: cannot create $dir"
  fi
  log=$dir/scratch-sql-$verb-$label.log
  job=${P}scratch-sql-$(random_hex 4)
  manifest=$(render_manifest "$MANIFESTS/scratch-sql.yaml" "NAMESPACE=$NS" "SCRATCH_SQL_JOB=$job" "SCRATCH_SQL_RUN=${RUN:-}" \
    "OMP_SESSION=$session" "RESTORE_SERVICE_ACCOUNT=$RESTORE_SERVICE_ACCOUNT_DEFAULT" "SCRATCH_SQL_IMAGE=$SCRATCH_SQL_IMAGE" \
    "SCRATCH_SQL_ARGS=$args" "SCRATCH_SQL_DEADLINE=$((SCRATCH_SQL_WAIT_SECONDS + SCRATCH_SQL_MARGIN_SECONDS))" "SCRATCH_SQL_WAIT=$SCRATCH_SQL_WAIT_SECONDS" \
    "SCRATCH_SQL_CONFIGMAP=$SCRATCH_TOOL_CONFIGMAP" "SCRATCH_SQL_KEY=$SCRATCH_TOOL_KEY") ||
    die "$CMD: rendering manifests/scratch-sql.yaml failed (above), so the tool's $verb of $label did not run"
  if [ -n "${RUN:-}" ]; then
    copy_is_ours "the scratch-instance tool's Job $job" ||
      die "$CMD: refusing to run the tool's $verb of $label: the lock does not give this run the namespace (above)"
  fi
  note "$CMD: the scratch-instance tool's $verb $* (Job $job, as $RESTORE_SERVICE_ACCOUNT_DEFAULT); log $log"
  requested=$(utc_ms)
  kube create -f - <<<"$manifest" >/dev/null || die "$CMD: kubectl create of the tool's Job $job failed, so its $verb of $label did not run"
  deadline=$(($(now) + SCRATCH_SQL_WAIT_SECONDS + SCRATCH_SQL_MARGIN_SECONDS + 60))
  while :; do
    cond=$(kube_read get job "$job" -o json 2>/dev/null |
      jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty' 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    (($(now) < deadline)) || break
    sleep "$SCRATCH_SQL_POLL_SECONDS"
  done
  returned=$(utc_ms)
  kube_read logs "job/$job" -c scratch-sql >"$log" 2>&1 || note "$CMD: reading the log of the tool's Job $job failed; $log holds what kubectl said"
  code=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
    jq -r '[.items[].status.containerStatuses[]? | .state.terminated.exitCode | select(. != null)] | last // empty' 2>/dev/null) || code=""
  kube delete job "$job" --ignore-not-found --wait=false >/dev/null 2>&1 ||
    note "$CMD: deleting the tool's Job $job failed; kubectl -n $NS delete job $job removes it"
  if [ -n "$SCRATCH_SQL_RECORD" ]; then
    # shellcheck disable=SC2016 # $v, $a, $q, $r, $e and $c are jq's variables
    jq --arg v "$verb" --argjson a "$args" --arg q "$requested" --arg r "$returned" --arg e "$code" --arg c "${cond:-none}" \
      '. + [{verb: $v, args: $a[1:], requested_at: $q, returned_at: $r, end: $c, exit: (if $e == "" then null else ($e | tonumber) end)}]' \
      "$SCRATCH_SQL_RECORD" >"$SCRATCH_SQL_RECORD.tmp" && mv -- "$SCRATCH_SQL_RECORD.tmp" "$SCRATCH_SQL_RECORD" ||
      die "$CMD: recording the tool's $verb in $SCRATCH_SQL_RECORD failed"
  fi
  [ -z "$part" ] ||
    lost=" It is not retried: an instance it made before it failed is deleted by the deployment's sweeper at its DELETE_AFTER."
  [ "$cond" = Complete ] ||
    die "$CMD: the scratch-instance tool's $verb of $label $([ -n "$cond" ] && echo "ended $cond" || echo "did not end within $((SCRATCH_SQL_WAIT_SECONDS + SCRATCH_SQL_MARGIN_SECONDS)) s") (exit ${code:-unknown}); the last lines of $log: $(tail -n 5 -- "$log" | tr '\n' ' ')$lost"
  case $verb in
    create | clone | set | start)
      line=$(sed -n 's/^instance //p' -- "$log" | tail -n1)
      [ -n "$name" ] || name=$(jq -er --arg p "$SCRATCH_PREFIX$part-" '.name | select(type == "string" and startswith($p))' <<<"$line" 2>/dev/null) || name=""
      scratch_name "$name" && jq -e --arg n "$name" '.name == $n and (.address | type) == "string" and (.secret | type) == "string"' <<<"$line" >/dev/null 2>&1 ||
        die "$CMD: the tool's $verb of $label printed no instance line that names a scratch instance ${part:+$SCRATCH_PREFIX$part-<6 characters> }with its address and login Secret; $log holds its log.$lost"
      printf '%s\n' "$line" >"$dir/instance-$name.json"
      SCRATCH_SQL_NAME=$name
      note "$CMD: scratch instance $name: $line"
      ;;
  esac
}

# scratch_delete_command NAME: the cluster.sh command that deletes the scratch instance NAME, for a
# person to run in a Job of cluster.sh run-job.
scratch_delete_command() {
  printf 'cluster.sh instance --namespace %s --instance-prefix %s --tool-configmap %s --tool-key %s%s delete %s' "$NS" "$SCRATCH_PREFIX" \
    "$SCRATCH_TOOL_CONFIGMAP" "$SCRATCH_TOOL_KEY" "$([ "$SCRATCH_SQL_IMAGE" = "$SCRATCH_SQL_IMAGE_DEFAULT" ] || printf ' --scratch-sql-image %s' "$SCRATCH_SQL_IMAGE")" "$1"
}

# ---- the restore (cluster.sh restore) -------------------------------------------------------------
#
# cluster.sh restore loads a dump of production's dispatch database (the dump's prefix in its
# bucket, written by agent-infra's dump Job) into the run's database. A Job of the restore identity
# (manifests/restore.yaml) runs loadgen restore against it, which checks the whole dump before it
# loads any part and records the dump as the copy's source in the database; the copy then reads
# that record. For the copy's Postgres pod, Dispatch and the listener stop and database dispatch is
# made empty first. For a database outside the pod, the restore's pod does every step itself, each
# behind a target guard, from the run's login Secret in its own env.

# restore_delete: the restore Job deleted by the run's and the role's labels (this run's by
# construction, as down's delete is), until its pod is gone (at most 300 s). A delete that fails is
# said, and down removes the Job with the run.
restore_delete() {
  local deadline pods
  if kube delete job -l "$RUN_LABEL=$RUN,$ROLE_LABEL=restore" --ignore-not-found --wait=false >/dev/null; then
    deadline=$((EPOCHSECONDS + 300))
    while :; do
      pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=restore" -o name) || pods="(kubectl get failed)"
      [ -n "$pods" ] || break
      ((EPOCHSECONDS < deadline)) || {
        note "the restore's pod is still there 300 s after its Job was deleted: $(tr '\n' ' ' <<<"$pods")"
        break
      }
      sleep 3
    done
  else
    note "kubectl delete of the restore Job failed; cluster.sh down --namespace $NS removes it with the run"
  fi
}

# restore_pod_wait SA: the restore Job's running pod, found by the run's and the role's labels, on
# standard output, within RESTORE_POD_SECONDS of its create; SA names the account in the failure.
restore_pod_wait() {
  local deadline=$(($(now) + RESTORE_POD_SECONDS)) pod
  while :; do
    pod=$(find_pod restore 2>/dev/null) || pod=""
    if [ -n "$pod" ]; then
      valid pod "$pod" || {
        note "the restore Job runs a pod whose name '$pod' is not a pod name"
        return 1
      }
      printf '%s\n' "$pod"
      return 0
    fi
    (($(now) < deadline)) || {
      note "the restore Job ran no pod within $RESTORE_POD_SECONDS s (kubectl -n $NS describe job restore says why: a ServiceAccount $1 that is not in $NS, or one that may not read the bucket, leaves its pod pending)"
      return 1
    }
    sleep 3
  done
}

# RESTORE_PSQL: the sh function pq of the restore's and the SQL pod's scripts on a database outside
# the pod: psql with that database's login, the pod's DSN env (manifests/restore.yaml's # @cloudsql
# block), in psql's own environment, so no part of it is an argument of anything.
# shellcheck disable=SC2016 # expanded by the pod's sh
RESTORE_PSQL='pq() { PGHOST=$DSN_HOST PGPORT=$DSN_PORT PGUSER=$DSN_USER PGPASSWORD=$DSN_PASSWORD PGSSLMODE=$DSN_SSLMODE psql -X -v ON_ERROR_STOP=1 -At "$@"; }'

# restore_cloudsql_script LOAD: the restore pod's sh on a database outside the pod, LOAD its loadgen
# restore line (RESTORE_DUMP_LOAD: $1 to $3 the dump's mount, its prefix and the jobs;
# RESTORE_SEED_LOAD: $1 to $4 the manifest in the pod, the seed's issue, the jobs and the wait for
# the parts its carrier brings into /work/seed). Each step names itself in the log ("restore step:
# ..."), and the first that fails ends it: the target guard on database
# postgres, which with -restore-create admits it only while the server holds no database
# dispatch; create database dispatch; the guard on dispatch; loadgen restore; and
# pg_stat_statements, which loadgen pg-statements reads and only a database it was created in
# holds. Each guard's DSN is composed from the pod's env into a mode-600 file, as the runner's are.
restore_cloudsql_script() {
  copy_load_state
  # shellcheck disable=SC2016 # expanded by the restore pod's sh
  printf '%s\n' 'set -e' "$RESTORE_PSQL" \
    'echo "restore step: the target guard on database postgres"' "$(copy_script "" postgres "-check-target -restore-create" "")" \
    'echo "restore step: create database dispatch"' "pq -d postgres -c 'create database dispatch'" 'rm -f "$f"' \
    'echo "restore step: the target guard on database dispatch"' "$(copy_script "" dispatch -check-target "")" \
    'echo "restore step: loadgen restore"' "$1" \
    'echo "restore step: create extension pg_stat_statements"' "pq -d dispatch -c 'create extension if not exists pg_stat_statements'"
}

# shellcheck disable=SC2016 # expanded by the restore pod's sh
RESTORE_DUMP_LOAD='/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -jobs "$3"'
# shellcheck disable=SC2016 # expanded by the restore pod's sh
RESTORE_SEED_LOAD='/work/loadgen restore -seed-manifest "$1" -seed-issue "$2" -seed-dir /work/seed -seed-wait "$4" -dsn-file "$f" -jobs "$3"'

# RESTORE_WORK and RESTORE_EPHEMERAL: the restore pod's /work and its storage beside it, which a
# dump read through its mount fits; a seed's restore sizes both for its joined dump
# (restore_seed_run).
RESTORE_WORK=1Gi RESTORE_EPHEMERAL=2Gi

# RESTORE_READ_SCRIPT: the restore pod's read of what it loaded on a database outside the pod: the
# source loadgen restore recorded, then database dispatch's size, one a line.
RESTORE_READ_SCRIPT=$RESTORE_PSQL$'\n'"pq -d dispatch -c 'select record::text from loadtest_restore.source' && pq -d dispatch -c \"select pg_database_size('dispatch')\""

# restore_run BUCKET PREFIX SA JOBS: the steps of cluster.sh restore. Its Job is rendered first, so a
# failed read of state.json or a render refusal stops it with the copy as it was. A refusal of
# loadgen restore (a manifest, a part or a snapshot it refuses), or on a database outside the pod a
# refused guard (an instance that holds dispatch already), ends it with that message in
# RUN_DIR/logs/restore.log, exit 1 and the restore Job deleted; state.json's restore then holds
# started_at and no snapshot, which copy refuses until a restore finishes.
restore_run() {
  local bucket=$1 prefix=$2 sa=$3 jobs=$4 values=() text job pod log rc=0 record size gib need claim volume cloudsql=false
  log=$RUN_DIR/logs/restore.log
  [ "$(state '.database // "incluster"')" != cloudsql ] || cloudsql=true
  text=$(manifest_values) || die "restore: reading state.json's values for manifests/restore.yaml failed, so nothing was changed"
  mapfile -t values <<<"$text"
  job=$(render_manifest "$MANIFESTS/restore.yaml" "${values[@]}" "RESTORE_SERVICE_ACCOUNT=$sa" "RESTORE_DEADLINE=$(job_pod_deadline "$RESTORE_SECONDS")" \
    "RESTORE_WORK=$RESTORE_WORK" "RESTORE_EPHEMERAL=$RESTORE_EPHEMERAL" "DUMP_BUCKET=$bucket" "DUMP_PREFIX=${prefix%/}") ||
    die "restore: rendering manifests/restore.yaml failed, so nothing was changed"
  # On a database outside the pod nothing is stopped: no Dispatch serves an instance with no
  # database dispatch, and the restore's first guard refuses one that holds it.
  if ! "$cloudsql"; then
    note "restore: stopping Dispatch and the listener, and making database dispatch empty"
    stop_copy
  fi
  # shellcheck disable=SC2016 # $t is jq's variable
  state_set '.restore = {started_at: $t}' --arg t "$(utc_now)"
  if ! "$cloudsql"; then
    psql_write postgres 'drop database if exists dispatch with (force)' >/dev/null ||
      die "restore: dropping database dispatch failed"
    psql_write postgres 'create database dispatch owner dispatch' >/dev/null ||
      die "restore: creating the empty database dispatch failed"
  fi

  copy_is_ours "the restore Job" ||
    die "restore: refusing to create the restore Job: the lock does not give this run the copy (above)"
  kube create -f - <<<"$job" >/dev/null ||
    die "restore: kubectl create of the restore Job (manifests/restore.yaml) failed; if a killed restore left one behind, remove it with: kubectl -n $NS delete job -l $RUN_LABEL=$RUN,$ROLE_LABEL=restore"
  pod=$(restore_pod_wait "$sa") || {
    restore_delete
    die "restore: the restore Job's pod did not run (above)"
  }
  note "restore: the restore Job runs pod $pod as $sa, with gs://$bucket/$prefix at $RESTORE_DUMP_MOUNT"
  if ! copy_is_ours "the restore's pod $pod" || ! kube cp "$LOADGEN" "$pod:/work/loadgen" -c restore >/dev/null; then
    restore_delete
    die "restore: copying loadgen into the restore's pod $pod failed"
  fi

  if "$cloudsql"; then
    note "restore: in the restore's pod, the target guard on database postgres of instance $(state .cloudsql.instance) (loadgen copy -check-target -restore-create), create database dispatch, the guard on dispatch, loadgen restore of gs://$bucket/$prefix (-jobs $jobs) and pg_stat_statements; log $log"
    restore_cloudsql_load "$pod" "$RESTORE_DUMP_LOAD" "$RESTORE_DUMP_MOUNT" "$prefix" "$jobs"
    record=$RESTORE_RECORD size=$RESTORE_SIZE
  else
    # The DSN goes on the exec's standard input into a mode-600 file, never on a command line.
    note "restore: loadgen restore of gs://$bucket/$prefix into database dispatch (-jobs $jobs); log $log"
    # shellcheck disable=SC2016 # expanded by the restore pod's sh
    copy_exec "$pod" restore "the restore's pod $pod" -t "$RESTORE_SECONDS" -i sh -c '
f=$(umask 077; mktemp /work/dsn.XXXXXX) || exit 1
trap '\''rm -f "$f"'\'' EXIT
cat >"$f" || exit 1
/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -jobs "$3"' sh \
      "$RESTORE_DUMP_MOUNT" "$prefix" "$jobs" >"$log" 2>&1 \
      <<<"host=postgres.$NS.svc port=5432 user=dispatch password='$(state .secrets.pg_password)' dbname=dispatch sslmode=disable" ||
      rc=$?
    restore_delete
    ((rc == 0)) || die "restore: loadgen restore ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"

    # loadgen pg-statements reads pg_stat_statements, which the pod preloads
    # (manifests/postgres.yaml) but only a database it was created in holds.
    psql_write dispatch 'create extension if not exists pg_stat_statements' >/dev/null ||
      die "restore: create extension pg_stat_statements in the restored database failed"
    record=$(psql_at dispatch 'select record::text from loadtest_restore.source') ||
      die "restore: reading the source the restore recorded (loadtest_restore.source) failed"
    size=$(psql_at dispatch "select pg_database_size('dispatch')") || die "restore: reading database dispatch's size failed"
  fi
  [[ $size =~ ^[0-9]+$ ]] || die "restore: database dispatch's size reads '$size', not a number of bytes"
  gib=$(awk -v b="$size" 'BEGIN { printf "%.1f", b / 1073741824 }')
  # shellcheck disable=SC2016 # $r, $b, $p, $t and $z are jq variables
  state_set '.restore = {bucket: $b, dump_prefix: $p, snapshot: ($r | fromjson | .snapshot_time),
      build_started_at: ($r | fromjson | .build_started_at), restored_at: $t, size_bytes: ($z | tonumber)}' \
    --arg r "$record" --arg b "$bucket" --arg p "$prefix" --arg t "$(utc_now)" --arg z "$size"
  note "restore done: the dump's snapshot $(state .restore.snapshot), the restore's start $(state .restore.build_started_at); database dispatch is $gib GiB"

  # The claim up sized from the source's size before any restore holds the copy at its
  # --claim-multiple with 30% free only if the restored database is no larger than that size.
  claim=$(state '.postgres.claim_multiple // empty')
  [ -n "$claim" ] || return 0
  need=$(awk -v b="$size" -v m="$claim" -v f="$PG_CLAIM_FILL" 'BEGIN { v = b / 1073741824 * m / f; c = int(v); if (c < v) c++; print c }')
  volume=$(state .postgres.volume)
  ((need <= ${volume%Gi})) ||
    die "restore: the restored database at multiple $claim with 30% free needs a ${need}Gi claim, more than this run's $volume; bring the copy up again with --source-size-gib $gib --claim-multiple $claim"
}

# restore_cloudsql_load POD LOAD ARG...: restore_cloudsql_script LOAD in the restore's pod POD, each
# ARG its $1 and on, its log RUN_DIR/logs/restore.log, then the source loadgen restore recorded and
# database dispatch's size (RESTORE_READ_SCRIPT) into RESTORE_RECORD and RESTORE_SIZE; the restore
# Job is deleted either way. A step that fails stops the command, naming it and the log's last
# lines, where loadgen restore's refusal is.
restore_cloudsql_load() {
  local pod=$1 load=$2 log=$RUN_DIR/logs/restore.log rc=0 out step
  shift 2
  copy_exec "$pod" restore "the restore's pod $pod" -t "$RESTORE_SECONDS" sh -c "$(restore_cloudsql_script "$load")" sh "$@" </dev/null >"$log" 2>&1 || rc=$?
  if ((rc == 0)); then
    out=$(kube_read exec "$pod" -c restore -- sh -c "$RESTORE_READ_SCRIPT" </dev/null) || {
      restore_delete
      die "restore: reading the source the restore recorded (loadtest_restore.source) and database dispatch's size in the restore's pod failed"
    }
    RESTORE_RECORD=$(sed -n 1p <<<"$out") RESTORE_SIZE=$(sed -n 2p <<<"$out")
  fi
  restore_delete
  if ((rc != 0)); then
    step=$(sed -n 's/^restore step: //p' -- "$log" | tail -n1)
    die "restore: the restore into instance $(state .cloudsql.instance) stopped at its step '${step:-before any step}' (exit $rc), so nothing after it ran; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  fi
}

# restore_seed_run MANIFEST ISSUE WAIT SA JOBS: restore_run's steps on a database outside the pod for
# the replay manifest MANIFEST's seed in place of a dump (prepare --seed-manifest): the restore Job
# as SA with no dump mounted, its /work sized for the seed's parts and their joined dump (seed.bytes
# in whole GiB, and 1 GiB more, as the restore removes each part once joined) and its storage 1 GiB
# beyond that; loadgen and MANIFEST put in its /work, MANIFEST under its own name, which the restore
# records; then restore_cloudsql_load with RESTORE_SEED_LOAD, whose loadgen restore waits at most
# WAIT for the parts the issue pod's carrier (cluster.sh seed-carry --job, the name of the run-job --own-names Job)
# brings into SEED_DIR. state.json's restore records the seed: kind seed, the manifest's name, the
# dump's SHA-256 and ISSUE, with the record's snapshot (the end of the replay window), the
# restore's start and the database's size.
restore_seed_run() {
  local manifest=$1 issue=$2 wait=$3 sa=$4 jobs=$5 name=${1##*/} values=() text job pod bytes gib
  bytes=$(jq -er '.seed.bytes | select(type == "number" and . > 0)' "$manifest") ||
    die "restore: the manifest $name names no seed.bytes, the size of the dump the restore's pod holds, so nothing was changed"
  gib=$(((bytes + 1073741823) / 1073741824 + 1))
  text=$(manifest_values) || die "restore: reading state.json's values for manifests/restore.yaml failed, so nothing was changed"
  mapfile -t values <<<"$text"
  job=$(render_manifest "$MANIFESTS/restore.yaml" "${values[@]}" "RESTORE_SERVICE_ACCOUNT=$sa" "RESTORE_DEADLINE=$(job_pod_deadline "$RESTORE_SECONDS")" \
    "RESTORE_WORK=${gib}Gi" "RESTORE_EPHEMERAL=$((gib + 1))Gi") ||
    die "restore: rendering manifests/restore.yaml failed, so nothing was changed"
  # shellcheck disable=SC2016 # $t is jq's variable
  state_set '.restore = {started_at: $t}' --arg t "$(utc_now)"
  copy_is_ours "the restore Job" ||
    die "restore: refusing to create the restore Job: the lock does not give this run the copy (above)"
  kube create -f - <<<"$job" >/dev/null ||
    die "restore: kubectl create of the restore Job (manifests/restore.yaml) failed; if a killed restore left one behind, remove it with: kubectl -n $NS delete job -l $RUN_LABEL=$RUN,$ROLE_LABEL=restore"
  pod=$(restore_pod_wait "$sa") || {
    restore_delete
    die "restore: the restore Job's pod did not run (above)"
  }
  if ! copy_is_ours "the restore's pod $pod" || ! kube cp "$LOADGEN" "$pod:/work/loadgen" -c restore >/dev/null ||
    ! kube cp "$manifest" "$pod:/work/$name" -c restore >/dev/null; then
    restore_delete
    die "restore: copying loadgen and the manifest $name into the restore's pod $pod failed"
  fi
  note "restore: in the restore's pod $pod, as $sa with its /work ${gib}Gi for the seed's $bytes bytes, the target guard on database postgres of instance $(state .cloudsql.instance) (loadgen copy -check-target -restore-create), create database dispatch, the guard on dispatch, loadgen restore -seed-manifest $name, which waits at most $wait for the seed's parts in $SEED_DIR (the issue pod's carrier: cluster.sh seed-carry --namespace $NS --job ${RUN_NAME:-<the run-job --own-names Job>} --manifest $name --dir <seed-fetch's directory>) and checks them again (-jobs $jobs), and pg_stat_statements; log $RUN_DIR/logs/restore.log"
  restore_cloudsql_load "$pod" "$RESTORE_SEED_LOAD" "/work/$name" "$issue" "$jobs" "$wait"
  [[ $RESTORE_SIZE =~ ^[0-9]+$ ]] || die "restore: database dispatch's size reads '$RESTORE_SIZE', not a number of bytes"
  # shellcheck disable=SC2016 # $r, $t and $z are jq variables
  state_set '.restore = ($r | fromjson | {kind, seed_manifest, seed_dump_sha256, seed_issue, snapshot: .snapshot_time, build_started_at,
      restored_at: $t, size_bytes: ($z | tonumber)})' --arg r "$RESTORE_RECORD" --arg t "$(utc_now)" --arg z "$RESTORE_SIZE"
  note "restore done: the seed $(state .restore.seed_dump_sha256) of $name, its snapshot (the end of its replay window) $(state .restore.snapshot), the restore's start $(state .restore.build_started_at); database dispatch is $(awk -v b="$RESTORE_SIZE" 'BEGIN { printf "%.1f", b / 1073741824 }') GiB"
}

# sql_pod_up WHAT: the SQL pod, for WHAT: manifests/restore.yaml rendered with no dump, as the
# namespace's default account, its psql reading the run's database outside the pod from its
# # @cloudsql env; its pod into RESTORE_POD. It carries the restore Job's name and labels, so
# restore_pod_wait finds it and restore_delete removes it, and it is created after a read of the lock.
sql_pod_up() {
  local what=$1 values=() job
  mapfile -t values < <(manifest_values)
  job=$(render_manifest "$MANIFESTS/restore.yaml" "${values[@]}" "RESTORE_SERVICE_ACCOUNT=$SQL_POD_SERVICE_ACCOUNT" "RESTORE_DEADLINE=$(job_pod_deadline "$RESTORE_SECONDS")" \
    "RESTORE_WORK=$RESTORE_WORK" "RESTORE_EPHEMERAL=$RESTORE_EPHEMERAL") ||
    die "$what: rendering the SQL pod (manifests/restore.yaml with no dump) failed"
  copy_is_ours "the SQL pod's Job" || die "$what: refusing to create the SQL pod's Job: the lock does not give this run the copy (above)"
  kube create -f - <<<"$job" >/dev/null ||
    die "$what: kubectl create of the SQL pod's Job (manifests/restore.yaml) failed; if a killed run left one behind, remove it with: kubectl -n $NS delete job -l $RUN_LABEL=$RUN,$ROLE_LABEL=restore"
  RESTORE_POD=$(restore_pod_wait "$SQL_POD_SERVICE_ACCOUNT") || {
    restore_delete
    die "$what: the SQL pod did not run (above)"
  }
}

# sql_pod_psql SECONDS DB ARGS...: psql ARGS on database DB in the SQL pod (RESTORE_PSQL), within
# SECONDS, guarded by the lock (copy_exec).
sql_pod_psql() {
  local seconds=$1
  shift
  # shellcheck disable=SC2016 # $1 and $@ are the pod's sh's
  copy_exec "$RESTORE_POD" restore "the SQL pod $RESTORE_POD" -t "$seconds" sh -c "$RESTORE_PSQL"$'\n''db=$1; shift; pq -d "$db" "$@"' sh "$@" </dev/null
}

# ---- the copy (cluster.sh copy) -------------------------------------------------------------------
#
# cluster.sh copy makes production's data, at a multiple, on the run's database (the copy's Postgres
# pod, which cluster.sh restore loaded, or a database outside the pod that up named by address and
# login), and ranks both the source (on its ranking copy, dispatch_rank, a file copy of it on the
# same server) and the copy, through Dispatch servers of the head's image. Every loadgen step runs in
# the runner pod and composes the database's DSN there from the runner's own env into a mode-600
# file; no part of the login is on a command line. The runner leaves copy.json,
# census-<snapshot>.md and the rankings in its step directory COPY_DIR; replay-mix's replay_collect
# and replay_judge (loadgen job-files) write them to the Job's log, since the Job has no Dispatch
# credential to upload them.
COPY_DIR=/work/copy

# COPY_RANK_DB is the ranking copy's database, loadgen's copyRankDatabase.
COPY_RANK_DB=dispatch_rank

# COPY_SEED_FINISH_STARTED and COPY_SEED_FINISH_ENDED: when copy_run's step 4 seed-finish, which
# waits for the fills the multiply leaves (search_items' rebuild and what it fills), started and
# ended; prepare records them as a step of its own. COPY_STEPS: copy_run's other steps' times
# (copy_step: the source's ranking, the multiply, the probe projects), and COPY_DISPATCH_STARTED,
# when the copy's Dispatch started on the multiplied copy, which begins its fills and graph builds.
COPY_SEED_FINISH_STARTED="" COPY_SEED_FINISH_ENDED="" COPY_STEPS='[]' COPY_DISPATCH_STARTED=""

# COPY_MAX_MULTIPLE: the largest multiple the run's disk holds with 30% free where a command knows
# it outside the Postgres pod's claim (prepare's scratch instance, prepare_disk_check), which the
# multiply takes as -max-multiple.
COPY_MAX_MULTIPLE=""

# COPY_DEFER_READY: set where the copy's build goes on past its ranking (prepare's freeze), so the
# ranking runs with -defer-ready and leaves copy.json's ready_at to the build's last step.
COPY_DEFER_READY=""

# COPY_DSN_ENV_PREFIX: the runner sh's lines that compose the DSN of database DSN_DBNAME (dispatch
# when unset) from the runner's own env (DSN_HOST, DSN_PORT, DSN_USER, DSN_PASSWORD, DSN_SSLMODE,
# manifests/runner.yaml) into a mode-600 file "$f" as a postgres:// URL, the user and the password
# percent-encoded byte by byte (od reads them on a pipe from the builtin printf, so neither is an
# argument of any process). The scripts below append their loadgen call, which reads "$f" through
# -dsn-file (pgx's parser, which takes a URL or keyword/value) or -pg-file (parsePG, a URL alone).
# A quoted heredoc keeps the lines literal; the trailing newline is dropped so the appended call's
# leading one is the only break.
# shellcheck disable=SC2016 # expanded by the runner's sh
read -r -d '' COPY_DSN_ENV_PREFIX <<'PREFIX' || true
enc() { printf %s "$1" | od -An -tx1 -v | tr -d ' \n' | sed 's/../%&/g'; }
f=$(umask 077; mktemp /work/dsn.XXXXXX) || exit 1
trap 'rm -f "$f"' EXIT
printf %s "postgres://$(enc "$DSN_USER"):$(enc "$DSN_PASSWORD")@$DSN_HOST:$DSN_PORT/${DSN_DBNAME:-dispatch}?sslmode=$DSN_SSLMODE" >"$f"
PREFIX
COPY_DSN_ENV_PREFIX=${COPY_DSN_ENV_PREFIX%$'\n'}

# copy_load_state: the copy's target flags, which every loadgen copy call of the run passes, from
# state.json, into COPY_TARGET (and COPY_TARGET_NOTE, which the notes name): the copy's Postgres
# pod is -target incluster in the run's namespace, and a database outside the pod is -target
# cloudsql with the instance up named (the runner's DSN_INSTANCE), the production address the guard
# refuses and the instance prefix it requires. "$f" and $DSN_INSTANCE are the runner sh's own.
# The in-cluster guard holds Service postgres to the run that holds the lock; the runner pod mounts
# no ServiceAccount token, so this shell reads the Service's run label and the lock's run id from
# Kubernetes and the guard takes them as -service-run and -lock-run.
copy_load_state() {
  if [ "$(state '.database // "incluster"')" = cloudsql ]; then
    CS_PROD_ADDRESS=$(state .cloudsql.prod_address)
    CS_INSTANCE_PREFIX=$(state .cloudsql.instance_prefix)
    # shellcheck disable=SC2016 # $f and $DSN_INSTANCE are the runner's sh variables
    COPY_TARGET='-target cloudsql -dsn-file "$f" -instance "$DSN_INSTANCE" -prod-address '"$CS_PROD_ADDRESS"' -instance-prefix '"$CS_INSTANCE_PREFIX"
    COPY_TARGET_NOTE="-target cloudsql, instance $(state .cloudsql.instance), prod-address $CS_PROD_ADDRESS, instance-prefix $CS_INSTANCE_PREFIX"
  else
    local service_run lock lock_run v
    service_run=$(kube get service postgres -o 'jsonpath={.metadata.labels.dispatch-loadtest/run}') ||
      die "copy: kubectl could not read the run label of Service postgres in $NS"
    lock=$(kube_lock_get)
    lock_run=$(jq -r '.data.run // ""' <<<"$lock")
    for v in "$service_run" "$lock_run"; do
      [[ $v =~ ^[a-z0-9][a-z0-9-]*$ ]] ||
        die "copy: Service postgres's run label ('$service_run') and the lock $LOCK's run id ('$lock_run') in $NS must each be a run id"
    done
    # shellcheck disable=SC2016 # $f is the runner's sh variable
    COPY_TARGET='-target incluster -dsn-file "$f" -namespace '"$NS"' -service-run '"$service_run"' -lock-run '"$lock_run"
    COPY_TARGET_NOTE="-target incluster, the copy's Postgres pod, Service run label $service_run, lock run $lock_run"
  fi
}

# copy_script MARKER DBNAME HEAD TAIL: a runner script of one loadgen copy call on database DBNAME:
# an optional "# MARKER" line, DSN_DBNAME and COPY_DSN_ENV_PREFIX, then "/work/loadgen copy HEAD
# <COPY_TARGET> TAIL". HEAD is the call's leading flags (empty for the multiply), TAIL the trailing
# ones, so the recorded command line shows each call's flags.
copy_script() {
  local marker=$1 db=$2 head=$3 tail=$4 mark="" headp=""
  [ -z "$marker" ] || mark="# $marker"$'\n'
  [ -z "$head" ] || headp="$head "
  printf '%sDSN_DBNAME=%s\n%s\n/work/loadgen copy %s%s %s\n' "$mark" "$db" "$COPY_DSN_ENV_PREFIX" "$headp" "$COPY_TARGET" "$tail"
}

# copy_detached NAME TIMEOUT DESC SCRIPT: start SCRIPT as the runner job NAME, wait at most TIMEOUT
# for it, and die (naming DESC and the job's log) on a non-zero exit. copy_run's detached steps share
# it; the per-call timeout and DESC stay each step's own.
copy_detached() {
  local name=$1 timeout=$2 desc=$3 script=$4 rc
  runner_start "$name" sh -c "$script" sh
  rc=$(runner_wait "$name" "$timeout")
  [ "$rc" = 0 ] || die "copy: $desc ended with $rc; see $RUN_DIR/logs/$name.log"
}

# seed_finish_script NAME: the runner script, its first line "# NAME", of loadgen seed-finish on
# the copy's database. Each of its steps holds when run again on a copy that finished it: its waits
# read counts, and its delete of request_keys, its vacuum and its install of the commit-time
# trigger (commit-trigger.sql, which drops the trigger it creates) repeat harmlessly.
seed_finish_script() {
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  printf '# %s\n%s\n/work/loadgen seed-finish -pg-file "$f" -timeout %s\n' "$1" "$COPY_DSN_ENV_PREFIX" "$SEED_FINISH_TIMEOUT"
}

# copy_rank_clone_done: whether the source's ranking is already in the step directory (copy
# --resume does not rank it again). The runner tests the marker the ranking call writes on success.
copy_rank_clone_done() {
  # shellcheck disable=SC2016 # expanded by the runner's sh
  kube_read exec "$RUNNER_POD" -c runner -- sh -c 'test -e "$1"' sh "$COPY_DIR/rank-clone.done" >/dev/null 2>&1
}

# RANK_VALUES: the ranking Dispatch's values over the copy's Dispatch's: its name, which its Services
# and DISPATCH_SERVER_URL take too, its role label, and the ranking copy (RANK_DATABASE_URL of the
# run's Secret for the Postgres pod, dbname dispatch_rank for a database outside it) in place of
# dispatch. render_manifest's first-match-wins substitution takes them over manifest_values'.
RANK_VALUES=(DISPATCH_NAME="${P}dispatch-rank" DISPATCH_SERVICE="${P}dispatch-rank" DISPATCH_ROLE=dispatch-rank
  "DSN_DBNAME=$COPY_RANK_DB" DATABASE_URL_KEY=RANK_DATABASE_URL)

# apply_dispatch_rank: the ranking Dispatch (dispatch-rank), rendered from the same dispatch.yaml as
# the copy's Dispatch with RANK_VALUES, applied server-side, at 0 replicas (dispatch.yaml), with the
# run's --dispatch-env (dispatch_env_set); copy scales it to 1. It renders before kubectl runs, so a
# render refusal stops copy as one.
apply_dispatch_rank() {
  local values=() text manifest
  text=$(manifest_values) || die "copy: reading state.json's values for dispatch-rank failed"
  mapfile -t values <<<"$text"
  manifest=$(render_manifest "$MANIFESTS/dispatch.yaml" "${RANK_VALUES[@]}" "${values[@]}") ||
    die "copy: rendering dispatch-rank (the ranking Dispatch) from manifests/dispatch.yaml failed (above), so it was not applied"
  kube "${SSA[@]}" <<<"$manifest" >/dev/null || die "copy: applying dispatch-rank (the ranking Dispatch) failed"
  dispatch_env_set "${P}dispatch-rank"
}

# delete_dispatch_rank: every object the ranking render made -- the Deployment dispatch-rank and the
# Services dispatch-rank and dispatch-rank-pprof -- removed once the source's ranking is done.
# Guarded by the lock, as every write of the copy is: a run the lock no longer names keeps its
# objects.
delete_dispatch_rank() {
  copy_is_ours "the ranking Dispatch ${P}dispatch-rank" ||
    die "copy: refusing to delete ${P}dispatch-rank in $NS: the lock does not give this run that Deployment (above)"
  kube delete "deployment/${P}dispatch-rank" "service/${P}dispatch-rank" "service/${P}dispatch-rank-pprof" --ignore-not-found >/dev/null ||
    die "copy: deleting ${P}dispatch-rank (its Deployment and Services) failed"
}

# copy_multiple_flags: the multiply's multiple flags from COPY_MULTIPLE and COPY_BASELINES: -multiple
# M where the run gives one, else -multiple 0 with the three counts of 2026-12-01 the copy chooses
# the smallest multiple from; and -max-multiple, the multiple the run's disk was sized for (the
# Postgres pod's claim, or COPY_MAX_MULTIPLE), so a chosen multiple the disk cannot hold is refused
# before the multiply.
copy_multiple_flags() {
  local flags claim b
  if [ "$COPY_MULTIPLE" != 0 ]; then
    flags="-multiple $COPY_MULTIPLE"
  else
    read -r -a b <<<"$COPY_BASELINES"
    flags="-multiple 0 -baseline-documents ${b[0]} -baseline-comments ${b[1]} -baseline-asks ${b[2]}"
  fi
  claim=${COPY_MAX_MULTIPLE:-$(state '.postgres.claim_multiple // empty')}
  [ -z "$claim" ] || flags+=" -max-multiple $claim"
  printf '%s\n' "$flags"
}

# copy_step NAME STARTED: the step NAME's start and end (now) appended to COPY_STEPS.
copy_step() {
  # shellcheck disable=SC2016 # $n, $a and $b are jq's variables
  COPY_STEPS=$(jq -c --arg n "$1" --arg a "$2" --arg b "$(utc_ms)" '. + [{step: $n, started_at: $a, ended_at: $b}]' <<<"$COPY_STEPS") ||
    die "copy: recording the times of the step $1 failed"
}

# copy_run MULTIPLE BASELINES PRIVATE RESUME SNAPSHOT BUILD_START [WRITE_FROM WRITE_TO]: the steps
# of cluster.sh copy. MULTIPLE 0 lets the copy choose the multiple from the three counts BASELINES
# ("documents comments asks"). SNAPSHOT and BUILD_START are the snapshot time and the build's start
# (the database's creation) of a source no restore loaded (a seed, or a database outside the pod),
# each empty for a restored dump, whose own record the copy reads; BUILD_START is empty for a seed
# too, whose build starts at its snapshot. A refused guard (step 1) ends it before any Dispatch is
# scaled above 0. tenfold supplies the mix's write-target bounds; standalone copy keeps loadgen's
# default window.
copy_run() {
  local private=$3 resume=$4 snapshot=$5 build_start=$6 rc=0 script tail write_targets="" source_flags="" started
  COPY_MULTIPLE=$1 COPY_BASELINES=$2
  [ -z "${7:-}" ] || write_targets=" -write-targets-from $7 -write-targets-to $8"
  [ -z "$snapshot" ] || source_flags+=" -recovery-point $snapshot"
  [ -z "$build_start" ] || source_flags+=" -build-start $build_start"
  copy_load_state
  ensure_daemons
  put_loadgen
  # shellcheck disable=SC2016 # $s, $b and $m are jq variables
  state_set '.copy = {snapshot: (if $s == "" then null else $s end), build_start: (if $b == "" then null else $b end), multiple: ($m | tonumber)}' \
    --arg s "$snapshot" --arg b "$build_start" --arg m "$COPY_MULTIPLE"

  # Step 1: the guard on the run's database (again, since copy may run in a later shell than up),
  # before anything opens it for a write. The copy's Dispatch is at zero from here to step 4: the
  # ranking copy is a file copy, which Postgres makes of a database no session is connected to, and
  # the multiply's writers take no owner lock, since no server may serve the copy while they run
  # (api's item_writer_census_test.go, copyScratchException).
  copy_guard copy ", so no Dispatch was scaled above 0; its message is above"
  dispatch_stop

  # Step 2: the source's ranking, through a Dispatch of the head's image on the ranking copy: make
  # it, guard it, run the build's migrate step on it (for a build whose image carries it), apply
  # dispatch-rank, wait until it serves, rank, then scale it to 0, delete it and drop the ranking
  # copy, whose disk the multiply needs.
  if "$resume" && copy_rank_clone_done; then
    note "copy --resume: the source's ranking is already in the step directory ($COPY_DIR), so step 2 is skipped"
  else
    started=$(utc_ms)
    note "copy: making the ranking copy $COPY_RANK_DB of the source (loadgen copy -make-rank-copy)"
    copy_detached copy-rank-make 14400 "loadgen copy -make-rank-copy" "$(copy_script copy-rank-make dispatch -make-rank-copy "")"
    copy_guard copy ", so dispatch-rank was not applied; its message is above" "$COPY_RANK_DB"
    note "copy: ranking the source through dispatch-rank (loadgen copy -rank -rank-side clone)"
    if [ "$(state '.migrate_step // false')" = true ] && [ "$(state '.migrate_job != false')" = true ]; then
      migrate_job_run "${P}dispatch-rank" "${RANK_VALUES[@]:1}" || die "copy: $MIGRATE_ERROR"
    fi
    apply_dispatch_rank
    scale_to "${P}dispatch-rank" 1
    script=$(copy_script rank-clone "$COPY_RANK_DB" "-rank -rank-side clone" "-server http://${P}dispatch-rank.$NS.svc:8766 -out $COPY_DIR && touch $COPY_DIR/rank-clone.done")
    runner_exec -t 7200 sh -c "$script" sh || rc=$?
    ((rc == 0)) || die "copy: ranking the source failed (exit $rc); dispatch-rank's logs say why"
    scale_to "${P}dispatch-rank" 0
    delete_dispatch_rank
    copy_detached copy-rank-drop 3600 "loadgen copy -drop-rank-copy" "$(copy_script copy-rank-drop dispatch -drop-rank-copy "")"
    copy_step ranking "$started"
  fi

  # Step 3: the multiply, on the copy, at the run's multiple or the one the copy chooses, with
  # -private-projects, resumable: -copy-id is the run id, stable across shells, so a resumed copy
  # finds its rows of public.loadtest_copy_progress.
  note "copy: multiplying the copy ($(copy_multiple_flags), -private-projects $private)"
  tail="$(copy_multiple_flags) -private-projects $private -out $COPY_DIR -copy-id $RUN$source_flags$write_targets"
  started=$(utc_ms)
  copy_detached copy-multiply 86400 "the multiply (loadgen copy)" "$(copy_script copy-multiply dispatch "" "$tail")"
  copy_step multiply "$started"

  # Step 4: start the copy's Dispatch (its migrate step first, for a build whose image carries it),
  # wait until it serves, then write the probe projects and run seed-finish.
  github_fake_start
  COPY_DISPATCH_STARTED=$(utc_ms)
  dispatch_start
  ci_revisions_seed_run
  note "copy: writing the probe projects through the copy's Dispatch (loadgen copy -probe-projects)"
  script=$(copy_script copy-probe dispatch -probe-projects "-server http://${P}dispatch.$NS.svc:8766 -out $COPY_DIR")
  started=$(utc_ms)
  copy_detached copy-probe 5400 "loadgen copy -probe-projects" "$script"
  copy_step probe "$started"
  note "copy: finishing the seed on the copy (loadgen seed-finish)"
  COPY_SEED_FINISH_STARTED=$(utc_ms)
  copy_detached copy-seed-finish "$SEED_FINISH_JOB_SECONDS" "loadgen seed-finish" "$(seed_finish_script copy-seed-finish)"
  COPY_SEED_FINISH_ENDED=$(utc_ms)

  # Step 5: the copy's ranking, through the copy's Dispatch. copy.json is then complete, and ready
  # unless the build goes on (COPY_DEFER_READY).
  note "copy: ranking the copy through the copy's Dispatch (loadgen copy -rank -rank-side copy${COPY_DEFER_READY:+ -defer-ready})"
  script=$(copy_script copy-rank-copy dispatch "-rank -rank-side copy${COPY_DEFER_READY:+ -defer-ready}" "-server http://${P}dispatch.$NS.svc:8766 -out $COPY_DIR")
  copy_detached copy-rank-copy 5400 "loadgen copy -rank -rank-side copy" "$script"
  note "copy done: copy.json, census-<snapshot>.md and the two rankings are in the runner pod at $COPY_DIR; replay-mix's replay_collect and replay_judge (loadgen job-files) write them to the Job's log (the Job has no Dispatch credential to upload them)"
}

# loadgen_mints BIN: die, naming BIN, when its oidc-mint -h lists no -sub <subject>=<file>. up runs
# it before the lock on the loadgen it will run: once the lock is taken up mints the copy's token
# issuer with that loadgen (mint_identity), and one from before oidc-mint would stop up there, with
# the lock taken and the namespace's objects to remove.
loadgen_mints() {
  local help
  help=$("$1" oidc-mint -h 2>&1 || true)
  [[ $help == *"-sub <subject>=<file>"* ]] ||
    die "up: the loadgen up would run ($1) answers no 'oidc-mint -sub <subject>=<file>', which mints the copy's token issuer once the lock is taken; give a loadgen built from a tree that has loadgen oidc-mint"
}

# mint_identity: the copy's own token issuer and Dispatch's token of it (Dispatch's identity at the
# copy's listener, above), from loadgen oidc-mint, into state.json: the key's public half, which
# oidc-mint prints, under oidc_key, and Dispatch's token, which it writes to the file of mode 600
# its -sub names (<subject>=<file>), under secrets.account_token. jq reads the token from that file
# (--rawfile), never as an argument, and the file is removed once read.
mint_identity() {
  local token service_token key
  token=$(umask 077 && mktemp "$RUN_DIR/tmp/account-token.XXXXXX") || die "up: making a file for Dispatch's minted token failed"
  service_token=$(umask 077 && mktemp "$RUN_DIR/tmp/service-token.XXXXXX") || die "up: making a file for the replay's service token failed"
  if ! key=$(loadgen_local oidc-mint -issuer "$(state .oidc_issuer)" -audience "$ACCOUNT_TOKEN_AUDIENCE" \
    -lifetime "$ACCOUNT_TOKEN_LIFETIME" -sub "system:serviceaccount:$NS:default=$token" \
    -sub "system:serviceaccount:$NS:loadgen-replay=$service_token") ||
    ! jq -e '[.kid, .x, .y] | all(type == "string")' <<<"$key" >/dev/null 2>&1; then
    rm -f -- "$token" "$service_token"
    die "up: loadgen oidc-mint failed, so the copy has no token issuer for its listener"
  fi
  # shellcheck disable=SC2016 # $key, $t and $s are jq's variables
  state_set '.oidc_key = ($key | {kid, x, y}) | .secrets.account_token = $t | .secrets.service_token = $s' \
    --argjson key "$key" --rawfile t "$token" --rawfile s "$service_token"
  rm -f -- "$token" "$service_token"
  valid b64url256 "$(state '.oidc_key.kid // empty')" && valid b64url256 "$(state '.oidc_key.x // empty')" &&
    valid b64url256 "$(state '.oidc_key.y // empty')" && valid jwt "$(state '.secrets.account_token // empty')" ||
    die "up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
  note "minted the copy's token issuer $(state .oidc_issuer) (key $(state .oidc_key.kid)) and Dispatch's token of it for system:serviceaccount:$NS:default, audience $ACCOUNT_TOKEN_AUDIENCE, living $ACCOUNT_TOKEN_LIFETIME"
}

# IDENTITY_PROBE_SCRIPT: what check_dispatch_identity runs in Dispatch's container, under its sh: a
# send marked with the role -identity-probe, which no claim can name (internal/roles Valid), and
# naming no target, on the token ENVOY_ACCOUNT_TOKEN_FILE names, to the listener ENVOY_URL names.
# It prints the answer's body and then, on a line of its own, its status. The bearer reaches curl
# on its standard input from printf, a shell builtin, so the token is on no command line.
# shellcheck disable=SC2016 # expanded by the pod's sh
IDENTITY_PROBE_SCRIPT='printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" |
  curl -sS --max-time 10 -H @- -H "Content-Type: application/json" \
    --data "{\"message\":\"identity probe\",\"role\":\"-identity-probe\"}" \
    -w "\n%{http_code}" "$ENVOY_URL/v1/messages/send"'

# check_dispatch_identity: the listener admits Dispatch's token, and takes a send's role mark from
# it, which the replay's role-routed issues need. Dispatch's pod sends IDENTITY_PROBE_SCRIPT's send,
# and every answer it can get is a refusal, so nothing is written. A token the listener did not
# verify is a 401 before anything is read. A listener that takes role marks (cmd/listener
# refuseRoleMark, main's #4387 on) then refuses another principal's mark 403 and, only once it has
# taken the mark from Dispatch's principal, the role's name 400, naming the field role. A build
# from before role marks reads no mark: it refuses the missing target 400, naming target_session,
# which says it admitted the token and neither takes nor refuses the mark. A 503 is a listener
# still starting (its readiness probe passes on /healthz's "starting", before /v1 serves) or one
# that cannot read its issuer, so the send is made again every 3 s for IDENTITY_CHECK_SECONDS
# before it counts. A listener whose Deployment names no ENVOY_DISPATCH_PRINCIPAL takes a send's
# source dispatch from no one, so it refuses every send Dispatch makes, and Dispatch sends no direct
# message through its send route (a message to a session that no store of the listener knows still
# goes, since Dispatch publishes it on the session's subject itself, queueForUnknownSession): up
# stops there, naming the setting and why, and makes no send.
IDENTITY_CHECK_SECONDS=120
check_dispatch_identity() {
  local principal pod answer status body ran deadline=$(($(now) + IDENTITY_CHECK_SECONDS))
  principal=$(kube get deployment "${P}listener" -o 'jsonpath={.spec.template.spec.containers[0].env[?(@.name=="ENVOY_DISPATCH_PRINCIPAL")].value}') ||
    die "reading the listener's ENVOY_DISPATCH_PRINCIPAL (kubectl get deployment ${P}listener) failed"
  [ -n "$principal" ] ||
    die "the listener names no ENVOY_DISPATCH_PRINCIPAL (kubectl -n $NS get deployment ${P}listener), so it takes a send's source dispatch from no one: it refuses every send Dispatch makes, and Dispatch sends no direct message through its send route (a message to a session no store of the listener knows still goes, as Dispatch publishes it itself). manifests/listener.yaml sets it to Dispatch's principal"
  pod=$(find_pod dispatch) && [ -n "$pod" ] || die "found no running Dispatch pod to check Dispatch's identity at the listener from"
  # A send that did not run (an API server error, kubectl's own time-out, curl's exit 7 or 28)
  # wrote nothing, so it is made again every 3 s until the deadline, as a 503 is.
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
    die "the listener does not take a send's role mark from Dispatch's token: a send marked with the role -identity-probe, which no claim can name, on the token Dispatch's ENVOY_ACCOUNT_TOKEN_FILE holds was answered $status $body. A 400 naming the role means the mark was taken from $principal, and one naming target_session a listener that admitted the token and reads no mark; a 401 is a token the listener did not verify against $(state .oidc_issuer), a 403 another principal, and a 503 for all of $IDENTITY_CHECK_SECONDS s a listener still starting or one that cannot read its issuer. The replay's role-routed issues need it; kubectl -n $NS logs deployment/listener says why"
  fi
}

elapsed_since() { awk -v a="$1" -v b="$EPOCHREALTIME" 'BEGIN { printf "%.1f", b - a }'; }

# reset_copy RECORD [TEMPLATE]: the reset before every step from TEMPLATE (default
# dispatch_seed), its times and replicas into RECORD. From the replay's template, the new
# database's loadgen replay-checksum is read before Dispatch starts, into RECORD's checksum.
reset_copy() {
  local record=$1 template=${2:-dispatch_seed} started t0 kv checksum=null
  started=$(utc_now) t0=$EPOCHREALTIME
  if ! db_exists "$template"; then
    [ "$template" = "$REPLAY_TEMPLATE" ] && die "the copy's Postgres has no template database $template; cluster.sh replay-prepare first"
    die "the copy's Postgres has no template database $template; cluster.sh seed first"
  fi
  stop_copy
  psql_write postgres 'drop database if exists dispatch with (force)' >/dev/null || die "drop database dispatch failed"
  psql_write postgres "create database dispatch template $template" >/dev/null || die "create database dispatch from $template failed"
  if [ "$template" = "$REPLAY_TEMPLATE" ]; then
    checksum=$(replay_checksum dispatch) || die "loadgen replay-checksum of database dispatch failed"
  fi
  # The nats-box pod, looked up once for the reset's NATS calls; a failed lookup leaves each call to
  # look it up and say why.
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
}

# ---- the runner -----------------------------------------------------------------------------------

# runner_exec [-t SECONDS] [-i] ARGS: ARGS in the runner pod's runner container, for a call that
# writes, kills or removes something there (a job started or stopped, a step's files removed,
# the replay's bundle streamed in), guarded by the lock (copy_exec).
runner_exec() { copy_exec "$RUNNER_POD" runner "the runner pod" "$@"; }

# cp_source FILE: the file a kubectl cp of FILE should copy. kubectl cp copies a symlink as a
# symlink, and run-job's ConfigMap mounts each file (a --mix, a --reuse-copy) as a link into the
# mount's ..data directory, which the pod copied to does not hold, so a link is copied as its target.
cp_source() {
  if [ -L "$1" ]; then readlink -f -- "$1"; else printf '%s\n' "$1"; fi
}

# runner_put FILE DEST: FILE copied into the runner as DEST. A kubectl cp is no exec, so this is
# the one copy into the runner and it reads the lock itself: a command never overwrites the files
# of the run the runner pod belongs to now.
runner_put() {
  local src
  copy_is_ours "the runner pod" || die "refusing to copy $1 into the runner: the lock does not give this run that pod (above)"
  src=$(cp_source "$1") || die "could not resolve the link $1 to copy into the runner"
  kube cp "$src" "$RUNNER_POD:$2" -c runner >/dev/null || die "kubectl cp of $1 into the runner failed"
}

# runner_has FILE DEST TEST: the runner's DEST passes `test TEST DEST` and has FILE's sha256. /work
# lasts as long as the runner pod, so a file that an earlier command put there need not be copied
# again.
runner_has() {
  local got
  # shellcheck disable=SC2016 # expanded by the runner's sh
  got=$(kube_read exec "$RUNNER_POD" -c runner -- sh -c 'test "$1" "$2" && sha256sum "$2"' sh "$3" "$2" 2>/dev/null) || return 1
  [ "${got%% *}" = "$(sha256_of "$1")" ]
}

# put_executable FILE DEST: FILE into the runner as DEST, executable, unless the runner holds it
# (runner_has: only when its sha256 differs there).
put_executable() {
  if runner_has "$1" "$2" -x; then return 0; fi
  runner_put "$1" "$2"
  runner_exec chmod 755 "$2" || die "chmod of $2 in the runner failed"
}

# put_loadgen: the run's loadgen into the runner as /work/loadgen (put_executable).
put_loadgen() { put_executable "$LOADGEN" /work/loadgen; }

# runner_start [-c DIR | -C DIR | -k DIR | -t DIR | -i DIR | -w DIR | -b DIR | -l DIR] NAME CMD...: CMD detached in the runner pod, its output in
# /work/logs/NAME.log, its pid in NAME.pid and its exit status in NAME.rc. It goes through
# runner_exec, so no job of this run is started in a runner pod the lock gives another run. With
# -c, the copy's three credentials go to the runner on the exec's standard input and are written
# into DIR, the JOB_SECRETS endpoints gave CMD's -…-file flags, before CMD starts
# (RUNNER_CREDENTIALS); with -C, the two API tokens go on standard input and the run's database's
# DSN is composed into DIR/pg-url from the runner's secretKeyRef env instead (REPLAY_RUN_CREDENTIALS,
# replay-mix's loadgen run and pg-statements); with -k, the run's stub embedder key goes on standard
# input into DIR/stub-embed-key (STUB_EMBED_CREDENTIALS, replay-mix's stub embedder); with -t, the
# run's stub-chat token into DIR/stub-chat-token (STUB_CHAT_CREDENTIALS, up's answerer stand-in);
# with -i, the run's sign-in client secret into DIR/sign-in-client-secret
# (STUB_IDENTITY_CREDENTIALS, up's sign-in stand-in); with -w, the listener's GitHub webhook secret
# into DIR/github-webhook-secret (WEBHOOK_SECRET_CREDENTIALS, replay-mix's webhook sender); with -b,
# the run's stub-broker token into DIR/stub-broker-token (STUB_BROKER_CREDENTIALS, up's secrets
# broker stand-in); with -l, the run's Legion bearers into DIR/stub-legion-tokens
# (STUB_LEGION_CREDENTIALS, replay-mix's Legion daemons' stand-in).
# The shell that waits on CMD removes DIR
# once CMD has ended, whatever ended it (a SIGTERM or SIGKILL runner_stop sends goes to CMD alone),
# and on a HUP or TERM of its own (RUNNER_SECRETS_CLEANUP; it ignores INT, as a background job), so
# no credential outlives the job that read it. A job started without -c, -C, -k, -t, -i, -w, -b or -l is given none.
runner_start() {
  local input="" stdin=() creds="" on_exit="" dir="" name
  if [ "$1" = -c ] || [ "$1" = -C ] || [ "$1" = -k ] || [ "$1" = -t ] || [ "$1" = -i ] || [ "$1" = -w ] || [ "$1" = -b ] || [ "$1" = -l ]; then
    dir=$2
    [[ $dir =~ ^/work/secrets/[A-Za-z0-9._-]+$ ]] || die "runner_start $1: '$dir' is no directory endpoints gave"
    case $1 in
      -C)
        input=$(replay_api_tokens) || die "reading the copy's API tokens from $STATE failed"
        creds="$REPLAY_RUN_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      -k)
        input=$(state .secrets.stub_embed_key) || die "reading the run's stub embedder key from $STATE failed"
        creds="$STUB_EMBED_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      -t)
        input=$(state .secrets.stub_chat_token) || die "reading the run's stub-chat token from $STATE failed"
        creds="$STUB_CHAT_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      -i)
        input=$(state .secrets.sign_in_client_secret) || die "reading the run's sign-in client secret from $STATE failed"
        creds="$STUB_IDENTITY_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      -w)
        input=$(state .secrets.github_webhook_secret) || die "reading the listener's GitHub webhook secret from $STATE failed"
        creds="$WEBHOOK_SECRET_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      -b)
        input=$(state .secrets.stub_broker_token) || die "reading the run's stub-broker token from $STATE failed"
        creds="$STUB_BROKER_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      -l)
        input=$(state '.secrets.stub_legion_tokens | tojson') || die "reading the run's Legion bearers from $STATE failed"
        creds="$STUB_LEGION_CREDENTIALS; trap - HUP INT TERM; "
        ;;
      *)
        input=$(credentials) || die "reading the copy's credentials from $STATE failed"
        creds="$RUNNER_CREDENTIALS; trap - HUP INT TERM; "
        ;;
    esac
    shift 2
    # The sh's own signal trap of the credentials script is reset before the job starts, so the sh
    # that returns once the job is started leaves its directory to the job's own shell.
    stdin=(-i) on_exit=$RUNNER_SECRETS_CLEANUP
  fi
  name=$1
  shift
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec "${stdin[@]}" sh -c 'name=$1; shift; secrets='"'$dir'"'; mkdir -p /work/logs; rm -f "/work/logs/$name.rc"; '"$creds"'
    ( '"$on_exit"'cd /work || exit 1; "$@" >"/work/logs/$name.log" 2>&1 & child=$!; echo "$child" >"/work/logs/$name.pid"; wait "$child"; echo "$?" >"/work/logs/$name.rc" ) </dev/null >/dev/null 2>&1 &' \
    sh "$name" "$@" <<<"$input" || die "$name was not started in the runner pod of $NS"
}

# runner_stop NAME [SIGNAL]: the runner job NAME sent SIGNAL (default TERM) in the runner pod,
# by the pid it recorded, so a job that ends on it (loadgen drains, browsertype writes its
# summary) does. The runner pod carries the same name in every run, so the lock is what says
# whose that job is: this reads it once (copy_is_ours) and answers in four terms, which is the
# whole of what a caller may learn here:
#
#   0  the lock named this run and kubectl sent the signal. A job that had ended already is no
#      failure: whatever the kill does, the runner's sh exits 0.
#   1  the lock names another run, so nothing was sent.
#   2  no read of the lock answered, so nothing was sent.
#   3  the lock named this run and kubectl itself failed, so nothing reached the job.
#
# That one read is the whole guard, and the kill is the same command's next kubectl call: a
# second read of its own could fail where the first answered and leave the job running.
# typing_stop reads any non-zero as "stopped nothing" and writes no record of a job it never
# stopped. The two callers that come back -- the disk watcher and the wait at its deadline --
# tell the three apart: a lock that gave the job away ends them, a lock no read answered has
# them read again at the next poll, and a kubectl that failed has them try the stop again,
# which the wait bounds (RUNNER_STOP_GRACE_SECONDS) and pg_disk_watch_stop ends.
runner_stop() {
  local guard=0
  copy_is_ours "the runner job $1 in the runner pod" || guard=$?
  ((guard == 0)) || return "$guard"
  # The signal is this shell's, everything else the runner's sh expands.
  kube_for 300 exec "$RUNNER_POD" -c runner -- \
    sh -c "pid=\$(cat \"/work/logs/\$1.pid\" 2>/dev/null); kill -${2:-TERM} \"\$pid\" 2>/dev/null; exit 0" sh "$1" >/dev/null ||
    return 3
}

# runner_wait NAME SECONDS [LOG_DIR [PID START]]: NAME's exit status once it has one; past SECONDS
# it stops NAME and prints "timeout". Its log is copied to LOG_DIR (default the run's logs/).
#
# PID and START are the step shell's pid and its start time (proc_start), which run_in_runner
# passes and every other caller (seed, seed-refs, seed-finish and typing_stop) leaves out;
# without them the wait is what it was. A step's wait runs in a command substitution, a subshell
# of its own that a SIGKILL of the step shell (an OOM, an interrupted worker turn) does not
# reach, so an abandoned one polled on and at its deadline TERMed the pid /work/logs/NAME.pid
# holds in whatever pod is named runner. With PID and START each poll ends the wait, printing no
# exit status and stopping nothing, once step_gone says that shell is gone, which step_gone
# explains. It ends non-zero then, so the step shell that reads its output (rc=$(runner_wait
# ...)) ends there under errexit instead of taking the empty output for the job's exit status: a
# step whose shell was killed has no reader left.
#
# Every poll reads NAME's .rc, so a recorded exit status ends the wait whatever else is going
# on. The stop at the deadline is this run's only while the lock says so, so the wait stops the
# job through runner_stop: the lock read once at that poll, the signal sent on that one answer,
# and that answer back in the lock's own terms. A lock that names another run (1) ends the wait
# non-zero, stopping nothing, whether or not the caller passed a pid: a step whose run the lock
# no longer names has nothing left to measure. A lock no read answered (2) ends nothing: the
# wait says so, stops no job at that poll and tries the stop again at the next one, where a read
# that answers decides it, for as long as that takes -- an API server no read of the lock
# reaches blocks every run of this harness anyway.
#
# A TERM that left this pod (0) does not end the wait either: it keeps polling NAME's .rc and prints
# timeout only once the job has recorded an exit status, so a step never goes on to its after-work
# with its own load still running. RUNNER_STOP_GRACE_SECONDS bounds each step of that stop -- the
# TERM, the SIGKILL and the exit status after it -- and with them the whole wait past the deadline;
# only a lock no read answered (2 above) has it try again without a bound. A job that has recorded
# nothing a grace after the TERM is sent one SIGKILL (the lock read once more first, the same way),
# which the runner's sh wrapper answers with the job's .rc, and the wait goes on polling for it. A
# kubectl that cannot reach the runner pod at all (3: an exec into a pod that has gone answers
# "cannot exec into a container in a completed pod") is tried again at every poll. Each stop gets
# one grace from when it fell due: the wait ends non-zero once a grace has passed since the deadline
# with no TERM delivered, since the SIGKILL fell due (a grace after the TERM) with no SIGKILL
# delivered, or since the SIGKILL with no exit status read. Each of those ends names the runner pod
# and gives no exit status, so the step shell reading this output ends there under errexit: its EXIT
# trap stops the disk watcher and the browser typing, the step command exits, and with no command of
# the run alive the heartbeat stops renewing the lock at its next pass -- rather than a step polling
# on for an exit status nothing is left to record.
runner_wait() {
  local name=$1 deadline log_dir=${3:-$RUN_DIR/logs} pid=${4:-} start=${5:-} rc guard NOW
  timer_now "wait $name start"
  deadline=$((NOW + $2))
  # signal is the stop that falls due next (TERM, then KILL, then none once both left this pod),
  # and due is when it falls due: the deadline for the TERM, a grace after the TERM left for the
  # KILL. Each signal gets one grace from due before the wait gives up on it. Once both have left
  # this pod, due is the end itself: a grace after the KILL, when the wait gives up on the exit
  # status.
  local signal=TERM due=$deadline sent=0
  while :; do
    if [ -n "$pid" ] && step_gone "$pid" "$start"; then
      note "job $name: the step that started this wait is gone; the wait ends, stopping no job"
      return 1
    fi
    if rc=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$name.rc" 2>/dev/null) && [[ $rc =~ ^[0-9]+$ ]]; then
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
  kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$name.log" >"$log_dir/$name.log" 2>/dev/null || true
  printf '%s\n' "$rc"
}

# commit_source FLAG COMMIT PATH WHY: refuse a --FLAG commit that this checkout's git store (which
# `jj git fetch` fills) does not hold, or whose tree has no PATH (a file or a directory), naming
# it; WHY says what a tree without PATH lacks.
commit_source() {
  command -v git >/dev/null || die "up: --$1 needs git on PATH"
  git -C "$REPO_DIR" cat-file -e "$2^{commit}" 2>/dev/null ||
    die "up: --$1 $2 is not a commit in this checkout's git store ($REPO_DIR); fetch it (jj git fetch) or name another"
  git -C "$REPO_DIR" cat-file -e "$2:$3" 2>/dev/null ||
    die "up: --$1 $2 has no $3, $4; name a commit that has it"
}

# tree_has COMMIT PATH: COMMIT's tree in this checkout's git store holds PATH.
tree_has() { git -C "$REPO_DIR" cat-file -e "$1:$2" 2>/dev/null; }

# prebuilt_valid VAR CMD: die, naming VAR and CMD, when VAR is set and names no executable regular
# file (Prebuilt binaries, above); nothing when it is unset.
prebuilt_valid() {
  local path=${!1:-}
  [ -z "$path" ] || { [ -f "$path" ] && [ -x "$path" ]; } ||
    die "$2: $1='$path' names no executable file; build the binary first, or unset $1 to build it here"
}

# build_at_commit COMMIT PACKAGE OUT [SOURCE]: a static binary of COMMIT's Go package PACKAGE (a
# path under packages/envoy, as ./cmd/dispatch) at OUT (an absolute path): `git archive` of this
# checkout's git store unpacked in a scratch directory beside OUT, with SOURCE's stored-order
# command added to that scratch copy when SOURCE is given (stored_order_overlay), built there
# outside any workspace, then the scratch directory removed. It builds the stored-order checker
# and browser typing's browsertype. The overlay's and go's errors go to standard error.
build_at_commit() {
  local commit=$1 pkg=$2 out=$3 source=${4:-} src rc=0
  src=$(mktemp -d "${out%/*}/.build-src.XXXXXX") || return 1
  { git -C "$REPO_DIR" archive "$commit" packages/envoy | tar -C "$src" -xf - &&
    { [ -z "$source" ] || stored_order_overlay "$src" "$commit" "$source"; } &&
    (cd -- "$src/packages/envoy" && CGO_ENABLED=0 GOWORK=off go build -buildvcs=false -o "$out" "$pkg"); } || rc=$?
  rm -rf -- "$src"
  return "$rc"
}

# stored_order_entry SOURCE: the stored-order entry of SOURCE's subcommand table
# (STORED_ORDER_REGISTRY), from its line that starts `<tab>{"stored-order", func(` through the
# first `<tab>}},` line after it. Fails when the table holds no such entry, or more than one.
stored_order_entry() {
  local table
  table=$(git -C "$REPO_DIR" cat-file -p "$1:$STORED_ORDER_REGISTRY" 2>/dev/null) || return 1
  awk '/^\t\{"stored-order", func\(/ { n++; on = 1 } on { print } on && $0 == "\t}}," { on = 0; closed++ }
    END { exit !(n == 1 && closed == 1) }' <<<"$table"
}

# stored_order_register FILE ENTRY COMMIT: ENTRY (stored_order_entry's) inserted into FILE, the
# scratch copy of dispatch commit COMMIT's STORED_ORDER_REGISTRY, on the line after the table's
# opener STORED_ORDER_ANCHOR, in place. Refuses, saying why on standard error, a FILE that is
# missing, that holds the opener on other than exactly one line, or that registers stored-order
# already, and checks that the result registers it on exactly one line.
stored_order_register() {
  local file=$1 entry=$2 commit=$3 n opener=$'^\t{"stored-order", func('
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
  if grep -q -- "$opener" "$file"; then
    printf "the overlay: dispatch commit %s's %s registers stored-order already\n" "$commit" "$STORED_ORDER_REGISTRY" >&2
    return 1
  fi
  ENTRY=$entry awk -v anchor="$STORED_ORDER_ANCHOR" '{ print } $0 == anchor { print ENVIRON["ENTRY"] }' "$file" >"$file.tmp" &&
    mv -- "$file.tmp" "$file" || return 1
  n=$(grep -c -- "$opener" "$file") || true
  if ((n != 1)); then
    printf "the overlay: dispatch commit %s's %s registers stored-order on %s lines after the edit, not 1\n" "$commit" "$STORED_ORDER_REGISTRY" "$n" >&2
    return 1
  fi
}

# stored_order_overlay DIR COMMIT SOURCE: SOURCE's stored-order command added to DIR, the scratch
# copy of dispatch commit COMMIT's archive: STORED_ORDER_FILES copied from SOURCE's tree, and
# SOURCE's stored-order entry registered in DIR's STORED_ORDER_REGISTRY (stored_order_register).
# Refuses, saying why on standard error, a SOURCE without the entry and a registry without the
# anchor.
stored_order_overlay() {
  local dir=$1 commit=$2 source=$3 entry
  if ! entry=$(stored_order_entry "$source"); then
    printf "the overlay: source commit %s's %s holds no single stored-order entry to register\n" "$source" "$STORED_ORDER_REGISTRY" >&2
    return 1
  fi
  if ! git -C "$REPO_DIR" archive "$source" "${STORED_ORDER_FILES[@]}" | tar -C "$dir" -xf -; then
    printf 'the overlay: git archive of %s from source commit %s failed\n' "${STORED_ORDER_FILES[*]}" "$source" >&2
    return 1
  fi
  stored_order_register "$dir/$STORED_ORDER_REGISTRY" "$entry" "$commit"
}

# stored_order_args COMMIT SOURCE CHECKER: refuse, before up creates anything, stored-order
# flags from which up cannot build a checker for dispatch commit COMMIT: COMMIT not in this
# checkout's git store; with CHECKER (--stored-order-checker-commit), a SOURCE too, CHECKER not
# 40 hex, COMMIT itself, or not a commit whose tree has the command; a COMMIT tree with the
# command and a SOURCE; a COMMIT tree without it and no SOURCE, or a SOURCE that is not 40 hex or
# whose tree lacks STORED_ORDER_FILES or a stored-order entry in STORED_ORDER_REGISTRY.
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
      die "up: --stored-order-source $source's $STORED_ORDER_REGISTRY holds no single stored-order entry (a line starting {\"stored-order\", func( and the }}, that closes it); name a commit that registers the command"
  fi
}

# stored_order_build COMMIT SOURCE CHECKER: the stored-order checker, a static envoy-dispatch, at
# CHECKER_TMP/envoy-dispatch (a scratch directory in CLUSTER_ROOT, since the run directory does
# not exist yet), and its state.json stored_order object in STORED_ORDER_STATE: built from
# dispatch commit COMMIT's tree, with SOURCE's overlay when SOURCE is given, or wholly from
# CHECKER when it is given, after a warning that its renderer may differ from Dispatch's
# (renderer_matches false). stored_order_args checked the flags. Dies, before up creates
# anything, when it does not build, after the overlay's and go's whole output: naming the dispatch
# commit, the source commit (or none), the checker commit when given, and the first error.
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

# checker_tmp_remove: up's scratch directory for the checker removed (an exit trap's part).
checker_tmp_remove() {
  [ -z "$CHECKER_TMP" ] || rm -rf -- "$CHECKER_TMP"
  CHECKER_TMP=""
}

# ---- the stored-order check -----------------------------------------------------------------------

# The runner's script: DATABASE_URL from its standard input, so the password is on no command line
# and in no file, then stored-order since $2 with the flags after it (a --artifact of each typed
# document, or none for the run over every document), bounded at $1 seconds (timeout's exit
# status 124).
# shellcheck disable=SC2016 # expanded by the runner's sh
STORED_ORDER_SCRIPT='IFS= read -r DATABASE_URL; export DATABASE_URL; seconds=$1; since=$2; shift 2; exec timeout "$seconds" /work/envoy-dispatch stored-order --since "$since" "$@"'

# stored_order_summary TXT CHECKER EXIT SINCE: stored-order.json from the command's output TXT:
# the checker's fields (CHECKER, the JSON object stored_order_checker gives: dispatch_commit,
# built_from, overlay_source, overlay_files, registration, renderer_matches, sha256), its exit
# status (null when it did not run), --since (null when none), and the counts of the last summary
# line (`stored-order: documents=N clean=N mismatched=N refused=N failed=N`, which INFRA-707's
# checker from eb0fe0be on ends with ` unchecked=N`, a document it compared no update and no version
# of), each null when there is no such line or the command timed out (exit 124), never 0; unchecked
# is null too for a line without it.
stored_order_summary() {
  jq -Rn --argjson checker "$2" --argjson exit "${3:-null}" --arg since "$4" '
    ([inputs | capture("^stored-order: documents=(?<documents>[0-9]+) clean=(?<clean>[0-9]+) mismatched=(?<mismatched>[0-9]+) refused=(?<refused>[0-9]+) failed=(?<failed>[0-9]+)( unchecked=(?<unchecked>[0-9]+))?$")] | last) as $s
    | $checker + {exit: $exit, since: (if $since == "" then null else $since end)}
      + (if $s == null or $exit == 124 then {documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null}
        else $s | map_values(if . == null or . == "" then null else tonumber end) end)' <"$1"
}

# stored_order_checker: state.json's stored_order (the run's checker, stored_order_build) as one
# line of JSON, its renderer_matches false when Dispatch now runs another commit than the one the
# checker was built for (a redeploy); empty when state.json records no checker.
stored_order_checker() {
  jq -c '.dispatch_commit as $running | .stored_order // empty
    | .renderer_matches = (.renderer_matches and .dispatch_commit == $running)' "$STATE"
}

# The jq function that names a checker (stored_order_checker's object) in one phrase.
# shellcheck disable=SC2016 # jq's program
STORED_ORDER_LABEL='def checker_label: if .overlay_source != null
    then "dispatch commit \(.built_from[0:12]) + INFRA-707 files of \(.overlay_source[0:12])"
  elif .built_from == .dispatch_commit then "dispatch commit \(.built_from[0:12])"
  else "checker commit \(.built_from[0:12]), not dispatch commit \(.dispatch_commit[0:12])" end
  + ", renderer_matches \(.renderer_matches)";'

# stored_order_flagged TXT: each document that stored-order's output TXT names as mismatched or
# refused, once, in the order TXT first names it: a document line with mismatches above 0 or a
# refused=, or a mismatch line (`version number=N ...`, `class update=N ...`, `pending update=N
# ...`). One line each: the artifact id, then the numbers of its mismatched versions. A document
# that failed to read (`<id> error (...)`) is not named.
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

# csv_rows FILE: the records of the CSV file FILE less its header line. A quoted field keeps its
# line breaks inside the record, and a quote inside one is two quotes, so a record ends at the
# line where the count of quotes so far is even.
csv_rows() { awk '{ q += gsub(/"/, "") } q % 2 == 0 { n++ } END { print (n > 0 ? n - 1 : 0) }' "$1"; }

# stored_order_psql SECONDS OUT DB SQL...: psql in the Postgres pod on database DB, each SQL a -c
# (a psql \copy runs there and writes to its standard output) after one that sets the session's
# statement_timeout to SECONDS, that output streamed back through kubectl exec into OUT, bounded at
# SECONDS. The statement_timeout ends a psql that the bound's kill of kubectl leaves running in the
# pod, so that none holds the template database the next reset copies. Nothing is written in the
# pod. psql's standard error goes to OUT.err, removed when psql succeeds. Returns kubectl's exit
# status (124 when the bound ran out).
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

# stored_order_failure OUT EXIT: why stored_order_psql of OUT failed, on one line: the timeout, or
# psql's first line of standard error. OUT and OUT.err are removed.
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

# stored_order_csv FILE DB SQL: one CSV of stored_order_export, whose locals out, deadline, files
# and errors it reads and sets: the \copy of SQL to stdout with a header line, on database DB,
# bounded by what is left of deadline, into OUT/FILE gzipped as OUT/FILE.gz, and its row count into
# files under FILE.gz; or, when it fails or no time is left, why into errors.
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

# stored_order_probe LABEL SUBJECT DB SQL FILE LEFT: a true-or-false presence read through
# stored_order_psql, bounded by LEFT seconds. Sets the caller's probe_answer on success; otherwise
# appends the failure to the caller's errors under LABEL and returns 1. Removes FILE after reading.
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

# stored_order_forms FILE DB: the artifact_version_forms rows of stored_order_export's id, through
# stored_order_csv, only when DB has that table. Reads out and deadline and appends probe failures
# to errors, naming FILE.gz; a table absent from DB needs no export and is no error.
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

# stored_order_export ID OUT DEADLINE SINCE TEMPLATE VERSION...: one document's rows, each psql call
# bounded by what is left of DEADLINE (epoch seconds), into OUT as gzipped CSVs (a header line,
# then every row): from the copy's database dispatch, <table>.csv.gz for each table of
# STORED_ORDER_TABLES and issue-events-in-window.csv.gz, the events of the document or of its
# issue created since SINCE (the step's window_start), by seq; version-<n>.md, the document text
# of each mismatched VERSION, byte for byte, as Dispatch's accessor reads it from a whole or a
# delta row, when the version is a document; and from database TEMPLATE, which the step was reset
# from and so holds the document as it was before the step, start-<table>.csv.gz for each table
# of STORED_ORDER_START_TABLES (none without TEMPLATE). artifact_version_forms.csv.gz and
# start-artifact_version_forms.csv.gz hold the form rows of the same versions when the respective
# database has artifact_version_forms; no start form probe or CSV without TEMPLATE. Prints one
# JSON object: artifact, files (each exported CSV's row count, by file name), versions (the
# version-<n>.md written) and, when a part failed, error (each failed part, with why).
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
    # A version's text is read through Dispatch's accessor, artifact_version_text, which answers
    # null for a file version. A database an older build migrated has no such function, and every
    # document version there is whole, so its text is its markdown.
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
    # No row for a file version; base64, so the text's bytes come back as stored. OFFSET 0 prevents
    # flattening the subquery, so the accessor runs once, not again for the null check.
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

# stored_order_evidence NAME TXT DIR SINCE: before the next reset drops the database, the rows of
# each document that stored-order's output TXT names as mismatched or refused (stored_order_flagged),
# with its issue's events since SINCE and its rows in the template database that DIR/reset.json
# names (dispatch_seed or the replay's), exported into DIR/stored-order-evidence/<artifact>/
# (stored_order_export), all within STORED_ORDER_EVIDENCE_SECONDS. Prints the JSON array of what
# was exported (stored-order.json's evidence) and one line naming the documents and each failure. A
# failure never fails the step. Nothing is uploaded: pack_tar leaves stored-order-evidence out of
# the tar parts.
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

# stored_order_run SECONDS SINCE TXT ARG...: one stored-order command in the runner, bounded at
# SECONDS, with the copy's DATABASE_URL on its standard input and the ARGs (one --artifact of each
# typed document, or none for the run over every document) after --since SINCE. Its standard
# output and error go into TXT, a timed-out run's line is appended, and its exit status is
# printed.
stored_order_run() {
  local seconds=$1 since=$2 txt=$3 rc=0
  shift 3
  printf '%s\n' "$(pg_url)" | kube_for $((seconds + 60)) exec -i "$RUNNER_POD" -c runner -- \
    sh -c "$STORED_ORDER_SCRIPT" sh "$seconds" "$since" "$@" >"$txt" 2>&1 || rc=$?
  ((rc != 124)) || printf 'stored-order: timed out after %s s (exit 124)\n' "$seconds" >>"$txt"
  printf '%s\n' "$rc"
}

# stored_order_note NAME WHAT JSON TXT WHY: one line of what a stored-order command found: the
# step, WHAT (the command, named), the checker (STORED_ORDER_LABEL), --since and the counts of the
# summary JSON, or WHY it did not run. A non-zero exit points at TXT as a correctness finding,
# never a step failure.
stored_order_note() {
  note "$(jq -r --arg name "$1" --arg what "$2" --arg txt "$4" --arg why "$5" "$STORED_ORDER_LABEL"' def n: if . == null then "null" else tostring end;
    "step \($name): \($what) (envoy-dispatch of \(checker_label)) since \(.since | n): "
    + if .exit == null then "not run: \($why)"
      else "exit \(.exit)\(if .exit == 124 then " (timed out)" else "" end), documents=\(.documents | n) clean=\(.clean | n) mismatched=\(.mismatched | n) refused=\(.refused | n) failed=\(.failed | n) unchecked=\(.unchecked | n)"
        + (if .exit == 0 then "" else "; a correctness finding, not a step failure: \($txt)" end) end' "$3")"
}

# stored_order_check NAME DIR: the stored-order check of step NAME (see the header) after its
# loadgen run, while Dispatch still runs. A step that typed (TYPING_LIST) is checked twice, both
# calls within STORED_ORDER_SECONDS: first one call with a --artifact of each typed document, into
# DIR/stored-order-typed.txt and DIR/stored-order-typed.json, so the typed documents' result
# exists even when the run over every document then times out; then that run, into
# DIR/stored-order.txt and DIR/stored-order.json (stored_order_summary with the run's checker, and
# evidence: stored_order_evidence's export of each mismatched or refused document, made here,
# before the next reset drops the database), with the bound's rest. Each call prints one line
# naming the checker and the counts. A non-zero exit is a finding, never the step's failure.
# Browser typing, when the step runs it, stops right after the last command (typing_stop). A run
# whose state.json records no checker (up builds one for every run) says so in one line and runs
# nothing.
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

# stored_order_table DIR...: <run>/STORED-ORDER.md: the checker the run's up built (state.json
# stored_order: the dispatch commit it was built for, the commit whose tree was built, the
# overlay's source commit and files, renderer_matches and the binary's sha256), then one row per
# step directory in the order given (the run's) from its stored-order.json, "not run" for a step
# without one. A count that no summary line gave is null, never 0. Renderer matches is the step's
# renderer_matches (false after a redeploy to another commit). The five Typed columns are the
# counts of the step's own typed call over its typed documents alone (stored-order-typed.json),
# none for a step that typed into no document. The Typing column is the keystroke updates browser
# typing sent during the step (browsertype.json sent, null when its output held no peer line), or
# none for a step without --typing.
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

# ---- browser typing -------------------------------------------------------------------------------

# typing_parse: a step's or a replay's --typing flags from OPT, into TYPING (1 with --typing, else
# empty), TYPING_PEERS, TYPING_RATE and TYPING_DOCS; refused, before anything is touched, when a
# value has the wrong shape, when a --typing-* flag comes without --typing, or when the run has
# no browsertype (up was given no --browsertype-commit). Called after use_run.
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

# TYPING_MIN_VERSIONS is the versions INFRA-707's acceptance 2 needs of every typed document (at
# least 100 updates and at least 10 versions checked); typing_plan_step warns under it.
TYPING_MIN_VERSIONS=10

# typing_plan_step NAME SEED_JSON SESSIONS K EVENTS WARMUP DURATION RNG_SEED [-schedule SCHEDULE]:
# a load step's typing documents, into TYPING_LIST, and their planned versions, into TYPING_PLANNED
# (an object from artifact id to count, which browsertype.json records as planned_versions). These
# are the K documents that the step's own in-window edits and uploads plan the most versions
# for, most first, from the step's own flags (the ones run_step gives loadgen run), so
# browser typing types where the agent writes land. When the K-th document has fewer than
# TYPING_MIN_VERSIONS planned versions, one warning line names the count and the step goes on.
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

# The jq program over a replay bundle's window.jsonl (typing_docs_replay): each document's agent
# writes in the sub-window, the artifact.version events that the replay sends as an edit or an
# upload (not a person's, which a browser made, and not a named version with no diff, a
# settlement), at $from <= created_at - state.json at < $to seconds; the documents of state.json
# (kind doc) that public.loadtest_replay_ids maps ($ids: "<logged id>|<local id>" lines), most writes
# first (ties by logged id), the first $k as their local ids.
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

# typing_docs_replay BUNDLE FROM_S TO_S K IDS: a replay's typing documents over the sub-window
# FROM_S to TO_S seconds after the bundle's state (TYPING_REPLAY_JQ over BUNDLE/window.jsonl and
# BUNDLE/state.json), IDS being public.loadtest_replay_ids's artifact rows as "<logged id>|<local id>"
# lines; one copy id per line.
typing_docs_replay() {
  jq -nr --slurpfile state "$1/state.json" --rawfile ids "$5" --argjson from "$2" --argjson to "$3" --argjson k "$4" \
    "$TYPING_REPLAY_JQ" "$1/window.jsonl"
}

# typing_replay_ids OUT: public.loadtest_replay_ids's artifact rows of the copy's database dispatch (the
# replay's reset copies them from dispatch_replay) into OUT, as psql -At prints them:
# "<logged id>|<local id>".
typing_replay_ids() {
  psql_at dispatch "select logged_id, local_id from public.loadtest_replay_ids where kind = 'artifact' order by logged_id" >"$1"
}

# typing_chosen NAME: refuse a typing step whose document choice (TYPING_LIST) is empty, and say
# which documents it types into.
typing_chosen() {
  ((${#TYPING_LIST[@]})) || die "step $1: --typing found no document to type into"
  note "step $1: browser typing into ${#TYPING_LIST[@]} documents (of --typing-docs $TYPING_DOCS): ${TYPING_LIST[*]}"
}

# typing_start NAME DIR SECONDS: when the step runs browser typing, browsertype detached in the
# runner as job typing-NAME, just before loadgen run (whose bound is SECONDS) starts, so its peers
# connect during the warm-up: the binary (put_executable), the document list into TYPING_DIR
# (which the step and the replay create in the runner), then browsertype for SECONDS, the
# stored-order check's bound and 600 s more, which outlasts loadgen's window, grace, the
# after-work and the check; typing_stop ends it before that. Its peers are people, not the copy's
# agent: each connects as TYPING_PERSON-<peer> in the TYPING_IDENTITY_HEADER header, so
# browsertype is given no token of the copy. A step that dies before typing_stop
# stops it on its way out (step_at_exit, the EXIT trap run_in_runner sets), so no browsertype
# types into a later step.
#
# put_executable above it may have copied nothing (the runner holds the binary already), so the
# document list's runner_put is this run's first call here that reaches the pod, and it reads
# the lock itself: a copy the lock gives another run gets neither that file nor the job, because
# runner_put dies when it is refused.
typing_start() {
  local name=$1 dir=$2 seconds=$3 docs
  [ -n "$TYPING" ] || return 0
  put_executable "$BROWSERTYPE_BIN" /work/browsertype
  docs=$RUN_DIR/tmp/typing-$name.docs
  printf '%s\n' "${TYPING_LIST[@]}" >"$docs"
  runner_put "$docs" "$TYPING_DIR/$name.docs"
  rm -f -- "$docs"
  runner_start "typing-$name" /work/browsertype -url "http://${P}dispatch.$NS.svc:8766" \
    -identity-header "$TYPING_IDENTITY_HEADER" -person "$TYPING_PERSON" \
    -artifacts-file "$TYPING_DIR/$name.docs" -peers "$TYPING_PEERS" -rate "$TYPING_RATE" \
    -duration "$((seconds + STORED_ORDER_SECONDS + 600))s" -seed 1 -protect "$TYPING_PROTECT"
  note "step $name: browsertype (commit $(state '.browsertype.commit[0:12]')) started: $TYPING_PEERS peers on each of ${#TYPING_LIST[@]} documents at $TYPING_RATE keystroke updates/s, until the stored-order check ends"
  TYPING_STEP=("$name" "$dir")
}

# typing_stop_at_exit: step_at_exit's part: typing_stop of the step typing_start started, which
# does nothing once that step has stopped its typing, and nothing at all before any step typed.
typing_stop_at_exit() {
  ((${#TYPING_STEP[@]} == 2)) || return 0
  typing_stop "${TYPING_STEP[@]}" || true
}

# typing_summary TXT EXIT: browsertype.json from browsertype's output TXT: the commit it was built
# from, the documents (TYPING_LIST), the versions a load step plans for each of them
# (TYPING_PLANNED, null for a replay), peers, rate, its exit status (null when it gave none in
# time) and the sums of its peer lines' sent, skipped and errors, each null (never 0) when TXT
# holds no peer line.
typing_summary() {
  jq -Rn --arg commit "$(state '.browsertype.commit')" --argjson exit "$2" --argjson peers "$TYPING_PEERS" \
    --argjson rate "$TYPING_RATE" --argjson planned "$TYPING_PLANNED" '
    [inputs | capture("^artifact=[^ ]+ peer=[0-9]+ sent=(?<sent>[0-9]+) skipped=(?<skipped>[0-9]+) errors=(?<errors>[0-9]+) ") | map_values(tonumber)] as $l
    | {commit: $commit, docs: $ARGS.positional, planned_versions: $planned, peers: $peers, rate: $rate, exit: $exit}
      + (if $l == [] then {sent: null, skipped: null, errors: null}
        else {sent: ($l | map(.sent) | add), skipped: ($l | map(.skipped) | add), errors: ($l | map(.errors) | add)} end)' \
    --args "${TYPING_LIST[@]}" <"$1"
}

# typing_stop NAME DIR: when the step runs browser typing and has not stopped it yet (no
# DIR/browsertype.json): SIGTERM to browsertype, then its exit status, which the wait gives it
# 120 s for and, past that, a TERM of its own and a SIGKILL after the grace, so no record of a
# typing job that still types is written (browsertype.json's exit is null then), its output
# into DIR/browsertype.txt and typing_summary into DIR/browsertype.json, the step's document
# list removed from the runner, and one line naming the sums. A peer error or a non-zero exit is
# said, never a step
# failure. Called right after the stored-order command, and again after the check (which a run
# whose state.json records no checker does not run), so it never fails.
#
# It stops, waits for and removes nothing once the lock names another run: the job typing-NAME
# and the document list under TYPING_DIR are in the pod named runner, which is that run's now, so
# runner_stop (its own read of the lock) stops nothing and this function writes no record of a job it
# never stopped. Any non-zero answer of runner_stop reads that way here -- a lock that named
# another run, a lock no read answered, and a kubectl that could not send the TERM alike leave
# a typing job this run has no exit status of. The step shell's EXIT trap comes through here (step_at_exit,
# typing_stop_at_exit), and a step ends on that path exactly when its wait on the runner job
# found the lock renamed. The removal, which the wait above it leaves 120 s or more of room,
# reads the lock again through runner_exec.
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

# ---- the open-documents drive ---------------------------------------------------------------------

# DRIVE_START: the drive pod's sh that starts loadgen open-docs ($2 on) detached, as runner_start
# -c starts a runner job: /work/logs and /work/out made, then the copy's Dispatch agent token read
# from its standard input into $1/dispatch-token (mode 600), in a directory of mode 700 that this
# start alone claims (one mkdir, as RUNNER_CREDENTIALS claims one), by read and printf alone, so it
# is an argument of no process there; then the drive, its output in /work/logs/drive.log, its pid
# in drive.pid and its exit status in drive.rc. The shell that waits on the drive removes the
# token's directory once the drive has ended, and on a HUP or TERM of its own
# (RUNNER_SECRETS_CLEANUP); a claim, read or write that fails starts nothing and leaves no token.
# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_START='secrets=$1; shift; mkdir -p /work/logs /work/out && rm -f /work/logs/drive.rc || exit 1; (umask 077 && mkdir -p -- "${secrets%/*}" && mkdir -- "$secrets") || exit 1; trap "rm -rf -- \"\$secrets\"; exit 143" HUP INT TERM; (umask 077 && IFS= read -r v && printf "%s\n" "$v" >"$secrets/dispatch-token") || { rm -rf -- "$secrets"; exit 1; }; trap - HUP INT TERM; ( '"$RUNNER_SECRETS_CLEANUP"'cd /work || exit 1; "$@" >/work/logs/drive.log 2>&1 & child=$!; echo "$child" >/work/logs/drive.pid; wait "$child"; echo "$?" >/work/logs/drive.rc ) </dev/null >/dev/null 2>&1 &'

# DRIVE_STATE_SCRIPT: what the drive's pod answers a poll with: "ended <exit status>" once the
# drive has recorded one, "holding" once its log holds its holding line, else "starting".
# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_STATE_SCRIPT='if [ -f /work/logs/drive.rc ]; then echo "ended $(cat /work/logs/drive.rc)"; elif grep -q "^open-docs: holding " /work/logs/drive.log 2>/dev/null; then echo holding; else echo starting; fi'

# DRIVE_TERM_SCRIPT: the drive sent SIGTERM by the pid it recorded; it then closes its sockets and
# writes its report. A drive that has ended already is no failure.
# shellcheck disable=SC2016 # expanded by the drive pod's sh
DRIVE_TERM_SCRIPT='pid=$(cat /work/logs/drive.pid 2>/dev/null) && kill -TERM "$pid" 2>/dev/null; exit 0'

# drive_rows: the rows of the reading file, the documents of one multiple of it, cached in
# DRIVE_ROWS so jq runs once per command.
drive_rows() {
  [ -n "$DRIVE_ROWS" ] || DRIVE_ROWS=$(jq '.rows | length' "$DRIVE_MIX")
}

# gcp_project: this pod's GCP project, from the metadata server, never a committed name:
# open-docs-series reads the copy's access lines in that project's Cloud Logging. It fails on an
# answer that is no project id.
gcp_project() {
  local project
  project=$(curl -s --max-time 10 -H 'Metadata-Flavor: Google' "$GCP_PROJECT_URL") || return 1
  valid gcp_project "$project" || return 1
  printf '%s\n' "$project"
}

# die_no_gcp_project PREFIX: refuse a command that needs this pod's GCP project when the metadata
# server gave none.
die_no_gcp_project() {
  die "$1: open-docs-series reads the copy's access lines in this pod's GCP project, which no read from the metadata server ($GCP_PROJECT_URL) gave; run cluster.sh from a pod of the cluster"
}

# drive_exec ARGS: ARGS in the drive's pod, for a call that writes or kills there (the drive's
# start, with its token, and its SIGTERM), guarded by the lock (copy_exec).
drive_exec() { copy_exec "$DRIVE_POD" drive "the drive's pod $DRIVE_POD" "$@"; }

# drive_put FILE DEST: FILE copied into the drive's pod as DEST. A kubectl cp is no exec, so it
# reads the lock itself, as runner_put does, and copies nothing once the lock names another run.
drive_put() {
  local src
  copy_is_ours "the drive's pod $DRIVE_POD" || {
    note "refusing to copy $1 into the drive's pod $DRIVE_POD: the lock does not give this run the copy (above)"
    return 1
  }
  src=$(cp_source "$1") || {
    note "could not resolve the link $1 to copy into the drive's pod $DRIVE_POD"
    return 1
  }
  kube cp "$src" "$DRIVE_POD:$2" -c drive >/dev/null || {
    note "kubectl cp of $1 into the drive's pod $DRIVE_POD failed"
    return 1
  }
}

# drive_pod_wait: the drive's Job's running pod, found by the run's and the role's labels, into
# DRIVE_POD, within DRIVE_POD_SECONDS of its create.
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

# drive_sample_start: the drive's container sampled as the role drive, sample_role_once's way, in
# the background until drive_sample_stop, into DRIVE_DIR/drive-cgroup.jsonl and never into the
# run's cgroup.jsonl: cgroup-merge judges every role that file holds, and a later step with no
# drive would have no sample of this one.
drive_sample_start() {
  local out=$DRIVE_DIR/drive-cgroup.jsonl shell_pid=$BASHPID shell_start
  shell_start=$(proc_start "$shell_pid")
  sample_role_loop drive "$out" "$shell_pid" "$shell_start" &
  DRIVE_SAMPLER=$!
}

# drive_sample_stop: the drive's sampling ended, with the kubectl exec or the nap it is in.
drive_sample_stop() {
  local pid=$DRIVE_SAMPLER kids=()
  [ -n "$pid" ] || return 0
  DRIVE_SAMPLER=""
  read -ra kids 2>/dev/null <"/proc/$pid/task/$pid/children" || true
  kill -TERM -- "$pid" "${kids[@]}" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

# drive_create DIR SECONDS: the drive's Job (manifests/drive.yaml from state.json's values, its
# deadline SECONDS), reporting into the step directory DIR, its pod running (drive_pod_wait) and
# sampled (drive_sample_start). The Job is named drive in every run, so the lock is read first.
drive_create() {
  local dir=$1 seconds=$2 values=() text job ends_at
  text=$(manifest_values) || {
    note "reading state.json's values for the drive's Job $DRIVE_JOB failed, so it was not created"
    return 1
  }
  mapfile -t values <<<"$text"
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

# drive_start NAME MULTIPLE PROJECT WARMUP DURATION RATE: the run's loadgen and the reading file
# copied into the drive's pod, then loadgen open-docs started there detached (DRIVE_START) on the
# copy's Dispatch at its Service, holding MULTIPLE × the reading's documents, seeded into PROJECT,
# for WARMUP and DURATION, each socket typing RATE updates a minute, with the copy's Dispatch agent
# token on the exec's standard input. Its report goes to /work/out/open-docs.json.
drive_start() {
  local name=$1 multiple=$2 project=$3 warmup=$4 duration=$5 rate=$6 token secrets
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
  drive_exec -i sh -c "$DRIVE_START" sh "$secrets" /work/loadgen open-docs -url "http://${P}dispatch.$NS.svc:8766" \
    -multiple "$multiple" -mix "$DRIVE_MIX_POD" -project "$project" -token-file "$secrets/dispatch-token" \
    -warmup "$warmup" -duration "$duration" -updates-per-minute "$rate" -out /work/out <<<"$token" || {
    note "open-docs $name: the drive was not started in its pod $DRIVE_POD"
    return 1
  }
  drive_rows
  note "open-docs $name: loadgen open-docs started in $DRIVE_POD: $multiple × the $DRIVE_ROWS documents of ${DRIVE_MIX##*/} in project $project, warm-up $warmup, measured $duration, $rate updates a minute on each socket"
}

# drive_state: the drive pod's answer to DRIVE_STATE_SCRIPT, a read; "gone" when it gave no answer
# and the pod is no longer a running pod of this run, or empty when the pod is still there or the
# lookup failed.
drive_state() {
  local got pod
  got=$(kube_read exec "$DRIVE_POD" -c drive -- sh -c "$DRIVE_STATE_SCRIPT" 2>/dev/null) || got=""
  if [ -z "$got" ] && pod=$(find_pod drive "$DRIVE_POD" 2>/dev/null) && [ -z "$pod" ]; then
    echo gone
    return 0
  fi
  printf '%s' "$got"
}

# drive_wait_holding NAME SECONDS: until the drive's log holds its holding line (`open-docs:
# holding ...`, which it prints once every socket is synced, or at its warm-up's end with what it
# holds), at most SECONDS. A drive that ends first ends the wait, which then names its log; so does
# a wait that reaches its bound, or a pod that is gone.
drive_wait_holding() {
  local name=$1 deadline=$(($(now) + $2)) got
  while :; do
    got=$(drive_state)
    case $got in
      holding)
        note "open-docs $name: the drive holds its documents; the load starts"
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

# drive_wait_end SECONDS [POLL]: the drive's exit status once it has recorded one, at most SECONDS
# (polled every POLL seconds, default DRIVE_POLL_SECONDS); "gone" at once when its pod is no longer
# running, or "timeout" past the bound.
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
    sleep "$poll"
  done
}

# drive_copy_back: the drive's log (/work/logs/drive.log) and its report (/work/out/open-docs.json)
# into DRIVE_DIR as open-docs.log and open-docs.json, whatever the drive's end: a drive that failed
# leaves its log and whatever report it wrote. Each is a read (kube_read), and one that fails is
# said.
drive_copy_back() {
  drive_copy_file /work/logs/drive.log "$DRIVE_DIR/open-docs.log"
  drive_copy_file /work/out/open-docs.json "$DRIVE_DIR/open-docs.json"
}

# drive_copy_file FROM TO: the drive pod's FROM into TO, which a read that fails leaves as it was.
drive_copy_file() {
  if kube_read exec "$DRIVE_POD" -c drive -- cat "$1" >"$2.tmp" 2>/dev/null; then
    mv -- "$2.tmp" "$2"
  else
    rm -f -- "$2.tmp"
    note "copying $1 back from the drive's pod $DRIVE_POD failed: the drive wrote none, or the read failed"
  fi
}

# drive_delete: the drive's sampling stopped, then its Job deleted by the run's and the role's
# labels (this run's by construction, as down's delete is), until its pod is gone (at most 300 s).
# A delete that fails is said, and down removes the Job with the run.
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

# drive_finish NAME SECONDS [term]: the drive ended, copied back (drive_copy_back) and its Job
# deleted (drive_delete). With term it is sent SIGTERM first and given DRIVE_STOP_GRACE_SECONDS to
# end; without, its own end is waited for SECONDS, and past that it is sent SIGTERM and given the
# grace. A pod that is gone skips the SIGTERM, the grace and the copy back. DRIVE_RC is its exit
# status, "gone" when its pod disappeared, or "timeout" when it recorded none; DRIVE_TERMED is 1
# when, without term, its own end did not come within SECONDS and it was sent SIGTERM.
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

# drive_at_exit: an EXIT trap's part: a drive whose Job this command created and has not deleted
# is sent SIGTERM, copied back and deleted (drive_finish), so no drive outlives the command that
# started it; nothing once it has been.
drive_at_exit() {
  [ -n "$DRIVE_DIR" ] || return 0
  drive_finish "${DRIVE_DIR##*/}" 0 term || true
}

# The jq program of REPORT.md, over the drive's series ($s), its report ($d), the reading file
# ($m), its own samples ($c) and judge.txt ($judge): the judge's lines, the series against the
# target, each Dispatch process's peak against its limit, the drive's own peak against its limit,
# and each of the reading's size and socket bands (a size band from its min to below its max, a
# socket band from its min to its max) beside the documents the drive held in it, by their stored
# size and the sockets (callers) it opened to each.
# shellcheck disable=SC2016 # jq's program
DRIVE_REPORT_JQ='def n: if . == null then "-" else tostring end;
  def pct($a; $b): if $a == null or $b == null or $b == 0 then "-" else "\($a * 10000 / $b | round / 100)%" end;
  def inband($v): .min <= $v and (.max == null or (if .by == "size" then $v < .max else $v <= .max end));
  $s[0] as $s | $d[0] as $d | $m[0] as $m
  | ([$d.sockets[] | {doc, caller}] | group_by(.doc) | map({key: .[0].doc, value: (map(.caller) | unique | length)}) | from_entries) as $open
  | [$d.documents[] | {bytes: .stored_bytes, sockets: ($open[.id] // 0)}] as $held
  | [$c[] | select(.error == "" and .memory_current != null and .inactive_file != null)
      | . + {ws: (.memory_current - .inactive_file)}] as $mem
  | "# Open documents: \($name)",
    "",
    "Run \($run), namespace \($ns): loadgen open-docs held \($multiple) × the \($m.rows | length) documents of the reading `\($mix)` (its peak: \($m.peak.documents) documents and \($m.peak.sockets) sockets at \($m.peak.at)) open on the copy of Dispatch, a target of \($target) documents. Verdict: \($verdict) (`judge.txt`, `open-docs-judge.json`).",
    "",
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

# drive_report NAME DIR MULTIPLE TARGET: DIR/REPORT.md (DRIVE_REPORT_JQ) from DIR's series.json,
# open-docs.json, drive-cgroup.jsonl, judge.txt and open-docs-judge.json's verdict, and the reading
# file.
drive_report() {
  local name=$1 dir=$2 verdict
  verdict=$(jq -r '.verdict // empty' "$dir/open-docs-judge.json" 2>/dev/null) || verdict=""
  if jq -nr --slurpfile s "$dir/series.json" --slurpfile d "$dir/open-docs.json" --slurpfile m "$DRIVE_MIX" \
    --slurpfile c <(cat -- "$dir/drive-cgroup.jsonl" 2>/dev/null || true) --rawfile judge <(cat -- "$dir/judge.txt" 2>/dev/null || true) \
    --arg name "$name" --arg run "$RUN" --arg ns "$NS" --arg mix "${DRIVE_MIX##*/}" --argjson multiple "$3" --argjson target "$4" \
    --arg verdict "${verdict:-none, open-docs-judge wrote no open-docs-judge.json}" "$DRIVE_REPORT_JQ" >"$dir/REPORT.md.tmp"; then
    mv -- "$dir/REPORT.md.tmp" "$dir/REPORT.md"
  else
    rm -f -- "$dir/REPORT.md.tmp"
    return 1
  fi
}

# drive_verdict NAME DIR GCP MULTIPLE [-from T -to T]: on this pod, loadgen open-docs-series over
# the drive's report DIR/open-docs.json, Dispatch's samples in the run's cgroup.jsonl, the copy's
# access lines in the Cloud Logging of GCP project GCP (this namespace and run) and DIR's two
# container snapshots, over the window given (a load's) or else the drive's own; then loadgen
# open-docs-judge of that series against the target MULTIPLE × the reading's rows, and REPORT.md
# (drive_report), all into DIR. It returns 0 on a pass, 1 on a miss and 2 with no verdict (no
# report, or a series or a judge that failed otherwise), each said.
drive_verdict() {
  local name=$1 dir=$2 gcp=$3 multiple=$4 target rc=0
  shift 4
  drive_rows
  target=$((multiple * DRIVE_ROWS))
  if [ ! -f "$dir/open-docs.json" ]; then
    note "open-docs $name: the drive wrote no report (open-docs.json), so it has no series and no verdict"
    return 2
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

# open_docs_parse: a step's or a replay's --open-docs from OPT into OPEN_DOCS (empty without it),
# refused before anything is touched unless it is a whole number from 1 to 100; with it, the GCP
# project open-docs-series reads into OPEN_DOCS_GCP (gcp_project), refused when there is none.
open_docs_parse() {
  OPEN_DOCS=${OPT[open-docs]:-} OPEN_DOCS_GCP=""
  [ -n "$OPEN_DOCS" ] || return 0
  valid multiple "$OPEN_DOCS" || die "$CMD: --open-docs '$OPEN_DOCS' is not a whole number from 1 to 100"
  OPEN_DOCS_GCP=$(gcp_project) || die_no_gcp_project "$CMD: --open-docs"
}

# drive_beside_start NAME DIR: with --open-docs (OPEN_DOCS), the drive's Job beside the step's
# load, after its reset and before its loadgen run: loadgen open-docs at multiple OPEN_DOCS in
# OPEN_DOCS_PROJECT, warming up for DRIVE_BESIDE_WARMUP and measuring OPEN_DOCS_SECONDS, and the
# wait for its holding line (the warm-up and DRIVE_HOLD_MARGIN_SECONDS). A drive that does not hold
# is ended (drive_finish) and the step fails with kind open_docs, its load never sent.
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

# drive_beside_stop NAME: after the step's load, its drive sent SIGTERM (the load has ended: it
# closes its sockets and writes its report), copied back and its Job deleted (drive_finish); a
# drive that did not end with exit status 0 is a step failure of kind open_docs.
drive_beside_stop() {
  local name=$1 dir=$DRIVE_DIR
  [ -n "$dir" ] || return 0
  drive_finish "$name" 0 term
  [ "$DRIVE_RC" = 0 ] || record_failure "$dir" open_docs "" "loadgen open-docs ended with exit status $DRIVE_RC after its SIGTERM (see open-docs.log)"
}

# drive_beside_verdict NAME DIR: with --open-docs, the drive's series over the load's window
# (meta.json window_start and window_end) and the judge's verdict on it, into DIR (drive_verdict).
# A miss, and a series or a judge that gave no verdict, is a step failure of kind open_docs, never
# a silent pass.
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

# open_docs_run NAME MULTIPLE WARMUP DURATION RATE: open-docs (see the header), into steps/NAME.
# It returns the judge's status, 0 on a pass and 1 on a miss, and dies when there is no verdict.
open_docs_run() {
  local name=$1 multiple=$2 warmup=$3 duration=$4 rate=$5 dir=$RUN_DIR/steps/$1 gcp seconds wait_s verdict=0
  [ ! -e "$dir" ] || die "$dir exists: name another step, or remove it"
  [ -f "$RUN_DIR/seed.json" ] || die "no $RUN_DIR/seed.json: cluster.sh seed first (the drive seeds its issues into the seed's project $DRIVE_PROJECT)"
  gcp=$(gcp_project) || die_no_gcp_project open-docs
  seconds=$(($(duration_seconds "$warmup") + $(duration_seconds "$duration") + DRIVE_DEADLINE_SLACK_SECONDS))
  ensure_daemons
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/open-docs"
  drive_rows
  note "open-docs $name: the drive alone at multiple $multiple, the target $((multiple * DRIVE_ROWS)) documents, in project $DRIVE_PROJECT"
  reset_copy "$dir/reset.json"
  container_snapshot "$dir/containers-before.tsv"
  trap drive_at_exit EXIT
  drive_create "$dir" "$seconds" || die "open-docs $name: the drive's Job did not start (above)"
  drive_start "$name" "$multiple" "$DRIVE_PROJECT" "$warmup" "$duration" "$rate" || die "open-docs $name: the drive did not start (above)"
  wait_s=$((DRIVE_ENDS_AT - $(now) - DRIVE_STOP_GRACE_SECONDS - 60))
  ((wait_s > 0)) || wait_s=0
  drive_finish "$name" "$wait_s"
  [ -z "$DRIVE_TERMED" ] ||
    record_failure "$dir" open_docs "" "loadgen open-docs recorded no exit status within $wait_s s, so it was sent SIGTERM, which can end its hold inside its measured window (see open-docs.log)"
  [ "$DRIVE_RC" = 0 ] || record_failure "$dir" open_docs "" "loadgen open-docs ended with exit status $DRIVE_RC (see open-docs.log)"
  container_snapshot "$dir/containers-after.tsv"
  crash_check "$dir/containers-before.tsv" "$dir/containers-after.tsv" "$dir"
  drive_verdict "$name" "$dir" "$gcp" "$multiple" || verdict=$?
  ((verdict != 2)) || die "open-docs $name: the drive has no verdict (above); its files are in $dir"
  return "$verdict"
}

# ---- steps ----------------------------------------------------------------------------------------

# The jq program that turns the run's pods into one line per sampled container: role, pod,
# container, restartCount, lastState.terminated.reason.
# shellcheck disable=SC2016 # $m, $r, $role and $role_label are jq's variables
SNAPSHOT_JQ='.items[] | select(.metadata.deletionTimestamp == null) | .metadata as $m
  | ($m.labels[$role_label] // "") as $r | .status.containerStatuses[]?
  | (if $r == "dispatch" and .name == "envoy-dispatch" then "dispatch"
     elif $r == "dispatch" and .name == "pprof" then "pprof"
     elif $r == "postgres" and .name == "postgres" then "postgres"
     elif $r == "nats" and .name == "nats" then $m.name
     elif $r == "listener" and .name == "envoy-listener" then "listener"
     elif $r == "runner" and .name == "runner" then "runner"
     else empty end) as $role
  | [$role, $m.name, .name, (.restartCount | tostring), (.lastState.terminated.reason // "-")] | @tsv'

# container_snapshot FILE: every sampled container's restart record, one line each. The pods it
# lists stay in COPY_PODS for write_copy_meta and save_pod_logs.
container_snapshot() {
  COPY_PODS=$(kube get pods -l "$RUN_LABEL=$RUN" -o json) || die "kubectl could not list the copy's pods"
  jq -r --arg role_label "$ROLE_LABEL" "$SNAPSHOT_JQ" <<<"$COPY_PODS" | sort >"$1"
}

# record_failure DIR KIND ROLE DETAIL: one reason in DIR/step-failed.json, in cgroup.go's shape
# ({"reasons": [{kind, role, detail}]}), keeping every reason and key the file holds.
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

# crash_check BEFORE AFTER DIR: a sampled container that restarted between the two snapshots (its
# restartCount rose, its pod was replaced, or its role has no pod after) is a restart reason.
crash_check() {
  local before=$1 after=$2 dir=$3 role pod ctr n reason now
  local -A apod=() arest=() areason=()
  while IFS=$'\t' read -r role pod ctr n reason; do
    apod[$role]=$pod arest[$role]=$n areason[$role]=$reason
  done <"$after"
  while IFS=$'\t' read -r role pod ctr n reason; do
    if [ -z "${apod[$role]:-}" ]; then
      record_failure "$dir" restart "$role" "container $ctr of pod $pod: the role has no running pod after the step"
    elif [ "${apod[$role]}" != "$pod" ]; then
      record_failure "$dir" restart "$role" "pod $pod was replaced by ${apod[$role]} during the step (container $ctr, lastState.terminated.reason ${areason[$role]})"
    elif now=${arest[$role]} && ((now > n)); then
      record_failure "$dir" restart "$role" "container $ctr of pod $pod restarted during the step: restartCount $n -> ${arest[$role]}, lastState.terminated.reason ${areason[$role]}"
    fi
  done <"$before"
}

cpu_model() {
  kube_read exec "$1" -c "$2" -- grep -m1 '^model name' /proc/cpuinfo | sed 's/^model name[[:space:]]*:[[:space:]]*//' || echo unknown
}

# save_pg_settings FILE: SHOW ALL of the copy's Postgres.
save_pg_settings() { psql_at postgres 'show all' >"$1" || die "SHOW ALL failed in the copy's Postgres"; }

# write_copy_meta FILE DIR PHASE READS_ONLY: loadgen run's -copy-meta object (recorded under
# meta.json copy): the step's phase and whether it sends reads alone, which say what the run did,
# so that loadgen curves places the step by the run and not by its name (curves.go, classify);
# the images, Postgres's version and the sha256 of its SHOW ALL (DIR/postgres-settings.txt), the
# node CPU model in the Dispatch and Postgres containers, the namespace, the run id and each copy
# pod's resources as the live pods have them (COPY_PODS, container_snapshot's listing).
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

# save_pod_logs DIR SINCE: the copy's logs since the step's start, into DIR, fetched at once; the
# Dispatch and listener pods are COPY_PODS's.
save_pod_logs() {
  local dir=$1 since=$2 pod i pids=()
  pod=$(running_pod "$COPY_PODS" dispatch)
  if [ -n "$pod" ]; then
    kube logs "$pod" -c envoy-dispatch --since-time="$since" >"$dir/dispatch.log" 2>&1 &
    pids+=($!)
  fi
  pod=$(running_pod "$COPY_PODS" listener)
  if [ -n "$pod" ]; then
    kube logs "$pod" -c envoy-listener --since-time="$since" >"$dir/listener.log" 2>&1 &
    pids+=($!)
  fi
  kube logs postgres-0 -c postgres --since-time="$since" >"$dir/postgres.log" 2>&1 &
  pids+=($!)
  for i in 0 1 2; do
    kube logs "${P}nats-$i" -c nats --since-time="$since" >"$dir/nats-$i.log" 2>&1 &
    pids+=($!)
  done
  # These fetches alone: this shell may also be the parent of the heartbeat and sampler daemons.
  wait "${pids[@]}" || true
}

# run_step NAME FACTOR DURATION READS_ONLY PHASE [SCHEDULE]: one step (see the header), into
# steps/NAME; with --typing (TYPING), browser typing into typing_plan_step's documents, the ones its
# own loadgen run plans the most versions for; with --open-docs (OPEN_DOCS), the open-documents
# drive beside its load, in DRIVE_PROJECT. With SCHEDULE (loadgen run -schedule), DURATION is
# ignored: the window is the schedule's total.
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
  # A drive beside the load (--open-docs) holds through the load's warm-up (30 s), window and grace
  # (20 s), and DRIVE_BESIDE_EXTRA_SECONDS more.
  OPEN_DOCS_PROJECT=$DRIVE_PROJECT OPEN_DOCS_SECONDS=$((step_seconds + DRIVE_BESIDE_EXTRA_SECONDS))
  # -heap-samples: the step's heap-live series, which CURVES.md and TREND.md show. A step measures
  # the copy's capacity, not one build's CPU against another's, so the heap profile Dispatch
  # writes every 15 s is worth its cost here; a replay, which is compared on Dispatch's CPU, runs
  # without it (run_replay).
  run_in_runner "$name" "$dir" "step-$name" $((step_seconds + RUNNER_RUN_SLACK_SECONDS)) \
    /work/loadgen run -allow-foreign -name "$name" -out "/work/steps/$name" \
    -seed /work/seed.json -copy-meta "/work/meta/$name.json" -build-commit "$(state .dispatch_commit)" \
    -events "$events" -sessions "$sessions" -requests "$requests" -duration "$duration" \
    -warmup "$warmup" -grace 20s -rng-seed "$rng_seed" -heap-samples "${scheduled[@]}" "${ENDPOINTS[@]}"
  note "step $name done: $dir"
}

# runner_step_remove NAME: the step's directory and its copy-meta file removed from the runner,
# so the runner's disk holds only the steps still to come. It goes through runner_exec, so a copy
# the lock no longer gives this run keeps everything, and it returns 1 when nothing was removed,
# so its caller records where the files are instead of claiming they are gone.
runner_step_remove() {
  local name=$1 src="/work/steps/$1"
  runner_exec rm -rf "$src" "/work/meta/$name.json" || {
    note "step $name: removing the step's files from the runner failed; they stay at $src"
    return 1
  }
}

# runner_heap_note NAME DIR TEXT: TEXT as a note of step NAME, and the same words in
# DIR/heap-missing.txt. The step is a whole one without its heap profile, so it holds no
# step-failed.json and nothing in it would otherwise say why heap.txt is not there: the marker
# file says it, beside the files it belongs to and inside collect's tar of the step.
runner_heap_note() {
  note "step $1: $3"
  printf '%s\n' "$3" >"$2/heap-missing.txt"
}

# runner_copy_back NAME DIR: the runner's /work/steps/NAME into DIR, in two gzip-compressed
# streams: every file but heap.txt first, then heap.txt alone. With typing at 10x, heap.txt (the
# step-end heap profile in text form) passed 1 GB, and one uncompressed tar stream of it through
# kubectl exec ended early ("Unexpected EOF in archive", run lt-20261029t115927-655c, r16-typing),
# which lost meta.json and summary.json with it. Each stream is tried twice.
#
# It returns 1 only when the first stream failed: the step's files are missing here, and the
# caller records the step as failed (kind copy_back), the runner keeping everything. Every other
# path returns 0, the step being whole here, and clears the runner itself: with heap.txt back (or
# none there), the step's directory and its copy-meta file go; with the existence check failed,
# nothing goes, since the heap.txt that may be there would go with it; with both tries of an
# existing heap.txt failed, everything but that heap.txt goes. Each of those two leaves the step a
# complete one that lacks its heap profile, in a note and in DIR/heap-missing.txt. That marker is
# written after the removal it describes and from its result, never before it: it is collected
# with the step, so a removal that failed must read as files that stayed in the runner.
#
# The first stream is extracted into a scratch directory beside DIR and its files are moved into
# DIR only once the stream ended cleanly, so a stream cut mid-file never leaves a truncated
# summary.json in DIR for loadgen curves and tables to read; heap.txt lands the same way, through
# heap.txt.part.
runner_copy_back() {
  local name=$1 dir=$2 src="/work/steps/$1" try scratch copied has got kept
  for try in 1 2; do
    scratch=$(mktemp -d "$dir/.copy-back.XXXXXX") || return 1
    copied=no
    if kube exec "$RUNNER_POD" -c runner -- tar -C "$src" --exclude=./heap.txt -czf - . | tar -C "$scratch" -xzf - &&
      find "$scratch" -mindepth 1 -maxdepth 1 -exec mv -f -t "$dir" -- {} +; then
      copied=yes
    fi
    rm -rf -- "$scratch"
    [ "$copied" = no ] || break
    ((try < 2)) || return 1
    note "step $name: copying $src back failed (try $try of 2); retrying"
  done
  # shellcheck disable=SC2016 # expanded by the runner's sh
  has=$(kube_read exec "$RUNNER_POD" -c runner -- sh -c 'if test -f "$1"; then echo yes; else echo no; fi' sh "$src/heap.txt") || {
    runner_heap_note "$name" "$dir" "could not read whether $src/heap.txt exists; the rest of the step is here, and codepaths shows - for the MemStats rows. Nothing of the step was removed from the runner."
    return 0
  }
  if [ "$has" = yes ]; then
    got=no
    for try in 1 2; do
      if kube exec "$RUNNER_POD" -c runner -- gzip -1 -c "$src/heap.txt" | gzip -d >"$dir/heap.txt.part" &&
        mv -- "$dir/heap.txt.part" "$dir/heap.txt"; then
        got=yes
        break
      fi
      rm -f -- "$dir/heap.txt.part"
      note "step $name: copying $src/heap.txt back failed (try $try of 2)"
    done
    if [ "$got" = no ]; then
      kept="heap.txt (the step-end heap profile in text) was not copied back; it stays in the runner at $src/heap.txt; every other file of the step is here"
      # Everything of the step but that heap.txt, which the find keeps: the one removal that is
      # not runner_step_remove's, and the only caller that needs one.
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

# step_at_exit: the EXIT trap run_in_runner sets before the step's load: the step's disk watcher
# ended, its browser typing stopped and its open-documents drive ended, so none outlives the step
# that started it.
step_at_exit() {
  pg_disk_watch_stop
  typing_stop_at_exit
  drive_at_exit
}

# run_in_runner NAME DIR JOB SECONDS CMD...: a step's loadgen run CMD as the runner job JOB (at
# most SECONDS), given the copy's credentials in the runner for as long as it runs (runner_start
# -c, into the JOB_SECRETS the caller's endpoints JOB gave CMD's flags), with the Postgres data
# volume read before the load and refusing it with too little free space (pg_disk_low: the step
# fails with kind pg_disk and sends nothing), a watcher reading it while the load runs
# (pg_disk_watch, which this shell's pid and start time end when this shell is killed outright),
# Postgres's write-out counters before and after it
# (pg-stats-before.json, pg-stats-after.json) and, with --typing, browser typing from just before
# it (typing_start) until the stored-order command ends (typing_stop, and at the latest when the
# step ends); with --open-docs, the open-documents drive from before it, holding its documents
# before the load starts (drive_beside_start, which fails the step with no load sent when the
# drive does not), until the load has ended (drive_beside_stop); then the
# after-work of every step: DIR/pg-disk.json, /work/steps/NAME copied back into DIR (and cleared
# in the runner by the copy back itself; one that failed is a step failure, kind copy_back, and
# leaves the files in the runner, while a heap.txt that alone did not come back is a note and
# DIR/heap-missing.txt, not a failure: the step is whole without it), the crash
# check, the container logs, a non-zero exit recorded, the stored-order check while Dispatch still
# runs (one that dies leaves the step going), the drive's verdict (drive_beside_verdict),
# cgroup-merge and tables.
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

# isolated CMD...: CMD in a subshell with errexit in force, its exit status in ISOLATED_RC. A
# subshell called in an `||` or `if` context runs with errexit off, so this one is not.
isolated() {
  set +e
  (
    set -e
    "$@"
  )
  ISOLATED_RC=$?
  set -e
}

# go_on WHAT CMD...: CMD isolated, so that a CMD that dies leaves the run going, and a note naming
# WHAT when it does.
go_on() {
  local what=$1
  shift
  isolated "$@"
  ((ISOLATED_RC == 0)) || note "$what did not complete (exit $ISOLATED_RC); the run goes on"
}

# run_step_logged ARGS: run_step, so that a step that dies leaves the run going.
run_step_logged() { go_on "step $1" run_step "$@"; }

run_series() {
  local duration=$1 f
  for f in 1 2 3 5 7 10; do
    run_step_logged "${f}x" "$f" "$duration" false series
  done
  run_step_logged 10x-reads 10 "$duration" true series
}

# phase_dirs PHASE...: the step directories that the phases' lists (phases/<phase>) name and that
# exist, into DIRS.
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

# steps_in_run_order: every step directory of the run, in the order the steps ran, into DIRS: by
# meta.json's start, else by reset.json's started (a step whose loadgen run wrote no meta.json);
# a directory with neither goes last.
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

# refine_run DURATION: the refinement, after the grid and the control. loadgen curves over
# the steps of the phases series and refinement writes KNEES.md and refine.txt into <run>/curves:
# one factor per knee whose bracket it can still narrow, at most two refinement steps per knee.
# Each factor F runs as step <F>x for DURATION, then curves again, until refine.txt is empty.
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
      # A factor that comes back, or a step that leaves no directory, would loop for ever.
      [ ! -e "$RUN_DIR/steps/${f}x" ] || die "refinement: refine.txt names factor $f again, but step ${f}x has run; stopping"
      run_step_logged "${f}x" "$f" "$duration" false refinement
      [ -d "$RUN_DIR/steps/${f}x" ] || die "refinement: step ${f}x did not start; stopping"
    done
  done
  phase_dirs refinement
  note "refinement done: refine.txt is empty; refinement steps run: ${#DIRS[@]}; $RUN_DIR/curves/KNEES.md names the knees"
}

# resize_postgres CPU GI: the Postgres StatefulSet at the tier of CPU and GI (resources and
# settings), restarted on the same PVC, whose size (up --pg-volume) the new tier keeps; cpu.max
# must then read CPU × 100000 per 100000.
resize_postgres() {
  local cpu=$1 gi=$2 tier got want
  tier=$(pg_tier "$cpu" "$gi")
  # shellcheck disable=SC2016 # $tier is jq's variable
  state_set '.postgres = $tier + {volume: .postgres.volume, compute_class: .postgres.compute_class, claim_multiple: .postgres.claim_multiple}' --argjson tier "$tier"
  # Dispatch and the listener hold Postgres connections; the next step's reset starts both again.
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

# ---- the replay -----------------------------------------------------------------------------------

# replay_manifest_valid MANIFEST: refuse a file that is not a schema 1 replay manifest.
replay_manifest_valid() {
  [ -f "$1" ] || die "no replay manifest at $1"
  [ "$(jq -r .schema "$1" 2>/dev/null)" = 1 ] || die "$1 is not a schema 1 replay manifest"
}

# replay_seed_refusal MANIFEST: why the manifest's seed may not be prepared, nothing when it may:
# no seed (INFRA-639's seed is not uploaded yet), or a seed check that failed. INFRA-514's architect
# requires check.passed true, version_size_mismatches 0 (each synthetic version's byte delta is the
# real version's size change) and anchors_outside_logged_block 0 (each anchor sits in its logged
# block, or the bundle counts it under the stated rule for a block that no longer exists).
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

# replay_checksum DB: loadgen replay-checksum of the copy's database DB (its line of JSON), from
# the runner, which needs its loadgen (put_loadgen). It runs in the foreground, its credentials
# written from the exec's standard input into a directory of its own (endpoints,
# RUNNER_CREDENTIALS), which the runner's sh removes once loadgen has ended, or on a HUP, INT or
# TERM of that sh (RUNNER_SECRETS_CLEANUP). Writing them is a write into the runner, so it goes
# through runner_exec, and a runner the lock gives another run gets none.
replay_checksum() {
  local out input
  input=$(credentials) || return 1
  endpoints replay-checksum
  # shellcheck disable=SC2016 # expanded by the runner's sh
  out=$(runner_exec -t 1800 -i sh -c 'secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; '"$RUNNER_SECRETS_CLEANUP"'"$@"' \
    sh "$JOB_SECRETS" /work/loadgen replay-checksum -allow-foreign "${ENDPOINTS[@]}" -db "$1" <<<"$input") || return 1
  jq -ce . <<<"$out"
}

# The jq program over cgroup.jsonl lines: Dispatch's cores over the newest span of at least 30 s
# between two good reads of pod $pod taken at or after $since (epoch seconds), with no restart
# (usage going down) in it; nothing while there is no such span.
# shellcheck disable=SC2016 # jq's variables
QUIET_JQ='def secs: (sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601) + ((capture("\\.(?<f>[0-9]+)Z$").f // "0") | "0." + . | tonumber);
  [inputs | fromjson? | select(.role == "dispatch" and .pod == $pod and .error == "" and .usage_usec != null)
    | {t: (.at | secs), u: .usage_usec} | select(.t >= $since)] | sort_by(.t)
  | (last // empty) as $l | (map(select(.t <= $l.t - 30)) | last // empty) as $f
  | map(select(.t >= $f.t)) as $s
  | if any(range(1; $s | length); $s[.].u < $s[. - 1].u) then empty else ($l.u - $f.u) / 1e6 / ($l.t - $f.t) end'

# wait_dispatch_quiet: until the sampler's reads of Dispatch's container (cgroup.jsonl) give below
# 0.05 cores over 30 s, at most 900 s; the seconds it took go into QUIET_SECONDS.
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

# wait_block_index DB: until the block-index backfill tables that DB has are empty
# (document_block_versions with a null version, block_grammar_owed), at most 3600 s.
wait_block_index() {
  local db=$1 parts=() sql pending started=$EPOCHSECONDS logged=$EPOCHSECONDS
  if pg_has_table "$db" document_block_versions; then parts+=("(select count(*) from document_block_versions where version is null)"); fi
  if pg_has_table "$db" block_grammar_owed; then parts+=("(select count(*) from block_grammar_owed)"); fi
  if ((${#parts[@]} == 0)); then
    note "database $db has no block-index backfill tables"
    return 0
  fi
  sql="select $(
    IFS=+
    printf '%s' "${parts[*]}"
  )"
  note "waiting for Dispatch's block-index backfill in $db (at most 3600 s)"
  while :; do
    pending=$(psql_at "$db" "$sql") || die "counting the block-index entries owed in $db failed"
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

# The restored fixture is prepared before this call; a failed migration is never retried or repaired.
replay_prepare_start_dispatch() {
  local seconds=$1
  copy_is_ours "deployment ${P}dispatch" ||
    die "refusing to scale deployment ${P}dispatch to 1 in $NS: the lock does not give this run that deployment (above), and scaling it would start or stop another run's copy under it"
  if state_is '.migrate_step // false' && state_is '.migrate_job != false'; then
    migrate_job_run "${P}dispatch" || die "replay-prepare: $MIGRATE_ERROR"
  fi
  kube scale deployment "${P}dispatch" --replicas 1 >/dev/null || die "kubectl could not scale deployment ${P}dispatch to 1"
  kube_for $((seconds + 60)) rollout status "deployment/${P}dispatch" --timeout="${seconds}s" >/dev/null ||
    die "deployment ${P}dispatch was not ready within $seconds s (kubectl -n $NS describe deployment ${P}dispatch says why)"
}

# replay_move_ids WHO READ WRITE: the restored replay seed's id map and anchors under the names
# loadgen reads, WHO naming the command, READ SQL and WRITE SQL each one statement on its database
# dispatch. replay-seed writes them as public.loadtest_replay_ids and
# public.loadtest_replay_anchors, the tables loadgen run -source replay, replay-check-seed and the
# replay's browser typing read; an older seed dump holds them as loadtest.replay_ids and
# loadtest.replay_anchors, and the replay stops at once on it. Such a seed (loadtest.replay_ids
# and no public.loadtest_replay_ids) has both tables moved into public under those names in one
# transaction, which drops the schema loadtest too unless it holds anything else, and one note
# names the tables. Their columns and primary keys (kind, logged_id) are the ones replay-seed
# creates. A seed with the public names is left as it is.
replay_move_ids() {
  local who=$1 read=$2 write=$3 old sql gone left
  old=$("$read" "select to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null") ||
    die "$who: reading where the restored seed keeps its id map failed"
  [ "$old" = t ] || return 0
  sql='begin; alter table loadtest.replay_ids set schema public; alter table public.replay_ids rename to loadtest_replay_ids;'
  sql+=' alter table loadtest.replay_anchors set schema public; alter table public.replay_anchors rename to loadtest_replay_anchors;'
  # shellcheck disable=SC2016 # SQL's dollar quotes
  sql+=' do $$ begin drop schema loadtest; exception when dependent_objects_still_exist then null; end $$; commit'
  "$write" "$sql" >/dev/null ||
    die "$who: moving the seed's loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors failed"
  gone=$("$read" "select to_regnamespace('loadtest') is null") ||
    die "$who: reading whether the schema loadtest is left failed"
  left='kept the schema loadtest, which holds other objects'
  [ "$gone" != t ] || left='dropped the schema loadtest, which held nothing else'
  note "$who: moved the seed's loadtest.replay_ids and loadtest.replay_anchors to public.loadtest_replay_ids and public.loadtest_replay_anchors, the names loadgen reads (the seed is older than their move into public), and $left"
}

# replay_prepare_move_ids: replay_move_ids on the copy's Postgres pod.
replay_prepare_move_ids() { replay_move_ids replay-prepare replay_pod_at replay_pod_write; }
replay_pod_at() { psql_at dispatch "$1"; }
replay_pod_write() { psql_write dispatch "$1"; }

# replay_prepare_run MANIFEST FROM_DIR: replay-prepare (see the header), on a manifest that its
# caller has checked (replay_manifest_valid, replay_seed_refusal).
replay_prepare_run() {
  local manifest=$1 from_dir=$2 rdir=$RUN_DIR/replay rec=$RUN_DIR/replay-prepared.json
  local dump_sha creator_sql fixture_preparation t0 total0=$EPOCHREALTIME
  dump_sha=$(jq -er .seed.dump_sha256 "$manifest") || die "reading the replay seed's dump checksum failed"
  creator_sql=$(loadgen_local replay-creator-sql -seed-dump-sha256 "$dump_sha") ||
    die "replay-prepare: the seed is not the immutable fixture loadgen can prepare; nothing was changed"
  cp -- "$manifest" "$RUN_DIR/replay-manifest.json"
  if [ -f "$rec" ] && jq -e --arg sha "$dump_sha" '.seed_dump_sha256 == $sha and .fixture_preparation.ran == true and .fixture_preparation.seed_dump_sha256 == $sha and .fixture_preparation.events_changed == 1' "$rec" >/dev/null && db_exists "$REPLAY_TEMPLATE"; then
    note "replay-prepare: the template $REPLAY_TEMPLATE of seed dump $dump_sha exists ($rec); reused"
    return 0
  fi
  ensure_daemons

  # INFRA-639's parts, downloaded and verified on the worker as stack.sh replay-get does.
  local s_inputs s_stream s_restore s_migrate s_backfill s_vacuum s_checksum bundle_meta_sha seed_parts
  t0=$EPOCHREALTIME
  replay_get_bundle "$manifest" "$rdir" "$from_dir" loadgen_local
  bundle_meta_sha=$(jq -r '.bundle_meta_sha256 // ""' <<<"$REPLAY_BUNDLE_VERIFIED")
  replay_fetch_parts "$manifest" seed "$rdir/parts" "$from_dir"
  seed_parts=("${REPLAY_PARTS[@]}")
  s_inputs=$(elapsed_since "$t0")

  # The dump, restored into a fresh database dispatch.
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
  # The dump is a path in the Postgres pod, which is postgres-0 in every run, so it goes through
  # postgres_exec: a lock that names another run ends replay-prepare here, before the copy that
  # the lines below start is that run's.
  postgres_exec rm -f "$REPLAY_POD_DUMP" ||
    die "removing $REPLAY_POD_DUMP from the Postgres pod failed"
  local before want_before
  before=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the restored seed's migration failed"
  want_before=$(jq -r .seed.migration "$manifest")
  [ "$before" = "$want_before" ] || die "the restored seed is at migration $before, the manifest says $want_before"
  creator_sql=$(loadgen_local replay-creator-sql -seed-dump-sha256 "$got") ||
    die "replay-prepare: the verified dump is not the permitted immutable fixture"
  fixture_preparation=$(postgres_exec psql -X -U dispatch -d dispatch -v ON_ERROR_STOP=1 -qAt -c "$creator_sql") ||
    die "replay-prepare: preparing the restored immutable seed fixture before migration failed"
  jq -e --arg sha "$got" '.ran == true and .seed_dump_sha256 == $sha and .project == "LINUX" and .person == "person-seed" and .events_changed == 1' <<<"$fixture_preparation" >/dev/null ||
    die "replay-prepare: fixture preparation returned no verified changed-event record"
  note "replay-prepare: fixture preparation $fixture_preparation"
  replay_prepare_move_ids
  s_restore=$(elapsed_since "$t0")

  # The buckets a listener copies made again on the purged NATS (nats_provision), the listener
  # first (it creates ENVOY_NOTIFICATIONS on three replicas), then Dispatch at the run's commit,
  # which migrates the seed forward before it serves /healthz.
  t0=$EPOCHREALTIME
  nats_purge
  nats_provision
  scale_to "${P}listener" 1
  wait_notification_stream
  note "starting Dispatch at $(state .dispatch_commit) on the seed (migration $before); it migrates it forward"
  replay_prepare_start_dispatch 1800
  wait_dispatch_healthy 1800
  check_stream_replicas
  local schema
  schema=$(jq -r '.schema_version // empty' <<<"$HEALTHZ")
  [[ $schema =~ ^[0-9]+$ ]] || die "Dispatch's /healthz reports no schema_version: $HEALTHZ"
  s_migrate=$(elapsed_since "$t0")
  t0=$EPOCHREALTIME
  wait_block_index dispatch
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
    --argjson fixture "$fixture_preparation" \
    '{template: $template, manifest: $manifest, seed_dump_sha256: $dump, bundle_tar_zst_sha256: $tar,
      bundle_meta_sha256: $meta, dispatch_commit: $commit, dispatch_image: $image,
      migration_before: $before, migration_after: $after, schema_version: $schema, checksum: $checksum,
      postgres_version: $pg, prepared_at: $at, fixture_preparation: $fixture,
      seconds: {inputs: $inputs, stream: $stream, restore: $restore, migrate: $migrate, backfill: $backfill,
        quiet: $quiet, vacuum: $vacuum, checksum: $csum, total: $total}}' >"$rec"
  note "replay-prepare done: template $REPLAY_TEMPLATE; $(jq -c '{migration_before, migration_after, schema_version, checksum, fixture_preparation, seconds}' "$rec")"
}

# replay_residual_notes NOTES MANIFEST: the residual notes file NOTES, then two list lines from the
# seed check (seed.check) of the replay manifest MANIFEST: the anchors by placement rule, with the
# share on the nearest surviving block (placed approximately), and the versions whose size change
# has its sign flipped. A count that the check does not hold, or a MANIFEST that is not there,
# reads "not recorded", never 0.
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

# replay_codepaths DIR OFFSET: loadgen codepaths of the replay step DIR beside the outage: its
# heap profiles, the outage's cores and memory, the run's residual notes (replay_residual_notes of
# replay-residual.md and the prepared manifest, into <run>/replay-residual.md) and the window's
# offset from 22:55.
replay_codepaths() {
  local notes=$RUN_DIR/replay-residual.md
  replay_residual_notes "$here/replay-residual.md" "$RUN_DIR/replay-manifest.json" >"$notes" || return 1
  loadgen_local codepaths -step "$1" -out "$1" -heap-start "$1/heap-start.pprof" -heap-end "$1/heap-end.pprof" \
    -outage-cores "$OUTAGE_CORES" -outage-memory "$OUTAGE_MEMORY_GIB" -residual-notes "$notes" -window-offset "$2"
}

# run_replay NAME FROM TO PHASE: one replay step (see the header), into steps/NAME; with --typing
# (TYPING), browser typing into typing_docs_replay's documents, mapped through the reset
# database's public.loadtest_replay_ids; with --open-docs (OPEN_DOCS), the open-documents drive
# beside the replay, in the project of the replay bundle's state.json. It gives loadgen run no
# -heap-samples: the replay is compared on Dispatch's CPU over the window, and Dispatch writes any
# heap profile the harness asks for, so the heap of a replay is read at the window's edges alone
# (heap-start.pprof, heap-end.pprof).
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
  if [ -n "$OPEN_DOCS" ]; then
    OPEN_DOCS_PROJECT=$(jq -r '.project // empty' "$RUN_DIR/replay/bundle/state.json" 2>/dev/null || true)
    valid project "$OPEN_DOCS_PROJECT" ||
      die "replay $name: --open-docs seeds the drive into the replay bundle's project, and $RUN_DIR/replay/bundle/state.json names none"
    # The drive holds through the replay's warm-up (30 s), window and grace (20 s), and
    # DRIVE_BESIDE_EXTRA_SECONDS more.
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
  # What loadgen run reads under $LOADTEST_ROOT for the replay's inputs: the reset
  # (seed_dump_sha256) and the build (dispatch_commit).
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
  kube exec "$RUNNER_POD" -c runner -- /work/loadgen replay-verify-bundle -dir /work/bundle >/dev/null ||
    die "the bundle copied into the runner does not verify"
  runner_put "$dir/last-reset.json" /work/root/replay/last-reset.json
  runner_put "$dir/envoy-dispatch.json" /work/root/bin/envoy-dispatch.json
  runner_put "$dir/copy-meta.json" "/work/meta/$name.json"
  # Dispatch's GOMAXPROCS is its container's CPU limit, rounded up (Go's default in a cgroup).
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

# run_replay_logged ARGS: run_replay, so that a replay that dies leaves the run going.
run_replay_logged() { go_on "replay $1" run_replay "$@"; }

# ---- collect --------------------------------------------------------------------------------------

# zstd_compress: stdin to stdout as zstd (level 19), through the zstandard wheel at a pinned
# version; the worker image carries no zstd command. A fetch of its own keeps uv from reading the
# stream, so one that fails leaves it unread, and what it prints goes to stderr, since standard
# output is the archive. uv bounds only each request it sends (four tries of its 30 s timeout: about
# 125 s against an index that accepts and never answers), so the fetch is bounded at
# ZSTD_FETCH_SECONDS in all: a fetch into an empty cache takes about 2 s, and the bound leaves room
# for a slow index and for one of uv's own retries.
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

# pack_tar NAME ISSUE STAMP DIR PATH...: the PATHs under DIR as one zstd tar, split into parts
# under 24 MiB (upload/cluster-load-test-<run id>-raw-<NAME>.tar.zst.partNN: the run id, which
# begins with the run's date and time, keeps two runs of one day apart on the issue); with ISSUE,
# each part goes to that Dispatch issue. upload/NAME.packed keeps a copy of the file STAMP (the phase's list
# of steps) as it was at the last pack, so a tar packed and uploaded from the same list is left
# alone, and a list that gained a step, however soon after the last pack, packs again. The copy is
# compared, not the two files' times, since two steps of a phase can end within one tick of the
# file system's clock. With no STAMP, the tar is packed and uploaded again. A step's
# stored-order-evidence/ (document text, which a replay recreates from a production bundle) is left
# out: it stays on the pod, never uploaded.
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
      # --force, because a phase that packs again writes the same part names: the upload is
      # refused for a name the issue already holds, and the repack above is what makes that
      # second upload the one the reader wants.
      dispatch artifact --issue "$issue" --name "${part##*/}" --path "$part" --force >/dev/null ||
        die "dispatch artifact of ${part##*/} to $issue failed"
    done
    : >"$up/$name.uploaded"
    note "phase $name uploaded to $issue"
  fi
}

# pack_phase PHASE [ISSUE]: the phase's step directories (pack_tar), packed again only when the
# phase has run a step since.
pack_phase() {
  phase_dirs "$1"
  ((${#DIRS[@]})) || return 0
  pack_tar "$1" "${2:-}" "$RUN_DIR/phases/$1" "$RUN_DIR/steps" "${DIRS[@]##*/}"
}

# pack_results [ISSUE]: the phase results (pack_tar), packed and uploaded again on every collect:
# curves/, TABLES.md, STORED-ORDER.md, and each step's CODEPATHS.md and codepaths.json, which
# collect writes after the step's own phase was packed.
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

# collect_run [ISSUE]: the cross-step outputs, with every step in the order the steps ran:
# STORED-ORDER.md over every step directory, TABLES.md over the steps that wrote summary.json,
# loadgen curves over every step directory but the phase replay's, those that ran browser typing
# (browsertype.json: the curves run without it) and those the open-documents drive ran in (the
# phase open-docs, and each step with an open-docs.json, whose load ran beside the drive's) into
# <run>/curves, and loadgen codepaths in each step directory that holds summary.json (a step that
# wrote none has no profile;
# a replay step's as replay_codepaths runs it); then each phase's tar and the results tar. A
# failure is reported, the rest still runs, and collect_run returns 1. Every command here runs on
# this pod (loadgen, tar, dispatch artifact) and none reaches the copy, which is why collect may
# read a run the lock does not name (cmd_collect).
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

# ---- down -----------------------------------------------------------------------------------------

# down_run: remove the run's hold, stop its daemons, record each pod of the run the cluster
# disturbed (down_disturbed_pods), delete everything labelled with the run (the lock too, when it
# names this run), and wait until nothing of it is left; then print that listing. A run another PID
# namespace started has daemons this command cannot see, let alone stop: it says so, and they stop
# on their own, the heartbeat because the lock is gone and the sampler because the heartbeat is.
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
  down_disturbed_pods
  # The runner Job first, with --cascade=foreground, so its generated pod goes with it rather than
  # being orphaned by a background delete that returns before the pod is gone; --wait=false leaves
  # the poll below to wait for it. Its pod carries the run label too, but a background Job delete
  # would let the Job object vanish while its pod lingered.
  kube delete jobs -l "$RUN_LABEL=$RUN" --ignore-not-found --cascade=foreground --wait=false >/dev/null ||
    die "kubectl delete of run $RUN's runner Job failed"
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

# down_disturbed_pods: before down deletes the run's pods, the record of each one the cluster
# disturbed (disturbed_pods_json): into the run's last replay-mix step where that step wrote none,
# as one that stopped before its end did, else into the run's directory, and into the log alone
# where this pod holds no directory of the run. A listing that fails stops no teardown.
down_disturbed_pods() {
  local step="" file=""
  if [ -d "$RUN_DIR" ]; then
    file=$RUN_DIR/$DISTURBED_PODS_FILE
    [ ! -f "$RUN_DIR/phases/replay-mix" ] || step=$(tail -n 1 -- "$RUN_DIR/phases/replay-mix")
    if [ -n "$step" ] && [ -d "$RUN_DIR/steps/$step" ] && [ ! -e "$RUN_DIR/steps/$step/$DISTURBED_PODS_FILE" ]; then
      file=$RUN_DIR/steps/$step/$DISTURBED_PODS_FILE
    fi
  fi
  disturbed_pods_json "$file" down || true
}

# ---- subcommands ----------------------------------------------------------------------------------

cmd_up() {
  dispatch_env_split "$@"
  parse "$UP_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  trap up_exit EXIT
  exit_on_signal
  up_run
  trap - EXIT
}

# exit_on_signal: a HUP, INT or TERM ends the command with 128 plus the signal's number, so the EXIT
# trap set before it reads a stopped run as failed and tears it down, instead of reading the status
# of whatever command ran last. A Job pod that Kubernetes deletes gets the TERM, and so does each
# command of a run the hub's store watch stops, which says why (hub_store_stop_say).
exit_on_signal() {
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'hub_store_stop_say; exit 143' TERM
}

# up_exit: up's trap: the checker's scratch directory removed; a failure after the lock was taken
# names the command that removes what up made.
up_exit() {
  local rc=$?
  checker_tmp_remove
  if ((rc != 0)) && [ -n "${RUN_TAKEN:-}" ]; then
    note "up failed after it took the lock for run $RUN; cluster.sh down --namespace $NS --run $RUN removes what it made"
  fi
}

# up_session: RUN_SESSION, the session that runs up, which every pod of the copy names in its
# SESSION_LABEL label (The session label, above): the first of OMP_SESSION_ID,
# DISPATCH_SESSION_ID and PI_SESSION_ID that is set and not empty, named in one note. Dies, naming
# the variable, on a value that is no Kubernetes label value, which no pod could carry; empty,
# after one note that says so, when none of the three is set.
up_session() {
  local name
  RUN_SESSION=""
  for name in OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID; do
    [ -n "${!name:-}" ] || continue
    valid label_value "${!name}" ||
      die "up: $name '${!name}' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit), and every pod of the copy names the session that runs up in its $SESSION_LABEL label; set $name to the session's id, or unset it"
    RUN_SESSION=${!name}
    note "the copy's pods carry $SESSION_LABEL=$RUN_SESSION ($name), so the compute spend accounting charges their cost to that session"
    return 0
  done
  note "none of OMP_SESSION_ID, DISPATCH_SESSION_ID and PI_SESSION_ID is set, so the copy's pods carry no $SESSION_LABEL label and the compute spend accounting charges their cost to no session"
}

# resolve_runner_pod: the runner Job's one pod, once it is Ready. The Job's pod has a generated
# name, so up reads it here (get pod -l job-name=runner), refuses a count other than one pod, and
# records it in state.json (runner_pod) and in RUNNER_POD, which every later exec and cp of the
# run names (runner_exec, runner_put, the unguarded reads of the runner); a command run after up in
# a new shell reads it from state.json (set_run). Only up calls it, before it execs the runner.
resolve_runner_pod() {
  local out
  out=$(kube get pod -l "job-name=${P}runner" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}') ||
    die "up: kubectl could not read the runner Job's pod in $NS"
  local -a pods=()
  local p
  while IFS= read -r p; do [ -z "$p" ] || pods+=("$p"); done <<<"$out"
  ((${#pods[@]} == 1)) ||
    die "up: the runner Job has ${#pods[@]} pod(s) (${pods[*]:-none}), not one: its backoffLimit is 0 and its restartPolicy Never, so exactly one pod runs loadgen"
  RUNNER_POD=${pods[0]}
  # shellcheck disable=SC2016 # $p is a jq variable
  state_set '.runner_pod = $p' --arg p "$RUNNER_POD"
  note "the runner Job's pod is $RUNNER_POD; every exec and cp of this run names it"
}

# UP_VALUE_FLAGS: up's value flags, which tenfold takes beside its own; UP_LAYOUT_FLAGS, the layout's,
# among them; UP_BOOLEAN_FLAGS, up's boolean flags, which tenfold takes too; UP_SAMPLE_FLAGS, the
# flags of up that name a sample of production's record of the named day. REPLAY_MIX_VALUE_FLAGS:
# replay-mix's value flags but --namespace and --run, which tenfold takes too.
UP_LAYOUT_FLAGS="layout api-replicas api-cpu api-memory api-pools worker-replicas worker-cpu worker-memory worker-pools"
UP_SAMPLE_FLAGS="chat-sample gateway-sample broker-sample merge-window-sample identity-sample legion-sample file-store-sample"
UP_VALUE_FLAGS="namespace storage-class dispatch-commit dispatch-image pg-major production-repo pg-volume source-size-gib claim-multiple pg-cpu pg-memory pg-compute-class dispatch-memory listener-image stored-order-source stored-order-checker-commit browsertype-commit database db-host db-port db-instance db-login-secret prod-address instance-prefix github-fake github-fake-image chat-no-record gateway-no-record broker-no-record merge-window-no-record identity-no-record grace-seconds prestop-seconds file-store-no-record file-store-latency mix $UP_SAMPLE_FLAGS $UP_LAYOUT_FLAGS"
UP_BOOLEAN_FLAGS="ci-revisions-seed no-migrate-job db-empty"
REPLAY_MIX_VALUE_FLAGS="mix rate-multiple session-multiple mix-hour duration warmup probe hot-set-relations fault-delay fault-plant kill-at kill rollout-at to-commit to-image drain-at drain rollback-after-ddl fleet fleet-image mix-change merges-per-day merge-views background-multiple embed-sample embed-no-record stub-embed-latency stub-embed-documents-latency embed-query-delays phase-duration phase-pending embed-pending background-base webhook-rates webhook-no-record"

# layout_opts MEMORY: --layout and its Deployments' flags into LAYOUT and LAYOUT_DEPLOYMENTS
# (state.json's layout and deployments), MEMORY being --dispatch-memory's: layout all is the one
# Deployment dispatch of every role at 1 replica, production's 16 CPU and MEMORY, and takes no
# Deployment's flag; layout split is the Deployment dispatch of api,rooms and the Deployment
# dispatch-worker of worker (layout_role). Each refusal names its flag, before anything is created.
layout_opts() {
  local memory=$1 role f api worker
  LAYOUT=${OPT[layout]:-all}
  case $LAYOUT in
    all)
      for role in api worker; do
        for f in replicas cpu memory pools; do
          [ -z "${OPT[$role-$f]:-}" ] || die "up: --$role-$f is only for --layout split, where the $role role has a Deployment of its own"
        done
      done
      # shellcheck disable=SC2016 # $cpu, $m and $n are jq's variables
      LAYOUT_DEPLOYMENTS=$(jq -cn --arg cpu "$DISPATCH_CPU_DEFAULT" --arg m "$memory" --arg n "${P}dispatch" '[{name: $n, roles: ["all"], replicas: 1, cpu: $cpu, memory: $m, pools: {}}]')
      ;;
    split)
      api=$(layout_role api "${P}dispatch" api,rooms "$memory")
      worker=$(layout_role worker "$DISPATCH_WORKER" worker "$memory")
      LAYOUT_DEPLOYMENTS="[$api,$worker]"
      ;;
    *) die "up: --layout '$LAYOUT' is not all (one Deployment of every role) or split (a Deployment of api,rooms and one of worker)" ;;
  esac
}

# layout_role ROLE NAME ROLES MEMORY: the Deployment NAME of layout split that runs ROLES, as a JSON
# object, from --ROLE-replicas (default 1), --ROLE-cpu (whole cores or millicores, default 16),
# --ROLE-memory (default MEMORY) and --ROLE-pools (SETTING=SIZE,..., each SETTING one of
# INFRA-7369's DISPATCH_POOL_SIZE_* and given once, the outbox and display tree fill pools for
# worker alone).
layout_role() {
  local role=$1 name=$2 roles_csv=$3 replicas=${OPT[$1-replicas]:-1} cpu=${OPT[$1-cpu]:-$DISPATCH_CPU_DEFAULT}
  local memory=${OPT[$1-memory]:-$4} spec=${OPT[$1-pools]:-} pools='{}' pairs=() pair setting size
  [[ $replicas =~ ^[1-9][0-9]?$ ]] || die "up: --$role-replicas '$replicas' is not a whole number from 1 to 99"
  valid dispatch_cpu "$cpu" || die "up: --$role-cpu '$cpu' is not whole cores from 1 to 99 or millicores (for example 8 or 7500m)"
  valid dispatch_memory "$memory" || die "up: --$role-memory '$memory' is not a whole number of Gi from 1 to 96 (for example 16Gi)"
  if [ -n "$spec" ]; then
    IFS=, read -r -a pairs <<<"$spec"
    for pair in "${pairs[@]}"; do
      setting=${pair%%=*} size=${pair#*=}
      [[ $pair == *=* && " ${POOL_SETTINGS[*]} " == *" $setting "* ]] ||
        die "up: --$role-pools '$spec' holds '$pair', which is not SETTING=SIZE with SETTING one of ${POOL_SETTINGS[*]}"
      valid pool_size "$size" || die "up: --$role-pools '$spec' gives $setting '$size', not a whole number from 1 to 99999"
      [[ $roles_csv == worker || $POOL_WORKER_ONLY != *" $setting "* ]] ||
        die "up: --$role-pools '$spec' sizes $setting, a pool the $roles_csv Deployment does not open (it opens for worker alone)"
      [ "$(jq -r --arg s "$setting" 'has($s)' <<<"$pools")" = false ] || die "up: --$role-pools '$spec' gives $setting twice"
      # shellcheck disable=SC2016 # $s and $n are jq's variables
      pools=$(jq -c --arg s "$setting" --arg n "$size" '. + {($s): $n}' <<<"$pools")
    done
  fi
  # shellcheck disable=SC2016 # $n, $r, $c, $m, $p and $roles are jq's variables
  jq -cn --arg n "$name" --arg roles "$roles_csv" --argjson r "$replicas" --arg c "$cpu" --arg m "$memory" --argjson p "$pools" \
    '{name: $n, roles: ($roles | split(",")), replicas: $r, cpu: $c, memory: $m, pools: $p}'
}

# cloudsql_opts: --database and, for cloudsql, the database outside the pod that the run names by
# address and login. It sets DATABASE (incluster or cloudsql) and, for cloudsql, CS_HOST and CS_PORT
# (its address), CS_INSTANCE (its Cloud SQL instance, which the guard holds to --instance-prefix and
# the judge reads Cloud Monitoring by), CS_LOGIN_SECRET (the Secret in the run's namespace whose
# keys user and password are its login), and CS_PROD_ADDRESS and CS_INSTANCE_PREFIX (the guard's
# inputs). up reads nothing of Google and no value of the Secret: Dispatch and the runner read the
# login from it as secretKeyRef env. No private name is a default. --db-empty says the instance holds
# no database dispatch yet (a new one that cluster.sh restore loads). The incluster path refuses
# every cloudsql flag.
cloudsql_opts() {
  DATABASE=${OPT[database]:-incluster}
  local f
  case $DATABASE in
    incluster)
      for f in db-host db-port db-instance db-login-secret prod-address instance-prefix db-empty; do
        [ -z "${OPT[$f]:-}" ] || die "up: --$f is only for --database cloudsql"
      done
      # The in-cluster guard (loadgen copy -check-target -target incluster) reads the namespace's
      # one lock and Postgres Service, so a run with a name of its own takes a database outside it.
      [ -z "$RUN_NAME" ] || die "up: a run with a name of its own (LOADTEST_RUN_NAME $RUN_NAME) takes --database cloudsql"
      return 0
      ;;
    cloudsql) ;;
    *) die "up: --database '$DATABASE' is not incluster or cloudsql" ;;
  esac
  CS_HOST=${OPT[db-host]:-} CS_PORT=${OPT[db-port]:-5432} CS_INSTANCE=${OPT[db-instance]:-}
  CS_LOGIN_SECRET=${OPT[db-login-secret]:-}
  CS_PROD_ADDRESS=${OPT[prod-address]:-}
  CS_INSTANCE_PREFIX=${OPT[instance-prefix]:-}
  [ -n "$CS_HOST" ] || die "up --database cloudsql: --db-host <ip> is required: the address of the database the run names"
  valid ip "$CS_HOST" || die "up: --db-host '$CS_HOST' is not an IP address"
  valid port "$CS_PORT" || die "up: --db-port '$CS_PORT' is not a port"
  [ -n "$CS_INSTANCE" ] || die "up --database cloudsql: --db-instance <name> is required: the database's Cloud SQL instance, which the guard and the judge's Cloud Monitoring read name"
  valid gcpname "$CS_INSTANCE" || die "up: --db-instance '$CS_INSTANCE' is not an instance name"
  [ -n "$CS_LOGIN_SECRET" ] || die "up --database cloudsql: --db-login-secret <name> is required: the Secret in $NS whose keys user and password are the database's login"
  valid pod "$CS_LOGIN_SECRET" || die "up: --db-login-secret '$CS_LOGIN_SECRET' is not a Secret name"
  [ -n "$CS_PROD_ADDRESS" ] || die "up --database cloudsql: --prod-address <ip> is required: production's Cloud SQL IP the guard refuses"
  valid ip "$CS_PROD_ADDRESS" || die "up: --prod-address '$CS_PROD_ADDRESS' is not an IP address"
  [ "$CS_HOST" != "$CS_PROD_ADDRESS" ] || die "up: --db-host $CS_HOST is production's address (--prod-address)"
  [ -n "$CS_INSTANCE_PREFIX" ] || die "up --database cloudsql: --instance-prefix <prefix> is required: the instance-name prefix the guard requires"
  valid gcpname "$CS_INSTANCE_PREFIX" || die "up: --instance-prefix '$CS_INSTANCE_PREFIX' is not an instance-name prefix"
}

# up_run: up from OPT (also all's first phase).
up_run() {
  local sc=${OPT[storage-class]:-} commit=${OPT[dispatch-commit]:-} major=${OPT[pg-major]:-}
  local so_source=${OPT[stored-order-source]:-} so_checker=${OPT[stored-order-checker-commit]:-} bt_commit=${OPT[browsertype-commit]:-}
  local pg_volume=${OPT[pg-volume]:-$PG_VOLUME_DEFAULT} dispatch_memory=${OPT[dispatch-memory]:-$DISPATCH_MEMORY_DEFAULT}
  local pg_cpu=${OPT[pg-cpu]:-$PG_CPU_DEFAULT} pg_memory=${OPT[pg-memory]:-$PG_MEMORY_DEFAULT}
  local pg_class=${OPT[pg-compute-class]:-$PG_COMPUTE_CLASS_DEFAULT}
  [ "$pg_class" != none ] || pg_class=""
  PRODUCTION_REPO=${OPT[production-repo]:-}
  local tool tools=(kubectl jq curl gh go git setsid timeout sha256sum awk tar gzip base64)
  # In-cluster mode runs on the pod's ServiceAccount token and builds nothing, so it needs no gh,
  # no go and no git.
  [ -z "$IN_CLUSTER" ] || tools=(kubectl jq curl setsid timeout sha256sum awk tar gzip base64)
  for tool in "${tools[@]}"; do
    command -v "$tool" >/dev/null || die "up needs $tool on PATH"
  done
  [ -n "$sc" ] || die "up: --storage-class is required (for GKE: premium-rwo)"
  valid storage_class "$sc" || die "up: --storage-class '$sc' is not a storage class name"
  # The quota beside the hub's claims, each HUB_CLAIM_GI: the default up alone makes, or the claim
  # tenfold sized from its run's inputs (HUB_CLAIM_WHY says so).
  local hub_claims=$((${#HUB_PODS[@]} * HUB_CLAIM_GI))
  PG_VOLUME_MAX_GI=$((PG_QUOTA_STORAGE_GI - hub_claims))
  ((PG_VOLUME_MAX_GI > 0)) ||
    die "up: the hub's ${#HUB_PODS[@]} claims of ${HUB_CLAIM_GI}Gi, ${hub_claims}Gi, leave nothing of the namespace's quota (requests.storage ${PG_QUOTA_STORAGE_GI}Gi)${HUB_CLAIM_WHY}"
  # The claim of a run at a multiple: --source-size-gib (the source's size on disk) and
  # --claim-multiple (the largest multiple the copy may take) give the copy at that multiple with
  # 30% free, ceil(size * multiple / PG_CLAIM_FILL) Gi, in place of --pg-volume; the copy refuses a
  # chosen multiple above it (-max-multiple).
  UP_CLAIM_MULTIPLE=""
  if [ -n "${OPT[source-size-gib]:-}${OPT[claim-multiple]:-}" ]; then
    [ -z "${OPT[pg-volume]:-}" ] || die "up: --pg-volume and --source-size-gib/--claim-multiple both size the Postgres claim; give one or the other"
    [ -n "${OPT[source-size-gib]:-}" ] && [ -n "${OPT[claim-multiple]:-}" ] ||
      die "up: --source-size-gib and --claim-multiple size the claim together: the source's size on disk in GiB and the largest multiple the copy may take"
    valid gib "${OPT[source-size-gib]}" || die "up: --source-size-gib '${OPT[source-size-gib]}' is not a number of GiB above 0 (for example 642.6)"
    valid multiple "${OPT[claim-multiple]}" || die "up: --claim-multiple '${OPT[claim-multiple]}' is not a whole number from 1 to 100"
    UP_CLAIM_MULTIPLE=${OPT[claim-multiple]}
    pg_volume=$(awk -v s="${OPT[source-size-gib]}" -v m="$UP_CLAIM_MULTIPLE" -v f="$PG_CLAIM_FILL" \
      'BEGIN { v = s * m / f; c = int(v); if (c < v) c++; printf "%dGi", c }')
    ((${pg_volume%Gi} <= PG_VOLUME_MAX_GI)) ||
      die "up: the claim for a ${OPT[source-size-gib]} GiB source at multiple $UP_CLAIM_MULTIPLE with 30% free is $pg_volume, more than the ${PG_VOLUME_MAX_GI}Gi the namespace's quota leaves for the Postgres claim (requests.storage ${PG_QUOTA_STORAGE_GI}Gi, of which the hub's ${#HUB_PODS[@]} claims of ${HUB_CLAIM_GI}Gi take ${hub_claims}Gi)${HUB_CLAIM_WHY}"
  fi
  valid volume "$pg_volume" ||
    die "up: --pg-volume '$pg_volume' is not a whole number of Gi (for example $PG_VOLUME_DEFAULT)"
  ((${pg_volume%Gi} <= PG_VOLUME_MAX_GI)) ||
    die "up: --pg-volume $pg_volume is more than the ${PG_VOLUME_MAX_GI}Gi the namespace's quota leaves for the Postgres claim (requests.storage ${PG_QUOTA_STORAGE_GI}Gi, of which the hub's ${#HUB_PODS[@]} claims of ${HUB_CLAIM_GI}Gi take ${hub_claims}Gi)${HUB_CLAIM_WHY}"
  valid cpu "$pg_cpu" || die "up: --pg-cpu '$pg_cpu' is not a whole number of CPUs from 1 to 99 (default $PG_CPU_DEFAULT): the Postgres pod's tier"
  valid memory "$pg_memory" || die "up: --pg-memory '$pg_memory' is not a whole number of Gi (default $PG_MEMORY_DEFAULT): the Postgres pod's tier"
  [ -z "$pg_class" ] || valid label_value "$pg_class" ||
    die "up: --pg-compute-class '$pg_class' is not a ComputeClass name, or none (default $PG_COMPUTE_CLASS_DEFAULT)"
  valid dispatch_memory "$dispatch_memory" ||
    die "up: --dispatch-memory '$dispatch_memory' is not a whole number of Gi from 1 to 96 (for example 21Gi; default $DISPATCH_MEMORY_DEFAULT): Dispatch's memory request and limit"
  layout_opts "$dispatch_memory"
  local grace=${OPT[grace-seconds]:-$GRACE_SECONDS_DEFAULT} prestop=${OPT[prestop-seconds]:-$PRESTOP_SECONDS_DEFAULT}
  valid seconds "$grace" || die "up: --grace-seconds '$grace' is not a whole number of seconds from 0 to 9999 (default $GRACE_SECONDS_DEFAULT, production's)"
  valid seconds "$prestop" || die "up: --prestop-seconds '$prestop' is not a whole number of seconds from 0 to 9999 (default $PRESTOP_SECONDS_DEFAULT, production's)"
  ((prestop <= grace)) ||
    die "up: --prestop-seconds $prestop is above --grace-seconds $grace: the kubelet spends the preStop wait inside the grace period, so a wait it does not cover ends in a kill"
  [ -n "$commit" ] || die "up: --dispatch-commit is required: the 40-hex commit whose envoy image Dispatch runs"
  valid commit "$commit" || die "up: --dispatch-commit '$commit' is not a full 40-hex commit sha"
  case $major in
    18) ;;
    "") die "up: --pg-major is required: 18, production's Postgres major" ;;
    *) die "up: --pg-major '$major' is not 18, the only major with a pinned pgvector-textsearch image" ;;
  esac
  if [ -n "$IN_CLUSTER" ]; then
    [ -z "$PRODUCTION_REPO" ] || valid repo "$PRODUCTION_REPO" || die "up: --production-repo '$PRODUCTION_REPO' is not owner/repo"
  else
    [ -n "$PRODUCTION_REPO" ] || die "up: --production-repo is required: the owner/repo whose main pins production's Dispatch"
    valid repo "$PRODUCTION_REPO" || die "up: --production-repo '$PRODUCTION_REPO' is not owner/repo"
  fi
  HOLDER_POD=$(hostname)
  valid pod "$HOLDER_POD" || die "up: this pod's name '$HOLDER_POD' is not a pod name"
  valid uid "${POD_UID:-}" || die "up: POD_UID ('${POD_UID:-}') is not a pod uid; the lock names its holder's uid (a Legion pod sets POD_UID)"
  valid issue "${LEGION_ISSUE:-}" || die "up: LEGION_ISSUE ('${LEGION_ISSUE:-}') is not an issue key; the lock names it (a Legion pod sets LEGION_ISSUE)"
  cloudsql_opts
  up_session
  github_fake_opts
  stand_in_sample_opts
  legion_file_store_opts
  [ -z "${OPT[mix]:-}" ] || [ -f "${OPT[mix]}" ] || die "up: --mix '${OPT[mix]}' is not a file"
  # The head's image: by digest as --dispatch-image in in-cluster mode (no gh walk), refused outside
  # it, where image_for_commit walks to it. --dispatch-image answers image_for_commit for this run's
  # build commit.
  incluster_arm_image up "$commit" dispatch-image
  if [ -n "$IN_CLUSTER" ]; then
    [ -z "$so_source$so_checker$bt_commit" ] ||
      die "up (in-cluster): --stored-order-source, --stored-order-checker-commit and --browsertype-commit each need a go/git build, which in-cluster mode has not; the in-cluster runs (copy, replay-mix, tenfold) run no stored-order check and no browser typing"
  else
    stored_order_args "$commit" "$so_source" "$so_checker"
  fi
  prebuilt_valid LOADTEST_CLUSTER_LOADGEN up
  [ -n "$IN_CLUSTER" ] || prebuilt_valid LOADTEST_CLUSTER_CHECKER up
  prebuilt_valid LOADTEST_CLUSTER_FIXTUREBUCKETS up
  if [ -n "$bt_commit" ]; then
    valid commit "$bt_commit" || die "up: --browsertype-commit '$bt_commit' is not a full 40-hex commit sha"
    commit_source browsertype-commit "$bt_commit" packages/envoy/loadtest/browsertype \
      "so it has no browsertype for browser typing (INFRA-707)"
  fi

  # Production's facts, from the production repository's main. In-cluster mode reads none over gh: it
  # trusts --pg-major and requires --listener-image.
  local prod_major listener_ref=${OPT[listener-image]:-}
  if [ -n "$IN_CLUSTER" ]; then
    [ -n "$listener_ref" ] || die "up (in-cluster): --listener-image <ref> is required: in-cluster mode reads no production Pulumi file over gh"
  else
    prod_major=$(production_file dispatch/main.go | sed -n 's/^[[:space:]]*databaseVersion[[:space:]]*=[[:space:]]*"POSTGRES_\([0-9][0-9]*\)".*$/\1/p' | head -n1)
    [ -n "$prod_major" ] || die "up: $PRODUCTION_REPO main's dispatch/main.go holds no databaseVersion = \"POSTGRES_<n>\""
    [ "$prod_major" = "$major" ] || die "up: --pg-major $major differs from production's Postgres $prod_major ($PRODUCTION_REPO main, dispatch/main.go databaseVersion POSTGRES_$prod_major); the copy runs production's major"
    if [ -z "$listener_ref" ]; then
      listener_ref=$(production_file dispatch/Pulumi.prod.yaml | sed -n 's/^[[:space:]]*[A-Za-z0-9_.-]*:listenerImage:[[:space:]]*"\{0,1\}\([^"[:space:]]*\)"\{0,1\}.*$/\1/p' | head -n1)
      [ -n "$listener_ref" ] || die "up: $PRODUCTION_REPO main's dispatch/Pulumi.prod.yaml holds no <project>:listenerImage; give --listener-image"
    fi
  fi

  # Every image by digest, before anything is created.
  local dispatch_image listener_image socat_image runner_image nats_images
  dispatch_image=$(image_for_commit "$commit")
  # tenfold --seed-image: that older build makes the seed, so up starts it; the head's image is still
  # resolved above, so a head with none is refused before anything, and tenfold_seed redeploys it.
  [ -z "${OPT[seed-image]:-}" ] || dispatch_image=${OPT[seed-image]}
  listener_image=$(resolve_image "$listener_ref") || die "up: the listener image does not resolve"
  socat_image=$(resolve_image "$SOCAT_IMAGE") || die "up: the pprof sidecar image does not resolve"
  runner_image=$(resolve_image "$RUNNER_IMAGE") || die "up: the runner image does not resolve"
  nats_images=$(nats_manifest_images) || die "up: manifests/nats.yaml names an image that does not resolve"

  # The stored-order checker, before the lock, so a checker that does not build is refused.
  # In-cluster mode builds none (no go/git); it only makes the scratch directory the loadgen install
  # below uses, and records no stored_order.
  if [ -z "$IN_CLUSTER" ]; then
    stored_order_build "$commit" "$so_source" "$so_checker"
  else
    (umask 077 && mkdir -p -- "$CLUSTER_ROOT") || die "up: cannot create $CLUSTER_ROOT"
    CHECKER_TMP=$(mktemp -d "$CLUSTER_ROOT/.checker.XXXXXX") || die "up: cannot create a scratch directory in $CLUSTER_ROOT"
    STORED_ORDER_STATE=null
  fi
  # browsertype too, before the lock, so a driver that does not build or whose -help lists no
  # -protect or no -person is refused with nothing taken.
  if [ -n "$bt_commit" ]; then
    note "building browsertype (static) of commit $bt_commit, for browser typing"
    build_at_commit "$bt_commit" ./loadtest/browsertype "$CHECKER_TMP/browsertype" || die "up: go build of browsertype at commit $bt_commit failed"
    local bt_help
    bt_help=$("$CHECKER_TMP/browsertype" -help 2>&1 || true)
    [[ $bt_help == *-protect* ]] ||
      die "up: browsertype of commit $bt_commit has no -protect flag: it would type into loadgen's '$TYPING_PROTECT' paragraph and fail every later edit and upload of the typed documents; give a commit of INFRA-707's driver that has -protect"
    [[ $bt_help == *-person* ]] ||
      die "up: browsertype of commit $bt_commit has no -person flag: Dispatch admits only the identity service's person into a document room (sjawhar/legion#2541), so a driver that connects with the copy's agent token types nothing; give a commit of INFRA-707's driver at or after 67ac05a4, which takes -person and -identity-header"
    [[ $bt_help == *LOADTEST_SIGN_IN_ISSUER* ]] ||
      die "up: browsertype of commit $bt_commit signs no person in (its -help names no LOADTEST_SIGN_IN_ISSUER): the copy's Dispatch takes a person from Google sign-in alone, so its peers would open no room; give a commit whose browsertype signs its peers in through loadtest/signin"
  fi
  # loadgen too, before the lock: once the lock is taken up mints the copy's token issuer with its
  # oidc-mint (mint_identity), so a loadgen that does not build, or answers no oidc-mint -sub, is
  # refused with nothing taken (loadgen_mints), a prebuilt one (LOADTEST_CLUSTER_LOADGEN) as well.
  # In-cluster mode has no go: it uses the image's baked static loadgen (INCLUSTER_LOADGEN), which
  # LOADTEST_CLUSTER_LOADGEN overrides.
  local loadgen_src=${LOADTEST_CLUSTER_LOADGEN:-}
  [ -z "$IN_CLUSTER" ] || loadgen_src=${loadgen_src:-$INCLUSTER_LOADGEN}
  if [ -n "$loadgen_src" ]; then
    note "loadgen: the prebuilt $loadgen_src, the run's; nothing is built here"
    install -m 755 -- "$loadgen_src" "$CHECKER_TMP/loadgen" ||
      die "up: copying the prebuilt loadgen $loadgen_src failed"
  else
    note "building loadgen (static), the run's"
    (cd -- "$ENVOY_DIR" && CGO_ENABLED=0 go build -o "$CHECKER_TMP/loadgen" ./loadtest) || die "up: go build of loadgen failed"
  fi
  loadgen_mints "$CHECKER_TMP/loadgen"
  # Each stand-in's answer time, so a sample loadgen refuses stops up with nothing taken.
  local chat_answers broker_answer merge_window_answer="" identity_answer
  chat_answers=$(stand_in_describe up "$CHECKER_TMP/loadgen" chat '.chat, .model_gateway' chat-sample=-sample chat-no-record=-no-record \
    gateway-sample=-gateway-sample gateway-no-record=-gateway-no-record) || exit 1
  broker_answer=$(stand_in_describe up "$CHECKER_TMP/loadgen" broker . broker-sample=-sample broker-no-record=-no-record) || exit 1
  if [ -n "$GITHUB_FAKE_LATENCY" ]; then
    merge_window_answer=$(stand_in_describe up "$CHECKER_TMP/loadgen" merge-window . merge-window-sample=-sample merge-window-no-record=-no-record) || exit 1
  fi
  identity_answer=$(stand_in_describe up "$CHECKER_TMP/loadgen" identity . identity-sample=-sample identity-no-record=-no-record) || exit 1
  local legion_answer="" file_store_answer
  [ -z "${OPT[legion-sample]:-}" ] || legion_answer=$(stand_in_describe up "$CHECKER_TMP/loadgen" legion .legion legion-sample=-sample) || exit 1
  file_store_answer=$(stand_in_describe up "$CHECKER_TMP/loadgen" file-store . file-store-sample=-sample file-store-no-record=-no-record \
    file-store-latency=-latency) || exit 1
  # Each sample's named day: held to --mix's here where up is given the mix (tenfold gives it its
  # own), and kept in state.json (named_days), against which replay-mix holds its mix.
  local named_days='{}' flag day
  # shellcheck disable=SC2086 # one flag a word
  [ -z "${OPT[mix]:-}" ] || named_day_check up "${OPT[mix]}" $UP_SAMPLE_FLAGS
  for flag in $UP_SAMPLE_FLAGS; do
    [ -n "${OPT[$flag]:-}" ] || continue
    day=$(named_day "${OPT[$flag]}" file) || die "up: --$flag '${OPT[$flag]}' states no named day (from and to, or day)"
    # shellcheck disable=SC2016 # $f and $d are jq's variables
    named_days=$(jq -c --arg f "$flag" --arg d "$day" '. + {($f): $d}' <<<"$named_days")
  done

  set_run "lt-$(date -u +%Y%m%dt%H%M%S)-$(random_hex 2)"
  kube_lock_take
  RUN_TAKEN=1
  note "took the lock $LOCK in $NS for run $RUN"
  (umask 077 && mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps")
  register_command
  [ -n "$IN_CLUSTER" ] || mv -- "$CHECKER_TMP/envoy-dispatch" "$STORED_ORDER_BIN" || die "moving the stored-order checker into $STORED_ORDER_BIN failed"
  [ -z "$bt_commit" ] || mv -- "$CHECKER_TMP/browsertype" "$BROWSERTYPE_BIN" || die "moving browsertype into $BROWSERTYPE_BIN failed"
  mv -- "$CHECKER_TMP/loadgen" "$LOADGEN" || die "moving loadgen into $LOADGEN failed"
  checker_tmp_remove
  # The copy's own token issuer, inside the namespace, since the namespace's pods reach nothing
  # outside it, the cluster's own issuer among the rest (mint_identity, manifests/oidc-issuer.yaml).
  local oidc_issuer=http://${P}oidc-issuer.$NS.svc:8080
  local tier
  tier=$(pg_tier "$pg_cpu" "${pg_memory%Gi}")
  tier=$(jq -c --arg v "$pg_volume" --arg c "$pg_class" --arg m "${UP_CLAIM_MULTIPLE:-}" \
    '. + {volume: $v, compute_class: (if $c == "" then null else $c end), claim_multiple: (if $m == "" then null else ($m | tonumber) end)}' <<<"$tier")
  # The eight credentials are files jq reads (--rawfile from a pipe random_hex, or base64 for the
  # Web Push key, writes, which ends in no newline), never arguments: an argument of jq is readable
  # by every user of this pod while it runs (/proc/<pid>/cmdline).
  (umask 077 && jq -n --arg ns "$NS" --arg run "$RUN" --arg sc "$sc" --arg commit "$commit" --arg major "$major" \
    --arg issuer "$oidc_issuer" \
    --argjson stored_order "$STORED_ORDER_STATE" \
    --arg repo "$PRODUCTION_REPO" --arg incluster "$IN_CLUSTER" --arg created "$(utc_now)" --arg holder "$HOLDER_POD" --arg pidns "$(pid_ns)" \
    --arg session "$RUN_SESSION" --arg dispatch_memory "$dispatch_memory" --arg database "$DATABASE" \
    --arg layout "$LAYOUT" --argjson deployments "$LAYOUT_DEPLOYMENTS" --argjson grace "$grace" --argjson prestop "$prestop" \
    --arg no_migrate_job "${OPT[no-migrate-job]:-}" --arg seed_image "${OPT[seed-image]:-}" --argjson dispatch_env "$DISPATCH_ENV_JSON" \
    --arg csh "${CS_HOST:-}" --arg csp "${CS_PORT:-}" --arg csi "${CS_INSTANCE:-}" --arg csl "${CS_LOGIN_SECRET:-}" \
    --arg csa "${CS_PROD_ADDRESS:-}" --arg csx "${CS_INSTANCE_PREFIX:-}" \
    --arg dispatch "$dispatch_image" --arg listener "$listener_image" --arg listener_ref "$listener_ref" \
    --arg pg "$PG_IMAGE" --arg socat "$socat_image" --arg runner "$runner_image" --argjson nats "$nats_images" \
    --argjson tier "$tier" --rawfile pgpw <(random_hex 24) --rawfile dt <(random_hex 32) --rawfile lt <(random_hex 32) \
    --argjson chat_answers "$chat_answers" --arg stub_merge_window "$merge_window_answer" --rawfile ct <(random_hex 32) \
    --argjson identity_answer "$identity_answer" --rawfile sic <(random_hex 32) \
    --argjson broker_answer "$broker_answer" --rawfile bt <(random_hex 32) \
    --rawfile sk <(random_hex 32) --rawfile pvk <(head -c 32 /dev/urandom | base64 -w0 | tr '+/' '-_' | tr -d '=') \
    '{namespace: $ns, run: $run, storage_class: $sc, dispatch_commit: $commit, oidc_issuer: $issuer,
      pg_major: $major, production_repo: (if $repo == "" then null else $repo end), in_cluster: ($incluster != ""), created: $created, holder_pod: $holder, pid_ns: $pidns,
      session: (if $session == "" then null else $session end), database: $database,
      cloudsql: (if $database == "cloudsql" then {host: $csh, port: $csp, instance: $csi, login_secret: $csl,
        prod_address: $csa, instance_prefix: $csx} else null end),
      images: ({dispatch: $dispatch, listener: $listener, postgres: $pg, socat: $socat, runner: $runner} + $nats),
      image_sources: {listener: $listener_ref}, postgres: $tier, dispatch_memory: $dispatch_memory, stored_order: $stored_order, browsertype: null,
      layout: $layout, deployments: $deployments, dispatch_env: $dispatch_env, grace_seconds: $grace, prestop_seconds: $prestop,
      migrate_job: ($no_migrate_job == ""), migrate_step: null, seed_image: (if $seed_image == "" then null else $seed_image end),
      stub_chat: $chat_answers.chat, stub_model_gateway: $chat_answers.model_gateway, stub_broker: $broker_answer,
      stub_merge_window: (if $stub_merge_window == "" then null else ($stub_merge_window | fromjson) end),
      stub_identity: $identity_answer,
      secrets: {pg_password: $pgpw, dispatch_token: $dt, listener_token: $lt, signing_key: $sk, push_vapid_key: $pvk, stub_chat_token: $ct, stub_broker_token: $bt,
        sign_in_client_secret: $sic}}' >"$STATE")
  chmod 600 "$STATE"
  # shellcheck disable=SC2016 # $c, $b, $d and $n are jq's variables
  state_set '.hub_claim_gi = $c | .hub_claim_bytes = (if $b == "" then null else ($b | tonumber) end) | .runner_deadline_seconds = $d | .named_days = $n' \
    --argjson c "$HUB_CLAIM_GI" --arg b "$HUB_CLAIM_BYTES" --argjson d "$(job_pod_deadline "$RUNNER_DEADLINE_SECONDS")" --argjson n "$named_days"
  # The stand-ins' samples, which the runner (stub-chat, stub-broker, stub-identity, stub-file-store)
  # and ConfigMap stub-merge-window-sample take from here.
  local sample
  for sample in chat gateway broker merge-window identity file-store; do
    [ -z "${OPT[$sample-sample]:-}" ] || install -m 600 -- "${OPT[$sample-sample]}" "$RUN_DIR/tmp/$sample-sample.json" ||
      die "up: copying --$sample-sample into $RUN_DIR/tmp failed"
  done
  # The run's throwaway App for the GitHub fake: a client id and a key generated here, and the
  # secret the copy's listener checks GitHub's webhooks against (its GitHub route), each kept in
  # state.json (mode 600) and the run's Secret alone, read by jq from a pipe, never an argument.
  if [ -n "$GITHUB_FAKE_LATENCY" ]; then
    # shellcheck disable=SC2016 # $l, $i, $c, $s, $k and $w are jq's variables
    state_set '.github_fake = {latency: $l, image: $i, client_id: $c, cancel_client_id: $cc, ci_revisions_seed: ($s == "1"), repos: null} | .secrets.github_app_pem_b64 = $k | .secrets.cancel_app_pem_b64 = $ck | .secrets.github_webhook_secret = $w' \
      --arg l "$GITHUB_FAKE_LATENCY" --arg i "$GITHUB_FAKE_IMAGE" --arg c "Iv1.$(random_hex 8)" --arg cc "Iv1.$(random_hex 8)" --arg s "${OPT[ci-revisions-seed]:-}" \
      --rawfile k <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0) \
      --rawfile ck <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | base64 -w0) --rawfile w <(random_hex 32)
    [ "$(state '.secrets.github_app_pem_b64 | length')" -gt 100 ] && [ "$(state '.secrets.cancel_app_pem_b64 | length')" -gt 100 ] ||
      die "up: openssl genpkey made no App key for the GitHub fake"
  fi
  # The Legion daemons' stand-in, for a run given --legion-sample: its answer time, the sample's
  # projects and a throwaway bearer for each; and the file store's answer time and its throwaway
  # service account of the copy's own universe, an RSA key openssl makes. state.json (mode 600) and
  # the run's Secrets alone keep them, each read by jq from a pipe, never an argument.
  if [ -n "$legion_answer" ]; then
    # shellcheck disable=SC2016 # $a and $t are jq's variables
    state_set '.stub_legion = $a.legion | .stub_legion_projects = $a.projects
        | ($t | split("\n") | map(select(. != ""))) as $tk | .secrets.stub_legion_tokens = ([$a.projects | to_entries[] | {(.value.project): $tk[.key]}] | add)' \
      --argjson a "$legion_answer" --rawfile t <(for _ in $(jq -r '.projects[].project' <<<"$legion_answer"); do random_hex 32; echo; done)
    install -m 600 -- "${OPT[legion-sample]}" "$RUN_DIR/tmp/legion-sample.json" || die "up: copying --legion-sample into $RUN_DIR/tmp failed"
  fi
  # shellcheck disable=SC2016 # $a, $e, $u and $k are jq's variables
  state_set '.stub_file_store = $a | .secrets.file_store_account = {type: "service_account", project_id: "dispatch-copy",
      private_key_id: "copy", private_key: $k, client_email: $e, client_id: "1", token_uri: ("https://oauth2." + $u + "/token"), universe_domain: $u}' \
    --argjson a "$file_store_answer" --arg e "$STUB_FILE_STORE_ACCOUNT" --arg u "$NS.svc.cluster.local" \
    --rawfile k <(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null)
  [ "$(state '.secrets.file_store_account.private_key | length')" -gt 100 ] || die "up: openssl genpkey made no key for the file store's service account"
  start_daemon heartbeat

  # In-cluster mode has no go: it uses the image's baked static fixturebuckets
  # (INCLUSTER_FIXTUREBUCKETS), which LOADTEST_CLUSTER_FIXTUREBUCKETS overrides.
  local fixturebuckets_src=${LOADTEST_CLUSTER_FIXTUREBUCKETS:-}
  [ -z "$IN_CLUSTER" ] || fixturebuckets_src=${fixturebuckets_src:-$INCLUSTER_FIXTUREBUCKETS}
  if [ -n "$fixturebuckets_src" ]; then
    install -m 755 -- "$fixturebuckets_src" "$FIXTUREBUCKETS" ||
      die "up: copying the prebuilt fixturebuckets $fixturebuckets_src failed"
  else
    note "building fixturebuckets (static) into $FIXTUREBUCKETS"
    (cd -- "$ENVOY_DIR" && CGO_ENABLED=0 go build -o "$FIXTUREBUCKETS" ./internal/testnats/cmd/fixturebuckets) ||
      die "go build of fixturebuckets failed"
  fi
  mint_identity
  if [ -n "$bt_commit" ]; then
    # shellcheck disable=SC2016 # $c and $s are jq's variables
    state_set '.browsertype = {commit: $c, sha256: $s}' --arg c "$bt_commit" --arg s "$(sha256_of "$BROWSERTYPE_BIN")"
  fi

  note "installing the copy in $NS"
  # No Postgres pod for a database outside the pod: postgres.yaml and its rollout wait are skipped.
  # For either database render_manifest reads state.json's database and renders dispatch.yaml,
  # runner.yaml and secrets.yaml.tmpl in the matching shape. Dispatch renders at 0; for a database
  # outside the pod up leaves it there, and only cluster.sh copy scales it up after its own guard.
  # The probe of Dispatch's image runs beside the other applies, and its answer (state.json
  # migrate_step) shapes Dispatch's render.
  apply_manifest secrets.yaml.tmpl
  migrate_probe_start "$dispatch_image"
  [ "$DATABASE" = cloudsql ] || apply_manifest postgres.yaml
  apply_manifest nats.yaml
  apply_manifest oidc-issuer.yaml
  apply_manifest listener.yaml
  migrate_probe_result "$dispatch_image"
  # shellcheck disable=SC2016 # $s is jq's variable
  state_set '.migrate_step = $s' --argjson s "$MIGRATE_CARRIES"
  sign_in_issuer_place
  file_store_place
  apply_dispatch
  apply_manifest runner.yaml create -f -
  if [ "$DATABASE" = cloudsql ]; then hub_claims_wait 0; else hub_claims_wait "${pg_volume%Gi}"; fi
  [ "$DATABASE" = cloudsql ] || kube_for 960 rollout status statefulset/postgres --timeout=900s >/dev/null || die "Postgres was not ready within 15 min"
  kube_for 960 rollout status "statefulset/${P}nats" --timeout=900s >/dev/null || die "NATS was not ready within 15 min"
  kube_for 960 rollout status "deployment/${P}nats-box" --timeout=900s >/dev/null || die "nats-box was not ready within 15 min"
  kube_for 960 wait --for=condition=Ready pod -l "job-name=${P}runner" --timeout=900s >/dev/null || die "the runner Job's pod was not ready within 15 min"
  resolve_runner_pod
  kube_for 960 rollout status "deployment/${P}oidc-issuer" --timeout=900s >/dev/null ||
    die "the copy's token issuer (deployment ${P}oidc-issuer) was not ready within 15 min, and without it the listener takes no send's role mark from Dispatch (an older listener exits, a newer one answers Dispatch's token 503)"
  # The answerer's, the sign-in's, the secrets broker's and the file store's stand-ins serve, and
  # the Legion bearers' Secret stands, before any Dispatch pod or migrate Job starts, since each
  # mounts the stand-ins' certificates and those Secrets, and calls the broker.
  put_loadgen
  stub_chat_start
  stub_identity_start
  stub_broker_start
  stub_file_store_start
  stub_legion_tokens_apply
  if [ "$DATABASE" = cloudsql ]; then
    # Run the target guard in the runner before anything opens the DSN or starts Dispatch, which is
    # still at 0 replicas: a refused guard ends up with exit 1 and no scale of Dispatch above 0. An
    # instance that holds no database dispatch yet (--db-empty) has nothing the guard on dispatch can
    # open, so up opens nothing on it, and cluster.sh restore's own guard is the first to.
    [ -n "$IN_CLUSTER" ] || put_executable "$STORED_ORDER_BIN" /work/envoy-dispatch
    [ -z "$bt_commit" ] || put_executable "$BROWSERTYPE_BIN" /work/browsertype
    if [ -n "${OPT[db-empty]:-}" ]; then
      note "up --database cloudsql --db-empty: instance $CS_INSTANCE holds no database dispatch yet, so up opens nothing on it; cluster.sh restore's target guard (loadgen copy -check-target -restore-create) is the first to, before any write"
    else
      copy_guard "up --database cloudsql" ", so Dispatch was not started (it is still at 0 replicas); its message is above"
    fi
    start_daemon sampler
    note "the copy is up: run $RUN, the database is outside the pod at $CS_HOST:$CS_PORT (instance $CS_INSTANCE, login Secret $CS_LOGIN_SECRET); Dispatch stays at 0 replicas until cluster.sh copy scales it up after its own guard"
  else
    start_copy
    check_dispatch_identity
    [ -n "$IN_CLUSTER" ] || put_executable "$STORED_ORDER_BIN" /work/envoy-dispatch
    [ -z "$bt_commit" ] || put_executable "$BROWSERTYPE_BIN" /work/browsertype
    save_pg_settings "$RUN_DIR/postgres-settings.txt"
    psql_at postgres 'select version()' >"$RUN_DIR/postgres-version.txt" || die "select version() failed"
    start_daemon sampler
    note "the copy is up: run $RUN, $(<"$RUN_DIR/postgres-version.txt")"
  fi
  print_resources
}

# nats_manifest_images: the three images manifests/nats.yaml pins, each confirmed at its registry
# outside in-cluster mode (resolve_image), as a JSON object.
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

# print_resources: each copy container's requests and limits, and the size of the Postgres data
# volume, which is the claim's and no container's.
print_resources() {
  local jp='{range .items[*]}{.metadata.name}{range .spec.containers[*]}{"\t"}{.name}{": requests "}{.resources.requests}{", limits "}{.resources.limits}{end}{"\n"}{end}'
  [ "$(state '.database // "incluster"')" = cloudsql ] ||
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
  ensure_daemons
  local started t0 rc
  started=$(utc_now) t0=$EPOCHREALTIME
  wait_dispatch_healthy
  put_loadgen
  endpoints seed
  note "seeding through Dispatch's Service from the runner (the harness's 4 projects, 1,000 issues, 8 comments each)"
  runner_start -c "$JOB_SECRETS" seed /work/loadgen seed -allow-foreign "${ENDPOINTS[@]}" -out /work/seed.json
  rc=$(runner_wait seed 5400)
  [ "$rc" = 0 ] || die "loadgen seed ended with $rc; see $RUN_DIR/logs/seed.log"
  # The reference seed, as stack.sh seed writes it: 1,000 cited documents and their citations, so
  # the references route does the work it does in production.
  note "writing the production-shaped references through Dispatch's Service from the runner"
  endpoints seed-refs
  runner_start -c "$JOB_SECRETS" seed-refs /work/loadgen seed-refs -allow-foreign "${ENDPOINTS[@]}" -seed /work/seed.json
  rc=$(runner_wait seed-refs 5400)
  [ "$rc" = 0 ] || die "loadgen seed-refs ended with $rc; see $RUN_DIR/logs/seed-refs.log"
  endpoints seed-finish
  runner_start -c "$JOB_SECRETS" seed-finish /work/loadgen seed-finish -pg-file "$JOB_SECRETS/pg-url" -timeout 15m
  rc=$(runner_wait seed-finish 2400)
  [ "$rc" = 0 ] || die "loadgen seed-finish ended with $rc; see $RUN_DIR/logs/seed-finish.log"
  kube_read exec "$RUNNER_POD" -c runner -- cat /work/seed.json >"$RUN_DIR/seed.json.tmp" || die "copying seed.json back failed"
  mv -- "$RUN_DIR/seed.json.tmp" "$RUN_DIR/seed.json"
  local migration counts
  migration=$(psql_at dispatch 'select max(version) from schema_migrations') || die "reading the seed's migration failed"
  counts=$(psql_at dispatch "$SEED_COUNTS_SQL") || die "counting the seed failed"
  stop_copy
  # pg_stat_statements goes into the template, so every reset from dispatch_seed already holds it
  # and loadgen pg-statements reads it without a per-step create. shared_preload_libraries loads it
  # (manifests/postgres.yaml).
  psql_write dispatch 'create extension if not exists pg_stat_statements' >/dev/null || die "create extension pg_stat_statements failed"
  psql_write postgres 'alter database dispatch rename to dispatch_seed' >/dev/null || die "renaming dispatch to dispatch_seed failed"
  # A seed tenfold --seed-image's build made names that image alone: no commit of it is known.
  jq -n --argjson migration "$migration" --arg at "$started" --argjson seconds "$(elapsed_since "$t0")" --argjson counts "$counts" \
    --argjson build "$(jq -c '{commit: (if .seed_image != null and .seed_image == .images.dispatch then null else .dispatch_commit end), image: .images.dispatch}' "$STATE")" \
    '{migration: $migration, build_commit: $build.commit, build_image: $build.image, created_at: $at, seed_seconds: $seconds, counts: $counts}' >"$RUN_DIR/seed.meta.json"
  note "seed done: template database dispatch_seed; $(jq -c . "$RUN_DIR/seed.meta.json")"
}

cmd_step() {
  parse "namespace run duration schedule typing-peers typing-rate typing-docs open-docs" "reads-only typing" "$@"
  positional 2 "NAME FACTOR"
  use_run
  typing_parse
  open_docs_parse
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
  local d=${OPT[duration]:-10m}
  valid duration "$d" || die "--duration '$d' is not a whole number of s, m or h"
  run_series "$d"
  refine_run "$d"
}

cmd_soak() {
  parse "namespace run duration" "" "$@"
  positional 0 "no positional arguments"
  use_run
  run_step 10x-hour 10 "${OPT[duration]:-60m}" false soak
}

cmd_db_size() {
  parse "namespace run" "" "$@"
  positional 2 "CPU MEMORY (for example 4 15Gi)"
  valid cpu "${POS[0]}" || die "db-size: CPU '${POS[0]}' is not a whole number of cores"
  valid memory "${POS[1]}" || die "db-size: MEMORY '${POS[1]}' is not a whole number of Gi (for example 15Gi)"
  use_run
  require_own_issuer
  ensure_daemons
  resize_postgres "${POS[0]}" "${POS[1]%Gi}"
}

# install_checker CMD COMMIT WARN_SCOPE: after CMD rolls Dispatch to COMMIT, install a prebuilt
# LOADTEST_CLUSTER_CHECKER (recording stored_order), or warn when the run's checker was built for
# another commit (WARN_SCOPE names where renderer_matches false lands: redeploy's "each step's",
# rollout's "a later"). Both notes are CMD's own.
install_checker() {
  local cmd=$1 commit=$2 warn_scope=$3
  if [ -n "${LOADTEST_CLUSTER_CHECKER:-}" ]; then
    install -m 755 -- "$LOADTEST_CLUSTER_CHECKER" "$STORED_ORDER_BIN" ||
      die "$cmd: copying the prebuilt checker $LOADTEST_CLUSTER_CHECKER (LOADTEST_CLUSTER_CHECKER) failed"
    # shellcheck disable=SC2016 # $c and $s are jq's variables
    state_set '.stored_order = {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null,
      renderer_matches: true, sha256: $s, prebuilt: true}' --arg c "$commit" --arg s "$(sha256_of "$STORED_ORDER_BIN")"
    note "the stored-order checker is now the prebuilt $LOADTEST_CLUSTER_CHECKER, named as dispatch commit $commit's (sha256 $(state .stored_order.sha256))"
  elif [ "$(state '.stored_order.dispatch_commit // empty')" != "$commit" ]; then
    note "WARNING: the stored-order checker was built for dispatch commit $(state '.stored_order.dispatch_commit // "none"'), not $commit: its renderer may differ from this Dispatch's, so $warn_scope stored-order.json records renderer_matches false"
  fi
}

cmd_redeploy() {
  parse "namespace run dispatch-commit" "" "$@"
  positional 0 "no positional arguments"
  local commit=${OPT[dispatch-commit]:-} image
  [ -n "$commit" ] || die "redeploy: --dispatch-commit is required"
  valid commit "$commit" || die "redeploy: --dispatch-commit '$commit' is not a full 40-hex commit sha"
  use_run
  require_own_issuer
  prebuilt_valid LOADTEST_CLUSTER_CHECKER redeploy
  image=$(image_for_commit "$commit")
  ensure_daemons
  redeploy_apply "$commit" "$image"
  install_checker redeploy "$commit" "each step's"
  if db_exists dispatch_seed; then
    reset_copy "$RUN_DIR/logs/redeploy-$commit-reset.json"
  else
    start_copy
  fi
}

# redeploy_apply COMMIT IMAGE: Dispatch stopped, IMAGE probed for envoy-dispatch migrate, state.json
# naming COMMIT, IMAGE and the probe's answer, and each Dispatch Deployment applied with it at 0
# replicas; the caller starts it on a database (reset_copy or start_copy), which runs IMAGE's migrate
# step first for an image that carries it.
redeploy_apply() {
  local commit=$1 image=$2
  dispatch_stop
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  # shellcheck disable=SC2016 # $c, $i and $s are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i | .migrate_step = $s' --arg c "$commit" --arg i "$image" --argjson s "$MIGRATE_CARRIES"
  apply_dispatch
  note "Dispatch now runs $image (commit $commit)"
}

# rollout: --to-commit's image released onto the running copy as production releases a build
# (dispatch_rollout): its migrate step first, for an image that carries it, then each Deployment
# rolled in place one pod at a time, with no scale to zero and no reset, so a replay-mix window
# keeps its replicas and the clone's database through the roll (the --rollout-at arm). Unlike
# redeploy, which stops Dispatch and resets the copy. Its record is <run>/rollout-<commit>.json.
cmd_rollout() {
  parse "namespace run to-commit to-image" "" "$@"
  positional 0 "no positional arguments"
  local commit=${OPT[to-commit]:-} image
  [ -n "$commit" ] || die "rollout: --to-commit is required: the 40-hex commit whose envoy image Dispatch rolls to"
  valid commit "$commit" || die "rollout: --to-commit '$commit' is not a full 40-hex commit sha"
  incluster_arm_image rollout "$commit" to-image
  use_run
  require_own_issuer
  prebuilt_valid LOADTEST_CLUSTER_CHECKER rollout
  image=$(image_for_commit "$commit")
  ensure_daemons
  dispatch_rollout "$commit" "$image" "$RUN_DIR/rollout-$commit.json" || die "rollout: $MIGRATE_ERROR; nothing was rolled"
  note "Dispatch rolled to $image (commit $commit), keeping its replicas and the clone's database (RollingUpdate maxSurge 1 maxUnavailable 0); the roll's record is $RUN_DIR/rollout-$commit.json"
  install_checker rollout "$commit" "a later"
}

# graph_bound_split ARGS...: each --graph-bound VALUE of ARGS (replay-mix, tenfold and shape take it
# again and again) into GRAPH_BOUNDS, as given, and the rest into REST_ARGS. VALUE is held to
# graph-walkable's form alone, KIND>N or KIND>=N; graph-walkable refuses a kind it does not know,
# and a catalog holding copies of a kind no value bounds.
graph_bound_split() {
  REST_ARGS=() GRAPH_BOUNDS=()
  while [ $# -gt 0 ]; do
    if [ "$1" != --graph-bound ]; then
      REST_ARGS+=("$1")
      shift
      continue
    fi
    [ $# -ge 2 ] || die "$CMD: --graph-bound needs a value: KIND>N or KIND>=N"
    [[ $2 =~ $GRAPH_BOUND_RE ]] ||
      die "$CMD: --graph-bound '$2' is not KIND>N or KIND>=N: a kind of meaning_vectors' copies and its exact-read bound in the server's build, as loadgen meaning-bounds prints them"
    GRAPH_BOUNDS+=("$2")
    shift 2
  done
}

# replay_mix_check_opts CMD: validate replay-mix's own flags (--mix, --rate-multiple,
# --session-multiple, --mix-hour, --duration, --warmup, --probe, --hot-set-relations and the rest)
# from OPT, CMD naming the command in each message. cmd_replay_mix, cmd_tenfold and cmd_shape share
# it.
replay_mix_check_opts() {
  local cmd=$1 mix=${OPT[mix]:-} rate=${OPT[rate-multiple]:-} sess=${OPT[session-multiple]:-}
  local hour=${OPT[mix-hour]:-} duration=${OPT[duration]:-} probe=${OPT[probe]:-}
  [ -n "$mix" ] || die "$cmd: --mix <file> is required: the saved mix of loadgen mix-fetch the run replays"
  [ -f "$mix" ] || die "$cmd: --mix '$mix' is not a file"
  [ -n "$rate" ] || die "$cmd: --rate-multiple <r> is required: every route of the mix at its rate of --mix-hour times r"
  positive_number "$rate" || die "$cmd: --rate-multiple '$rate' is not a number above 0"
  [ -n "$sess" ] || die "$cmd: --session-multiple <s> is required: the live sessions, polls and sockets times s"
  positive_number "$sess" || die "$cmd: --session-multiple '$sess' is not a number above 0"
  [ -n "$hour" ] || die "$cmd: --mix-hour <day|peak|HH> is required"
  [ "$hour" = day ] || [ "$hour" = peak ] || [[ $hour =~ ^([01][0-9]|2[0-3])$ ]] ||
    die "$cmd: --mix-hour '$hour' is not day, peak or a UTC hour (00 to 23)"
  [ -n "$duration" ] || die "$cmd: --duration <d> is required: the measured window"
  valid duration "$duration" || die "$cmd: --duration '$duration' is not a whole number of s, m or h"
  [ -z "${OPT[warmup]:-}" ] || valid offset "${OPT[warmup]}" ||
    die "$cmd: --warmup '${OPT[warmup]}' is not 0 or a whole number of s, m or h: loadgen run's warm-up before the measured window"
  [ -z "${OPT[hot-set-relations]:-}" ] || [ -f "${OPT[hot-set-relations]}" ] ||
    die "$cmd: --hot-set-relations '${OPT[hot-set-relations]}' is not a file: one relation name a line, # for a comment, which loadgen pg-statements sizes at the window's start"
  [ -z "${OPT[embed-query-delays]:-}" ] || [ -f "${OPT[embed-query-delays]}" ] ||
    die "$cmd: --embed-query-delays '${OPT[embed-query-delays]}' is not a file: the stub embedder's delays by query, for loadgen stub-embed -query-delays"
  if [ -n "$probe" ]; then
    [ "$probe" = both ] || [ "$probe" = one ] ||
      die "$cmd: --probe must be both or one (the access probe)"
  fi
  # loadgen run -mix-change's two forms, on the routes and queries a mix names: a value of any other
  # shape is refused before anything is applied.
  if [ -n "${OPT[mix-change]:-}" ]; then
    [[ ${OPT[mix-change]} =~ ^(move\ (0|1)(\.[0-9]+)?\ [A-Z]+\ /[A-Za-z0-9_{}/.-]+\ -\>\ |add\ )[A-Z]+\ /[A-Za-z0-9_{}/.=\&?-]+(\ like\ [A-Z]+\ /[A-Za-z0-9_{}/.-]+)?(\ callers=[a-z-]+)?(\ share=[0-9.]+)?$ ]] ||
      die "$cmd: --mix-change '${OPT[mix-change]}' is not 'move <f> <METHOD> <route> -> <METHOD> <route>[?query] [callers=<kind>]' or 'add <METHOD> <route>[?query] like <METHOD> <route> [callers=<kind>] share=<f>'"
  fi
  # The merges driver of loadgen run (-merges-per-day, -merge-views): merges of the copy's open heads
  # at that rate while that many delivery views are open. Its heads are the ones the GitHub fake's
  # run seeded, so a run without --github-fake has none (replay_mix_run refuses that).
  if [ -n "${OPT[merges-per-day]:-}" ]; then
    positive_number "${OPT[merges-per-day]}" || die "$cmd: --merges-per-day '${OPT[merges-per-day]}' is not a number above 0"
  fi
  if [ -n "${OPT[merge-views]:-}" ]; then
    [ -n "${OPT[merges-per-day]:-}" ] || die "$cmd: --merge-views belongs to --merges-per-day: the views open while the merges are published"
    valid count "${OPT[merge-views]}" || die "$cmd: --merge-views '${OPT[merge-views]}' is not a whole number above 0"
  fi
  prewindow_check_opts "$cmd"
  stub_embed_check_opts "$cmd"
  # The run's own day: its embedder's sample and its webhook rates are of the mix's named day.
  named_day_check "$cmd" "$mix" embed-sample webhook-rates
}

# copy_check_opts CMD DEFAULTS: validate the copy's own flags from OPT, CMD naming the command:
# --multiple (a whole number >= 1, or absent for the multiple the copy chooses), the three counts of
# 2026-12-01 the copy chooses it from (--baseline-documents, --baseline-comments, --baseline-asks:
# required by name when the copy chooses, unless DEFAULTS is true, where the read of production's
# counts, BASELINE_*_DEFAULT, stands in) and --private-projects. It sets COPY_MULTIPLE (0 to
# choose) and COPY_BASELINES. cmd_copy and (in its non-reuse branch) cmd_tenfold share it.
copy_check_opts() {
  local cmd=$1 defaults=$2 multiple=${OPT[multiple]:-} private=${OPT[private-projects]:-} key flag v
  local -A base=([documents]=$BASELINE_DOCUMENTS_DEFAULT [comments]=$BASELINE_COMMENTS_DEFAULT [asks]=$BASELINE_ASKS_DEFAULT)
  COPY_MULTIPLE=0
  if [ -n "$multiple" ]; then
    [[ $multiple =~ ^[1-9][0-9]*$ ]] || die "$cmd: --multiple '$multiple' is not a whole number >= 1"
    COPY_MULTIPLE=$multiple
  fi
  for flag in documents comments asks; do
    v=${OPT[baseline-$flag]:-}
    if [ -z "$v" ]; then
      [ "$COPY_MULTIPLE" != 0 ] || "$defaults" ||
        die "$cmd: --baseline-$flag <n> is required: the copy chooses its multiple from each kind's floor, ten times its count of 2026-12-01, and that count of $flag is read from production, so it has no default"
      v=${base[$flag]}
    fi
    valid count "$v" || die "$cmd: --baseline-$flag '$v' is not a whole number above 0"
    base[$flag]=$v
  done
  COPY_BASELINES="${base[documents]} ${base[comments]} ${base[asks]}"
  [ -n "$private" ] || die "$cmd: --private-projects <keys|none> is required: the private project keys to scrub, comma-separated, or 'none' for none"
  if [ "$private" != none ]; then
    for key in ${private//,/ }; do
      [[ $key =~ ^[A-Z][A-Z0-9]*$ ]] || die "$cmd: --private-projects '$private' holds '$key', which is not a project key (uppercase letters and digits, beginning with a letter) or 'none'"
    done
  fi
}

# copy_snapshot CMD: the snapshot time of a source no restore loaded, --recovery-point, which the
# copy records as its source's snapshot: required for such a source (a seed, or a database outside
# the pod), and refused for a restored dump, whose own record the copy reads.
copy_snapshot() {
  local cmd=$1 snapshot=${OPT[recovery-point]:-} restore
  restore=$(state '.restore // empty | if .snapshot then "done" else "unfinished since \(.started_at)" end')
  case $restore in
    done)
      [ -z "$snapshot" ] || die "$cmd: run $RUN's database was restored from a dump, whose snapshot the copy reads; it takes no --recovery-point"
      return 0
      ;;
    unfinished*)
      die "$cmd: run $RUN's database holds a restore that did not finish ($restore); run cluster.sh restore again"
      ;;
  esac
  [ -n "$snapshot" ] || die "$cmd: --recovery-point <RFC3339 UTC> is required: run $RUN's database was restored from no dump, so the run gives its source's snapshot time"
  valid rfc3339 "$snapshot" || die "$cmd: --recovery-point '$snapshot' is not an RFC3339 UTC timestamp (for example 2026-12-01T04:00:00Z)"
  printf '%s\n' "$snapshot"
}

# dump_check_opts CMD: the dump's flags from OPT, CMD naming the command in each message:
# --dump-bucket and --dump-prefix (required), --restore-service-account (default the restore
# identity's) and --jobs (pg_restore's, default 4), into DUMP_BUCKET, DUMP_PREFIX, DUMP_SA and
# DUMP_JOBS. cmd_restore, cmd_tenfold and cmd_prepare share it.
dump_check_opts() {
  local cmd=$1
  DUMP_BUCKET=${OPT[dump-bucket]:-} DUMP_PREFIX=${OPT[dump-prefix]:-}
  DUMP_SA=${OPT[restore-service-account]:-$RESTORE_SERVICE_ACCOUNT_DEFAULT} DUMP_JOBS=${OPT[jobs]:-4}
  [ -n "$DUMP_BUCKET" ] || die "$cmd: --dump-bucket <bucket> is required: the bucket the dump Job writes"
  valid bucket "$DUMP_BUCKET" || die "$cmd: --dump-bucket '$DUMP_BUCKET' is not a bucket name"
  [ -n "$DUMP_PREFIX" ] || die "$cmd: --dump-prefix dumps/<snapshot time>/ is required: the dump's prefix in the bucket"
  valid dump_prefix "$DUMP_PREFIX" || die "$cmd: --dump-prefix '$DUMP_PREFIX' is not a path of the bucket (for example dumps/2026-12-19T03:00:00Z/)"
  valid pod "$DUMP_SA" || die "$cmd: --restore-service-account '$DUMP_SA' is not a ServiceAccount name"
  [[ $DUMP_JOBS =~ ^[1-9][0-9]?$ ]] || die "$cmd: --jobs '$DUMP_JOBS' is not a whole number from 1 to 99: pg_restore's parallel jobs"
}

# copy_build_start CMD: the start of the copy's build on a source no restore loaded, --build-start,
# which the copy records beside its snapshot: required for a database outside the pod, which was
# made from its recovery point at a time only the run knows; empty for a seed that gives none,
# whose build starts at its snapshot; refused for a restored dump, whose restore recorded its own
# start. copy_snapshot runs first and refuses an unfinished restore.
copy_build_start() {
  local cmd=$1 build=${OPT[build-start]:-}
  if [ -n "$(state '.restore.snapshot // empty')" ]; then
    [ -z "$build" ] || die "$cmd: run $RUN's database was restored from a dump, whose restore's start the copy reads as its build's start; it takes no --build-start"
    return 0
  fi
  if [ -z "$build" ]; then
    [ "$(state '.database // "incluster"')" != cloudsql ] ||
      die "$cmd: --build-start <RFC3339 UTC> is required: run $RUN's database outside the pod was restored from no dump, so the run gives its creation, the start of the copy's build"
    return 0
  fi
  valid rfc3339 "$build" || die "$cmd: --build-start '$build' is not an RFC3339 UTC timestamp (for example 2026-12-01T05:00:00Z)"
  printf '%s\n' "$build"
}

# restore: a dump of production's dispatch database into the run's database (restore_run): the
# copy's Postgres pod, or a database outside the pod that holds no database dispatch yet.
cmd_restore() {
  parse "namespace run dump-bucket dump-prefix restore-service-account jobs" "" "$@"
  positional 0 "no positional arguments"
  dump_check_opts restore
  use_run
  require_own_issuer
  restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS"
}

# copy: production's data at a multiple on the run's database -- the copy's Postgres pod, which
# cluster.sh restore loaded, or the database outside the pod that up named -- with the source's and
# the copy's rankings, the probe projects and seed-finish, every loadgen step run in the runner
# (the copy). It creates and deletes no database but the ranking copy. A refused target guard ends
# it with the guard's message, exit 1, and no Dispatch scaled above 0.
cmd_copy() {
  parse "namespace run multiple baseline-documents baseline-comments baseline-asks private-projects recovery-point build-start" "resume" "$@"
  positional 0 "no positional arguments"
  local private=${OPT[private-projects]:-} resume=false snapshot build_start
  [ -z "${OPT[resume]:-}" ] || resume=true
  copy_check_opts copy false
  use_run
  require_own_issuer
  snapshot=$(copy_snapshot copy)
  build_start=$(copy_build_start copy)
  copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "$private" "$resume" "$snapshot" "$build_start"
}

# replay-mix: the saved day's mix replayed against the copy, inside the run's Job (the samplers,
# the arms and cluster.sh), once the copy is up. It runs the per-process sampler, loadgen
# pg-statements and loadgen run -source mix, drains, stops each Dispatch process for its final
# metrics lines, writes the database's CPU (db-cpu.json, from the Postgres pod's cgroup samples,
# where the database is the pod), and runs loadgen judge-input and loadgen job-files in the runner
# so the judge's input and the final metrics lines reach the Job's log; the judge itself is no
# cluster.sh command (loadgen judge, in the issue pod, reads that log).
cmd_replay_mix() {
  graph_bound_split "$@"
  parse "namespace run $REPLAY_MIX_VALUE_FLAGS" "" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 1 "NAME"
  local name=${POS[0]} mix=${OPT[mix]:-} rate=${OPT[rate-multiple]:-} sess=${OPT[session-multiple]:-}
  local hour=${OPT[mix-hour]:-} duration=${OPT[duration]:-} probe=${OPT[probe]:-}
  valid step "$name" || die "replay-mix: NAME '$name' may hold only letters, digits, '.', '_' and '-'"
  replay_mix_check_opts replay-mix
  replay_mix_validate_arms
  use_run
  require_own_issuer
  trap replay_deleted_watch_cancel EXIT
  exit_on_signal
  replay_mix_run "$name" "$mix" "$rate" "$sess" "$hour" "$duration" "$probe"
}

# replay_mix_validate_arms: each arm's flags, before use_run, so a malformed arm is refused before
# anything of the run is touched. --kill-at names what to kill (one Dispatch pod, or the outbox
# holder); --rollout-at rolls to --to-commit; --fleet runs two builds and --drain-at drains one of
# them to 0; --rollback-after-ddl names the older commit whose server starts on the migrated copy.
replay_mix_validate_arms() {
  local delay=${OPT[fault-delay]:-} plant=${OPT[fault-plant]:-} fleet=${OPT[fleet]:-}
  if [ -n "$delay" ]; then
    [[ $delay =~ ^[A-Z]+\ [^=]+=[0-9]+(ns|us|ms|s|m|h)$ ]] ||
      die "replay-mix: --fault-delay '$delay' is not '<METHOD> <route>=<Go duration>' (for example 'GET /api/v1/issues/{key}=250ms')"
  fi
  if [ -n "$plant" ]; then
    [[ $plant =~ ^[A-Z]+\ [^=]+=[A-Z][A-Z0-9]*-[0-9]+$ ]] ||
      die "replay-mix: --fault-plant '$plant' is not '<METHOD> <route>=<issue key>' (for example 'GET /api/v1/issues/{key}/references=ACME-1')"
  fi
  if [ -n "${OPT[kill-at]:-}" ] || [ -n "${OPT[kill]:-}" ]; then
    if [ -z "${OPT[kill-at]:-}" ] || [ -z "${OPT[kill]:-}" ]; then die "replay-mix: --kill-at <offset> and --kill <target> go together"; fi
    valid offset "${OPT[kill-at]}" || die "replay-mix: --kill-at '${OPT[kill-at]}' is not an offset (0, or a whole number of s, m or h)"
    [ "${OPT[kill]}" = dispatch-pod ] || [ "${OPT[kill]}" = outbox-holder ] ||
      die "replay-mix: --kill '${OPT[kill]}' is not dispatch-pod (one Dispatch pod) or outbox-holder (the pod holding the outbox publisher's lease)"
  fi
  if [ -n "$fleet" ]; then
    replay_fleet_parse "$fleet"
    incluster_fleet_images "$fleet"
  fi
  if [ -n "${OPT[drain-at]:-}" ] || [ -n "${OPT[drain]:-}" ]; then
    if [ -z "${OPT[drain-at]:-}" ] || [ -z "${OPT[drain]:-}" ]; then die "replay-mix: --drain-at <offset> and --drain <sha> go together"; fi
    [ -n "$fleet" ] || die "replay-mix: --drain-at and --drain belong to --fleet: --drain names the fleet build scaled to 0 at --drain-at"
    valid offset "${OPT[drain-at]}" || die "replay-mix: --drain-at '${OPT[drain-at]}' is not an offset (0, or a whole number of s, m or h)"
    valid commit "${OPT[drain]}" || die "replay-mix: --drain '${OPT[drain]}' is not a full 40-hex commit sha of a --fleet build"
    replay_fleet_has "$fleet" "${OPT[drain]}" ||
      die "replay-mix: --drain '${OPT[drain]}' is no build of --fleet ($fleet); drain one of the fleet's builds"
  fi
  if [ -n "${OPT[rollout-at]:-}" ]; then
    [ -z "$fleet" ] || die "replay-mix: --rollout-at and --fleet both change the running build; give one"
    valid offset "${OPT[rollout-at]}" || die "replay-mix: --rollout-at '${OPT[rollout-at]}' is not an offset (0, or a whole number of s, m or h)"
    [ -n "${OPT[to-commit]:-}" ] || die "replay-mix: --rollout-at needs --to-commit <sha>: the commit whose envoy image Dispatch rolls to at that offset"
    incluster_arm_image replay-mix "${OPT[to-commit]}" to-image
  fi
  if [ -n "${OPT[rollback-after-ddl]:-}" ]; then
    valid commit "${OPT[rollback-after-ddl]}" || die "replay-mix: --rollback-after-ddl '${OPT[rollback-after-ddl]}' is not a full 40-hex commit sha"
    incluster_arm_image replay-mix "${OPT[rollback-after-ddl]}" to-image
    [ -z "${OPT[rollout-at]:-}" ] || die "replay-mix: give --rollout-at or --rollback-after-ddl, not both: each rolls the server once"
  fi
  if [ -n "${OPT[to-commit]:-}" ]; then
    [ -n "${OPT[rollout-at]:-}" ] || die "replay-mix: --to-commit is used only by --rollout-at"
    valid commit "${OPT[to-commit]}" || die "replay-mix: --to-commit '${OPT[to-commit]}' is not a full 40-hex commit sha"
  fi
  [ -z "${OPT[fleet-image]:-}" ] || [ -n "$fleet" ] || die "replay-mix: --fleet-image is used only with --fleet"
  [ -z "${OPT[to-image]:-}" ] || [ -n "${OPT[rollout-at]:-}${OPT[rollback-after-ddl]:-}" ] || die "replay-mix: --to-image is used only with --rollout-at or --rollback-after-ddl"
}

# replay_fleet_parse SPEC: refuse a --fleet SPEC that is not '<shaA>:<n>,<shaB>:<n>' -- two builds
# of two distinct 40-hex commits, each with a replica count above 0. Prints nothing.
replay_fleet_parse() {
  local spec=$1 pairs pair sha n seen=" "
  IFS=, read -r -a pairs <<<"$spec"
  [ "${#pairs[@]}" -eq 2 ] || die "replay-mix: --fleet '$spec' is not two builds '<shaA>:<n>,<shaB>:<n>'"
  for pair in "${pairs[@]}"; do
    [[ $pair == *:* ]] || die "replay-mix: --fleet build '$pair' is not '<sha>:<replicas>'"
    sha=${pair%%:*} n=${pair#*:}
    valid commit "$sha" || die "replay-mix: --fleet build '$pair' names '$sha', not a full 40-hex commit sha"
    [[ $n =~ ^[1-9][0-9]*$ ]] || die "replay-mix: --fleet build '$pair' names replicas '$n', not a whole number above 0"
    [[ $seen != *" $sha "* ]] || die "replay-mix: --fleet names commit $sha twice; its two builds must differ"
    seen+="$sha "
  done
}

# replay_fleet_has SPEC SHA: whether a --fleet SPEC names build SHA.
replay_fleet_has() {
  local pairs pair
  IFS=, read -r -a pairs <<<"$1"
  for pair in "${pairs[@]}"; do
    [ "${pair%%:*}" = "$2" ] && return 0
  done
  return 1
}

# replay_fleet_builds SPEC: one '<sha> <replicas>' line per --fleet build, in SPEC's order.
replay_fleet_builds() {
  local pairs pair
  IFS=, read -r -a pairs <<<"$1"
  for pair in "${pairs[@]}"; do
    printf '%s %s\n' "${pair%%:*}" "${pair#*:}"
  done
}

# replay_fleet_deployment SHA: the Deployment and role-label name of a fleet build, dispatch-<short
# sha> (the first 12 hex of SHA); a DNS-1123 name under 63 bytes.
replay_fleet_deployment() { printf '%sdispatch-%s\n' "$P" "${1:0:12}"; }

# replay_dispatch_pods: the names of the run's Dispatch pods not being deleted, one a line.
replay_dispatch_pods() {
  kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
    jq -r '.items[] | select(.metadata.deletionTimestamp == null) | .metadata.name'
}

# replay_logs_follow NAME DIR: a kubectl-logs-f follower, into DIR, of each Dispatch pod of the run
# not already followed, so each process's final metrics lines are kept after the pod goes and a pod a
# rollout or kill replaces gets its own file; each pod's Deployment goes into REPLAY_POD_DEPLOYMENT
# and its sampler address, <podIP>:REPLAY_METRICS_PORT, into REPLAY_POD_ADDRESS (empty for a pod
# with no IP yet), so pods.json names a pod gone before it is written by the address it was
# scraped at.
# The followers are raw kubectl, not kube(): a follow lives for the pod, not the 300 s a kube() call
# is bound to, and a read is unguarded.
replay_logs_follow() {
  local name=$1 dir=$2 pod dep ip file
  while IFS='|' read -r pod dep ip; do
    [ -n "$pod" ] || continue
    [[ $REPLAY_LOG_SEEN == *" $pod "* ]] && continue
    REPLAY_LOG_SEEN+="$pod "
    REPLAY_POD_DEPLOYMENT[$pod]=$dep
    REPLAY_POD_ADDRESS[$pod]=${ip:+$ip:$REPLAY_METRICS_PORT}
    file=$dir/final-metrics-$pod.log
    kubectl -n "$NS" logs "$pod" -c envoy-dispatch -f >"$file" 2>&1 &
    REPLAY_LOG_PIDS+=("$!")
    note "replay-mix $name: following $pod's log into ${file##*/} for its final metrics lines"
  done < <(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
    jq -r --arg l "$DEPLOYMENT_LABEL" '.items[] | select(.metadata.deletionTimestamp == null) | [.metadata.name, (.metadata.labels[$l] // ""), (.status.podIP // "")] | join("|")')
}

# replay_logs_stop: each follower reaped. Its Dispatch pod is gone (scaled to 0), so the stream it
# follows has closed and the follower has ended on its own; this waits for it.
replay_logs_stop() {
  local pid
  for pid in ${REPLAY_LOG_PIDS[@]+"${REPLAY_LOG_PIDS[@]}"}; do
    [ -n "$pid" ] || continue
    wait "$pid" 2>/dev/null || true
  done
  REPLAY_LOG_PIDS=()
}

# replay_mix_hooks NAME: the server's two test hooks set on each serving Dispatch deployment before
# the run, for --fault-delay and --fault-plant, through DISPATCH_TEST_HOOKS=1 (a rolling set env the
# deployment's RollingUpdate replaces the pod for). REPLAY_DISPATCH_DEPLOYMENTS is the one dispatch
# deployment, or a --fleet run's two builds. Without either arm Dispatch keeps no hook. None is a
# credential, so each is a set env argument.
replay_mix_hooks() {
  local name=$1 delay=${OPT[fault-delay]:-} plant=${OPT[fault-plant]:-} env=(DISPATCH_TEST_HOOKS=1) d
  [ -n "$delay$plant" ] || return 0
  [ -z "$delay" ] || env+=("DISPATCH_TEST_ROUTE_DELAY=$delay")
  [ -z "$plant" ] || env+=("DISPATCH_TEST_PLANT_ITEM=$plant")
  for d in "${REPLAY_DISPATCH_DEPLOYMENTS[@]}"; do
    copy_is_ours "deployment $d" ||
      die "replay-mix: the lock does not give this run the Dispatch deployment $d, so its test hooks are not set"
    note "replay-mix $name: setting the server's test hooks on deployment/$d before the run (${env[*]})"
    kube set env "deployment/$d" "${env[@]}" >/dev/null || die "replay-mix: setting the Dispatch test hooks on $d failed"
    kube_for 960 rollout status "deployment/$d" --timeout=900s >/dev/null ||
      die "replay-mix: Dispatch ($d) did not finish rolling with the test hooks within 900 s"
  done
  wait_dispatch_healthy
}

# replay_mix_arms_fire NAME: the timed arms (--kill-at, --rollout-at, --drain-at, and a shape run's
# prewarm step), in offset order, each fired after sleeping from the last arm's offset, while the
# run drives the copy. With a warm-up that ends at a file (REPLAY_WARMUP_END_FILE) the window opens
# at its own time, at least REPLAY_WARMUP_MIN in: an arm at or past that offset is that far into the
# window, so it waits until the window has opened (replay_window_wait) and fires that far after the
# window's start, and a window that does not open fires no such arm. A follower is started for any
# Dispatch pod a roll, a kill or a drain brings up (replay_logs_follow). A prewarm step that is not
# the step past 60 minutes looks for its yield file (prewarm_watch) through its wait for its arm, at
# which it ends with no restart, and after the arm until its replay's loadgen run has ended or its
# window's end has come.
replay_mix_arms_fire() {
  local name=$1 lines=() sec kind elapsed=0 least=-1 wait unjudged=""
  [ -z "$PREWARM_STEP" ] || [ "$PREWARM_STEP" = "$SHAPE_PAST_60" ] || unjudged=1
  [ -z "${OPT[kill-at]:-}" ] || lines+=("$(duration_seconds "${OPT[kill-at]}") kill")
  [ -z "${OPT[rollout-at]:-}" ] || lines+=("$(duration_seconds "${OPT[rollout-at]}") rollout")
  [ -z "${OPT[drain-at]:-}" ] || lines+=("$(duration_seconds "${OPT[drain-at]}") drain")
  [ -z "$PREWARM_STEP" ] || lines+=("$PREWARM_AT prewarm")
  [ ${#lines[@]} -gt 0 ] || return 0
  [ -z "$REPLAY_WARMUP_END_FILE" ] || least=$(duration_seconds "$REPLAY_WARMUP_MIN")
  while IFS=' ' read -r sec kind; do
    [ -n "$kind" ] || continue
    if ((least >= 0 && sec >= least)); then
      if ((least > elapsed)); then
        sleep $((least - elapsed))
        elapsed=$least
      fi
      replay_window_wait "$name" || {
        note "replay-mix $name: the replay's window did not open, so no timed arm from $sec s on fires"
        return 0
      }
      wait=$((REPLAY_WINDOW_START_S + sec - least - $(now)))
      ((wait <= 0)) || sleep "$wait"
    elif ((sec > elapsed)); then
      if [ -n "$unjudged" ]; then
        prewarm_watch "$name" "" $((sec - elapsed)) || return 0
      else
        sleep $((sec - elapsed))
      fi
      elapsed=$sec
    fi
    case $kind in
      kill) replay_arm_kill "$name" ;;
      rollout) replay_arm_rollout "$name" ;;
      drain) replay_arm_drain "$name" ;;
      prewarm) replay_arm_prewarm "$name" ;;
    esac
    replay_logs_follow "$name" "$RUN_DIR/steps/$name"
  done < <(printf '%s\n' "${lines[@]}" | sort -n -k1,1)
  [ -z "$unjudged" ] || prewarm_watch "$name" "replay-mix-$name" $((REPLAY_WINDOW_END_S - $(now))) || :
}

# replay_window_read NAME: the window the replay NAME's loadgen run wrote into its meta.json in the
# runner as the window opened, into REPLAY_WINDOW_START_S and REPLAY_WINDOW_END_S; it fails,
# changing neither, while meta.json holds none, as it does before the window opens (window_start
# then the zero time).
replay_window_read() {
  local start="" end="" s e
  { IFS= read -r start && IFS= read -r end; } < <(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$1/meta.json" 2>/dev/null |
    jq -r '(.window_start // ""), (.window_end // "")' 2>/dev/null)
  [ -n "$start" ] && [ -n "$end" ] && s=$(date -u -d "$start" +%s 2>/dev/null) && e=$(date -u -d "$end" +%s 2>/dev/null) && ((s > 0 && e > s)) ||
    return 1
  REPLAY_WINDOW_START_S=$s REPLAY_WINDOW_END_S=$e
}

# replay_window_wait NAME: replay_window_read every REPLAY_WINDOW_POLL_SECONDS until the replay NAME's
# window has opened, at most until a poll after the latest it opens at, its -warmup (--warmup) after
# its start; it fails, saying so, where the window has not opened by then.
replay_window_wait() {
  local latest=$((REPLAY_START_S + $(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}") + REPLAY_WINDOW_POLL_SECONDS))
  until replay_window_read "$1"; do
    (($(now) < latest)) || {
      note "replay-mix $1: the replay's meta.json holds no window $((latest - REPLAY_START_S)) s after its start"
      return 1
    }
    sleep "$REPLAY_WINDOW_POLL_SECONDS"
  done
}

# replay_arm_kill NAME: --kill deletes a Dispatch pod with --grace-period=0, so the killed process
# loses its last interval and writes no final metrics line (its request measures are unmeasured).
# --kill dispatch-pod deletes one Dispatch pod; --kill outbox-holder deletes the pod holding the
# outbox publisher's lease (replay_outbox_holder_pod).
replay_arm_kill() {
  local name=$1 target=${OPT[kill]} pod
  copy_is_ours "the Dispatch pods" || die "replay-mix --kill-at: the lock does not give this run Dispatch, so no pod is deleted"
  if [ "$target" = outbox-holder ]; then
    pod=$(replay_outbox_holder_pod) ||
      die "replay-mix --kill-at: no Dispatch pod reports it holds the outbox publisher's lease (outbox_publisher), so none is deleted"
  else
    pod=$(replay_dispatch_pods | head -n1)
    [ -n "$pod" ] || die "replay-mix --kill-at: no running Dispatch pod to delete"
  fi
  kube delete pod "$pod" --grace-period=0 --force >/dev/null 2>&1 ||
    note "replay-mix --kill-at: deleting pod $pod failed"
  note "replay-mix $name: --kill-at deleted the $target pod $pod with --grace-period=0 at offset ${OPT[kill-at]}"
}

# replay_outbox_holder_pod: the run's Dispatch pod that holds the outbox publisher's lease. The
# lease is dispatch-outbox in the copy's duty_holds table, its holder the publishing process's
# instance (cmd/dispatch's outbox.publisherHold); each Dispatch process reads that lease row and
# reports whether it is the holder in its /healthz member outbox_publisher (cmd/dispatch), so the
# holder's pod is the one whose /healthz reports it true. Prints that pod; fails when none does.
# (server_processes carries no pod address, so a holder uuid maps to no pod on its own; /healthz,
# read from each Dispatch pod with curl, is the mapping.)
replay_outbox_holder_pod() {
  local pod body
  while IFS= read -r pod; do
    [ -n "$pod" ] || continue
    body=$(kube_read exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 http://127.0.0.1:8766/healthz 2>/dev/null) || continue
    if jq -e '.outbox_publisher == true' <<<"$body" >/dev/null 2>&1; then
      printf '%s\n' "$pod"
      return 0
    fi
  done < <(replay_dispatch_pods)
  return 1
}

# replay_arm_rollout NAME: --to-commit's image released onto the copy mid-window as cluster.sh
# rollout releases it (dispatch_rollout): its migrate step first, then each Deployment rolled one
# pod at a time while the old build serves, the window keeping its replicas and the clone; the
# roll's record is <step>/rollout.json. A migrate step that fails stops the run's loadgen jobs and
# the run, naming the step's error, with no server of the build started.
replay_arm_rollout() {
  local name=$1 commit=${OPT[to-commit]} image job
  image=$(image_for_commit "$commit")
  if ! dispatch_rollout "$commit" "$image" "$RUN_DIR/steps/$name/rollout.json"; then
    for job in "replay-mix-$name" "pg-$name" "scrape-$name" "stub-embed-$name"; do
      runner_stop "$job" TERM || note "replay-mix $name: stopping the runner job $job returned non-zero"
    done
    die "replay-mix $name: --rollout-at stopped the run, since no server of $commit may start: $MIGRATE_ERROR"
  fi
  note "replay-mix $name: --rollout-at rolled Dispatch to $image (commit $commit) at offset ${OPT[rollout-at]}"
}

# replay_arm_drain NAME: with --fleet, the Deployment of --drain's build scaled to 0, so that
# build's processes drain mid-window while the other build keeps serving the one Service.
replay_arm_drain() {
  local name=$1 d
  d=$(replay_fleet_deployment "${OPT[drain]}")
  scale_to "$d" 0 "" "$BUILD_LABEL=$d"
  note "replay-mix $name: --drain-at scaled the fleet build $d (commit ${OPT[drain]}) to 0 at offset ${OPT[drain-at]}"
}

# replay_pods_json NAME DIR: one record per Dispatch pod the run saw (REPLAY_LOG_SEEN), in
# judge_input.go's layout ({pod, address, start_time, ended, final_log, unstamped}), written before
# the sampler's SIGTERM so loadgen scrape-processes merges it. A pod still up gives its address and
# start time from the live listing; one that a kill or a roll replaced is gone from the listing, is
# marked ended, and keeps the address its follower recorded (REPLAY_POD_ADDRESS), which the sampler
# scraped it at. unstamped is read later by the judge from the final metrics log the record names.
replay_pods_json() {
  local name=$1 dir=$2 pods pod addr start ended records='[]'
  pods=$(kube get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json) ||
    die "replay-mix: kubectl could not list the Dispatch pods for pods.json"
  for pod in $REPLAY_LOG_SEEN; do
    addr=$(jq -r --arg p "$pod" '[.items[] | select(.metadata.name == $p) | .status.podIP // empty][0] // ""' <<<"$pods")
    start=$(jq -r --arg p "$pod" '[.items[] | select(.metadata.name == $p) | .status.containerStatuses[]? | select(.name == "envoy-dispatch") | .state.running.startedAt // empty][0] // ""' <<<"$pods")
    if [ -n "$addr" ]; then
      ended=false
      addr=$addr:$REPLAY_METRICS_PORT
    else
      ended=true
      addr=${REPLAY_POD_ADDRESS[$pod]:-}
    fi
    records=$(jq -c --arg p "$pod" --arg a "$addr" --arg s "$start" --argjson e "$ended" --arg f "final-metrics-$pod.log" \
      '. + [{pod: $p, address: (if $a == "" then null else $a end), start_time: (if $s == "" then null else $s end), ended: $e, final_log: $f, unstamped: 0}]' <<<"$records")
  done
  printf '%s\n' "$records" >"$dir/pods.json"
}

# replay_pods_listing NAME DIR WHEN: every pod of the run as the API lists it, into
# DIR/pods-window-WHEN.json and the runner's step directory, where judge-input reads each pod's
# restarts and last termination between the window's start and end listings and the image each
# Dispatch pod ran (the kubelet's imageID), and the deleted-pod watch starts from the start
# listing's resourceVersion. The read is the API's PodList (get --raw): kubectl get's own -o json
# List always holds an empty resourceVersion. A listing that fails is noted and no file is
# written, which the judge reads as unmeasured.
replay_pods_listing() {
  local name=$1 file=$2/pods-window-$3.json selector
  selector=$(jq -rn --arg s "$RUN_LABEL=$RUN" '$s | @uri')
  if ! kube get --raw "/api/v1/namespaces/$NS/pods?labelSelector=$selector" >"$file"; then
    rm -f -- "$file"
    note "replay-mix $name: kubectl could not list the run's pods for ${file##*/}, so the window's restarts are unmeasured"
    return 0
  fi
  runner_put "$file" "/work/steps/$name/${file##*/}"
}

# replay_deleted_watch_cancel: a replay that stops before its window's end stops the deleted-pod
# watch and its parser by their own PIDs and reaps them, so neither outlives the command.
replay_deleted_watch_cancel() {
  local pid
  for pid in "${REPLAY_POD_WATCH_PID:-}" "${REPLAY_POD_PARSE_PID:-}"; do
    [ -n "$pid" ] || continue
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
}

# A deleted pod's last status cannot be recovered from a later list; keep the watch's full object.
replay_deleted_watch_start() {
  local name=$1 dir=$2 rv bound
  REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
  rv=$(jq -er '.metadata.resourceVersion | strings | select(length > 0)' "$dir/pods-window-start.json" 2>/dev/null) || {
    note "replay-mix $name: start listing has no resourceVersion; deleted pods stay unmeasured"
    return 0
  }
  printf '%s\n' "$rv" >"$dir/pods-watch.resource-version"
  mkfifo "$dir/pods-watch.pipe" || die "making the deleted-pod watch pipe failed"
  bound=$((30 + $(duration_seconds "${OPT[duration]}") + RUNNER_RUN_SLACK_SECONDS + 600))
  timeout "$bound" kubectl -n "$NS" get pods -l "$RUN_LABEL=$RUN" --watch-only --output-watch-events \
    --resource-version="$rv" --request-timeout=0 -o json >"$dir/pods-watch.pipe" 2>"$dir/pods-watch.log" &
  REPLAY_POD_WATCH_PID=$!
  (
    set +e
    jq -c --unbuffered . <"$dir/pods-watch.pipe" |
      while IFS= read -r event; do
        jq -ce --arg at "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" '
          if .type == "ERROR" then error("pod watch API error")
          elif .type == "DELETED" then {at: $at, type, object}
          elif .type == "ADDED" or .type == "MODIFIED" or .type == "BOOKMARK" then empty
          else error("unknown pod watch event") end' <<<"$event"
        result=$?
        ((result == 0 || result == 4)) || exit "$result"
      done >"$dir/pods-watch.events"
    result=$?
    printf '%s\n' "$result" >"$dir/pods-watch.parser-status"
    exit "$result"
  ) &
  REPLAY_POD_PARSE_PID=$!
}

replay_deleted_watch_stop() {
  local name=$1 dir=$2 complete=false error="" watch_rc=0 parse_rc=0 rv=""
  if [ -n "$REPLAY_POD_WATCH_PID" ]; then
    # The parser writes its status once the stream has ended, so a status already there means the
    # watch ended before this stop and missed the rest of the window.
    [ -e "$dir/pods-watch.parser-status" ] || complete=true
    kill -TERM "$REPLAY_POD_WATCH_PID" 2>/dev/null || complete=false
    wait "$REPLAY_POD_WATCH_PID" || watch_rc=$?
    wait "$REPLAY_POD_PARSE_PID" || parse_rc=$?
    # This stop's own TERM ends timeout with 143, or with 0 where its kubectl exits 0 on it; an ERROR
    # event or a cut or malformed stream fails the parser.
    [[ $watch_rc == 0 || $watch_rc == 143 ]] || complete=false
    ((parse_rc == 0)) || complete=false
    [ ! -s "$dir/pods-watch.log" ] || complete=false
    rv=$(<"$dir/pods-watch.resource-version")
    rm -f -- "$dir/pods-watch.pipe"
  fi
  [ -f "$dir/pods-window-end.json" ] || complete=false
  "$complete" || error="the pod watch was absent, ended early, or failed; deleted pods are unmeasured"
  jq -n --arg rv "$rv" --argjson complete "$complete" --arg error "$error" \
    --slurpfile events "$dir/pods-watch.events" \
    '{resource_version:$rv,complete:$complete,error:$error,events:$events}' >"$dir/pods-window-deleted.json" ||
    die "writing the deleted-pod watch record failed"
  runner_put "$dir/pods-window-deleted.json" "/work/steps/$name/pods-window-deleted.json"
  REPLAY_POD_WATCH_PID="" REPLAY_POD_PARSE_PID=""
}

# The record of each pod of the run the cluster disturbed (disturbed_pods_json): in a replay-mix
# step's directory, where judge-input reads it, or in the run's directory at down.
DISTURBED_PODS_FILE=disturbed-pods.json
# The reasons of the events that name a pod's loss to the cluster: the kubelet's preemption of it to
# admit a critical pod and its eviction for its node's pressure, which leave the pod Failed, and the
# scheduler's preemption and the taint manager's eviction from a node gone away, which delete it,
# so that only the event names it. The taint manager gives its reason to a deletion it cancels too,
# which DISTURBED_PODS_JQ does not count.
DISTURBED_POD_REASONS='["Preempting","Evicted","Preempted","TaintManagerEviction"]'
# The jq program of disturbed_pods_json, over the run's listing ($listing: its pods and the
# Deployments, StatefulSets and Jobs that own them) and the namespace's pod events ($events, none
# where kubectl refused them). A pod of the run is one the listing names, or one whose name is an
# object's name, a hyphen and the suffix that object's kind gives its pods (a Deployment's ReplicaSet
# and pod hashes, a StatefulSet's ordinal, a Job's pod hash after an indexed Job's index), so a pod of
# another workload whose name only starts with an object's name is none of the run's; its Deployment
# is the one its dispatch-loadtest/deployment label names, else the
# longest such object, else its role. Its disturbances are each event of DISTURBED_POD_REASONS
# that names it since the run was created ($since), timed by the event, a TaintManagerEviction only
# where it marks the pod for deletion; and, for a pod no such
# event names, its status: the DisruptionTarget condition the API server sets on a pod it preempts,
# evicts or kills, or, for a pod of no Job, the phase Failed while no delete of it is under way, a
# phase the kubelet gives a pod of a Deployment or StatefulSet only when it preempts, evicts or
# loses it. A container's restart is none of them: the pod_restarts part counts it.
# shellcheck disable=SC2016 # jq's variables
DISTURBED_PODS_JQ='def ts: if type == "string" then sub("\\.[0-9]+Z$"; "Z") else null end;
  ($listing[0].items // []) as $items
  | [$items[] | select(.kind == "Pod")] as $pods
  | [$items[] | select(.kind == "Deployment" or .kind == "StatefulSet" or .kind == "Job")
      | {prefix: (.metadata.name + "-"), name: (.metadata.labels[$dl] // .metadata.name),
         suffix: {Deployment: "^[a-z0-9]{1,10}-[a-z0-9]{5}$", StatefulSet: "^[0-9]+$", Job: "^([0-9]+-)?[a-z0-9]{5}$"}[.kind]}] as $owners
  | def owner($pod): [$owners[] | select(.prefix as $p | .suffix as $s | $pod | startswith($p) and (.[($p | length):] | test($s)))]
      | max_by(.prefix | length) | .name;
    def deployment($p; $pod): $p.metadata.labels[$dl] // owner($pod) // $p.metadata.labels[$rl];
  [($events[0].items // [])[] | select(.involvedObject.kind == "Pod" and (.reason as $r | any($reasons[]; . == $r))
      and (.reason != "TaintManagerEviction" or ((.message // "") | startswith("Marking for deletion"))))
    | ((.eventTime // .lastTimestamp // .firstTimestamp // .metadata.creationTimestamp) | ts) as $t
    | select($since == "" or ($t != null and $t >= $since))
    | .involvedObject.name as $n | ([$pods[] | select(.metadata.name == $n)][0]) as $p
    | select($p != null or owner($n) != null)
    | {pod: $n, deployment: deployment($p; $n), node: ($p.spec.nodeName // .source.host), reason, message: (.message // ""),
       at: $t, from: "event"}] as $evented
  | [$pods[] | .metadata.name as $n | select(all($evented[]; .pod != $n))
    | ([.status.conditions[]? | select(.type == "DisruptionTarget" and .status == "True")][0]) as $dt
    | select($dt != null or (.status.phase == "Failed" and .metadata.deletionTimestamp == null
        and all(.metadata.ownerReferences[]?; .kind != "Job")))
    | {pod: $n, deployment: deployment(.; $n), node: .spec.nodeName, reason: (.status.reason // $dt.reason // .status.phase),
       message: (.status.message // $dt.message // ""),
       at: ($dt.lastTransitionTime // ([.status.containerStatuses[]?.state.terminated.finishedAt | strings] | max)
         // ([.status.conditions[]? | select(.type == "Ready") | .lastTransitionTime][0]) | ts),
       from: "status"}] as $statused
  | {read_at: $at, events_error: (if $events_error == "" then null else $events_error end),
     pods: ($evented + $statused | sort_by(.at // "~", .pod))}'

# disturbed_pods_json FILE WHO: before the run's pods can go, each pod of the run the cluster
# disturbed (DISTURBED_PODS_JQ), read from the run's pods, the objects that own them and the
# namespace's pod events, into FILE as {read_at, events_error, pods: [{pod, deployment, node, reason,
# message, at, from}]}, each said in the log under WHO; FILE "" says them alone. Events kubectl
# refuses leave the pods' statuses, and events_error gives its refusal, since a pod deleted
# outright is then unread. A listing of the run's pods that fails is said and writes no FILE, so
# the record is unmeasured, never empty, and returns 1.
disturbed_pods_json() {
  local file=$1 who=$2 listing events at err why="" since record lines=() line
  listing=$(mktemp "${TMPDIR:-/tmp}/cluster-disturbed.XXXXXX") || return 1
  events=$(mktemp "${TMPDIR:-/tmp}/cluster-disturbed.XXXXXX") || {
    rm -f -- "$listing"
    return 1
  }
  at=$(utc_now)
  if ! kube_read get pods,deployments,statefulsets,jobs -l "$RUN_LABEL=$RUN" -o json >"$listing"; then
    rm -f -- "$listing" "$events"
    note "$who: kubectl could not list the run's pods (above), so there is no $DISTURBED_PODS_FILE: which pods the cluster preempted, evicted or lost is unmeasured"
    return 1
  fi
  if ! err=$(kube_read get events --field-selector involvedObject.kind=Pod -o json 2>&1 >"$events"); then
    why=${err##*$'\n'}
    why=${why:-kubectl get events failed}
    : >"$events"
    note "$who: kubectl could not list the namespace's pod events ($why), so $DISTURBED_PODS_FILE holds the pods' statuses alone, and a pod deleted outright, as a taint manager's eviction or a scheduler's preemption deletes it, is unmeasured"
  fi
  since=$(jq -r '.created // ""' "$STATE" 2>/dev/null) || since=""
  if ! record=$(jq -n --slurpfile listing "$listing" --slurpfile events "$events" --arg since "$since" --arg at "$at" \
    --arg events_error "$why" --arg dl "$DEPLOYMENT_LABEL" --arg rl "$ROLE_LABEL" --argjson reasons "$DISTURBED_POD_REASONS" "$DISTURBED_PODS_JQ"); then
    rm -f -- "$listing" "$events"
    note "$who: reading the run's pods and their events into $DISTURBED_PODS_FILE failed (above), so there is none: which pods the cluster preempted, evicted or lost is unmeasured"
    return 1
  fi
  rm -f -- "$listing" "$events"
  if [ -n "$file" ] && ! printf '%s\n' "$record" >"$file"; then
    rm -f -- "$file"
    note "$who: writing $file failed, so there is no $DISTURBED_PODS_FILE: which pods the cluster preempted, evicted or lost is unmeasured"
    return 1
  fi
  mapfile -t lines < <(jq -r '.pods[] | "pod \(.pod) of \(.deployment // "an owner not read") on node \(.node // "unknown"): \(.reason) at \(.at // "no recorded time") (its \(.from)): \(.message)"' <<<"$record")
  ((${#lines[@]} > 0)) || note "$who: no pod of run $RUN ended Failed or was preempted or evicted${file:+ ($file)}"
  for line in ${lines[@]+"${lines[@]}"}; do note "$who: $line"; done
}

# replay_disturbed_pods NAME DIR: the step's record of each pod of the run the cluster disturbed
# (disturbed_pods_json), into DIR and the runner's step directory, where judge-input reads it.
replay_disturbed_pods() {
  disturbed_pods_json "$2/$DISTURBED_PODS_FILE" "replay-mix $1" || return 0
  runner_put "$2/$DISTURBED_PODS_FILE" "/work/steps/$1/$DISTURBED_PODS_FILE"
}

# replay_layout_json NAME DIR: <step>/layout.json, the run's layout as it served the step: its name,
# each Dispatch Deployment with its roles, replicas, pod size (the CPU and memory each pod requests)
# and pool sizes (the DISPATCH_POOL_SIZE_* the run set, by setting), and each Dispatch pod the step
# saw (REPLAY_LOG_SEEN) with its Deployment and that Deployment's roles.
replay_layout_json() {
  local name=$1 dir=$2 pod pods='[]'
  for pod in $REPLAY_LOG_SEEN; do
    # shellcheck disable=SC2016 # $p and $d are jq's variables
    pods=$(jq -c --arg p "$pod" --arg d "${REPLAY_POD_DEPLOYMENT[$pod]:-}" '. + [{pod: $p, deployment: $d}]' <<<"$pods")
  done
  # shellcheck disable=SC2016 # $seen is jq's variable
  deployments_jq '{layout: (.layout // "all"), deployments: [deployments[] | {name, roles, replicas, cpu, memory, pools}]}
    | .deployments as $d | . + {pods: [$seen[] | . as $p | . + {roles: ([$d[] | select(.name == $p.deployment) | .roles][0] // [])}]}' \
    --argjson seen "$pods" >"$dir/layout.json"
}

# replay_listing NAME: the copy's Deployments, pods (with each pod's Deployment and whether it serves
# api) and the endpoints of Service dispatch (its EndpointSlices, each endpoint's pod) as step
# NAME's window starts, in the run's log: a run in a Job deletes them at its end, so the log is where
# they can be read after it. The slices are a read of their own, so a Role without it loses only
# that read. A failed read is noted and the step goes on.
replay_listing() {
  local listing slices
  listing=$(kube_read get deployments,pods -l "$RUN_LABEL=$RUN" -L "$DEPLOYMENT_LABEL,$API_LABEL" -o wide 2>&1) ||
    listing="kubectl get deployments,pods failed: $listing"
  note "replay-mix $1: the copy's Deployments and pods at the window's start:"$'\n'"$listing"
  slices=$(kube_read get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=dispatch \
    -o 'custom-columns=SLICE:.metadata.name,POD:.endpoints[*].targetRef.name,READY:.endpoints[*].conditions.ready' 2>&1) ||
    slices="the Service's endpoints were not read: $slices"
  note "replay-mix $1: the endpoints of Service dispatch at the window's start:"$'\n'"$slices"
}

# replay_collect NAME DIR: the step's files gathered where judge-input and job-files, which run in
# the runner, read them. The final metrics logs cluster.sh followed go into the runner's step dir, so
# do layout.json, rollout.json (a --rollout-at run's), stand-ins.json (replay_stand_ins),
# hub-store.json (hub_store_json, the hub_store part's file) and the run's cgroup samples
# (cgroup.jsonl, whose Dispatch lines name their Deployment), and copy.json, the census and the
# rankings where copy ran in the same Job go in beside them (the judge reads them in the issue pod).
# The runner's step dir is copied back here too, for collect.
replay_collect() {
  local name=$1 dir=$2 logf base
  for logf in "$dir"/final-metrics-*.log; do
    [ -e "$logf" ] || continue
    base=${logf##*/}
    runner_put "$logf" "/work/steps/$name/$base"
  done
  replay_layout_json "$name" "$dir"
  runner_put "$dir/layout.json" "/work/steps/$name/layout.json"
  [ ! -f "$dir/rollout.json" ] || runner_put "$dir/rollout.json" "/work/steps/$name/rollout.json"
  replay_stand_ins "$dir" >"$dir/stand-ins.json" || die "replay-mix $name: could not write stand-ins.json from $STATE"
  runner_put "$dir/stand-ins.json" "/work/steps/$name/stand-ins.json"
  replay_window_read "$name" || true
  hub_store_json "$REPLAY_WINDOW_START_S" "$REPLAY_WINDOW_END_S" >"$dir/$HUB_STORE_FILE" || die "replay-mix $name: could not write $HUB_STORE_FILE from $RUN_DIR/$HUB_STORE_READINGS"
  runner_put "$dir/$HUB_STORE_FILE" "/work/steps/$name/$HUB_STORE_FILE"
  # kubectl cp tars a file at the size it read first, and the sampler appends to the run's samples
  # until the run ends, so the runner gets a copy that no longer grows.
  if [ -f "$RUN_DIR/cgroup.jsonl" ]; then
    cp -- "$RUN_DIR/cgroup.jsonl" "$dir/cgroup.jsonl" || die "replay-mix $name: copying the run's cgroup samples failed"
    runner_put "$dir/cgroup.jsonl" "/work/steps/$name/cgroup.jsonl"
  fi
  if [ -f "$RUN_DIR/replay-prepared.json" ]; then
    cp -- "$RUN_DIR/replay-prepared.json" "$dir/replay-prepared.json" || die "copying replay preparation record failed"
    runner_put "$dir/replay-prepared.json" "/work/steps/$name/replay-prepared.json"
  fi
  # shellcheck disable=SC2016 # $1 is the runner's sh variable
  runner_exec sh -c 'd=/work/steps/$1; for f in /work/copy/copy.json /work/copy/census-*.md /work/copy/rank-*.json; do [ -e "$f" ] && cp -f "$f" "$d/"; done; exit 0' sh "$name" ||
    note "replay-mix $name: copying copy.json and the rankings into the step dir failed; job-files ships what it finds"
  kube exec "$RUNNER_POD" -c runner -- tar -C "/work/steps/$name" -czf - . | tar -C "$dir" -xzf - 2>/dev/null ||
    note "replay-mix $name: copying the step's files back from the runner failed; they stay at /work/steps/$name"
}

# REPLAY_STEP_OWN_FILES: the files of its own each replay step writes under one name, which
# judge-input reads by that name in the step's directory and job-files ships where the step holds
# them.
REPLAY_STEP_OWN_FILES=(fleet.json images.json layout.json stand-ins.json hub-store.json background-start.json background-end.json meaning-graphs.json)
# replay_judge NAME MIX: loadgen judge-input reads the exact staged MIX the replay used and
# assembles the step's files into judge-input.json in the runner (with --embed-query-delays, the
# stub embedder's delays by query beside its log, stub-embed.log; for a shape run's base's build,
# -base-build), then loadgen job-files writes
# judge-input.json, meta.json and summary.json (and copy.json, the census, the rankings, the
# database's CPU, db-cpu.json, rollout.json, the pre-window phase's files, the window's webhook
# sender's record and the replay's effects faults, effects-faults.json, a shape run's instance.json,
# neighbour.json, graphs-warm.json and prewarm files, and each of REPLAY_STEP_OWN_FILES, where the
# run has them) to this exec's standard output, which is the run's Job log, so loadgen judge in the
# issue pod reads them from Cloud Logging. The pods' logs (final-metrics-*.log), the stub embedder's
# log and cgroup.jsonl are not shipped: judge-input already read them and wrote what the judge reads
# into judge-input.json, and the issue pod reads nothing else from them.
replay_judge() {
  local name=$1 mix=$2 step=/work/steps/$1 args=() own=() f
  [ -z "${OPT[embed-query-delays]:-}" ] || args=(-embed-query-delays "/work/stub-embed/$name/query-delays")
  [ -z "$REPLAY_BASE_BUILD" ] || args+=(-base-build)
  note "replay-mix $name: assembling the judge's input in the runner (loadgen judge-input)"
  runner_exec /work/loadgen judge-input -step "$step" -mix "$mix" ${args[@]+"${args[@]}"} ||
    die "replay-mix $name: loadgen judge-input failed; the judge has no input"
  note "replay-mix $name: writing the step's files to the Job's log (loadgen job-files); loadgen judge reads them from Cloud Logging in the issue pod"
  for f in "${REPLAY_STEP_OWN_FILES[@]}"; do own+=("$(step_file "$name" "$f")"); done
  # A later step of a shape run ships judge-input.json, meta.json, summary.json and each of
  # REPLAY_STEP_OWN_FILES it holds, which loadgen and this script wrote under those names, as copies
  # under its own (step_file; the last arguments, in REPLAY_STEP_OWN_FILES' order), beside the step-1
  # files.
  # shellcheck disable=SC2016 # $1 to $8, $@, $f and $c are the runner's sh's
  runner_exec sh -c 'cd "/work/steps/$1" || exit 1; [ "$3" = judge-input.json ] || cp -f judge-input.json "$3" || exit 1; [ "$4" = meta.json ] || cp -f meta.json "$4" || exit 1; [ "$5" = summary.json ] || cp -f summary.json "$5" || exit 1; run=$2 j=$3 m=$4 s=$5 log=$6 rate=$7 warm=$8; shift 8; for f in '"${REPLAY_STEP_OWN_FILES[*]}"'; do c=$1; shift; [ -e "$f" ] || continue; [ "$f" = "$c" ] || cp -f "$f" "$c" || exit 1; set -- "$@" "$c"; done; exec /work/loadgen job-files -step . -run "$run" "$j" "$m" "$s" $(ls copy.json census-*.md rank-*.json db-cpu.json rollout.json phase.json background-before.json background-drain.json background-held.json background-base.json webhooks.json replay-prepared.json pods-window-deleted.json effects-faults.json instance.json neighbour.json "$warm" "$log" "$rate" 2>/dev/null) "$@"' sh \
    "$name" "${RUN_NAME:-$RUN}" "$(step_file "$name" judge-input.json)" "$(step_file "$name" meta.json)" "$(step_file "$name" summary.json)" "$(prewarm_log_file "$name")" "$(prewarm_rate_file "$name")" \
    "$(step_file "$name" graphs-warm.json)" "${own[@]}" ||
    die "replay-mix $name: loadgen job-files failed; the judge's input did not reach the Job's log"
}

# replay_meaning_graphs_unread NAME: a replay given no --graph-bound reads no meaning graph, as
# pg-statements -meaning-graphs needs each kind's bound: it says so, and <step>/meaning-graphs.json,
# which job-files ships, records meaning_graphs null with that reason, so the judge reads them as
# unmeasured rather than absent.
replay_meaning_graphs_unread() {
  local why="replay-mix was given no --graph-bound, the server build's exact-read bound of each kind that pg-statements -meaning-graphs reads the meaning graphs at"
  note "replay-mix $1: the meaning graphs are not read at the window's edges: $why"
  # shellcheck disable=SC2016 # $why is jq's variable
  jq -n --arg why "$why" '{meaning_graphs: null, meaning_graphs_unmeasured: $why}' >"$RUN_DIR/meaning-graphs-$1.json" ||
    die "replay-mix $1: writing meaning-graphs.json failed"
  runner_put "$RUN_DIR/meaning-graphs-$1.json" "/work/steps/$1/meaning-graphs.json"
}

# replay_neighbour_start NAME WARMUP_S DURATION: a shared shape run's neighbour load beside the
# replay NAME: loadgen neighbour-drive in the runner on the copy's DSN (runner_start -C) with
# REPLAY_NEIGHBOUR_PROFILE, -start-minute shape's --neighbour-start-minute (default 0), -minutes
# DURATION in whole minutes, -warmup the replay's warm-up (and its -warmup-min and -warmup-end-file
# where it has them), and -duration that warm-up, the window and NEIGHBOUR_AFTER_SECONDS more,
# on REPLAY_NEIGHBOUR_CONNS connections to each database, into <step>/neighbour.json, beside which
# job-files ships it. The replay starts only once the driver's log holds NEIGHBOUR_DRIVING_LINE, so
# the schedule and the replay's warm-up start together; a driver that ends, or prints no such line
# within NEIGHBOUR_START_SECONDS, stops the run.
replay_neighbour_start() {
  local name=$1 job=neighbour-$1 seconds deadline warmup_end=() start=${OPT[neighbour-start-minute]:-0} window_s minutes
  window_s=$(duration_seconds "$3")
  minutes=$((window_s / 60))
  seconds=$(($2 + window_s + NEIGHBOUR_AFTER_SECONDS))
  [ -z "$REPLAY_WARMUP_END_FILE" ] || warmup_end=(-warmup-min "$REPLAY_WARMUP_MIN" -warmup-end-file "$REPLAY_WARMUP_END_FILE")
  runner_put "$REPLAY_NEIGHBOUR_PROFILE" "/work/steps/$name/neighbour-profile.json"
  endpoints "$job"
  note "replay-mix $name: starting the neighbour load (loadgen neighbour-drive, -start-minute $start, -minutes $minutes, -warmup ${2}s, -duration ${seconds}s, -conns $REPLAY_NEIGHBOUR_CONNS) and waiting for its schedule to start before the replay"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen neighbour-drive -dsn-file "$JOB_SECRETS/pg-url" \
    -profile "/work/steps/$name/neighbour-profile.json" -start-minute "$start" -minutes "$minutes" \
    -warmup "${2}s" ${warmup_end[@]+"${warmup_end[@]}"} -duration "${seconds}s" \
    -conns "$REPLAY_NEIGHBOUR_CONNS" -out "/work/steps/$name/neighbour.json"
  deadline=$(($(now) + NEIGHBOUR_START_SECONDS))
  until kube_read exec "$RUNNER_POD" -c runner -- grep -qF "$NEIGHBOUR_DRIVING_LINE" "/work/logs/$job.log" 2>/dev/null; do
    if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/logs/$job.rc" 2>/dev/null || (($(now) >= deadline)); then
      die "replay-mix $name: loadgen neighbour-drive did not start its schedule within $NEIGHBOUR_START_SECONDS s, or ended first, so no replay was started; its log is /work/logs/$job.log in the runner pod"
    fi
    sleep 1
  done
}

# replay_neighbour_stop NAME DIR: the neighbour load beside the replay NAME sent SIGTERM at the
# measured window's end, then waited for while it writes neighbour.json (NEIGHBOUR_STOP_SECONDS); a
# driver that ends otherwise than 0 is said, and the judge then finds neighbour.json missing.
replay_neighbour_stop() {
  local name=$1 rc
  note "replay-mix $name: stopping the neighbour load at the window's end"
  runner_stop "neighbour-$name" TERM || note "replay-mix $name: stopping loadgen neighbour-drive returned non-zero"
  rc=$(runner_wait "neighbour-$name" "$NEIGHBOUR_STOP_SECONDS" "$2")
  [ "$rc" = 0 ] || note "replay-mix $name: loadgen neighbour-drive ended with $rc; see $2/neighbour-$name.log"
}

# replay_db_cpu NAME DIR: the database's CPU over the step's window, db-cpu.json, where the database
# is the copy's Postgres pod: loadgen pod-cpu reads the run's cgroup samples of the Postgres
# container (the sampler's cgroup.jsonl here) over DIR's meta.json window, while the pod is still
# there, and the file goes into the runner's step directory, which job-files ships. A database
# outside the pod has no such samples: the judge reads its CPU from Cloud Monitoring. A reading that
# fails is said, and the judge then finds the database's CPU unmeasured.
replay_db_cpu() {
  local name=$1 dir=$2
  [ "$(state '.database // "incluster"')" = incluster ] || return 0
  note "replay-mix $name: reading the Postgres pod's CPU over the window from the cgroup samples (loadgen pod-cpu)"
  if loadgen_local pod-cpu -step "$dir" -samples "$RUN_DIR/cgroup.jsonl"; then
    runner_put "$dir/db-cpu.json" "/work/steps/$name/db-cpu.json"
  else
    note "replay-mix $name: loadgen pod-cpu wrote no db-cpu.json; the judge finds the database's CPU unmeasured"
  fi
}

# apply_dispatch_fleet NAME IMAGE STEP READY: one --fleet build, rendered from the one dispatch.yaml
# with the build's object name NAME (dispatch-<short sha>), the build label DISPATCH_BUILD=NAME that
# keeps the two builds' Deployment selectors apart, the shared role label dispatch so the one
# dispatch Service and the sampler's dispatch-pods Service reach both builds, the build's image, and
# the build's own migrate step setting STEP (on, or empty for none) and readiness path READY, at that
# path's probe timings (READY_PROBE_READYZ, READY_PROBE_HEALTHZ), not the run's build's, at 0
# replicas (the caller scales it up). The copy's DSN Secret and keys come from state.json
# (manifest_values). It renders before kubectl runs, so a render refusal stops the run as one. The
# run's --dispatch-env is set on it (dispatch_env_set).
apply_dispatch_fleet() {
  local name=$1 image=$2 step=$3 ready=$4 values=() text manifest ready_probe=("${READY_PROBE_HEALTHZ[@]}")
  [ "$ready" != /readyz ] || ready_probe=("${READY_PROBE_READYZ[@]}")
  text=$(manifest_values) || die "replay-mix: reading state.json's values for the fleet build $name failed"
  mapfile -t values <<<"$text"
  manifest=$(render_manifest "$MANIFESTS/dispatch.yaml" "DISPATCH_NAME=$name" "DISPATCH_ROLE=dispatch" "DISPATCH_BUILD=$name" \
    "ENVOY_IMAGE=$image" "DISPATCH_MIGRATE_STEP=$step" "READY_PATH=$ready" \
    "READY_DELAY=${ready_probe[0]}" "READY_PERIOD=${ready_probe[1]}" "READY_TIMEOUT=${ready_probe[2]}" "${values[@]}") ||
    die "replay-mix: rendering the fleet build $name from manifests/dispatch.yaml failed (above), so it was not applied"
  kube "${SSA[@]}" <<<"$manifest" >/dev/null || die "replay-mix: applying the fleet build $name failed"
  dispatch_env_set "$name"
}

# replay_fleet_build_up NAME DEPLOYMENT IMAGE N: one --fleet build started as every build of the
# copy is (the header's migrate step): the probe of IMAGE; for an image that carries envoy-dispatch
# migrate, its migrate step, the Job migrate-DEPLOYMENT of IMAGE (none under up --no-migrate-job),
# a failed step stopping the run, naming its error, before any server of the build starts; then the
# build rendered (apply_dispatch_fleet) with DISPATCH_MIGRATE_STEP=on and readiness on /readyz, scaled
# to N and waited for on /readyz; for any other image, rendered with neither, ready on /healthz, and
# scaled to N. MIGRATE_CARRIES keeps the probe's answer.
replay_fleet_build_up() {
  local name=$1 d=$2 image=$3 n=$4
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  if "$MIGRATE_CARRIES"; then
    if [ "$(state '.migrate_job != false')" = true ]; then
      migrate_job_run "$d" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on ||
        die "replay-mix $name: --fleet stopped the run, since no server of the build $d may start: $MIGRATE_ERROR"
    else
      note "migrate step: up --no-migrate-job, so no migrate Job runs and the build $d's servers start on the database as it is"
    fi
    apply_dispatch_fleet "$d" "$image" on /readyz
    dispatch_scale_ready "$d" "$n"
  else
    apply_dispatch_fleet "$d" "$image" "" /healthz
    scale_to "$d" "$n"
  fi
}

# replay_mix_fleet_up NAME: the --fleet arm's two Dispatch Deployments, one per build. The single
# dispatch Deployment is scaled to 0 first, so only the fleet serves; each build is a
# dispatch-<short sha> Deployment of the build's image at its replica count, behind the one dispatch
# Service, started as its own build (replay_fleet_build_up), and a fleet with a build that carries no
# migrate is then waited for on /healthz.
# REPLAY_DISPATCH_DEPLOYMENTS becomes the builds, so the hooks, the final stop and the log followers
# cover both.
replay_mix_fleet_up() {
  local name=$1 sha n d image deployments=() healthz=false
  note "replay-mix $name: --fleet: scaling the single Dispatch deployment to 0 and bringing up the two builds (${OPT[fleet]})"
  scale_to "${P}dispatch" 0
  while read -r sha n; do
    d=$(replay_fleet_deployment "$sha")
    image=$(image_for_commit "$sha")
    replay_fleet_build_up "$name" "$d" "$image" "$n"
    "$MIGRATE_CARRIES" || healthz=true
    deployments+=("$d")
    note "replay-mix $name: --fleet: build $d is the image $image (commit $sha) at $n replica(s)"
  done < <(replay_fleet_builds "${OPT[fleet]}")
  REPLAY_DISPATCH_DEPLOYMENTS=("${deployments[@]}")
  ! "$healthz" || wait_dispatch_healthy
}

# replay_images_json NAME: the run's build-commit -> image-reference map into <step>/images.json,
# then loadgen fleet-peers (in the runner, reading the copy's DSN composed from the runner's
# secretKeyRef env) writes one fleet.json entry per Dispatch process of the run, each with its
# build's image digest from images.json. A run without --fleet writes its one build; a --fleet run
# writes both. It runs while the processes are still registered (before the final stop); fleet.json
# ships to the Job's log with job-files (replay_judge) and the report carries it as fleet.peers.
# judge-input reads images.json in the runner too, for the build of the image the Dispatch pods ran.
replay_images_json() {
  local name=$1 dir=$RUN_DIR/steps/$1 images script sha _
  if [ -n "${OPT[fleet]:-}" ]; then
    images='{}'
    while read -r sha _; do
      images=$(jq -c --arg c "$sha" --arg i "$(image_for_commit "$sha")" '. + {($c): $i}' <<<"$images")
    done < <(replay_fleet_builds "${OPT[fleet]}")
  else
    images=$(jq -nc --arg c "$(state .dispatch_commit)" --arg i "$(state .images.dispatch)" '{($c): $i}')
  fi
  printf '%s\n' "$images" >"$dir/images.json"
  runner_put "$dir/images.json" "/work/steps/$name/images.json"
  note "replay-mix $name: reading the fleet's processes from the copy (loadgen fleet-peers) into fleet.json"
  # shellcheck disable=SC2016 # $f is the runner's sh variable, composed from its secretKeyRef env
  script=$(printf '%s\n/work/loadgen fleet-peers -pg-file "$f" -images %s -out %s\n' \
    "$COPY_DSN_ENV_PREFIX" "/work/steps/$name/images.json" "/work/steps/$name/fleet.json")
  runner_exec -i sh -c "$script" sh ||
    note "replay-mix $name: loadgen fleet-peers failed; the report carries no fleet section"
}

# replay_mix_run NAME MIX RATE SESS HOUR DURATION PROBE: the replay of the saved mix against the
# copy, into steps/NAME (the header, replay-mix). The copy's Dispatch must be up (cluster.sh copy or
# start --reuse-copy raised it); replay-mix scales it nowhere up, only down at the drain.
replay_mix_run() {
  local name=$1 mix=$2 rate=$3 sess=$4 hour=$5 duration=$6 probe=$7
  local dir=$RUN_DIR/steps/$name base=${mix##*/}
  [ ! -e "$dir" ] || die "$dir exists: name another replay-mix, or remove it"
  # The copy's hub claims, made at up, hold this run's writes, or nothing of the run starts; claims
  # given in bytes (shape --hub-claim-bytes) hold the measured growth, not every byte sent, and the
  # store watch guards them.
  local claim
  claim=$(state ".hub_claim_gi // $HUB_CLAIM_DEFAULT_GI") || die "replay-mix $name: reading the hub's claim from $STATE failed"
  hub_claim_inputs
  hub_claim_size
  [ -n "$(state '.hub_claim_bytes // empty')" ] || ((HUB_NEED_GI <= claim)) ||
    die "replay-mix $name: run $RUN's hub claims are ${claim}Gi each, and $HUB_NEED_WORDS; nothing was started. Shorten --phase-duration or --duration, or bring the copy up with tenfold, which sizes the claims from them"
  ensure_daemons
  [ -n "$(find_pod dispatch || true)" ] ||
    die "replay-mix: no running Dispatch pod; cluster.sh copy (or start --reuse-copy) must bring the copy up first"
  if [ -n "${OPT[merges-per-day]:-}" ] && [ -z "$(state '.github_fake // empty | .latency')" ]; then
    die "replay-mix: --merges-per-day merges the open heads the GitHub fake's run seeded (seeded-heads.json), and run $RUN names no --github-fake"
  fi
  if [ "$(state '.layout // "all"')" != all ] && [ -n "${OPT[fleet]:-}${OPT[rollback-after-ddl]:-}" ]; then
    die "replay-mix: --fleet and --rollback-after-ddl run a build as one Deployment of every role, and run $RUN has layout $(state .layout); bring the copy up with --layout all for them"
  fi
  if [ -n "${OPT[background-multiple]:-}" ] && [ "$(state '.layout // "all"')" != split ]; then
    die "replay-mix: --background-multiple runs the pre-window phase, whose step 2 stops the worker role alone, and run $RUN has layout $(state '.layout // "all"'); bring the copy up with --layout split"
  fi
  local load=false copy_multiple
  [ -z "${OPT[background-multiple]:-}" ] || load=true
  webhook_rates_needed replay-mix "$(state '.github_fake // empty | .latency')" "$load" "run $RUN"
  [ -n "$(state '.stub_legion // empty | .answer_time')" ] ||
    die "replay-mix: run $RUN was brought up with no --legion-sample, and a replay of production's day runs its Legion daemons' stand-in on it, since that day's whole reads and state events are in it; bring the copy up with up --legion-sample FILE"
  named_days_check "$mix"
  # The phase writes each of its items to M replicas, so M is at most the multiple the copy holds,
  # which the copy chose where the run gave it none: refused here, before any step of the replay.
  if [ -n "${OPT[background-multiple]:-}" ]; then
    copy_multiple=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er '.multiple | numbers') ||
      die "replay-mix: reading the copy's multiple from $COPY_DIR/copy.json in the runner failed, so --background-multiple cannot be held to it; nothing was started"
    background_multiple_fits replay-mix "$copy_multiple" "$COPY_DIR/copy.json in the runner"
  fi
  mkdir -p -- "$dir" "$RUN_DIR/phases"
  printf '%s\n' "$name" >>"$RUN_DIR/phases/replay-mix"
  REPLAY_LOG_PIDS=() REPLAY_LOG_SEEN=" "
  note "replay-mix $name: mix ${base}, rate-multiple $rate, session-multiple $sess, mix-hour $hour, window $duration${probe:+, probe $probe}"
  [ -z "${OPT[webhook-no-record]:-}" ] ||
    note "replay-mix $name: no webhook sender runs, in the pre-window phase or the window, since the named day holds no delivery to production's listener: ${OPT[webhook-no-record]}"

  # The serving Dispatch deployments: the run's own (its layout's), or a --fleet run's two builds
  # behind the one dispatch Service. The hooks, the final stop and the log followers read it.
  mapfile -t REPLAY_DISPATCH_DEPLOYMENTS < <(dispatch_replicas | cut -d' ' -f1)

  # The headless Service so the sampler resolves every Dispatch process.
  note "replay-mix $name: applying the headless Service dispatch-pods so the sampler reaches each Dispatch process"
  apply_manifest dispatch-pods.yaml

  put_loadgen
  runner_exec mkdir -p "/work/steps/$name" || die "replay-mix: mkdir /work/steps/$name in the runner failed"
  # The campaign reads which step runs before it touches that step's yield file.
  # shellcheck disable=SC2016 # $1 is the runner's sh's
  runner_exec sh -c 'printf "%s\n" "$1" >/work/steps/current' sh "$name" || die "replay-mix $name: writing /work/steps/current in the runner failed"
  runner_put "$mix" "/work/steps/$name/$base"
  local staged
  for staged in ${REPLAY_STEP_FILES[@]+"${REPLAY_STEP_FILES[@]}"}; do runner_put "$staged" "/work/steps/$name/${staged##*/}"; done
  [ -z "${OPT[webhook-rates]:-}" ] || runner_put "${OPT[webhook-rates]}" "/work/steps/$name/webhook-rates.json"
  [ -z "${OPT[background-base]:-}" ] || runner_put "${OPT[background-base]}" "/work/steps/$name/$BACKGROUND_BASE_FILE"
  replay_credentials_prepare "$name"
  # The delivery settings the merges drivers of the pre-window phase and the window read, given
  # as the replay's personal token, which replay_credentials_prepare made.
  delivery_settings_give "$name"

  # The copy's stub embedder, from every run's start, rolls the run's own Deployments to it, so it
  # starts before a --fleet run's builds come up: they render with it, and the run's own
  # Deployments, which the fleet scales to 0, stay at 0.
  stub_embed_start "$name"
  [ -z "${OPT[fleet]:-}" ] || replay_mix_fleet_up "$name"
  # The copy's file store holds generated bytes of each version whose row holds none, and the
  # Legion daemons' stand-in answers and publishes, from before the pre-window phase, whose step 3
  # replays the day's writes with the worker stopped, and the window's first count.
  file_store_rewrite "$name"
  stub_legion_start "$name" "$rate"
  # The sessions subscribed to pull request topics, from before the pre-window phase, whose step 1
  # drains the merge-state reads their subscriptions owe and whose step 3 feeds more.
  [ -z "$(state '.github_fake // empty | .latency')" ] || replay_pr_subscribers_start "$name"
  # The pre-window phase, steps 0 to 7, whose step 6 is the window's start count.
  [ -z "${OPT[background-multiple]:-}" ] || replay_prewindow "$name" "$base" "$hour"

  # The server's two test hooks, before the run (--fault-delay, --fault-plant).
  replay_mix_hooks "$name"
  # A shape run's measured and headroom steps start once the meaning graphs are walkable, after the
  # last roll of Dispatch and before anything of the window starts; a step whose graphs stay cold
  # is void, and a measured step whose wait reached its deadline, or ended past --start-by, is late;
  # none of its window runs (down stops what the step started).
  if [ -n "$REPLAY_GRAPHS_WARM" ]; then
    replay_graphs_warm "$name"
    [ -z "$REPLAY_VOID$REPLAY_LATE" ] || return 0
  fi

  # Every background loop's owed work counted, before the window, unless the phase counted it.
  [ -n "${OPT[background-multiple]:-}" ] || replay_background "$name" start
  replay_listing "$name"

  # Follow each Dispatch pod's log for its final metrics lines, from before the window.
  replay_logs_follow "$name" "$dir"

  # Both readers wait for window_start in the meta.json loadgen run writes before the window; the
  # statements reader also reads the meaning graphs' state at the window's start and end. The
  # process sampler continues through the drain; the statements reader stops before it.
  note "replay-mix $name: starting the per-process sampler (loadgen scrape-processes)"
  runner_start "scrape-$name" /work/loadgen scrape-processes \
    -targets "${P}dispatch-pods.$NS.svc:$REPLAY_METRICS_PORT" -interval "${REPLAY_SCRAPE_INTERVAL}s" \
    -pods "/work/steps/$name/pods.json" -meta "/work/steps/$name/meta.json" -out "/work/steps/$name/envoy-processes.jsonl"
  [ -z "$REPLAY_NEIGHBOUR_PROFILE" ] || replay_neighbour_start "$name" "$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")" "$duration"
  endpoints "pg-$name"
  local pg_secrets=$JOB_SECRETS pg_args=() bound
  # The meaning graphs' state at the window's start and end at each --graph-bound, but on the base's
  # build, which has none; a run given no bound reads none (replay_meaning_graphs_unread).
  if [ -z "$REPLAY_BASE_BUILD" ] && ((${#GRAPH_BOUNDS[@]} > 0)); then
    pg_args=(-meaning-graphs)
    for bound in "${GRAPH_BOUNDS[@]}"; do pg_args+=(-bound "$bound"); done
  elif [ -z "$REPLAY_BASE_BUILD" ]; then
    replay_meaning_graphs_unread "$name"
  fi
  # --hot-set-relations: pg-statements records each listed relation's size at the window's start.
  if [ -n "${OPT[hot-set-relations]:-}" ]; then
    runner_put "${OPT[hot-set-relations]}" "/work/steps/$name/hot-set-relations.txt"
    pg_args+=(-hot-set-relations "/work/steps/$name/hot-set-relations.txt")
  fi
  note "replay-mix $name: starting loadgen pg-statements at the window's start"
  runner_start -C "$pg_secrets" "pg-$name" \
    /work/loadgen pg-statements -step "/work/steps/$name" -meta "/work/steps/$name/meta.json" -pg-file "$pg_secrets/pg-url" ${pg_args[@]+"${pg_args[@]}"}

  # The replay: loadgen run -source mix with the mix, copy.json and the copy's DSN for its pools.
  endpoints "replay-mix-$name"
  local probe_args=() run_seconds step_parts=pod_restarts,pg_statements,hub_store,layout,background,stand_ins warmup=${OPT[warmup]:-${HUB_WARMUP_SECONDS}s} warmup_s warmup_end=() window_end=()
  warmup_s=$(duration_seconds "$warmup")
  [ -z "$REPLAY_WARMUP_END_FILE" ] || warmup_end=(-warmup-min "$REPLAY_WARMUP_MIN" -warmup-end-file "$REPLAY_WARMUP_END_FILE")
  [ -z "$REPLAY_WINDOW_END_FILE" ] || window_end=(-window-end-file "$REPLAY_WINDOW_END_FILE")
  [ -z "$probe" ] || probe_args=(-probe "$probe")
  # A run that names the GitHub fake reads its counts at the window's start and end, and a mix
  # change (--mix-change) is the run's own change of the saved mix.
  # The pull request subscribers' record is a part of a run with the fake, whose sessions the
  # judge's live-sessions lines leave out.
  if [ -n "$(state '.github_fake // empty | .latency')" ]; then
    probe_args+=(-github-fake "http://${P}github-fake.$NS.svc:9022")
    step_parts+=,pr_subscribers
  fi
  [ -z "${OPT[rollout-at]:-}" ] || step_parts+=,rollout
  [ -z "${OPT[background-multiple]:-}" ] || step_parts+=,phase
  [ -z "${OPT[webhook-rates]:-}" ] || step_parts+=,webhooks
  [ -z "${OPT[mix-change]:-}" ] || probe_args+=(-mix-change "${OPT[mix-change]}")
  # The merges driver: merges of the copy's open heads, from the list loadgen pr-heads seeded, and
  # whether the load test gave the copy its delivery settings, as loadgen delivery-settings recorded.
  if [ -n "${OPT[merges-per-day]:-}" ]; then
    probe_args+=(-merges-per-day "${OPT[merges-per-day]}" -merge-heads "$COPY_DIR/seeded-heads.json" -merge-settings "$COPY_DIR/delivery-settings.json")
    [ -z "${OPT[merge-views]:-}" ] || probe_args+=(-merge-views "${OPT[merge-views]}")
  fi
  run_seconds=$((warmup_s + $(duration_seconds "$duration") + 20 + RUNNER_RUN_SLACK_SECONDS))
  # Every pod of the run as the window opens, against which the end listing counts restarts.
  replay_pods_listing "$name" "$dir" start
  : >"$dir/pods-watch.events"
  replay_deleted_watch_start "$name" "$dir"
  stand_in_served "$name" start
  note "replay-mix $name: starting the replay (loadgen run -source mix)"
  REPLAY_START_S=$(now) REPLAY_STARTED_AT=$(utc_ms)
  REPLAY_WINDOW_START_S=$((REPLAY_START_S + warmup_s)) REPLAY_WINDOW_END_S=$((REPLAY_START_S + warmup_s + $(duration_seconds "$duration")))
  # -step-parts names the parts this step runs whose files the judge reads, so a missing one reads
  # as unmeasured, never as 0.
  runner_start -C "$JOB_SECRETS" "replay-mix-$name" \
    /work/loadgen run -source mix -allow-foreign -name "$name" -out "/work/steps/$name" -events 0 -requests 0 \
    -mix "/work/steps/$name/$base" -copy /work/copy/copy.json -mix-hour "$hour" \
    "${REPLAY_CREDENTIAL_FLAGS[@]}" \
    -rate-multiple "$rate" -session-multiple "$sess" -duration "$duration" ${window_end[@]+"${window_end[@]}"} -warmup "$warmup" ${warmup_end[@]+"${warmup_end[@]}"} -grace 20s \
    -rng-seed 1 -build-commit "$(state .dispatch_commit)" -step-parts "$step_parts" \
    ${probe_args[@]+"${probe_args[@]}"} "${ENDPOINTS[@]}"
  # The webhook sender, through the warm-up and the window, at the run's rate multiple.
  [ -z "${OPT[webhook-rates]:-}" ] ||
    replay_webhooks_start "$name" "webhooks-$name" "/work/steps/$name/$WEBHOOKS_FILE" "$hour" "$((warmup_s + $(duration_seconds "$duration")))s" -rate-multiple "$rate"

  # The timed arms fire while the run drives the copy.
  replay_mix_arms_fire "$name"

  local rc
  rc=$(runner_wait "replay-mix-$name" "$run_seconds" "$dir")
  [ "$rc" = 0 ] || note "replay-mix $name: loadgen run ended with exit $rc (see $RUN_DIR/logs/replay-mix-$name.log)"
  if [ -n "${OPT[webhook-rates]:-}" ]; then
    rc=$(runner_wait "webhooks-$name" "$run_seconds" "$dir")
    [ "$rc" = 0 ] || note "replay-mix $name: the webhook sender ended with exit $rc, and its record says what it sent (see $dir/webhooks-$name.log)"
  fi
  stand_in_served "$name" end

  # pg-statements gets its SIGTERM at the measured window's end, before the drain, so the drain's
  # statements are out (loadtest/vm/vm.sh pg_collect_end).
  note "replay-mix $name: stopping loadgen pg-statements at the window's end, before the drain"
  runner_stop "pg-$name" TERM || note "replay-mix $name: stopping pg-statements returned non-zero; it keeps whatever it wrote"
  [ -z "$REPLAY_NEIGHBOUR_PROFILE" ] || replay_neighbour_stop "$name" "$dir"
  replay_background "$name" end

  # The drain: every Dispatch process stays up for 60 s and two scrape intervals, so each frame of
  # the window lands in the live histogram and the last scrape is taken after it.
  local drain=$((REPLAY_DRAIN_SECONDS + 2 * REPLAY_SCRAPE_INTERVAL))
  note "replay-mix $name: draining for $drain s (60 s and two scrape intervals) with every Dispatch process up"
  sleep "$drain"

  # pods.json before the sampler's SIGTERM, then the sampler stopped; the window's end listing of
  # every pod and the record of each pod the cluster disturbed beside it, before any Dispatch
  # Deployment is scaled to 0, whose stop deletes pods by intent.
  replay_pods_json "$name" "$dir"
  runner_put "$dir/pods.json" "/work/steps/$name/pods.json"
  replay_pods_listing "$name" "$dir" end
  replay_deleted_watch_stop "$name" "$dir"
  replay_disturbed_pods "$name" "$dir"
  note "replay-mix $name: stopping the per-process sampler"
  runner_stop "scrape-$name" TERM || note "replay-mix $name: stopping the sampler returned non-zero"

  # fleet.json, while the Dispatch processes are still registered (loadgen fleet-peers).
  replay_images_json "$name"

  # Each Dispatch process stopped so it writes its final metrics lines, which the followers keep.
  replay_logs_follow "$name" "$dir"
  note "replay-mix $name: stopping each Dispatch process so it writes its final metrics lines"
  local stopd
  for stopd in "${REPLAY_DISPATCH_DEPLOYMENTS[@]}"; do
    if [ -n "${OPT[fleet]:-}" ]; then
      scale_to "$stopd" 0 "" "$BUILD_LABEL=$stopd"
    else
      scale_to "$stopd" 0 "" "$DEPLOYMENT_LABEL=$stopd"
    fi
  done
  replay_logs_stop
  runner_stop "stub-embed-$name" TERM || note "replay-mix $name: stopping the stub embedder returned non-zero"
  runner_stop "stub-legion-$name" TERM || note "replay-mix $name: stopping the Legion daemons' stand-in returned non-zero"
  if [ -n "$(state '.github_fake // empty | .latency')" ]; then
    runner_stop "pr-subscribers-$name" TERM || note "replay-mix $name: stopping loadgen pr-subscribers returned non-zero"
    rc=$(runner_wait "pr-subscribers-$name" 60 "$dir")
    [ "$rc" = 0 ] || note "replay-mix $name: loadgen pr-subscribers ended with $rc; its record says what it held (see $dir/pr-subscribers-$name.log)"
  fi

  # The step's files collected, the database's CPU read from the Postgres pod's samples while the
  # pod is there, then judge-input and job-files run in the runner (the Job's log).
  replay_collect "$name" "$dir"
  replay_db_cpu "$name" "$dir"
  runner_exec cp "/work/logs/stub-embed-$name.log" "/work/steps/$name/stub-embed.log" ||
    note "replay-mix $name: copying the stub embedder's log into the step directory failed; judge-input reads no stub-embed.log"
  replay_judge "$name" "/work/steps/$name/$base"
  runner_stop stub-broker TERM || die "stopping the replay broker before credential removal failed"
  rc=$(runner_wait stub-broker 60)
  [[ $rc =~ ^[0-9]+$ ]] || die "waiting for the replay broker to stop failed"
  copy_is_ours "the replay credentials" || die "the lock no longer owns the replay credentials"
  runner_exec rm -rf -- "$REPLAY_CREDENTIAL_DIR" || die "removing the replay credentials failed"
  stub_broker_start

  [ -z "${OPT[rollback-after-ddl]:-}" ] || replay_rollback_after_ddl "$name"
  note "replay-mix $name done: steps/$name (loadgen judge, in the issue pod, reads the Job's log for the verdict)"
}

# replay_rollback_after_ddl NAME: --rollback-after-ddl, once the run's own files are shipped and its
# Dispatch stopped: the older server of the named commit started on the head-migrated copy (the
# head's Dispatch migrated it during the run) as every build of the copy is (the header's migrate
# step): the probe of its image; for one that carries envoy-dispatch migrate, its migrate step (none
# under up --no-migrate-job), a failed step stopping the run, naming its error, before any server of
# the build starts; then Dispatch rendered with the build's image, migrate step setting and readiness
# (apply_dispatch_one at 0), scaled to 1 and waited for on /readyz for a build with the step, on
# /healthz for one without. Whether it serves is the result, not the run's: that path's answer, or,
# for a server that never becomes ready (one that refuses the ahead schema), the refusal it logged.
replay_rollback_after_ddl() {
  local name=$1 commit=${OPT[rollback-after-ddl]} image ready=/healthz pod body="" logs
  image=$(image_for_commit "$commit")
  migrate_probe_start "$image"
  migrate_probe_result "$image"
  if "$MIGRATE_CARRIES"; then
    ready=/readyz
    if [ "$(state '.migrate_job != false')" = true ]; then
      migrate_job_run "${P}dispatch" "ENVOY_IMAGE=$image" DISPATCH_MIGRATE_STEP=on ||
        die "replay-mix $name: --rollback-after-ddl stopped the run, since no server of $commit may start: $MIGRATE_ERROR"
    else
      note "migrate step: up --no-migrate-job, so no migrate Job runs and the servers of $commit start on the database as it is"
    fi
  fi
  copy_is_ours "deployment ${P}dispatch" ||
    die "refusing to render deployment ${P}dispatch in $NS with $image: the lock does not give this run that deployment (above), and rendering it would replace another run's copy under it"
  # shellcheck disable=SC2016 # $c, $i and $s are jq's variables
  state_set '.dispatch_commit = $c | .images.dispatch = $i | .migrate_step = $s' --arg c "$commit" --arg i "$image" --argjson s "$MIGRATE_CARRIES"
  note "replay-mix $name: --rollback-after-ddl: starting the server of $commit ($image) on the head-migrated copy"
  apply_dispatch_one 0
  if "$MIGRATE_CARRIES"; then
    isolated dispatch_scale_ready "${P}dispatch" 1
  else
    isolated scale_to "${P}dispatch" 1
  fi
  if ((ISOLATED_RC == 0)); then
    pod=$(find_pod dispatch || true)
    [ -z "$pod" ] || body=$(kube_read exec "$pod" -c envoy-dispatch -- curl -fsS --max-time 5 "http://127.0.0.1:8766$ready" 2>/dev/null || true)
    note "replay-mix $name: --rollback-after-ddl: the server of $commit serves the head-migrated copy ($ready ${body:-unavailable})"
  else
    logs=$(kube logs "deployment/${P}dispatch" -c envoy-dispatch --tail=20 2>/dev/null | tr '\n' ' ' || true)
    note "replay-mix $name: --rollback-after-ddl: the server of $commit does NOT serve the head-migrated copy (it was not ready on $ready, exit $ISOLATED_RC); the refusal it logged: ${logs:-none}"
  fi
}

# collect: the run's own outputs, read from its directory on this pod. It reaches no pod of the
# copy (collect_run runs loadgen on this pod and uploads with dispatch), so its run is the one
# --run names even when the lock names another: a worker whose run is down packs and uploads it
# while the next run holds the namespace.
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
  # The manifest names no issue; the operator does, and the parts are read from it.
  [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "replay-prepare: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none); refusing before it touches the copy"
  [ -z "$from_dir" ] || [ -d "$from_dir" ] || die "replay-prepare: --from-dir $from_dir is not a directory"
  use_run
  [ "$(state '.layout // "all"')" = all ] ||
    die "replay-prepare: run $RUN has layout $(state .layout); replay-prepare starts the one Deployment of every role and waits on its background fills, so it runs on a copy brought up with --layout all"
  replay_prepare_run "$manifest" "$from_dir"
}

cmd_replay() {
  parse "namespace run from to typing-peers typing-rate typing-docs open-docs" "typing" "$@"
  positional 1 "NAME"
  use_run
  typing_parse
  open_docs_parse
  run_replay "${POS[0]}" "${OPT[from]:-0}" "${OPT[to]:-39m}" replay
}

# open-docs: the open-documents drive alone (see the header); its flags are refused before the
# run is read, and open_docs_run refuses the rest before it touches the copy.
cmd_open_docs() {
  parse "namespace run multiple warmup duration updates-per-minute" "" "$@"
  positional 1 "NAME"
  local name=${POS[0]} multiple=${OPT[multiple]:-} warmup=${OPT[warmup]:-5m} duration=${OPT[duration]:-1h} rate=${OPT[updates-per-minute]:-1}
  valid step "$name" || die "step name '$name' may hold only letters, digits, '.', '_' and '-'"
  [ -n "$multiple" ] || die "open-docs: --multiple is required: how many times the drive holds the reading's documents open, a whole number from 1 to 100"
  valid multiple "$multiple" || die "open-docs: --multiple '$multiple' is not a whole number from 1 to 100"
  valid offset "$warmup" || die "open-docs: --warmup '$warmup' is not 0 or a whole number of s, m or h"
  valid duration "$duration" || die "open-docs: --duration '$duration' is not a whole number of s, m or h"
  positive_rate "$rate" ||
    die "open-docs: --updates-per-minute '$rate' is not a number of updates per minute above 0 (for example 1 or 0.5)"
  use_run
  open_docs_run "$name" "$multiple" "$warmup" "$duration" "$rate"
}

# status: the lock, the run (its PID namespace and its hold), its daemons and its pods.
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

# hold: set or extend the hold on the run that is up, so its heartbeat renews the lock while no
# command of it runs. It starts the run's daemons again when they stopped before it.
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
  parse "namespace storage-class dispatch-commit pg-major production-repo pg-volume source-size-gib claim-multiple pg-cpu pg-memory pg-compute-class dispatch-memory listener-image stored-order-source stored-order-checker-commit browsertype-commit database db-host db-port db-instance db-login-secret prod-address instance-prefix grace-seconds prestop-seconds chat-sample chat-no-record gateway-sample gateway-no-record broker-sample broker-no-record identity-sample identity-no-record legion-sample file-store-sample file-store-no-record file-store-latency profile manifest upload-issue keep-for" "keep no-migrate-job" "$@"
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
  # A seeded manifest runs the replay phases, whose parts are file artifacts of the operator's
  # issue; a null-seed manifest skips them and needs none.
  [ "$(jq '.seed == null' "$manifest")" = true ] || [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "all: LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none)"
  RUN_TAKEN=""
  trap all_exit EXIT
  exit_on_signal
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
  # The replay on the 16 vCPU database, then on the 4 vCPU one after its 1x step.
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

# all_exit: all's trap: up's scratch directory for the checker removed; any exit with a run taken
# runs down, unless --keep, which instead holds the run for --keep-for, so its heartbeat renews the
# lock while the caller types steps and replays and no up of another worker calls it stale.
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

# run-job: the run's Job manifest for INFRA's controller to submit (dispatch://INFRA-7159, the access
# probe). It prints, never applies, a v1 List in --namespace carrying a batch/v1 Job -- and, when the
# cluster.sh args after -- name local --mix, --reuse-copy, --chat-sample, --gateway-sample,
# --merge-window-sample, --identity-sample, --webhook-rates or --background-base files, a ConfigMap holding each. The Job
# runs cluster.sh <args...> in in-cluster mode (LOADTEST_CLUSTER_IN_CLUSTER=1), with POD_UID from the
# downward API (metadata.uid) and LEGION_ISSUE from this printing shell, so up's lock names its
# holder. serviceAccountName dispatch-scratch-runner -- the one manifest that names a ServiceAccount
# -- its token mounted (automountServiceAccountToken true), backoffLimit 0, restartPolicy Never, the
# operator's --active-deadline-seconds as activeDeadlineSeconds, a pod the cluster autoscaler may not
# evict to scale a node down (safe-to-evict false, as every pod of the copy), the --image carrying
# cluster.sh, kubectl, jq and a static loadgen, and resources for cluster.sh alone (it drives the
# other pods), with LOADTEST_IMAGE, the --image, which recall's Job runs where it names no other.
# The ConfigMap is mounted read-only and the command line is rewritten to the mounted
# paths; files over the ConfigMap's 1 MiB limit, alone or together, are refused. The output holds no
# Secret value: the images and the DSN Secret's name reach it, no Secret value does.
cmd_run_job() {
  local -a outer=() inner=()
  local a seen=0
  for a in "$@"; do
    if [ "$seen" = 0 ] && [ "$a" = -- ]; then seen=1; continue; fi
    if [ "$seen" = 0 ]; then outer+=("$a"); else inner+=("$a"); fi
  done
  [ "$seen" = 1 ] ||
    die "run-job: the cluster.sh args come after -- (run-job --name <job> --namespace <ns> --image <ref@sha256> --active-deadline-seconds <n> -- <cluster.sh args...>)"
  parse "namespace name image active-deadline-seconds" "create own-names" "${outer[@]}"
  positional 0 "no positional arguments before --"
  local name=${OPT[name]:-} image=${OPT[image]:-} deadline=${OPT[active-deadline-seconds]:-} own=${OPT[own-names]:-}
  ((${#inner[@]} > 0)) || die "run-job: no cluster.sh args after --; the Job runs cluster.sh <args...>"
  [ -n "$name" ] || die "run-job: --name <job> is required: the Job's name (up makes the run id)"
  [[ $name =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] ||
    die "run-job: --name '$name' is not a Kubernetes object name (a DNS label: at most 63 characters, lowercase letters, digits and '-', beginning and ending with a letter or digit)"
  [ -z "$own" ] || ((${#name} <= RUN_NAME_MAX)) ||
    die "run-job: --own-names takes a --name of at most $RUN_NAME_MAX characters, which each object of the run's copy takes ahead of its own name, so the longest stays a DNS label: '$name' is ${#name}"
  [ -n "$image" ] || die "run-job: --image <ref@sha256> is required: the loadtest image (ghcr.io/$LEGION_REPO/loadtest@sha256:<digest> for loadtest:<sha>, published beside envoy:<sha>) carrying cluster.sh, kubectl, jq and a static loadgen"
  valid image "$image" || die "run-job: --image '$image' is not registry/repository@sha256:<digest>"
  [ -n "$deadline" ] || die "run-job: --active-deadline-seconds <n> is required: the Job's activeDeadlineSeconds, the operator's bound on the run"
  [[ $deadline =~ ^[1-9][0-9]*$ ]] || die "run-job: --active-deadline-seconds '$deadline' is not a whole number of seconds"
  # LEGION_ISSUE reaches the Job from this printing shell; up's lock names it, so refuse an invalid
  # one before printing.
  valid issue "${LEGION_ISSUE:-}" ||
    die "run-job: LEGION_ISSUE ('${LEGION_ISSUE:-}') is not an issue key; the Job carries it so up's lock names it (a Legion pod sets LEGION_ISSUE)"
  # Each local file a flag of the cluster.sh args names (the flags of the case below), each under a
  # key of its own, is carried in a ConfigMap mounted read-only; the arg is rewritten to the mounted
  # path. Kubernetes holds the sum of a ConfigMap's values to 1 MiB, so a file over it, and files
  # over it together, are refused. recall's script finds its --check-input files beside it by their
  # names, so those and the script keep theirs, and so does prepare's --seed-manifest, whose name
  # the seed's restore records as the copy's source.
  local mountdir=/etc/loadtest-run-job cmname=$name-files
  local -a rewritten=("${inner[@]}") found_flags=() found_files=() found_paths=()
  local i flag f size total=0 sizes="" key n path items='[]' sample_loadgen="" caller_exit_trap=""
  for ((i = 0; i < ${#inner[@]}; i++)); do
    case ${inner[i]} in
      --check-binary)
        die "run-job: recall's --check-binary is a test binary, over the 1 MiB one ConfigMap holds, so no Job of run-job carries it; run cluster.sh recall --check-binary where the binary is"
        ;;
      --mix | --reuse-copy | --chat-sample | --gateway-sample | --merge-window-sample | --identity-sample | --broker-sample | --embed-sample | --legion-sample | --file-store-sample | --webhook-rates | --background-base | \
        --hot-set-relations | --embed-query-delays | --before-multiply-sql | --neighbour-profile | --neighbour-schema | --instance-file | --command-file | --check-input | \
        --mark-sql | --guard-sql | --seed-manifest)
        flag=${inner[i]#--}
        ((i + 1 < ${#inner[@]})) || die "run-job: ${inner[i]} at the end of the cluster.sh args names no file"
        f=${inner[i + 1]}
        [ -f "$f" ] || die "run-job: ${inner[i]} '$f' is not a file; run-job carries the local file the cluster.sh args name into the Job's ConfigMap"
        size=$(wc -c <"$f") || die "run-job: could not read ${inner[i]} '$f'"
        ((size <= 1048576)) ||
          die "run-job: ${inner[i]} '$f' is $size bytes, over the ConfigMap's 1 MiB (1048576-byte) limit; it cannot be carried in the Job's ConfigMap"
        if [[ $flag == *-sample ]]; then
          if [ -z "$RUNJOB_SAMPLE_SCRATCH" ]; then
            caller_exit_trap=$(trap -p EXIT)
            RUNJOB_SAMPLE_SCRATCH=$(umask 077 && mktemp -d) || die "run-job: making sample staging directory failed"
            trap 'rm -rf -- "$RUNJOB_SAMPLE_SCRATCH"' EXIT
            sample_loadgen=${LOADTEST_CLUSTER_LOADGEN:-}
            [ -z "$IN_CLUSTER" ] || sample_loadgen=${sample_loadgen:-$INCLUSTER_LOADGEN}
            sample_loadgen=${sample_loadgen:-loadgen}
            command -v "$sample_loadgen" >/dev/null ||
              die "run-job: carrying samples needs loadgen sample-filter on PATH or LOADTEST_CLUSTER_LOADGEN; no manifest was printed"
          fi
          "$sample_loadgen" sample-filter -kind "${flag%-sample}" -sample "$f" >"$RUNJOB_SAMPLE_SCRATCH/$flag" 2>"$RUNJOB_SAMPLE_SCRATCH/filter-error.log" ||
            die "run-job: filtering --$flag failed; no raw sample or manifest was printed"
          f=$RUNJOB_SAMPLE_SCRATCH/$flag
          size=$(wc -c <"$f") || die "run-job: reading filtered --$flag failed"
        fi
        key=$flag n=1
        while [[ " ${found_flags[*]} " == *" $key "* ]]; do
          n=$((n + 1)) key=$flag-$n
        done
        path=$key
        [[ $flag != command-file && $flag != check-input && $flag != seed-manifest ]] || path=$key/${f##*/}
        found_flags+=("$key")
        found_files+=("$f")
        found_paths+=("$path")
        sizes+="${sizes:+, }${inner[i]} '${inner[i + 1]}' $size bytes"
        total=$((total + size))
        rewritten[i + 1]=$mountdir/$path
        ((i++))
        ;;
    esac
  done
  ((total <= 1048576)) ||
    die "run-job: the files the cluster.sh args name are $total bytes together ($sizes), over the 1 MiB (1048576 bytes) Kubernetes holds one ConfigMap's data to; they cannot be carried in the Job's ConfigMap"
  local args_json
  args_json=$(printf '%s\n' "${rewritten[@]}" | jq -R . | jq -sc .) || die "run-job: could not render the cluster.sh args"
  local has_files=0
  ((${#found_flags[@]} > 0)) && has_files=1
  for i in "${!found_flags[@]}"; do
    # shellcheck disable=SC2016 # $k and $p are jq's variables
    items=$(jq -c --arg k "${found_flags[i]}" --arg p "${found_paths[i]}" '. + [{key: $k, path: $p}]' <<<"$items") || die "run-job: could not render the ConfigMap's paths"
  done
  local job
  job=$(jq -n \
    --arg name "$name" --arg ns "$NS" --arg image "$image" --argjson deadline "$deadline" \
    --arg issue "$LEGION_ISSUE" --arg clustersh "$RUNJOB_CLUSTER_SH" --arg sa "$RUNJOB_SERVICE_ACCOUNT" \
    --arg cpureq "$RUNJOB_CPU_REQUEST" --arg memreq "$RUNJOB_MEM_REQUEST" \
    --arg cpulim "$RUNJOB_CPU_LIMIT" --arg memlim "$RUNJOB_MEM_LIMIT" \
    --arg runlabel "$RUN_LABEL" --arg mountdir "$mountdir" --arg cmname "$cmname" \
    --argjson args "$args_json" --argjson hasfiles "$has_files" --arg own "$own" --argjson items "$items" '
    {
      apiVersion: "batch/v1", kind: "Job",
      metadata: {name: $name, namespace: $ns, labels: {($runlabel): $name}},
      spec: {
        backoffLimit: 0, activeDeadlineSeconds: $deadline,
        template: {
          metadata: {labels: {($runlabel): $name}, annotations: {"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}},
          spec: {
            serviceAccountName: $sa, automountServiceAccountToken: true, restartPolicy: "Never",
            containers: [{
              name: "cluster", image: $image, command: [$clustersh], args: $args,
              env: ([
                {name: "LOADTEST_CLUSTER_IN_CLUSTER", value: "1"},
                {name: "LEGION_ISSUE", value: $issue},
                {name: "LOADTEST_IMAGE", value: $image},
                {name: "LOADTEST_JOB_DEADLINE_SECONDS", value: ($deadline | tostring)},
                {name: "POD_UID", valueFrom: {fieldRef: {fieldPath: "metadata.uid"}}}
              ] + (if $own == "" then [] else [{name: "LOADTEST_RUN_NAME", value: $name}] end)),
              resources: {requests: {cpu: $cpureq, memory: $memreq}, limits: {cpu: $cpulim, memory: $memlim}}
            }]
          }
        }
      }
    }
    | if $hasfiles == 1 then
        .spec.template.spec.containers[0].volumeMounts = [{name: "run-job-files", mountPath: $mountdir, readOnly: true}]
        | .spec.template.spec.volumes = [{name: "run-job-files", configMap: {name: $cmname, items: $items}}]
      else . end') || die "run-job: could not render the Job"
  local items_json
  if ((has_files)); then
    local cm_data='{"data":{}}' idx cm
    for idx in "${!found_flags[@]}"; do
      case ${found_flags[idx]} in
        neighbour-schema | neighbour-schema-*)
          cm_data=$(base64 -w0 <"${found_files[idx]}" | jq -Rs --arg k "${found_flags[idx]}" \
            --slurpfile cm <(printf '%s\n' "$cm_data") '. as $v | $cm[0] | .binaryData[$k] = $v') ||
            die "run-job: could not read ${found_files[idx]} for the Job's ConfigMap"
          ;;
        *)
          cm_data=$(jq --arg k "${found_flags[idx]}" --rawfile v "${found_files[idx]}" '.data[$k] = $v' <<<"$cm_data") ||
            die "run-job: could not read ${found_files[idx]} for the Job's ConfigMap"
          ;;
      esac
    done
    # The data goes to jq on standard input: an argument holds at most 128 KiB on Linux
    # (MAX_ARG_STRLEN), and a file the ConfigMap carries may hold up to 1 MiB.
    cm=$(jq --arg name "$cmname" --arg ns "$NS" --arg runlabel "$RUN_LABEL" --arg run "$name" \
      '{apiVersion: "v1", kind: "ConfigMap", metadata: {name: $name, namespace: $ns, labels: {($runlabel): $run}}} + .' <<<"$cm_data") ||
      die "run-job: could not render the Job's ConfigMap"
    items_json=$(jq -c --argjson job "$job" '[., $job]' <<<"$cm")
  else
    items_json=$(jq -nc --argjson job "$job" '[$job]')
  fi
  if [ -n "$RUNJOB_SAMPLE_SCRATCH" ]; then
    rm -rf -- "$RUNJOB_SAMPLE_SCRATCH"
    RUNJOB_SAMPLE_SCRATCH=""
    eval "${caller_exit_trap:-trap - EXIT}"
  fi
  if [ -z "${OPT[create]:-}" ]; then
    jq '{apiVersion: "v1", kind: "List", items: .}' <<<"$items_json"
    return 0
  fi
  local what="the Job $name"
  ((has_files == 0)) || what+=" and its ConfigMap $cmname"
  jq '{apiVersion: "v1", kind: "List", items: .}' <<<"$items_json" | kube create -f - >/dev/null ||
    die "run-job: kubectl create of $what in $NS failed (above); an object of that name already there is not replaced"
  printf '%s\n' "$name"
}

# start --reuse-copy <copy.json>: bring a finished copy's Dispatch up again without copying. It
# guards the target (the copy's own guard), checks that the copy.json's copy-id is a complete copy in
# the run's database's public.loadtest_copy_progress (loadgen copy -check-complete, which refuses a
# foreign or unfinished copy-id), stages that record at /work/copy/copy.json for replay, and only
# then scales Dispatch up (one replica), then runs loadgen seed-finish as copy does. A refused
# check or failed transfer scales nothing.
cmd_start() {
  parse "namespace run reuse-copy" "" "$@"
  positional 0 "no positional arguments"
  local file=${OPT[reuse-copy]:-}
  [ -n "$file" ] || die "start: --reuse-copy <copy.json> is required: the finished copy's copy.json"
  [ -f "$file" ] || die "start: --reuse-copy '$file' is not a file"
  use_run
  require_own_issuer
  reuse_copy_run "$file"
}

# reuse_copy_run FILE: start --reuse-copy's core. Guard, completeness check, stage, scale, then
# seed-finish.
reuse_copy_run() {
  local file=$1 file_copy_id
  file_copy_id=$(jq -r '.copy_id // empty' "$file") || die "start --reuse-copy: $file is not JSON"
  [ -n "$file_copy_id" ] || die "start --reuse-copy: $file holds no copy_id; it is no copy.json of a finished copy"
  ensure_daemons
  put_loadgen
  # Guard the target before anything opens the DSN or scales Dispatch; a refused guard scales
  # nothing.
  copy_guard "start --reuse-copy" ", so no Dispatch was scaled up; its message is above"
  reuse_check_complete "$file_copy_id"
  runner_exec mkdir -p "$COPY_DIR" || die "start --reuse-copy: mkdir $COPY_DIR in the runner failed"
  runner_put "$file" "$COPY_DIR/copy.json"
  note "start --reuse-copy: copy $file_copy_id is complete on the run's database; starting the copy's Dispatch"
  github_fake_start
  dispatch_start
  ci_revisions_seed_run
  # The completeness check reads the multiply's progress alone, so a copy whose first run stopped
  # before seed-finish still owes what seed-finish waits for: the search items fill that the copy
  # reset among them, until which Dispatch answers every search 503 SEARCH_ITEMS_NOT_FILLED. Run
  # it here, where copy_run runs it, before replay-mix may start.
  note "start --reuse-copy: finishing the seed on copy $file_copy_id (loadgen seed-finish)"
  copy_detached reuse-seed-finish 2400 "loadgen seed-finish" "$(seed_finish_script reuse-seed-finish)"
  note "start --reuse-copy: the copy's Dispatch is up on copy $file_copy_id; cluster.sh replay-mix (or tenfold) can run now"
}

# reuse_check_complete COPY_ID: loadgen copy -check-complete in the runner, on the DSN the runner
# composes, so it reads the run's database's public.loadtest_copy_progress and exits 0 only when
# COPY_ID's rows are complete. A non-zero exit (a foreign or unfinished copy-id) ends start before
# any scale.
reuse_check_complete() {
  local copy_id=$1 script
  copy_load_state
  script=$(copy_script "" dispatch -check-complete "-copy-id $copy_id")
  runner_check "start --reuse-copy: checking copy $copy_id is complete on the run's database (loadgen copy -check-complete)" \
    "start --reuse-copy: copy $copy_id is not a complete copy on the run's database" \
    ": a foreign or unfinished copy is refused and no Dispatch is scaled up; its message is above" \
    "$script"
}

# tenfold: the ten-times run as one Job -- up, then the restore of the dump (on the copy's Postgres
# pod, the default, or into a database outside the pod that holds none yet) or, with --seed, the
# harness's seed (tenfold_seed), then copy (or start --reuse-copy, on a database outside the pod),
# replay-mix and down, leaving the judge's input and the final metrics lines in the Job's log; it
# runs no judge (loadgen judge -floors tenfold, in the issue pod, reads that log). Any exit after up
# runs down. up's, restore's, copy's and replay-mix's flags all reach it; on a database outside the
# pod --recovery-point or --reuse-copy takes the place of the dump's flags, --reuse-copy takes the
# place of copy's, --seed of the dump's and copy's, and --name names the replay-mix step (default
# tenfold). On the pod, a dump's claim defaults to the copy of production's size at
# TENFOLD_CLAIM_MULTIPLE with 30% free, and the baselines to the read of production's counts.
cmd_tenfold() {
  dispatch_env_split "$@"
  graph_bound_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  parse "$UP_VALUE_FLAGS dump-bucket dump-prefix restore-service-account jobs multiple baseline-documents baseline-comments baseline-asks private-projects recovery-point build-start reuse-copy seed-multiple seed-image name $REPLAY_MIX_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS seed" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  local reuse=${OPT[reuse-copy]:-} name=${OPT[name]:-tenfold} database=${OPT[database]:-incluster}
  local private=${OPT[private-projects]:-} recovery=${OPT[recovery-point]:-} build=${OPT[build-start]:-} snapshot build_start=""
  local bucket=${OPT[dump-bucket]:-}
  local seed=${OPT[seed]:-}
  local seed_multiple=${OPT[seed-multiple]:-} seed_image=${OPT[seed-image]:-}
  local mix=${OPT[mix]:-} rate=${OPT[rate-multiple]:-} sess=${OPT[session-multiple]:-}
  local hour=${OPT[mix-hour]:-} duration=${OPT[duration]:-} probe=${OPT[probe]:-}
  local write_from="" write_to="" seed_at seed_seconds copy_multiple load=false
  valid step "$name" || die "tenfold: --name '$name' may hold only letters, digits, '.', '_' and '-'"
  # replay-mix's flags, validated as cmd_replay_mix validates them.
  replay_mix_check_opts tenfold
  [ -n "${OPT[legion-sample]:-}" ] ||
    die "tenfold: --legion-sample FILE is required: its replay of production's day runs the Legion daemons' stand-in on that day's whole read lines"
  [ -z "${OPT[merges-per-day]:-}" ] || [ -n "${OPT[github-fake]:-}" ] ||
    die "tenfold: --merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake"
  if [ -n "$seed" ]; then
    # The seed source copies nothing of production: the copy's data is the harness's seed, made in
    # the copy's Postgres pod, copied at --seed-multiple from the seed's own snapshot time.
    [ "$database" = incluster ] ||
      die "tenfold: --seed writes the seed into the copy's Postgres pod (--database incluster, the default), not into --database $database"
    [ -z "$bucket${OPT[dump-prefix]:-}${OPT[restore-service-account]:-}${OPT[jobs]:-}" ] ||
      die "tenfold: --seed and --dump-bucket, --dump-prefix, --restore-service-account and --jobs are two sources of the copy's data; give one"
    [ -z "$reuse" ] || die "tenfold: --seed makes a new copy, and --reuse-copy reuses a finished one; give one"
    [ -z "${OPT[multiple]:-}${OPT[baseline-documents]:-}${OPT[baseline-comments]:-}${OPT[baseline-asks]:-}$private$recovery$build" ] ||
      die "tenfold: --seed copies the seed at --seed-multiple (default 1), with no private project, from the seed's own snapshot time; it takes no --multiple, --baseline-*, --private-projects, --recovery-point or --build-start"
    seed_multiple=${seed_multiple:-1}
    [[ $seed_multiple =~ ^[1-9][0-9]*$ ]] || die "tenfold: --seed-multiple '$seed_multiple' is not a whole number >= 1"
    [[ ! ${OPT[background-multiple]:-} =~ ^[0-9]+$ ]] || ((OPT[background-multiple] <= seed_multiple)) ||
      die "tenfold: --background-multiple ${OPT[background-multiple]} writes each phase item to that many replicas, and --seed copies the seed at --seed-multiple $seed_multiple; give a --seed-multiple of at least ${OPT[background-multiple]}"
    [ -z "$seed_image" ] || valid image "$seed_image" ||
      die "tenfold: --seed-image '$seed_image' is not registry/repository@sha256:<digest>"
    OPT[multiple]=$seed_multiple
    private=none
    OPT[private-projects]=$private
  else
    [ -z "$seed_multiple$seed_image" ] || die "tenfold: --seed-multiple and --seed-image belong to --seed"
    [ -z "${OPT[db-empty]:-}" ] ||
      die "tenfold: --db-empty is tenfold's own: it sets it for a restore of the dump's flags into a database outside the pod"
    case $database in
      incluster)
        # The copy's Postgres pod holds nothing until the restore, so the run restores the dump and
        # copies it; no finished copy can be reused and no --recovery-point or --build-start applies.
        [ -z "$reuse" ] || die "tenfold: --reuse-copy reuses a finished copy on a database outside the pod; the copy's Postgres pod is new in every run"
        [ -z "$recovery" ] || die "tenfold: --recovery-point is for a source no restore loaded; on the copy's Postgres pod the copy reads the restored dump's snapshot"
        [ -z "$build" ] || die "tenfold: --build-start is for a source no restore loaded; on the copy's Postgres pod the restore's start is the start of the copy's build"
        dump_check_opts tenfold
        if [ -z "${OPT[pg-volume]:-}" ]; then
          OPT[source-size-gib]=${OPT[source-size-gib]:-$SOURCE_SIZE_GIB_DEFAULT}
          OPT[claim-multiple]=${OPT[claim-multiple]:-$TENFOLD_CLAIM_MULTIPLE}
        fi
        ;;
      cloudsql)
        # A database outside the pod is a new instance the run restores the dump into, or one that
        # holds a source already: a copy to reuse, or a database whose snapshot --recovery-point gives.
        if [ -n "$bucket${OPT[dump-prefix]:-}${OPT[restore-service-account]:-}${OPT[jobs]:-}" ]; then
          [ -z "$reuse" ] || die "tenfold: --reuse-copy reuses a finished copy, and the dump's flags restore a new one; give one"
          [ -z "$recovery" ] || die "tenfold: --recovery-point is for a source no restore loaded; the copy reads the restored dump's snapshot"
          [ -z "$build" ] || die "tenfold: --build-start is for a source no restore loaded; the restore's start is the start of the copy's build"
          dump_check_opts tenfold
          bucket=$DUMP_BUCKET
          OPT[db-empty]=1
        fi
        ;;
      *) die "tenfold: --database '$database' is not incluster (the copy's Postgres pod, the default) or cloudsql (a database outside the pod)" ;;
    esac
  fi
  # The copy's flags, validated as cmd_copy validates them, unless --reuse-copy takes their place.
  if [ -n "$reuse" ]; then
    [ -f "$reuse" ] || die "tenfold: --reuse-copy '$reuse' is not a file"
    [ -z "${OPT[multiple]:-}${OPT[baseline-documents]:-}${OPT[baseline-comments]:-}${OPT[baseline-asks]:-}$private$recovery$build" ] ||
      die "tenfold: --reuse-copy takes the place of --multiple, the --baseline-* counts, --private-projects, --recovery-point and --build-start; give one or the other"
  else
    copy_check_opts tenfold true
    if [ "$database" = cloudsql ] && [ -z "$bucket" ]; then
      [ -n "$recovery" ] || die "tenfold: --recovery-point <RFC3339 UTC> is required: a database outside the pod that no dump is restored into holds a source whose snapshot time the run gives"
      valid rfc3339 "$recovery" || die "tenfold: --recovery-point '$recovery' is not an RFC3339 UTC timestamp (for example 2026-12-01T04:00:00Z)"
      [ -n "$build" ] || die "tenfold: --build-start <RFC3339 UTC> is required: a database outside the pod was restored from no dump, so the run gives its creation, the start of the copy's build"
      valid rfc3339 "$build" || die "tenfold: --build-start '$build' is not an RFC3339 UTC timestamp (for example 2026-12-01T05:00:00Z)"
    fi
    write_from=$(jq -er '.source.from' "$mix") || die "tenfold: --mix '$mix' holds no source.from"
    write_to=$(jq -er '.source.to' "$mix") || die "tenfold: --mix '$mix' holds no source.to"
    valid rfc3339 "$write_from" || die "tenfold: --mix '$mix' source.from is not an RFC3339 timestamp"
    valid rfc3339 "$write_to" || die "tenfold: --mix '$mix' source.to is not an RFC3339 timestamp"
  fi
  # The pre-window phase writes each of its items to M replicas of the copy: M is held here to the
  # copy's multiple the run gives (--multiple; --seed-multiple above) or reads from a reused copy,
  # and to the one the copy chooses once it has chosen it, before the replay (replay_mix_run).
  if [ -n "$reuse" ]; then
    if [ -n "${OPT[background-multiple]:-}" ]; then
      copy_multiple=$(jq -er '.multiple | numbers' "$reuse") ||
        die "tenfold: --reuse-copy '$reuse' records no multiple, which --background-multiple is held to"
      background_multiple_fits tenfold "$copy_multiple" "--reuse-copy '$reuse'"
    fi
  elif [ -z "$seed" ] && [ "$COPY_MULTIPLE" != 0 ]; then
    background_multiple_fits tenfold "$COPY_MULTIPLE" "--multiple"
  fi
  # A replay of production's data, and every run of the pre-window phase, stands for production's
  # load; a seed's run without the phase is a reduced one.
  [ -n "$seed" ] && [ -z "${OPT[background-multiple]:-}" ] || load=true
  webhook_rates_needed tenfold "${OPT[github-fake]:-}" "$load" "the run"
  # replay-mix's arms (the fleet/rollout/rollback images among them) pass through tenfold, validated
  # and recorded before anything is applied, as cmd_replay_mix validates them.
  replay_mix_validate_arms
  OPT[database]=$database
  # The hub's claims hold this run's writes: its window and pre-window phase, sized before up makes
  # them, so up refuses, naming the run's inputs, claims the namespace's quota cannot hold.
  hub_claim_inputs
  hub_claim_size
  HUB_CLAIM_GI=$HUB_NEED_GI HUB_CLAIM_WHY="; $HUB_NEED_WORDS"
  note "tenfold: each hub claim is ${HUB_CLAIM_GI}Gi: $HUB_NEED_WORDS"
  RUN_TAKEN=""
  trap tenfold_exit EXIT
  exit_on_signal
  up_run
  if [ -n "$reuse" ]; then
    reuse_copy_run "$reuse"
  else
    if [ -n "$seed" ]; then
      tenfold_seed "$seed_image"
      snapshot=$(jq -er .created_at "$RUN_DIR/seed.meta.json") || die "tenfold: seed.meta.json holds no created_at, the seed's snapshot time the copy records"
      # The seed writes its own events, none of them on the mix's named day, so the replay's write
      # targets (each project's share of each event type) are the seed's events. created_at is the
      # seed's start, so the window runs to its end, seed_seconds later.
      seed_at=$(date -u -d "$snapshot" +%s) || die "tenfold: seed.meta.json's created_at '$snapshot' is not a time date reads"
      seed_seconds=$(jq -er '.seed_seconds | numbers | floor' "$RUN_DIR/seed.meta.json") ||
        die "tenfold: seed.meta.json holds no seed_seconds, the seed's length that ends its write targets' window"
      write_from=1970-01-01T00:00:00Z write_to=$(hold_at $((seed_at + seed_seconds + 1)))
      note "tenfold: the copy's write targets are the seed's own events before $write_to, the seed's end, since the seed wrote none on the mix's day ($(jq -r .source.from "$mix"))"
    else
      [ -z "$bucket" ] || restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS"
      snapshot=$(copy_snapshot tenfold)
      build_start=$(copy_build_start tenfold)
    fi
    copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "$private" false "$snapshot" "$build_start" "$write_from" "$write_to"
  fi
  replay_mix_run "$name" "$mix" "$rate" "$sess" "$hour" "$duration" "$probe"
  down_run
  RUN_TAKEN=""
}

# tenfold_seed SEED_IMAGE: tenfold --seed's source: the harness's seed (seed_run) made by the build
# up started, then database dispatch made again from it (reset_copy) with the head's build serving
# it. With a SEED_IMAGE, which up started in place of the head's build, the head's build is first
# applied in its place (redeploy_apply), so its migrate step runs on the database the older build's
# migrations made, before any server of the head's build starts.
tenfold_seed() {
  local commit image
  seed_run
  if [ -n "$1" ]; then
    commit=$(state .dispatch_commit)
    image=$(image_for_commit "$commit")
    note "tenfold: the seed was made by $1; redeploying the head's build $image (commit $commit) onto it"
    redeploy_apply "$commit" "$image"
  fi
  reset_copy "$RUN_DIR/logs/seed-reset.json"
}

# tenfold_exit: tenfold's trap: up's checker scratch removed; any exit after up took the lock runs
# down, so a failed tenfold leaves nothing of the run up.
tenfold_exit() {
  local rc=$?
  trap - EXIT
  replay_deleted_watch_cancel
  checker_tmp_remove
  if [ -n "${RUN_TAKEN:-}" ]; then
    note "tenfold: exiting with status $rc; tearing run $RUN down"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "tenfold: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  fi
  exit "$rc"
}

# instance: one verb of the scratch-instance tool (scratch_sql_run), for a person or a Job to call.
# cluster.sh's own flags come before VERB, and every argument from VERB on is the tool's. It runs in
# no run: the instance line goes into CLUSTER_ROOT/instances and onto standard error.
cmd_instance() {
  local outer=()
  while [ $# -gt 0 ] && [[ $1 == --* ]]; do
    case $1 in
      --namespace | --instance-prefix | --tool-configmap | --tool-key | --scratch-sql-image)
        [ $# -ge 2 ] || die "instance: $1 needs a value"
        outer+=("$1" "$2")
        shift 2
        ;;
      *) die "instance takes no $1 before VERB (see cluster.sh --help)" ;;
    esac
  done
  parse "namespace instance-prefix tool-configmap tool-key scratch-sql-image" "" ${outer[@]+"${outer[@]}"}
  scratch_tool_opts instance
  [ $# -ge 1 ] || die "instance: VERB is required, one of$SCRATCH_SQL_VERBS"
  RUN=""
  scratch_sql_run "$@"
}

# catalog: Cloud SQL's SKU list from the Cloud Billing Catalog API into --out, read by a Job of its
# own (manifests/catalog.yaml) as the restore identity (--restore-service-account, as restore's),
# since the Catalog answers no federated workload identity token such as the issue pod's: loadgen
# catalog-fetch of --image writes the list, loadgen job-files frames it into the pod's log under the
# Job's name, and this shell, once the Job has ended, reads that log, reassembles the file, checks
# its bytes and sha256 against the frame's header and writes --out, then deletes the Job either way.
# It runs in no run; the Job's log is kept in CLUSTER_ROOT/catalog.
cmd_catalog() {
  parse "namespace image out restore-service-account" "" "$@"
  positional 0 "no positional arguments"
  local image=${OPT[image]:-} out=${OPT[out]:-} sa=${OPT[restore-service-account]:-$RESTORE_SERVICE_ACCOUNT_DEFAULT} dir=$CLUSTER_ROOT/catalog
  local job manifest log cond="" deadline frame tmp bytes sum chunks
  [ -n "$image" ] || die "catalog: --image <ref@sha256> is required: the loadtest image, whose loadgen reads the Catalog in the Job"
  valid image "$image" || die "catalog: --image '$image' is not registry/repository@sha256:<digest>"
  [ -n "$out" ] || die "catalog: --out FILE is required: where Cloud SQL's SKU list is written"
  [ -d "$(dirname -- "$out")" ] || die "catalog: --out '$out' is in no directory that exists"
  valid pod "$sa" || die "catalog: --restore-service-account '$sa' is not a ServiceAccount name"
  (umask 077 && mkdir -p -- "$dir") || die "catalog: cannot create $dir"
  job=${P}catalog-$(random_hex 4)
  log=$dir/$job.log
  manifest=$(render_manifest "$MANIFESTS/catalog.yaml" "NAMESPACE=$NS" "CATALOG_JOB=$job" "CATALOG_IMAGE=$image" "CATALOG_DEADLINE=$CATALOG_SECONDS" \
    "RESTORE_SERVICE_ACCOUNT=$sa" "OMP_SESSION=") ||
    die "catalog: rendering manifests/catalog.yaml failed (above), so the Catalog was not read"
  note "catalog: reading Cloud SQL's SKU list from the Cloud Billing Catalog API in the Job $job (loadgen catalog-fetch, as $sa); log $log"
  kube create -f - <<<"$manifest" >/dev/null || die "catalog: kubectl create of the Job $job failed, so the Catalog was not read"
  deadline=$(($(now) + CATALOG_SECONDS + 60))
  while :; do
    cond=$(kube_read get job "$job" -o json 2>/dev/null |
      jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty' 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    (($(now) < deadline)) || break
    sleep "$CATALOG_POLL_SECONDS"
  done
  kube_read logs "job/$job" -c catalog >"$log" 2>&1 || note "catalog: reading the log of the Job $job failed; $log holds what kubectl said"
  kube delete job "$job" --ignore-not-found --wait=false >/dev/null 2>&1 || note "catalog: deleting the Job $job failed; kubectl -n $NS delete job $job removes it"
  [ "$cond" = Complete ] ||
    die "catalog: the Job $job $([ -n "$cond" ] && echo "ended $cond" || echo "did not end within $CATALOG_SECONDS s"), so no SKU list was written; the last lines of $log: $(grep -v '^loadtest-file ' "$log" | tail -n 5 | tr '\n' ' ')"
  frame=$(awk -v r="$job" '$1 == "loadtest-file" && $2 == r && $3 == "catalog.json" && $4 == "begin" { print $5, $6, $7; exit }' "$log")
  read -r bytes sum chunks <<<"$frame"
  [[ ${bytes:-} =~ ^[0-9]+$ && ${sum:-} =~ ^[0-9a-f]{64}$ && ${chunks:-} =~ ^[0-9]+$ ]] &&
    [ "$(awk -v r="$job" '$1 == "loadtest-file" && $2 == r && $3 == "catalog.json" && $4 == "end"' "$log" | wc -l)" = 1 ] ||
    die "catalog: the Job $job's log frames no whole catalog.json (loadtest-file $job catalog.json begin ... end); $log holds it"
  tmp=$(mktemp "$out.XXXXXX") || die "catalog: cannot write beside $out"
  if ! awk -v r="$job" -v n="$chunks" '$1 == "loadtest-file" && $2 == r && $3 == "catalog.json" && $4 ~ /^[0-9]+\/[0-9]+$/ {
      if ($4 != (++i "/" n)) exit 1; print $5 } END { if (i != n) exit 1 }' "$log" | base64 -d >"$tmp" ||
    [ "$(wc -c <"$tmp")" != "$bytes" ] || [ "$(sha256sum "$tmp" | cut -d' ' -f1)" != "$sum" ]; then
    rm -f -- "$tmp"
    die "catalog: the catalog.json the Job $job framed does not reassemble to its header's $bytes bytes and sha256 $sum (a chunk missing, out of order or changed), so --out was not written; $log holds it"
  fi
  mv -- "$tmp" "$out" || die "catalog: writing $out failed"
  note "catalog: wrote Cloud SQL's SKU list into $out ($bytes bytes, sha256 $sum)"
}

# RECALL_READY_SH: the readiness wait a counted check's pod runs before the check (the ConfigMap's
# recall.ready, after a first line max=<--ready-max in seconds>): every 30 s, the fill done
# (search_items_fill) and each pass index a valid, ready and live btree index on its table whose key
# columns are those, in that order. Each index is read by its columns (pg_get_indexdef of each key
# column, as Postgres prints it), never by its name, since the head's build names them. psql takes
# the login from its env (PGHOST to PGSSLMODE), never from a command line. It prints
# WAIT|ready|<UTC time>|<seconds waited> and exits 0, or once max has passed, the first thing missing
# as WAIT|not_ready|<search_items_fill, pass_index:<table>(<columns>) or readiness_query, a read that
# failed>|<seconds waited> and exits 124, so no check runs. Seconds waited are the clock's, or the
# naps' sum where that is more.
# shellcheck disable=SC2016 # expanded by the pod's sh
read -r -d '' RECALL_READY_SH <<'SH' || true
slept=0 start=$(date +%s)
sql=$(
  cat <<'SQL'
select 'fill', coalesce(bool_and(done), false)::text, null, null, null from public.search_items_fill
union all
select 'key', r.relname::text, x.relname::text, k.n, pg_get_indexdef(i.indexrelid, k.n, true)
from pg_index i
join pg_class r on r.oid = i.indrelid
join pg_namespace s on s.oid = r.relnamespace
join pg_class x on x.oid = i.indexrelid
join pg_am a on a.oid = x.relam
cross join lateral generate_series(1, i.indnkeyatts) k(n)
where s.nspname = 'public' and r.relname in ('search_items', 'issues') and a.amname = 'btree'
  and i.indisvalid and i.indisready and i.indislive
order by 1, 3, 4
SQL
)
prog=$(
  cat <<'AWK'
BEGIN {
  FS = "|"
  t[1] = "search_items"; c[1] = "project_key,kind,(author->>'id')"; k[1] = "project_key\034kind\034(author ->> 'id'::text)"
  t[2] = "search_items"; c[2] = "project_key,kind,written_at"; k[2] = "project_key\034kind\034written_at"
  t[3] = "search_items"; c[3] = "project_key,kind,issue_key"; k[3] = "project_key\034kind\034issue_key"
  t[4] = "issues"; c[4] = "project_key,status"; k[4] = "project_key\034status"
}
$1 == "fill" { fill = $2 }
$1 == "key" {
  d = $5
  for (f = 6; f <= NF; f++) d = d "|" $f
  i = $2 SUBSEP $3
  if (i in cols) cols[i] = cols[i] "\034" d
  else cols[i] = d
  table[i] = $2
}
END {
  if (fill != "true") { print "search_items_fill"; exit }
  for (j = 1; j <= 4; j++) {
    found = 0
    for (i in cols) if (table[i] == t[j] && cols[i] == k[j]) found = 1
    if (!found) { print "pass_index:" t[j] "(" c[j] ")"; exit }
  }
}
AWK
)
while :; do
  if out=$(psql -X -At -v ON_ERROR_STOP=1 -c "$sql" 2>&1); then
    missing=$(printf '%s\n' "$out" | awk "$prog")
  else
    missing=readiness_query
  fi
  waited=$(($(date +%s) - start))
  [ "$waited" -ge "$slept" ] || waited=$slept
  if [ -z "$missing" ]; then
    echo "WAIT|ready|$(date -u +%Y-%m-%dT%H:%M:%SZ)|$waited"
    exit 0
  fi
  if [ "$waited" -ge "$max" ]; then
    [ "$missing" != readiness_query ] || printf '%s\n' "$out"
    echo "WAIT|not_ready|$missing|$waited"
    exit 124
  fi
  sleep 30
  slept=$((slept + 30))
done
SH

# recall: the recall check on the scratch instance --instance, in a Job of its own
# (manifests/recall.yaml) whose one pod has that instance's DSN in the env under --check-dsn-env and
# nothing else of the copy. The check is a test binary (--check-binary), which the pod waits for
# until recall has copied it in and marked it ready, or a script run with bash (--command-file)
# beside the files it reads (--check-input); the script and its files, the check's args
# (--check-arg) and its other env (--check-env) go in a ConfigMap of the Job's name. A counted check
# (no --dry-run) first waits in the pod, up to --ready-max, for the copy to be ready for it
# (RECALL_READY_SH), so its Job's deadline is --deadline and --ready-max; a dry run's is --deadline.
# The pod composes the DSN from the address and the login Secret of --instance-file, the tool's
# instance line of --instance, as scratch_up reads them for the shape's replay. Once the Job has
# ended, its pod's log is recall.log, and its container's end and the check's lines (recall_outcome)
# give recall.json; loadgen job-files frames both into this Job's log under --name, and the Job and
# the ConfigMap are deleted either way. A Job that did not end, that ran past its deadline, or whose
# container holds no exit status records no check. It runs in no run and deletes no instance; both
# files stay in CLUSTER_ROOT/recall/<Job>.
cmd_recall() {
  local -a argv=("$@") rest=() check_args=() check_envs=() inputs=()
  local i
  # --check-arg, --check-env and --check-input may come again; parse takes each other flag once.
  for ((i = 0; i < ${#argv[@]}; i++)); do
    case ${argv[i]} in
      --check-arg | --check-env | --check-input)
        ((i + 1 < ${#argv[@]})) || die "recall: ${argv[i]} needs a value"
        case ${argv[i]} in
          --check-arg) check_args+=("${argv[i + 1]}") ;;
          --check-env) check_envs+=("${argv[i + 1]}") ;;
          *) inputs+=("${argv[i + 1]}") ;;
        esac
        i=$((i + 1))
        ;;
      *) rest+=("${argv[i]}") ;;
    esac
  done
  parse "namespace instance instance-file check-binary command-file check-commit check-dsn-env name image deadline ready-max" "dry-run" ${rest[@]+"${rest[@]}"}
  positional 0 "no positional arguments"
  local inst=${OPT[instance]:-} file=${OPT[instance-file]:-} binary=${OPT[check-binary]:-} command=${OPT[command-file]:-}
  local commit=${OPT[check-commit]:-} dsn_env=${OPT[check-dsn-env]:-DATABASE_URL} run=${OPT[name]:-$RUN_NAME}
  local image=${OPT[image]:-${LOADTEST_IMAGE:-}} deadline=${OPT[deadline]:-} loadgen=${LOADTEST_CLUSTER_LOADGEN:-}
  local dry=${OPT[dry-run]:-} ready_max="" ready_s=0 ready_text=""
  local address secret seconds job cm dir manifest cond="" end code started ended wait_end logs=ok
  local kind exec copy_wait=0 sha pod="" f name kv data inputs_json='[]' args_text="" env_text="" total=0
  local names=" recall.args recall.env recall.ready " env_names=" "
  [ -n "$inst" ] || die "recall: --instance NAME is required: the scratch instance the check runs on"
  valid gcpname "$inst" || die "recall: --instance '$inst' is not a Cloud SQL instance name"
  [ -n "$file" ] ||
    die "recall: --instance-file FILE is required: the tool's instance line of --instance (the instance.json of the run that kept it), whose address and login Secret the check's DSN is composed from"
  [ -f "$file" ] || die "recall: --instance-file '$file' is not a file"
  jq -e --arg n "$inst" '.name == $n' "$file" >/dev/null 2>&1 ||
    die "recall: --instance-file '$file' is not the tool's instance line of $inst (it names '$(jq -r '.name // ""' "$file" 2>/dev/null)'), so the check would run on another instance's DSN"
  address=$(jq -er '.address | strings' "$file") && secret=$(jq -er '.secret | strings' "$file") ||
    die "recall: --instance-file '$file' names no address or login Secret of $inst"
  valid ip "$address" || die "recall: --instance-file names $inst's address '$address', which is no IP address"
  valid pod "$secret" || die "recall: --instance-file names $inst's login Secret '$secret', which is no Secret name"
  if [ -n "$binary" ]; then
    [ -z "$command" ] || die "recall: --check-binary and --command-file are two checks; give one, the test binary or the script run with bash"
    [ -f "$binary" ] || die "recall: --check-binary '$binary' is not a file"
    ((${#inputs[@]} == 0)) || die "recall: --check-input goes with --command-file, beside the script that reads it; a --check-binary reads no file beside it"
    kind=binary exec=/work/check/recall.test copy_wait=$RECALL_COPY_WAIT_SECONDS
    sha=$(sha256sum <"$binary" | cut -d' ' -f1)
  else
    [ -n "$command" ] || die "recall: --check-binary FILE or --command-file FILE is required: the recall check, a test binary or a script the Job runs with bash"
    [ -f "$command" ] || die "recall: --command-file '$command' is not a file"
    kind=psql exec="bash /etc/recall/${command##*/}"
    sha=$(sha256sum <"$command" | cut -d' ' -f1)
  fi
  # The script finds each file beside it by its name, so each keeps its name as its ConfigMap key.
  for f in ${command:+"$command"} ${inputs[@]+"${inputs[@]}"}; do
    [ -f "$f" ] || die "recall: --check-input '$f' is not a file"
    name=${f##*/}
    valid secret_key "$name" || die "recall: the file '$f' is named '$name', which no ConfigMap key can be (letters, digits, '-', '_' and '.' alone)"
    [[ $names != *" $name "* ]] || die "recall: two files of --command-file and --check-input, or one and the ConfigMap's recall.args, recall.env or recall.ready, are named $name; the script finds each beside it by its name"
    names+="$name "
    total=$((total + $(wc -c <"$f")))
  done
  [ -n "$commit" ] ||
    die "recall: --check-commit SHA is required: the commit the check's binary was built at, or its script came from, which recall.json names"
  valid commit "$commit" || die "recall: --check-commit '$commit' is not a commit (40 hex characters)"
  valid env_name "$dsn_env" || die "recall: --check-dsn-env '$dsn_env' is not an environment variable's name"
  for kv in ${check_envs[@]+"${check_envs[@]}"}; do
    name=${kv%%=*}
    [[ $kv == *=* ]] && valid env_name "$name" || die "recall: --check-env '$kv' is not NAME=VALUE, NAME an environment variable's name"
    [ "$name" != "$dsn_env" ] || die "recall: --check-env $name is the DSN's name (--check-dsn-env), which holds the instance's DSN alone"
    [[ $env_names != *" $name "* ]] || die "recall: --check-env gives $name twice"
    [[ $kv != *$'\n'* ]] || die "recall: --check-env $name's value holds a line break; the pod reads the check's env a line each"
    env_names+="$name " env_text+=$kv$'\n'
  done
  for kv in ${check_args[@]+"${check_args[@]}"}; do
    [[ $kv != *$'\n'* ]] || die "recall: --check-arg '$kv' holds a line break; the pod reads the check's args a line each"
    args_text+=$kv$'\n'
  done
  if [ -n "$dry" ]; then
    [ -z "${OPT[ready-max]:-}" ] ||
      die "recall: --ready-max bounds a counted check's wait for its copy to be ready, which a --dry-run skips: its setup stop is the reading"
  else
    ready_max=${OPT[ready-max]:-$RECALL_READY_MAX_DEFAULT}
    valid duration "$ready_max" ||
      die "recall: --ready-max '$ready_max' is not a whole number of s, m or h: how long the pod waits for the copy to be ready before the check"
    ready_s=$(duration_seconds "$ready_max")
    ready_text="max=$ready_s"$'\n'"$RECALL_READY_SH"$'\n'
  fi
  total=$((total + ${#args_text} + ${#env_text} + ${#ready_text}))
  ((total <= 1048576)) ||
    die "recall: the check's files, args and env are $total bytes, over the 1 MiB (1048576 bytes) Kubernetes holds a ConfigMap's data to, so no ConfigMap carries them"
  [ -n "$run" ] ||
    die "recall: --name RUN is required outside a Job of run-job --own-names (LOADTEST_RUN_NAME): the run id the framed lines of recall.json and recall.log carry, the name of the Job recall runs in"
  valid pod "$run" || die "recall: --name '$run' is not a Job's name"
  [ -n "$image" ] || die "recall: --image REF@sha256:DIGEST is required outside a Job of run-job (LOADTEST_IMAGE): the image that runs the check"
  valid image "$image" || die "recall: --image '$image' is not registry/repository@sha256:<digest>"
  [ -n "$deadline" ] || die "recall: --deadline D is required: the bound on the check's Job, the check's given time and a margin (a whole number of s, m or h)"
  valid duration "$deadline" || die "recall: --deadline '$deadline' is not a whole number of s, m or h: the bound on the check's Job"
  seconds=$(($(duration_seconds "$deadline") + ready_s))
  [ -z "$IN_CLUSTER" ] || loadgen=${loadgen:-$INCLUSTER_LOADGEN}
  [ -n "$loadgen" ] || die "recall: loadgen job-files frames recall.json and recall.log: outside in-cluster mode, give a prebuilt loadgen as LOADTEST_CLUSTER_LOADGEN"
  [ -x "$loadgen" ] || die "recall: the loadgen '$loadgen' (LOADTEST_CLUSTER_LOADGEN, or in-cluster the image's) is no executable file"
  # shellcheck disable=SC2016 # $a, $e and $r are jq's variables
  data=$(jq -n --arg a "$args_text" --arg e "$env_text" --arg r "$ready_text" '{"recall.args": $a, "recall.env": $e}
    + (if $r == "" then {} else {"recall.ready": $r} end)') || die "recall: rendering the check's args, env and readiness wait failed"
  for f in ${command:+"$command"} ${inputs[@]+"${inputs[@]}"}; do
    # shellcheck disable=SC2016 # $k and $v are jq's variables
    data=$(jq --arg k "${f##*/}" --rawfile v "$f" '. + {($k): $v}' <<<"$data") || die "recall: reading $f for the check's ConfigMap failed"
    # shellcheck disable=SC2016 # $k and $s are jq's variables
    [ "$f" = "$command" ] || inputs_json=$(jq -c --arg k "${f##*/}" --arg s "$(sha256sum <"$f" | cut -d' ' -f1)" '. + [{name: $k, sha256: $s}]' <<<"$inputs_json")
  done
  job=${P}recall-$(random_hex 4)
  cm=$job-command dir=$CLUSTER_ROOT/recall/$job
  (umask 077 && mkdir -p -- "$dir") || die "recall: cannot create $dir"
  manifest=$(render_manifest "$MANIFESTS/recall.yaml" "NAMESPACE=$NS" "RECALL_JOB=$job" "RECALL_IMAGE=$image" "RECALL_DEADLINE=$seconds" \
    "RECALL_CONFIGMAP=$cm" "RECALL_DSN_ENV=$dsn_env" "RECALL_COPY_WAIT=$copy_wait" "RECALL_EXEC=$exec" \
    "DSN_HOST=$address" "DSN_PORT=5432" "DSN_LOGIN_SECRET=$secret" "OMP_SESSION=") ||
    die "recall: rendering manifests/recall.yaml failed (above), so the check did not run"
  # The data goes to jq on standard input: an argument holds at most 128 KiB on Linux.
  jq --arg name "$cm" --arg ns "$NS" '{apiVersion: "v1", kind: "ConfigMap", metadata: {name: $name, namespace: $ns,
    labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall"}}, data: .}' <<<"$data" |
    kube create -f - >/dev/null || die "recall: kubectl create of the ConfigMap $cm of the check failed, so the check did not run"
  note "recall: running the recall check ($kind, sha256 $sha, commit $commit) on $inst in the Job $job (deadline $seconds s); its files are kept in $dir"
  if ! kube create -f - <<<"$manifest" >/dev/null; then
    kube delete configmap "$cm" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the ConfigMap $cm failed; kubectl -n $NS delete configmap $cm removes it"
    die "recall: kubectl create of the Job $job failed, so the check did not run"
  fi
  wait_end=$(($(now) + seconds + 60))
  while :; do
    cond=$(kube_read get job "$job" -o json 2>/dev/null |
      jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | "\(.type) \(.reason // "")"][0] // empty' 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    if [ "$kind" = binary ] && [ -z "$pod" ]; then
      pod=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
        jq -r '[.items[] | select(.status.phase == "Running") | .metadata.name][0] // empty' 2>/dev/null) || pod=""
      # The pod checks the copy's sha256 before it marks the binary ready, so a cut copy never runs.
      if [ -n "$pod" ] && { ! kube cp "$binary" "$pod:/work/check/recall.test" -c recall >/dev/null ||
        ! kube exec "$pod" -c recall -- /bin/sh -c "echo '$sha  /work/check/recall.test' | sha256sum -c --status && chmod 0755 /work/check/recall.test && touch /work/check/ready" >/dev/null; }; then
        recall_delete "$job" "$cm"
        die "recall: copying the check's binary $binary into the Job $job's pod $pod failed (above), so the check did not run"
      fi
      [ -z "$pod" ] || note "recall: copied the check's binary $binary into the Job $job's pod $pod and marked it ready"
    fi
    (($(now) < wait_end)) || break
    sleep "$RECALL_POLL_SECONDS"
  done
  end=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
    jq -c '[.items[].status.containerStatuses[]? | select(.name == "recall") | .state.terminated | select(. != null)] | last // empty' 2>/dev/null) || end=""
  kube_read logs "job/$job" -c recall >"$dir/recall.log" 2>"$dir/logs.err" || logs=failed
  recall_delete "$job" "$cm"
  [ -n "$cond" ] || die "recall: the Job $job did not end within $((seconds + 60)) s, so no check is recorded; the log so far is $dir/recall.log"
  code=$(jq -r '.exitCode // empty' <<<"${end:-null}") started=$(jq -r '.startedAt // empty' <<<"${end:-null}") ended=$(jq -r '.finishedAt // empty' <<<"${end:-null}")
  if [ "$cond" = "Failed DeadlineExceeded" ]; then
    # A check cut at its deadline judged nothing; its record says so, with whatever log it left.
    code=null
    [ "$logs" = ok ] || { note "recall: reading the log of the Job $job, cut at its deadline, failed ($(tr '\n' ' ' <"$dir/logs.err"))"; : >"$dir/recall.log"; }
  else
    [[ $code =~ ^[0-9]+$ && $started =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ && $ended =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
      die "recall: the Job $job ended ${cond% }, and its container holds no exit status, start and end (${end:-no container ended}), so no check is recorded; its log is $dir/recall.log"
    [ "$logs" = ok ] || die "recall: reading the log of the Job $job failed ($(tr '\n' ' ' <"$dir/logs.err")), so no check is recorded"
  fi
  # shellcheck disable=SC2016 # $i, $kind, $sha, $c, $in, $s, $e, $x, $n and $log are jq's variables
  recall_outcome "$dir/recall.log" "$code" "$args_text" "$env_text" "$dry" "$ready_max" |
    jq --arg i "$inst" --arg kind "$kind" --arg sha "$sha" --arg c "$commit" --argjson in "$inputs_json" --arg s "$started" --arg e "$ended" \
      --argjson x "$code" --argjson n "$RECALL_TAIL_LINES" --rawfile log "$dir/recall.log" \
      '{instance: $i, check: {kind: $kind, sha256: $sha, server_commit: $c, inputs: $in}, command_sha256: (if $kind == "psql" then $sha else null end),
        started_at: (if $s == "" then null else $s end), ended_at: (if $e == "" then null else $e end),
        took_s: (if $s == "" or $e == "" then null else ($e | fromdateiso8601) - ($s | fromdateiso8601) end), exit_status: $x}
      + . + {output_tail: ($log | rtrimstr("\n") | if . == "" then [] else split("\n") | .[-$n:] end)}' >"$dir/recall.json" ||
    die "recall: writing $dir/recall.json failed"
  note "recall: the check on $inst ended ${cond% } with exit $code, outcome $(jq -r '.outcome + (if .reason == null then "" else " (" + .reason + ")" end)' "$dir/recall.json"); writing recall.json and recall.log to the Job's log under $run (loadgen job-files)"
  "$loadgen" job-files -step "$dir" -run "$run" recall.json recall.log ||
    die "recall: loadgen job-files of recall.json and recall.log failed; they did not reach the Job's log"
}

# recall_delete JOB CM: the recall Job JOB and its ConfigMap CM deleted, a failed delete named with
# the command that removes it.
recall_delete() {
  kube delete job "$1" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the Job $1 failed; kubectl -n $NS delete job $1 removes it"
  kube delete configmap "$2" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the ConfigMap $2 failed; kubectl -n $NS delete configmap $2 removes it"
}

# recall_outcome LOG EXIT ARGS ENV DRY READY_MAX: recall.json's reading of the check whose output is
# LOG and whose exit status is EXIT (null for a Job cut at its deadline), given its args ARGS and its
# env ENV (--check-arg's and --check-env's, one a line), DRY non-empty for a --dry-run, and the
# counted check's --ready-max READY_MAX, as {depths_passed, outcome, reason, verdict, m, readings,
# controls, wrapper, errors, unparsed, refused_input, not_ready, ready_at, ready_waited_s, post}.
# depths_passed holds each depth the args set
# as psql -v <kind>_l, _d, _one or _x. The check posts its lines in the psql reference's form, the
# test binary in the same: M| (the head, main and multiple it ran with), K| (a kind, case and form's
# reading), D| (a control step), V| (the verdict) and E| (its wrapper's time and exit, and its
# version where it gives one), each field by its place, beside psql's error lines; no other line, a
# Go test's own among them, decides anything. The outcome is the one verdict line's: pass, miss,
# invalid, or no_proof (control_never_falls: no control fell below the floor). It is no_result,
# reason saying why, for a Job cut at its deadline, a non-zero exit, an M line whose head, main or
# multiple is not ENV's HEAD_SHA, MAIN_SHA or COPY_MULTIPLE, a reading whose depths are not those
# passed (form every: L and D the kind's _l and _d; form one: both its _one), or no verdict line or
# more than one: the check then judged nothing that counts. A check that finds the copy not ready
# stops at setup: it prints one STOPPED|not_ready|<what> line and exits 4. Only on a dry run is that
# end setup_stop; on a counted copy, which the readiness wait held the check for, it is no_result,
# reason naming the line, and either way not_ready is <what>. An exit 4 without exactly one such
# line is no_result, reason counting them. A counted check's pod first waits for the copy
# (RECALL_READY_SH): its WAIT|ready line gives ready_at and ready_waited_s; its WAIT|not_ready line
# means no check ran, so the end is no_result, reason "not ready after READY_MAX", not_ready what
# was missing. post is what the result posts: the whole output after exit 0, else the E and error
# lines alone, never the pod's WAIT lines. The check refuses a missing input with a
# REFUSED|input|<name> line, wherever it prints it, and exits 3: refused_input is that name as
# printed, and the end is no_result, whose fault the campaign decides. A line of these forms that
# does not parse is kept in unparsed.
recall_outcome() {
  # shellcheck disable=SC2016 # $x, $args, $env, $dry, $ready_max and jq's other variables are jq's
  jq -Rn --argjson x "$2" --arg args "$3" --arg env "$4" --arg dry "$5" --arg ready_max "$6" '
    def num: if test("^-?[0-9]+(\\.[0-9]+)?([eE][-+]?[0-9]+)?$") then tonumber elif . == "" then null else . end;
    def lines: rtrimstr("\n") | if . == "" then [] else split("\n") end;
    def named($names): . as $f | [range($names | length) | {($names[.]): (if $names[.] | IN("kind", "case", "form", "control", "verdict") then $f[.] else $f[.] | num end)}] | add;
    def error_line: test("ERROR:|FATAL:|^psql: error:");
    def line:
      . as $l | (split("|") | .[1:]) as $f
      | if startswith("M|") then
          if ($f | length) == 6 and $f[0] == "head" and $f[2] == "main" and $f[4] == "multiple" then {m: {head: $f[1], main: $f[3], multiple: ($f[5] | num)}} else {unparsed: $l} end
        elif startswith("K|") then
          if ($f | length) == 24 then {readings: ($f | named(["kind", "case", "form", "l", "d", "ef_search", "crossover", "slices_walked", "slices_exact",
            "walked_without_graph", "graphs_not_as_specified", "slices_reading_graph", "default_rows", "queries", "queries_walked", "mean", "lowest",
            "control", "ctl_l", "ctl_d", "ctl_ef_search", "ctl_mean", "ctl_lowest", "verdict"]))} else {unparsed: $l} end
        elif startswith("D|") then
          if ($f | length) == 11 then {controls: ($f | named(["kind", "case", "form", "control", "l", "d", "ef_search", "queries", "mean", "lowest", "floor"]))} else {unparsed: $l} end
        elif startswith("V|") then
          if ($f | length) == 1 then {verdict: $f[0]} else {unparsed: $l} end
        elif startswith("E|") then
          if (($f | length) == 4 or (($f | length) == 6 and $f[4] == "version")) and $f[0] == "wall_seconds" and $f[2] == "exit" then
            {wrapper: ({wall_seconds: ($f[1] | num), exit: ($f[3] | num)} + (if ($f | length) == 6 then {version: $f[5]} else {} end))}
          else {unparsed: $l} end
        elif startswith("REFUSED|") then
          if ($f | length) == 2 and $f[0] == "input" and $f[1] != "" then empty else {unparsed: $l} end
        elif startswith("STOPPED|") then
          if ($f | length) == 2 and $f[0] == "not_ready" and $f[1] != "" then empty else {unparsed: $l} end
        elif error_line then {errors: $l}
        else empty end;
    # A reading whose depths are not those the args passed for its kind (ask_part reads ask_).
    def differs($d): . as $r | ((.kind // "") | split("_")[0]) as $k
      | if .form == "every" then ($d[$k + "_l"]) as $l | ($d[$k + "_d"]) as $dd | ($l != null and $l != $r.l) or ($dd != null and $dd != $r.d)
        elif .form == "one" then ($d[$k + "_one"]) as $o | $o != null and ($r.l != $o or $r.d != $o)
        else false end;
    ($args | lines) as $a
    | ([range($a | length) as $i | if $a[$i] == "-v" then $a[$i + 1] // empty elif ($a[$i] | startswith("-v")) then $a[$i][2:] else empty end
        | capture("^(?<k>(issue|ask|message|document|comment)_(l|d|one|x))=(?<v>.*)$") | {(.k): (.v | num)}] | add // {}) as $depths
    | ([$env | lines[] | capture("^(?<k>[^=]*)=(?<v>.*)$") | {(.k): .v}] | add // {}) as $e
    | [inputs] as $raw | [$raw[] | select(startswith("WAIT|") | not)] as $all
    | ([$raw[] | select(test("^WAIT\\|ready\\|[^|]+\\|[0-9]+$")) | split("|")] | first) as $ready
    | ([$raw[] | select(test("^WAIT\\|not_ready\\|[^|]+\\|[0-9]+$")) | split("|")] | first) as $unready
    | [$all[] | line] as $lines | [$lines[] | .verdict // empty] as $v
    | ([$all[] | select(test("^REFUSED\\|input\\|[^|]+$")) | split("|")[2]] | first) as $refused
    | [$all[] | select(test("^STOPPED\\|not_ready\\|[^|]+$")) | split("|")[2]] as $stops
    | ([$lines[] | .m // empty] | last) as $m | [$lines[] | .readings // empty] as $readings
    | ({head: $e.HEAD_SHA, main: $e.MAIN_SHA, multiple: ($e.COPY_MULTIPLE | if . == null then null else num end)} | with_entries(select(.value != null))) as $want
    | (if ($want | length) == 0 then null
       elif $m == null then "no M line names the head, main and multiple the check ran with"
       else [$want | to_entries[] | select(.value != $m[.key]) | "\(.key) \($m[.key]) where \(.value) was given"]
         | if length == 0 then null else "its M line is not the run the check was given: " + join(", ") end end) as $m_off
    | [$readings[] | select(differs($depths)) | "\(.kind) \(.case) \(.form) at L \(.l), D \(.d)"] as $d_off
    | (if $unready != null then "not ready after \($ready_max)"
       elif $x == null then "the Job was cut at its deadline"
       elif $x == 4 and ($stops | length) != 1 then "the check exited 4 with \($stops | length) STOPPED|not_ready lines, where its setup stop prints one"
       elif $x == 4 then (if $dry == "" then "the check stopped at setup on a copy the readiness wait found ready: STOPPED|not_ready|\($stops[0])" else null end)
       elif $x != 0 then "the check exited \($x)"
       elif $m_off != null then $m_off
       elif ($d_off | length) > 0 then "readings at depths other than those passed: " + ($d_off | join(", "))
       elif ($v | length) != 1 then "\($v | length) verdict lines, where the check prints one"
       elif ($v[0] | IN("pass", "miss", "no_proof", "invalid") | not) then "the verdict \($v[0] | tojson) is none of pass, miss, no_proof and invalid"
       else null end) as $reason
    | {depths_passed: $depths,
      outcome: (if $reason != null then "no_result" elif $x == 4 then "setup_stop"
        else {pass: "pass", miss: "miss", no_proof: "control_never_falls", invalid: "invalid"}[$v[0]] end),
      reason: $reason, verdict: (if ($v | length) == 1 then $v[0] else null end), m: $m, readings: $readings,
      controls: [$lines[] | .controls // empty], wrapper: ([$lines[] | .wrapper // empty] | last),
      errors: [$lines[] | .errors // empty], unparsed: [$lines[] | .unparsed // empty],
      refused_input: $refused,
      not_ready: (if $unready != null then $unready[2] elif $x == 4 and ($stops | length) == 1 then $stops[0] else null end),
      ready_at: (if $ready == null then null else $ready[2] end),
      ready_waited_s: (if $ready != null then ($ready[3] | tonumber) elif $unready != null then ($unready[3] | tonumber) else null end),
      post: (if $x == 0 then $all else [$all[] | select(startswith("E|") or error_line)] end)}' <"$1"
}

# ---- prepare, derive and shape: shape runs on scratch Cloud SQL instances -------------------------
#
# prepare makes the prepared copy at ten times on a new scratch instance; derive makes a changed
# clone of it once (a disk move); each shape run clones one of them, sets
# the clone to its shape, replays the day there and deletes it. Each is one Job (run-job), and
# each opens an instance only behind the target guard, with the login in its pods' env alone.

# scratch_target_opts CMD: the database flags of up that the tool's answer gives (--database,
# --db-host, --db-port, --db-instance, --db-login-secret, --db-empty), each refused, and
# --prod-address, production's address the guard refuses, required: no private address is a default.
scratch_target_opts() {
  local cmd=$1 f
  for f in database db-host db-port db-instance db-login-secret db-empty; do
    [ -z "${OPT[$f]:-}" ] || die "$cmd takes no --$f: the tool's answer names the instance, its address and its login Secret, which $cmd brings the copy up on"
  done
  [ -n "${OPT[prod-address]:-}" ] || die "$cmd: --prod-address <ip> is required: production's Cloud SQL address, which the target guard refuses (no private address is a default)"
  valid ip "${OPT[prod-address]}" || die "$cmd: --prod-address '${OPT[prod-address]}' is not an IP address"
}

# scratch_free CMD: no run holds the namespace, so the tool makes no instance for a run whose up the
# lock would refuse.
scratch_free() {
  local lock
  lock=$(kube_lock_get)
  [ -z "$lock" ] ||
    die "$1: namespace $NS holds the lock of run $(jq -r '.data.run // "?"' <<<"$lock"), so no scratch instance was made; cluster.sh status --namespace $NS reads it"
}

# scratch_up NAME: up (up_run) on the scratch instance NAME as the tool's last answer for it names it
# (CLUSTER_ROOT/instances/instance-NAME.json): its address and its login Secret, with up's other
# flags as given; that answer then goes into the run's instance.json.
scratch_up() {
  local file=$CLUSTER_ROOT/instances/instance-$1.json address secret
  address=$(jq -er .address "$file") && secret=$(jq -er .secret "$file") || die "$CMD: $file names no address or login Secret of $1"
  valid ip "$address" || die "$CMD: the tool names $1's address '$address', which is no IP address"
  valid pod "$secret" || die "$CMD: the tool names $1's login Secret '$secret', which is no Secret name"
  OPT[database]=cloudsql OPT[db-host]=$address OPT[db-instance]=$1 OPT[db-login-secret]=$secret
  up_run
  install -m 600 -- "$file" "$RUN_DIR/instance.json" || die "$CMD: copying $file into $RUN_DIR failed"
}

# step_job_files NAME FILE...: loadgen job-files of each FILE of the runner's step directory NAME to
# the Job's log, as replay_judge ships a step's files.
step_job_files() {
  local name=$1
  shift
  # shellcheck disable=SC2016 # $1, $2 and $@ are the runner's sh's
  runner_exec sh -c 'cd "/work/steps/$1" || exit 1; run=$2; shift 2; exec /work/loadgen job-files -step . -run "$run" "$@"' sh "$name" "${RUN_NAME:-$RUN}" "$@" ||
    die "$CMD: loadgen job-files of $* in the step $name failed; they did not reach the Job's log"
}

# seed-fetch: in the issue pod, the replay manifest --manifest's seed's parts, file artifacts of
# --issue, fetched one at a time into --dir and checked as replay-prepare's are (replay_fetch_parts:
# a part kept where its SHA-256 matches, else downloaded, and refused and deleted where its SHA-256
# differs; then the joined parts against seed.dump_sha256). Where DISPATCH_TOKEN_FILE is unset, as
# in the issue pod, each part comes through the dispatch CLI (replay_download).
cmd_seed_fetch() {
  parse "namespace manifest issue dir" "" "$@"
  positional 0 "no positional arguments"
  local manifest=${OPT[manifest]:-} issue=${OPT[issue]:-} dir=${OPT[dir]:-} why
  [ -n "$manifest" ] || die "seed-fetch: --manifest FILE is required: the replay manifest whose seed's parts are fetched"
  replay_manifest_valid "$manifest"
  why=$(replay_seed_refusal "$manifest") || die "seed-fetch: reading the seed of --manifest '$manifest' failed"
  [ -z "$why" ] || die "seed-fetch: $why"
  valid issue "$issue" || die "seed-fetch: --issue '$issue' is not an issue key: the issue whose file artifacts the seed's parts are"
  [ -n "$dir" ] || die "seed-fetch: --dir DIR is required: the directory the parts are fetched into"
  mkdir -p -- "$dir" || die "seed-fetch: cannot create --dir '$dir'"
  LOADTEST_REPLAY_ISSUE=$issue replay_fetch_parts "$manifest" seed "$dir" ""
  note "seed-fetch: the seed's ${#REPLAY_PARTS[@]} parts in $dir join to the manifest's seed.dump_sha256 $(jq -r .seed.dump_sha256 "$manifest")"
}

# SEED_DIR: the restore pod's directory the seed's parts are carried into, which its restore waits
# on; SEED_CARRY_POLL_SECONDS how often seed-carry reads the pod while it waits for it.
SEED_DIR=/work/seed SEED_CARRY_POLL_SECONDS=10

# seed-carry: in the issue pod, the seed's parts in --dir (seed-fetch's) carried into the restore's
# pod of the run-job Job --job: under run-job --own-names that run names its restore Job
# JOB-restore, whose pods carry the run's generated id rather than JOB, so the pod is found by its
# Job's name and the restore role, several refused at once. Once that pod runs and its restore says
# it waits (SEED_DIR/waiting), at most --wait from the carrier's start (default 3h, as the
# instance's create and up come first), each part in the manifest's order is copied to
# SEED_DIR/<part>.part and moved to its name there, so the restore never reads half a part, a part
# already there whose SHA-256 is the manifest's skipped; then SEED_DIR/ready, last. A refused
# kubectl call stops it, quoting kubectl's answer: a missing grant is reported as that call and its
# answer.
cmd_seed_carry() {
  parse "namespace job manifest dir wait" "" "$@"
  positional 0 "no positional arguments"
  local job=${OPT[job]:-} manifest=${OPT[manifest]:-} dir=${OPT[dir]:-} wait=${OPT[wait]:-3h} deadline out pod n=0 carried=0 entry file sha have
  [[ $job =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || die "seed-carry: --job '$job' is not a Job name: the run-job Job of the prepare whose restore takes the seed"
  [ -n "$manifest" ] || die "seed-carry: --manifest FILE is required: the replay manifest whose seed's parts are carried"
  replay_manifest_valid "$manifest"
  [ -d "$dir" ] || die "seed-carry: --dir '$dir' is not a directory: the seed's parts, as seed-fetch fetched them"
  valid duration "$wait" || die "seed-carry: --wait '$wait' is not a whole number of s, m or h"
  deadline=$((EPOCHSECONDS + $(duration_seconds "$wait")))
  note "seed-carry: waiting at most $wait for the Job $job's restore pod to wait for the seed's parts in $SEED_DIR"
  while :; do
    out=$(kube get pods -l "job-name=$job-restore,$ROLE_LABEL=restore" -o json 2>&1) ||
      die "seed-carry: kubectl -n $NS get pods -l job-name=$job-restore,$ROLE_LABEL=restore answered: $out"
    pod=$(jq -r '[.items[] | select(.status.phase == "Running" and .metadata.deletionTimestamp == null) | .metadata.name] | join(" ")' <<<"$out") ||
      die "seed-carry: kubectl -n $NS get pods -l job-name=$job-restore,$ROLE_LABEL=restore answered no pod list: $out"
    [[ $pod != *" "* ]] || die "seed-carry: the Job $job runs several restore pods ($pod), so which takes the seed is unknown"
    if [ -n "$pod" ]; then
      out=$(kube exec "$pod" -c restore -- sh -c 'if [ -e "$1/waiting" ]; then echo waiting; fi' sh "$SEED_DIR" 2>&1) ||
        die "seed-carry: kubectl -n $NS exec $pod -c restore (the read of $SEED_DIR/waiting) answered: $out"
      [ "$out" != waiting ] || break
    fi
    ((EPOCHSECONDS < deadline)) ||
      die "seed-carry: ${pod:-no restore pod of the Job $job} did not wait for the seed's parts ($SEED_DIR/waiting) within --wait $wait"
    sleep "$SEED_CARRY_POLL_SECONDS"
  done
  while IFS= read -r entry; do
    file=$(jq -r .file <<<"$entry") sha=$(jq -r .sha256 <<<"$entry") n=$((n + 1))
    [ -f "$dir/$file" ] || die "seed-carry: $dir holds no part $file: run seed-fetch first"
    have=$(kube exec "$pod" -c restore -- sh -c 'if [ -f "$1" ]; then sha256sum "$1"; fi' sh "$SEED_DIR/$file" 2>&1) ||
      die "seed-carry: kubectl -n $NS exec $pod -c restore (the SHA-256 of $SEED_DIR/$file) answered: $have"
    [ "${have%% *}" != "$sha" ] || continue
    out=$(kube cp "$dir/$file" "$pod:$SEED_DIR/$file.part" -c restore 2>&1) ||
      die "seed-carry: kubectl -n $NS cp $dir/$file $pod:$SEED_DIR/$file.part -c restore answered: $out"
    out=$(kube exec "$pod" -c restore -- mv "$SEED_DIR/$file.part" "$SEED_DIR/$file" 2>&1) ||
      die "seed-carry: kubectl -n $NS exec $pod -c restore -- mv $SEED_DIR/$file.part $SEED_DIR/$file answered: $out"
    carried=$((carried + 1))
  done < <(jq -c '.seed.parts[]' "$manifest")
  out=$(kube exec "$pod" -c restore -- touch "$SEED_DIR/ready" 2>&1) ||
    die "seed-carry: kubectl -n $NS exec $pod -c restore -- touch $SEED_DIR/ready answered: $out"
  note "seed-carry: carried $carried of the seed's $n parts into $pod:$SEED_DIR (the rest were there) and wrote $SEED_DIR/ready"
}

# seed_check_opts CMD: the seed's flags from OPT, in place of the dump's (dump_check_opts), CMD
# naming the command in each message: --seed-manifest (a schema 1 replay manifest whose seed is
# there, passed its check and gives its bytes, with a plain file name, which its restore records),
# --seed-issue (required beside it: the issue whose file artifacts its parts are) and --seed-wait
# (how long the restore waits for its carrier, default 60m, inside the restore's own deadline),
# --dump-bucket and --dump-prefix refused beside them, --restore-service-account and --jobs as the
# dump's; into SEED_MANIFEST, SEED_ISSUE, SEED_WAIT, DUMP_SA and DUMP_JOBS. The seed is copied at
# multiple 1: --multiple 1 where none is given, and any other refused.
seed_check_opts() {
  local cmd=$1 why
  SEED_MANIFEST=${OPT[seed-manifest]} SEED_ISSUE=${OPT[seed-issue]:-} SEED_WAIT=${OPT[seed-wait]:-60m}
  DUMP_SA=${OPT[restore-service-account]:-$RESTORE_SERVICE_ACCOUNT_DEFAULT} DUMP_JOBS=${OPT[jobs]:-4}
  [ -z "${OPT[dump-bucket]:-}${OPT[dump-prefix]:-}" ] ||
    die "$cmd: --seed-manifest restores the seed in place of a dump, so --dump-bucket and --dump-prefix are refused beside it"
  [ -n "$SEED_ISSUE" ] ||
    die "$cmd: --seed-issue <key> is required with --seed-manifest: the issue whose file artifacts the seed's parts are, which its restore records"
  valid issue "$SEED_ISSUE" || die "$cmd: --seed-issue '$SEED_ISSUE' is not an issue key"
  valid duration "$SEED_WAIT" && (($(duration_seconds "$SEED_WAIT") < RESTORE_SECONDS)) ||
    die "$cmd: --seed-wait '$SEED_WAIT' is not a whole number of s, m or h below the restore's own $RESTORE_SECONDS s: how long the restore waits for its carrier"
  [[ ${SEED_MANIFEST##*/} =~ ^[A-Za-z0-9._-]+$ ]] ||
    die "$cmd: --seed-manifest '$SEED_MANIFEST' has no plain file name, which the seed's restore records"
  replay_manifest_valid "$SEED_MANIFEST"
  why=$(replay_seed_refusal "$SEED_MANIFEST") || die "$cmd: reading the seed of --seed-manifest '$SEED_MANIFEST' failed"
  [ -z "$why" ] || die "$cmd: $why"
  jq -e '.seed.bytes | type == "number" and . > 0' "$SEED_MANIFEST" >/dev/null 2>&1 ||
    die "$cmd: --seed-manifest '$SEED_MANIFEST' names no seed.bytes, the size of the dump the restore's pod holds"
  valid pod "$DUMP_SA" || die "$cmd: --restore-service-account '$DUMP_SA' is not a ServiceAccount name"
  [[ $DUMP_JOBS =~ ^[1-9][0-9]?$ ]] || die "$cmd: --jobs '$DUMP_JOBS' is not a whole number from 1 to 99: pg_restore's parallel jobs"
  [ "${OPT[multiple]:-1}" = 1 ] || die "$cmd: --multiple ${OPT[multiple]} with --seed-manifest: the seed is copied at multiple 1"
  OPT[multiple]=1
}

# prepare: the prepared copy at ten times on a new scratch instance, as one Job (prepare_run).
cmd_prepare() {
  scratch_shape_split "$@"
  dispatch_env_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  # --before-multiply-sql may come again; parse takes each other flag once.
  local rest=() i
  PREPARE_BEFORE=()
  for ((i = 0; i < ${#REST_ARGS[@]}; i++)); do
    if [ "${REST_ARGS[i]}" = --before-multiply-sql ]; then
      ((i + 1 < ${#REST_ARGS[@]})) || die "prepare: --before-multiply-sql needs a value"
      i=$((i + 1))
      [ -f "${REST_ARGS[i]}" ] || die "prepare: --before-multiply-sql '${REST_ARGS[i]}' is not a file"
      PREPARE_BEFORE+=("${REST_ARGS[i]}")
    else
      rest+=("${REST_ARGS[i]}")
    fi
  done
  parse "$UP_VALUE_FLAGS instance-part delete-after tool-configmap tool-key scratch-sql-image dump-bucket dump-prefix seed-manifest seed-issue seed-wait restore-service-account jobs multiple baseline-documents baseline-comments baseline-asks private-projects neighbour-profile neighbour-schema graph-build-timeout mark-sql guard-sql neighbour-prefix" "$UP_BOOLEAN_FLAGS" ${rest[@]+"${rest[@]}"}
  positional 0 "no positional arguments"
  local part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-}
  neighbour_seed_files
  scratch_target_opts prepare
  scratch_tool_opts prepare
  [ -n "${OPT[mark-sql]:-}" ] ||
    die "prepare: --mark-sql FILE is required: the SQL that marks the restored copy (copy_scratch.marker) before anything else connects, the recall check's own, so an input and no copy in the harness"
  [ -f "${OPT[mark-sql]}" ] || die "prepare: --mark-sql '${OPT[mark-sql]}' is not a file"
  [ -n "${OPT[guard-sql]:-}" ] ||
    die "prepare: --guard-sql FILE is required: the copy's guard, which refuses the restored copy before the mark and passes it after"
  [ -f "${OPT[guard-sql]}" ] || die "prepare: --guard-sql '${OPT[guard-sql]}' is not a file"
  PREPARE_NEIGHBOUR_PREFIX=${OPT[neighbour-prefix]:-}
  [ -n "$PREPARE_NEIGHBOUR_PREFIX" ] ||
    die "prepare: --neighbour-prefix P is required: the name prefix of the neighbour databases, which the guard admits beside dispatch on a copy of an instance under --instance-prefix"
  [[ $PREPARE_NEIGHBOUR_PREFIX =~ ^[a-z_][a-z0-9_]*$ ]] ||
    die "prepare: --neighbour-prefix '$PREPARE_NEIGHBOUR_PREFIX' is not a database-name prefix (lower-case letters, digits and '_')"
  [ -n "$part" ] ||
    die "prepare: --instance-part PART is required: the part of the new scratch instance's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  [ -n "$delete_after" ] ||
    die "prepare: --delete-after <time> is required: when the deployment's sweeper deletes the instance (UTC YYYY-MM-DDTHH:MM:SSZ, at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead); every shape run clones it before then"
  scratch_sql_check prepare create "$part" "$delete_after" ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"}
  scratch_part "$part-m1" ||
    die "prepare: PART '$part' leaves no room for the 1x clone's part $part-m1, at most $SCRATCH_PART_MAX characters"
  PREPARE_GRAPH_BUILD_TIMEOUT=${OPT[graph-build-timeout]:-$PREPARE_GRAPH_BUILD_TIMEOUT_DEFAULT}
  valid duration "$PREPARE_GRAPH_BUILD_TIMEOUT" ||
    die "prepare: --graph-build-timeout '$PREPARE_GRAPH_BUILD_TIMEOUT' is not a whole number of s, m or h: the most the fill and each meaning-graph build may take"
  PREPARE_FILL_SECONDS=$(duration_seconds "$PREPARE_GRAPH_BUILD_TIMEOUT")
  SEED_FINISH_TIMEOUT=$PREPARE_GRAPH_BUILD_TIMEOUT SEED_FINISH_JOB_SECONDS=$((PREPARE_FILL_SECONDS + PREPARE_GRAPH_BUILD_MARGIN_SECONDS))
  SEED_MANIFEST="" SEED_ISSUE="" SEED_WAIT="" PREPARE_SEED_FIXTURE=null
  if [ -n "${OPT[seed-manifest]:-}" ]; then
    seed_check_opts prepare
  else
    [ -z "${OPT[seed-issue]:-}${OPT[seed-wait]:-}" ] || die "prepare: --seed-issue and --seed-wait go with --seed-manifest"
    dump_check_opts prepare
  fi
  copy_check_opts prepare true
  scratch_free prepare
  OPT[db-empty]=1
  HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI HUB_CLAIM_WHY="; prepare replays no load, so each hub claim is the floor"
  RUN="" RUN_TAKEN="" SCRATCH_KEPT="" SCRATCH_KEPT_UNTIL=$delete_after SCRATCH_KEPT_WHAT="the prepared copy at ten times"
  trap scratch_kept_exit EXIT
  exit_on_signal
  prepare_run "$part" "$delete_after" "${OPT[private-projects]}"
}

# prepare_run PART DELETE_AFTER PRIVATE: prepare's steps, each timed into SCRATCH_STEPS: the tool's
# create of an instance named from PART with SHAPE_ARGS (its full name and login Secret from the
# tool's instance line); up on them, which opens nothing on the instance (--db-empty); the restore of
# the dump, held to 24 hours before the restore's own start, or of the seed (SEED_MANIFEST,
# restore_seed_run, once loadgen replay-creator-sql takes its dump's SHA-256 into
# SEED_CREATOR_SQL), whose own guard is the first to open it; the restored size against the
# instance's disk (prepare_disk_check); the mark, before anything else connects (prepare_mark); on
# the seed, its fixture preparation (prepare_seed_fixture); the head's migrate
# step (prepare_migrate); each file of PREPARE_BEFORE in its order on dispatch behind a guard, with
# whether it blocks writes (prepare_before_multiply); the database's settings and extensions, which
# refuse a track_io_timing off (scratch_settings), after the create's flag set on where it was not
# (scratch_track_io); the meaning_vectors fill (prepare_fill); every
# meaning graph its server's pass built dropped (prepare_drop_meaning_graphs); the 1x clone
# (prepare_m1_clone). Then two sides at once: the 1x reading on the clone (prepare_m1_build, in a
# subshell whose failure stops prepare at once through SIGUSR1) and copy on the instance, timed whole
# and by its steps (the source's ranking, the multiply, the probe projects), whose seed-finish fills
# what the multiply left to fill and builds the graphs at the multiple, timed as
# fills-after-multiply and by its parts (prepare_seed_finish_steps), and whose ranking leaves
# copy.json's ready_at unwritten (COPY_DEFER_READY); they join (prepare_m1_join)
# before the count at copy.json's multiple with -compare; then the largest meaning graph's build
# time (prepare_largest_graph); the instance's databases (prepare_databases); the neighbour seed;
# the freeze (scratch_freeze); copy.json's ready_at (prepare_ready); prepare.json and job-files
# (prepare_ship); and down. The instance stays (scratch_kept_exit), and the 1x clone is deleted
# either way.
prepare_run() {
  local part=$1 delete_after=$2 private=$3 name started snapshot multiple i
  SCRATCH_STEPS='[]' PREPARE_GRAPH_DROP=null PREPARE_BEFORE_WRITES='[]'
  started=$(utc_ms)
  scratch_sql_run create "$part" "$delete_after" ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"}
  name=$SCRATCH_SQL_NAME SCRATCH_KEPT=$SCRATCH_SQL_NAME
  scratch_track_io "$name"
  scratch_step create "$started"
  started=$(utc_ms)
  scratch_up "$name"
  scratch_step up "$started"
  started=$(utc_ms)
  if [ -n "$SEED_MANIFEST" ]; then
    SEED_CREATOR_SQL=$(loadgen_local replay-creator-sql -seed-dump-sha256 "$(jq -r .seed.dump_sha256 "$SEED_MANIFEST")") ||
      die "prepare: the seed $(jq -r .seed.dump_sha256 "$SEED_MANIFEST") of ${SEED_MANIFEST##*/} is not the immutable fixture loadgen prepares (loadgen replay-creator-sql refuses it, above), so nothing was restored"
    restore_seed_run "$SEED_MANIFEST" "$SEED_ISSUE" "$SEED_WAIT" "$DUMP_SA" "$DUMP_JOBS"
  else
    restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS"
  fi
  scratch_step restore "$started"
  prepare_disk_check
  prepare_mark "$name"
  [ -z "$SEED_MANIFEST" ] || prepare_seed_fixture
  prepare_migrate
  for i in ${PREPARE_BEFORE[@]+"${!PREPARE_BEFORE[@]}"}; do
    prepare_before_multiply "${PREPARE_BEFORE[i]}" "$((i + 1))"
  done
  started=$(utc_ms)
  scratch_settings
  scratch_step settings "$started"
  prepare_fill
  prepare_drop_meaning_graphs
  prepare_m1_clone "$name" "$part"
  trap prepare_m1_failed USR1
  (
    LOADTEST_DIE_FILE=$RUN_DIR/prepare-m1.failed
    trap prepare_m1_exit EXIT
    prepare_m1_build
  ) &
  PREPARE_M1_PID=$!
  snapshot=$(copy_snapshot prepare)
  started=$(utc_ms)
  COPY_DEFER_READY=1
  copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "$private" false "$snapshot" ""
  scratch_step copy "$started"
  # shellcheck disable=SC2016 # $c is jq's variable
  SCRATCH_STEPS=$(jq -c --argjson c "$COPY_STEPS" '. + $c' <<<"$SCRATCH_STEPS") || die "prepare: recording the copy's step times failed"
  scratch_step fills-after-multiply "$COPY_SEED_FINISH_STARTED" "$COPY_SEED_FINISH_ENDED"
  prepare_seed_finish_steps
  prepare_m1_join
  multiple=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er .multiple) && [[ $multiple =~ ^[1-9][0-9]*$ ]] ||
    die "prepare: reading the copy's multiple from $COPY_DIR/copy.json in the runner failed"
  started=$(utc_ms)
  prepare_hnsw_count "database dispatch" "$multiple" "$COPY_DIR/hnsw-m10.json" "$COPY_DIR/hnsw-m1.json"
  scratch_step hnsw-m10 "$started"
  prepare_largest_graph
  prepare_databases
  [ -z "${OPT[neighbour-profile]:-}" ] || neighbour_seed "$name" dispatch "$COPY_DIR"
  scratch_freeze
  prepare_ready
  prepare_ship
  down_run
  RUN_TAKEN=""
}

# prepare_disk_check: the restored database (state.json's restore.size_bytes) at the copy's multiple
# with 30% free (PG_CLAIM_FILL) against the instance's disk (instance.json's dataDiskSizeGb, in GiB
# as Cloud SQL sizes its disks), before anything after the restore writes: a --multiple the disk
# cannot hold stops prepare, naming both sizes; the largest multiple it holds goes to the multiply as
# -max-multiple (COPY_MAX_MULTIPLE), which refuses a larger multiple the floors choose before it
# writes. PREPARE_DISK records the three numbers for prepare.json.
prepare_disk_check() {
  local bytes disk fits need m=$COPY_MULTIPLE or=" or a smaller --multiple"
  [ "$m" != 0 ] || m=1 or=""
  bytes=$(state '.restore.size_bytes // empty') && [[ $bytes =~ ^[1-9][0-9]*$ ]] ||
    die "prepare: state.json holds no restored size of database dispatch ('$bytes'), so it cannot be held to the instance's disk"
  disk=$(jq -er '.dataDiskSizeGb | tostring | select(test("^[1-9][0-9]*$"))' "$RUN_DIR/instance.json") ||
    die "prepare: the tool's instance line ($RUN_DIR/instance.json) names no dataDiskSizeGb, so the restored size cannot be held to the instance's disk"
  fits=$(awk -v b="$bytes" -v d="$disk" -v f="$PG_CLAIM_FILL" 'BEGIN { printf "%d", d * 1073741824 * f / b }')
  need=$(awk -v b="$bytes" -v m="$m" -v f="$PG_CLAIM_FILL" 'BEGIN { printf "%.1f", b * m / f / 1073741824 }')
  ((fits >= m)) ||
    die "prepare: the restored database dispatch, $(pg_disk_gib "$bytes"), times multiple $m with 30% free needs $need GiB, above the instance's disk of $disk GiB (dataDiskSizeGb), which holds at most multiple $fits; give a larger --storage-gb$or"
  COPY_MAX_MULTIPLE=$fits
  # shellcheck disable=SC2016 # $b, $d and $f are jq's variables
  PREPARE_DISK=$(jq -cn --argjson b "$bytes" --argjson d "$disk" --argjson f "$fits" '{restored_bytes: $b, data_disk_size_gb: $d, holds_multiple: $f}')
  note "prepare: the instance's disk of $disk GiB holds the restored $(pg_disk_gib "$bytes") with 30% free up to multiple $fits, which the multiply takes as -max-multiple"
}

# prepare_mark NAME: the mark on the restored copy of instance NAME, before anything but the restore
# and the target guard has connected, in a SQL pod as the restoring login: the copy's guard
# (--guard-sql) once, a run of its own that shows the guard refusing a copy not yet marked, whose
# end, refused (any non-zero exit) or passed, is recorded and stops nothing; the mark (--mark-sql,
# psql -X with copy_host the instance's address, prod_address --prod-address and copy_instance
# NAME), which makes copy_scratch.marker and refuses another client session or database, a login
# without pg_read_all_stats or a copy already marked; then the guard again, which must pass: a
# mark that fails, or a guard that refuses the marked copy, stops prepare, naming psql's error.
# Timed as mark. PREPARE_MARK records {sha256, at, instance}, PREPARE_GUARD_BEFORE and
# PREPARE_GUARD_AFTER each guard run's end.
prepare_mark() {
  local name=$1 what="prepare: the mark" log=$RUN_DIR/logs/sql-mark.log started at rc=0
  copy_guard "$what" ", so the copy was not marked; its message is above"
  sql_pod_up "$what"
  if ! copy_is_ours "the SQL pod $RESTORE_POD" || ! kube cp "${OPT[mark-sql]}" "$RESTORE_POD:/work/mark.sql" -c restore >/dev/null ||
    ! kube cp "${OPT[guard-sql]}" "$RESTORE_POD:/work/guard.sql" -c restore >/dev/null; then
    restore_delete
    die "$what: copying --mark-sql and --guard-sql into the SQL pod $RESTORE_POD failed"
  fi
  started=$(utc_ms)
  if prepare_guard_run "$log"; then PREPARE_GUARD_BEFORE=passed; else PREPARE_GUARD_BEFORE=refused; fi
  note "$what: psql -f --mark-sql on database dispatch in the SQL pod $RESTORE_POD, the guard before it $PREPARE_GUARD_BEFORE; log $log"
  sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -v "copy_host=$(state .cloudsql.host)" -v "prod_address=$(state .cloudsql.prod_address)" \
    -v "copy_instance=$name" -f /work/mark.sql >>"$log" 2>&1 || rc=$?
  ((rc == 0)) || {
    restore_delete
    die "$what: psql -f --mark-sql on database dispatch ended with $rc, so the copy is not marked and nothing ran on it: $(grep -E 'ERROR|FATAL|error:' "$log" | tail -n 1)"
  }
  at=$(utc_ms)
  prepare_guard_run "$log" || {
    rc=$?
    restore_delete
    die "$what: the guard (--guard-sql) ended with $rc on the marked copy, so every check of it would refuse it: $(grep -E 'ERROR|FATAL|error:' "$log" | tail -n 1)"
  }
  PREPARE_GUARD_AFTER=passed
  restore_delete
  note "$what: marked instance $name; the guard $PREPARE_GUARD_BEFORE before the mark and $PREPARE_GUARD_AFTER after it"
  scratch_step mark "$started"
  # shellcheck disable=SC2016 # $s, $a and $i are jq's variables
  PREPARE_MARK=$(jq -cn --arg s "$(sha256sum <"${OPT[mark-sql]}" | cut -d' ' -f1)" --arg a "$at" --arg i "$name" '{sha256: $s, at: $a, instance: $i}') ||
    die "$what: recording the mark failed"
}

# prepare_guard_run LOG: the staged guard (/work/guard.sql) on database dispatch in the SQL pod, with
# copy_host, prod_address, neighbour_prefix (--neighbour-prefix) and instance_prefix
# (--instance-prefix), psql's output appended to LOG; its status is psql's.
prepare_guard_run() {
  sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -v "copy_host=$(state .cloudsql.host)" -v "prod_address=$(state .cloudsql.prod_address)" \
    -v "neighbour_prefix=$PREPARE_NEIGHBOUR_PREFIX" -v "instance_prefix=$SCRATCH_PREFIX" -f /work/guard.sql >>"$1" 2>&1
}

# prepare_seed_fixture: on the seed, after the mark and before the head's migrate step, the
# preparation replay-prepare gives the seed, in the SQL pod behind the copy's guard, its psql's
# output in RUN_DIR/logs/sql-seed-fixture.log: the restored seed's migration held to the
# manifest's seed.migration; loadgen replay-creator-sql's statement (SEED_CREATOR_SQL), whose
# record must say it ran on the restored dump (the restore's seed_dump_sha256) and changed LINUX's
# one creation event to person-seed, kept as PREPARE_SEED_FIXTURE for prepare.json; and the older
# id map moved under the names loadgen reads (replay_move_ids). Timed as seed-fixture; any failure
# stops prepare, naming it.
prepare_seed_fixture() {
  local what="prepare: the seed's fixture preparation" log=$RUN_DIR/logs/sql-seed-fixture.log started before want sha
  sha=$(state .restore.seed_dump_sha256) want=$(jq -r .seed.migration "$SEED_MANIFEST")
  copy_guard "$what" ", so the seed was not prepared; its message is above"
  started=$(utc_ms)
  sql_pod_up "$what"
  before=$(prepare_seed_sql 'select max(version) from schema_migrations') || {
    restore_delete
    die "$what: reading the restored seed's migration failed; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  }
  [ "$before" = "$want" ] || {
    restore_delete
    die "$what: the restored seed is at migration $before, the manifest says $want"
  }
  PREPARE_SEED_FIXTURE=$(prepare_seed_sql "$SEED_CREATOR_SQL") || {
    restore_delete
    die "$what: loadgen replay-creator-sql's statement failed on the restored seed; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  }
  jq -e --arg sha "$sha" '.ran == true and .seed_dump_sha256 == $sha and .project == "LINUX" and .person == "person-seed" and .events_changed == 1' \
    <<<"$PREPARE_SEED_FIXTURE" >/dev/null 2>&1 || {
    restore_delete
    die "$what: the fixture preparation returned no verified changed-event record for the seed $sha: $PREPARE_SEED_FIXTURE"
  }
  note "$what: $PREPARE_SEED_FIXTURE"
  replay_move_ids prepare prepare_seed_sql prepare_seed_sql
  restore_delete
  scratch_step seed-fixture "$started"
}

# prepare_seed_sql SQL: SQL on database dispatch in the SQL pod, its errors appended to
# RUN_DIR/logs/sql-seed-fixture.log.
prepare_seed_sql() {
  sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -q -c "$1" 2>>"$RUN_DIR/logs/sql-seed-fixture.log"
}

# prepare_migrate: the head's build's migrate Job on database dispatch right after the restore
# (migrate_job_run, as copy_run's step 2 runs it on the ranking copy), so the SQL before the multiply
# and the fill see the head's schema, timed as migrate. A build without the step, or up
# --no-migrate-job, runs none here: its fill server's boot migrates dispatch (prepare_fill).
prepare_migrate() {
  local started
  if ! state_is '.migrate_step // false' || ! state_is '.migrate_job != false'; then
    note "prepare: the head's build runs no migrate Job here, so its fill server's boot migrates dispatch"
    return 0
  fi
  copy_guard "prepare: the migrate step" ", so no migrate Job ran; its message is above"
  started=$(utc_ms)
  migrate_job_run "${P}dispatch" || die "prepare: $MIGRATE_ERROR"
  scratch_step migrate "$started"
}

# prepare_natsfree_apply NAME HOST SECRET INSTANCE: NAME, a Dispatch of the head's build with no NATS,
# on database dispatch at HOST with the login Secret SECRET (instance INSTANCE): dispatch.yaml
# rendered as dispatch-rank is, under NAME (its Deployment, its Services and its role label, so
# neither the copy's Services nor the sampler select its pod), without the GitHub fake's block (the
# App's settings, and the merge window's, which a server without NATS refuses at boot), applied at 0
# replicas with the run's --dispatch-env; then DISPATCH_NATS_DISABLED=1 set on it and
# ENVOY_ACCOUNT_TOKEN_FILE taken off it. It then makes no NATS client, so it binds no durable, runs
# no outbox and publishes nothing, and its delivery sweep's resends through the copy's listener are
# refused for want of the token; its meaning_vectors fill and graph pass run as any server's.
prepare_natsfree_apply() {
  local name=$1 values=() text manifest
  text=$(manifest_values) || die "prepare: reading state.json's values for $name failed"
  mapfile -t values <<<"$text"
  manifest=$(RENDER_WITHOUT_GITHUB_FAKE=1 render_manifest "$MANIFESTS/dispatch.yaml" "DISPATCH_NAME=$name" "DISPATCH_SERVICE=$name" \
    "DISPATCH_ROLE=$name" "DSN_HOST=$2" "DSN_LOGIN_SECRET=$3" "DSN_INSTANCE=$4" "${values[@]}") ||
    die "prepare: rendering $name, a Dispatch with no NATS, from manifests/dispatch.yaml failed (above), so it was not applied"
  kube "${SSA[@]}" <<<"$manifest" >/dev/null || die "prepare: applying $name, a Dispatch with no NATS, failed"
  dispatch_env_set "$name"
  kube set env "deployment/$name" DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE- >/dev/null ||
    die "prepare: kubectl could not set DISPATCH_NATS_DISABLED=1 and take ENVOY_ACCOUNT_TOKEN_FILE off deployment $name, so it was not started"
}

# prepare_natsfree_delete NAME: the Deployment NAME and its Services NAME and NAME-pprof removed, once
# scaled to 0; guarded by the lock as delete_dispatch_rank is.
prepare_natsfree_delete() {
  scale_to "$1" 0
  copy_is_ours "the Dispatch $1" || die "prepare: refusing to delete $1 in $NS: the lock does not give this run that Deployment (above)"
  kube delete "deployment/$1" "service/$1" "service/$1-pprof" --ignore-not-found >/dev/null || die "prepare: deleting $1 (its Deployment and Services) failed"
}

# prepare_fill: the meaning_vectors fill on dispatch, before the drop, the 1x clone and the multiply,
# by dispatch-fill, a Dispatch with no NATS on the instance, behind the guard. The fill's row is read
# first: a fill paused for a backup, which only an operator resumes and on which a pass builds
# nothing, stops prepare before the server starts, naming it. Then the server, and the row read in a
# SQL pod every PREPARE_FILL_POLL_SECONDS until done, at most PREPARE_FILL_SECONDS; a fill paused
# meanwhile stops prepare too. The server's graph pass is not waited for: the drop removes what it
# built. The server is then stopped and deleted, so none runs while the graphs are dropped, the
# clone is made and the multiply runs. Timed as fill.
prepare_fill() {
  local started deadline log=$RUN_DIR/logs/prepare-fill.log
  copy_guard "prepare: the meaning_vectors fill" ", so no Dispatch was started; its message is above"
  started=$(utc_ms)
  sql_pod_up "prepare: the meaning_vectors fill"
  prepare_fill_read "$log"
  [ "$PREPARE_FILL_STATE" != paused ] || {
    restore_delete
    die "prepare: dispatch's meaning_vectors fill is paused (public.meaning_vectors_fill), as a migration leaves it until a backup, and only an operator resumes it; a paused fill fills nothing and its graphs build nothing, so no server was started"
  }
  note "prepare: filling meaning_vectors on dispatch through dispatch-fill, a Dispatch with no NATS, until public.meaning_vectors_fill is done"
  prepare_natsfree_apply "${P}dispatch-fill" "$(state .cloudsql.host)" "$(state .cloudsql.login_secret)" "$(state .cloudsql.instance)"
  scale_to "${P}dispatch-fill" 1
  deadline=$(($(now) + PREPARE_FILL_SECONDS))
  until [ "$PREPARE_FILL_STATE" = done ]; do
    (($(now) < deadline)) || {
      restore_delete
      die "prepare: dispatch's meaning_vectors fill was not done within $PREPARE_FILL_SECONDS s of dispatch-fill's start; its log says how far it got"
    }
    sleep "$PREPARE_FILL_POLL_SECONDS"
    prepare_fill_read "$log"
    [ "$PREPARE_FILL_STATE" != paused ] || {
      restore_delete
      die "prepare: dispatch's meaning_vectors fill was paused while dispatch-fill filled it (public.meaning_vectors_fill), so it would never be done"
    }
  done
  restore_delete
  prepare_natsfree_delete "${P}dispatch-fill"
  scratch_step fill "$started"
}

# prepare_fill_read LOG: the fill's row on dispatch (PREPARE_FILL_SQL) read in the SQL pod into
# PREPARE_FILL_STATE: done, paused or filling. Any other answer stops prepare, LOG holding psql's.
prepare_fill_read() {
  local rc=0
  PREPARE_FILL_STATE=$(sql_pod_psql 600 dispatch -c "$PREPARE_FILL_SQL" 2>>"$1") || rc=$?
  case $rc:$PREPARE_FILL_STATE in
    0:done | 0:paused | 0:filling) ;;
    *)
      restore_delete
      die "prepare: reading public.meaning_vectors_fill on dispatch ended with $rc ('$PREPARE_FILL_STATE'); $1 says why"
      ;;
  esac
}

# prepare_m1_clone NAME PART: the tool's clone of the instance NAME, PART-m1, after the fill and the
# drop, so it holds the instance at multiple 1 with no meaning graph; its full name, address and
# login Secret (NAME's login copied under the clone's name, so the runner's own login opens it too)
# from its instance line into PREPARE_M1, PREPARE_M1_ADDRESS and PREPARE_M1_SECRET, timed as
# clone-m1. The sweeper deletes it PREPARE_M1_HOURS on; prepare deletes it once its count is done,
# or when prepare fails (scratch_kept_exit).
prepare_m1_clone() {
  local started line
  started=$(utc_ms)
  scratch_sql_run clone "$1" "$2-m1" "$(hold_at $(($(now) + PREPARE_M1_HOURS * 3600)))"
  PREPARE_M1=$SCRATCH_SQL_NAME line=$RUN_DIR/instance-$SCRATCH_SQL_NAME.json
  PREPARE_M1_ADDRESS=$(jq -er '.address | strings' "$line") && PREPARE_M1_SECRET=$(jq -er '.secret | strings' "$line") ||
    die "prepare: reading the 1x clone $PREPARE_M1's address and login Secret from $line failed"
  scratch_step clone-m1 "$started"
}

# prepare_m1_build: the 1x reading on the clone, beside the copy's multiply, in prepare_run's
# subshell: the target guard on the clone's dispatch; dispatch-m1, a Dispatch with no NATS on the
# clone, and loadgen seed-finish -only meaning_vectors on it, which waits for the meaning_vectors
# work alone (the fill and the graphs at multiple 1) and refuses a paused fill at once, then the
# server deleted (graph-build-1x); loadgen hnsw-count -multiple 1 on the clone into hnsw-m1.json
# (hnsw-m1); and the clone deleted (delete-m1). Every runner script opens the clone through
# DSN_HOST and DSN_INSTANCE set ahead of the DSN prefix. Its steps' times go into
# prepare-m1-steps.json, which prepare_m1_join appends to prepare's.
prepare_m1_build() {
  local started at
  at="DSN_HOST=$PREPARE_M1_ADDRESS"$'\n'"DSN_INSTANCE=$PREPARE_M1"
  SCRATCH_STEPS='[]'
  copy_load_state
  runner_check "prepare: checking the copy target guard on the 1x clone $PREPARE_M1 in the runner (loadgen copy -check-target)" \
    "prepare: the copy target guard refused the 1x clone $PREPARE_M1" ", so no Dispatch was started on it; its message is above" \
    "$at"$'\n'"$(copy_script "" dispatch -check-target "")"
  started=$(utc_ms)
  prepare_natsfree_apply "${P}dispatch-m1" "$PREPARE_M1_ADDRESS" "$PREPARE_M1_SECRET" "$PREPARE_M1"
  scale_to "${P}dispatch-m1" 1
  note "prepare: building the meaning graphs at multiple 1 on the clone $PREPARE_M1 (dispatch-m1, then loadgen seed-finish -only meaning_vectors)"
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  copy_detached prepare-m1-seed-finish "$SEED_FINISH_JOB_SECONDS" "loadgen seed-finish -only meaning_vectors on the clone $PREPARE_M1" \
    "$(printf '# prepare-m1-seed-finish\n%s\n%s\n/work/loadgen seed-finish -pg-file "$f" -only meaning_vectors -timeout %s\n' "$at" "$COPY_DSN_ENV_PREFIX" "$SEED_FINISH_TIMEOUT")"
  prepare_natsfree_delete "${P}dispatch-m1"
  scratch_step graph-build-1x "$started"
  runner_exec mkdir -p "$COPY_DIR" || die "prepare: mkdir $COPY_DIR in the runner failed"
  started=$(utc_ms)
  prepare_hnsw_count "dispatch on the clone $PREPARE_M1" 1 "$COPY_DIR/hnsw-m1.json" "" "$at"
  scratch_step hnsw-m1 "$started"
  started=$(utc_ms)
  scratch_sql_run delete "$PREPARE_M1"
  : >"$RUN_DIR/prepare-m1.deleted" || die "prepare: recording the 1x clone's delete failed"
  scratch_step delete-m1 "$started"
  printf '%s\n' "$SCRATCH_STEPS" >"$RUN_DIR/prepare-m1-steps.json" || die "prepare: writing the 1x reading's step times failed"
}

# prepare_m1_exit: the 1x reading's trap in its subshell: on a failure, SIGUSR1 to prepare's shell
# ($$ there), whose prepare_m1_failed stops the copy's side at once.
prepare_m1_exit() {
  local rc=$?
  ((rc == 0)) || kill -USR1 "$$" 2>/dev/null || true
}

# prepare_m1_failed: prepare's SIGUSR1 trap: the 1x reading failed, so prepare stops, naming its
# message (prepare-m1.failed, its die); scratch_kept_exit deletes the clone.
prepare_m1_failed() {
  trap '' USR1
  die "prepare: the 1x reading on the clone $PREPARE_M1 failed: $(cat -- "$RUN_DIR/prepare-m1.failed" 2>/dev/null || echo 'its message is above'); prepare stops here"
}

# prepare_m1_join: the 1x reading waited for before the count at ten times, which compares with its
# hnsw-m1.json; its steps' times appended to prepare's.
prepare_m1_join() {
  local rc=0
  note "prepare: waiting for the 1x reading on the clone $PREPARE_M1 before the count at the multiple"
  wait "$PREPARE_M1_PID" || rc=$?
  trap '' USR1
  PREPARE_M1_PID=""
  ((rc == 0)) || die "prepare: the 1x reading on the clone $PREPARE_M1 failed (exit $rc): $(cat -- "$RUN_DIR/prepare-m1.failed" 2>/dev/null || echo 'its message is above')"
  # shellcheck disable=SC2016 # $m is jq's variable
  SCRATCH_STEPS=$(jq -c --slurpfile m "$RUN_DIR/prepare-m1-steps.json" '. + $m[0]' <<<"$SCRATCH_STEPS") ||
    die "prepare: reading the 1x reading's step times failed"
  PREPARE_M1=""
}

# PREPARE_GRAPHS_SQL: the meaning graphs on dispatch, each index named <partition>_hnsw on a
# partition of meaning_vectors.
PREPARE_GRAPHS_SQL="select ic.relname from pg_inherits inh join pg_class pc on pc.oid = inh.inhrelid join pg_index ix on ix.indrelid = pc.oid join pg_class ic on ic.oid = ix.indexrelid where inh.inhparent = 'public.meaning_vectors'::regclass and ic.relname = pc.relname || '_hnsw' order by 1"

# prepare_drop_meaning_graphs: every meaning graph the fill server's pass built (PREPARE_GRAPHS_SQL)
# dropped in a SQL pod behind the guard, before the 1x clone and the multiply, so the clone's server
# builds each at multiple 1 and copy's seed-finish builds each at the multiple. The list, its query
# and each drop go into prepare.json (meaning_graphs_dropped, PREPARE_GRAPH_DROP), timed as
# drop-meaning-graphs; a failure stops prepare.
prepare_drop_meaning_graphs() {
  local started log=$RUN_DIR/logs/prepare-drop-meaning-graphs.log names idx rc=0
  copy_guard "prepare: the drop of the meaning graphs" ", so nothing was dropped; its message is above"
  sql_pod_up "prepare: the drop of the meaning graphs"
  started=$(utc_ms)
  names=$(sql_pod_psql 600 dispatch -c "$PREPARE_GRAPHS_SQL" 2>>"$log") || rc=$?
  ((rc == 0)) || {
    restore_delete
    die "prepare: listing the meaning graphs on dispatch ended with $rc; $log says why"
  }
  for idx in $names; do
    [[ $idx =~ ^[a-z0-9_]+_hnsw$ ]] || {
      restore_delete
      die "prepare: '$idx' is no meaning graph's index name; nothing after it was dropped"
    }
    note "prepare: dropping the meaning graph $idx before the multiply"
    sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -c "drop index public.\"$idx\"" >>"$log" 2>&1 || rc=$?
    ((rc == 0)) || {
      restore_delete
      die "prepare: dropping the meaning graph $idx ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
  done
  restore_delete
  [ -n "$names" ] || note "prepare: dispatch holds no meaning graph to drop after the graph build"
  # shellcheck disable=SC2016,SC2086 # $q is jq's variable; names is one index name a word
  PREPARE_GRAPH_DROP=$(jq -cn --arg q "$PREPARE_GRAPHS_SQL" '{listed_by: $q, indexes: $ARGS.positional,
    sql: [$ARGS.positional[] | "drop index public.\"" + . + "\""]}' --args $names) || die "prepare: recording the drop of the meaning graphs failed"
  scratch_step drop-meaning-graphs "$started"
}

# scratch_step NAME STARTED [ENDED]: the step NAME's start and end (now by default) appended to
# SCRATCH_STEPS, the steps of prepare.json or derive.json.
scratch_step() {
  # shellcheck disable=SC2016 # $n, $a and $b are jq's variables
  SCRATCH_STEPS=$(jq -c --arg n "$1" --arg a "$2" --arg b "${3:-$(utc_ms)}" '. + [{step: $n, started_at: $a, ended_at: $b}]' <<<"$SCRATCH_STEPS") ||
    die "$CMD: recording the times of the step $1 failed"
}

# PREPARE_BEFORE_SCRIPT: the SQL pod's sh of prepare_before_multiply after RESTORE_PSQL, its $1 the
# staged file and $2 the application_name of the session that runs it. A second session reads the
# first table (ordinary or partitioned, outside the system schemas) on which that session holds a
# granted lock, then takes on it the lock every write takes (ROW EXCLUSIVE) with lock_timeout 1 s,
# in a transaction it rolls back. Its last line is "before-multiply-probe|TABLE|ANSWER|ERROR": the
# table ("" where the session held no lock on a table while it looked), and true where the lock
# timed out, false where it was taken, unknown with the error where it failed otherwise.
# shellcheck disable=SC2016 # expanded by the pod's sh
read -r -d '' PREPARE_BEFORE_SCRIPT <<'SCRIPT' || true
f=$1 app=$2 table="" blocks="" err=""
PGAPPNAME=$app pq -d dispatch -f "$f" >"$f.out" 2>&1 &
pid=$!
while kill -0 "$pid" 2>/dev/null; do
  table=$(pq -d dispatch -c "select l.relation::regclass from pg_locks l join pg_stat_activity a on a.pid = l.pid join pg_class c on c.oid = l.relation where a.application_name = '$app' and l.granted and c.relkind in ('r', 'p') and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace) order by l.relation limit 1" 2>/dev/null) || table=""
  if [ -n "$table" ]; then
    if err=$(pq -d dispatch -c "begin; set local lock_timeout = '1s'; lock table $table in row exclusive mode; rollback" 2>&1 >/dev/null); then
      blocks=false
    else
      case $err in *"lock timeout"*) blocks=true ;; *) blocks=unknown ;; esac
    fi
    break
  fi
  sleep 1
done
rc=0
wait "$pid" || rc=$?
cat "$f.out"
printf 'before-multiply-probe|%s|%s|%s\n' "$table" "$blocks" "$(printf %s "$err" | tr '\n' ' ')"
exit "$rc"
SCRIPT

# prepare_before_multiply FILE N: the Nth --before-multiply-sql FILE, staged as before-multiply-N.sql
# in a SQL pod, once on database dispatch (psql -v ON_ERROR_STOP=1 -f, in a session of its own) behind
# the run's target guard, timed as before-multiply-N, with whether it blocks writes
# (PREPARE_BEFORE_SCRIPT's second session) into PREPARE_BEFORE_WRITES: the step, the file, the table
# its session locked and blocks_writes, true where a write's lock on it timed out after 1 s, false
# where it was taken or the session held no lock on a table while the second session looked, null
# where the lock failed otherwise. Its output goes into the run's logs/sql-before-multiply-N.log and
# onto standard error; a failure stops prepare, naming psql's last lines.
prepare_before_multiply() {
  local file=$1 step=before-multiply-$2 what="prepare --before-multiply-sql" log out started ended probe="" table="" blocks="" err="" rc=0
  log=$RUN_DIR/logs/sql-$step.log
  copy_guard "$what" ", so the SQL did not run; its message is above"
  sql_pod_up "$what"
  if ! copy_is_ours "the SQL pod $RESTORE_POD" || ! kube cp "$file" "$RESTORE_POD:/work/$step.sql" -c restore >/dev/null; then
    restore_delete
    die "$what: copying $file into the SQL pod $RESTORE_POD failed"
  fi
  note "$what: psql -f $step.sql on database dispatch in the SQL pod $RESTORE_POD, beside a second session's write on a table it locks; log $log"
  started=$(utc_ms)
  copy_exec "$RESTORE_POD" restore "the SQL pod $RESTORE_POD" -t "$SQL_POD_PSQL_SECONDS" sh -c "$RESTORE_PSQL"$'\n'"$PREPARE_BEFORE_SCRIPT" sh \
    "/work/$step.sql" "loadtest-$step" </dev/null >"$log" 2>&1 || rc=$?
  ended=$(utc_ms)
  restore_delete
  probe=$(grep '^before-multiply-probe|' "$log" | tail -n1) || probe=""
  IFS='|' read -r _ table blocks err <<<"$probe"
  out=$(grep -v '^before-multiply-probe|' "$log") || out=""
  [ -z "$out" ] || note "$what: psql said: $(tr '\n' ' ' <<<"$out")"
  ((rc == 0)) || die "$what: psql -f $step.sql on database dispatch ended with $rc; $log says why: $(tail -n 3 <<<"$out" | tr '\n' ' ')"
  scratch_step "$step" "$started" "$ended"
  # shellcheck disable=SC2016 # $s, $f, $t, $b and $e are jq's variables
  PREPARE_BEFORE_WRITES=$(jq -c --arg s "$step" --arg f "${file##*/}" --arg t "$table" --arg b "$blocks" --arg e "$err" '. + [{step: $s, file: $f,
    table: (if $t == "" then null else $t end), blocks_writes: (if $b == "true" then true elif $b == "unknown" then null else false end),
    lock_error: (if $b == "unknown" then $e else null end)}]' <<<"$PREPARE_BEFORE_WRITES") ||
    die "$what: recording whether $step blocks writes failed"
  case $blocks in
    true) note "$what: $step blocks writes: a write's lock on $table waited past lock_timeout 1 s" ;;
    false) note "$what: $step does not block writes: a write's lock on $table was taken at once" ;;
    unknown) note "$what: a write's lock on $table during $step failed otherwise, so whether it blocks writes is not known: $err" ;;
    *) note "$what: $step held no lock on a table while the second session looked, so it blocked no write" ;;
  esac
}

# SCRATCH_SETTINGS_SQL and SCRATCH_EXTENSIONS_SQL: SHOW ALL's lines as name=setting (each name of
# pg_settings with current_setting, which SHOW prints), and each extension of the database as
# name=version.
SCRATCH_SETTINGS_SQL="select name || '=' || current_setting(name) from pg_settings"
SCRATCH_EXTENSIONS_SQL="select extname || '=' || extversion from pg_extension order by 1"

# scratch_track_io NAME: the scratch instance NAME's track_io_timing flag as the tool's last answer
# for it gives it (its instance line's databaseFlags, CLUSTER_ROOT/instances/instance-NAME.json, read
# before up); where that is not on, the tool's set of NAME --flag track_io_timing=on (the tool's set
# keeps the instance's other flags) and its answer read again. A flag still not on stops the command,
# naming it: the statements' read times and pg_stat_io's, which the judge reads, are zero without
# it. SCRATCH_TRACK_IO records {read, set, after} for prepare.json and shape.json (track_io_flag).
scratch_track_io() {
  local name=$1 file=$CLUSTER_ROOT/instances/instance-$1.json first after set=false
  first=$(jq -r '.databaseFlags.track_io_timing // "unset"' "$file") || die "$CMD: reading $name's flags from the tool's answer $file failed"
  after=$first
  if [ "$first" != on ]; then
    note "$CMD: the tool answers $name's track_io_timing flag $first, so the tool sets it on"
    scratch_sql_run set "$name" --flag track_io_timing=on
    set=true
    after=$(jq -r '.databaseFlags.track_io_timing // "unset"' "$file") || die "$CMD: reading $name's flags from the tool's answer $file failed"
  fi
  [ "$after" = on ] ||
    die "$CMD: the tool answers $name's track_io_timing flag $after$([ "$set" = false ] || echo " after its set of --flag track_io_timing=on"), not on: the statements' and pg_stat_io's read times the judge reads are zero without it"
  # shellcheck disable=SC2016 # $r, $s and $a are jq's variables
  SCRATCH_TRACK_IO=$(jq -cn --arg r "$first" --argjson s "$set" --arg a "$after" '{read: $r, set: $s, after: $a}') ||
    die "$CMD: recording $name's track_io_timing flag failed"
}

# scratch_settings: database dispatch's settings and extensions, read in a SQL pod into
# SCRATCH_SETTINGS for prepare.json and shape.json: the sha256 of SHOW ALL's name=setting lines in
# byte order (each line ending in a newline), their count, track_io_timing and each extension's
# name and version. A database that runs with track_io_timing off, though the instance's flag is on
# (scratch_track_io), stops the command, naming it.
scratch_settings() {
  local log=$RUN_DIR/logs/$CMD-settings.log lines exts track rc=0
  sql_pod_up "$CMD: the database's settings"
  lines=$(sql_pod_psql 600 dispatch -c "$SCRATCH_SETTINGS_SQL" 2>>"$log") && exts=$(sql_pod_psql 600 dispatch -c "$SCRATCH_EXTENSIONS_SQL" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [ -n "$lines" ] || die "$CMD: reading database dispatch's settings (SHOW ALL) and extensions ended with $rc; $log says why"
  lines=$(LC_ALL=C sort <<<"$lines")
  track=$(sed -n 's/^track_io_timing=//p' <<<"$lines")
  [ "$track" = on ] ||
    die "$CMD: database dispatch runs with track_io_timing ${track:-unset}, not on, though the tool answers the instance's flag on: the statements' and pg_stat_io's read times the judge reads are zero without it"
  # shellcheck disable=SC2016 # $s, $n, $t and $e are jq's variables
  SCRATCH_SETTINGS=$(jq -cn --arg s "$(printf '%s\n' "$lines" | sha256sum | cut -d' ' -f1)" --argjson n "$(wc -l <<<"$lines")" --arg t "$track" --arg e "$exts" \
    '{show_all_sha256: $s, show_all_settings: $n, track_io_timing: $t,
      extensions: [$e | split("\n")[] | select(. != "") | {name: sub("=.*$"; ""), version: sub("^[^=]*="; "")}]}') ||
    die "$CMD: recording database dispatch's settings failed"
  note "$CMD: database dispatch's SHOW ALL has sha256 $(jq -r .show_all_sha256 <<<"$SCRATCH_SETTINGS"), track_io_timing on, and the extensions $(jq -r '[.extensions[] | "\(.name) \(.version)"] | join(", ")' <<<"$SCRATCH_SETTINGS")"
}

# prepare_seed_finish_steps: the parts of the copy's seed-finish as steps of their own, each from the
# copy's Dispatch's start on the multiplied copy (COPY_DISPATCH_STARTED), which begins the work, to
# the time of the line after seed-finish's wait for it in its log (copy-seed-finish.log), when it
# read the work settled: graph-build-sized (meaning_vectors: each partition's graph at the
# multiple), search-items-rebuild (search_items_fill) and word-counts (the term statistics totals,
# search_term_totals). A work whose wait the log does not hold (a build without it) has no step.
prepare_seed_finish_steps() {
  local log=$RUN_DIR/logs/copy-seed-finish.log kv step at
  for kv in "graph-build-sized|waiting for Dispatch's meaning_vectors:" "search-items-rebuild|waiting for Dispatch's search_items_fill:" \
    "word-counts|waiting for Dispatch's term statistics refresh"; do
    step=${kv%%|*}
    at=$(awk -v l="${kv#*|}" 'found && $1 ~ /^[0-9][0-9][0-9][0-9]\/[0-9][0-9]\/[0-9][0-9]$/ {
      print substr($1, 1, 4) "-" substr($1, 6, 2) "-" substr($1, 9, 2) "T" substr($2, 1, 12) "Z"; exit }
      index($0, l) { found = 1 }' "$log" 2>/dev/null) || at=""
    if [ -n "$at" ]; then
      scratch_step "$step" "$COPY_DISPATCH_STARTED" "$at"
    else
      note "prepare: $log holds no settled read of the copy's $step, so prepare.json has no step of it"
    fi
  done
}

# go_duration_seconds D: a Go duration as time.Duration's String writes it (1h2m3.5s, 850ms,
# 12.3µs), in seconds; one of another form fails.
go_duration_seconds() {
  LC_ALL=C awk -v d="$1" 'BEGIN {
    if (d == "") exit 1
    while (d != "") {
      if (!match(d, /^[0-9]+(\.[0-9]+)?/)) exit 1
      n = substr(d, 1, RLENGTH) + 0
      d = substr(d, RLENGTH + 1)
      if (sub(/^h/, "", d)) s += n * 3600
      else if (sub(/^ms/, "", d)) s += n / 1000
      else if (sub(/^(us|µs|μs)/, "", d)) s += n / 1000000
      else if (sub(/^ns/, "", d)) s += n / 1000000000
      else if (sub(/^m/, "", d)) s += n * 60
      else if (sub(/^s/, "", d)) s += n
      else exit 1
    }
    printf "%.3f\n", s
  }'
}

# PREPARE_GRAPH_BUILT_LINE: the message of the line Dispatch's createMeaningVectorIndex logs once it
# has built a meaning graph, with its index= and took= (a Go duration).
PREPARE_GRAPH_BUILT_LINE='msg="dispatch: built a meaning vector index"'

# prepare_largest_graph: the build time of the largest meaning graph at the multiple into
# PREPARE_LARGEST_GRAPH: the meaning graph of the most bytes in hnsw-m10.json (its indexes with
# meaning true), its bytes, and the took= in seconds of the copy's Dispatch pods' line
# PREPARE_GRAPH_BUILT_LINE whose index= names it, read from each pod's log since its start on the
# multiplied copy, before whose start the graphs were dropped. Where no such line names it,
# PREPARE_LARGEST_GRAPH is null and PREPARE_LARGEST_GRAPH_NOTE says why.
prepare_largest_graph() {
  local counts index="" bytes="" pods pod log took="" s
  PREPARE_LARGEST_GRAPH=null PREPARE_LARGEST_GRAPH_NOTE=""
  counts=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/hnsw-m10.json") ||
    die "prepare: reading $COPY_DIR/hnsw-m10.json in the runner failed"
  read -r index bytes < <(jq -r '[.indexes[]? | select(.meaning)] | max_by(.bytes) // empty | "\(.name | sub("^.*[.]"; "")) \(.bytes)"' <<<"$counts") || :
  if [ -z "$index" ]; then
    PREPARE_LARGEST_GRAPH_NOTE="hnsw-m10.json counts no meaning graph at the multiple"
  else
    pods=$(replay_dispatch_pods) || die "prepare: listing the copy's Dispatch pods to read their meaning graphs' build lines failed"
    for pod in $pods; do
      log=$RUN_DIR/logs/graph-builds-$pod.log
      kube_read logs "$pod" -c envoy-dispatch >"$log.all" 2>&1 || die "prepare: reading the log of the copy's Dispatch pod $pod failed; $log.all holds what kubectl said"
      grep -F "$PREPARE_GRAPH_BUILT_LINE" "$log.all" >"$log" || :
      rm -f -- "$log.all"
      took=$(awk -v i="index=$index" '{ hit = 0; t = ""; for (f = 1; f <= NF; f++) { if ($f == i) hit = 1; if ($f ~ /^took=/) t = substr($f, 6) } }
        hit && t != "" { print t; exit }' "$log")
      [ -z "$took" ] || break
    done
    if [ -z "$took" ]; then
      PREPARE_LARGEST_GRAPH_NOTE="no line '$PREPARE_GRAPH_BUILT_LINE' of the copy's Dispatch pods ($(tr '\n' ' ' <<<"$pods" | sed 's/ $//')) names index=$index, the largest meaning graph at the multiple: a build that logs no such line, or a pod that restarted after the build"
    elif ! s=$(go_duration_seconds "$took"); then
      PREPARE_LARGEST_GRAPH_NOTE="the line that names index=$index gives took=$took, which is no Go duration"
    else
      # shellcheck disable=SC2016 # $i, $b and $s are jq's variables
      PREPARE_LARGEST_GRAPH=$(jq -cn --arg i "$index" --argjson b "$bytes" --argjson s "$s" '{index: $i, bytes: $b, build_took_s: $s}') ||
        die "prepare: recording the largest meaning graph's build time failed"
      note "prepare: the largest meaning graph at the multiple, $index of $bytes bytes, took $took to build"
    fi
  fi
  [ -z "$PREPARE_LARGEST_GRAPH_NOTE" ] || note "prepare: the largest meaning graph's build time is not recorded: $PREPARE_LARGEST_GRAPH_NOTE"
}

# prepare_databases: the instance's databases (pg_database's datname, in order), read in a SQL pod
# before the neighbour seed makes any, into PREPARE_DATABASES, timed as databases: what the copy
# holds beside the system databases.
prepare_databases() {
  local log=$RUN_DIR/logs/prepare-databases.log names started rc=0
  started=$(utc_ms)
  sql_pod_up "prepare: the instance's databases"
  names=$(sql_pod_psql 600 dispatch -c "select datname from pg_database order by 1" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [ -n "$names" ] || die "prepare: listing the instance's databases (pg_database) ended with $rc; $log says why"
  # shellcheck disable=SC2086 # names is one database name a word
  PREPARE_DATABASES=$(jq -cn '$ARGS.positional' --args $names) || die "prepare: recording the instance's databases failed"
  scratch_step databases "$started"
}

# prepare_hnsw_count WHERE MULTIPLE OUT [COMPARE [AT]]: loadgen hnsw-count in the runner, on
# database dispatch (its DSN composed there, COPY_DSN_ENV_PREFIX, at the host AT's lines set, the
# 1x clone's, or else the instance's), of each HNSW index of embeddings and of meaning_vectors'
# partitions at MULTIPLE, into OUT; WHERE names that database in the notes. With COMPARE (the count
# at multiple 1) it refuses an index whose bytes or distinct indexed values are below 0.9 times the
# multiples' ratio times that count, naming it, and prepare stops before the freeze: such a copy is
# no copy at ten times.
prepare_hnsw_count() {
  local where=$1 multiple=$2 out=$3 compare=${4:-} at=${5:-} script output rc=0
  [ -z "$at" ] || at+=$'\n'
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  script=$(printf '# hnsw-count\nDSN_DBNAME=dispatch\n%s%s\n/work/loadgen hnsw-count -pg-file "$f" -multiple %s -out %s%s\n' \
    "$at" "$COPY_DSN_ENV_PREFIX" "$multiple" "$out" "${compare:+ -compare $compare}")
  note "prepare: counting each HNSW index of embeddings and of meaning_vectors' partitions on $where at multiple $multiple (loadgen hnsw-count${compare:+ -compare})"
  output=$(runner_exec -t 7200 sh -c "$script" sh 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  ((rc == 0)) && return 0
  [ -z "$compare" ] ||
    die "prepare: the copy at multiple $multiple is no copy at ten times: loadgen hnsw-count -compare refused it (exit $rc), naming each index above; nothing was frozen"
  die "prepare: loadgen hnsw-count on $where at multiple $multiple ended with $rc (above)"
}

# neighbour_seed_files: --neighbour-profile FILE (loadgen neighbour-profile's) and --neighbour-schema
# FILE (loadgen neighbour-schema's), which loadgen neighbour-seed reads together: each a file, and
# each refused without the other.
neighbour_seed_files() {
  if [ -n "${OPT[neighbour-profile]:-}" ]; then
    [ -f "${OPT[neighbour-profile]}" ] ||
      die "$CMD: --neighbour-profile '${OPT[neighbour-profile]}' is not a file: the profile loadgen neighbour-profile wrote, which loadgen neighbour-seed makes the neighbour databases from"
    [ -n "${OPT[neighbour-schema]:-}" ] ||
      die "$CMD: --neighbour-profile needs --neighbour-schema FILE: the schemas loadgen neighbour-schema wrote, which loadgen neighbour-seed makes the neighbour databases' tables from"
    [ -f "${OPT[neighbour-schema]}" ] || die "$CMD: --neighbour-schema '${OPT[neighbour-schema]}' is not a file: the schemas loadgen neighbour-schema wrote"
  elif [ -n "${OPT[neighbour-schema]:-}" ]; then
    die "$CMD: --neighbour-schema belongs to --neighbour-profile: loadgen neighbour-seed reads both"
  fi
}

# neighbour_seed NAME DBNAME DIR: loadgen neighbour-seed in the runner on instance NAME (the DSN of
# its database DBNAME composed there, COPY_DSN_ENV_PREFIX) from --neighbour-profile and
# --neighbour-schema, both staged in the runner's DIR, into DIR/neighbour-seed.json: the test-owned
# databases loadtest_neighbour_* the neighbour load runs on, which prepare's copy and so each of its
# clones holds, and calibrate's instance alone. Timed into SCRATCH_STEPS; a failure stops the command
# there, before prepare's freeze.
neighbour_seed() {
  local name=$1 db=$2 dir=$3 started script output rc=0
  runner_put "${OPT[neighbour-profile]}" "$dir/neighbour-profile.json"
  runner_put "${OPT[neighbour-schema]}" "$dir/neighbour-schema.json"
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  script=$(printf '# neighbour-seed\nDSN_DBNAME=%s\n%s\n/work/loadgen neighbour-seed -dsn-file "$f" -profile %s -schema %s -instance %s -prod-address %s -instance-prefix %s -out %s\n' \
    "$db" "$COPY_DSN_ENV_PREFIX" "$dir/neighbour-profile.json" "$dir/neighbour-schema.json" "$name" "$(state .cloudsql.prod_address)" "$SCRATCH_PREFIX" "$dir/neighbour-seed.json")
  note "$CMD: making the neighbour load's test-owned databases on instance $name (loadgen neighbour-seed)"
  started=$(utc_ms)
  output=$(runner_exec -t 7200 sh -c "$script" sh 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  ((rc == 0)) || die "$CMD: loadgen neighbour-seed on instance $name ended with $rc (above)"
  scratch_step neighbour-seed "$started"
}

# scratch_freeze: VACUUM (FREEZE, ANALYZE) and then CHECKPOINT on database dispatch in a SQL pod,
# each timed into SCRATCH_STEPS, so each clone starts from frozen tuples, fresh statistics and a
# clean checkpoint; then the copy server's now() into SCRATCH_FROZEN_AT (RFC 3339, UTC, ms) and
# database dispatch's size into SCRATCH_SIZE. Each failure stops the command.
scratch_freeze() {
  local started log=$RUN_DIR/logs/$CMD-freeze.log rc=0 sql
  sql_pod_up "$CMD: the freeze"
  for sql in 'VACUUM (FREEZE, ANALYZE)' CHECKPOINT; do
    note "$CMD: $sql on database dispatch in the SQL pod $RESTORE_POD; log $log"
    started=$(utc_ms)
    sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -c "$sql" >>"$log" 2>&1 || rc=$?
    ((rc == 0)) || {
      restore_delete
      die "$CMD: $sql on database dispatch ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
    if [ "$sql" = CHECKPOINT ]; then scratch_step checkpoint "$started"; else scratch_step vacuum "$started"; fi
  done
  # The server's own clock, not this pod's: the recall check counts only rows embedded before it.
  SCRATCH_FROZEN_AT=$(sql_pod_psql 600 dispatch -c "select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"')" 2>>"$log") || rc=$?
  ((rc == 0)) && [[ $SCRATCH_FROZEN_AT =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$ ]] || {
    restore_delete
    die "$CMD: reading the copy server's now() after the freeze failed ('$SCRATCH_FROZEN_AT'); $log says why"
  }
  SCRATCH_SIZE=$(sql_pod_psql 600 dispatch -c "select pg_database_size('dispatch')" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [[ $SCRATCH_SIZE =~ ^[0-9]+$ ]] || die "$CMD: reading database dispatch's size failed ('$SCRATCH_SIZE'); $log says why"
}

# prepare_ready: copy.json's ready_at in the runner written once, by loadgen copy -mark-ready behind
# the copy's guard, as frozen_at (SCRATCH_FROZEN_AT): the copy's build ends at the freeze, after its
# ranking (which left ready_at unwritten, COPY_DEFER_READY), the count at its multiple and the
# neighbour databases. frozen_at itself, not a later read of a clock, so that prepare.json, copy.json
# and every run timed from the copy name one ready time. A refused or failed write stops prepare.
prepare_ready() {
  local output rc=0
  note "prepare: the copy is ready at its freeze, $SCRATCH_FROZEN_AT (loadgen copy -mark-ready)"
  output=$(runner_exec -t 600 sh -c "$(copy_script mark-ready dispatch "-mark-ready $SCRATCH_FROZEN_AT" "-out $COPY_DIR")" sh 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  ((rc == 0)) || die "prepare: loadgen copy -mark-ready $SCRATCH_FROZEN_AT ended with $rc (above), so copy.json names no ready time"
}

# prepare_ship: prepare.json (the instance as the tool described it, whose name is the prepared
# copy's; the dump's snapshot, null for a seed, which seed names instead: its manifest's name, its
# dump's SHA-256, its issue and its fixture preparation (PREPARE_SEED_FIXTURE); each step's start and end; frozen_at, the copy server's now() once
# the freeze's checkpoint ended (SCRATCH_FROZEN_AT); the mark (PREPARE_MARK), the guard's sha256 and
# its end before and after the mark; the database's size, the meaning graphs dropped, the
# run's --dispatch-env and the restore's start; the restored size against the disk (PREPARE_DISK); whether
# each --before-multiply-sql blocks writes (PREPARE_BEFORE_WRITES); the settings and extensions
# (SCRATCH_SETTINGS) and the instance's track_io_timing flag as the tool answered it, set where it
# was not on (SCRATCH_TRACK_IO); the largest meaning graph's build time, or null and why; and the instance's
# databases before the neighbour seed), then loadgen job-files of instance.json, copy.json (its
# ready_at frozen_at, prepare_ready), the census and the rankings, the two HNSW counts, prepare.json
# and, with --neighbour-profile, neighbour-seed.json, from the runner's copy step directory to the
# Job's log.
prepare_ship() {
  local files=(instance.json copy.json hnsw-m1.json hnsw-m10.json prepare.json)
  [ -z "${OPT[neighbour-profile]:-}" ] || files+=(neighbour-seed.json)
  # shellcheck disable=SC2016 # $i, $s, $seed, $fx, $steps, $fz, $mark, $gs, $gb, $ga, $z, $g, $e, $r, $t, $disk, $before, $set, $tio, $lg, $lgn and $dbs are jq's variables
  jq -n --slurpfile i "$RUN_DIR/instance.json" --arg s "$(state .restore.snapshot)" --argjson steps "$SCRATCH_STEPS" --argjson z "$SCRATCH_SIZE" \
    --argjson seed "$(state '.restore | if .kind == "seed" then {manifest: .seed_manifest, dump_sha256: .seed_dump_sha256, issue: .seed_issue} else null end')" \
    --argjson fx "${PREPARE_SEED_FIXTURE:-null}" \
    --argjson g "$PREPARE_GRAPH_DROP" --argjson e "$(jq -c '.dispatch_env // {}' "$STATE")" --arg r "$(state .restore.build_started_at)" --arg t "$PREPARE_GRAPH_BUILD_TIMEOUT" \
    --argjson disk "$PREPARE_DISK" --argjson before "$PREPARE_BEFORE_WRITES" --argjson set "$SCRATCH_SETTINGS" --argjson tio "$SCRATCH_TRACK_IO" \
    --argjson lg "$PREPARE_LARGEST_GRAPH" --arg lgn "$PREPARE_LARGEST_GRAPH_NOTE" --argjson dbs "$PREPARE_DATABASES" --arg fz "$SCRATCH_FROZEN_AT" \
    --argjson mark "$PREPARE_MARK" --arg gs "$(sha256sum <"${OPT[guard-sql]}" | cut -d' ' -f1)" --arg gb "$PREPARE_GUARD_BEFORE" --arg ga "$PREPARE_GUARD_AFTER" \
    '{instance: $i[0], snapshot: (if $seed == null then $s else null end), seed: (if $seed == null then null else $seed + {fixture_preparation: $fx} end),
      steps: $steps, frozen_at: $fz, mark: $mark, guard_sha256: $gs, guard_before: $gb, guard_after: $ga,
      database_size_bytes: $z, meaning_graphs_dropped: $g, dispatch_env: $e, build_started_at: $r, graph_build_timeout: $t,
      disk: $disk, before_multiply: $before, settings: $set, track_io_flag: $tio, largest_graph: $lg, largest_graph_note: (if $lgn == "" then null else $lgn end),
      databases_before_neighbours: $dbs}' >"$RUN_DIR/prepare.json" ||
    die "prepare: writing $RUN_DIR/prepare.json failed"
  runner_put "$RUN_DIR/instance.json" "$COPY_DIR/instance.json"
  runner_put "$RUN_DIR/prepare.json" "$COPY_DIR/prepare.json"
  note "prepare: writing ${files[*]}, the census and the rankings to the Job's log (loadgen job-files)"
  # shellcheck disable=SC2016 # $1 and $@ are the runner's sh's
  runner_exec sh -c "cd $COPY_DIR || exit 1; "'run=$1; shift; exec /work/loadgen job-files -step . -run "$run" "$@" $(ls census-*.md rank-*.json 2>/dev/null)' sh \
    "${RUN_NAME:-$RUN}" "${files[@]}" ||
    die "prepare: loadgen job-files failed; the prepared copy's records did not reach the Job's log"
}

# scratch_kept_exit: the trap of prepare and derive, each of which keeps the instance it makes
# (SCRATCH_KEPT, holding SCRATCH_KEPT_WHAT until SCRATCH_KEPT_UNTIL): up's checker scratch removed;
# prepare's 1x reading ended where it still runs; any exit after up took the lock runs down; then
# prepare's 1x clone deleted where its reading did not delete it; the instance stays either way,
# named with its delete command where the command failed.
scratch_kept_exit() {
  local rc=$?
  trap - EXIT
  trap '' USR1
  checker_tmp_remove
  if [ -n "$PREPARE_M1_PID" ]; then
    kill "$PREPARE_M1_PID" 2>/dev/null || true
    wait "$PREPARE_M1_PID" 2>/dev/null || true
  fi
  if [ -n "${RUN_TAKEN:-}" ]; then
    note "$CMD: exiting with status $rc; tearing run $RUN down"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "$CMD: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  fi
  if [ -n "$PREPARE_M1" ] && [ ! -e "$RUN_DIR/prepare-m1.deleted" ]; then
    note "$CMD: deleting the 1x clone $PREPARE_M1"
    isolated scratch_sql_run delete "$PREPARE_M1"
    ((ISOLATED_RC == 0)) ||
      note "$CMD: deleting the 1x clone $PREPARE_M1 failed; the sweeper deletes it at its DELETE_AFTER, or delete it with a Job (cluster.sh run-job) of: $(scratch_delete_command "$PREPARE_M1")"
  fi
  if [ -n "$SCRATCH_KEPT" ]; then
    if ((rc == 0)); then
      note "$CMD: the instance $SCRATCH_KEPT holds $SCRATCH_KEPT_WHAT until $SCRATCH_KEPT_UNTIL, when the deployment's sweeper deletes it; shape and derive clone it (--prepared $SCRATCH_KEPT) before then"
    else
      note "$CMD: exiting with status $rc; the instance $SCRATCH_KEPT is left for a person to read; delete it with a Job (cluster.sh run-job) of: $(scratch_delete_command "$SCRATCH_KEPT")"
    fi
  fi
  exit "$rc"
}

# scratch_clone_opts CMD PREPARED PART DELETE_AFTER: the clone CMD makes: --prepared (the full name
# of the instance it clones), --instance-part (the part of the clone's name, which the tool
# completes) and --delete-after, each required, and SHAPE_ARGS, which the tool's set takes; each
# refusal names CMD and what it refuses.
scratch_clone_opts() {
  local cmd=$1 prepared=$2 part=$3 delete_after=$4
  [ -n "$prepared" ] || die "$cmd: --prepared NAME is required: the full name of the prepared (or derived) copy's instance the run clones"
  [ -n "$part" ] ||
    die "$cmd: --instance-part PART is required: the part of the clone's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  [ -n "$delete_after" ] ||
    die "$cmd: --delete-after <time> is required: when the deployment's sweeper deletes the clone (UTC YYYY-MM-DDTHH:MM:SSZ, at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead)"
  scratch_sql_check "$cmd" clone "$prepared" "$part" "$delete_after"
  ((${#SHAPE_ARGS[@]} == 0)) || scratch_shape_check "$cmd" set "${SHAPE_ARGS[@]}"
}

# derive: a derived copy, the tool's clone of a prepared (or derived) copy changed once and kept for
# shape runs to clone, as one Job (derive_run).
cmd_derive() {
  scratch_shape_split "$@"
  # derive replays nothing, so up's --mix is no flag of it.
  local up_flags=" $UP_VALUE_FLAGS "
  parse "${up_flags/ mix / } prepared instance-part delete-after tool-configmap tool-key scratch-sql-image shapes" "$UP_BOOLEAN_FLAGS" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  local prepared=${OPT[prepared]:-} part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-}
  scratch_target_opts derive
  scratch_tool_opts derive
  scratch_clone_opts derive "$prepared" "$part" "$delete_after"
  [[ ${OPT[shapes]:-} =~ ^[a-z0-9][-a-z0-9]*(,[a-z0-9][-a-z0-9]*)*$ ]] ||
    die "derive: --shapes NAME[,NAME...] is required: the shapes the derived copy serves, each of lower-case letters, digits and '-', which derive.json records for the campaign's move route"
  [ -z "$(tr , '\n' <<<"${OPT[shapes]}" | sort | uniq -d)" ] || die "derive: --shapes '${OPT[shapes]}' names a shape twice"
  scratch_free derive
  HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI HUB_CLAIM_WHY="; derive replays no load, so each hub claim is the floor"
  RUN="" RUN_TAKEN="" SCRATCH_KEPT="" SCRATCH_KEPT_UNTIL=$delete_after SCRATCH_KEPT_WHAT="the copy derived from $prepared"
  trap scratch_kept_exit EXIT
  exit_on_signal
  derive_run "$prepared" "$part" "$delete_after"
}

# derive_run PREPARED PART DELETE_AFTER: derive's steps, each timed into SCRATCH_STEPS: the tool's
# clone of PREPARED into an instance named from PART (its full name and login Secret from the
# tool's instance line) and, given SHAPE flags, its set (instance.json is the tool's last answer);
# up on the clone's address and login Secret, behind up's target guard; the dump's snapshot the
# clone holds (derive_snapshot); the freeze (scratch_freeze); derive.json and job-files
# (derive_ship); and down. The instance stays (scratch_kept_exit).
derive_run() {
  local prepared=$1 part=$2 delete_after=$3 name started
  SCRATCH_STEPS='[]'
  started=$(utc_ms)
  scratch_sql_run clone "$prepared" "$part" "$delete_after"
  name=$SCRATCH_SQL_NAME SCRATCH_KEPT=$SCRATCH_SQL_NAME
  scratch_step clone "$started"
  if ((${#SHAPE_ARGS[@]} > 0)); then
    started=$(utc_ms)
    scratch_sql_run set "$name" "${SHAPE_ARGS[@]}"
    scratch_step set "$started"
  fi
  started=$(utc_ms)
  scratch_up "$name"
  scratch_step up "$started"
  derive_snapshot
  scratch_freeze
  derive_ship "$prepared"
  down_run
  RUN_TAKEN=""
}

# derive_snapshot: the snapshot of the dump the clone holds, the snapshot_time of the restore's record
# (loadtest_restore.source) that the prepared copy's restore wrote and every clone carries, read in a
# SQL pod into DERIVE_SNAPSHOT; a clone with no such record stops derive.
derive_snapshot() {
  local log=$RUN_DIR/logs/derive-snapshot.log rc=0
  sql_pod_up "derive: the dump's snapshot"
  DERIVE_SNAPSHOT=$(sql_pod_psql 600 dispatch -c "select record->>'snapshot_time' from loadtest_restore.source" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [[ $DERIVE_SNAPSHOT =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T ]] ||
    die "derive: reading the dump's snapshot from the clone's loadtest_restore.source ended with $rc ('$DERIVE_SNAPSHOT'); $log says why"
}

# derive_ship PREPARED: derive.json (the instance cloned, the clone as the tool last described it,
# each step's start and end, the database's size, and for the campaign's move route the dump's
# snapshot, finished_at (the end of the freeze's checkpoint), frozen_at (the copy server's now()
# once that checkpoint ended, SCRATCH_FROZEN_AT), the clone's disk type and --shapes, the shapes it
# serves), then loadgen job-files of instance.json and derive.json from the runner's step directory
# derive to the Job's log.
derive_ship() {
  # shellcheck disable=SC2016 # $p, $i, $steps, $z, $d, $fz and $sh are jq's variables
  jq -n --arg p "$1" --slurpfile i "$RUN_DIR/instance.json" --argjson steps "$SCRATCH_STEPS" --argjson z "$SCRATCH_SIZE" \
    --arg d "$DERIVE_SNAPSHOT" --arg fz "$SCRATCH_FROZEN_AT" --arg sh "${OPT[shapes]}" \
    '{prepared: $p, instance: $i[0], steps: $steps, database_size_bytes: $z, dump_snapshot: $d,
      finished_at: ([$steps[] | select(.step == "checkpoint")] | last | .ended_at), frozen_at: $fz, disk_type: $i[0].dataDiskType,
      shapes: ($sh | split(","))}' \
    >"$RUN_DIR/derive.json" || die "derive: writing $RUN_DIR/derive.json failed"
  runner_exec mkdir -p /work/steps/derive || die "derive: mkdir /work/steps/derive in the runner failed"
  runner_put "$RUN_DIR/instance.json" /work/steps/derive/instance.json
  runner_put "$RUN_DIR/derive.json" /work/steps/derive/derive.json
  note "derive: writing instance.json and derive.json to the Job's log (loadgen job-files)"
  step_job_files derive instance.json derive.json
}

# neighbour_conns_opt: the neighbour load's connections to each test-owned database,
# --neighbour-conns (default NEIGHBOUR_CONNS_DEFAULT), into REPLAY_NEIGHBOUR_CONNS.
neighbour_conns_opt() {
  REPLAY_NEIGHBOUR_CONNS=${OPT[neighbour-conns]:-$NEIGHBOUR_CONNS_DEFAULT}
  [[ $REPLAY_NEIGHBOUR_CONNS =~ ^[1-9][0-9]{0,3}$ ]] ||
    die "$CMD: --neighbour-conns '$REPLAY_NEIGHBOUR_CONNS' is not a whole number above 0: the neighbour load's connections to each test-owned database"
}

# calibrate: the neighbour load's calibration alone on a scratch instance of its own, as one Job
# (calibrate_run).
cmd_calibrate() {
  # calibrate replays nothing, so up's --mix is no flag of it.
  local up_flags=" $UP_VALUE_FLAGS " part delete_after tier warmup
  parse "${up_flags/ mix / } instance-part delete-after tier tool-configmap tool-key scratch-sql-image neighbour-profile neighbour-schema profile-wait warmup neighbour-conns" \
    "$UP_BOOLEAN_FLAGS keep-instance" "$@"
  positional 0 "no positional arguments"
  part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-} tier=${OPT[tier]:-}
  scratch_target_opts calibrate
  scratch_tool_opts calibrate
  [ -n "${OPT[neighbour-profile]:-}" ] ||
    die "calibrate: --neighbour-profile FILE is required: the profile loadgen neighbour-profile wrote, which loadgen neighbour-seed makes the neighbour databases from and the writes run on"
  neighbour_seed_files
  [ -n "$tier" ] || die "calibrate: --tier TIER is required: the tier of production's series the load is measured on,$CALIBRATE_TIERS"
  [[ $CALIBRATE_TIERS == *" $tier "* ]] ||
    die "calibrate: --tier '$tier' is not one of production's series (32, 48, 64 or 96 vCPUs at 6,656 MiB each):$CALIBRATE_TIERS"
  [ -n "$part" ] ||
    die "calibrate: --instance-part PART is required: the part of the new scratch instance's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  [ -n "$delete_after" ] ||
    die "calibrate: --delete-after <time> is required: when the deployment's sweeper deletes the instance (UTC YYYY-MM-DDTHH:MM:SSZ, at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead)"
  [ -n "${OPT[profile-wait]:-}" ] ||
    die "calibrate: --profile-wait D is required: the longest the run waits after the writes for the profile the issue pod makes again with their work"
  valid duration "${OPT[profile-wait]}" || die "calibrate: --profile-wait '${OPT[profile-wait]}' is not a whole number of s, m or h"
  CALIBRATE_PROFILE_WAIT_S=$(duration_seconds "${OPT[profile-wait]}")
  # The shared runs' neighbour load warms up for their replay's warm-up, at least this long.
  warmup=${OPT[warmup]:-${SHAPE_WARMUP_MIN_SECONDS}s}
  valid duration "$warmup" || die "calibrate: --warmup '$warmup' is not a whole number of s, m or h: each drive's warm-up before its hour"
  CALIBRATE_WARMUP_S=$(duration_seconds "$warmup")
  CALIBRATE_DURATION_S=$((CALIBRATE_WARMUP_S + 3600 + NEIGHBOUR_AFTER_SECONDS))
  neighbour_conns_opt
  calibrate_disk
  CALIBRATE_SHAPE=(--tier "$tier" --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb "$CALIBRATE_STORAGE_GB" --flag track_io_timing=on)
  scratch_sql_check calibrate create "$part" "$delete_after" "${CALIBRATE_SHAPE[@]}"
  scratch_free calibrate
  OPT[db-empty]=1
  HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI HUB_CLAIM_WHY="; calibrate replays no load, so each hub claim is the floor"
  RUN="" RUN_TAKEN="" SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="the instance" SCRATCH_DELETE_AFTER=$delete_after
  trap scratch_delete_exit EXIT
  exit_on_signal
  calibrate_run "$part" "$delete_after" "$tier"
}

# calibrate_disk: the neighbour databases' measured sizes, the sum of the bytes of every relation of
# --neighbour-profile, into CALIBRATE_RELATIONS_BYTES, and the PD-SSD that holds them with 30% free
# (PG_CLAIM_FILL), in whole GiB as the tool's --storage-gb takes it, into CALIBRATE_STORAGE_GB. A
# profile that holds no size is refused.
calibrate_disk() {
  CALIBRATE_RELATIONS_BYTES=$(jq -r '[.databases[]?.relations[]?.bytes // 0] | add // 0' "${OPT[neighbour-profile]}") &&
    [[ $CALIBRATE_RELATIONS_BYTES =~ ^[0-9]+$ ]] ||
    die "calibrate: --neighbour-profile '${OPT[neighbour-profile]}' is no profile loadgen neighbour-profile wrote: its relations' bytes do not read as a whole number"
  ((CALIBRATE_RELATIONS_BYTES > 0)) ||
    die "calibrate: --neighbour-profile '${OPT[neighbour-profile]}' holds no relation's size, so no disk can be sized for the neighbour databases"
  CALIBRATE_STORAGE_GB=$(awk -v b="$CALIBRATE_RELATIONS_BYTES" -v f="$PG_CLAIM_FILL" 'BEGIN { v = b / f / 1073741824; c = int(v); if (c < v) c++; printf "%d", c }')
}

# calibrate_run PART DELETE_AFTER TIER: calibrate's steps, each timed into SCRATCH_STEPS: the tool's
# create of an instance named from PART with CALIBRATE_SHAPE, whose track_io_timing flag
# scratch_track_io reads and sets on where it is not; up on it, which opens nothing (--db-empty); the
# target guard on its postgres, which admits it while it holds no dispatch; pg_stat_statements there
# (calibrate_statements); the neighbour seed on postgres (neighbour_seed); the writes alone
# (calibrate_drive), shipped at once with instance.json and neighbour-seed.json; the pause for the
# profile made again with their work (calibrate_profile_wait); the whole load on that profile;
# calibrate.json and job-files (calibrate_ship); down; and the instance's delete unless
# --keep-instance. Any exit after the create runs down and that delete (scratch_delete_exit).
calibrate_run() {
  local part=$1 delete_after=$2 tier=$3 name started
  SCRATCH_STEPS='[]'
  started=$(utc_ms)
  scratch_sql_run create "$part" "$delete_after" "${CALIBRATE_SHAPE[@]}"
  name=$SCRATCH_SQL_NAME SCRATCH_DELETE=$SCRATCH_SQL_NAME
  scratch_track_io "$name"
  scratch_step create "$started"
  started=$(utc_ms)
  scratch_up "$name"
  scratch_step up "$started"
  started=$(utc_ms)
  copy_guard calibrate ", so nothing opened the instance; its message is above" postgres "-check-target -restore-create"
  scratch_step guard "$started"
  calibrate_statements
  runner_exec mkdir -p "$CALIBRATE_DIR" || die "calibrate: mkdir $CALIBRATE_DIR in the runner failed"
  neighbour_seed "$name" postgres "$CALIBRATE_DIR"
  calibrate_drive writes-only "$CALIBRATE_DIR/neighbour-profile.json" neighbour-writes.json -writes-only
  runner_put "$RUN_DIR/instance.json" "$CALIBRATE_DIR/instance.json"
  note "calibrate: writing instance.json, neighbour-seed.json and neighbour-writes.json to the Job's log (loadgen job-files)"
  step_job_files calibrate instance.json neighbour-seed.json neighbour-writes.json
  calibrate_profile_wait
  calibrate_drive whole "$CALIBRATE_DIR/profile.json" neighbour.json
  calibrate_ship "$name" "$tier"
  down_run
  RUN_TAKEN=""
  [ -z "${OPT[keep-instance]:-}" ] || return 0
  scratch_sql_run delete "$name"
  SCRATCH_DELETE=""
}

# calibrate_statements: pg_stat_statements made on the instance's postgres in a SQL pod, timed as
# pg-stat-statements: the drives' DSN opens postgres, and loadgen neighbour-drive reads the server's
# statements from the extension of its DSN's database, which neighbour-cpu takes where Query
# Insights holds no series of the instance.
calibrate_statements() {
  local log=$RUN_DIR/logs/calibrate-statements.log started rc=0
  started=$(utc_ms)
  sql_pod_up "calibrate: pg_stat_statements"
  sql_pod_psql 600 postgres -c 'create extension if not exists pg_stat_statements' >>"$log" 2>&1 || rc=$?
  restore_delete
  ((rc == 0)) || die "calibrate: create extension pg_stat_statements on postgres ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  scratch_step pg-stat-statements "$started"
}

# calibrate_drive KIND PROFILE OUT [FLAG]: loadgen neighbour-drive in the runner on the instance's
# postgres (its DSN composed there, COPY_DSN_ENV_PREFIX) with PROFILE, -warmup CALIBRATE_WARMUP_S,
# -duration CALIBRATE_DURATION_S (the warm-up, the hour and NEIGHBOUR_AFTER_SECONDS), -conns
# REPLAY_NEIGHBOUR_CONNS and FLAG, into CALIBRATE_DIR/OUT, as the runner job calibrate-KIND, waited
# for to its end and timed as drive-KIND; any end but 0 stops the run, naming the job's log.
calibrate_drive() {
  local kind=$1 profile=$2 out=$3 flag=${4:-} job=calibrate-$1 started rc
  note "calibrate: driving the neighbour load${flag:+ ($flag)} alone on the instance (loadgen neighbour-drive -warmup ${CALIBRATE_WARMUP_S}s -duration ${CALIBRATE_DURATION_S}s -conns $REPLAY_NEIGHBOUR_CONNS) into $out"
  started=$(utc_ms)
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  runner_start "$job" sh -c "$(printf '# %s\nDSN_DBNAME=postgres\n%s\n/work/loadgen neighbour-drive -dsn-file "$f" -profile %s -warmup %ss -duration %ss -conns %s%s -out %s\n' \
    "$job" "$COPY_DSN_ENV_PREFIX" "$profile" "$CALIBRATE_WARMUP_S" "$CALIBRATE_DURATION_S" "$REPLAY_NEIGHBOUR_CONNS" "${flag:+ $flag}" "$CALIBRATE_DIR/$out")" sh
  rc=$(runner_wait "$job" $((CALIBRATE_DURATION_S + RUNNER_RUN_SLACK_SECONDS)))
  [ "$rc" = 0 ] || die "calibrate: loadgen neighbour-drive${flag:+ $flag} ended with $rc; see $RUN_DIR/logs/$job.log"
  scratch_step "drive-$kind" "$started"
}

# calibrate_profile_wait: the pause between the drives, for the profile the issue pod makes again
# with loadgen neighbour-profile -writes-work from the writes' neighbour-cpu.json: the runner's
# CALIBRATE_DIR/paused holds one line, "calibrate <UTC time>", and every SHAPE_PAUSE_POLL_SECONDS the
# run looks for CALIBRATE_DIR/profile.json, for at most --profile-wait. No file by then stops the
# run, and so does one whose writes_work names another profile than --neighbour-profile, which the
# writes ran on: its factors would leave out another run's writes. Timed as profile-wait; the
# profile's sha256 goes into CALIBRATE_WHOLE_SHA256.
calibrate_profile_wait() {
  local started start left=$CALIBRATE_PROFILE_WAIT_S nap got want file=$RUN_DIR/calibrate-profile.json
  started=$(utc_ms) start=$(hold_at "$(now)")
  printf 'calibrate %s\n' "$start" >"$RUN_DIR/calibrate-paused" || die "calibrate: writing $RUN_DIR/calibrate-paused failed"
  runner_put "$RUN_DIR/calibrate-paused" "$CALIBRATE_DIR/paused"
  note "calibrate: paused after the writes at $start, for at most ${OPT[profile-wait]}, until the profile made again with their work is in the runner: kubectl -n $NS cp <profile> $RUNNER_POD:$CALIBRATE_DIR/profile.json.part -c runner, then kubectl -n $NS exec $RUNNER_POD -c runner -- mv $CALIBRATE_DIR/profile.json.part $CALIBRATE_DIR/profile.json"
  until kube_read exec "$RUNNER_POD" -c runner -- test -e "$CALIBRATE_DIR/profile.json" 2>/dev/null; do
    ((left > 0)) ||
      die "calibrate: no profile made again with the writes' work reached $CALIBRATE_DIR/profile.json within ${OPT[profile-wait]}, so the whole load did not run"
    nap=$((left < SHAPE_PAUSE_POLL_SECONDS ? left : SHAPE_PAUSE_POLL_SECONDS))
    sleep "$nap"
    left=$((left - nap))
  done
  kube_read exec "$RUNNER_POD" -c runner -- cat "$CALIBRATE_DIR/profile.json" >"$file" || die "calibrate: reading $CALIBRATE_DIR/profile.json from the runner failed"
  want=$(sha256_of "${OPT[neighbour-profile]}")
  got=$(jq -r '.writes_work.profile_sha256 // ""' "$file") || die "calibrate: $CALIBRATE_DIR/profile.json does not read as JSON"
  [ "$got" = "$want" ] ||
    die "calibrate: $CALIBRATE_DIR/profile.json is not made from these writes: its writes_work names the profile ${got:-none}, not --neighbour-profile's $want, which the writes ran on"
  runner_exec rm -f -- "$CALIBRATE_DIR/paused" || die "calibrate: removing $CALIBRATE_DIR/paused from the runner failed"
  CALIBRATE_WHOLE_SHA256=$(sha256_of "$file")
  note "calibrate: the profile made again with the writes' work is in the runner (sha256 $CALIBRATE_WHOLE_SHA256)"
  scratch_step profile-wait "$started"
}

# calibrate_ship NAME TIER: calibrate.json (the instance's name and TIER; the relations' bytes and
# the disk sized from them; the track_io_timing flag as the tool answered it, set where it was not
# on; the drives' warm-up, duration and connections; --profile-wait; the sha256 of the profile the
# writes ran on and of the one the whole load ran on; each step's start and end), then loadgen
# job-files of neighbour.json and calibrate.json from the runner's CALIBRATE_DIR to the Job's log.
calibrate_ship() {
  # shellcheck disable=SC2016 # $i, $t, $b, $g, $tio, $w, $d, $c, $pw, $ps, $ws and $steps are jq's variables
  jq -n --arg i "$1" --arg t "$2" --argjson b "$CALIBRATE_RELATIONS_BYTES" --argjson g "$CALIBRATE_STORAGE_GB" --argjson tio "$SCRATCH_TRACK_IO" \
    --argjson w "$CALIBRATE_WARMUP_S" --argjson d "$CALIBRATE_DURATION_S" --argjson c "$REPLAY_NEIGHBOUR_CONNS" --argjson pw "$CALIBRATE_PROFILE_WAIT_S" \
    --arg ps "$(sha256_of "${OPT[neighbour-profile]}")" --arg ws "$CALIBRATE_WHOLE_SHA256" --argjson steps "$SCRATCH_STEPS" \
    '{instance: $i, tier: $t, relations_bytes: $b, storage_gb: $g, track_io_flag: $tio, warmup_s: $w, duration_s: $d, conns: $c,
      profile_wait_s: $pw, writes_profile_sha256: $ps, whole_profile_sha256: $ws, steps: $steps}' >"$RUN_DIR/calibrate.json" ||
    die "calibrate: writing $RUN_DIR/calibrate.json failed"
  runner_put "$RUN_DIR/calibrate.json" "$CALIBRATE_DIR/calibrate.json"
  note "calibrate: writing neighbour.json and calibrate.json to the Job's log (loadgen job-files)"
  step_job_files calibrate neighbour.json calibrate.json
}

# shape: one shape's run on a clone of the prepared copy, as one Job (shape_run).
cmd_shape() {
  scratch_shape_split "$@"
  dispatch_env_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  graph_bound_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  parse "$UP_VALUE_FLAGS prepared instance-part delete-after tool-configmap tool-key scratch-sql-image reuse-copy headroom headroom-duration prewarm prewarm-duration prewarm-at prewarm-past-60 prewarm-past-60-size prewarm-scope-bytes prewarm-log-pattern neighbour-profile neighbour-conns neighbour-start-minute wave run-kind hub-claim-bytes pause-max start-by $REPLAY_MIX_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS keep-instance drop-neighbours base-build pause-after-measured" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  local prepared=${OPT[prepared]:-} part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-} reuse=${OPT[reuse-copy]:-} f neighbour_start neighbour_seconds
  scratch_target_opts shape
  scratch_tool_opts shape
  scratch_clone_opts shape "$prepared" "$part" "$delete_after"
  [ -n "$reuse" ] || die "shape: --reuse-copy <copy.json> is required: the copy.json of the copy the run clones, which start --reuse-copy brings up on the clone"
  [ -f "$reuse" ] || die "shape: --reuse-copy '$reuse' is not a file"
  replay_mix_check_opts shape
  [ -n "${OPT[legion-sample]:-}" ] ||
    die "shape: --legion-sample FILE is required: its replay of production's day runs the Legion daemons' stand-in on that day's whole read lines"
  [ -z "${OPT[merges-per-day]:-}" ] || [ -n "${OPT[github-fake]:-}" ] ||
    die "shape: --merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake"
  shape_headroom_opts
  HUB_CLAIM_BYTES=${OPT[hub-claim-bytes]:-}
  [ -z "$HUB_CLAIM_BYTES" ] || [[ $HUB_CLAIM_BYTES =~ ^[1-9][0-9]{0,15}$ ]] ||
    die "shape: --hub-claim-bytes '$HUB_CLAIM_BYTES' is not a whole number of bytes above 0: each hub replica's claim, which the campaign sizes from the dry run's measured store growth"
  shape_prewarm_opts
  SHAPE_PAUSE_MAX_SECONDS=0
  if [ -n "${OPT[pause-after-measured]:-}" ]; then
    valid duration "${OPT[pause-max]:-}" ||
      die "shape: --pause-after-measured needs --pause-max D, a whole number of s, m or h, not '${OPT[pause-max]:-}': the longest the run waits after its measured step for /work/steps/resume"
    SHAPE_PAUSE_MAX_SECONDS=$(duration_seconds "${OPT[pause-max]}")
  else
    [ -z "${OPT[pause-max]:-}" ] || die "shape: --pause-max belongs to --pause-after-measured: the wait after the measured step"
  fi
  [[ ${OPT[wave]:-} =~ ^[1-9][0-9]{0,5}$ ]] ||
    die "shape: --wave N is required, a whole number of 1 or more: the campaign's wave this run belongs to, which run.json records"
  [[ ${OPT[run-kind]:-} =~ ^(first|second|control|control-delay|rerun|ladder)$ ]] ||
    die "shape: --run-kind '${OPT[run-kind]:-}' is not first, second, control, control-delay, rerun or ladder: the kind of run run.json records for the campaign's late-run rule"
  case ${OPT[run-kind]} in
    second | control | control-delay)
      for f in headroom prewarm; do
        [ -z "${OPT[$f]:-}" ] ||
          die "shape: --run-kind ${OPT[run-kind]} takes no --$f: a second run and each control run hold the warm-up, the graph wait and the measured hour alone, since their headroom and prewarm steps would repeat the first run's"
      done
      ;;
  esac
  [ "${OPT[run-kind]}" != control-delay ] || [ -n "${OPT[fault-delay]:-}" ] ||
    die "shape: --run-kind control-delay is the head's run with a delay on the search route, so it needs --fault-delay (the campaign's is 'GET /api/v1/search=2s')"
  shape_start_opts "$reuse"
  REPLAY_BASE_BUILD=${OPT[base-build]:-}
  if [ -n "$REPLAY_BASE_BUILD" ]; then
    [ "${OPT[run-kind]}" = control ] || die "shape: --base-build runs the control, so its --run-kind is control, not '${OPT[run-kind]}'"
    ((${#GRAPH_BOUNDS[@]} == 0)) || die "shape: --graph-bound belongs to the graph waits, and --base-build runs none: $SHAPE_BASE_BUILD_NOTE"
    [ -z "${OPT[prewarm-log-pattern]+set}" ] || die "shape: --prewarm-log-pattern belongs to the graph waits, and --base-build runs none: $SHAPE_BASE_BUILD_NOTE"
  else
    [ "${OPT[run-kind]}" != control ] || die "shape: --run-kind control is the base's control run, which --base-build runs"
    ((${#GRAPH_BOUNDS[@]} > 0)) ||
      die "shape: --graph-bound is required, once for each kind the server's build bounds (KIND>N or KIND>=N, as loadgen meaning-bounds prints them): every graph wait and every reading of the meaning graphs takes them"
  fi
  SHAPE_WARMUP_S=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  ((SHAPE_WARMUP_S >= SHAPE_WARMUP_MIN_SECONDS)) ||
    die "shape: the measured replay's warm-up (--warmup ${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}) is under $((SHAPE_WARMUP_MIN_SECONDS / 60)) minutes at the ten-times rate; give --warmup ${SHAPE_WARMUP_MIN_SECONDS}s or more"
  SHAPE_CACHE_PLANNED=""
  [[ " ${SHAPE_ARGS[*]-} " != *" --data-cache "* ]] || SHAPE_CACHE_PLANNED=1
  [ -z "$SHAPE_CACHE_PLANNED" ] || [ -z "${OPT[webhook-rates]:-}" ] ||
    die "shape: --webhook-rates sends for the warm-up and the window as planned, and with --data-cache the window opens when the cache's warm-up ends, up to 2 hours in, so the sender would outlast the window and hold the step past its end; give a shape with the data cache no --webhook-rates"
  SHAPE_PREWARM_LOG_PATTERN=${OPT[prewarm-log-pattern]-$PREWARM_LOG_PATTERN_DEFAULT}
  [[ -n $SHAPE_PREWARM_LOG_PATTERN && $SHAPE_PREWARM_LOG_PATTERN != *$'\n'* ]] ||
    die "shape: --prewarm-log-pattern is empty or holds a newline: it is the text the Dispatch pods' lines of the meaning-vector prewarm hold, one line"
  [ -z "${OPT[neighbour-start-minute]+set}" ] || [ -n "${OPT[neighbour-profile]:-}" ] ||
    die "shape: --neighbour-start-minute belongs to --neighbour-profile: the first hour minute of the measured neighbour window"
  if [ -n "${OPT[neighbour-profile]:-}" ]; then
    [ -z "${OPT[drop-neighbours]:-}" ] ||
      die "shape: --neighbour-profile (a shared run) and --drop-neighbours (an alone run) are refused together: a shape is shared or alone"
    [ -f "${OPT[neighbour-profile]}" ] || die "shape: --neighbour-profile '${OPT[neighbour-profile]}' is not a file: the profile loadgen neighbour-profile wrote"
    neighbour_conns_opt
    neighbour_start=${OPT[neighbour-start-minute]-0}
    [[ $neighbour_start =~ ^([0-9]|[1-5][0-9])$ ]] ||
      die "shape: --neighbour-start-minute '$neighbour_start' is not a whole minute from 0 to 59"
    neighbour_seconds=$(duration_seconds "${OPT[duration]}")
    ((neighbour_seconds <= 3600 && neighbour_seconds % 60 == 0)) ||
      die "shape: --duration '${OPT[duration]}' with --neighbour-profile must be whole minutes from 1m to 1h"
    ((neighbour_start + neighbour_seconds / 60 <= 60)) ||
      die "shape: --neighbour-start-minute $neighbour_start and --duration ${OPT[duration]} run past the replayed hour's last minute, 59"
  elif [ -z "${OPT[drop-neighbours]:-}" ]; then
    die "shape: --neighbour-profile FILE (a shared run: loadgen neighbour-drive beside the measured replay) or --drop-neighbours (an alone run: the clone's neighbour databases dropped) is required"
  else
    [ -z "${OPT[neighbour-conns]:-}" ] || die "shape: --neighbour-conns belongs to --neighbour-profile: the neighbour load's connections, which an alone run has none of"
  fi
  if [ -z "$REPLAY_BASE_BUILD" ]; then
    # The dump's snapshot, 24 hours after which no replay may start: each graph wait's -deadline.
    SHAPE_DUMP_SNAPSHOT=$(jq -er '.source.snapshot_time | strings' "$reuse" 2>/dev/null) && f=$(date -u -d "$SHAPE_DUMP_SNAPSHOT" +%s 2>/dev/null) ||
      die "shape: --reuse-copy '$reuse' names no source.snapshot_time: the dump's snapshot, 24 hours after which no replay may start"
    SHAPE_DUMP_DEADLINE_S=$((f + 86400))
  fi
  replay_mix_validate_arms
  # Without --hub-claim-bytes the hub's claims hold every byte the run sends: the measured replay's
  # writes, over the data cache's warm-up where the set turns the cache on, each headroom step's at
  # its factor of the rate and each prewarm step's, the step past 60 minutes' over
  # --prewarm-past-60-size. With it each claim is that many bytes, in whole GiB.
  if [ -n "$HUB_CLAIM_BYTES" ]; then
    HUB_CLAIM_GI=$(((HUB_CLAIM_BYTES + 1073741823) / 1073741824))
    HUB_CLAIM_WHY="; each hub claim is --hub-claim-bytes $HUB_CLAIM_BYTES in whole GiB"
    # shellcheck disable=SC2016 # $b and $g are jq's variables
    SHAPE_HUB_CLAIM=$(jq -cn --argjson b "$HUB_CLAIM_BYTES" --argjson g "$HUB_CLAIM_GI" '{basis: "hub_claim_bytes", bytes: $b, claim_gi: $g}')
    note "shape: each hub claim is ${HUB_CLAIM_GI}Gi, --hub-claim-bytes $HUB_CLAIM_BYTES in whole GiB; the store watch's stop line is $HUB_STORE_STOP_PCT% of it"
  else
    hub_claim_inputs
    [ -z "$SHAPE_CACHE_PLANNED" ] || HUB_W=$((HUB_W + SHAPE_CACHE_WARMUP_SECONDS - HUB_WU))
    for f in ${HEADROOM_LIST[@]+"${HEADROOM_LIST[@]}"}; do
      HUB_W=$((HUB_W + $(awk -v f="$f" -v s=$((HUB_WU + SHAPE_HEADROOM_SECONDS)) 'BEGIN { x = f * s; printf "%d", (x == int(x) ? x : int(x) + 1) }')))
    done
    HUB_W=$((HUB_W + ${#PREWARM_LIST[@]} * (HUB_WU + SHAPE_PREWARM_SECONDS)))
    [ -z "$SHAPE_PAST_60" ] || HUB_W=$((HUB_W + SHAPE_PAST_60_SIZE_SECONDS - SHAPE_PREWARM_SECONDS))
    hub_claim_size
    HUB_CLAIM_GI=$HUB_NEED_GI HUB_CLAIM_WHY="; $HUB_NEED_WORDS"
    # shellcheck disable=SC2016 # $b, $g, $w, $r, $wu, $win and $p60 are jq's variables
    SHAPE_HUB_CLAIM=$(jq -cn --argjson b "$HUB_NEED_BYTES" --argjson g "$HUB_CLAIM_GI" --argjson w "$HUB_WRITE_BYTES_PER_SECOND" --argjson r "$HUB_R" \
      --argjson wu "$HUB_WU" --argjson win "$HUB_W" --argjson p60 "$SHAPE_PAST_60_SIZE_SECONDS" \
      '{basis: "every_byte_sent", bytes: $b, claim_gi: $g, write_bytes_per_second: $w, rate_multiple: $r, warmup_seconds: $wu, window_seconds: $win,
        past_60_size_seconds: (if $p60 == 0 then null else $p60 end)}')
    note "shape: each hub claim is ${HUB_CLAIM_GI}Gi, for the measured replay, each headroom step and each prewarm step: $HUB_NEED_WORDS"
  fi
  scratch_free shape
  RUN="" RUN_TAKEN="" SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="the clone" SCRATCH_DELETE_AFTER=$delete_after SHAPE_DELETE_AFTER=$delete_after
  trap scratch_delete_exit EXIT
  exit_on_signal
  shape_run "$prepared" "$part" "$delete_after" "$reuse"
  [ -z "$SHAPE_OWN_LATE" ] || exit "$SHAPE_OWN_LATE_EXIT"
}

# shape_start_opts REUSE: the copy's build start, ready time and source's kind, REUSE's
# source.build_started_at, ready_at and source.kind as it gives them (empty where it gives none),
# into SHAPE_COPY_BUILD_START, SHAPE_COPY_READY_AT and SHAPE_COPY_SOURCE_KIND; and --start-by, a UTC
# time YYYY-MM-DDTHH:MM:SSZ, into SHAPE_START_BY and SHAPE_START_BY_S, refused by name where
# malformed, where REUSE names no ready time, or before it.
shape_start_opts() {
  local reuse=$1 by=${OPT[start-by]-} by_s ready_s
  SHAPE_COPY_BUILD_START=$(jq -r '.source.build_started_at // empty' "$reuse") && SHAPE_COPY_READY_AT=$(jq -r '.ready_at // empty' "$reuse") &&
    SHAPE_COPY_SOURCE_KIND=$(jq -r '.source.kind // empty' "$reuse") ||
    die "shape: --reuse-copy '$reuse' is not a copy.json"
  [ -n "${OPT[start-by]+set}" ] || return 0
  [[ $by =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && by_s=$(date -u -d "$by" +%s 2>/dev/null) && [ "$(hold_at "$by_s")" = "$by" ] ||
    die "shape: --start-by '$by' is not a UTC time YYYY-MM-DDTHH:MM:SSZ"
  [ -n "$SHAPE_COPY_READY_AT" ] ||
    die "shape: --reuse-copy '$reuse' names no ready_at, the time its copy was ready, from which --start-by runs"
  ready_s=$(date -u -d "$SHAPE_COPY_READY_AT" +%s 2>/dev/null) ||
    die "shape: the ready_at '$SHAPE_COPY_READY_AT' of --reuse-copy '$reuse' is not a time"
  ((by_s >= ready_s)) ||
    die "shape: --start-by $by is before the copy's ready time $SHAPE_COPY_READY_AT (--reuse-copy's ready_at): a run on a copy starts once the copy is ready"
  SHAPE_START_BY=$by SHAPE_START_BY_S=$by_s
}

shape_start_passed() { [ -n "$SHAPE_START_BY" ] && (($(now) > SHAPE_START_BY_S)); }

# shape_own_late: the measured replay's warm-up would start past --start-by, so the run is late from
# its own steps: no replay runs (REPLAY_LATE), and shape.json's late names that cause, when the run
# found it past and --start-by. The run ends as a late run does, then exits SHAPE_OWN_LATE_EXIT.
shape_own_late() {
  local at
  at=$(hold_at "$(now)")
  REPLAY_LATE=shape SHAPE_OWN_LATE=1
  # shellcheck disable=SC2016 # $at and $s are jq's variables
  SHAPE_LATE=$(jq -cn --arg at "$at" --arg s "$SHAPE_START_BY" '{late: {cause: "own_steps", at: $at, start_by: $s}}') ||
    die "shape: recording the run late from its own steps failed"
  note "shape: LATE from its own steps: at $at the measured replay's warm-up would start past --start-by $SHAPE_START_BY, so no replay runs; the run ends with its record and down, and exits $SHAPE_OWN_LATE_EXIT"
}

# shape_headroom_opts: --headroom FACTOR[,FACTOR...] (each a number above 1, at most once) into
# HEADROOM_LIST, with --headroom-duration (each headroom step's window, SHAPE_HEADROOM_DURATION and
# SHAPE_HEADROOM_SECONDS), each refused by name; with no --headroom, --headroom-duration is refused.
shape_headroom_opts() {
  local spec=${OPT[headroom]:-} factors=() f seen=" "
  HEADROOM_LIST=() SHAPE_HEADROOM_DURATION="" SHAPE_HEADROOM_SECONDS=0
  if [ -z "$spec" ]; then
    [ -z "${OPT[headroom-duration]:-}" ] || die "shape: --headroom-duration belongs to --headroom: the headroom steps after the measured replay"
    return 0
  fi
  [[ $spec =~ ^[0-9]+(\.[0-9]+)?(,[0-9]+(\.[0-9]+)?)*$ ]] || die "shape: --headroom '$spec' is not a list of factors above 1 (for example 1.2,1.5), each at most once"
  IFS=, read -r -a factors <<<"$spec"
  for f in "${factors[@]}"; do
    awk -v n="$f" 'BEGIN { exit !(n > 1) }' && [[ $seen != *" $f "* ]] ||
      die "shape: --headroom '$spec' is not a list of factors above 1 (for example 1.2,1.5), each at most once"
    seen+="$f "
    HEADROOM_LIST+=("$f")
  done
  SHAPE_HEADROOM_DURATION=${OPT[headroom-duration]:-}
  [ -n "$SHAPE_HEADROOM_DURATION" ] || die "shape: --headroom needs --headroom-duration D: each headroom step's window"
  valid duration "$SHAPE_HEADROOM_DURATION" || die "shape: --headroom-duration '$SHAPE_HEADROOM_DURATION' is not a whole number of s, m or h"
  SHAPE_HEADROOM_SECONDS=$(duration_seconds "$SHAPE_HEADROOM_DURATION")
}

# prewarm_settings_json PAIRS: the object of the NAME=VALUE pairs PAIRS joins with commas ({} for
# none), as a prewarm step's record names its server settings.
prewarm_settings_json() {
  jq -cn --arg s "$1" '$s | if . == "" then {} else split(",") | map(capture("^(?<k>[^=]*)=(?<v>.*)$") | {(.k): .v}) | add end'
}

# shape_prewarm_opts: --prewarm STEP[,STEP...] into PREWARM_LIST, each step restart, stop,
# restart:NAME=VALUE[,NAME=VALUE...] or stop:NAME=VALUE[,NAME=VALUE...] (a step whose Dispatch
# serves with server settings through the tool's restart, or its stop and start: each NAME a
# DISPATCH_ setting once in it, each VALUE on one line), each step at most once, whatever the order
# of its settings, and each step's id: its kind, or KIND-N for the Nth of a kind (restart-2), so each
# step's directory prewarm-ID is its own. A NAME=VALUE item belongs to the KIND:NAME=VALUE step
# before it, since commas part both. PREWARM_KIND, PREWARM_SETTING and PREWARM_ITEM map an id to its
# kind, its NAME=VALUE pairs joined by commas (or nothing) and the step as given; PREWARM_STEPS_JSON
# lists them for shape.json. Each refusal names the item or the step. With --prewarm-duration (each
# prewarm step's window, SHAPE_PREWARM_DURATION and SHAPE_PREWARM_SECONDS) and --prewarm-at (the
# restart's offset into the step's replay, PREWARM_AT, inside its warm-up and window), each refused by
# name; with no --prewarm, each of its flags is refused. --prewarm-past-60 ID names one step of them
# that runs past --prewarm-duration (SHAPE_PAST_60), with --prewarm-past-60-size D, at least
# --prewarm-duration (SHAPE_PAST_60_SIZE_SECONDS; optional with --hub-claim-bytes, which sizes the
# claims), and --prewarm-scope-bytes N (SHAPE_SCOPE_BYTES), both refused without it.
shape_prewarm_opts() {
  local spec=${OPT[prewarm]:-} items=() item kind setting pair key id n why f warmup_s
  local -a kinds=() settings=()
  local -A count=() seen=()
  PREWARM_LIST=() PREWARM_KIND=() PREWARM_SETTING=() PREWARM_ITEM=() PREWARM_STEPS_JSON='[]' SHAPE_PREWARM_DURATION="" SHAPE_PREWARM_SECONDS=0
  SHAPE_PAST_60=${OPT[prewarm-past-60]:-} SHAPE_PAST_60_SIZE_SECONDS=0 SHAPE_SCOPE_BYTES=0
  if [ -z "$spec" ]; then
    for f in prewarm-duration prewarm-at prewarm-past-60 prewarm-past-60-size prewarm-scope-bytes; do
      [ -z "${OPT[$f]:-}" ] || die "shape: --$f belongs to --prewarm: the prewarm steps after the measured replay"
    done
    return 0
  fi
  why="shape: --prewarm '$spec' is not a list of restart, stop, restart:NAME=VALUE[,NAME=VALUE...] and stop:NAME=VALUE[,NAME=VALUE...] steps, each at most once"
  IFS=, read -r -a items <<<"$spec"
  [[ $spec != *, && $spec != *,,* ]] || items=()
  ((${#items[@]} > 0)) || die "$why"
  for item in "${items[@]}"; do
    case $item in
      restart | stop)
        kinds+=("$item") settings+=("")
        continue
        ;;
      restart:* | stop:*) kinds+=("${item%%:*}") settings+=("") pair=${item#*:} ;;
      *)
        n=${#settings[@]}
        [[ $item == *=* ]] && ((n > 0)) && [ -n "${settings[n - 1]}" ] ||
          die "$why: '$item' is neither restart, stop, KIND:NAME=VALUE nor a further NAME=VALUE of the KIND:NAME=VALUE step before it"
        pair=$item
        ;;
    esac
    n=$((${#settings[@]} - 1))
    [[ $pair == *=* && ${pair%%=*} =~ ^DISPATCH_[A-Z0-9_]+$ && $pair != *$'\n'* ]] ||
      die "$why: '$pair' is no DISPATCH_NAME=VALUE (NAME of upper-case letters, digits and '_' after DISPATCH_; VALUE on one line)"
    [[ ,${settings[n]}, != *",${pair%%=*}="* ]] || die "$why: the step ${kinds[n]}:${settings[n]},$pair names ${pair%%=*} twice"
    settings[n]+=${settings[n]:+,}$pair
  done
  for n in "${!kinds[@]}"; do
    kind=${kinds[n]} setting=${settings[n]}
    item=$kind${setting:+:$setting}
    key=$kind:$(tr , '\n' <<<"$setting" | sort | paste -sd,)
    count[$kind]=$((${count[$kind]:-0} + 1))
    id=$kind
    ((${count[$kind]} == 1)) || id=$kind-${count[$kind]}
    # The step past 60 minutes may repeat a step that ends at --prewarm-duration: its own end is the
    # prewarm's, which the earlier one cuts at 60 minutes.
    [ -z "${seen[$key]:-}" ] || [ "$id" = "$SHAPE_PAST_60" ] || die "$why: the step $item comes twice"
    seen[$key]=1
    PREWARM_LIST+=("$id")
    PREWARM_KIND[$id]=$kind PREWARM_SETTING[$id]=$setting PREWARM_ITEM[$id]=$item
    # shellcheck disable=SC2016 # $i, $k and $s are jq's variables
    PREWARM_STEPS_JSON=$(jq -c --arg i "$id" --arg k "$kind" --argjson s "$(prewarm_settings_json "$setting")" \
      '. + [{step: ("prewarm-" + $i), kind: $k, settings: $s}]' <<<"$PREWARM_STEPS_JSON") ||
      die "shape: recording the prewarm steps failed"
  done
  SHAPE_PREWARM_DURATION=${OPT[prewarm-duration]:-}
  [ -n "$SHAPE_PREWARM_DURATION" ] || die "shape: --prewarm needs --prewarm-duration D: each prewarm step's window"
  valid duration "$SHAPE_PREWARM_DURATION" || die "shape: --prewarm-duration '$SHAPE_PREWARM_DURATION' is not a whole number of s, m or h"
  SHAPE_PREWARM_SECONDS=$(duration_seconds "$SHAPE_PREWARM_DURATION")
  [ -n "${OPT[prewarm-at]:-}" ] || die "shape: --prewarm needs --prewarm-at OFFSET: when, into each prewarm step's replay, the instance restarts"
  valid offset "${OPT[prewarm-at]}" || die "shape: --prewarm-at '${OPT[prewarm-at]}' is not 0 or a whole number of s, m or h"
  PREWARM_AT=$(duration_seconds "${OPT[prewarm-at]}")
  warmup_s=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  ((PREWARM_AT < warmup_s + SHAPE_PREWARM_SECONDS)) ||
    die "shape: --prewarm-at ${OPT[prewarm-at]} is past each prewarm step's warm-up and window, $((warmup_s + SHAPE_PREWARM_SECONDS)) s, so its restart would land in no replay"
  if [ -z "$SHAPE_PAST_60" ]; then
    for f in prewarm-past-60-size prewarm-scope-bytes; do
      [ -z "${OPT[$f]:-}" ] || die "shape: --$f belongs to --prewarm-past-60: the restart step that runs until the prewarm's end"
    done
    return 0
  fi
  [ -n "${PREWARM_KIND[$SHAPE_PAST_60]:-}" ] ||
    die "shape: --prewarm-past-60 '$SHAPE_PAST_60' names no step of --prewarm, whose steps' ids are ${PREWARM_LIST[*]}"
  f=${OPT[prewarm-past-60-size]:-}
  if [ -n "$f" ] || [ -z "$HUB_CLAIM_BYTES" ]; then
    valid duration "$f" ||
      die "shape: --prewarm-past-60 needs --prewarm-past-60-size D, a whole number of s, m or h, not '$f': the step's window the hub's claims are sized for, where no --hub-claim-bytes sizes them"
    SHAPE_PAST_60_SIZE_SECONDS=$(duration_seconds "$f")
    ((SHAPE_PAST_60_SIZE_SECONDS >= SHAPE_PREWARM_SECONDS)) ||
      die "shape: --prewarm-past-60-size $f is under --prewarm-duration $SHAPE_PREWARM_DURATION, which the step past 60 minutes runs at least, as every prewarm step does"
  else
    SHAPE_PAST_60_SIZE_SECONDS=$SHAPE_PREWARM_SECONDS
  fi
  [[ ${OPT[prewarm-scope-bytes]:-} =~ ^[1-9][0-9]{0,17}$ ]] ||
    die "shape: --prewarm-past-60 needs --prewarm-scope-bytes N, a whole number above 0, not '${OPT[prewarm-scope-bytes]:-}': the copy's bytes in the restart's prewarm scope, of which the step records those read and left"
  SHAPE_SCOPE_BYTES=${OPT[prewarm-scope-bytes]}
  [ -z "${OPT[webhook-rates]:-}" ] ||
    die "shape: --webhook-rates sends for the warm-up and the window as planned, and the step past 60 minutes (--prewarm-past-60) ends its window at its own time, up to the instance's life, so the sender would outlast the window and hold the step past its end; give --prewarm-past-60 no --webhook-rates"
}

# shape_run PREPARED PART DELETE_AFTER REUSE: shape's steps: the tool's clone of PREPARED into an
# instance named from PART (its full name and login Secret from the tool's instance line) and, given
# SHAPE flags, its set (instance.json is the tool's last answer), each verb timed into verbs.json; up
# on the clone's address and login Secret, with the run's --dispatch-env; start --reuse-copy REUSE;
# with --drop-neighbours, the clone's neighbour databases dropped (shape_drop_neighbours); the
# database's settings and extensions, which refuse a track_io_timing off (scratch_settings), after the
# clone's flag set on where it was not (scratch_track_io, before up); the
# measured warm-up (shape_warmup_plan); replay-mix shape once the meaning graphs are walkable
# (replay_graphs_warm), beside the neighbour load with --neighbour-profile, which ships
# instance.json (and neighbour.json); with --prewarm, its search p95 read (shape_prewarm_gate); each
# headroom step (shape_headroom), each after a graph wait of its own; each prewarm step left
# (shape_prewarm). A graph wait that gives up voids its step and every later one, and the run goes
# on to its end: the related checks of the measured window (shape_related_checks), verbs.json and
# shape.json (shape_record) to the Job's log; down; and the tool's delete of the clone unless
# --keep-instance. Any exit after the clone runs down and that delete too (scratch_delete_exit). Past
# --start-by before replay-mix shape, the run is late from its own steps (shape_own_late): no
# replay, instance.json shipped alone, and the run goes on to its end as a late run does.
shape_run() {
  local prepared=$1 part=$2 delete_after=$3 reuse=$4 name warmup ship=(verbs.json shape.json run.json)
  SCRATCH_STEPS='[]' REPLAY_VOID="" REPLAY_LATE="" SHAPE_GATE='{}'
  (umask 077 && mkdir -p -- "$CLUSTER_ROOT/instances") || die "shape: cannot create $CLUSTER_ROOT/instances"
  SCRATCH_SQL_RECORD=$CLUSTER_ROOT/instances/verbs-$part.json
  printf '[]\n' >"$SCRATCH_SQL_RECORD" || die "shape: writing $SCRATCH_SQL_RECORD failed"
  scratch_sql_run clone "$prepared" "$part" "$delete_after"
  name=$SCRATCH_SQL_NAME SCRATCH_DELETE=$SCRATCH_SQL_NAME
  ((${#SHAPE_ARGS[@]} == 0)) || scratch_sql_run set "$name" "${SHAPE_ARGS[@]}"
  scratch_track_io "$name"
  scratch_up "$name"
  mv -- "$SCRATCH_SQL_RECORD" "$RUN_DIR/verbs.json" || die "shape: moving $SCRATCH_SQL_RECORD into $RUN_DIR failed"
  SCRATCH_SQL_RECORD=$RUN_DIR/verbs.json
  reuse_copy_run "$reuse"
  [ -z "${OPT[drop-neighbours]:-}" ] || shape_drop_neighbours
  scratch_settings
  shape_warmup_plan
  REPLAY_STEP_FILES=("$RUN_DIR/instance.json") REPLAY_NEIGHBOUR_PROFILE=${OPT[neighbour-profile]:-}
  [ -n "$REPLAY_BASE_BUILD" ] || REPLAY_GRAPHS_WARM=deadline
  REPLAY_STARTED_AT="" warmup=${OPT[warmup]-}
  if [ -n "$SHAPE_CACHE_ON" ]; then
    OPT[warmup]=${SHAPE_CACHE_WARMUP_SECONDS}s REPLAY_WARMUP_MIN=${SHAPE_WARMUP_S}s REPLAY_WARMUP_END_FILE=$SHAPE_WARMUP_END_FILE
  fi
  if shape_start_passed; then
    runner_exec mkdir -p /work/steps/shape || die "shape: mkdir /work/steps/shape in the runner failed"
    shape_own_late
    runner_put "$RUN_DIR/instance.json" /work/steps/shape/instance.json
    step_job_files shape instance.json
  else
    replay_mix_run shape "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "${OPT[duration]}" "${OPT[probe]:-}"
  fi
  OPT[warmup]=$warmup REPLAY_WARMUP_MIN="" REPLAY_WARMUP_END_FILE=""
  shape_run_json "$prepared" "$reuse" "$REPLAY_STARTED_AT"
  [ -z "${OPT[pause-after-measured]:-}" ] || shape_pause
  REPLAY_STEP_FILES=() REPLAY_NEIGHBOUR_PROFILE=""
  [ -z "$REPLAY_GRAPHS_WARM" ] || REPLAY_GRAPHS_WARM=stall
  if [ -z "$REPLAY_VOID$REPLAY_LATE" ]; then
    ((${#PREWARM_LIST[@]} == 0)) || shape_prewarm_gate
    ((${#HEADROOM_LIST[@]} == 0 && ${#PREWARM_LIST[@]} == 0)) || shape_untimed
    ((${#HEADROOM_LIST[@]} == 0)) || shape_headroom
  fi
  REPLAY_GRAPHS_WARM=""
  if [ -z "$REPLAY_VOID$REPLAY_LATE" ] && ((${#PREWARM_LIST[@]} > 0)); then shape_prewarm; fi
  shape_record
  runner_put "$RUN_DIR/verbs.json" /work/steps/shape/verbs.json
  runner_put "$RUN_DIR/shape.json" /work/steps/shape/shape.json
  if shape_related_checks; then ship+=(related-checks.json); fi
  step_job_files shape "${ship[@]}"
  down_run
  RUN_TAKEN=""
  [ -z "${OPT[keep-instance]:-}" ] || return 0
  scratch_sql_run delete "$name"
  SCRATCH_DELETE=""
}

# shape_run_json PREPARED REUSE START: run.json in the shape step, the campaign command's read of
# the run for its late-run rule: the dump's snapshot (REUSE's source.snapshot_time, null where it
# names none), the prepared copy PREPARED, --wave, --run-kind and START, the measured replay's start,
# null where it replayed nothing (a void or late step). It goes to the Job's log at once as
# run-measured.json, after the measured step's files, so the campaign, which judges the measured
# step while the Job runs on, reads its frame as the end of that step's files; the run's end ships
# run.json.
shape_run_json() {
  # shellcheck disable=SC2016 # $c, $w, $k, $r and $u are jq's variables
  jq -n --arg c "$1" --argjson w "${OPT[wave]}" --arg k "${OPT[run-kind]}" --arg r "$3" --slurpfile u "$2" \
    '{dump_snapshot: ($u[0].source.snapshot_time // null), copy: $c, wave: $w, kind: $k, replay_start: (if $r == "" then null else $r end)}' >"$RUN_DIR/run.json" ||
    die "shape: writing $RUN_DIR/run.json failed"
  runner_put "$RUN_DIR/run.json" /work/steps/shape/run.json
  runner_put "$RUN_DIR/run.json" /work/steps/shape/run-measured.json
  step_job_files shape run-measured.json
}

# shape_pause: with --pause-after-measured, once run-measured.json has reached the Job's log: the
# runner's /work/steps/paused, one line "shape <time>", which the campaign reads to make this run its
# copy's recall host or to let it go on; then a look every SHAPE_PAUSE_POLL_SECONDS for
# /work/steps/resume, which the campaign touches, for at most --pause-max; then paused is removed.
# SHAPE_PAUSE, shape.json's pause, records its start, its end, what ended it (resume or max) and
# --pause-max's seconds. A run whose measured step replayed nothing (REPLAY_VOID or REPLAY_LATE)
# takes no pause, and SHAPE_PAUSE records it skipped with SHAPE_PAUSE_SKIP_WHY.
shape_pause() {
  local start ended_by=max left=$SHAPE_PAUSE_MAX_SECONDS nap
  if [ -n "$REPLAY_VOID$REPLAY_LATE" ]; then
    # shellcheck disable=SC2016 # $why and $max are jq's variables
    SHAPE_PAUSE=$(jq -cn --arg why "$SHAPE_PAUSE_SKIP_WHY" --argjson max "$SHAPE_PAUSE_MAX_SECONDS" '{skipped: true, skip_reason: $why, max_s: $max}') ||
      die "shape: recording the skipped pause failed"
    note "shape: no pause after the measured step: $SHAPE_PAUSE_SKIP_WHY"
    return 0
  fi
  start=$(hold_at "$(now)")
  printf 'shape %s\n' "$start" >"$RUN_DIR/paused" || die "shape: writing $RUN_DIR/paused failed"
  runner_put "$RUN_DIR/paused" /work/steps/paused
  note "shape: paused after the measured step at $start, for at most ${OPT[pause-max]}, until the campaign touches /work/steps/resume: kubectl -n $NS exec $RUNNER_POD -c runner -- touch /work/steps/resume"
  while :; do
    if kube_read exec "$RUNNER_POD" -c runner -- test -e /work/steps/resume 2>/dev/null; then
      ended_by=resume
      break
    fi
    ((left > 0)) || break
    nap=$((left < SHAPE_PAUSE_POLL_SECONDS ? left : SHAPE_PAUSE_POLL_SECONDS))
    sleep "$nap"
    left=$((left - nap))
  done
  runner_exec rm -f -- /work/steps/paused || die "shape: removing /work/steps/paused from the runner failed, so the campaign would read the run as paused"
  # shellcheck disable=SC2016 # $s, $e, $by and $max are jq's variables
  SHAPE_PAUSE=$(jq -cn --arg s "$start" --arg e "$(hold_at "$(now)")" --arg by "$ended_by" --argjson max "$SHAPE_PAUSE_MAX_SECONDS" \
    '{start: $s, end: $e, ended_by: $by, max_s: $max}') || die "shape: recording the pause failed"
  note "shape: the pause after the measured step ended ($ended_by): $SHAPE_PAUSE"
}

# shape_record: shape.json: the run's --dispatch-env and each --graph-bound as given (null on the
# base's build, which runs no graph wait), the neighbour load's connections (null for an alone run),
# each graph wait's start and end (SCRATCH_STEPS, graphs-warm-<step>), the void step or null, the
# late record (SHAPE_LATE), each step's loadgen prewarm-rate exit, whether the run is on the base's
# build (--base-build) with SHAPE_BASE_BUILD_NOTE, each prewarm step asked for with its kind and
# server settings (PREWARM_STEPS_JSON), with --prewarm the prewarm gate's read (SHAPE_GATE), the
# database's settings and extensions (SCRATCH_SETTINGS), the clone's track_io_timing flag as the tool
# answered it, set where it was not on (SCRATCH_TRACK_IO), the hub claims' sizing (SHAPE_HUB_CLAIM:
# its basis, hub_claim_bytes or every_byte_sent, its bytes and each claim's GiB), the pause after the
# measured step (SHAPE_PAUSE, null without --pause-after-measured), and the measured warm-up: whether the
# clone's data cache is on, the file that ends it then, its least and most seconds, and the measured
# replay's own record of it (summary.json's warmup: its start, its end and what ended it), null
# where the replay wrote none; with the copy's build start, ready time and source's kind as its
# copy.json gives them (null where it gives none), --start-by as given (null without it) and run_started_at, that
# record's start, when the run's replay began to send load.
shape_record() {
  local bounds record max=$SHAPE_WARMUP_S
  [ -z "$SHAPE_CACHE_ON" ] || max=$SHAPE_CACHE_WARMUP_SECONDS
  bounds=$(jq -cn '$ARGS.positional' --args ${GRAPH_BOUNDS[@]+"${GRAPH_BOUNDS[@]}"}) || die "shape: recording --graph-bound failed"
  record=$(jq -c '.warmup // null' "$RUN_DIR/steps/shape/summary.json" 2>/dev/null) || record=null
  # shellcheck disable=SC2016 # $e, $b, $c, $steps, $v, $base, $note, $p, $g, $set, $tio, $hub, $pause, $cache, $end, $min, $max, $r, $cb, $cr, $ck and $sb are jq's variables
  jq -n --argjson e "$(jq -c '.dispatch_env // {}' "$STATE")" --argjson b "$bounds" --arg c "$REPLAY_NEIGHBOUR_CONNS" \
    --argjson steps "$SCRATCH_STEPS" --arg v "$REPLAY_VOID" --arg base "$REPLAY_BASE_BUILD" --arg note "$SHAPE_BASE_BUILD_NOTE" \
    --argjson p "$PREWARM_STEPS_JSON" --argjson g "$SHAPE_GATE" --argjson late "$SHAPE_LATE" --argjson rates "$SHAPE_PREWARM_RATES" \
    --argjson set "$SCRATCH_SETTINGS" --argjson tio "$SCRATCH_TRACK_IO" --arg cache "$SHAPE_CACHE_ON" --arg end "$SHAPE_WARMUP_END_FILE" --argjson min "$SHAPE_WARMUP_S" \
    --argjson max "$max" --argjson r "$record" --argjson hub "$SHAPE_HUB_CLAIM" --argjson pause "$SHAPE_PAUSE" \
    --arg cb "$SHAPE_COPY_BUILD_START" --arg cr "$SHAPE_COPY_READY_AT" --arg ck "$SHAPE_COPY_SOURCE_KIND" --arg sb "$SHAPE_START_BY" \
    '{dispatch_env: $e, graph_bound: (if $base != "" then null else $b end), neighbour_conns: (if $c == "" then null else ($c | tonumber) end),
      steps: $steps, void_step: (if $v == "" then null else $v end), base_build: ($base != ""),
      base_build_note: (if $base == "" then null else $note end), prewarm_steps: $p, prewarm_rate_exit: $rates, settings: $set, track_io_flag: $tio,
      hub_claim: $hub, pause: $pause,
      warmup: {data_cache: ($cache != ""), end_file: (if $cache == "" then null else $end end), min_s: $min, max_s: $max, replay: $r},
      copy_build_started_at: (if $cb == "" then null else $cb end), copy_ready_at: (if $cr == "" then null else $cr end),
      copy_source_kind: (if $ck == "" then null else $ck end),
      start_by: (if $sb == "" then null else $sb end), run_started_at: ($r.start // null)}
      + $late + $g' >"$RUN_DIR/shape.json" ||
    die "shape: writing $RUN_DIR/shape.json failed"
}

# SHAPE_RELATED_CHECKS_SQL: printf's format of the related_checks rows created from its first %s up
# to its second, as one JSON document {columns, rows}. The columns come from the catalog, so a window
# with no row still names those the build writes (the judge reads its columns by name), and each row
# is its values in that order.
SHAPE_RELATED_CHECKS_SQL="select json_build_object('columns', (select coalesce(json_agg(attname order by attnum), '[]') from pg_attribute where attrelid = 'related_checks'::regclass and attnum > 0 and not attisdropped), 'rows', coalesce((select json_agg((select json_agg(f.value order by f.n) from json_each(row_to_json(r)) with ordinality f(key, value, n)) order by r.created_at, r.id) from related_checks r where r.created_at >= '%s' and r.created_at < '%s'), '[]'))"

# shape_related_checks: the related_checks rows created in the measured window (the shape step's
# meta.json window_start to window_end), every column, read in a SQL pod into the shape step's
# related-checks.json in the runner, while the clone is still there: shape deletes it next, and with
# --keep-instance the campaign does. A run whose measured step replayed nothing (void or late) has no
# window to read, and a read that fails is said: either way it returns 1 and the judge finds no file.
shape_related_checks() {
  local meta=$RUN_DIR/steps/shape/meta.json out=$RUN_DIR/steps/shape/related-checks.json log=$RUN_DIR/logs/shape-related-checks.log start end doc rc=0
  start=$(jq -r '.window_start // ""' "$meta" 2>/dev/null) && end=$(jq -r '.window_end // ""' "$meta" 2>/dev/null) || start=""
  valid rfc3339 "$start" && valid rfc3339 "$end" || {
    note "shape: the measured step has no window in $meta, so no related checks are read"
    return 1
  }
  sql_pod_up "shape: the related checks"
  # shellcheck disable=SC2059 # SHAPE_RELATED_CHECKS_SQL is the format
  doc=$(sql_pod_psql 600 dispatch -c "$(printf "$SHAPE_RELATED_CHECKS_SQL" "$start" "$end")" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && jq -e '(.columns | arrays) and (.rows | arrays)' <<<"$doc" >/dev/null 2>&1 || {
    note "shape: reading the related checks of the measured window ($start to $end) ended with $rc, or its answer is no {columns, rows}; $log says why, and the judge finds no related-checks.json"
    return 1
  }
  printf '%s\n' "$doc" >"$out" || die "shape: writing $out failed"
  note "shape: $(jq '.rows | length' "$out") related checks created in the measured window, $start to $end, into related-checks.json"
  runner_put "$out" /work/steps/shape/related-checks.json
}

# shape_warmup_plan: whether the clone's data cache is on (instance.json's dataCacheEnabled, the
# tool's last answer) into SHAPE_CACHE_ON. With it on, the measured replay and its neighbour load
# warm up until SHAPE_WARMUP_END_FILE is in the runner, once --warmup has passed, or for
# SHAPE_CACHE_WARMUP_SECONDS. A clone with the cache on that no --data-cache of the shape turned on
# stops the run before the replay: its hub claims hold no such warm-up.
shape_warmup_plan() {
  SHAPE_CACHE_ON=""
  [ "$(jq -r '.dataCacheEnabled == true' "$RUN_DIR/instance.json")" = true ] || return 0
  [ -n "$SHAPE_CACHE_PLANNED" ] ||
    die "shape: the clone $(state .cloudsql.instance) has its data cache on (instance.json's dataCacheEnabled), which no --data-cache of the shape turned on, so the hub's claims hold no warm-up of $SHAPE_CACHE_WARMUP_SECONDS s; give the shape --data-cache"
  SHAPE_CACHE_ON=1
  note "shape: the clone's data cache is on, so the measured replay and its neighbour load warm up for at least $SHAPE_WARMUP_S s and at most $SHAPE_CACHE_WARMUP_SECONDS s, until $SHAPE_WARMUP_END_FILE is in the runner pod $RUNNER_POD; touch it once the cache grows by under 1% in 10 minutes: kubectl -n $NS exec $RUNNER_POD -c runner -- touch $SHAPE_WARMUP_END_FILE"
}

# shape_drop_neighbours: an alone run's clone holds no neighbour database: each database named
# loadtest_neighbour_* (neighbour-seed's, which the prepared copy holds) dropped with (force) in a
# SQL pod, after start --reuse-copy's guard and before the replay. A failure stops the run.
shape_drop_neighbours() {
  local log=$RUN_DIR/logs/shape-drop-neighbours.log dbs db rc=0
  sql_pod_up "shape --drop-neighbours"
  dbs=$(sql_pod_psql 600 dispatch -c "select datname from pg_database where datname like 'loadtest\_neighbour\_%' order by 1" 2>>"$log") || rc=$?
  ((rc == 0)) || {
    restore_delete
    die "shape: listing the clone's neighbour databases ended with $rc; $log says why"
  }
  for db in $dbs; do
    [[ $db =~ ^loadtest_neighbour_[a-z0-9_]+$ ]] || {
      restore_delete
      die "shape: the clone lists '$db' as a neighbour database, which is no name neighbour-seed makes; nothing was dropped after it"
    }
    note "shape: dropping the neighbour database $db (--drop-neighbours, an alone run)"
    sql_pod_psql 600 dispatch -c "drop database \"$db\" with (force)" >>"$log" 2>&1 || rc=$?
    ((rc == 0)) || {
      restore_delete
      die "shape: dropping $db ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
  done
  restore_delete
  [ -n "$dbs" ] || note "shape: the clone holds no neighbour database (--drop-neighbours)"
}

# shape_prewarm_gate: the measured replay's search p95 of its request lines (judge-input.json's
# request_line_p95.search, in seconds), read in the runner. Above SHAPE_SEARCH_P95_MAX_S the shape
# already misses the search limit, so the prewarm steps are skipped (PREWARM_LIST emptied); with no
# such p95 they run. SHAPE_GATE, which shape.json takes, records the steps asked for, each as
# --prewarm gave it, the p95 and whether they were skipped.
shape_prewarm_gate() {
  local p95 skipped=false asked id steps=()
  asked=${OPT[prewarm]}
  for id in "${PREWARM_LIST[@]}"; do steps+=("${PREWARM_ITEM[$id]}"); done
  p95=$(kube_read exec "$RUNNER_POD" -c runner -- cat /work/steps/shape/judge-input.json | jq -er '.request_line_p95.search | numbers') || p95=""
  if [ -z "$p95" ]; then
    note "shape: the measured replay's judge-input.json holds no search p95 of its request lines, so the prewarm steps ($asked) run"
  elif awk -v v="$p95" -v m="$SHAPE_SEARCH_P95_MAX_S" 'BEGIN { exit !(v > m) }'; then
    skipped=true
    note "shape: the measured replay's search p95 of its request lines is $p95 s, above $SHAPE_SEARCH_P95_MAX_S s: this shape already misses the search limit, so its prewarm steps ($asked) are skipped"
  fi
  # shellcheck disable=SC2016 # $v and $s are jq's variables
  SHAPE_GATE=$(jq -cn --argjson v "${p95:-null}" --argjson s "$skipped" \
    '{prewarm: $ARGS.positional, search_request_line_p95_s: $v, prewarm_skipped: $s}' --args "${steps[@]}") ||
    die "shape: recording the prewarm steps' gate failed"
  if [ "$skipped" = true ]; then PREWARM_LIST=(); fi
}

# shape_untimed: the measured replay's timed arms dropped, so no step after it fires them again.
shape_untimed() {
  local f
  for f in kill-at kill rollout-at to-commit to-image drain-at drain rollback-after-ddl; do unset "OPT[$f]"; done
}

# scaled X FACTOR: X times FACTOR, with no trailing zeros.
scaled() {
  awk -v a="$1" -v b="$2" 'BEGIN { s = sprintf("%.4f", a * b); sub(/0+$/, "", s); sub(/\.$/, "", s); print s }'
}

# shape_headroom: each factor of --headroom in its order, after the measured replay: Dispatch
# started again (the replay before stopped it), one more replay-mix step headroom-FACTOR at
# --rate-multiple and --session-multiple times FACTOR for --headroom-duration, after a graph wait
# of its own; a void one ends the headroom steps.
shape_headroom() {
  local f rate=${OPT[rate-multiple]} sess=${OPT[session-multiple]} duration=${OPT[duration]}
  OPT[duration]=$SHAPE_HEADROOM_DURATION
  for f in "${HEADROOM_LIST[@]}"; do
    OPT[rate-multiple]=$(scaled "$rate" "$f") OPT[session-multiple]=$(scaled "$sess" "$f")
    dispatch_start
    replay_mix_run "headroom-$f" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "$SHAPE_HEADROOM_DURATION" "${OPT[probe]:-}"
    [ -z "$REPLAY_VOID$REPLAY_LATE" ] || break
  done
  OPT[rate-multiple]=$rate OPT[session-multiple]=$sess OPT[duration]=$duration
}

# shape_prewarm: each step of --prewarm in its order, after the measured replay and the headroom
# steps: its server settings set and an earlier step's restored (shape_prewarm_setting), then Dispatch
# started again (the replay before stopped it), so it serves with them; one more replay-mix step
# prewarm-ID at the same mix and multiples for --prewarm-duration, or for the step past 60 minutes
# as shape_past_60_plan plans it, its loadgen run ending its window at the step's window-end file
# (prewarm_window_end), its restart fired at --prewarm-at (replay_arm_prewarm); then its report
# (shape_prewarm_report), which a step that ended at its yield before its restart has none of. A step
# whose yield file the campaign touched while it ran or in its after-work (prewarm_yielded; its
# yield_at in prewarm_steps), and a step past 60 minutes that ended at the instance's life or at the
# store watch's cut, also one in its after-work, leave every later step unrun, each recorded skipped
# with why in prewarm_steps: the campaign wants the place, the instance has no time left, or the
# store watch, which stops nothing more of the run after a cut, would watch no replay. So does a step
# that is not the step past 60 minutes, which the hub's store left cannot hold (shape_store_short),
# itself included.
shape_prewarm() {
  local id duration skip=""
  for id in "${PREWARM_LIST[@]}"; do
    [ -n "$skip" ] || [ "$id" = "$SHAPE_PAST_60" ] || skip=$(shape_store_short "$id") || skip=""
    if [ -n "$skip" ]; then
      note "shape: the prewarm step $id does not run: $skip"
      # shellcheck disable=SC2016 # $st and $why are jq's variables
      PREWARM_STEPS_JSON=$(jq -c --arg st "prewarm-$id" --arg why "$skip" 'map(if .step == $st then . + {skipped: true, skip_reason: $why} else . end)' <<<"$PREWARM_STEPS_JSON") ||
        die "shape: recording the skipped prewarm step $id failed"
      continue
    fi
    shape_prewarm_setting "$id"
    dispatch_start
    PREWARM_STEP=$id PREWARM_REQUESTED_AT="" PREWARM_YIELD_AT="" PREWARM_FIX_ROOM_AT="" duration=$SHAPE_PREWARM_DURATION OPT[duration]=$SHAPE_PREWARM_DURATION
    if [ "$id" = "$SHAPE_PAST_60" ]; then
      shape_past_60_plan "prewarm-$id"
      # The hub's claims and replay-mix's check of them hold the step at --prewarm-past-60-size.
      duration=$SHAPE_PAST_60_DURATION OPT[duration]=${SHAPE_PAST_60_SIZE_SECONDS}s
    else
      prewarm_window_end "prewarm-$id"
    fi
    replay_mix_run "prewarm-$id" "${OPT[mix]}" "${OPT[rate-multiple]}" "${OPT[session-multiple]}" "${OPT[mix-hour]}" "$duration" "${OPT[probe]:-}"
    PREWARM_STEP="" REPLAY_WINDOW_END_FILE=""
    if [ -n "$PREWARM_REQUESTED_AT" ]; then
      shape_prewarm_report "$id"
    else
      note "shape: the prewarm step $id ended at its yield or fix-room file before its restart, so it has no prewarm report"
    fi
    prewarm_cut_record "$id"
    [ -z "$PREWARM_CUT_WHY" ] || skip=$PREWARM_CUT_WHY
    [ "$id" = "$SHAPE_PAST_60" ] || continue
    [ "$SHAPE_PAST_60_ENDED" != instance_life ] ||
      skip="the step prewarm-$id past 60 minutes ended at the instance's life, --delete-after $SHAPE_DELETE_AFTER less $SHAPE_PAST_60_LIFE_MARGIN_SECONDS s"
    if [ -e "$RUN_DIR/$HUB_STORE_CUT" ]; then
      skip=$(<"$RUN_DIR/$HUB_STORE_CUT")
    else
      rm -f -- "$RUN_DIR/$HUB_STORE_CUT_STEP"
    fi
  done
  OPT[duration]=$SHAPE_PREWARM_DURATION
}

# shape_store_short ID: why the hub's store left cannot hold the prewarm step ID, printed, or a
# failure where it can or the readings cannot say: for some hub pod, its growth so far (the store
# watch's first and last readings of its used bytes that gave a number, per second) over the step's
# warm-up and --prewarm-duration passes the room its last reading leaves below the stop line
# (HUB_STORE_STOP_PCT of its volume).
shape_store_short() {
  local readings=$RUN_DIR/$HUB_STORE_READINGS seconds
  [ -s "$readings" ] || return 1
  seconds=$(($(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}") + SHAPE_PREWARM_SECONDS))
  # shellcheck disable=SC2016 # $pct, $s, $f, $l, $dt and $id are jq's variables
  jq -rs -e --argjson pct "$HUB_STORE_STOP_PCT" --argjson s "$seconds" --arg id "$1" '
    [group_by(.pod)[] | map(select(has("error") | not)) | sort_by(.at) | select(length >= 2) | first as $f | last as $l
      | (($l.at | fromdateiso8601) - ($f.at | fromdateiso8601)) as $dt | select($dt > 0)
      | {pod: $l.pod, room: ($l.size_bytes * $pct / 100 - $l.used_bytes), need: (($l.used_bytes - $f.used_bytes) * $s / $dt | ceil)}
      | select(.need > .room)] | first // empty
    | "the hub'"'"'s store left cannot hold the step prewarm-\($id): \(.pod)'"'"'s growth so far writes \(.need) bytes over its \($s) s, and \(.room | floor) bytes are left below the store watch'"'"'s \($pct)% stop line"' \
    "$readings" 2>/dev/null
}

# shape_prewarm_setting ID: on every Dispatch Deployment, which the step before stopped, in one set
# env: each server setting the prewarm step ID carries (restart:NAME=VALUE[,NAME=VALUE...]), and each
# one an earlier step set that this step does not carry restored to the run's --dispatch-env value
# of its name, or unset (NAME-), so the start that follows rolls Dispatch to all of them at once.
# PREWARM_SET keeps the step's settings, which every roll of the step (dispatch_env_set) keeps over
# the run's --dispatch-env. Guarded as the test hooks are.
shape_prewarm_setting() {
  local setting=${PREWARM_SETTING[$1]} pairs=() earlier=() own=() pair restore d
  [ -z "$PREWARM_SET" ] || IFS=, read -r -a earlier <<<"$PREWARM_SET"
  for pair in ${earlier[@]+"${earlier[@]}"}; do
    [[ ,$setting != *",${pair%%=*}="* ]] || continue
    # shellcheck disable=SC2016 # $k is jq's variable
    restore=$(jq -r --arg k "${pair%%=*}" '.dispatch_env // {} | if has($k) then "\($k)=\(.[$k])" else "\($k)-" end' "$STATE") ||
      die "shape: reading the run's --dispatch-env from $STATE failed"
    pairs+=("$restore")
  done
  [ -z "$setting" ] || IFS=, read -r -a own <<<"$setting"
  pairs+=(${own[@]+"${own[@]}"})
  PREWARM_SET=$setting
  ((${#pairs[@]} > 0)) || return 0
  for d in $(dispatch_replicas | cut -d' ' -f1); do
    copy_is_ours "deployment $d" || die "shape: the lock does not give this run the Dispatch deployment $d, so the prewarm step $1's settings are not set"
    note "shape: the prewarm step $1's server settings on deployment/$d before Dispatch starts again (${pairs[*]})"
    kube set env "deployment/$d" "${pairs[@]}" >/dev/null || die "shape: setting the prewarm step $1's server settings on $d failed"
  done
}

# shape_prewarm_report ID: loadgen prewarm-report in the runner, where the prewarm step's request
# lines are, of the time from the restart's request until the search family's p95 is back within
# its limit, with the graph wait after the ready time (-walkable), into prewarm-ID.json, which
# job-files ships with the arm's record, the graph wait's file and the step's prewarm files, each
# under the step's own name (prewarm_log_file). The step past 60 minutes also gives its end's record
# (shape_past_60_end), which job-files ships too, and its prewarm-rate output (-prewarm-rate), whose
# last pass line is the prewarm's end, where prewarm-rate wrote one. No prewarm step runs on the
# base's build: its run is a control, which takes no --prewarm.
shape_prewarm_report() {
  local id=$1 step=/work/steps/prewarm-$1 rate=()
  local files=("prewarm-$1.json" "prewarm-arm-$1.json" "graphs-warm-$1.json" "$(prewarm_log_file "prewarm-$1")" "$(prewarm_rate_file "prewarm-$1")")
  if [ "$id" = "$SHAPE_PAST_60" ]; then
    files+=("prewarm-end-$id.json")
    # shellcheck disable=SC2016 # $s is jq's variable
    ! jq -e --arg s "prewarm-$id" '.[$s] == 0' <<<"$SHAPE_PREWARM_RATES" >/dev/null || rate=(-prewarm-rate "$step/$(prewarm_rate_file "prewarm-$id")")
  fi
  note "shape: the prewarm step $id's report (loadgen prewarm-report)"
  runner_exec /work/loadgen prewarm-report -step "$step" -name "$id" -restart-at "$PREWARM_REQUESTED_AT" -accepting-at "$PREWARM_ACCEPTING_AT" -ready-at "$PREWARM_READY_AT" \
    -walkable "$step/graphs-warm-$id.json" ${rate[@]+"${rate[@]}"} -out "$step/prewarm-$id.json" ||
    die "shape: loadgen prewarm-report of the prewarm step $id failed (above)"
  step_job_files "prewarm-$id" "${files[@]}"
}

# shape_past_60_plan NAME: the step past 60 minutes, NAME, runs its window until its end
# (shape_past_60_watch) or the instance's life: --delete-after less SHAPE_PAST_60_LIFE_MARGIN_SECONDS
# (SHAPE_PAST_60_LIFE_END), but never under --prewarm-duration, into SHAPE_PAST_60_DURATION; its
# loadgen run ends the window at the runner's window-end file (prewarm_window_end); and the store
# watch cuts the step in place of stopping the run while HUB_STORE_CUT_STEP names it.
shape_past_60_plan() {
  local warmup_s seconds
  warmup_s=$(duration_seconds "${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}")
  SHAPE_PAST_60_LIFE_END=$(($(date -u -d "$SHAPE_DELETE_AFTER" +%s) - SHAPE_PAST_60_LIFE_MARGIN_SECONDS))
  seconds=$((SHAPE_PAST_60_LIFE_END - $(now) - warmup_s))
  ((seconds >= SHAPE_PREWARM_SECONDS)) || seconds=$SHAPE_PREWARM_SECONDS
  SHAPE_PAST_60_DURATION=${seconds}s SHAPE_PAST_60_ENDED=""
  prewarm_window_end "$1"
  printf '%s\n' "$1" >"$RUN_DIR/$HUB_STORE_CUT_STEP" || die "shape: writing $RUN_DIR/$HUB_STORE_CUT_STEP failed"
  note "shape: the step $1 runs past --prewarm-duration until the prewarm's end, its yield file, the hub's store watch's cut or the instance's life at $(hold_at "$SHAPE_PAST_60_LIFE_END") (--delete-after $SHAPE_DELETE_AFTER less $SHAPE_PAST_60_LIFE_MARGIN_SECONDS s), its window at most $seconds s; the campaign ends it sooner with: kubectl -n $NS exec $RUNNER_POD -c runner -- touch /work/steps/$1/yield"
}

# shape_past_60_watch NAME: the step past 60 minutes, NAME, after its restart's ready time, with the
# Dispatch pods' prewarm lines streaming into its prewarm log: loadgen graph-walkable as a runner job
# (graphs-warm-NAME) on that log, bound by its stall alone, and every SHAPE_PREWARM_POLL_SECONDS a
# look for the step's end: its yield file in the runner (prewarm_yielded), which the campaign touches
# when a run waits for this run's place (yield); the store watch's cut (HUB_STORE_CUT, hub_store); the instance's life
# (SHAPE_PAST_60_LIFE_END, instance_life); and the prewarm's end, the graph wait's end (the meaning
# graphs walkable, exit 0, or the prewarm's log stalled, exit 1), once the window has run
# --prewarm-duration, as every prewarm step's does (prewarm_end). Once the prewarm has ended, any end
# is prewarm_end, since that end is known then. A graph wait that refuses its stall log (exit 4) or
# ends otherwise stops the run. The end goes into SHAPE_PAST_60_ENDED and its time into
# SHAPE_PAST_60_AT; the window's end file is touched, at which the replay's loadgen run ends its
# window; and a graph wait still running gets a SIGTERM (gave_up signal). Its exit goes into
# SHAPE_PAST_60_WRC, null where none was read.
shape_past_60_watch() {
  local name=$1 id=$PREWARM_STEP job=graphs-warm-$1 step=/work/steps/$1 dir=$RUN_DIR/steps/$1 floor got walked="" ended=""
  floor=$((REPLAY_WINDOW_START_S + SHAPE_PREWARM_SECONDS))
  SHAPE_PAST_60_WRC=null
  runner_start "$job" sh -c "$(graph_walkable_script "$step/graphs-warm-$id.json" -stall-log "$step/$(prewarm_log_file "$name")" -stall-after "$SHAPE_GRAPH_STALL_AFTER")" sh
  while :; do
    if [ -z "$walked" ] && got=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $got =~ ^[0-9]+$ ]]; then
      walked=$(runner_wait "$job" "$RUNNER_STOP_GRACE_SECONDS" "$dir") || walked="no exit status"
      case $walked in
        0) note "replay-mix $name: the meaning graphs are walkable again, so the prewarm has ended; the step's window runs $SHAPE_PREWARM_SECONDS s at least" ;;
        1) note "replay-mix $name: the prewarm log did not grow for $SHAPE_GRAPH_STALL_AFTER, so the prewarm has ended at its last pass line with the meaning graphs not walkable; the step's window runs $SHAPE_PREWARM_SECONDS s at least" ;;
        4) die "replay-mix $name: loadgen graph-walkable refused its wait (exit 4): it cannot read its stall log $step/$(prewarm_log_file "$name"), or the catalog holds copies of a kind no --graph-bound gives a bound of; see $dir/$job.log" ;;
        *) die "replay-mix $name: loadgen graph-walkable after the $id step's restart ended with '$walked'; see $dir/$job.log" ;;
      esac
      SHAPE_PAST_60_WRC=$walked
    fi
    if prewarm_yielded "$name"; then
      ended=yield
      [ -z "$PREWARM_FIX_ROOM_AT" ] || ended=fix_room
    elif [ -e "$RUN_DIR/$HUB_STORE_CUT" ]; then
      ended=hub_store
    elif (($(now) >= SHAPE_PAST_60_LIFE_END)); then
      ended=instance_life
    elif [ -n "$walked" ] && (($(now) >= floor)); then
      ended=prewarm_end
    fi
    if [ -n "$ended" ]; then
      [ -z "$walked" ] || ended=prewarm_end
      break
    fi
    sleep "$SHAPE_PREWARM_POLL_SECONDS"
  done
  SHAPE_PAST_60_ENDED=$ended SHAPE_PAST_60_AT=$(hold_at "$(now)")
  runner_exec touch "$step/window-end" || die "replay-mix $name: touching $step/window-end in the runner failed, so the step's window would run on to the instance's life"
  note "replay-mix $name: the step past 60 minutes ends ($ended) at $SHAPE_PAST_60_AT: its loadgen run ends its window at $step/window-end"
  [ -z "$walked" ] || return 0
  runner_stop "$job" TERM || note "replay-mix $name: the graph wait $job could not be sent its SIGTERM; the wait below stops it"
  got=$(runner_wait "$job" "$RUNNER_STOP_GRACE_SECONDS" "$dir") || got=""
  if [[ $got =~ ^[0-9]+$ ]]; then SHAPE_PAST_60_WRC=$got; else note "replay-mix $name: the graph wait $job gave no exit status after its SIGTERM"; fi
}

# prewarm_window_end NAME: the prewarm step NAME's loadgen run ends its window at the runner's
# /work/steps/NAME/window-end (REPLAY_WINDOW_END_FILE), whose stale copy goes first, since loadgen run
# looks for it from the window's opening on.
prewarm_window_end() {
  REPLAY_WINDOW_END_FILE=/work/steps/$1/window-end
  runner_exec rm -f -- "$REPLAY_WINDOW_END_FILE" || die "shape: removing a stale $REPLAY_WINDOW_END_FILE from the runner failed"
}

# prewarm_yielded NAME: whether the campaign has cut the running prewarm step NAME through a file in
# the runner: /work/steps/NAME/yield, which it touches when a run waits for this run's place, or
# /work/steps/NAME/fix-room, which it touches where a named fix to the recall check would no longer
# fit after step 5. The first look that finds one sets PREWARM_YIELD_AT or PREWARM_FIX_ROOM_AT and
# touches the step's window-end file, at which its loadgen run ends its window: at its next look, or
# at its opening where its warm-up still runs.
prewarm_yielded() {
  local why
  [ -z "$PREWARM_YIELD_AT$PREWARM_FIX_ROOM_AT" ] || return 0
  if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$1/yield" 2>/dev/null; then
    PREWARM_YIELD_AT=$(hold_at "$(now)") why="its yield file is there at $PREWARM_YIELD_AT (a run waits for this run's place)"
  elif kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$1/fix-room" 2>/dev/null; then
    PREWARM_FIX_ROOM_AT=$(hold_at "$(now)") why="its fix-room file is there at $PREWARM_FIX_ROOM_AT (a named fix would no longer fit after step 5)"
  else
    return 1
  fi
  runner_exec touch "/work/steps/$1/window-end" ||
    die "replay-mix $1: touching /work/steps/$1/window-end in the runner failed, so the step's window would run on after its cut"
  note "replay-mix $1: the step's $why, so the step ends: its loadgen run ends its window at /work/steps/$1/window-end"
}

# prewarm_cut_record ID: after the prewarm step ID, the campaign's cut of it, if any: the yield or
# fix-room file the step saw while it ran (prewarm_yielded), or that the campaign touched in its
# after-work, recorded in its prewarm_steps entry as yield_at or fix_room_at; PREWARM_CUT_WHY is then
# the reason every later prewarm step is skipped, and empty where there was no cut.
prewarm_cut_record() {
  local st=prewarm-$1 key at
  PREWARM_CUT_WHY=""
  if [ -z "$PREWARM_YIELD_AT$PREWARM_FIX_ROOM_AT" ]; then
    if kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$st/yield" 2>/dev/null; then
      PREWARM_YIELD_AT=$(hold_at "$(now)")
    elif kube_read exec "$RUNNER_POD" -c runner -- test -e "/work/steps/$st/fix-room" 2>/dev/null; then
      PREWARM_FIX_ROOM_AT=$(hold_at "$(now)")
    fi
  fi
  if [ -n "$PREWARM_YIELD_AT" ]; then
    key=yield_at at=$PREWARM_YIELD_AT PREWARM_CUT_WHY="the step $st ended at its yield file: a run waits for this run's place"
  elif [ -n "$PREWARM_FIX_ROOM_AT" ]; then
    key=fix_room_at at=$PREWARM_FIX_ROOM_AT
    PREWARM_CUT_WHY="the step $st ended at its fix-room file: a named fix to the recall check would no longer fit after step 5"
  else
    return 0
  fi
  # shellcheck disable=SC2016 # $st, $k and $at are jq's variables
  PREWARM_STEPS_JSON=$(jq -c --arg st "$st" --arg k "$key" --arg at "$at" 'map(if .step == $st then . + {($k): $at} else . end)' <<<"$PREWARM_STEPS_JSON") ||
    die "shape: recording the prewarm step $1's cut failed"
}

# prewarm_watch NAME JOB SECONDS: every SHAPE_PREWARM_POLL_SECONDS the prewarm step NAME looks for its
# yield file (prewarm_yielded), until the runner job JOB has recorded its exit status (with no JOB,
# none) or its naps between the looks have made SECONDS; it fails at the yield.
prewarm_watch() {
  local name=$1 job=$2 left=$3 got nap
  until prewarm_yielded "$name"; do
    if [ -n "$job" ] && got=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/logs/$job.rc" 2>/dev/null) && [[ $got =~ ^[0-9]+$ ]]; then
      return 0
    fi
    ((left > 0)) || return 0
    nap=$((left < SHAPE_PREWARM_POLL_SECONDS ? left : SHAPE_PREWARM_POLL_SECONDS))
    sleep "$nap"
    left=$((left - nap))
  done
  return 1
}

# prewarm_graph_wait NAME REST: the graph wait of the prewarm step NAME, not the step past 60
# minutes, after its ready time, with the Dispatch pods' prewarm lines streaming into its prewarm log:
# loadgen graph-walkable as a runner job (graphs-warm-NAME) on that log for at most REST s, the rest
# of the step's window, while the step looks for its yield file (prewarm_watch), at which the wait
# gets a SIGTERM (gave_up signal, exit 1). Its exit goes into PREWARM_WRC: 1 (the graphs not back
# by then, the log stalled, or the yield) is recorded; 4 (a stall log it cannot read, or a catalog
# kind no --graph-bound bounds) and any other end stop the run.
prewarm_graph_wait() {
  local name=$1 rest=$2 id=$PREWARM_STEP job=graphs-warm-$1 dir=$RUN_DIR/steps/$1
  note "replay-mix $name: waiting up to $rest s, the rest of the step's window, until the meaning graphs are walkable again (loadgen graph-walkable), or until the step's yield file"
  runner_start "$job" sh -c "$(graph_walkable_script "/work/steps/$name/graphs-warm-$id.json" -stall-log "/work/steps/$name/$(prewarm_log_file "$name")" \
    -stall-after "$SHAPE_GRAPH_STALL_AFTER" -timeout "${rest}s")" sh
  if ! prewarm_watch "$name" "$job" $((rest + 120)); then
    runner_stop "$job" TERM || note "replay-mix $name: the graph wait $job could not be sent its SIGTERM; the wait below stops it"
  fi
  PREWARM_WRC=$(runner_wait "$job" "$RUNNER_STOP_GRACE_SECONDS" "$dir") || PREWARM_WRC="no exit status"
  case $PREWARM_WRC in
    0) ;;
    1) note "replay-mix $name: the meaning graphs were not walkable again within the $rest s left of the step's window, or before its yield; the step's report says they did not return" ;;
    4) die "replay-mix $name: loadgen graph-walkable refused its wait (exit 4): it cannot read its stall log /work/steps/$name/$(prewarm_log_file "$name"), or the catalog holds copies of a kind no --graph-bound gives a bound of; see $dir/$job.log" ;;
    *) die "replay-mix $name: loadgen graph-walkable after the $id step's ${PREWARM_KIND[$id]} ended with '$PREWARM_WRC'; see $dir/$job.log" ;;
  esac
}

# shape_past_60_end NAME: the step NAME's end record, prewarm-end-ID.json, in its directory and the
# runner's, which loadgen prewarm-report reads: how it ended (SHAPE_PAST_60_ENDED) and when, the bytes
# the prewarm had read by its log (prewarm-rate's read_bytes, 0 where it wrote none), those of
# --prewarm-scope-bytes left, and, for a step cut before the prewarm's end, when the rest would end at
# the prewarm's rate (null for a prewarm that ended, and where it has no rate). The step's entry of
# prewarm_steps (shape.json) names how it ended.
shape_past_60_end() {
  local name=$1 id=$PREWARM_STEP rate file=$RUN_DIR/steps/$1/prewarm-end-$PREWARM_STEP.json
  rate=$(kube_read exec "$RUNNER_POD" -c runner -- cat "/work/steps/$name/$(prewarm_rate_file "$name")" 2>/dev/null) &&
    jq -e 'objects' <<<"$rate" >/dev/null 2>&1 || rate='{}'
  # shellcheck disable=SC2016 # $r, $e, $at, $scope, $read and $left are jq's variables
  jq -n --argjson r "$rate" --arg e "$SHAPE_PAST_60_ENDED" --arg at "$SHAPE_PAST_60_AT" --argjson scope "$SHAPE_SCOPE_BYTES" '
    ($r.totals.read_bytes // $r.session_totals.read_bytes // 0) as $read | ([$scope - $read, 0] | max) as $left
    | {ended: $e, at: $at, bytes_read: $read, bytes_left: $left,
       projected_end: (if $e == "prewarm_end" or ($r.rate_bytes_per_s // 0) <= 0 then null
         else ($at | fromdateiso8601) + ($left / $r.rate_bytes_per_s | ceil) | todateiso8601 end)}' >"$file" ||
    die "replay-mix $name: writing $file failed"
  runner_put "$file" "/work/steps/$name/prewarm-end-$id.json"
  # shellcheck disable=SC2016 # $st, $e and $at are jq's variables
  PREWARM_STEPS_JSON=$(jq -c --arg st "$name" --arg e "$SHAPE_PAST_60_ENDED" --arg at "$SHAPE_PAST_60_AT" \
    'map(if .step == $st then . + {past_60: {ended: $e, at: $at}} else . end)' <<<"$PREWARM_STEPS_JSON") ||
    die "replay-mix $name: recording how the step past 60 minutes ended failed"
  note "replay-mix $name: prewarm-end-$id.json: $(jq -c . "$file")"
}

# graph_walkable_script OUT ARGS...: the runner's sh script of loadgen graph-walkable -wait with ARGS
# and -bound of each --graph-bound (GRAPH_BOUNDS), each single-quoted, since its > would be a
# redirection to sh, on database dispatch (its DSN composed there, COPY_DSN_ENV_PREFIX), into OUT.
graph_walkable_script() {
  local out=$1 bounds="" bound
  shift
  for bound in ${GRAPH_BOUNDS[@]+"${GRAPH_BOUNDS[@]}"}; do bounds+=" -bound '$bound'"; done
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  printf '# graph-walkable\nDSN_DBNAME=dispatch\n%s\n/work/loadgen graph-walkable -pg-file "$f" -wait %s%s -out %s\n' \
    "$COPY_DSN_ENV_PREFIX" "$*" "$bounds" "$out"
}

# replay_graphs_warm NAME: before the replay NAME's window, with the Dispatch pods' prewarm lines
# streaming into the step's prewarm log (replay_prewarm_stream_start), loadgen graph-walkable in
# the runner on the clone's database dispatch polls every SHAPE_GRAPH_INTERVAL until each meaning
# graph is walkable, with that log as its -stall-log and, for the measured replay alone
# (REPLAY_GRAPHS_WARM deadline), -deadline --start-by, or without it the dump's snapshot plus 24
# hours, into the step's graphs-warm.json; then the stream stops, the wait's start and end go into
# SCRATCH_STEPS as graphs-warm-NAME, and loadgen prewarm-rate reads the log (replay_prewarm_rate). A
# headroom step's wait has no deadline, and its exec is bounded by SHAPE_GRAPH_NO_DEADLINE_SECONDS.
# Exit 0 goes on. Exit 1, a wait that gave up (the log stalled), makes the step void for a cold graph:
# REPLAY_VOID names it. Exit 3, the deadline reached, makes it late, not void: with --start-by late
# from its own steps (shape_own_late), as is an exit 0 once the clock is past --start-by; without
# it REPLAY_LATE names the step, SHAPE_LATE records it with SHAPE_LATE_NOTE, and a line says to tell
# the architect. Either way job-files ships graphs-warm.json, the two prewarm files and the step's
# staged files, and no replay of it or any later step runs. Exit 4, a stall log it cannot read or a
# catalog holding a kind no --graph-bound bounds, an exit 3 with no deadline given, and any other
# exit stop the run.
replay_graphs_warm() {
  local name=$1 out log deadline="" deadline_s why until="" started output rc=0 staged
  local files=("$(step_file "$1" graphs-warm.json)" "$(prewarm_log_file "$1")" "$(prewarm_rate_file "$1")") bound=$SHAPE_GRAPH_NO_DEADLINE_SECONDS
  out=/work/steps/$1/${files[0]}
  log=/work/steps/$1/${files[1]}
  local args=(-interval "$SHAPE_GRAPH_INTERVAL" -stall-log "$log" -stall-after "$SHAPE_GRAPH_STALL_AFTER")
  if [ "$REPLAY_GRAPHS_WARM" = deadline ]; then
    deadline_s=$SHAPE_DUMP_DEADLINE_S why="the dump's snapshot plus 24 hours"
    [ -z "$SHAPE_START_BY" ] || deadline_s=$SHAPE_START_BY_S why="--start-by"
    deadline=$(hold_at "$deadline_s")
    bound=$((deadline_s - $(now)))
    ((bound > 0)) || bound=0
    args+=(-deadline "$deadline")
    until="at most until $deadline, $why, or "
  fi
  replay_prewarm_stream_start "$name"
  note "replay-mix $name: waiting until the meaning graphs are walkable (loadgen graph-walkable), ${until}until the prewarm log stalls for $SHAPE_GRAPH_STALL_AFTER"
  started=$(utc_ms)
  output=$(runner_exec -t $((bound + SHAPE_GRAPH_EXEC_MARGIN)) sh -c "$(graph_walkable_script "$out" "${args[@]}")" sh 2>&1) || rc=$?
  replay_prewarm_stream_stop
  [ -z "$output" ] || note "$output"
  scratch_step "graphs-warm-$name" "$started"
  case $rc in
    0 | 1) ;;
    3) [ -n "$deadline" ] || die "replay-mix $name: loadgen graph-walkable ended late (exit 3), though its wait had no -deadline: $output" ;;
    4) die "replay-mix $name: loadgen graph-walkable refused its wait (exit 4): it cannot read its stall log $log, or the catalog holds copies of a kind no --graph-bound gives a bound of: $output" ;;
    *) die "replay-mix $name: loadgen graph-walkable ended with exit $rc (above), so whether the meaning graphs are walkable is unknown and no replay ran" ;;
  esac
  replay_prewarm_rate "$name"
  if [ -n "$deadline" ] && [ -n "$SHAPE_START_BY" ] && { ((rc == 3)) || { ((rc == 0)) && shape_start_passed; }; }; then
    shape_own_late
  elif ((rc == 0)); then
    return 0
  elif ((rc == 3)); then
    REPLAY_LATE=$name
    # shellcheck disable=SC2016 # $s, $snap, $d and $why are jq's variables
    SHAPE_LATE=$(jq -cn --arg s "$name" --arg snap "$SHAPE_DUMP_SNAPSHOT" --arg d "$deadline" --arg why "$SHAPE_LATE_NOTE" \
      '{late: true, late_step: $s, late_times: {dump_snapshot: $snap, replay_start_deadline: $d}, late_note: $why}') ||
      die "shape: recording the late step $name failed"
  else
    REPLAY_VOID=$name
  fi
  for staged in ${REPLAY_STEP_FILES[@]+"${REPLAY_STEP_FILES[@]}"}; do files+=("${staged##*/}"); done
  step_job_files "$name" "${files[@]}"
  if ((rc == 3)) && [ -z "$SHAPE_OWN_LATE" ]; then
    note "shape: LATE: the step $name's graph wait reached $deadline, the dump's snapshot $SHAPE_DUMP_SNAPSHOT plus 24 hours, so its replay would start after the dump turned 24 hours old: $SHAPE_LATE_NOTE. Tell the architect"
  elif ((rc == 1)); then
    note "replay-mix $name: loadgen graph-walkable gave up before the meaning graphs were walkable ($out), so the step is void for a cold graph: neither its replay nor any later step's runs, and the run ends with its record, down and the clone's delete"
  fi
}

# step_file STEP FILE: the name the step STEP's FILE ships under (job-files) into the run's one log,
# where a name is one file. A shape run's measured step, shape, ships its files under their plain
# names, which the campaign and the judge read as the run's own (step 1's); each later step of a
# shape run ships FILE with its id before the extension (judge-input-headroom-1.2.json,
# prewarm-rate-restart.json: a prewarm step's id without its prewarm- prefix), so no step ships a
# file of another's name. A run of any other command replays one step, under the plain names.
step_file() {
  if [ "$CMD" != shape ] || [ "$1" = shape ]; then
    echo "$2"
  else
    echo "${2%.*}-${1#prewarm-}.${2##*.}"
  fi
}

# prewarm_log_file STEP and prewarm_rate_file STEP: the names of the step STEP's log of the Dispatch
# pods' prewarm lines and of loadgen prewarm-rate's output of it, in its directory and as job-files
# ships them (step_file).
prewarm_log_file() { step_file "$1" prewarm-log.txt; }
prewarm_rate_file() { step_file "$1" prewarm-rate.json; }

# replay_prewarm_rate NAME: loadgen prewarm-rate in the runner of the step NAME's prewarm log into its
# prewarm-rate output (prewarm_log_file, prewarm_rate_file). Its exit 1, no prewarm pass ended in the
# log, is kept in SHAPE_PREWARM_RATES and stops nothing; any other exit stops the run.
replay_prewarm_rate() {
  local name=$1 output rc=0 log rate
  log=$(prewarm_log_file "$1") rate=$(prewarm_rate_file "$1")
  output=$(runner_exec /work/loadgen prewarm-rate -log "/work/steps/$name/$log" -out "/work/steps/$name/$rate" 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  case $rc in
    0) ;;
    1) note "replay-mix $name: loadgen prewarm-rate found no ended prewarm pass in $log (exit 1) and wrote no $rate; shape.json keeps the exit" ;;
    *) die "replay-mix $name: loadgen prewarm-rate of $log ended with exit $rc (above)" ;;
  esac
  # shellcheck disable=SC2016 # $s and $x are jq's variables
  SHAPE_PREWARM_RATES=$(jq -c --arg s "$name" --argjson x "$rc" '. + {($s): $x}' <<<"$SHAPE_PREWARM_RATES") ||
    die "replay-mix $name: recording loadgen prewarm-rate's exit failed"
}

# replay_prewarm_stream_start NAME: each running Dispatch pod's log followed from the pod's start, its
# lines holding SHAPE_PREWARM_LOG_PATTERN, each after "<pod>: ", appended as they come to the
# runner's /work/steps/NAME/<its prewarm log> (prewarm_log_file), which graph-walkable reads as its -stall-log and which
# exists, empty, before any wait reads it. Each follower is raw kubectl, as replay_logs_follow's are,
# in a session of its own (PREWARM_STREAM_PIDS), so replay_prewarm_stream_stop ends its whole pipeline;
# job control is off for the start, as start_daemon has it, so $! is that session's leader.
replay_prewarm_stream_start() {
  local name=$1 file pods pod
  file=/work/steps/$1/$(prewarm_log_file "$1")
  local -
  set +m
  PREWARM_STREAM_PIDS=()
  runner_exec mkdir -p "/work/steps/$name" || die "replay-mix $name: mkdir /work/steps/$name in the runner failed"
  runner_exec touch "$file" || die "replay-mix $name: creating $file in the runner failed"
  pods=$(replay_dispatch_pods) || die "replay-mix $name: listing the Dispatch pods to stream their lines of the meaning-vector prewarm failed"
  for pod in $pods; do
    # shellcheck disable=SC2016 # expanded by the follower's sh
    setsid sh -c 'kubectl -n "$1" logs "$2" -c envoy-dispatch -f 2>/dev/null |
      awk -v p="$3" -v pod="$2" '"'"'index($0, p) { print pod ": " $0; fflush() }'"'"' |
      kubectl -n "$1" exec -i "$4" -c runner -- sh -c "cat >>$5"' sh "$NS" "$pod" "$SHAPE_PREWARM_LOG_PATTERN" "$RUNNER_POD" "$file" </dev/null &
    PREWARM_STREAM_PIDS+=("$!")
  done
  note "replay-mix $name: streaming the Dispatch pods' lines holding '$SHAPE_PREWARM_LOG_PATTERN' into $file in the runner"
}

# replay_prewarm_stream_stop: each follower replay_prewarm_stream_start started ended, its whole
# session, and reaped.
replay_prewarm_stream_stop() {
  local pid
  for pid in ${PREWARM_STREAM_PIDS[@]+"${PREWARM_STREAM_PIDS[@]}"}; do
    kill -TERM -- "-$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  PREWARM_STREAM_PIDS=()
}

# replay_arm_prewarm NAME: shape's prewarm step PREWARM_STEP (its id) at its offset into the replay
# NAME: the tool's restart of the run's instance (kind restart), or its stop and then its start (kind
# stop, which empties Enterprise Plus's data cache), from the request to the tool's return. From the
# request on, the runner tries a fresh connection to the copy's database once a second, and the
# first one accepted after one refused is when the instance accepts connections again
# (PREWARM_ACCEPTING_AT), from which loadgen prewarm-report times the step: the instance is still up
# at the request, so an accepted connection before the first refusal is not it. After the tool's
# return the runner tries again until one is accepted, the ready time; then, with the Dispatch pods'
# prewarm lines streaming into the step's prewarm log as its -stall-log, loadgen graph-walkable waits
# until the meaning graphs are walkable again (graphs-warm-ID.json): for the rest of the step's
# window or until its yield (prewarm_graph_wait; its exit 1 is recorded, and the step's report says
# they did not return), or for the step past 60 minutes until its end (shape_past_60_watch); and
# loadgen prewarm-rate reads the log. Its record,
# <step>/prewarm-arm-ID.json, names the step's kind and server settings, and it and shape.json's
# prewarm_steps give restart_at, accepting_at and the seconds between. No connection accepted again
# within PREWARM_READY_SECONDS of the request, or of the tool's return, stops the run.
# The replay meanwhile meets the restart's failed requests: a prewarm step is never the judged
# window.
replay_arm_prewarm() {
  local name=$1 id=$PREWARM_STEP kind=${PREWARM_KIND[$PREWARM_STEP]} setting=${PREWARM_SETTING[$PREWARM_STEP]} inst returned script out rc=0 rest wrc=0
  local accepting accepting_out accepting_pid arc=0 took
  inst=$(state .cloudsql.instance)
  note "replay-mix $name: the prewarm step $id at its offset: the tool's $([ "$kind" = stop ] && echo 'stop and start' || echo restart) of instance $inst${setting:+, Dispatch serving with ${setting//,/ }}"
  copy_load_state
  # shellcheck disable=SC2016 # $end, $down and the date are the runner's sh's
  accepting=$(printf '# prewarm-accepting\nDSN_DBNAME=dispatch\n%s\nend=$(($(date +%%s) + %s)) down=0\nwhile :; do\n  if timeout 10 /work/loadgen copy -check-target %s >/dev/null 2>&1; then\n    [ "$down" = 0 ] || break\n  else\n    down=1\n  fi\n  [ "$(date +%%s)" -lt "$end" ] || exit 1\n  sleep 1\ndone\ndate -u +%%Y-%%m-%%dT%%H:%%M:%%S.%%3NZ\n' \
    "$COPY_DSN_ENV_PREFIX" "$PREWARM_READY_SECONDS" "$COPY_TARGET")
  accepting_out=$(mktemp "${TMPDIR:-/tmp}/cluster-accepting.XXXXXX") || die "replay-mix $name: cannot make a file for the prewarm step $id's poll"
  PREWARM_REQUESTED_AT=$(utc_ms)
  runner_exec -t $((PREWARM_READY_SECONDS + 120)) sh -c "$accepting" sh >"$accepting_out" 2>&1 &
  accepting_pid=$!
  if [ "$kind" = stop ]; then
    scratch_sql_run stop "$inst"
    scratch_sql_run start "$inst"
  else
    scratch_sql_run restart "$inst"
  fi
  returned=$(utc_ms)
  wait "$accepting_pid" || arc=$?
  PREWARM_ACCEPTING_AT=$(tail -n1 -- "$accepting_out")
  ((arc == 0)) && valid rfc3339 "$PREWARM_ACCEPTING_AT" || {
    out=$(cat -- "$accepting_out")
    rm -f -- "$accepting_out"
    die "replay-mix $name: instance $inst accepted no fresh connection again after refusing one within $PREWARM_READY_SECONDS s of the restart's request (exit $arc): $out"
  }
  rm -f -- "$accepting_out"
  took=$(awk -v a="$(date -u -d "$PREWARM_ACCEPTING_AT" +%s%3N)" -v q="$(date -u -d "$PREWARM_REQUESTED_AT" +%s%3N)" 'BEGIN { printf "%.3f", (a - q) / 1000 }')
  # shellcheck disable=SC2016 # $st, $q, $a and $t are jq's variables
  PREWARM_STEPS_JSON=$(jq -c --arg st "prewarm-$id" --arg q "$PREWARM_REQUESTED_AT" --arg a "$PREWARM_ACCEPTING_AT" --argjson t "$took" \
    'map(if .step == $st then . + {restart_at: $q, accepting_at: $a, restart_to_accepting_s: $t} else . end)' <<<"$PREWARM_STEPS_JSON") ||
    die "replay-mix $name: recording the prewarm step $id's restart and acceptance failed"
  # shellcheck disable=SC2016 # $end and the date are the runner's sh's
  script=$(printf '# prewarm-ready\nDSN_DBNAME=dispatch\n%s\nend=$(($(date +%%s) + %s))\nuntil timeout 10 /work/loadgen copy -check-target %s >/dev/null 2>&1; do\n  [ "$(date +%%s)" -lt "$end" ] || exit 1\n  sleep 1\ndone\ndate -u +%%Y-%%m-%%dT%%H:%%M:%%S.%%3NZ\n' \
    "$COPY_DSN_ENV_PREFIX" "$PREWARM_READY_SECONDS" "$COPY_TARGET")
  out=$(runner_exec -t $((PREWARM_READY_SECONDS + 120)) sh -c "$script" sh 2>&1) || rc=$?
  PREWARM_READY_AT=$(tail -n1 <<<"$out")
  ((rc == 0)) && valid rfc3339 "$PREWARM_READY_AT" ||
    die "replay-mix $name: no fresh connection to instance $inst was accepted within $PREWARM_READY_SECONDS s of the tool's return (exit $rc): $out"
  # The rest of the step's window, its end as its meta.json gives it once the window has opened, or
  # one check when the ready time came after it.
  replay_window_read "$name" || true
  rest=$((REPLAY_WINDOW_END_S - $(now)))
  ((rest > 0)) || rest=1
  replay_prewarm_stream_start "$name"
  if [ "$id" = "$SHAPE_PAST_60" ]; then
    shape_past_60_watch "$name"
    wrc=$SHAPE_PAST_60_WRC
  else
    prewarm_graph_wait "$name" "$rest"
    wrc=$PREWARM_WRC
  fi
  replay_prewarm_stream_stop
  replay_prewarm_rate "$name"
  [ "$id" != "$SHAPE_PAST_60" ] || shape_past_60_end "$name"
  # shellcheck disable=SC2016 # $id, $k, $s, $i, $q, $r, $a, $t, $d, $w and $x are jq's variables
  jq -n --arg id "$id" --arg k "$kind" --argjson s "$(prewarm_settings_json "$setting")" --arg i "$inst" --arg q "$PREWARM_REQUESTED_AT" --arg r "$returned" --arg d "$PREWARM_READY_AT" \
    --arg a "$PREWARM_ACCEPTING_AT" --argjson t "$took" --argjson w "$rest" --argjson x "$wrc" \
    '{step: $id, kind: $k, settings: $s,
      instance: $i, action: (if $k == "stop" then "stop and start" else "restart" end), requested_at: $q, returned_at: $r,
      restart_at: $q, accepting_at: $a, restart_to_accepting_s: $t,
      ready_at: $d, ready_source: "first accepted connection", graphs_walkable_wait_s: $w, graphs_walkable_exit: $x}' >"$RUN_DIR/steps/$name/prewarm-arm-$id.json" ||
    die "replay-mix $name: writing prewarm-arm-$id.json failed"
  runner_put "$RUN_DIR/steps/$name/prewarm-arm-$id.json" "/work/steps/$name/prewarm-arm-$id.json"
}

# scratch_delete_exit: the trap of shape and calibrate, each of which deletes the instance it runs on
# (SCRATCH_DELETE, which the notes call SCRATCH_DELETE_WHAT): up's checker scratch removed and any
# prewarm log stream a failed graph wait left ended; any exit after up took the lock runs down, and
# any exit after the instance's create or clone deletes it, after down, unless --keep-instance, which
# names its delete command.
scratch_delete_exit() {
  local rc=$?
  trap - EXIT
  checker_tmp_remove
  replay_prewarm_stream_stop
  if [ -n "${RUN_TAKEN:-}" ]; then
    note "$CMD: exiting with status $rc; tearing run $RUN down"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "$CMD: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  fi
  if [ -n "$SCRATCH_DELETE" ]; then
    if [ -n "${OPT[keep-instance]:-}" ]; then
      note "$CMD: $SCRATCH_DELETE_WHAT $SCRATCH_DELETE is kept (--keep-instance) until $SCRATCH_DELETE_AFTER, when the deployment's sweeper deletes it; delete it sooner with a Job (cluster.sh run-job) of: $(scratch_delete_command "$SCRATCH_DELETE")"
    else
      note "$CMD: exiting with status $rc; deleting $SCRATCH_DELETE_WHAT $SCRATCH_DELETE"
      isolated scratch_sql_run delete "$SCRATCH_DELETE"
      ((ISOLATED_RC == 0)) ||
        note "$CMD: the delete of $SCRATCH_DELETE_WHAT $SCRATCH_DELETE failed; delete it with a Job (cluster.sh run-job) of: $(scratch_delete_command "$SCRATCH_DELETE")"
    fi
  fi
  exit "$rc"
}

main() {
  CMD=${1:-}
  [ -z "$RUN_NAME" ] || [[ ${#RUN_NAME} -le $RUN_NAME_MAX && $RUN_NAME =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] ||
    die "LOADTEST_RUN_NAME '$RUN_NAME' is not lower-case letters, digits and '-' of at most $RUN_NAME_MAX characters, beginning and ending with a letter or digit, which every object name of the run takes ahead of its own"
  [ $# -eq 0 ] || shift
  case $CMD in
    up) cmd_up "$@" ;;
    seed) cmd_seed "$@" ;;
    step) cmd_step "$@" ;;
    series) cmd_series "$@" ;;
    soak) cmd_soak "$@" ;;
    db-size) cmd_db_size "$@" ;;
    redeploy) cmd_redeploy "$@" ;;
    rollout) cmd_rollout "$@" ;;
    restore) cmd_restore "$@" ;;
    copy) cmd_copy "$@" ;;
    replay-mix) cmd_replay_mix "$@" ;;
    replay-prepare) cmd_replay_prepare "$@" ;;
    replay) cmd_replay "$@" ;;
    open-docs) cmd_open_docs "$@" ;;
    collect) cmd_collect "$@" ;;
    status) cmd_status "$@" ;;
    down) cmd_down "$@" ;;
    all) cmd_all "$@" ;;
    hold) cmd_hold "$@" ;;
    run-job) cmd_run_job "$@" ;;
    start) cmd_start "$@" ;;
    tenfold) cmd_tenfold "$@" ;;
    instance) cmd_instance "$@" ;;
    catalog) cmd_catalog "$@" ;;
    recall) cmd_recall "$@" ;;
    prepare) cmd_prepare "$@" ;;
    seed-fetch) cmd_seed_fetch "$@" ;;
    seed-carry) cmd_seed_carry "$@" ;;
    shape) cmd_shape "$@" ;;
    derive) cmd_derive "$@" ;;
    calibrate) cmd_calibrate "$@" ;;
    _heartbeat) cmd__heartbeat "$@" ;;
    _sampler) cmd__sampler "$@" ;;
    *) usage ;;
  esac
}

# render-nats.sh and cluster.test.sh source this file for its functions.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  main "$@"
fi
